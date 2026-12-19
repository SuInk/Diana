// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package updater

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

var errReleaseUpdateRolledBack = errors.New("updater: release update was rolled back")

type releaseApplyFile struct {
	Target string `json:"target"`
	Staged string `json:"staged"`
}

type releaseApplyPlan struct {
	Schema         int    `json:"schema"`
	ParentPID      int    `json:"parent_pid"`
	CurrentVersion string `json:"current_version"`
	TargetVersion  string `json:"target_version"`
	InstallRoot    string `json:"install_root"`
	// UpdatesRoot 是这次更新的工作目录。旧版本写下的计划里没有这个字段，
	// 由 updatesDir 回落到安装目录下的老路径。
	UpdatesRoot      string   `json:"updates_root,omitempty"`
	WorkRoot         string   `json:"work_root"`
	BackupRoot       string   `json:"backup_root"`
	ExecutablePath   string   `json:"executable_path"`
	StagedExecutable string   `json:"staged_executable"`
	DatabasePath     string   `json:"database_path"`
	HealthURL        string   `json:"health_url"`
	WorkingDir       string   `json:"working_dir"`
	Arguments        []string `json:"arguments,omitempty"`
	// Supervisor 记录旧进程是否由 launchd/systemd 托管。托管时重启交给管理器，
	// 更新器自己再启动一次就会和管理器抢端口。
	Supervisor    serviceSupervisor  `json:"supervisor,omitempty"`
	OptionalFiles []releaseApplyFile `json:"optional_files,omitempty"`
	LogPath       string             `json:"log_path"`
	// RenamedExecutable 不为空时这次更新顺带改程序名：新程序装到这里，旧路径留
	// 兼容软链接，Launchers 里的启动入口把旧名字换成新名字。见 release_rename.go。
	RenamedExecutable string   `json:"renamed_executable,omitempty"`
	Launchers         []string `json:"launchers,omitempty"`
	// BundlePath 不为空时整个 macOS .app 换成 StagedBundle（app.zip 的更新）。
	// ExecutablePath 指向换好之后 bundle 里的程序。
	BundlePath   string `json:"bundle_path,omitempty"`
	StagedBundle string `json:"staged_bundle,omitempty"`
	// HelperPath 是更新助手的位置。旧计划没有这个字段，助手在 WorkRoot 下的固定名字。
	HelperPath string `json:"helper_path,omitempty"`
}

type releaseUpdateState struct {
	TargetVersion  string    `json:"target_version"`
	Previous       string    `json:"previous_version,omitempty"`
	Status         string    `json:"status"`
	FailureCount   int       `json:"failure_count,omitempty"`
	BackupRoot     string    `json:"backup_root,omitempty"`
	DatabaseBackup string    `json:"database_backup,omitempty"`
	CleanupError   string    `json:"cleanup_error,omitempty"`
	Error          string    `json:"error,omitempty"`
	At             time.Time `json:"at"`
}

type releaseManagedProcess interface {
	Stop() error
	Release() error
}

type commandManagedProcess struct {
	cmd *exec.Cmd
}

func (p *commandManagedProcess) Stop() error {
	if p == nil || p.cmd == nil || p.cmd.Process == nil {
		return nil
	}
	killErr := p.cmd.Process.Kill()
	waitErr := p.cmd.Wait()
	if killErr != nil && !errors.Is(killErr, os.ErrProcessDone) {
		return killErr
	}
	if waitErr != nil {
		var exitErr *exec.ExitError
		if !errors.As(waitErr, &exitErr) {
			return waitErr
		}
	}
	return nil
}

func (p *commandManagedProcess) Release() error {
	if p == nil || p.cmd == nil || p.cmd.Process == nil {
		return nil
	}
	return p.cmd.Process.Release()
}

type releaseApplyHooks struct {
	waitForParent  func(pid int, timeout time.Duration) error
	launch         func(releaseApplyPlan) (releaseManagedProcess, error)
	health         func(context.Context, string) error
	restartService func(serviceSupervisor) error
}

func defaultReleaseApplyHooks() releaseApplyHooks {
	return releaseApplyHooks{
		waitForParent:  waitForUpdateParentExit,
		launch:         launchReleaseProcess,
		health:         waitForReleaseHealth,
		restartService: restartSupervisedService,
	}
}

