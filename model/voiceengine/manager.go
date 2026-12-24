// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package voiceengine

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/SuInk/diana/internal/procgroup"
	"github.com/SuInk/diana/model/netproxy"
	"github.com/google/uuid"
)

const (
	cosyVoiceApproxBytes = 2200 << 20
	seedVCApproxBytes    = 2500 << 20
	maxVoiceUploadBytes  = 32 << 20
)

type installTaskState struct {
	installing bool
	cancel     context.CancelFunc
	stage      string
	downloaded int64
	total      int64
	lastErr    string
}

// Options 配置本地语音与唱歌引擎管理器。
type Options struct {
	RootDir       string
	HTTPClient    *http.Client
	GitHubMirror  func(ctx context.Context, rawURL string) string
	OnEngineReady func(engine EngineID)
}

// Manager 统一管理本地 Whisper、CosyVoice 2 与 Seed-VC 的下载、配置、声音卡与守护进程生命周期。
type Manager struct {
	rootDir       string
	httpClient    *http.Client
	ghMirror      func(ctx context.Context, rawURL string) string
	onEngineReady func(engine EngineID)

	// installerHook 仅在单元测试中替换真实跨国大文件安装流程。
	installerHook func(ctx context.Context, m *Manager, engine EngineID, tier string, mode MirrorMode) error

	mu           sync.Mutex
	settings     Settings
	voices       []VoicePack
	tasks        map[EngineID]*installTaskState
	cosyDaemon   *daemonSupervisor
	seedVCDaemon *daemonSupervisor
}

// NewManager 初始化本地语音引擎中心并恢复已保存的设置与声音卡清单。
func NewManager(opts Options) *Manager {
	httpClient := opts.HTTPClient
	if httpClient == nil {
		httpClient = &http.Client{Transport: &http.Transport{Proxy: netproxy.For}}
	}
	m := &Manager{
		rootDir:       opts.RootDir,
		httpClient:    httpClient,
		ghMirror:      opts.GitHubMirror,
		onEngineReady: opts.OnEngineReady,
		settings:      (Settings{}).normalize(),
		tasks: map[EngineID]*installTaskState{
			EngineWhisper:   {},
			EngineCosyVoice: {},
			EngineSeedVC:    {},
		},
	}
	_ = m.loadState()
	idle := time.Duration(m.settings.IdleTimeoutMinutes) * time.Minute
	m.cosyDaemon = newDaemonSupervisor("CosyVoice 2", idle, m.cosyVoiceLaunchSpec)
	m.seedVCDaemon = newDaemonSupervisor("Seed-VC", idle, m.seedVCLaunchSpec)
	return m
}

func (m *Manager) settingsPath() string { return filepath.Join(m.rootDir, "settings.json") }
func (m *Manager) voicesPath() string   { return filepath.Join(m.rootDir, "voices", "voices.json") }
func (m *Manager) voicesDir() string    { return filepath.Join(m.rootDir, "voices") }
func (m *Manager) binDir() string       { return filepath.Join(m.rootDir, "bin") }
func (m *Manager) engineDir(id EngineID) string {
	return filepath.Join(m.rootDir, string(id))
}

func (m *Manager) loadState() error {
	var saved Settings
	if err := readJSONFile(m.settingsPath(), &saved); err == nil {
		m.settings = saved.normalize()
	}
	var voices []VoicePack
	if err := readJSONFile(m.voicesPath(), &voices); err == nil {
		filtered := make([]VoicePack, 0, len(voices))
		for _, v := range voices {
			if _, statErr := os.Stat(m.voiceWavPath(v.ID)); statErr == nil {
				filtered = append(filtered, v)
			}
		}
		m.voices = filtered
	}
	m.reconcileActiveVoiceLocked()
	return nil
}

func (m *Manager) reconcileActiveVoiceLocked() {
	if len(m.voices) == 0 {
		m.settings.ActiveVoiceID = ""
		return
	}
	for _, v := range m.voices {
		if v.ID == m.settings.ActiveVoiceID {
			return
		}
	}
	m.settings.ActiveVoiceID = m.voices[0].ID
}

// Close 停止所有活跃安装任务并整组关闭正在运行的本地推理守护进程。
func (m *Manager) Close() {
	if m == nil {
		return
	}
	m.mu.Lock()
	for _, task := range m.tasks {
		if task.cancel != nil {
			task.cancel()
		}
	}
	m.mu.Unlock()
	if m.cosyDaemon != nil {
		m.cosyDaemon.Close()
	}
	if m.seedVCDaemon != nil {
		m.seedVCDaemon.Close()
	}
}

// Settings 返回当前全局设置副本。
func (m *Manager) Settings() Settings {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.settings
}

// UpdateSettings 保存镜像源、闲置释放时长、默认 Whisper 档位与激活声音卡。
func (m *Manager) UpdateSettings(next Settings) (Settings, error) {
	m.mu.Lock()
	normalized := next.normalize()
	m.settings = normalized
	m.reconcileActiveVoiceLocked()
	normalized = m.settings
	err := writeJSONFileAtomic(m.settingsPath(), normalized)
	m.mu.Unlock()
	if err != nil {
		return Settings{}, err
	}
	idle := time.Duration(normalized.IdleTimeoutMinutes) * time.Minute
	m.cosyDaemon.SetIdleTimeout(idle)
	m.seedVCDaemon.SetIdleTimeout(idle)
	return normalized, nil
}

// Snapshot 汇总三个本地引擎的状态、进度、守护进程运行指标与声音卡列表。
func (m *Manager) Snapshot() Snapshot {
	if m == nil {
		return Snapshot{}
	}
	m.mu.Lock()
	settings := m.settings
	voices := append([]VoicePack(nil), m.voices...)
	whisperTask := *m.tasks[EngineWhisper]
	cosyTask := *m.tasks[EngineCosyVoice]
	seedTask := *m.tasks[EngineSeedVC]
	m.mu.Unlock()

	return Snapshot{
		RootDir:  m.rootDir,
		Platform: runtime.GOOS + "/" + runtime.GOARCH,
		Settings: settings,
		Engines: []EngineStatus{
			m.whisperStatus(settings, whisperTask),
			m.pythonEngineStatus(EngineCosyVoice, "CosyVoice 2 零样本语音", "tts",
				"阿里通义开源 0.5B 零样本语音合成：上传 3～15 秒角色干音即可复刻说话，无需预训练。",
				"约 2～3 GB 显存 / 统一内存", cosyTask, m.cosyDaemon),
			m.pythonEngineStatus(EngineSeedVC, "Seed-VC 零样本 AI 翻唱", "sing",
				"内置 Demucs 人声伴奏分离 + Seed-VC 44.1kHz F0 歌声转换：点歌自动用机器人自己的音色翻唱。",
				"约 4～6 GB 显存 / 统一内存", seedTask, m.seedVCDaemon),
		},
		Voices: voices,
	}
}

func (m *Manager) whisperModelPath(fileName string) string {
	return filepath.Join(m.engineDir(EngineWhisper), "models", fileName)
}

