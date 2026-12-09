// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package updater

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// 复现 miku 上 canary.4 → canary.5 的现场：旧进程把安装交给助手后退出，
// launchd 立刻用还没换的旧程序拉起新进程；助手这时还在备份数据库。新进程
// 不能再下载同一个版本，更不能清掉助手正在用的暂存目录、再起第二个助手。
func TestRestartedProcessDoesNotReinstallDuringHandoff(t *testing.T) {
	assetName := ExpectedReleaseAssetName(runtime.GOOS, runtime.GOARCH)
	if !strings.HasSuffix(assetName, ".tar.gz") {
		t.Skip("tar package fixture is for Unix platforms")
	}
	binaryName := expectedReleaseBinaryName(runtime.GOOS, runtime.GOARCH)
	archive := releaseTarFixture(t, assetName, binaryName)
	digest := sha256.Sum256(archive)
	manifest := []byte(hex.EncodeToString(digest[:]) + "  " + assetName + "\n")
	var downloads atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/" + assetName:
			downloads.Add(1)
			_, _ = w.Write(archive)
		case "/SHA256SUMS":
			_, _ = w.Write(manifest)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	installRoot := t.TempDir()
	executable := filepath.Join(installRoot, binaryName)
	database := filepath.Join(installRoot, "data", "diana.db")
	writeUpdaterTestFile(t, executable, "old-binary", 0o700)
	writeUpdaterTestFile(t, database, "database", 0o600)
	var helpers []string
	options := ReleasePackageOptions{
		CurrentVersion: "v0.4.0",
		Executable:     executable,
		DatabasePath:   database,
		HealthURL:      server.URL + "/api/health",
		HTTPClient:     server.Client(),
		HelperStarter: func(_, path, _ string) error {
			helpers = append(helpers, path)
			return nil
		},
	}
	release := ReleasePackage{
		Tag:       "v0.5.0",
		Archive:   ReleaseAsset{Name: assetName, URL: server.URL + "/" + assetName},
		Checksums: ReleaseAsset{Name: "SHA256SUMS", URL: server.URL + "/SHA256SUMS"},
	}

	oldProcess, err := NewReleasePackageUpdater(options)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := oldProcess.Download(context.Background(), release, false); err != nil {
		t.Fatal(err)
	}
	if _, err := oldProcess.InstallDownloaded(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(helpers) != 1 {
		t.Fatalf("helpers started = %d", len(helpers))
	}
	plan, err := readReleaseApplyPlan(helpers[0])
	if err != nil {
		t.Fatal(err)
	}
	// 助手已经拿到安装锁，正在备份数据库。
	helperLock, err := tryReleaseApplyLock(plan.updatesDir())
	if err != nil {
		t.Fatal(err)
	}

	restarted, err := NewReleasePackageUpdater(options)
	if err != nil {
		t.Fatal(err)
	}
	status, err := restarted.Status(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !status.Updating || status.DownloadReady {
		t.Fatalf("restarted process status during handoff = %#v", status)
	}
	if _, err := restarted.Download(context.Background(), release, false); !errors.Is(err, ErrUpdateInProgress) {
		t.Fatalf("Download() during handoff error = %v", err)
	}
	if _, err := restarted.Download(context.Background(), release, true); !errors.Is(err, ErrUpdateInProgress) {
		t.Fatalf("forced Download() during handoff error = %v", err)
	}
	if _, err := restarted.InstallDownloaded(context.Background()); !errors.Is(err, ErrUpdateInProgress) {
		t.Fatalf("InstallDownloaded() during handoff error = %v", err)
	}
	if !regularFileExists(plan.StagedExecutable) {
		t.Fatal("restarted process removed the staged package the helper is installing")
	}
	if downloads.Load() != 1 || len(helpers) != 1 {
		t.Fatalf("downloads = %d, helpers = %d after restart", downloads.Load(), len(helpers))
	}

	// 助手结束：锁放掉、标记删掉，新进程恢复正常（装上了就不会再有新版本可下）。
	finishReleaseHandoff(plan)
	helperLock.release()
	status, err = restarted.Status(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if status.Updating {
		t.Fatalf("status after handoff finished = %#v", status)
	}
	if _, err := restarted.Download(context.Background(), release, false); err != nil {
		t.Fatalf("Download() after handoff finished: %v", err)
	}
}

func TestReleaseHandoffGraceAndStaleMarker(t *testing.T) {
	plan := releaseApplyFixture(t)
	updatesRoot := plan.updatesDir()
	now := time.Now()
	if err := beginReleaseHandoff(plan, now); err != nil {
		t.Fatal(err)
	}
	// 助手还没来得及拿锁：宽限期内算在进行，重复交接被拒。
	if _, active := activeReleaseHandoff(updatesRoot, now.Add(time.Second)); !active {
		t.Fatal("fresh handoff marker without a lock holder was treated as stale")
	}
	if err := beginReleaseHandoff(plan, now.Add(time.Second)); !errors.Is(err, ErrUpdateInProgress) {
		t.Fatalf("second handoff error = %v", err)
	}
	// 助手持锁时，哪怕超过宽限期也仍在进行（数据库备份可能要好几分钟）。
	lock, err := tryReleaseApplyLock(updatesRoot)
	if err != nil {
		t.Fatal(err)
	}
	if _, active := activeReleaseHandoff(updatesRoot, now.Add(time.Hour)); !active {
		t.Fatal("handoff held by a running helper was treated as stale")
	}
	lock.release()
	// 锁没人持有又过了宽限期：助手死了，标记作废并被清掉，不能永久卡住更新。
	if _, active := activeReleaseHandoff(updatesRoot, now.Add(releaseHandoffStartGrace+time.Second)); active {
		t.Fatal("dead helper's handoff marker kept blocking updates")
	}
	if _, err := os.Stat(releaseHandoffPath(updatesRoot)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stale handoff marker was not removed: %v", err)
	}
	// 读不懂的标记同样不能卡住更新。
	writeUpdaterTestFile(t, releaseHandoffPath(updatesRoot), "{broken", 0o600)
	if _, active := activeReleaseHandoff(updatesRoot, now); active {
		t.Fatal("corrupt handoff marker blocked updates")
	}
}

// 两个助手同时拿到同一版本的计划时，只能有一个动文件和数据库；另一个
// 不能写 rolled_back、不能回滚数据库，也不能计入熔断的失败次数。
func TestOnlyOneReleaseHelperApplies(t *testing.T) {
	previousWait := releaseApplyLockWait
	releaseApplyLockWait = 50 * time.Millisecond
	t.Cleanup(func() { releaseApplyLockWait = previousWait })

	first := releaseApplyFixture(t)
	second := first
	second.WorkRoot = filepath.Join(first.updatesDir(), "stage-second")
	second.StagedExecutable = filepath.Join(second.WorkRoot, "extracted", "package", filepath.Base(first.ExecutablePath))
	second.BackupRoot = filepath.Join(first.updatesDir(), "backups", "test-second-v0.4.0")
	writeUpdaterTestFile(t, second.StagedExecutable, "new-binary-second", 0o700)
	if err := beginReleaseHandoff(first, time.Now()); err != nil {
		t.Fatal(err)
	}

	firstEntered := make(chan struct{})
	secondDone := make(chan struct{})
	var mu sync.Mutex
	parentWaits, launches := 0, 0
	hooks := func(blockUntilSecondDone bool) releaseApplyHooks {
		return releaseApplyHooks{
			waitForParent: func(int, time.Duration) error {
				mu.Lock()
				parentWaits++
				mu.Unlock()
				if blockUntilSecondDone {
					close(firstEntered)
					<-secondDone
				}
				return nil
			},
			launch: func(releaseApplyPlan) (releaseManagedProcess, error) {
				mu.Lock()
				launches++
				mu.Unlock()
				return &fakeReleaseProcess{}, nil
			},
			health: func(context.Context, string) error { return nil },
		}
	}

	var wg sync.WaitGroup
	var firstErr, secondErr error
	wg.Add(1)
	go func() {
		defer wg.Done()
		firstErr = runReleaseApplyHelper(first, hooks(true))
	}()
	<-firstEntered
	secondErr = runReleaseApplyHelper(second, hooks(false))
	close(secondDone)
	wg.Wait()

	if firstErr != nil {
		t.Fatalf("first helper: %v", firstErr)
	}
	if !errors.Is(secondErr, errReleaseApplyLocked) {
		t.Fatalf("second helper error = %v", secondErr)
	}
	if parentWaits != 1 || launches != 1 {
		t.Fatalf("parent waits = %d, launches = %d; want exactly one helper to apply", parentWaits, launches)
	}
	state, ok := readReleaseState(first.updatesDir())
	if !ok || state.Status != "healthy" || state.FailureCount != 0 || state.BackupRoot != first.BackupRoot {
		t.Fatalf("update state = %#v", state)
	}
	assertUpdaterTestContent(t, first.ExecutablePath, "new-binary")
	if _, err := os.Stat(second.WorkRoot); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("losing helper left its stage behind: %v", err)
	}
	if _, err := os.Stat(second.BackupRoot); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("losing helper created a backup: %v", err)
	}
	if _, err := os.Stat(releaseHandoffPath(first.updatesDir())); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("handoff marker survived the finished helper: %v", err)
	}
}