// startReleaseInstance 把「让服务重新跑起来」这件事收敛到一个地方。
//
// 被 launchd/systemd 托管时，管理器已经在旧进程退出的瞬间把服务拉起来了
// （那时文件还没换，跑的仍是旧版本）。这里换完文件后请管理器再重启一次，
// 由它串行地停旧起新；更新器自己绝不能再 exec 一个实例出来，否则两边
// 抢 127.0.0.1 的监听端口，后启动的直接 address already in use 退出。
func startReleaseInstance(plan releaseApplyPlan, hooks releaseApplyHooks) (releaseManagedProcess, error) {
	if !plan.Supervisor.Managed() {
		return hooks.launch(plan)
	}
	if hooks.restartService == nil {
		return nil, errors.New("updater: missing service restart hook")
	}
	if err := hooks.restartService(plan.Supervisor); err != nil {
		return nil, fmt.Errorf("restart %s service: %w", plan.Supervisor, err)
	}
	return supervisedProcess{}, nil
}

// RunReleaseApplyHelper executes the internal post-shutdown update handoff.
// It is called by cmd/webui before normal application initialization.
func RunReleaseApplyHelper(planPath string) error {
	plan, err := readReleaseApplyPlan(planPath)
	if err != nil {
		return err
	}
	if err := validateReleaseApplyPlan(plan); err != nil {
		return err
	}
	return runReleaseApplyHelper(plan, defaultReleaseApplyHooks())
}

// runReleaseApplyHelper 在安装锁里执行一份计划。拿不到锁说明另一个助手正在
// 装：这一份不碰程序和数据库、不写更新状态，只清掉自己的暂存目录退出，
// 重启和健康检查由正在装的那个助手负责。
func runReleaseApplyHelper(plan releaseApplyPlan, hooks releaseApplyHooks) error {
	lock, err := acquireReleaseApplyLock(plan.updatesDir(), releaseApplyLockWait)
	if err != nil {
		if errors.Is(err, errReleaseApplyLocked) {
			_ = os.RemoveAll(plan.WorkRoot)
		}
		return fmt.Errorf("lock release update: %w", err)
	}
	defer lock.release()
	defer finishReleaseHandoff(plan)
	if err := applyReleasePlan(plan, hooks); err != nil {
		if !errors.Is(err, errReleaseUpdateRolledBack) {
			_ = writeReleaseState(plan, releaseUpdateState{
				TargetVersion: plan.TargetVersion,
				Previous:      plan.CurrentVersion,
				Status:        "failed",
				BackupRoot:    plan.BackupRoot,
				Error:         err.Error(),
				At:            time.Now(),
			})
		}
		return err
	}
	return nil
}

func readReleaseApplyPlan(path string) (releaseApplyPlan, error) {
	var plan releaseApplyPlan
	file, err := os.Open(path)
	if err != nil {
		return plan, err
	}
	defer file.Close()
	decoder := json.NewDecoder(io.LimitReader(file, maxChecksumBytes))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&plan); err != nil {
		return plan, fmt.Errorf("decode release update plan: %w", err)
	}
	return plan, nil
}

func (plan releaseApplyPlan) updatesDir() string {
	if root := strings.TrimSpace(plan.UpdatesRoot); root != "" {
		return root
	}
	return filepath.Join(plan.InstallRoot, ".diana-updates")
}