func (m *Manager) resolveWhisperBinary() (path, source string) {
	binName := "whisper-cli"
	if runtime.GOOS == "windows" {
		binName = "whisper-cli.exe"
	}
	managed := filepath.Join(m.binDir(), binName)
	if info, err := os.Stat(managed); err == nil && !info.IsDir() {
		return managed, "托管目录"
	}
	if found, err := exec.LookPath(binName); err == nil && found != "" {
		return found, "系统 PATH"
	}
	if runtime.GOOS == "darwin" {
		for _, candidate := range []string{"/opt/homebrew/bin/whisper-cli", "/usr/local/bin/whisper-cli"} {
			if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
				return candidate, "Homebrew"
			}
		}
	}
	return "", ""
}

func (m *Manager) whisperStatus(settings Settings, task installTaskState) EngineStatus {
	tiers := make([]WhisperTierStatus, 0, len(whisperTierSpecs))
	anyTierInstalled := false
	activeInstalled := false
	for _, spec := range whisperTierSpecs {
		path := m.whisperModelPath(spec.FileName)
		var size int64
		installed := false
		if info, err := os.Stat(path); err == nil && !info.IsDir() && info.Size() > 1024 {
			installed = true
			size = info.Size()
			anyTierInstalled = true
			if spec.ID == settings.WhisperTier {
				activeInstalled = true
			}
		}
		tiers = append(tiers, WhisperTierStatus{
			ID:          spec.ID,
			Label:       spec.Label,
			FileName:    spec.FileName,
			ApproxBytes: spec.ApproxBytes,
			Description: spec.Description,
			Installed:   installed,
			SizeBytes:   size,
			Active:      spec.ID == settings.WhisperTier,
		})
	}
	binPath, binSource := m.resolveWhisperBinary()
	binReady := binPath != ""
	ready := binReady && (activeInstalled || anyTierInstalled)

	state := StateNotInstalled
	switch {
	case task.installing:
		state = StateInstalling
	case task.lastErr != "" && !ready:
		state = StateFailed
	case ready:
		state = StateReady
	}

	status := EngineStatus{
		ID:              EngineWhisper,
		Name:            "Whisper 本地语音识别",
		Role:            "stt",
		Summary:         "基于 whisper.cpp 的离线语音转文字，群聊与私聊语音零费用转写，按单次命令运行不常驻占显存。",
		VRAMHint:        "按次运行 · 0 常驻显存",
		State:           state,
		Installed:       ready,
		DaemonManaged:   false,
		Stage:           task.stage,
		DownloadedBytes: task.downloaded,
		TotalBytes:      task.total,
		Percent:         computePercent(task.downloaded, task.total),
		DiskBytes:       directorySizeBytes(m.engineDir(EngineWhisper)),
		BinaryReady:     binReady,
		BinarySource:    binSource,
		SelectedTier:    settings.WhisperTier,
		Tiers:           tiers,
		Error:           task.lastErr,
	}
	return status
}

func (m *Manager) pythonEngineInstalled(id EngineID) bool {
	marker := filepath.Join(m.engineDir(id), ".installed.json")
	info, err := os.Stat(marker)
	return err == nil && !info.IsDir()
}

func (m *Manager) pythonEngineStatus(id EngineID, name, role, summary, vramHint string, task installTaskState, daemon *daemonSupervisor) EngineStatus {
	installed := m.pythonEngineInstalled(id)
	var dSnap daemonStatusSnapshot
	if daemon != nil {
		dSnap = daemon.Snapshot()
	}
	state := StateNotInstalled
	errText := task.lastErr
	switch {
	case task.installing:
		state = StateInstalling
	case dSnap.Starting:
		state = StateStarting
	case dSnap.Running:
		state = StateRunning
	case installed:
		state = StateSleeping
		if errText == "" && dSnap.LastError != "" {
			errText = dSnap.LastError
		}
	case errText != "":
		state = StateFailed
	}
	return EngineStatus{
		ID:              id,
		Name:            name,
		Role:            role,
		Summary:         summary,
		VRAMHint:        vramHint,
		State:           state,
		Installed:       installed,
		DaemonManaged:   true,
		Stage:           task.stage,
		DownloadedBytes: task.downloaded,
		TotalBytes:      task.total,
		Percent:         computePercent(task.downloaded, task.total),
		Device:          dSnap.Device,
		Endpoint:        dSnap.Endpoint,
		PID:             dSnap.PID,
		ActiveRequests:  dSnap.ActiveRequests,
		LastUsedAt:      dSnap.LastUsedAt,
		IdleSleepAt:     dSnap.IdleSleepAt,
		DiskBytes:       directorySizeBytes(m.engineDir(id)),
		Error:           errText,
	}
}

func computePercent(downloaded, total int64) int {
	if total <= 0 || downloaded <= 0 {
		return 0
	}
	if downloaded >= total {
		return 100
	}
	return int((downloaded * 100) / total)
}

