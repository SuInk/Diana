// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

// Package voiceengine 管理数据目录 voice-engines/ 下的本地语音识别、零样本语音合成与
// 零样本歌声翻唱引擎：按需流式下载权重与隔离 Python 运行时、支持 HuggingFace 与
// ModelScope/国内镜像自动切换，并通过 procgroup 按需唤醒推理守护进程、闲置超时后
// 整组终止以释放显存。
package voiceengine

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// EngineID 标识一类受托管的本地语音或唱歌引擎。
type EngineID string

const (
	EngineWhisper   EngineID = "whisper"
	EngineCosyVoice EngineID = "cosyvoice"
	EngineSeedVC    EngineID = "seedvc"
)

// MirrorMode 控制模型权重、Python 包与仓库归档的下载源策略。
type MirrorMode string

const (
	MirrorAuto        MirrorMode = "auto"
	MirrorHuggingFace MirrorMode = "huggingface"
	MirrorCN          MirrorMode = "mirror"
)

// NormalizeMirrorMode 收敛用户提交的镜像策略，未知值落回 auto。
func NormalizeMirrorMode(raw string) MirrorMode {
	switch MirrorMode(strings.ToLower(strings.TrimSpace(raw))) {
	case MirrorHuggingFace:
		return MirrorHuggingFace
	case MirrorCN:
		return MirrorCN
	default:
		return MirrorAuto
	}
}

// EngineState 表示本地引擎当前的生命周期状态。
type EngineState string

const (
	StateNotInstalled EngineState = "not_installed"
	StateInstalling   EngineState = "installing"
	StateSleeping     EngineState = "sleeping"
	StateReady        EngineState = "ready"
	StateStarting     EngineState = "starting"
	StateRunning      EngineState = "running"
	StateFailed       EngineState = "failed"
)

const (
	DefaultIdleTimeoutMinutes = 8
	MinIdleTimeoutMinutes     = 1
	MaxIdleTimeoutMinutes     = 120
	DefaultWhisperTier        = "small"
)

// WhisperTierSpec 描述一档可选的 Whisper ggml 权重。
type WhisperTierSpec struct {
	ID          string `json:"id"`
	Label       string `json:"label"`
	FileName    string `json:"file_name"`
	ApproxBytes int64  `json:"approx_bytes"`
	Description string `json:"description"`
	HFPath      string `json:"-"`
	MSPath      string `json:"-"`
}

var whisperTierSpecs = []WhisperTierSpec{
	{
		ID:          "tiny",
		Label:       "Tiny（极速轻量 · 约 78 MB）",
		FileName:    "ggml-tiny.bin",
		ApproxBytes: 77704715,
		Description: "CPU 也能毫秒级出字，适合低配机器或短语音指令。",
		HFPath:      "ggerganov/whisper.cpp/resolve/main/ggml-tiny.bin",
		MSPath:      "ggml-org/whisper.cpp/resolve/master/ggml-tiny.bin",
	},
	{
		ID:          "small",
		Label:       "Small（均衡推荐 · 约 488 MB）",
		FileName:    "ggml-small.bin",
		ApproxBytes: 487601967,
		Description: "中文与多语种日常语音识别准确度与速度最均衡。",
		HFPath:      "ggerganov/whisper.cpp/resolve/main/ggml-small.bin",
		MSPath:      "ggml-org/whisper.cpp/resolve/master/ggml-small.bin",
	},
	{
		ID:          "turbo",
		Label:       "Turbo（高精度旗舰 · 约 574 MB）",
		FileName:    "ggml-large-v3-turbo-q5_0.bin",
		ApproxBytes: 574041195,
		Description: "Large-v3-Turbo Q5 量化版，接近旗舰准确率且推理速度提升数倍。",
		HFPath:      "ggerganov/whisper.cpp/resolve/main/ggml-large-v3-turbo-q5_0.bin",
		MSPath:      "ggml-org/whisper.cpp/resolve/master/ggml-large-v3-turbo-q5_0.bin",
	},
}

// WhisperTiers 返回全部支持的 Whisper 档位副本。
func WhisperTiers() []WhisperTierSpec {
	return append([]WhisperTierSpec(nil), whisperTierSpecs...)
}

func whisperTierByID(id string) (WhisperTierSpec, bool) {
	id = strings.ToLower(strings.TrimSpace(id))
	for _, tier := range whisperTierSpecs {
		if tier.ID == id {
			return tier, true
		}
	}
	return WhisperTierSpec{}, false
}

// WhisperTierStatus 向前端汇报单个 Whisper 档位的本地就绪情况。
type WhisperTierStatus struct {
	ID          string `json:"id"`
	Label       string `json:"label"`
	FileName    string `json:"file_name"`
	ApproxBytes int64  `json:"approx_bytes"`
	Description string `json:"description"`
	Installed   bool   `json:"installed"`
	SizeBytes   int64  `json:"size_bytes,omitempty"`
	Active      bool   `json:"active"`
}