func validateReleaseApplyPlan(plan releaseApplyPlan) error {
	if plan.Schema != 1 || plan.ParentPID <= 0 {
		return errors.New("updater: invalid release update plan header")
	}
	for name, path := range map[string]string{
		"install root":      plan.InstallRoot,
		"work root":         plan.WorkRoot,
		"backup root":       plan.BackupRoot,
		"executable":        plan.ExecutablePath,
		"staged executable": plan.StagedExecutable,
		"database":          plan.DatabasePath,
		"working directory": plan.WorkingDir,
		"log":               plan.LogPath,
	} {
		if strings.TrimSpace(path) == "" || !filepath.IsAbs(path) {
			return fmt.Errorf("updater: %s path is not absolute", name)
		}
	}
	updatesRoot := plan.updatesDir()
	if !filepath.IsAbs(updatesRoot) {
		return errors.New("updater: update workspace path is not absolute")
	}
	if !pathWithin(updatesRoot, plan.WorkRoot) || !pathWithin(filepath.Join(updatesRoot, "backups"), plan.BackupRoot) {
		return errors.New("updater: update workspace escapes the install root")
	}
	if !pathWithin(plan.InstallRoot, plan.ExecutablePath) {
		return errors.New("updater: package target escapes the install root")
	}
	if !pathWithin(plan.WorkRoot, plan.StagedExecutable) {
		return errors.New("updater: staged package escapes the update workspace")
	}
	if !validReleaseHealthURL(plan.HealthURL) {
		return errors.New("updater: health-check URL must target loopback HTTP")
	}
	for _, file := range plan.OptionalFiles {
		if !pathWithin(plan.InstallRoot, file.Target) || !pathWithin(plan.WorkRoot, file.Staged) {
			return errors.New("updater: optional package file escapes an allowed root")
		}
	}
	if plan.HelperPath != "" && !pathWithin(plan.WorkRoot, plan.HelperPath) {
		return errors.New("updater: update helper escapes the update workspace")
	}
	if plan.BundlePath != "" || plan.StagedBundle != "" {
		if !strings.EqualFold(filepath.Ext(plan.BundlePath), ".app") || !pathWithin(plan.InstallRoot, plan.BundlePath) {
			return errors.New("updater: app bundle escapes the install root")
		}
		if !pathWithin(plan.BundlePath, plan.ExecutablePath) {
			return errors.New("updater: executable is not inside the app bundle")
		}
		if !pathWithin(plan.WorkRoot, plan.StagedBundle) || !pathWithin(plan.StagedBundle, plan.StagedExecutable) {
			return errors.New("updater: staged app bundle escapes the update workspace")
		}
		if plan.RenamedExecutable != "" {
			return errors.New("updater: app bundle updates do not rename the program")
		}
	}
	if err := validateServiceSupervisor(plan.Supervisor); err != nil {
		return err
	}
	return validateRenamePlan(plan)
}

func applyReleasePlan(plan releaseApplyPlan, hooks releaseApplyHooks) error {
	if hooks.waitForParent == nil || hooks.launch == nil || hooks.health == nil {
		return errors.New("updater: incomplete release apply hooks")
	}
	if err := hooks.waitForParent(plan.ParentPID, 15*time.Second); err != nil {
		return fmt.Errorf("wait for old Diana process: %w", err)
	}
	backupsRoot := filepath.Dir(plan.BackupRoot)
	// Make room for this attempt's backup within the retention limits. Do not
	// start another copy if deleting an older backup fails (for example because
	// of permissions).
	if err := pruneReleaseBackups(backupsRoot, releaseBackupMaxCount-1, time.Now()); err != nil {
		return restartPreviousRelease(plan, hooks, fmt.Errorf("remove previous update backups: %w", err), "")
	}
	if err := os.MkdirAll(plan.BackupRoot, 0o700); err != nil {
		return restartPreviousRelease(plan, hooks, fmt.Errorf("create update backup: %w", err), "")
	}
	if err := writePrivateJSON(filepath.Join(plan.BackupRoot, "apply-plan.json"), plan); err != nil {
		return restartPreviousRelease(plan, hooks, fmt.Errorf("record update backup plan: %w", err), "")
	}
	databaseBackup, err := backupReleaseDatabase(plan.DatabasePath, plan.BackupRoot)
	if err != nil {
		return restartPreviousRelease(plan, hooks, fmt.Errorf("backup SQLite database: %w", err), "")
	}

	// 改名时新程序装到新名字上，之后的重签、启动都对着它。
	launchPlan := plan
	if plan.RenamedExecutable != "" {
		launchPlan.ExecutablePath = plan.RenamedExecutable
	}
	files := []releaseApplyFile{
		{Target: launchPlan.ExecutablePath, Staged: plan.StagedExecutable},
	}
	if plan.BundlePath != "" {
		// 整个 .app 换：签名封印的是整个 bundle，只换程序会让签名失效。
		files[0] = releaseApplyFile{Target: plan.BundlePath, Staged: plan.StagedBundle}
	}
	files = append(files, plan.OptionalFiles...)
	switched, err := switchReleaseFiles(plan.InstallRoot, plan.BackupRoot, files)
	if err != nil {
		return rollbackReleasePlan(plan, hooks, switched, databaseBackup, fmt.Errorf("switch release files: %w", err))
	}
	if plan.RenamedExecutable != "" {
		renamed, err := applyRename(plan)
		switched = append(switched, renamed...)
		if err != nil {
			return rollbackReleasePlan(plan, hooks, switched, databaseBackup, fmt.Errorf("rename program: %w", err))
		}
	}
	// 新二进制刚落地，签名还是 Release 里的样子（CI 产物根本没签）。先按固定
	// identifier 重签再启动，否则 macOS 会把它当成一个全新程序重新登记，隐私
	// 列表里多出一条同名 Diana，之前给过的授权也全部作废。签不上不算更新失败：
	// 顶多是授权要重点一次，回滚反而让用户彻底升不上去。
	if err := restoreMacOSIdentity(launchPlan.ExecutablePath); err != nil {
		log.Printf("updater: restore macOS code identity: %v", err)
	}

	process, err := startReleaseInstance(launchPlan, hooks)
	if err != nil {
		return rollbackReleasePlan(plan, hooks, switched, databaseBackup, fmt.Errorf("start updated Diana: %w", err))
	}
	healthCtx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	healthErr := hooks.health(healthCtx, plan.HealthURL)
	cancel()
	if healthErr == nil {
		if err := process.Release(); err != nil {
			return fmt.Errorf("release updated process: %w", err)
		}
		state := releaseUpdateState{
			TargetVersion:  plan.TargetVersion,
			Previous:       plan.CurrentVersion,
			Status:         "healthy",
			BackupRoot:     plan.BackupRoot,
			DatabaseBackup: databaseBackup,
			At:             time.Now(),
		}
		// The database backup stays within the retention limits so data can
		// still be recovered if the new version turns out to have mangled it.
		// Only the replaced program files are dropped.
		if err := os.RemoveAll(filepath.Join(plan.BackupRoot, "package")); err != nil {
			// A cleanup failure must not roll back a healthy installation.
			state.CleanupError = err.Error()
			log.Printf("updater: updated Diana is healthy but backup cleanup failed: %v", err)
		}
		if err := writeReleaseState(plan, state); err != nil {
			log.Printf("updater: record healthy update state: %v", err)
		}
		_ = os.RemoveAll(plan.WorkRoot)
		return nil
	}

	rollbackReason := fmt.Errorf("updated Diana failed health check: %w", healthErr)
	if stopErr := process.Stop(); stopErr != nil {
		rollbackReason = fmt.Errorf("%v; stop updated process: %w", rollbackReason, stopErr)
	}
	return rollbackReleasePlan(plan, hooks, switched, databaseBackup, rollbackReason)
}