// StartInstall 在后台启动指定引擎（及可选 Whisper 档位）的一键下载安装。
func (m *Manager) StartInstall(engine EngineID, tier string) error {
	if _, ok := KnownEngine(string(engine)); !ok {
		return fmt.Errorf("不支持的本地引擎：%s", engine)
	}
	m.mu.Lock()
	task := m.tasks[engine]
	if task.installing {
		m.mu.Unlock()
		return nil
	}
	mode := m.settings.MirrorMode
	if engine == EngineWhisper {
		if tier == "" {
			tier = m.settings.WhisperTier
		}
		if _, ok := whisperTierByID(tier); !ok {
			m.mu.Unlock()
			return fmt.Errorf("不支持的 Whisper 档位：%s", tier)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	task.installing = true
	task.cancel = cancel
	task.stage = "正在准备安装环境"
	task.downloaded = 0
	task.total = 0
	task.lastErr = ""
	m.mu.Unlock()

	go func() {
		defer recoverDaemonPanic("voiceengine.install")
		err := m.runInstall(ctx, engine, tier, mode)
		m.mu.Lock()
		task.installing = false
		task.cancel = nil
		if err != nil {
			if errors.Is(err, context.Canceled) {
				task.stage = ""
				task.lastErr = "已取消安装"
			} else {
				task.lastErr = err.Error()
			}
			m.mu.Unlock()
			return
		}
		task.stage = ""
		task.downloaded = 0
		task.total = 0
		task.lastErr = ""
		readyCallback := m.onEngineReady
		m.mu.Unlock()
		if readyCallback != nil {
			readyCallback(engine)
		}
	}()
	return nil
}

// CancelInstall 取消正在进行的下载或环境构建。
func (m *Manager) CancelInstall(engine EngineID) error {
	if _, ok := KnownEngine(string(engine)); !ok {
		return fmt.Errorf("不支持的本地引擎：%s", engine)
	}
	m.mu.Lock()
	task := m.tasks[engine]
	cancel := task.cancel
	m.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	return nil
}

// Uninstall 停止对应守护进程并删除该引擎占用的模型与虚拟环境目录。
func (m *Manager) Uninstall(engine EngineID) error {
	if _, ok := KnownEngine(string(engine)); !ok {
		return fmt.Errorf("不支持的本地引擎：%s", engine)
	}
	_ = m.CancelInstall(engine)
	switch engine {
	case EngineCosyVoice:
		m.cosyDaemon.ForceStop()
	case EngineSeedVC:
		m.seedVCDaemon.ForceStop()
	}
	m.mu.Lock()
	if task := m.tasks[engine]; task != nil {
		task.lastErr = ""
		task.stage = ""
	}
	m.mu.Unlock()
	return os.RemoveAll(m.engineDir(engine))
}

// Wakeup 手动唤醒常驻推理守护进程做预热。
func (m *Manager) Wakeup(ctx context.Context, engine EngineID) error {
	switch engine {
	case EngineCosyVoice:
		if !m.pythonEngineInstalled(EngineCosyVoice) {
			return wrapEngineNotInstalled("CosyVoice 2")
		}
		return m.cosyDaemon.Warmup(ctx)
	case EngineSeedVC:
		if !m.pythonEngineInstalled(EngineSeedVC) {
			return wrapEngineNotInstalled("Seed-VC")
		}
		return m.seedVCDaemon.Warmup(ctx)
	default:
		return fmt.Errorf("引擎 %s 按次执行，无需常驻唤醒", engine)
	}
}

// Sleep 手动将守护进程置于休眠状态以立即释放显存。
func (m *Manager) Sleep(engine EngineID) error {
	switch engine {
	case EngineCosyVoice:
		return m.cosyDaemon.Sleep()
	case EngineSeedVC:
		return m.seedVCDaemon.Sleep()
	default:
		return nil
	}
}

func (m *Manager) updateTaskProgress(engine EngineID, stage string, downloaded, total int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	task := m.tasks[engine]
	if stage != "" {
		task.stage = stage
	}
	task.downloaded = downloaded
	task.total = total
}

func (m *Manager) runInstall(ctx context.Context, engine EngineID, tier string, mode MirrorMode) error {
	if m.installerHook != nil {
		return m.installerHook(ctx, m, engine, tier, mode)
	}
	switch engine {
	case EngineWhisper:
		return m.installWhisper(ctx, tier, mode)
	case EngineCosyVoice:
		return m.installCosyVoice(ctx, mode)
	case EngineSeedVC:
		return m.installSeedVC(ctx, mode)
	default:
		return fmt.Errorf("未知引擎：%s", engine)
	}
}

func (m *Manager) installWhisper(ctx context.Context, tierID string, mode MirrorMode) error {
	spec, ok := whisperTierByID(tierID)
	if !ok {
		return fmt.Errorf("未知的 Whisper 档位：%s", tierID)
	}
	dest := m.whisperModelPath(spec.FileName)
	urls := candidateModelURLs(mode, spec.HFPath, spec.MSPath)
	m.updateTaskProgress(EngineWhisper, "正在下载 "+spec.Label, 0, spec.ApproxBytes)
	if err := downloadFileWithFallback(ctx, m.httpClient, urls, dest, spec.ApproxBytes, func(dl, total int64) {
		m.updateTaskProgress(EngineWhisper, "正在下载 "+spec.Label, dl, total)
	}); err != nil {
		return fmt.Errorf("下载 Whisper 权重失败：%w", err)
	}
	if binPath, _ := m.resolveWhisperBinary(); binPath == "" {
		m.updateTaskProgress(EngineWhisper, "正在准备 whisper-cli 可执行程序", spec.ApproxBytes, spec.ApproxBytes)
		if err := m.installWhisperBinary(ctx, mode); err != nil {
			return err
		}
	}
	m.mu.Lock()
	m.settings.WhisperTier = spec.ID
	_ = writeJSONFileAtomic(m.settingsPath(), m.settings)
	m.mu.Unlock()
	return nil
}

func (m *Manager) installWhisperBinary(ctx context.Context, mode MirrorMode) error {
	if err := os.MkdirAll(m.binDir(), 0o755); err != nil {
		return err
	}
	if runtime.GOOS == "windows" && runtime.GOARCH == "amd64" {
		rawURL := "https://github.com/ggml-org/whisper.cpp/releases/latest/download/whisper-bin-x64.zip"
		zipPath := filepath.Join(m.binDir(), ".whisper-win.zip")
		defer func() { _ = os.Remove(zipPath) }()
		if err := downloadFileWithFallback(ctx, m.httpClient, candidateGitHubURLs(mode, rawURL, m.ghMirror, ctx), zipPath, 15<<20, nil); err != nil {
			return fmt.Errorf("下载 Windows 版 whisper-cli 失败：%w", err)
		}
		return extractZipFlatExecutables(zipPath, m.binDir())
	}
	if runtime.GOOS == "darwin" {
		if brew, err := exec.LookPath("brew"); err == nil && brew != "" {
			if out, brewErr := procgroup.CommandContext(ctx, brew, "install", "whisper-cpp").CombinedOutput(); brewErr == nil {
				if p, _ := m.resolveWhisperBinary(); p != "" {
					return nil
				}
			} else {
				_ = out
			}
		}
	}
	cmake, err := exec.LookPath("cmake")
	if err != nil || cmake == "" {
		if runtime.GOOS == "darwin" {
			return errors.New("未找到 whisper-cli，请安装 Homebrew（brew install whisper-cpp）或 CMake（xcode-select --install && brew install cmake）")
		}
		return errors.New("未找到 whisper-cli，请先在系统中安装 cmake 与 C++ 编译器（如 apt install cmake build-essential）")
	}
	srcArchive := filepath.Join(m.engineDir(EngineWhisper), ".whisper-src.tar.gz")
	srcDir := filepath.Join(m.engineDir(EngineWhisper), "src")
	defer func() {
		_ = os.Remove(srcArchive)
		_ = os.RemoveAll(srcDir)
	}()
	rawURL := "https://github.com/ggml-org/whisper.cpp/archive/refs/heads/master.tar.gz"
	if err := downloadFileWithFallback(ctx, m.httpClient, candidateGitHubURLs(mode, rawURL, m.ghMirror, ctx), srcArchive, 12<<20, nil); err != nil {
		return fmt.Errorf("下载 whisper.cpp 源码失败：%w", err)
	}
	if err := extractTarGzStripTop(srcArchive, srcDir); err != nil {
		return fmt.Errorf("解压 whisper.cpp 源码失败：%w", err)
	}
	buildDir := filepath.Join(srcDir, "build")
	cmakeArgs := []string{"-S", srcDir, "-B", buildDir, "-DCMAKE_BUILD_TYPE=Release", "-DBUILD_SHARED_LIBS=OFF", "-DWHISPER_BUILD_TESTS=OFF", "-DWHISPER_BUILD_EXAMPLES=ON"}
	if runtime.GOOS == "darwin" {
		cmakeArgs = append(cmakeArgs, "-DGGML_METAL=ON")
	}
	if out, err := procgroup.CommandContext(ctx, cmake, cmakeArgs...).CombinedOutput(); err != nil {
		return fmt.Errorf("配置 whisper-cli 编译失败：%w: %s", err, lastLines(string(out), 6))
	}
	if out, err := procgroup.CommandContext(ctx, cmake, "--build", buildDir, "--config", "Release", "--target", "whisper-cli", "-j", "4").CombinedOutput(); err != nil {
		return fmt.Errorf("编译 whisper-cli 失败：%w: %s", err, lastLines(string(out), 6))
	}
	built := filepath.Join(buildDir, "bin", "whisper-cli")
	file, err := os.Open(built)
	if err != nil {
		return fmt.Errorf("读取编译产物 whisper-cli 失败：%w", err)
	}
	defer func() { _ = file.Close() }()
	return writeExecutableAtomic(file, filepath.Join(m.binDir(), "whisper-cli"))
}

func (m *Manager) venvPythonPath(engine EngineID) string {
	venv := filepath.Join(m.engineDir(engine), "venv")
	if runtime.GOOS == "windows" {
		return filepath.Join(venv, "Scripts", "python.exe")
	}
	return filepath.Join(venv, "bin", "python")
}

func (m *Manager) uvPipInstall(ctx context.Context, uvBin, venvDir string, mode MirrorMode, extraArgs ...string) error {
	args := []string{"pip", "install", "--python", venvDir}
	if mode == MirrorCN {
		args = append(args, "--index-url", "https://pypi.tuna.tsinghua.edu.cn/simple")
	}
	args = append(args, extraArgs...)
	cmd := procgroup.CommandContext(ctx, uvBin, args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		if mode == MirrorAuto {
			// 自动模式下首次安装失败自动切换清华源重试一次。
			retryArgs := append([]string{"pip", "install", "--python", venvDir, "--index-url", "https://pypi.tuna.tsinghua.edu.cn/simple"}, extraArgs...)
			if _, retryErr := procgroup.CommandContext(ctx, uvBin, retryArgs...).CombinedOutput(); retryErr == nil {
				return nil
			}
		}
		return fmt.Errorf("%w: %s", err, lastLines(string(out), 8))
	}
	return nil
}

func hasNvidiaGPU() bool {
	if runtime.GOOS == "darwin" {
		return false
	}
	nvidia, err := exec.LookPath("nvidia-smi")
	if err != nil || nvidia == "" {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	return procgroup.CommandContext(ctx, nvidia, "-L").Run() == nil
}

func (m *Manager) installTorchInVenv(ctx context.Context, uvBin, venvDir string, mode MirrorMode, engine EngineID) error {
	torch, audio := "torch", "torchaudio"
	if engine == EngineSeedVC {
		// Seed-VC 直接用 torchaudio.save 写 WAV。2.9 起需要额外的 TorchCodec。
		torch, audio = "torch<2.9", "torchaudio<2.9"
	}
	if hasNvidiaGPU() && mode != MirrorCN {
		err := m.uvPipInstall(ctx, uvBin, venvDir, mode, "--extra-index-url", "https://download.pytorch.org/whl/cu124", torch, audio)
		if err == nil {
			return nil
		}
	}
	return m.uvPipInstall(ctx, uvBin, venvDir, mode, torch, audio)
}

func (m *Manager) installCosyVoice(ctx context.Context, mode MirrorMode) error {
	baseDir := m.engineDir(EngineCosyVoice)
	if err := os.MkdirAll(baseDir, 0o755); err != nil {
		return err
	}
	m.updateTaskProgress(EngineCosyVoice, "正在准备独立 uv 运行时管理器", 0, cosyVoiceApproxBytes)
	uvBin, err := m.ensureUVBinary(ctx, mode, nil)
	if err != nil {
		return err
	}

	repoDir := filepath.Join(baseDir, "repo")
	if _, statErr := os.Stat(filepath.Join(repoDir, "cosyvoice")); statErr != nil {
		m.updateTaskProgress(EngineCosyVoice, "正在拉取 CosyVoice 2 推理框架", 20<<20, cosyVoiceApproxBytes)
		repoTar := filepath.Join(baseDir, ".cosyvoice-repo.tar.gz")
		defer func() { _ = os.Remove(repoTar) }()
		repoURL := "https://github.com/FunAudioLLM/CosyVoice/archive/refs/heads/main.tar.gz"
		if err := downloadFileWithFallback(ctx, m.httpClient, candidateGitHubURLs(mode, repoURL, m.ghMirror, ctx), repoTar, 15<<20, nil); err != nil {
			return fmt.Errorf("拉取 CosyVoice 仓库失败：%w", err)
		}
		if err := extractTarGzStripTop(repoTar, repoDir); err != nil {
			return fmt.Errorf("解压 CosyVoice 仓库失败：%w", err)
		}
	}

	matchaDir := filepath.Join(repoDir, "third_party", "Matcha-TTS")
	if _, statErr := os.Stat(filepath.Join(matchaDir, "matcha")); statErr != nil {
		m.updateTaskProgress(EngineCosyVoice, "正在补齐 Matcha-TTS 声学子模块", 50<<20, cosyVoiceApproxBytes)
		matchaTar := filepath.Join(baseDir, ".matcha-repo.tar.gz")
		defer func() { _ = os.Remove(matchaTar) }()
		matchaURL := "https://github.com/shivammehta25/Matcha-TTS/archive/refs/heads/main.tar.gz"
		if err := downloadFileWithFallback(ctx, m.httpClient, candidateGitHubURLs(mode, matchaURL, m.ghMirror, ctx), matchaTar, 8<<20, nil); err != nil {
			return fmt.Errorf("拉取 Matcha-TTS 子模块失败：%w", err)
		}
		if err := extractTarGzStripTop(matchaTar, matchaDir); err != nil {
			return fmt.Errorf("解压 Matcha-TTS 子模块失败：%w", err)
		}
	}

	venvDir := filepath.Join(baseDir, "venv")
	m.updateTaskProgress(EngineCosyVoice, "正在创建 Python 3.10 隔离虚拟环境", 90<<20, cosyVoiceApproxBytes)
	venvArgs := []string{"venv", "--python", "3.10", "--allow-existing", venvDir}
	if out, err := procgroup.CommandContext(ctx, uvBin, venvArgs...).CombinedOutput(); err != nil {
		return fmt.Errorf("创建虚拟环境失败：%w: %s", err, lastLines(string(out), 6))
	}

	m.updateTaskProgress(EngineCosyVoice, "正在安装 PyTorch 加速后端（MPS / CUDA）", 200<<20, cosyVoiceApproxBytes)
	if err := m.installTorchInVenv(ctx, uvBin, venvDir, mode, EngineCosyVoice); err != nil {
		return fmt.Errorf("安装 PyTorch 失败：%w", err)
	}

	m.updateTaskProgress(EngineCosyVoice, "正在安装 CosyVoice 2 语音推理依赖", 520<<20, cosyVoiceApproxBytes)
	pkgs := []string{
		"numpy<2", "scipy", "librosa", "soundfile", "omegaconf", "hydra-core",
		"HyperPyYAML", "conformer", "diffusers", "transformers", "einops",
		"onnxruntime", "huggingface_hub", "modelscope", "inflect", "wetext", "lightning",
	}
	if err := m.uvPipInstall(ctx, uvBin, venvDir, mode, pkgs...); err != nil {
		return fmt.Errorf("安装 CosyVoice 2 依赖包失败：%w", err)
	}

	fetchPy, err := writeEmbeddedScript(baseDir, "model_fetch.py", modelFetchScript)
	if err != nil {
		return err
	}
	if _, err := writeEmbeddedScript(baseDir, "cosyvoice_worker.py", cosyVoiceWorkerScript); err != nil {
		return err
	}

	modelDir := filepath.Join(baseDir, "models", "CosyVoice2-0.5B")
	if err := m.runPythonModelFetch(ctx, EngineCosyVoice, m.venvPythonPath(EngineCosyVoice), fetchPy,
		"FunAudioLLM/CosyVoice2-0.5B", "iic/CosyVoice2-0.5B", modelDir, mode, cosyVoiceApproxBytes, "CosyVoice2-0.5B 权重"); err != nil {
		return err
	}

	return writeJSONFileAtomic(filepath.Join(baseDir, ".installed.json"), map[string]any{
		"engine":       EngineCosyVoice,
		"installed_at": time.Now().Format(time.RFC3339),
	})
}

func (m *Manager) installSeedVC(ctx context.Context, mode MirrorMode) error {
	baseDir := m.engineDir(EngineSeedVC)
	if err := os.MkdirAll(baseDir, 0o755); err != nil {
		return err
	}
	m.updateTaskProgress(EngineSeedVC, "正在准备独立 uv 运行时管理器", 0, seedVCApproxBytes)
	uvBin, err := m.ensureUVBinary(ctx, mode, nil)
	if err != nil {
		return err
	}

	repoDir := filepath.Join(baseDir, "repo")
	if _, statErr := os.Stat(filepath.Join(repoDir, "inference.py")); statErr != nil {
		m.updateTaskProgress(EngineSeedVC, "正在拉取 Seed-VC 零样本歌声转换框架", 20<<20, seedVCApproxBytes)
		repoTar := filepath.Join(baseDir, ".seedvc-repo.tar.gz")
		defer func() { _ = os.Remove(repoTar) }()
		repoURL := "https://github.com/Plachtaa/seed-vc/archive/refs/heads/main.tar.gz"
		if err := downloadFileWithFallback(ctx, m.httpClient, candidateGitHubURLs(mode, repoURL, m.ghMirror, ctx), repoTar, 20<<20, nil); err != nil {
			return fmt.Errorf("拉取 Seed-VC 仓库失败：%w", err)
		}
		if err := extractTarGzStripTop(repoTar, repoDir); err != nil {
			return fmt.Errorf("解压 Seed-VC 仓库失败：%w", err)
		}
	}

	venvDir := filepath.Join(baseDir, "venv")
	m.updateTaskProgress(EngineSeedVC, "正在创建 Python 3.10 隔离虚拟环境", 80<<20, seedVCApproxBytes)
	if out, err := procgroup.CommandContext(ctx, uvBin, "venv", "--python", "3.10", "--allow-existing", venvDir).CombinedOutput(); err != nil {
		return fmt.Errorf("创建虚拟环境失败：%w: %s", err, lastLines(string(out), 6))
	}

	m.updateTaskProgress(EngineSeedVC, "正在安装 PyTorch 加速后端（MPS / CUDA）", 180<<20, seedVCApproxBytes)
	if err := m.installTorchInVenv(ctx, uvBin, venvDir, mode, EngineSeedVC); err != nil {
		return fmt.Errorf("安装 PyTorch 失败：%w", err)
	}

	m.updateTaskProgress(EngineSeedVC, "正在安装 Demucs 伴奏分离与 Seed-VC 依赖", 450<<20, seedVCApproxBytes)
	// length_regulator 导入 dac，只有 descript-audiotools 不够。
	// 按上游的 Mac 依赖固定 SciPy，避免新版 macOS 拒绝加载 _spropack。
	pkgs := []string{
		"numpy<2", "scipy==1.13.1", "librosa==0.10.2", "soundfile", "demucs",
		"transformers==4.46.3", "huggingface_hub==0.36.0", "setuptools<81",
		"einops", "munch", "pyyaml", "descript-audio-codec==1.0.0", "accelerate", "jiwer",
	}
	if err := m.uvPipInstall(ctx, uvBin, venvDir, mode, pkgs...); err != nil {
		return fmt.Errorf("安装 Seed-VC 依赖包失败：%w", err)
	}

	fetchPy, err := writeEmbeddedScript(baseDir, "model_fetch.py", modelFetchScript)
	if err != nil {
		return err
	}
	if _, err := writeEmbeddedScript(baseDir, "seedvc_worker.py", seedVCWorkerScript); err != nil {
		return err
	}

	cacheDir := filepath.Join(baseDir, "cache")
	if err := m.runPythonModelFetch(ctx, EngineSeedVC, m.venvPythonPath(EngineSeedVC), fetchPy,
		"Plachta/Seed-VC", "", filepath.Join(cacheDir, "seedvc-weights"), mode, seedVCApproxBytes, "Seed-VC F0 唱歌模型"); err != nil {
		return err
	}

	return writeJSONFileAtomic(filepath.Join(baseDir, ".installed.json"), map[string]any{
		"engine":       EngineSeedVC,
		"installed_at": time.Now().Format(time.RFC3339),
	})
}

func (m *Manager) runPythonModelFetch(ctx context.Context, engine EngineID, pythonBin, scriptPath, hfRepo, msRepo, localDir string, mode MirrorMode, approxBytes int64, label string) error {
	args := []string{
		scriptPath,
		"--hf-repo", hfRepo,
		"--ms-repo", msRepo,
		"--local-dir", localDir,
		"--mirror-mode", string(mode),
		"--approx-bytes", fmt.Sprintf("%d", approxBytes),
		"--label", label,
	}
	cmd := procgroup.CommandContext(ctx, pythonBin, args...)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	errTail := &tailBuffer{limit: 4096}
	cmd.Stderr = errTail

	if err := cmd.Start(); err != nil {
		return fmt.Errorf("启动模型下载器失败：%w", err)
	}
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 64<<10), 256<<10)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		raw, ok := strings.CutPrefix(line, "DIANA_PROGRESS:")
		if !ok {
			continue
		}
		var progress struct {
			Stage      string `json:"stage"`
			Downloaded int64  `json:"downloaded"`
			Total      int64  `json:"total"`
		}
		if json.Unmarshal([]byte(raw), &progress) == nil {
			m.updateTaskProgress(engine, progress.Stage, progress.Downloaded, progress.Total)
		}
	}
	if waitErr := cmd.Wait(); waitErr != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		detail := strings.TrimSpace(errTail.String())
		if detail != "" {
			return fmt.Errorf("拉取 %s 失败：%s", label, lastLines(detail, 6))
		}
		return fmt.Errorf("拉取 %s 失败：%w", label, waitErr)
	}
	return nil
}

