// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package updater

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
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
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/SuInk/diana/model/ghmirror"
)

var (
	ErrReleaseUpdateUnsupported = errors.New("updater: release package self-update is not supported by this deployment")
	ErrReleaseAssetMissing      = errors.New("updater: release package asset is missing")
	ErrChecksumMissing          = errors.New("updater: SHA-256 checksum is missing")
	ErrChecksumMismatch         = errors.New("updater: release package SHA-256 mismatch")
	ErrInvalidReleaseArchive    = errors.New("updater: invalid release package archive")
)

const (
	InternalReleaseApplyCommand = "__diana_apply_release"
	maxChecksumBytes            = 1 << 20
	maxReleasePackageBytes      = 512 << 20
	maxExtractedPackageBytes    = 1 << 30
	maxExtractedPackageFiles    = 20_000
)

// ReleaseAsset describes one downloadable GitHub Release asset.
type ReleaseAsset struct {
	Name string
	URL  string
	Size int64
}

// ReleasePackage contains the platform package and how to verify it.
type ReleasePackage struct {
	Tag     string
	Archive ReleaseAsset
	// SHA256 是 latest.json 里写好的包摘要。为空时（较早的版本）下载 Checksums
	// 指向的 sha256sum 格式清单再从里面查。
	SHA256    string
	Checksums ReleaseAsset
	// Format、Binary、InstallAs 来自 latest.json 的平台规则：包是什么格式（exe 或
	// tar.gz）、程序在包里的路径、装好后叫什么。都为空时按 ExpectedReleaseAssetName
	// 的命名约定推，所以只要清单写对，以后换包名、换格式不用再改更新器。
	Format    string
	Binary    string
	InstallAs string
}

// resolvedReleasePackage 是按清单规则或命名约定补齐后的下载规则。
type resolvedReleasePackage struct {
	format string
	binary string
	digest string // 清单直接给的摘要；为空时去校验文件里查
	// installAs 不为空表示这个版本给程序改了名，见 release_rename.go。
	installAs string
}

func (u *ReleasePackageUpdater) resolvePackage(release ReleasePackage) (resolvedReleasePackage, error) {
	assetName := release.Archive.Name
	if !safeReleaseFileName(assetName) || strings.TrimSpace(release.Archive.URL) == "" {
		return resolvedReleasePackage{}, fmt.Errorf("%w: %s", ErrReleaseAssetMissing, u.assetName)
	}
	rule, err := u.resolvePackageFormat(release)
	if err != nil {
		return resolvedReleasePackage{}, err
	}
	if digest := strings.ToLower(strings.TrimSpace(release.SHA256)); digest != "" {
		if decoded, err := hex.DecodeString(digest); err != nil || len(decoded) != sha256.Size {
			return resolvedReleasePackage{}, fmt.Errorf("%w: invalid digest for %s", ErrChecksumMissing, assetName)
		}
		rule.digest = digest
		return rule, nil
	}
	if !safeReleaseFileName(release.Checksums.Name) || !validReleaseDownloadURL(release.Checksums.URL) {
		return resolvedReleasePackage{}, ErrChecksumMissing
	}
	return rule, nil
}

// SupportedPackageFormat 说明这个更新器认不认得清单里的包格式。同一平台在清单里
// 可以列好几条规则：旧更新器只取第一条，新更新器取最后一条认得的，换格式时旧包
// 排前面、新包排后面，两边都能升级。
func SupportedPackageFormat(format string) bool {
	return format == "exe" || format == "tar.gz" || format == formatAppZip
}

func (u *ReleasePackageUpdater) resolvePackageFormat(release ReleasePackage) (resolvedReleasePackage, error) {
	assetName := release.Archive.Name
	if release.Format == "" {
		if assetName != u.assetName {
			return resolvedReleasePackage{}, fmt.Errorf("%w: %s", ErrReleaseAssetMissing, u.assetName)
		}
		if strings.HasSuffix(assetName, ".exe") {
			return resolvedReleasePackage{format: "exe"}, nil
		}
		return resolvedReleasePackage{format: "tar.gz", binary: releasePackageDirectory(assetName) + "/" + u.binaryName}, nil
	}
	var installAs string
	if name := strings.TrimSpace(release.InstallAs); name != "" && name != u.binaryName {
		if !validInstallName(u.goos, name) {
			return resolvedReleasePackage{}, fmt.Errorf("%w: invalid install_as %q", ErrInvalidReleaseArchive, name)
		}
		installAs = name
	}
	switch release.Format {
	case "exe":
		return resolvedReleasePackage{format: "exe", installAs: installAs}, nil
	case "tar.gz":
		if _, err := safeArchiveDestination(string(filepath.Separator), release.Binary); err != nil {
			return resolvedReleasePackage{}, err
		}
		return resolvedReleasePackage{format: "tar.gz", binary: release.Binary, installAs: installAs}, nil
	case formatAppZip:
		if _, err := safeArchiveDestination(string(filepath.Separator), release.Binary); err != nil {
			return resolvedReleasePackage{}, err
		}
		if _, err := appZipBundleName(release.Binary); err != nil {
			return resolvedReleasePackage{}, err
		}
		// 整个 .app 一起换时程序名跟着 bundle 走，不需要改名迁移。
		if u.bundlePath != "" {
			installAs = ""
		}
		return resolvedReleasePackage{format: formatAppZip, binary: release.Binary, installAs: installAs}, nil
	default:
		return resolvedReleasePackage{}, fmt.Errorf("%w: unsupported package format %q", ErrInvalidReleaseArchive, release.Format)
	}
}