func rollbackReleasePlan(plan releaseApplyPlan, hooks releaseApplyHooks, switched []switchedReleaseFile, databaseBackup string, reason error) error {
	rollbackErr := restoreReleaseFiles(switched)
	databaseErr := restoreReleaseDatabase(plan.DatabasePath, databaseBackup)
	if rollbackErr != nil || databaseErr != nil {
		return fmt.Errorf("%v; rollback files: %v; rollback database: %v", reason, rollbackErr, databaseErr)
	}
	return restartPreviousRelease(plan, hooks, reason, databaseBackup)
}

func restartPreviousRelease(plan releaseApplyPlan, hooks releaseApplyHooks, reason error, databaseBackup string) error {
	oldProcess, launchErr := startReleaseInstance(plan, hooks)
	if launchErr != nil {
		return fmt.Errorf("%v; old version restore launch failed: %w", reason, launchErr)
	}
	rollbackHealthCtx, rollbackCancel := context.WithTimeout(context.Background(), 30*time.Second)
	rollbackHealthErr := hooks.health(rollbackHealthCtx, plan.HealthURL)
	rollbackCancel()
	if rollbackHealthErr != nil {
		_ = oldProcess.Stop()
		return fmt.Errorf("%v; restored version also failed health check: %w", reason, rollbackHealthErr)
	}
	if err := oldProcess.Release(); err != nil {
		return err
	}
	_ = writeReleaseState(plan, releaseUpdateState{
		TargetVersion:  plan.TargetVersion,
		Previous:       plan.CurrentVersion,
		Status:         "rolled_back",
		BackupRoot:     plan.BackupRoot,
		DatabaseBackup: databaseBackup,
		Error:          reason.Error(),
		At:             time.Now(),
	})
	_ = os.RemoveAll(plan.WorkRoot)
	return fmt.Errorf("%w: %v", errReleaseUpdateRolledBack, reason)
}

type switchedReleaseFile struct {
	target      string
	backup      string
	hadPrevious bool
}