func (m *Manager) cosyVoiceLaunchSpec(port int) (daemonLaunchSpec, error) {
	baseDir := m.engineDir(EngineCosyVoice)
	workerPath, err := writeEmbeddedScript(baseDir, "cosyvoice_worker.py", cosyVoiceWorkerScript)
	if err != nil {
		return daemonLaunchSpec{}, err
	}
	return daemonLaunchSpec{
		Command: m.venvPythonPath(EngineCosyVoice),
		Args: []string{
			workerPath,
			"--host", "127.0.0.1",
			"--port", fmt.Sprintf("%d", port),
			"--repo-dir", filepath.Join(baseDir, "repo"),
			"--model-dir", filepath.Join(baseDir, "models", "CosyVoice2-0.5B"),
		},
		Dir:  baseDir,
		Env:  os.Environ(),
		Port: port,
	}, nil
}

func (m *Manager) seedVCLaunchSpec(port int) (daemonLaunchSpec, error) {
	baseDir := m.engineDir(EngineSeedVC)
	workerPath, err := writeEmbeddedScript(baseDir, "seedvc_worker.py", seedVCWorkerScript)
	if err != nil {
		return daemonLaunchSpec{}, err
	}
	mode := m.Settings().MirrorMode
	return daemonLaunchSpec{
		Command: m.venvPythonPath(EngineSeedVC),
		Args: []string{
			workerPath,
			"--host", "127.0.0.1",
			"--port", fmt.Sprintf("%d", port),
			"--repo-dir", filepath.Join(baseDir, "repo"),
			"--cache-dir", filepath.Join(baseDir, "cache"),
			"--mirror-mode", string(mode),
		},
		Dir:  baseDir,
		Env:  os.Environ(),
		Port: port,
	}, nil
}