// Settings 是引擎中心持久化的全局配置。
type Settings struct {
	MirrorMode         MirrorMode `json:"mirror_mode"`
	IdleTimeoutMinutes int        `json:"idle_timeout_minutes"`
	WhisperTier        string     `json:"whisper_tier"`
	ActiveVoiceID      string     `json:"active_voice_id,omitempty"`
}

func (s Settings) normalize() Settings {
	s.MirrorMode = NormalizeMirrorMode(string(s.MirrorMode))
	if s.IdleTimeoutMinutes <= 0 {
		s.IdleTimeoutMinutes = DefaultIdleTimeoutMinutes
	} else if s.IdleTimeoutMinutes < MinIdleTimeoutMinutes {
		s.IdleTimeoutMinutes = MinIdleTimeoutMinutes
	} else if s.IdleTimeoutMinutes > MaxIdleTimeoutMinutes {
		s.IdleTimeoutMinutes = MaxIdleTimeoutMinutes
	}
	if _, ok := whisperTierByID(s.WhisperTier); !ok {
		s.WhisperTier = DefaultWhisperTier
	} else {
		s.WhisperTier = strings.ToLower(strings.TrimSpace(s.WhisperTier))
	}
	s.ActiveVoiceID = strings.TrimSpace(s.ActiveVoiceID)
	return s
}

// VoicePack 表示一张由用户上传、供本地说话（CosyVoice 2）和唱歌翻唱（Seed-VC）共用的角色参考声音卡。
type VoicePack struct {
	ID              string    `json:"id"`
	Name            string    `json:"name"`
	PromptText      string    `json:"prompt_text,omitempty"`
	DurationSeconds float64   `json:"duration_seconds,omitempty"`
	SizeBytes       int64     `json:"size_bytes"`
	CreatedAt       time.Time `json:"created_at"`
}

// EngineStatus 描述单个本地引擎的实时安装进度与进程运行状态。
type EngineStatus struct {
	ID              EngineID            `json:"id"`
	Name            string              `json:"name"`
	Role            string              `json:"role"`
	Summary         string              `json:"summary"`
	VRAMHint        string              `json:"vram_hint"`
	State           EngineState         `json:"state"`
	Installed       bool                `json:"installed"`
	DaemonManaged   bool                `json:"daemon_managed"`
	Stage           string              `json:"stage,omitempty"`
	DownloadedBytes int64               `json:"downloaded_bytes,omitempty"`
	TotalBytes      int64               `json:"total_bytes,omitempty"`
	Percent         int                 `json:"percent,omitempty"`
	Device          string              `json:"device,omitempty"`
	Endpoint        string              `json:"endpoint,omitempty"`
	PID             int                 `json:"pid,omitempty"`
	ActiveRequests  int                 `json:"active_requests,omitempty"`
	LastUsedAt      *time.Time          `json:"last_used_at,omitempty"`
	IdleSleepAt     *time.Time          `json:"idle_sleep_at,omitempty"`
	DiskBytes       int64               `json:"disk_bytes,omitempty"`
	BinaryReady     bool                `json:"binary_ready,omitempty"`
	BinarySource    string              `json:"binary_source,omitempty"`
	SelectedTier    string              `json:"selected_tier,omitempty"`
	Tiers           []WhisperTierStatus `json:"tiers,omitempty"`
	Error           string              `json:"error,omitempty"`
}

// Snapshot 是控制台一次性拉取的引擎中心全量视图。
type Snapshot struct {
	RootDir  string         `json:"root_dir"`
	Platform string         `json:"platform"`
	Settings Settings       `json:"settings"`
	Engines  []EngineStatus `json:"engines"`
	Voices   []VoicePack    `json:"voices"`
}

func readJSONFile(path string, target any) error {
	body, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(body, target)
}

func writeJSONFileAtomic(path string, value any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	encoded, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*.json")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(encoded); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}

// KnownEngine 校验引擎 ID 是否受支持。
func KnownEngine(id string) (EngineID, bool) {
	candidate := EngineID(strings.ToLower(strings.TrimSpace(id)))
	if slices.Contains([]EngineID{EngineWhisper, EngineCosyVoice, EngineSeedVC}, candidate) {
		return candidate, true
	}
	return "", false
}

func directorySizeBytes(root string) int64 {
	var total int64
	_ = filepath.WalkDir(root, func(_ string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return nil
		}
		if info, statErr := entry.Info(); statErr == nil {
			total += info.Size()
		}
		return nil
	})
	return total
}

var ErrEngineNotInstalled = errors.New("本地语音引擎尚未安装")

func wrapEngineNotInstalled(name string) error {
	return fmt.Errorf("%s：%w（请在“模型提供商 → 本地语音与唱歌引擎”一键安装）", name, ErrEngineNotInstalled)
}