func switchReleaseFiles(installRoot, backupRoot string, files []releaseApplyFile) ([]switchedReleaseFile, error) {
	switched := make([]switchedReleaseFile, 0, len(files))
	for _, file := range files {
		if _, err := os.Stat(file.Staged); err != nil {
			return switched, err
		}
		relative, err := filepath.Rel(installRoot, file.Target)
		if err != nil || relative == "." || strings.HasPrefix(relative, "..") {
			return switched, errors.New("updater: invalid package target")
		}
		backup := filepath.Join(backupRoot, "package", relative)
		if err := os.MkdirAll(filepath.Dir(backup), 0o700); err != nil {
			return switched, err
		}
		entry := switchedReleaseFile{target: file.Target, backup: backup}
		if _, err := os.Stat(file.Target); err == nil {
			if err := os.Rename(file.Target, backup); err != nil {
				return switched, err
			}
			entry.hadPrevious = true
		} else if !errors.Is(err, os.ErrNotExist) {
			return switched, err
		}
		switched = append(switched, entry)
		if err := os.MkdirAll(filepath.Dir(file.Target), 0o755); err != nil {
			return switched, err
		}
		if err := os.Rename(file.Staged, file.Target); err != nil {
			return switched, err
		}
	}
	return switched, nil
}

func restoreReleaseFiles(switched []switchedReleaseFile) error {
	var failures []string
	for index := len(switched) - 1; index >= 0; index-- {
		entry := switched[index]
		if err := os.RemoveAll(entry.target); err != nil {
			failures = append(failures, err.Error())
			continue
		}
		if entry.hadPrevious {
			if err := os.MkdirAll(filepath.Dir(entry.target), 0o755); err != nil {
				failures = append(failures, err.Error())
				continue
			}
			if err := os.Rename(entry.backup, entry.target); err != nil {
				failures = append(failures, err.Error())
			}
		}
	}
	if len(failures) > 0 {
		return errors.New(strings.Join(failures, "; "))
	}
	return nil
}

func backupReleaseDatabase(databasePath, backupRoot string) (string, error) {
	backupDir := filepath.Join(backupRoot, "database")
	if err := os.MkdirAll(backupDir, 0o700); err != nil {
		return "", err
	}
	if !regularFileExists(databasePath) {
		return "", fmt.Errorf("database %s does not exist", databasePath)
	}
	mainBackup := filepath.Join(backupDir, filepath.Base(databasePath))
	if err := SnapshotDatabase(context.Background(), databasePath, mainBackup); err == nil {
		return mainBackup, nil
	} else {
		// 快照做不出来（库损坏、只读打开失败等）时退回逐文件复制，备份能力不比
		// 原来差。
		log.Printf("updater: SQLite snapshot failed, copying database files instead: %v", err)
	}
	mainBackup = ""
	for _, suffix := range []string{"", "-wal", "-shm"} {
		source := databasePath + suffix
		if !regularFileExists(source) {
			continue
		}
		target := filepath.Join(backupDir, filepath.Base(databasePath)+suffix)
		if err := copyRegularFile(source, target, 0); err != nil {
			return "", err
		}
		if suffix == "" {
			mainBackup = target
		}
	}
	if mainBackup == "" {
		return "", fmt.Errorf("database %s does not exist", databasePath)
	}
	return mainBackup, nil
}

func restoreReleaseDatabase(databasePath, mainBackup string) error {
	if strings.TrimSpace(mainBackup) == "" {
		return errors.New("updater: database backup path is empty")
	}
	backupDir := filepath.Dir(mainBackup)
	for _, suffix := range []string{"", "-wal", "-shm"} {
		if err := os.Remove(databasePath + suffix); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		backup := filepath.Join(backupDir, filepath.Base(databasePath)+suffix)
		if regularFileExists(backup) {
			if err := copyRegularFile(backup, databasePath+suffix, 0); err != nil {
				return err
			}
		}
	}
	return nil
}

func copyRegularFile(source, target string, forcedMode os.FileMode) error {
	input, err := os.Open(source)
	if err != nil {
		return err
	}
	defer input.Close()
	info, err := input.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("updater: %s is not a regular file", source)
	}
	mode := info.Mode().Perm()
	if forcedMode != 0 {
		mode = forcedMode
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		return err
	}
	output, err := os.CreateTemp(filepath.Dir(target), ".diana-copy-*")
	if err != nil {
		return err
	}
	temporaryPath := output.Name()
	defer os.Remove(temporaryPath)
	if err := output.Chmod(mode); err != nil {
		_ = output.Close()
		return err
	}
	_, copyErr := io.Copy(output, input)
	syncErr := output.Sync()
	closeErr := output.Close()
	if copyErr != nil {
		return copyErr
	}
	if syncErr != nil {
		return syncErr
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(temporaryPath, target)
}