// WhisperRouteDefaults 返回已安装的本机 Whisper 命令路径和当前选中档位的权重路径。
func (m *Manager) WhisperRouteDefaults() (command, modelPath string, ok bool) {
	if m == nil {
		return "", "", false
	}
	binPath, _ := m.resolveWhisperBinary()
	if binPath == "" {
		return "", "", false
	}
	m.mu.Lock()
	activeTier := m.settings.WhisperTier
	m.mu.Unlock()

	if spec, found := whisperTierByID(activeTier); found {
		candidate := m.whisperModelPath(spec.FileName)
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() && info.Size() > 1024 {
			return binPath, candidate, true
		}
	}
	for _, spec := range whisperTierSpecs {
		candidate := m.whisperModelPath(spec.FileName)
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() && info.Size() > 1024 {
			return binPath, candidate, true
		}
	}
	return "", "", false
}

// CosyVoiceInstalled 报告本地 CosyVoice 2 是否已安装完成。
func (m *Manager) CosyVoiceInstalled() bool {
	return m != nil && m.pythonEngineInstalled(EngineCosyVoice)
}

// SeedVCInstalled 报告本地 Seed-VC 翻唱引擎是否已安装完成。
func (m *Manager) SeedVCInstalled() bool {
	return m != nil && m.pythonEngineInstalled(EngineSeedVC)
}