func safeReleaseFileName(name string) bool {
	name = strings.TrimSpace(name)
	return name != "" && name != "." && name != ".." && !strings.ContainsAny(name, `/\`)
}

type UpdatePolicy struct {
	Channel      string `json:"channel"`
	AutoDownload bool   `json:"auto_download"`
	AutoInstall  bool   `json:"auto_install"`
	// DockerAutoInstall is separate so a policy saved by a package deployment
	// cannot silently start recreating Docker containers after migration.
	DockerAutoInstall bool `json:"docker_auto_install"`
	// GitHubMirror 是下载加速策略：auto（实测挑线路）、direct（始终直连），
	// 或者一条具体的镜像地址。空值按 auto 处理，老配置升级上来不用迁移。
	GitHubMirror string `json:"github_mirror,omitempty"`
}

func DefaultUpdatePolicy() UpdatePolicy {
	return UpdatePolicy{Channel: "release", AutoDownload: true, AutoInstall: false, GitHubMirror: ghmirror.ModeDirect}
}

type pendingReleaseUpdate struct {
	Schema        int       `json:"schema"`
	TargetVersion string    `json:"target_version"`
	PlanPath      string    `json:"plan_path"`
	DownloadedAt  time.Time `json:"downloaded_at"`
}

// ReleasePackageOptions describes the currently running complete Release package.
type ReleasePackageOptions struct {
	CurrentVersion string
	Executable     string
	DatabasePath   string
	HealthURL      string
	WorkingDir     string
	Arguments      []string
	HTTPClient     *http.Client
	// UpdatesDir 覆盖更新工作目录。留空时跟随数据目录（SQLite 所在目录），
	// 只读根文件系统或数据目录不可写的部署可以用它指到别处。
	UpdatesDir string
	Shutdown   func()
	Disable    bool
	// Container 表示运行在 Docker 镜像里。镜像的目录布局和完整包一样，但 /app
	// 对运行用户只读、重建容器也会丢掉替换结果，升级只能靠拉新镜像。
	Container bool
	// Mirror 在直连 GitHub 慢或不通时给下载地址套一层加速前缀；nil 表示始终直连。
	Mirror MirrorResolver

	// PlatformOS, PlatformArch, and HelperStarter are test seams. Production
	// callers leave them empty.
	PlatformOS    string
	PlatformArch  string
	HelperStarter func(executable, planPath, logPath string) error
}

// MirrorResolver 决定这次下载走哪条线路。probeURL 是即将下载的地址，
// 返回空字符串表示直连。
type MirrorResolver interface {
	Base(ctx context.Context, probeURL string) string
}

// ReleasePackageUpdater downloads and stages complete Release packages. A
// detached copy of the running executable performs the actual switch after
// the HTTP response has been returned and the old process has shut down.
type ReleasePackageUpdater struct {
	currentVersion string
	executable     string
	goos           string
	databasePath   string
	healthURL      string
	workingDir     string
	arguments      []string
	installRoot    string
	// bundlePath 不为空表示程序装在 macOS 的 .app 里：app.zip 的更新整个替换它，
	// installRoot 是它所在的目录。
	bundlePath     string
	updatesRoot    string
	assetName      string
	binaryName     string
	httpClient     *http.Client
	mirror         MirrorResolver
	shutdown       func()
	startHelper    func(executable, planPath, logPath string) error
	supported      bool
	unsupportedWhy string

	operationMu     sync.Mutex
	handoffStarted  bool
	progressMu      sync.RWMutex
	operationActive bool
	progress        releaseDownloadProgress
}

type releaseDownloadProgress struct {
	phase string
	done  int64
	total int64
}

func (u *ReleasePackageUpdater) setProgress(phase string, done, total int64) {
	u.progressMu.Lock()
	u.progress = releaseDownloadProgress{phase: phase, done: done, total: total}
	u.progressMu.Unlock()
}

func (u *ReleasePackageUpdater) beginOperation() bool {
	if !u.operationMu.TryLock() {
		return false
	}
	u.progressMu.Lock()
	u.operationActive = true
	u.progressMu.Unlock()
	return true
}

func (u *ReleasePackageUpdater) endOperation() {
	u.progressMu.Lock()
	u.operationActive = false
	u.progressMu.Unlock()
	u.operationMu.Unlock()
}

// ExpectedReleaseAssetName returns the release asset for a platform. Windows
// ships the program itself as an .exe; the other platforms ship a .tar.gz with
// run.sh and uninstall.sh beside it.
func ExpectedReleaseAssetName(goos, goarch string) string {
	packageOS := strings.TrimSpace(goos)
	if packageOS == "darwin" {
		packageOS = "macos"
	}
	base := "diana-" + packageOS + "-" + strings.TrimSpace(goarch)
	if goos == "windows" {
		return base + ".exe"
	}
	return base + ".tar.gz"
}

func expectedReleaseBinaryName(goos, _ string) string {
	name := "diana"
	if goos == "windows" {
		name += ".exe"
	}
	return name
}

func isAcceptedReleaseBinaryName(base, goos string) bool {
	if base == expectedReleaseBinaryName(goos, "") {
		return true
	}
	legacy := "diana-webui"
	if goos == "windows" {
		legacy += ".exe"
	}
	return base == legacy
}

// resolveUpdatesRoot 选出更新工作目录。容器里 /app 通常对运行用户只读，而数据
// 目录本来就是挂进来的可写卷，所以默认跟着数据库走；没有数据库（不支持更新的
// 部署）时才退回安装目录，保持宿主机部署的老路径不变。
func resolveUpdatesRoot(override, databasePath, installRoot string) (string, error) {
	if override = strings.TrimSpace(override); override != "" {
		return filepath.Abs(override)
	}
	if databasePath != "" {
		return filepath.Join(filepath.Dir(databasePath), ".diana-updates"), nil
	}
	return filepath.Join(installRoot, ".diana-updates"), nil
}

// NewReleasePackageUpdater detects whether the current process is running from
// a complete Release package. Unsupported layouts return a usable updater whose
// Status method reports ErrReleaseUpdateUnsupported; this keeps source and
// container deployments non-fatal.
func NewReleasePackageUpdater(options ReleasePackageOptions) (*ReleasePackageUpdater, error) {
	goos := strings.TrimSpace(options.PlatformOS)
	if goos == "" {
		goos = runtime.GOOS
	}
	goarch := strings.TrimSpace(options.PlatformArch)
	if goarch == "" {
		goarch = runtime.GOARCH
	}
	executable := strings.TrimSpace(options.Executable)
	if executable == "" {
		var err error
		executable, err = os.Executable()
		if err != nil {
			return nil, err
		}
	}
	absExecutable, err := filepath.Abs(executable)
	if err != nil {
		return nil, err
	}
	// 改名后旧名字是指向新程序的软链接，从旧启动入口拉起来时 macOS 报的是链接
	// 路径；按真实文件判定和替换，否则更新会去替换那个链接。
	absExecutable = resolveRenamedEntry(absExecutable)
	installRoot := filepath.Dir(absExecutable)
	bundlePath := macOSBundleOf(goos, absExecutable)
	if bundlePath != "" {
		installRoot = filepath.Dir(bundlePath)
	}
	binaryName := expectedReleaseBinaryName(goos, goarch)
	if isAcceptedReleaseBinaryName(filepath.Base(absExecutable), goos) {
		binaryName = filepath.Base(absExecutable)
	}
	databasePath := strings.TrimSpace(options.DatabasePath)
	if databasePath != "" {
		databasePath, err = filepath.Abs(databasePath)
		if err != nil {
			return nil, err
		}
	}
	workingDir := strings.TrimSpace(options.WorkingDir)
	if workingDir == "" {
		workingDir, err = os.Getwd()
		if err != nil {
			return nil, err
		}
	}
	workingDir, err = filepath.Abs(workingDir)
	if err != nil {
		return nil, err
	}
	client := options.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 5 * time.Minute}
	}
	starter := options.HelperStarter
	if starter == nil {
		starter = startDetachedReleaseHelper
	}
	updatesRoot, err := resolveUpdatesRoot(options.UpdatesDir, databasePath, installRoot)
	if err != nil {
		return nil, err
	}
	u := &ReleasePackageUpdater{
		currentVersion: strings.TrimSpace(options.CurrentVersion),
		executable:     absExecutable,
		goos:           goos,
		databasePath:   databasePath,
		healthURL:      strings.TrimSpace(options.HealthURL),
		workingDir:     workingDir,
		arguments:      append([]string(nil), options.Arguments...),
		installRoot:    installRoot,
		bundlePath:     bundlePath,
		updatesRoot:    updatesRoot,
		assetName:      ExpectedReleaseAssetName(goos, goarch),
		binaryName:     binaryName,
		httpClient:     client,
		mirror:         options.Mirror,
		shutdown:       options.Shutdown,
		startHelper:    starter,
	}
	switch {
	case options.Disable:
		u.unsupportedWhy = "deployment explicitly disabled package replacement"
	case options.Container:
		u.unsupportedWhy = "Docker images are updated by pulling a new image"
	case goos != "darwin" && goos != "linux" && goos != "windows":
		u.unsupportedWhy = "unsupported operating system " + goos
	case goos == "darwin" && macOSTranslocated(absExecutable):
		u.unsupportedWhy = "Diana.app is running from a temporary location macOS uses for apps opened straight from Downloads; move it to the Applications folder and open it again"
	case !isAcceptedReleaseBinaryName(filepath.Base(absExecutable), goos):
		u.unsupportedWhy = fmt.Sprintf("running executable %q is not the packaged binary %q", filepath.Base(absExecutable), u.binaryName)
	case databasePath == "" || !regularFileExists(databasePath):
		u.unsupportedWhy = "SQLite database is missing"
	case u.healthURL == "":
		u.unsupportedWhy = "health-check URL is missing"
	case !validReleaseHealthURL(u.healthURL):
		u.unsupportedWhy = "health-check URL must target loopback HTTP"
	default:
		u.supported = true
	}
	return u, nil
}

func (u *ReleasePackageUpdater) Supported() bool {
	return u != nil && u.supported
}

// UnsupportedReason 返回本次部署不支持 Release 自更新的原因；支持时返回空。
// 界面要把这个原因说给用户听，否则「不支持更新」和「已经是最新」在页面上
// 长得一模一样，用户只会以为自己已经升级过了。
func (u *ReleasePackageUpdater) UnsupportedReason() string {
	if u == nil {
		return "release package updater is not configured"
	}
	if u.supported {
		return ""
	}
	if strings.TrimSpace(u.unsupportedWhy) == "" {
		return "release package self-update is not supported by this deployment"
	}
	return u.unsupportedWhy
}

func (u *ReleasePackageUpdater) ExpectedAssetName() string {
	if u == nil {
		return ""
	}
	return u.assetName
}

func (u *ReleasePackageUpdater) Status(context.Context) (Status, error) {
	if !u.Supported() {
		reason := ""
		if u != nil {
			reason = u.unsupportedWhy
		}
		if reason == "" {
			return Status{}, ErrReleaseUpdateUnsupported
		}
		return Status{}, fmt.Errorf("%w: %s", ErrReleaseUpdateUnsupported, reason)
	}
	status := Status{
		Root:            u.installRoot,
		RunningCommit:   u.currentVersion,
		NearestTag:      u.currentVersion,
		ApplySupported:  true,
		UpdateAvailable: false,
	}
	u.progressMu.RLock()
	progress := u.progress
	status.Updating = u.operationActive
	u.progressMu.RUnlock()
	// 上一个进程交给助手的安装还没结束（本进程多半就是管理器用旧程序临时拉
	// 起来的），这段时间同样算更新中，别再下载和安装同一个版本。
	if _, active := activeReleaseHandoff(u.updatesDir(), time.Now()); active {
		status.Updating = true
	}
	status.UpdatePhase = progress.phase
	status.DownloadedBytes = progress.done
	status.DownloadTotal = progress.total
	if progress.total > 0 {
		status.DownloadPercent = int(progress.done * 100 / progress.total)
		if status.DownloadPercent > 100 {
			status.DownloadPercent = 100
		}
	}
	if state, ok := readReleaseState(u.updatesDir()); ok {
		status.LastUpdateAt = state.At
		status.LastUpdateStatus = state.Status
		status.LastUpdateVersion = state.TargetVersion
		status.LastUpdateError = state.Error
		status.LastUpdateFailures = state.FailureCount
		status.LastUpdateText = state.Status
		if state.TargetVersion != "" {
			status.LastUpdateText += ": " + state.TargetVersion
		}
		if state.Error != "" {
			status.LastUpdateText += " (" + state.Error + ")"
		}
	}
	if pending, ok := u.pendingUpdate(); ok {
		status.DownloadReady = true
		status.DownloadedVersion = pending.TargetVersion
		status.DownloadedAt = pending.DownloadedAt
	}
	return status, nil
}

// Download downloads, verifies, extracts, and stages a complete Release package
// without changing the running installation or restarting the service.
func (u *ReleasePackageUpdater) Download(ctx context.Context, release ReleasePackage, force bool) (Result, error) {
	status, err := u.Status(ctx)
	if err != nil {
		return Result{}, err
	}
	if !u.beginOperation() {
		return Result{}, ErrUpdateInProgress
	}
	defer u.endOperation()
	u.setProgress("preparing", 0, release.Archive.Size)
	defer func() {
		if _, ok := u.pendingUpdate(); ok {
			u.progressMu.RLock()
			total := u.progress.total
			u.progressMu.RUnlock()
			if total <= 0 {
				total = release.Archive.Size
			}
			u.setProgress("ready", total, total)
			return
		}
		u.setProgress("", 0, 0)
	}()
	if u.handoffStarted {
		return Result{}, ErrUpdateInProgress
	}
	// 助手还在装上一份包时，下面清理暂存目录会把它正在用的那份删掉。
	if _, active := activeReleaseHandoff(u.updatesDir(), time.Now()); active {
		return Result{}, ErrUpdateInProgress
	}

	release.Tag = strings.TrimSpace(release.Tag)
	if !releaseTagPattern.MatchString(release.Tag) {
		return Result{}, fmt.Errorf("updater: invalid release tag %q", release.Tag)
	}
	assetName := release.Archive.Name
	rule, err := u.resolvePackage(release)
	if err != nil {
		return Result{}, err
	}
	if !validReleaseDownloadURL(release.Archive.URL) {
		return Result{}, errors.New("updater: release asset URL must use HTTPS")
	}
	if pending, ok := u.pendingUpdate(); ok && pending.TargetVersion == release.Tag && !force {
		status.DownloadReady = true
		status.DownloadedVersion = pending.TargetVersion
		status.DownloadedAt = pending.DownloadedAt
		return Result{Status: status, Downloaded: true, TargetCommit: release.Tag, Output: "Release package is already downloaded and verified.", At: time.Now()}, nil
	}
	u.removePendingUpdate()

	updatesRoot := u.updatesDir()
	if err := os.MkdirAll(updatesRoot, 0o700); err != nil {
		return Result{}, fmt.Errorf("create update workspace: %w", err)
	}
	// 走到这里已经没有待安装的计划，工作目录里剩下的暂存目录都是上一次中断
	// 留下的半成品，留着只会占盘，清掉再开新的。
	removeStaleStageDirs(updatesRoot)
	workRoot, err := os.MkdirTemp(updatesRoot, "stage-")
	if err != nil {
		return Result{}, err
	}
	keepWorkRoot := false
	defer func() {
		if !keepWorkRoot {
			_ = os.RemoveAll(workRoot)
		}
	}()

	mirrorBase := ""
	if u.mirror != nil {
		// 拿安装包地址去挑线路，不是校验清单：清单只有几 KB，读完了也测不出
		// 速度，选出来的只会是握手最快的那条，未必是下载最快的那条。
		mirrorBase = u.mirror.Base(ctx, release.Archive.URL)
	}

	wantDigest := rule.digest
	if wantDigest == "" {
		checksumPath := filepath.Join(workRoot, "checksums")
		u.setProgress("checksum", 0, release.Archive.Size)
		// 校验清单优先直连：它是整个下载的信任锚，而且只有几 KB，加不加速都一样快。
		// 镜像只是直连不通时的兜底——套了镜像的包也得先对得上这份清单里的摘要。
		if _, err := downloadReleaseFile(ctx, u.httpClient, checksumSources(release.Checksums.URL, mirrorBase), checksumPath, maxChecksumBytes, nil); err != nil {
			return Result{}, fmt.Errorf("download %s: %w", release.Checksums.Name, err)
		}
		manifest, err := os.ReadFile(checksumPath)
		if err != nil {
			return Result{}, err
		}
		if wantDigest, err = checksumForAsset(manifest, assetName); err != nil {
			return Result{}, err
		}
	}
	archivePath := filepath.Join(workRoot, assetName)
	u.setProgress("downloading", 0, release.Archive.Size)
	// 包体几十上百 MB，这才是加速真正要救的东西：镜像优先，失败再回落直连。
	gotDigest, err := downloadReleaseFile(ctx, u.httpClient, archiveSources(release.Archive.URL, mirrorBase), archivePath, maxReleasePackageBytes, func(done, total int64) {
		u.setProgress("downloading", done, total)
	})
	if err != nil {
		return Result{}, fmt.Errorf("download %s: %w", assetName, err)
	}
	if !strings.EqualFold(gotDigest, wantDigest) {
		return Result{}, fmt.Errorf("%w: %s expected %s, got %s", ErrChecksumMismatch, assetName, wantDigest, gotDigest)
	}
	archiveSize := release.Archive.Size
	if info, statErr := os.Stat(archivePath); statErr == nil && archiveSize <= 0 {
		archiveSize = info.Size()
	}
	u.setProgress("extracting", archiveSize, archiveSize)

	extractRoot := filepath.Join(workRoot, "extracted")
	if err := os.Mkdir(extractRoot, 0o700); err != nil {
		return Result{}, err
	}
	var stagedExecutable, stagedBundle string
	if rule.format == "exe" {
		// 发布的就是程序本身，没有包可解，改名放进暂存目录即可。下载落盘是 0600，
		// Linux、Termux 上要补执行位，不然新程序起不来。
		stagedExecutable = filepath.Join(extractRoot, releaseInstallName(rule.installAs, u.binaryName))
		if err := os.Rename(archivePath, stagedExecutable); err != nil {
			return Result{}, err
		}
		if err := os.Chmod(stagedExecutable, 0o755); err != nil {
			return Result{}, err
		}
	} else if rule.format == formatAppZip {
		if err := extractZip(archivePath, extractRoot); err != nil {
			return Result{}, err
		}
		if stagedExecutable, err = safeArchiveDestination(extractRoot, rule.binary); err != nil {
			return Result{}, err
		}
		bundleName, _ := appZipBundleName(rule.binary)
		stagedBundle = filepath.Join(extractRoot, bundleName)
	} else {
		if err := extractTarGZ(archivePath, extractRoot); err != nil {
			return Result{}, err
		}
		if stagedExecutable, err = safeArchiveDestination(extractRoot, rule.binary); err != nil {
			return Result{}, err
		}
	}
	// run.sh、README.txt 这些随包文件和程序放在同一层。
	packageRoot := filepath.Dir(stagedExecutable)
	if !regularFileExists(stagedExecutable) {
		return Result{}, fmt.Errorf("%w: expected binary is missing", ErrInvalidReleaseArchive)
	}

	helperPath, err := u.stageHelper(workRoot)
	if err != nil {
		return Result{}, err
	}
	backupName := time.Now().UTC().Format(releaseBackupTimeLayout) + "-" + safePathComponent(u.currentVersion)
	plan := releaseApplyPlan{
		Schema:           1,
		ParentPID:        os.Getpid(),
		CurrentVersion:   u.currentVersion,
		TargetVersion:    release.Tag,
		InstallRoot:      u.installRoot,
		UpdatesRoot:      updatesRoot,
		WorkRoot:         workRoot,
		BackupRoot:       filepath.Join(updatesRoot, "backups", backupName),
		ExecutablePath:   u.executable,
		StagedExecutable: stagedExecutable,
		HelperPath:       helperPath,
		DatabasePath:     u.databasePath,
		HealthURL:        u.healthURL,
		WorkingDir:       u.workingDir,
		Arguments:        append([]string(nil), u.arguments...),
		// 只有当前这个被托管的进程能看到 launchd/systemd 注入的环境；
		// 更新辅助进程是 detach 出去的，探测不到，所以随计划一起带过去。
		Supervisor: detectServiceSupervisor(),
		LogPath:    filepath.Join(updatesRoot, "last-update.log"),
	}
	if stagedBundle != "" && u.bundlePath != "" {
		// 整个 .app 换掉；新 bundle 里程序的位置照新包来，名字变了也跟得上。
		relative, err := filepath.Rel(stagedBundle, stagedExecutable)
		if err != nil {
			return Result{}, err
		}
		plan.BundlePath = u.bundlePath
		plan.StagedBundle = stagedBundle
		plan.ExecutablePath = filepath.Join(u.bundlePath, relative)
		// 一键安装在安装目录里还放了一份程序本身（diana 命令和 run.sh 用它），跟着一起换。
		if sibling := filepath.Join(u.installRoot, u.binaryName); regularFileExists(sibling) {
			stagedSibling := filepath.Join(workRoot, "sibling", u.binaryName)
			if err := copyRegularFile(stagedExecutable, stagedSibling, 0o755); err != nil {
				return Result{}, fmt.Errorf("stage %s: %w", u.binaryName, err)
			}
			plan.OptionalFiles = append(plan.OptionalFiles, releaseApplyFile{Target: sibling, Staged: stagedSibling})
		}
	} else if rule.installAs != "" {
		launchers, err := planRenameLaunchers(u.executable)
		if err != nil {
			return Result{}, err
		}
		plan.RenamedExecutable = filepath.Join(filepath.Dir(u.executable), rule.installAs)
		plan.Launchers = launchers
	}
	// uninstall.sh 跟着包走：程序改名后，旧的卸载脚本不认识新名字。
	// app.zip 里只有 Diana.app，这里自然什么都找不到。
	for _, name := range []string{"run.sh", "uninstall.sh", "README.txt"} {
		if regularFileExists(filepath.Join(packageRoot, name)) {
			plan.OptionalFiles = append(plan.OptionalFiles, releaseApplyFile{
				Target: filepath.Join(u.installRoot, name),
				Staged: filepath.Join(packageRoot, name),
			})
		}
	}
	planPath := filepath.Join(workRoot, "apply-plan.json")
	if err := validateReleaseApplyPlan(plan); err != nil {
		return Result{}, err
	}
	if err := writePrivateJSON(planPath, plan); err != nil {
		return Result{}, err
	}
	downloadedAt := time.Now()
	pending := pendingReleaseUpdate{Schema: 1, TargetVersion: release.Tag, PlanPath: planPath, DownloadedAt: downloadedAt}
	if err := writePrivateJSON(u.pendingUpdatePath(), pending); err != nil {
		return Result{}, fmt.Errorf("record downloaded update: %w", err)
	}
	keepWorkRoot = true
	_ = writeReleaseState(plan, releaseUpdateState{TargetVersion: release.Tag, Previous: u.currentVersion, Status: "downloaded", At: downloadedAt})
	status.DownloadReady = true
	status.DownloadedVersion = release.Tag
	status.DownloadedAt = downloadedAt
	status.UpdateAvailable = false
	return Result{
		Status:         status,
		Fetched:        true,
		Updated:        false,
		Forced:         force,
		Downloaded:     true,
		PreviousCommit: u.currentVersion,
		TargetCommit:   release.Tag,
		Output:         fmt.Sprintf("Downloaded and verified %s with SHA-256; %s is ready to install.", assetName, release.Tag),
		At:             time.Now(),
	}, nil
}

// InstallDownloaded applies a previously downloaded package and schedules the
// controlled restart with health-check rollback.
func (u *ReleasePackageUpdater) InstallDownloaded(ctx context.Context) (Result, error) {
	status, err := u.Status(ctx)
	if err != nil {
		return Result{}, err
	}
	if !u.beginOperation() {
		return Result{}, ErrUpdateInProgress
	}
	defer u.endOperation()
	if u.handoffStarted {
		return Result{}, ErrUpdateInProgress
	}
	if _, active := activeReleaseHandoff(u.updatesDir(), time.Now()); active {
		return Result{}, ErrUpdateInProgress
	}
	pending, ok := u.pendingUpdate()
	if !ok {
		return Result{}, errors.New("updater: no downloaded release is ready to install")
	}
	plan, err := readReleaseApplyPlan(pending.PlanPath)
	if err != nil {
		return Result{}, fmt.Errorf("read downloaded release plan: %w", err)
	}
	plan.ParentPID = os.Getpid()
	// 下载和安装之间可能隔了一次重启，托管方式也可能变了（比如中途装了
	// launchd 服务），按安装这一刻的实际情况重新判定。
	plan.Supervisor = detectServiceSupervisor()
	if err := validateReleaseApplyPlan(plan); err != nil {
		return Result{}, err
	}
	if !regularFileExists(plan.StagedExecutable) {
		return Result{}, fmt.Errorf("%w: downloaded package is incomplete", ErrInvalidReleaseArchive)
	}
	if err := writePrivateJSON(pending.PlanPath, plan); err != nil {
		return Result{}, err
	}
	helperPath := plan.HelperPath
	if helperPath == "" {
		helperPath = filepath.Join(plan.WorkRoot, "diana-release-helper")
		if runtime.GOOS == "windows" {
			helperPath += ".exe"
		}
	}
	// 标记先于助手写下：旧进程退出后管理器拉起的新进程要靠它认出安装还没完。
	if err := beginReleaseHandoff(plan, time.Now()); err != nil {
		return Result{}, err
	}
	if err := u.startHelper(helperPath, pending.PlanPath, plan.LogPath); err != nil {
		finishReleaseHandoff(plan)
		return Result{}, fmt.Errorf("start release update helper: %w", err)
	}
	u.handoffStarted = true
	_ = os.Remove(u.pendingUpdatePath())
	if u.shutdown != nil {
		time.AfterFunc(750*time.Millisecond, u.shutdown)
	}
	status.DownloadReady = false
	status.DownloadedVersion = ""
	status.DownloadedAt = time.Time{}
	status.RestartRequired = true
	return Result{Status: status, Fetched: true, Updated: true, Downloaded: true, Applied: true, RestartRequired: true, PreviousCommit: u.currentVersion, TargetCommit: plan.TargetVersion, Output: fmt.Sprintf("Scheduled installation of %s with automatic restart and health-check rollback.", plan.TargetVersion), At: time.Now()}, nil
}

// stageHelper 准备更新助手：当前程序的一份拷贝，旧进程退出后由它替换文件、重启、
// 体检和回滚。
func (u *ReleasePackageUpdater) stageHelper(workRoot string) (string, error) {
	// 开发者签名的 .app 整个复制一份，让助手带着同一个 Team 的签名去替换 bundle。
	if u.bundlePath != "" && macOSDeveloperSigned(u.bundlePath) {
		helper, err := stageBundleHelper(u.bundlePath, workRoot, u.executable)
		if err == nil {
			return helper, nil
		}
		log.Printf("updater: copy %s for the update helper: %v; falling back to a bare copy", filepath.Base(u.bundlePath), err)
	}
	helperPath := filepath.Join(workRoot, "diana-release-helper")
	if runtime.GOOS == "windows" {
		helperPath += ".exe"
	}
	if err := copyRegularFile(u.executable, helperPath, 0o700); err != nil {
		return "", fmt.Errorf("stage update helper: %w", err)
	}
	// 助手是当前二进制的一份拷贝，落到临时目录就成了一个全新的 Mach-O：macOS 会
	// 把它当成另一个程序，替换 .app 内容时还要单独申请「App 管理」权限，隐私列表
	// 里也会多出一条。用同一个 identifier 重签，让它和 Diana 本体是同一个身份。
	if err := resignMacOSPath(helperPath); err != nil {
		log.Printf("updater: sign update helper: %v", err)
	}
	return helperPath, nil
}

// Install preserves the original one-call behavior for compatibility.
func (u *ReleasePackageUpdater) Install(ctx context.Context, release ReleasePackage, force bool) (Result, error) {
	if _, err := u.Download(ctx, release, force); err != nil {
		return Result{}, err
	}
	return u.InstallDownloaded(ctx)
}

// updatesDir 是这个实例的更新工作目录。零值实例（测试里直接构造的）回落到
// 安装目录下的老路径，正式构造路径总会填好这个字段。
func (u *ReleasePackageUpdater) updatesDir() string {
	if root := strings.TrimSpace(u.updatesRoot); root != "" {
		return root
	}
	return filepath.Join(u.installRoot, ".diana-updates")
}

func removeStaleStageDirs(updatesRoot string) {
	entries, err := os.ReadDir(updatesRoot)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if entry.IsDir() && strings.HasPrefix(entry.Name(), "stage-") {
			_ = os.RemoveAll(filepath.Join(updatesRoot, entry.Name()))
		}
	}
}

func (u *ReleasePackageUpdater) pendingUpdatePath() string {
	return filepath.Join(u.updatesDir(), "pending-update.json")
}

func (u *ReleasePackageUpdater) pendingUpdate() (pendingReleaseUpdate, bool) {
	var pending pendingReleaseUpdate
	file, err := os.Open(u.pendingUpdatePath())
	if err != nil {
		return pending, false
	}
	defer file.Close()
	decoder := json.NewDecoder(io.LimitReader(file, maxChecksumBytes))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&pending) != nil || pending.Schema != 1 || !releaseTagPattern.MatchString(pending.TargetVersion) || !filepath.IsAbs(pending.PlanPath) || !pathWithin(u.updatesDir(), pending.PlanPath) {
		return pendingReleaseUpdate{}, false
	}
	if _, err := readReleaseApplyPlan(pending.PlanPath); err != nil {
		return pendingReleaseUpdate{}, false
	}
	return pending, true
}

func (u *ReleasePackageUpdater) removePendingUpdate() {
	pending, ok := u.pendingUpdate()
	if ok {
		if plan, err := readReleaseApplyPlan(pending.PlanPath); err == nil && pathWithin(u.updatesDir(), plan.WorkRoot) {
			_ = os.RemoveAll(plan.WorkRoot)
		}
	}
	_ = os.Remove(u.pendingUpdatePath())
}

func startDetachedReleaseHelper(executable, planPath, logPath string) error {
	plan, err := readReleaseApplyPlan(planPath)
	if err != nil {
		return fmt.Errorf("read release helper plan: %w", err)
	}
	// setsid only detaches the process tree from the terminal. A helper spawned
	// inside a systemd service remains in that service's cgroup and is killed by
	// the default KillMode=control-group when Diana exits for the handoff. Start
	// it as a separate transient unit so it survives long enough to replace the
	// files and ask systemd to restart the managed service.
	if releaseHelperNeedsSystemdUnit(runtime.GOOS, plan.Supervisor) {
		return startSystemdReleaseHelper(executable, planPath, logPath, plan.Supervisor)
	}
	if err := os.MkdirAll(filepath.Dir(logPath), 0o700); err != nil {
		return err
	}
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	cmd := exec.Command(executable, InternalReleaseApplyCommand, planPath)
	cmd.Dir = filepath.Dir(executable)
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	configureDetachedProcess(cmd)
	if err := cmd.Start(); err != nil {
		_ = logFile.Close()
		return err
	}
	_ = logFile.Close()
	return cmd.Process.Release()
}

func releaseHelperNeedsSystemdUnit(goos string, supervisor serviceSupervisor) bool {
	return goos == "linux" && supervisor.Kind == supervisorSystemd && supervisor.Managed()
}

func startSystemdReleaseHelper(executable, planPath, logPath string, supervisor serviceSupervisor) error {
	if err := os.MkdirAll(filepath.Dir(logPath), 0o700); err != nil {
		return err
	}
	// Validate writability before scheduling the transient unit. systemd opens
	// the same path for the helper after the current process has exited.
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	if err := logFile.Close(); err != nil {
		return err
	}
	systemdRun, err := exec.LookPath("systemd-run")
	if err != nil {
		return fmt.Errorf("find systemd-run: %w", err)
	}
	unit := fmt.Sprintf("diana-release-update-%d-%d", os.Getpid(), time.Now().UnixNano())
	args := systemdReleaseHelperArgs(supervisor, unit, executable, planPath, logPath)
	output, err := exec.Command(systemdRun, args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("start systemd release helper: %w: %s", err, strings.TrimSpace(string(output)))
	}
	return nil
}

func systemdReleaseHelperArgs(supervisor serviceSupervisor, unit, executable, planPath, logPath string) []string {
	args := make([]string, 0, 18)
	if supervisor.Domain != "system" {
		args = append(args, "--user")
	}
	args = append(args,
		"--quiet",
		"--collect",
		"--unit="+unit,
		"--property=Type=exec",
		"--property=WorkingDirectory="+filepath.Dir(executable),
		"--property=StandardOutput=append:"+logPath,
		"--property=StandardError=append:"+logPath,
		"--",
		executable,
		InternalReleaseApplyCommand,
		planPath,
	)
	return args
}

// checksumSources 是校验清单的下载顺序：直连优先，镜像兜底。
func checksumSources(rawURL, mirrorBase string) []string {
	return downloadSources(rawURL, mirrorBase, false)
}

// archiveSources 是发布包的下载顺序：镜像优先，直连兜底。
func archiveSources(rawURL, mirrorBase string) []string {
	return downloadSources(rawURL, mirrorBase, true)
}

func downloadSources(rawURL, mirrorBase string, mirrorFirst bool) []string {
	mirrored := ghmirror.Rewrite(mirrorBase, rawURL)
	// 镜像前缀是配置来的，落到这里再验一次协议：加速不能把下载降级成明文。
	if mirrored == rawURL || !validReleaseDownloadURL(mirrored) {
		return []string{rawURL}
	}
	if mirrorFirst {
		return []string{mirrored, rawURL}
	}
	return []string{rawURL, mirrored}
}

// downloadReleaseFile 按顺序尝试每条线路，全部失败时返回最后一次的错误。
// 每次重试前要把上一次留下的半截文件删掉：下面开文件用的是 O_EXCL。
func downloadReleaseFile(ctx context.Context, client *http.Client, sources []string, target string, maxBytes int64, progress func(int64, int64)) (string, error) {
	var lastErr error
	for _, source := range sources {
		if strings.TrimSpace(source) == "" {
			continue
		}
		digest, err := downloadReleaseFileFrom(ctx, client, source, target, maxBytes, progress)
		if err == nil {
			return digest, nil
		}
		if ctx.Err() != nil {
			return "", err
		}
		lastErr = err
		_ = os.Remove(target)
	}
	if lastErr == nil {
		lastErr = errors.New("updater: no download source available")
	}
	return "", lastErr
}

func downloadReleaseFileFrom(ctx context.Context, client *http.Client, rawURL, target string, maxBytes int64, progress func(int64, int64)) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "application/octet-stream")
	req.Header.Set("User-Agent", "diana-release-updater")
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.Request == nil || resp.Request.URL == nil || !validReleaseDownloadURL(resp.Request.URL.String()) {
		return "", errors.New("updater: release asset redirected to an insecure URL")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	if resp.ContentLength > maxBytes {
		return "", fmt.Errorf("asset is too large: %d bytes", resp.ContentLength)
	}
	file, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return "", err
	}
	hash := sha256.New()
	total := resp.ContentLength
	if total <= 0 {
		total = maxBytes
	}
	written, copyErr := io.Copy(io.MultiWriter(file, hash, &progressWriter{total: total, report: progress}), io.LimitReader(resp.Body, maxBytes+1))
	closeErr := file.Close()
	if copyErr != nil {
		return "", copyErr
	}
	if closeErr != nil {
		return "", closeErr
	}
	if written > maxBytes {
		return "", fmt.Errorf("asset exceeds %d bytes", maxBytes)
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

type progressWriter struct {
	written int64
	total   int64
	report  func(int64, int64)
}

func (w *progressWriter) Write(p []byte) (int, error) {
	if w.report != nil {
		w.written += int64(len(p))
		w.report(w.written, w.total)
	}
	return len(p), nil
}

func checksumForAsset(manifest []byte, assetName string) (string, error) {
	for _, line := range strings.Split(string(manifest), "\n") {
		fields := strings.Fields(strings.TrimSpace(line))
		if len(fields) < 2 {
			continue
		}
		name := strings.TrimPrefix(fields[1], "*")
		if name != assetName {
			continue
		}
		digest := strings.ToLower(fields[0])
		decoded, err := hex.DecodeString(digest)
		if err != nil || len(decoded) != sha256.Size {
			return "", fmt.Errorf("%w: invalid digest for %s", ErrChecksumMissing, assetName)
		}
		return digest, nil
	}
	return "", fmt.Errorf("%w: %s is not listed", ErrChecksumMissing, assetName)
}

func extractTarGZ(archivePath, target string) error {
	file, err := os.Open(archivePath)
	if err != nil {
		return err
	}
	defer file.Close()
	gz, err := gzip.NewReader(file)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidReleaseArchive, err)
	}
	defer gz.Close()
	reader := tar.NewReader(gz)
	var total int64
	files := 0
	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("%w: %v", ErrInvalidReleaseArchive, err)
		}
		files++
		if files > maxExtractedPackageFiles {
			return fmt.Errorf("%w: too many files", ErrInvalidReleaseArchive)
		}
		destination, err := safeArchiveDestination(target, header.Name)
		if err != nil {
			return err
		}
		switch header.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(destination, 0o755); err != nil {
				return err
			}
		case tar.TypeReg, tar.TypeRegA:
			if header.Size < 0 || header.Size > maxExtractedPackageBytes-total {
				return fmt.Errorf("%w: extracted content is too large", ErrInvalidReleaseArchive)
			}
			total += header.Size
			if err := os.MkdirAll(filepath.Dir(destination), 0o755); err != nil {
				return err
			}
			mode := os.FileMode(header.Mode) & 0o755
			if mode&0o400 == 0 {
				mode |= 0o600
			}
			out, err := os.OpenFile(destination, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
			if err != nil {
				return err
			}
			_, copyErr := io.CopyN(out, reader, header.Size)
			closeErr := out.Close()
			if copyErr != nil {
				return copyErr
			}
			if closeErr != nil {
				return closeErr
			}
		default:
			return fmt.Errorf("%w: archive entry %q has unsupported type", ErrInvalidReleaseArchive, header.Name)
		}
	}
	return nil
}

func safeArchiveDestination(root, name string) (string, error) {
	name = filepath.FromSlash(strings.TrimSpace(name))
	if name == "" || filepath.IsAbs(name) {
		return "", fmt.Errorf("%w: invalid archive path %q", ErrInvalidReleaseArchive, name)
	}
	clean := filepath.Clean(name)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("%w: archive path escapes target: %q", ErrInvalidReleaseArchive, name)
	}
	destination := filepath.Join(root, clean)
	if !pathWithin(root, destination) {
		return "", fmt.Errorf("%w: archive path escapes target: %q", ErrInvalidReleaseArchive, name)
	}
	return destination, nil
}

func releasePackageDirectory(assetName string) string {
	name := strings.TrimSuffix(assetName, ".tar.gz")
	return strings.TrimSuffix(name, ".exe")
}

func validReleaseDownloadURL(raw string) bool {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || parsed.Hostname() == "" {
		return false
	}
	if parsed.Scheme == "https" {
		return true
	}
	if parsed.Scheme != "http" {
		return false
	}
	host := parsed.Hostname()
	return strings.EqualFold(host, "localhost") || net.ParseIP(host).IsLoopback()
}

func regularFileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

func pathWithin(root, candidate string) bool {
	relative, err := filepath.Rel(filepath.Clean(root), filepath.Clean(candidate))
	return err == nil && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator))
}

func safePathComponent(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return "unknown"
	}
	var builder strings.Builder
	for _, r := range value {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '-' || r == '_' {
			builder.WriteRune(r)
		} else {
			builder.WriteByte('_')
		}
	}
	return builder.String()
}

func writePrivateJSON(path string, value any) error {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(data, '\n'), 0o600)
}

func releaseInstallName(installAs, current string) string {
	if installAs != "" {
		return installAs
	}
	return current
}