func launchReleaseProcess(plan releaseApplyPlan) (releaseManagedProcess, error) {
	logFile, err := os.OpenFile(plan.LogPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(plan.ExecutablePath, plan.Arguments...)
	cmd.Dir = plan.WorkingDir
	cmd.Env = os.Environ()
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	configureDetachedProcess(cmd)
	if err := cmd.Start(); err != nil {
		_ = logFile.Close()
		return nil, err
	}
	_ = logFile.Close()
	return &commandManagedProcess{cmd: cmd}, nil
}

func waitForReleaseHealth(ctx context.Context, healthURL string) error {
	client := &http.Client{Timeout: 2 * time.Second}
	ticker := time.NewTicker(350 * time.Millisecond)
	defer ticker.Stop()
	var lastErr error
	for {
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, healthURL, nil)
		if err != nil {
			return err
		}
		response, err := client.Do(request)
		if err == nil {
			var payload struct {
				Status string `json:"status"`
			}
			decodeErr := json.NewDecoder(io.LimitReader(response.Body, 64<<10)).Decode(&payload)
			_ = response.Body.Close()
			if response.StatusCode == http.StatusOK && decodeErr == nil && payload.Status == "ok" {
				return nil
			}
			lastErr = fmt.Errorf("health HTTP %d", response.StatusCode)
			if decodeErr != nil {
				lastErr = decodeErr
			}
		} else {
			lastErr = err
		}
		select {
		case <-ctx.Done():
			if lastErr == nil {
				lastErr = ctx.Err()
			}
			return lastErr
		case <-ticker.C:
		}
	}
}

func validReleaseHealthURL(raw string) bool {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || parsed.Hostname() == "" || parsed.User != nil {
		return false
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return false
	}
	host := parsed.Hostname()
	return strings.EqualFold(host, "localhost") || net.ParseIP(host).IsLoopback()
}

func writeReleaseState(plan releaseApplyPlan, state releaseUpdateState) error {
	previous, ok := readReleaseState(plan.updatesDir())
	sameTarget := ok && previous.TargetVersion == state.TargetVersion
	switch state.Status {
	case "failed", "rolled_back":
		state.FailureCount = 1
		if sameTarget {
			state.FailureCount += previous.FailureCount
		}
	case "downloaded":
		if sameTarget {
			state.FailureCount = previous.FailureCount
		}
	}
	return writePrivateJSON(filepath.Join(plan.updatesDir(), "last-update.json"), state)
}

func readReleaseState(updatesRoot string) (releaseUpdateState, bool) {
	var state releaseUpdateState
	file, err := os.Open(filepath.Join(updatesRoot, "last-update.json"))
	if err != nil {
		return state, false
	}
	defer file.Close()
	if err := json.NewDecoder(io.LimitReader(file, maxChecksumBytes)).Decode(&state); err != nil {
		return releaseUpdateState{}, false
	}
	return state, true
}

const (
	// Update backups, including the database copy, are kept for this long
	// after the update, and never more than releaseBackupMaxCount at a time.
	// Each one holds a full database copy, which on long-running deployments
	// runs to several GB, and canary installs update several times a day: two
	// copies (this update's and the previous one) are enough to roll back.
	releaseBackupRetention  = 3 * 24 * time.Hour
	releaseBackupMaxCount   = 2
	releaseBackupTimeLayout = "20060102T150405Z"
)

// pruneReleaseBackups removes backups older than releaseBackupRetention, then
// the oldest remaining ones until at most keep are left. Backup directories
// are named after their UTC creation time; a directory whose name does not
// start with such a timestamp is treated as expired.
func pruneReleaseBackups(backupsRoot string, keep int, now time.Time) error {
	entries, err := os.ReadDir(backupsRoot)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	cutoff := now.Add(-releaseBackupRetention)
	kept := make([]string, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		name := entry.Name()
		if createdAt, ok := releaseBackupTime(name); ok && !createdAt.Before(cutoff) {
			kept = append(kept, name)
			continue
		}
		if err := os.RemoveAll(filepath.Join(backupsRoot, name)); err != nil {
			return err
		}
	}
	// The fixed-width timestamp prefix sorts chronologically.
	sort.Strings(kept)
	for len(kept) > keep {
		if err := os.RemoveAll(filepath.Join(backupsRoot, kept[0])); err != nil {
			return err
		}
		kept = kept[1:]
	}
	return nil
}

func releaseBackupTime(name string) (time.Time, bool) {
	if len(name) < len(releaseBackupTimeLayout) {
		return time.Time{}, false
	}
	createdAt, err := time.Parse(releaseBackupTimeLayout, name[:len(releaseBackupTimeLayout)])
	return createdAt, err == nil
}