func (m *Manager) voiceWavPath(id string) string {
	return filepath.Join(m.voicesDir(), id+".wav")
}

// ResolveVoice 查找指定 ID（留空时取默认激活声音卡）的元信息与本地 WAV 路径。
func (m *Manager) ResolveVoice(voiceID string) (VoicePack, string, bool) {
	if m == nil {
		return VoicePack{}, "", false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	target := strings.TrimSpace(voiceID)
	if target == "" {
		target = m.settings.ActiveVoiceID
	}
	for _, v := range m.voices {
		if v.ID == target || strings.EqualFold(v.Name, target) {
			path := m.voiceWavPath(v.ID)
			if _, err := os.Stat(path); err == nil {
				return v, path, true
			}
		}
	}
	if target == "" && len(m.voices) > 0 {
		v := m.voices[0]
		path := m.voiceWavPath(v.ID)
		if _, err := os.Stat(path); err == nil {
			return v, path, true
		}
	}
	return VoicePack{}, "", false
}

// edgeVoiceNamePattern 匹配 Edge / Azure 朗读的音色名，长短两种写法都认：
// zh-CN-XiaoyiNeural、zh-CN-liaoning-XiaobeiNeural、
// Microsoft Server Speech Text to Speech Voice (zh-CN, XiaoyiNeural)。
var edgeVoiceNamePattern = regexp.MustCompile(`(?i)^(?:[a-z]{2,3}(?:-[a-z0-9]+)+-[a-z0-9:]+Neural|Microsoft Server Speech Text to Speech Voice \(.+\))$`)

// resolveSpeechVoice 为语音合成挑声音卡。TTS 的 voice 参数由主引擎和 Edge 兜底共用，
// 从 Edge 切过来时会留着 Edge 音色名，这种值改用默认声音卡；其他对不上的名字照实报错，
// 免得填错名字时悄悄换了声音。
func (m *Manager) resolveSpeechVoice(voiceID string) (VoicePack, string, error) {
	name := strings.TrimSpace(voiceID)
	pack, wavPath, ok := m.ResolveVoice(name)
	if !ok && edgeVoiceNamePattern.MatchString(name) {
		name = ""
		pack, wavPath, ok = m.ResolveVoice(name)
	}
	if ok {
		return pack, wavPath, nil
	}
	m.mu.Lock()
	uploaded := len(m.voices) > 0
	m.mu.Unlock()
	switch {
	case !uploaded:
		return VoicePack{}, "", errors.New("尚未上传角色参考音频，请在“模型提供商 → 本地语音与唱歌引擎”上传一段 3～15 秒干音")
	case name != "":
		return VoicePack{}, "", fmt.Errorf("找不到声音卡“%s”，请核对音色里填的名称或 ID，留空则用默认声音卡", name)
	default:
		return VoicePack{}, "", errors.New("默认声音卡的参考音频文件不存在，请在“模型提供商 → 本地语音与唱歌引擎”换一张声音卡或重新上传")
	}
}

// SaveVoice 上传并规整一段角色参考音频（自动转 24kHz 单声道 WAV，截取前 25 秒）。
func (m *Manager) SaveVoice(ctx context.Context, name, promptText string, rawAudio []byte) (VoicePack, error) {
	if len(rawAudio) == 0 {
		return VoicePack{}, errors.New("音频文件不能为空")
	}
	if len(rawAudio) > maxVoiceUploadBytes {
		return VoicePack{}, errors.New("参考音频不能超过 32 MB")
	}
	name = strings.TrimSpace(name)
	if name == "" {
		name = "默认角色音色"
	}
	if err := os.MkdirAll(m.voicesDir(), 0o755); err != nil {
		return VoicePack{}, err
	}
	id := "voice_" + strings.ReplaceAll(uuid.NewString()[:8], "-", "")
	destPath := m.voiceWavPath(id)

	duration, err := normalizeReferenceAudio(ctx, rawAudio, destPath)
	if err != nil {
		return VoicePack{}, err
	}
	info, err := os.Stat(destPath)
	if err != nil {
		return VoicePack{}, err
	}
	pack := VoicePack{
		ID:              id,
		Name:            name,
		PromptText:      strings.TrimSpace(promptText),
		DurationSeconds: duration,
		SizeBytes:       info.Size(),
		CreatedAt:       time.Now().UTC(),
	}

	m.mu.Lock()
	m.voices = append(m.voices, pack)
	if m.settings.ActiveVoiceID == "" {
		m.settings.ActiveVoiceID = pack.ID
		_ = writeJSONFileAtomic(m.settingsPath(), m.settings)
	}
	saveErr := writeJSONFileAtomic(m.voicesPath(), m.voices)
	m.mu.Unlock()
	if saveErr != nil {
		_ = os.Remove(destPath)
		return VoicePack{}, saveErr
	}
	return pack, nil
}

// DeleteVoice 删除指定角色声音卡并自动回退默认激活项。
func (m *Manager) DeleteVoice(id string) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return errors.New("缺少声音卡 ID")
	}
	m.mu.Lock()
	idx := -1
	for i, v := range m.voices {
		if v.ID == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		m.mu.Unlock()
		return errors.New("未找到该角色参考音频")
	}
	m.voices = append(m.voices[:idx], m.voices[idx+1:]...)
	m.reconcileActiveVoiceLocked()
	_ = writeJSONFileAtomic(m.settingsPath(), m.settings)
	err := writeJSONFileAtomic(m.voicesPath(), m.voices)
	m.mu.Unlock()
	_ = os.Remove(m.voiceWavPath(id))
	return err
}

