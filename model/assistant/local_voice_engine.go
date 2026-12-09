// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/SuInk/diana/internal/procgroup"
	"github.com/SuInk/diana/model/llm"
)

// LocalVoiceEngine 抽象 voice-engines/ 托管的本地语音识别、零样本语音合成与 AI 翻唱能力。
type LocalVoiceEngine interface {
	WhisperRouteDefaults() (command, modelPath string, ok bool)
	CosyVoiceInstalled() bool
	SynthesizeCosyVoice(ctx context.Context, text, voiceID, instruct string, speed float64) ([]byte, error)
	SeedVCInstalled() bool
	ConvertSongCover(ctx context.Context, sourceAudioPath, voiceID string, pitchShift int) (string, error)
}

// SetLocalVoiceEngine 注入本地语音与唱歌引擎管理器。
func (r *Runtime) SetLocalVoiceEngine(engine LocalVoiceEngine) {
	r.mu.Lock()
	r.voiceEngine = engine
	r.mu.Unlock()
}

func (r *Runtime) localVoiceEngine() LocalVoiceEngine {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.voiceEngine
}

func (r *Runtime) synthesizeRouteSpeech(ctx context.Context, route mediaSlotRoute, req llm.SpeechRequest) (*llm.SpeechResponse, error) {
	if req.API == llm.SpeechAPICosyVoiceLocal {
		engine := r.localVoiceEngine()
		if engine == nil || !engine.CosyVoiceInstalled() {
			return nil, errors.New("本地 CosyVoice 2 引擎尚未安装，请先在“模型提供商 → 本地语音与唱歌引擎”一键安装")
		}
		if req.Timeout > 0 {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, req.Timeout)
			defer cancel()
		}
		wav, err := engine.SynthesizeCosyVoice(ctx, req.Input, req.Voice, req.Instructions, req.Speed)
		if err != nil {
			return nil, err
		}
		return &llm.SpeechResponse{
			API:       llm.SpeechAPICosyVoiceLocal,
			Model:     route.Model,
			Audio:     wav,
			MediaType: "audio/wav",
			Format:    "wav",
		}, nil
	}
	return llm.SynthesizeSpeech(ctx, route.Config, req)
}

const videoAudioTranscriptKey = "video_audio_transcript"

func videoAudioTranscripts(event MessageEvent) string {
	var out []string
	collect := func(segments []MessageSegment) {
		for _, seg := range segments {
			if t := strings.TrimSpace(seg.Data[videoAudioTranscriptKey]); t != "" {
				out = append(out, t)
			}
		}
	}
	collect(event.Segments)
	if event.Quoted != nil {
		collect(event.Quoted.Segments)
	}
	return strings.Join(out, "\n")
}

// transcribeVideoContextAudio 在已配置语音识别（STT）插槽时，顺手用 ffmpeg 抽取视频前 90 秒音轨
// 并转写为文字，避免机器人看小视频时只能抽帧而“听不到声音”。视频无音轨或转写失败时静默返回空串。
func (r *Runtime) transcribeVideoContextAudio(ctx context.Context, videoSources []string) string {
	if r == nil || len(videoSources) == 0 || !r.mediaSlotConfigured(ctx, mediaSlotSTT) {
		return ""
	}
	var transcripts []string
	checked := 0
	for _, src := range videoSources {
		src = strings.TrimSpace(src)
		if src == "" {
			continue
		}
		if checked >= 2 {
			break
		}
		checked++
		text := r.transcribeSingleVideoAudio(ctx, src)
		if text != "" {
			transcripts = append(transcripts, text)
		}
	}
	return strings.Join(transcripts, "\n")
}

func (r *Runtime) transcribeSingleVideoAudio(ctx context.Context, source string) string {
	extractCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	dir, err := os.MkdirTemp("", "diana-video-audio-")
	if err != nil {
		return ""
	}
	defer func() { _ = os.RemoveAll(dir) }()
	wavPath := filepath.Join(dir, "track.wav")
	if _, err := procgroup.CommandContext(extractCtx, "ffmpeg",
		"-hide_banner", "-loglevel", "error", "-y",
		"-i", source, "-vn", "-t", "90", "-ac", "1", "-ar", "16000", "-c:a", "pcm_s16le", wavPath,
	).CombinedOutput(); err != nil {
		return ""
	}
	audio, err := os.ReadFile(wavPath)
	if err != nil || len(audio) <= 1024 {
		return ""
	}
	resp, _, err := r.transcribeAudio(extractCtx, audio, "video-audio.wav", "")
	if err != nil || resp == nil {
		return ""
	}
	return strings.TrimSpace(resp.Text)
}
