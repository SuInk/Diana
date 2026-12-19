// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package updater

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type zipFixtureEntry struct {
	name    string
	content string
	mode    os.FileMode
}

func appZipFixture(t *testing.T, entries []zipFixtureEntry) []byte {
	t.Helper()
	var buffer bytes.Buffer
	writer := zip.NewWriter(&buffer)
	for _, entry := range entries {
		header := &zip.FileHeader{Name: entry.name, Method: zip.Deflate}
		header.SetMode(entry.mode)
		file, err := writer.CreateHeader(header)
		if err != nil {
			t.Fatal(err)
		}
		if entry.mode&os.ModeSymlink == 0 && !entry.mode.IsDir() {
			if _, err := file.Write([]byte(entry.content)); err != nil {
				t.Fatal(err)
			}
		} else if entry.mode&os.ModeSymlink != 0 {
			if _, err := file.Write([]byte(entry.content)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes()
}

func dianaAppZip(t *testing.T, program string) []byte {
	return appZipFixture(t, []zipFixtureEntry{
		{name: "Diana.app/", mode: os.ModeDir | 0o755},
		{name: "Diana.app/Contents/Info.plist", content: "new-plist", mode: 0o644},
		{name: "Diana.app/Contents/MacOS/diana", content: program, mode: 0o755},
		{name: "Diana.app/Contents/_CodeSignature/CodeResources", content: "new-seal", mode: 0o644},
	})
}

// appZipUpdater 搭一个装在 installRoot/Diana.app 里的 macOS 更新器，下载 app.zip 并
// 交出写好的安装计划。
func appZipUpdater(t *testing.T, executable, database string, archive []byte) releaseApplyPlan {
	t.Helper()
	digest := sha256.Sum256(archive)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(archive)
	}))
	t.Cleanup(server.Close)
	var planPath string
	u, err := NewReleasePackageUpdater(ReleasePackageOptions{
		CurrentVersion: "v0.4.0",
		Executable:     executable,
		DatabasePath:   database,
		HealthURL:      "http://127.0.0.1:18080/api/health",
		HTTPClient:     server.Client(),
		PlatformOS:     "darwin",
		PlatformArch:   "arm64",
		HelperStarter: func(_, path, _ string) error {
			planPath = path
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !u.Supported() {
		t.Fatalf("updater unsupported: %s", u.UnsupportedReason())
	}
	if _, err := u.Download(context.Background(), ReleasePackage{
		Tag:       "v0.5.0",
		Archive:   ReleaseAsset{Name: "diana-macos-arm64.zip", URL: server.URL + "/diana-macos-arm64.zip"},
		SHA256:    hex.EncodeToString(digest[:]),
		Format:    formatAppZip,
		Binary:    "Diana.app/Contents/MacOS/diana",
		InstallAs: "diana",
	}, false); err != nil {
		t.Fatal(err)
	}
	if _, err := u.InstallDownloaded(context.Background()); err != nil {
		t.Fatal(err)
	}
	plan, err := readReleaseApplyPlan(planPath)
	if err != nil {
		t.Fatal(err)
	}
	return plan
}

func TestReleasePackageUpdaterStagesWholeAppBundle(t *testing.T) {
	// 一键安装的布局：安装目录里有 Diana.app，旁边还有一份程序本身给 diana 命令用。
	installRoot := t.TempDir()
	bundle := filepath.Join(installRoot, "Diana.app")
	executable := filepath.Join(bundle, "Contents", "MacOS", "diana")
	database := filepath.Join(installRoot, "data", "diana.db")
	writeUpdaterTestFile(t, executable, "old-binary", 0o755)
	writeUpdaterTestFile(t, filepath.Join(bundle, "Contents", "Info.plist"), "old-plist", 0o644)
	writeUpdaterTestFile(t, filepath.Join(installRoot, "diana"), "old-binary", 0o755)
	writeUpdaterTestFile(t, database, "database", 0o600)

	plan := appZipUpdater(t, executable, database, dianaAppZip(t, "new-binary"))

	if plan.InstallRoot != installRoot || plan.BundlePath != bundle || plan.ExecutablePath != executable {
		t.Fatalf("bundle plan = install %q bundle %q executable %q", plan.InstallRoot, plan.BundlePath, plan.ExecutablePath)
	}
	if filepath.Base(plan.StagedBundle) != "Diana.app" || !pathWithin(plan.WorkRoot, plan.StagedBundle) {
		t.Fatalf("staged bundle = %q", plan.StagedBundle)
	}
	assertUpdaterTestContent(t, filepath.Join(plan.StagedBundle, "Contents", "Info.plist"), "new-plist")
	info, err := os.Stat(plan.StagedExecutable)
	if err != nil || info.Mode().Perm()&0o111 == 0 {
		t.Fatalf("staged program must stay executable: %v %v", info, err)
	}
	if plan.RenamedExecutable != "" {
		t.Fatalf("bundle update must not rename the program: %#v", plan)
	}
	if len(plan.OptionalFiles) != 1 || plan.OptionalFiles[0].Target != filepath.Join(installRoot, "diana") {
		t.Fatalf("one-click sibling program not staged: %#v", plan.OptionalFiles)
	}
	assertUpdaterTestContent(t, plan.OptionalFiles[0].Staged, "new-binary")
	if plan.HelperPath == "" || !pathWithin(plan.WorkRoot, plan.HelperPath) {
		t.Fatalf("helper path = %q", plan.HelperPath)
	}
}

func TestReleasePackageUpdaterTakesProgramOutOfAppZipOutsideBundle(t *testing.T) {
	// 自己把程序从 .app 里拿出来单独跑：只换程序本身。
	installRoot := t.TempDir()
	executable := filepath.Join(installRoot, "diana")
	database := filepath.Join(installRoot, "data", "diana.db")
	writeUpdaterTestFile(t, executable, "old-binary", 0o755)
	writeUpdaterTestFile(t, database, "database", 0o600)

	plan := appZipUpdater(t, executable, database, dianaAppZip(t, "new-binary"))

	if plan.BundlePath != "" || plan.StagedBundle != "" || plan.ExecutablePath != executable {
		t.Fatalf("bare program plan = %#v", plan)
	}
	assertUpdaterTestContent(t, plan.StagedExecutable, "new-binary")
}

func TestReleasePackageUpdaterRefusesTranslocatedApp(t *testing.T) {
	root := t.TempDir()
	executable := filepath.Join(root, "AppTranslocation", "ABC", "d", "Diana.app", "Contents", "MacOS", "diana")
	database := filepath.Join(root, "data", "diana.db")
	writeUpdaterTestFile(t, executable, "binary", 0o755)
	writeUpdaterTestFile(t, database, "database", 0o600)
	u, err := NewReleasePackageUpdater(ReleasePackageOptions{
		CurrentVersion: "v0.4.0",
		Executable:     executable,
		DatabasePath:   database,
		HealthURL:      "http://127.0.0.1:18080/api/health",
		PlatformOS:     "darwin",
		PlatformArch:   "arm64",
	})
	if err != nil {
		t.Fatal(err)
	}
	if u.Supported() || !strings.Contains(u.UnsupportedReason(), "Applications") {
		t.Fatalf("translocated app: supported=%v reason=%q", u.Supported(), u.UnsupportedReason())
	}
}

func appBundleApplyFixture(t *testing.T) releaseApplyPlan {
	t.Helper()
	installRoot := t.TempDir()
	updatesRoot := filepath.Join(t.TempDir(), ".diana-updates")
	workRoot := filepath.Join(updatesRoot, "stage-test")
	bundle := filepath.Join(installRoot, "Diana.app")
	stagedBundle := filepath.Join(workRoot, "extracted", "Diana.app")
	database := filepath.Join(t.TempDir(), "diana.db")
	writeUpdaterTestFile(t, filepath.Join(bundle, "Contents", "MacOS", "diana"), "old-binary", 0o755)
	writeUpdaterTestFile(t, filepath.Join(bundle, "Contents", "Info.plist"), "old-plist", 0o644)
	writeUpdaterTestFile(t, filepath.Join(stagedBundle, "Contents", "MacOS", "diana"), "new-binary", 0o755)
	writeUpdaterTestFile(t, filepath.Join(stagedBundle, "Contents", "Info.plist"), "new-plist", 0o644)
	writeUpdaterTestFile(t, database, "old-database", 0o600)
	return releaseApplyPlan{
		Schema:           1,
		ParentPID:        123,
		CurrentVersion:   "v0.4.0",
		TargetVersion:    "v0.5.0",
		InstallRoot:      installRoot,
		UpdatesRoot:      updatesRoot,
		WorkRoot:         workRoot,
		BackupRoot:       filepath.Join(updatesRoot, "backups", "test-v0.4.0"),
		ExecutablePath:   filepath.Join(bundle, "Contents", "MacOS", "diana"),
		StagedExecutable: filepath.Join(stagedBundle, "Contents", "MacOS", "diana"),
		BundlePath:       bundle,
		StagedBundle:     stagedBundle,
		DatabasePath:     database,
		HealthURL:        "http://127.0.0.1:18080/api/health",
		WorkingDir:       installRoot,
		LogPath:          filepath.Join(updatesRoot, "last-update.log"),
	}
}

func TestApplyReleasePlanSwapsWholeAppBundle(t *testing.T) {
	plan := appBundleApplyFixture(t)
	if err := validateReleaseApplyPlan(plan); err != nil {
		t.Fatal(err)
	}
	var launched string
	err := applyReleasePlan(plan, releaseApplyHooks{
		waitForParent: func(int, time.Duration) error { return nil },
		launch: func(p releaseApplyPlan) (releaseManagedProcess, error) {
			launched = p.ExecutablePath
			return &fakeReleaseProcess{}, nil
		},
		health: func(context.Context, string) error {
			assertUpdaterTestContent(t, filepath.Join(plan.BackupRoot, "package", "Diana.app", "Contents", "Info.plist"), "old-plist")
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	assertUpdaterTestContent(t, filepath.Join(plan.BundlePath, "Contents", "Info.plist"), "new-plist")
	assertUpdaterTestContent(t, plan.ExecutablePath, "new-binary")
	if launched != plan.ExecutablePath {
		t.Fatalf("launched %q, want %q", launched, plan.ExecutablePath)
	}
	if _, err := os.Stat(plan.StagedBundle); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("staged bundle should have moved into place: %v", err)
	}
}

func TestApplyReleasePlanRestoresAppBundleAfterFailedHealthCheck(t *testing.T) {
	plan := appBundleApplyFixture(t)
	checks := 0
	err := applyReleasePlan(plan, releaseApplyHooks{
		waitForParent: func(int, time.Duration) error { return nil },
		launch:        func(releaseApplyPlan) (releaseManagedProcess, error) { return &fakeReleaseProcess{}, nil },
		health: func(context.Context, string) error {
			checks++
			if checks == 1 {
				return errors.New("new version unhealthy")
			}
			return nil
		},
	})
	if err == nil || !strings.Contains(err.Error(), "rolled back") {
		t.Fatalf("applyReleasePlan() error = %v", err)
	}
	assertUpdaterTestContent(t, filepath.Join(plan.BundlePath, "Contents", "Info.plist"), "old-plist")
	assertUpdaterTestContent(t, plan.ExecutablePath, "old-binary")
}

func TestValidateReleaseApplyPlanRejectsUnsafeAppBundle(t *testing.T) {
	cases := map[string]func(*releaseApplyPlan){
		"bundle outside install root": func(p *releaseApplyPlan) { p.BundlePath = filepath.Join(t.TempDir(), "Diana.app") },
		"not an app":                  func(p *releaseApplyPlan) { p.BundlePath = filepath.Join(p.InstallRoot, "Diana") },
		"staged bundle outside work":  func(p *releaseApplyPlan) { p.StagedBundle = filepath.Join(t.TempDir(), "Diana.app") },
		"executable outside bundle":   func(p *releaseApplyPlan) { p.ExecutablePath = filepath.Join(p.InstallRoot, "diana") },
		"helper outside work":         func(p *releaseApplyPlan) { p.HelperPath = filepath.Join(t.TempDir(), "helper") },
	}
	for name, mutate := range cases {
		plan := appBundleApplyFixture(t)
		mutate(&plan)
		if err := validateReleaseApplyPlan(plan); err == nil {
			t.Errorf("%s: plan accepted", name)
		}
	}
}

func TestExtractZipRejectsUnsafeEntries(t *testing.T) {
	cases := map[string][]zipFixtureEntry{
		"traversal": {{name: "../escape", content: "x", mode: 0o644}},
		"absolute":  {{name: "/etc/escape", content: "x", mode: 0o644}},
		"symlink":   {{name: "Diana.app/Contents/MacOS/link", content: "/bin/sh", mode: os.ModeSymlink | 0o777}},
	}
	for name, entries := range cases {
		archive := filepath.Join(t.TempDir(), "package.zip")
		if err := os.WriteFile(archive, appZipFixture(t, entries), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := extractZip(archive, t.TempDir()); !errors.Is(err, ErrInvalidReleaseArchive) {
			t.Errorf("%s: extractZip error = %v, want ErrInvalidReleaseArchive", name, err)
		}
	}
}

func TestAppZipRuleNeedsBinaryInsideBundle(t *testing.T) {
	for _, binary := range []string{"diana", "Diana.app/diana", "Diana/Contents/MacOS/diana"} {
		if _, err := appZipBundleName(binary); err == nil {
			t.Errorf("binary %q accepted", binary)
		}
	}
	if name, err := appZipBundleName("Diana.app/Contents/MacOS/diana"); err != nil || name != "Diana.app" {
		t.Fatalf("appZipBundleName = %q, %v", name, err)
	}
}