// SynthesizeCosyVoice 按需唤醒本地 CosyVoice 2 守护进程并合成 WAV 语音。
func (m *Manager) SynthesizeCosyVoice(ctx context.Context, text, voiceID, instruct string, speed float64) ([]byte, error) {
	if m == nil || !m.pythonEngineInstalled(EngineCosyVoice) {
		return nil, wrapEngineNotInstalled("CosyVoice 2")
	}
	text = strings.TrimSpace(text)
	if text == "" {
		return nil, errors.New("合成文本不能为空")
	}
	pack, wavPath, err := m.resolveSpeechVoice(voiceID)
	if err != nil {
		return nil, err
	}

	endpoint, release, err := m.cosyDaemon.Acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer release()

	payload, err := json.Marshal(map[string]any{
		"text":           text,
		"ref_audio_path": wavPath,
		"prompt_text":    pack.PromptText,
		"instruct":       strings.TrimSpace(instruct),
		"speed":          speed,
	})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(endpoint, "/")+"/tts", bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := m.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("请求本地 CosyVoice 2 失败：%w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, parseWorkerError("CosyVoice 2", resp.StatusCode, body)
	}
	return body, nil
}

// ConvertSongCover 按需唤醒 Seed-VC 守护进程，对原曲做人声伴奏分离并翻唱为角色音色。
func (m *Manager) ConvertSongCover(ctx context.Context, sourceAudioPath, voiceID string, pitchShift int) (string, error) {
	if m == nil || !m.pythonEngineInstalled(EngineSeedVC) {
		return "", wrapEngineNotInstalled("Seed-VC")
	}
	_, refWavPath, ok := m.ResolveVoice(voiceID)
	if !ok {
		return "", errors.New("尚未上传角色参考音频，请在“模型提供商 → 本地语音与唱歌引擎”上传一段 3～15 秒干音后再翻唱")
	}
	endpoint, release, err := m.seedVCDaemon.Acquire(ctx)
	if err != nil {
		return "", err
	}
	defer release()

	outFile, err := os.CreateTemp(filepath.Dir(sourceAudioPath), "diana-cover-*.wav")
	if err != nil {
		return "", err
	}
	outPath := outFile.Name()
	_ = outFile.Close()

	payload, err := json.Marshal(map[string]any{
		"source_audio":    sourceAudioPath,
		"target_voice":    refWavPath,
		"output_audio":    outPath,
		"pitch_shift":     pitchShift,
		"diffusion_steps": 30,
		"separate_vocals": true,
	})
	if err != nil {
		_ = os.Remove(outPath)
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(endpoint, "/")+"/cover", bytes.NewReader(payload))
	if err != nil {
		_ = os.Remove(outPath)
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := m.httpClient.Do(req)
	if err != nil {
		_ = os.Remove(outPath)
		return "", fmt.Errorf("请求本地 Seed-VC 翻唱失败：%w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode != http.StatusOK {
		_ = os.Remove(outPath)
		return "", parseWorkerError("Seed-VC", resp.StatusCode, body)
	}
	if info, statErr := os.Stat(outPath); statErr != nil || info.Size() == 0 {
		_ = os.Remove(outPath)
		return "", errors.New("Seed-VC 未产出有效的翻唱音频文件")
	}
	return outPath, nil
}

// TestResult 是控制台测试本机引擎后返回的结构化实测结果。
type TestResult struct {
	Engine      EngineID `json:"engine"`
	OK          bool     `json:"ok"`
	DurationMS  int64    `json:"duration_ms"`
	Device      string   `json:"device,omitempty"`
	Detail      string   `json:"detail,omitempty"`
	Transcript  string   `json:"transcript,omitempty"`
	AudioBase64 string   `json:"audio_base64,omitempty"`
	MediaType   string   `json:"media_type,omitempty"`
}

// TestEngine 对指定本机引擎做一次真实端到端测试（Whisper 识别 / CosyVoice 合成 / Seed-VC 翻唱）。
func (m *Manager) TestEngine(ctx context.Context, engine EngineID, text, instruct string, audio []byte) (TestResult, error) {
	started := time.Now()
	switch engine {
	case EngineWhisper:
		cmdPath, modelPath, ok := m.WhisperRouteDefaults()
		if !ok {
			return TestResult{}, wrapEngineNotInstalled("Whisper 语音识别")
		}
		tmpDir, err := os.MkdirTemp("", "diana-whisper-test-")
		if err != nil {
			return TestResult{}, err
		}
		defer func() { _ = os.RemoveAll(tmpDir) }()
		wavPath := filepath.Join(tmpDir, "input.wav")
		if len(audio) > 0 {
			if _, err := normalizeAudio16kWAV(ctx, audio, wavPath); err != nil {
				return TestResult{}, err
			}
		} else if pack, refPath, hasVoice := m.ResolveVoice(""); hasVoice {
			raw, readErr := os.ReadFile(refPath)
			if readErr != nil {
				return TestResult{}, readErr
			}
			if _, err := normalizeAudio16kWAV(ctx, raw, wavPath); err != nil {
				return TestResult{}, err
			}
			_ = pack
		} else {
			if err := os.WriteFile(wavPath, synthesizeProbeWAV(16000, 1.2), 0o600); err != nil {
				return TestResult{}, err
			}
		}
		prefix := filepath.Join(tmpDir, "out")
		out, err := procgroup.CommandContext(ctx, cmdPath, "-m", modelPath, "-f", wavPath, "-otxt", "-of", prefix).CombinedOutput()
		if err != nil {
			return TestResult{}, fmt.Errorf("Whisper 测试失败：%w: %s", err, lastLines(string(out), 4))
		}
		transcript := ""
		if body, readErr := os.ReadFile(prefix + ".txt"); readErr == nil {
			transcript = strings.TrimSpace(string(body))
		} else {
			transcript = strings.TrimSpace(string(out))
		}
		return TestResult{
			Engine:     EngineWhisper,
			OK:         true,
			DurationMS: time.Since(started).Milliseconds(),
			Detail:     filepath.Base(modelPath),
			Transcript: transcript,
		}, nil

	case EngineCosyVoice:
		text = strings.TrimSpace(text)
		if text == "" {
			text = "你好呀，这是本机 CosyVoice 2 的测试语音喵。"
		}
		wav, err := m.SynthesizeCosyVoice(ctx, text, "", instruct, 1.0)
		if err != nil {
			return TestResult{}, err
		}
		snap := m.cosyDaemon.Snapshot()
		return TestResult{
			Engine:      EngineCosyVoice,
			OK:          true,
			DurationMS:  time.Since(started).Milliseconds(),
			Device:      snap.Device,
			Detail:      fmt.Sprintf("已生成 %.1f KB WAV", float64(len(wav))/1024.0),
			AudioBase64: base64.StdEncoding.EncodeToString(wav),
			MediaType:   "audio/wav",
		}, nil

	case EngineSeedVC:
		tmpDir, err := os.MkdirTemp("", "diana-seedvc-test-")
		if err != nil {
			return TestResult{}, err
		}
		defer func() { _ = os.RemoveAll(tmpDir) }()
		srcPath := filepath.Join(tmpDir, "source.wav")
		if len(audio) > 0 {
			if err := os.WriteFile(srcPath, audio, 0o600); err != nil {
				return TestResult{}, err
			}
		} else {
			if err := os.WriteFile(srcPath, synthesizeProbeWAV(44100, 2.0), 0o600); err != nil {
				return TestResult{}, err
			}
		}
		outPath, err := m.ConvertSongCover(ctx, srcPath, "", 0)
		if err != nil {
			return TestResult{}, err
		}
		defer func() { _ = os.Remove(outPath) }()
		wav, err := os.ReadFile(outPath)
		if err != nil {
			return TestResult{}, err
		}
		snap := m.seedVCDaemon.Snapshot()
		return TestResult{
			Engine:      EngineSeedVC,
			OK:          true,
			DurationMS:  time.Since(started).Milliseconds(),
			Device:      snap.Device,
			Detail:      fmt.Sprintf("已生成 %.1f KB 翻唱试听", float64(len(wav))/1024.0),
			AudioBase64: base64.StdEncoding.EncodeToString(wav),
			MediaType:   "audio/wav",
		}, nil

	default:
		return TestResult{}, fmt.Errorf("不支持测试引擎：%s", engine)
	}
}

func normalizeAudio16kWAV(ctx context.Context, raw []byte, destWavPath string) (float64, error) {
	if ffmpeg, err := exec.LookPath("ffmpeg"); err == nil && ffmpeg != "" {
		tmpIn, err := os.CreateTemp(filepath.Dir(destWavPath), ".probe-in-*")
		if err != nil {
			return 0, err
		}
		tmpInPath := tmpIn.Name()
		defer func() { _ = os.Remove(tmpInPath) }()
		if _, err := tmpIn.Write(raw); err != nil {
			_ = tmpIn.Close()
			return 0, err
		}
		_ = tmpIn.Close()
		out, err := procgroup.CommandContext(ctx, ffmpeg, "-hide_banner", "-loglevel", "error", "-y",
			"-i", tmpInPath, "-t", "30", "-ac", "1", "-ar", "16000", "-c:a", "pcm_s16le", destWavPath).CombinedOutput()
		if err != nil {
			return 0, fmt.Errorf("转换测试音频失败：%s", firstNonEmptyLine(string(out), err.Error()))
		}
		converted, err := os.ReadFile(destWavPath)
		if err != nil {
			return 0, err
		}
		dur, _ := parseWAVDurationSeconds(converted)
		return dur, nil
	}
	dur, ok := parseWAVDurationSeconds(raw)
	if !ok {
		return 0, errors.New("当前系统未安装 ffmpeg，请直接上传 WAV 格式音频")
	}
	return dur, os.WriteFile(destWavPath, raw, 0o600)
}

func synthesizeProbeWAV(sampleRate int, seconds float64) []byte {
	samples := int(float64(sampleRate) * seconds)
	pcm := make([]byte, samples*2)
	for i := 0; i < samples; i++ {
		t := float64(i) / float64(sampleRate)
		val := 0.25 * math.Sin(2*math.Pi*440.0*t) * math.Exp(-t*1.2)
		sample := int16(val * 32767)
		binary.LittleEndian.PutUint16(pcm[i*2:], uint16(sample))
	}
	var out bytes.Buffer
	out.WriteString("RIFF")
	_ = binary.Write(&out, binary.LittleEndian, uint32(36+len(pcm)))
	out.WriteString("WAVEfmt ")
	_ = binary.Write(&out, binary.LittleEndian, uint32(16))
	_ = binary.Write(&out, binary.LittleEndian, uint16(1))
	_ = binary.Write(&out, binary.LittleEndian, uint16(1))
	_ = binary.Write(&out, binary.LittleEndian, uint32(sampleRate))
	_ = binary.Write(&out, binary.LittleEndian, uint32(sampleRate*2))
	_ = binary.Write(&out, binary.LittleEndian, uint16(2))
	_ = binary.Write(&out, binary.LittleEndian, uint16(16))
	out.WriteString("data")
	_ = binary.Write(&out, binary.LittleEndian, uint32(len(pcm)))
	out.Write(pcm)
	return out.Bytes()
}

func parseWorkerError(name string, status int, body []byte) error {
	var parsed struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(body, &parsed) == nil && strings.TrimSpace(parsed.Error) != "" {
		return errors.New(strings.TrimSpace(parsed.Error))
	}
	text := strings.TrimSpace(string(body))
	if text == "" {
		return fmt.Errorf("%s 返回 HTTP %d", name, status)
	}
	return fmt.Errorf("%s 错误（HTTP %d）：%s", name, status, text)
}

func normalizeReferenceAudio(ctx context.Context, raw []byte, destWavPath string) (float64, error) {
	if ffmpeg, err := exec.LookPath("ffmpeg"); err == nil && ffmpeg != "" {
		tmpIn, err := os.CreateTemp(filepath.Dir(destWavPath), ".ref-in-*")
		if err != nil {
			return 0, err
		}
		tmpInPath := tmpIn.Name()
		defer func() { _ = os.Remove(tmpInPath) }()
		if _, err := tmpIn.Write(raw); err != nil {
			_ = tmpIn.Close()
			return 0, err
		}
		_ = tmpIn.Close()
		out, err := procgroup.CommandContext(ctx, ffmpeg, "-hide_banner", "-loglevel", "error", "-y",
			"-i", tmpInPath, "-t", "25", "-ac", "1", "-ar", "24000", "-c:a", "pcm_s16le", destWavPath).CombinedOutput()
		if err != nil {
			return 0, fmt.Errorf("转换参考音频失败：%s", firstNonEmptyLine(string(out), err.Error()))
		}
		converted, err := os.ReadFile(destWavPath)
		if err != nil {
			return 0, err
		}
		dur, _ := parseWAVDurationSeconds(converted)
		return dur, nil
	}
	dur, ok := parseWAVDurationSeconds(raw)
	if !ok {
		return 0, errors.New("当前系统未安装 ffmpeg，请直接上传标准 WAV 格式参考音频，或先安装 ffmpeg")
	}
	if err := os.WriteFile(destWavPath, raw, 0o644); err != nil {
		return 0, err
	}
	return dur, nil
}

func parseWAVDurationSeconds(data []byte) (float64, bool) {
	if len(data) < 44 || string(data[:4]) != "RIFF" || string(data[8:12]) != "WAVE" {
		return 0, false
	}
	byteRate := binary.LittleEndian.Uint32(data[28:32])
	if byteRate == 0 {
		return 0, true
	}
	payloadBytes := float64(len(data) - 44)
	return float64(int((payloadBytes/float64(byteRate))*10+0.5)) / 10.0, true
}

func firstNonEmptyLine(text, fallback string) string {
	for _, line := range strings.Split(text, "\n") {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			return trimmed
		}
	}
	return fallback
}

func lastLines(text string, n int) string {
	lines := strings.Split(strings.TrimSpace(text), "\n")
	if len(lines) <= n {
		return strings.TrimSpace(text)
	}
	return strings.TrimSpace(strings.Join(lines[len(lines)-n:], "\n"))
}
