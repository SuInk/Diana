// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/SuInk/diana/internal/procgroup"
)

// 视频的音轨也走语音识别插槽转成文字，写进视频段，和语音消息 <voice transcript="…"/> 的转写一样随消息
// 进上下文和历史。以前视频只抽几张画面，模型听不见里面的话：口播、对白、歌词全靠猜，
// 视频读取提示里还得专门叮嘱「不要臆测声音或台词」。
//
// 键名和语音段分开（video_transcript），语音那套「有转写就算语音消息」的判断不会把视频算进去。
const (
	videoSTTTranscriptKey = "video_transcript"
	videoSTTErrorKey      = "video_stt_error_code"
	// videoSTTTruncatedKey 记下只转了开头多少秒，超出语音识别插槽时长上限的视频照样转前面一段。
	videoSTTTruncatedKey = "video_stt_truncated_seconds"
)

// prepareIncomingVideoTranscripts 给当前消息（含引用）里的视频补上音轨转写。
// 和语音转写同一套开关：没配语音识别插槽、私聊关了转写、群彻底休眠、关了视频自动预处理时都不转。
func (r *Runtime) prepareIncomingVideoTranscripts(ctx context.Context, event MessageEvent) MessageEvent {
	if skipAutomaticVideo(ctx) || !videoNeedsTranscript(event.Segments) && (event.Quoted == nil || !videoNeedsTranscript(event.Quoted.Segments)) {
		return event
	}
	if r.groupDormant(event) {
		return event
	}
	ctx = withModelConfigEvent(ctx, event)
	cfg, ok := r.voiceSTTConfigForEvent(ctx, event)
	if !ok || (event.Kind == EventKindPrivate && !cfg.PrivateEnabled) {
		return event
	}
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		return event
	}
	event.Segments = r.transcribeVideoSegments(withVideoMediaIdentities(ctx, event.Platform, event.Segments), event.Segments, cfg)
	if event.Quoted != nil && videoNeedsTranscript(event.Quoted.Segments) {
		quoted := *event.Quoted
		quoted.Segments = r.transcribeVideoSegments(withVideoMediaIdentities(ctx, event.Platform, quoted.Segments), quoted.Segments, cfg)
		event.Quoted = &quoted
	}
	return event
}

// videoNeedsTranscript 报告有没有还没转写、也没失败记录的视频段。
func videoNeedsTranscript(segments []MessageSegment) bool {
	for _, segment := range segments {
		if videoFileSegment(segment) && strings.TrimSpace(segment.Data[videoSTTTranscriptKey]) == "" && strings.TrimSpace(segment.Data[videoSTTErrorKey]) == "" {
			return true
		}
	}
	return false
}

func (r *Runtime) transcribeVideoSegments(ctx context.Context, segments []MessageSegment, cfg voiceSTTConfig) []MessageSegment {
	var out []MessageSegment
	for index, segment := range segments {
		if !videoFileSegment(segment) || strings.TrimSpace(segment.Data[videoSTTTranscriptKey]) != "" || strings.TrimSpace(segment.Data[videoSTTErrorKey]) != "" {
			continue
		}
		sources := videoSourceCandidates([]MessageSegment{segment})
		if len(sources) == 0 {
			continue
		}
		result := r.transcribeVideoSources(ctx, sources, cfg)
		if result.code == "cancelled" || result.code == "timeout" {
			// 被取消或超时不是视频的问题，不记失败码，下次读到这条还能再试。
			log.Printf("diana video transcription skipped: %s: %v", result.code, result.err)
			continue
		}
		if out == nil {
			out = append([]MessageSegment(nil), segments...)
		}
		data := cloneSegmentData(segment.Data)
		if result.err != nil {
			data[videoSTTErrorKey] = result.code
			if result.code != "no_audio" && result.code != "empty_transcript" {
				log.Printf("diana video transcription failed: %s: %v", result.code, result.err)
			}
		} else {
			data[videoSTTTranscriptKey] = result.transcript
			if result.truncated > 0 {
				data[videoSTTTruncatedKey] = strconv.Itoa(int(result.truncated.Seconds()))
			}
		}
		out[index] = MessageSegment{Type: segment.Type, Data: data}
	}
	if out == nil {
		return segments
	}
	return out
}

type videoTranscriptResult struct {
	transcript string
	// truncated 非零表示视频比插槽时长上限长，只转了这么多秒。
	truncated time.Duration
	code      string
	err       error
}

// transcribeVideoSources 按候选地址依次找到一个能读的视频文件，抽出音轨转写。
// 转写结果按视频文件内容缓存在语音转写表里，同一个视频被转发、引用多次只转一次。
func (r *Runtime) transcribeVideoSources(ctx context.Context, sources []string, cfg voiceSTTConfig) videoTranscriptResult {
	release, err := r.voiceSTT.acquire(ctx)
	if err != nil {
		return videoTranscriptResult{code: "cancelled", err: err}
	}
	defer release()
	var lastErr error
	for _, source := range sources {
		path, cleanup, err := materializeVideoContextSource(ctx, source, historyMediaReadyTimeout)
		if err != nil || path == "" {
			cleanup()
			if err != nil {
				lastErr = err
			}
			continue
		}
		result := r.transcribeVideoFile(ctx, path, cfg)
		cleanup()
		return result
	}
	if lastErr == nil {
		lastErr = errors.New("no readable video source")
	}
	return videoTranscriptResult{code: "retrieval_failed", err: lastErr}
}

func (r *Runtime) transcribeVideoFile(ctx context.Context, path string, cfg voiceSTTConfig) videoTranscriptResult {
	videoHash, err := fileSHA256(path)
	if err != nil {
		return videoTranscriptResult{code: "retrieval_failed", err: err}
	}
	// 前缀把视频和同字节的语音缓存分开；缓存键里还有插槽后端、模型和语言，换了插槽会重转。
	audioHash := "video:" + videoHash
	cacheKey := voiceSTTCacheKey(audioHash, cfg)
	store := r.voiceTranscriptStore()
	if store != nil {
		if record, found, loadErr := store.LoadVoiceTranscript(ctx, cacheKey); loadErr == nil && found {
			return videoTranscriptResult{transcript: record.Transcript, truncated: videoTranscriptTruncation(ctx, path, cfg)}
		}
	}
	if !videoHasAudioStream(ctx, path) {
		return videoTranscriptResult{code: "no_audio", err: errors.New("video has no audio stream")}
	}
	workDir, err := os.MkdirTemp("", "diana-video-stt-")
	if err != nil {
		return videoTranscriptResult{code: "temp_failed", err: err}
	}
	defer os.RemoveAll(workDir)
	wav := filepath.Join(workDir, "audio.wav")
	callCtx, cancel := context.WithTimeout(ctx, cfg.Timeout)
	defer cancel()
	seconds := strconv.Itoa(int(cfg.MaxDuration.Seconds()))
	if out, err := procgroup.CommandContext(callCtx, "ffmpeg", "-hide_banner", "-loglevel", "error", "-y", "-i", path, "-vn", "-t", seconds, "-ac", "1", "-ar", "16000", "-c:a", "pcm_s16le", wav).CombinedOutput(); err != nil {
		if ctxErr := callCtx.Err(); ctxErr != nil {
			return videoTranscriptResult{code: voiceSTTContextCode(ctxErr), err: ctxErr}
		}
		output := strings.TrimSpace(string(out))
		if strings.Contains(output, "does not contain any stream") || strings.Contains(output, "matches no streams") {
			return videoTranscriptResult{code: "no_audio", err: errors.New("video has no audio stream")}
		}
		return videoTranscriptResult{code: "unsupported_or_corrupt", err: fmt.Errorf("ffmpeg extract audio: %w: %s", err, truncateRunes(output, 200))}
	}
	duration, _ := voiceDuration(callCtx, wav)
	transcript, model, err := r.slotVoiceTranscription(callCtx, wav, cfg)
	if err != nil {
		code := "provider_rejected"
		if ctxErr := callCtx.Err(); ctxErr != nil {
			code = voiceSTTContextCode(ctxErr)
		}
		return videoTranscriptResult{code: code, err: err}
	}
	transcript = strings.TrimSpace(transcript)
	if transcript == "" {
		// 纯音乐、环境声转不出字，不算故障。
		return videoTranscriptResult{code: "empty_transcript", err: errors.New("empty transcript")}
	}
	if model != "" && model != cfg.Model {
		cfg.Model = model
		cacheKey = voiceSTTCacheKey(audioHash, cfg)
	}
	if store != nil {
		if err := store.SaveVoiceTranscript(ctx, VoiceTranscriptRecord{CacheKey: cacheKey, AudioSHA256: audioHash, Backend: cfg.Backend, Model: cfg.Model, Language: cfg.Language, Transcript: transcript, DurationMS: duration.Milliseconds(), CreatedAt: time.Now().Unix()}); err != nil {
			log.Printf("diana video transcript cache save failed: %v", err)
		}
	}
	return videoTranscriptResult{transcript: transcript, truncated: videoTranscriptTruncation(ctx, path, cfg)}
}

// videoTranscriptTruncation 视频比插槽时长上限长时返回上限（只转了这么多），否则 0。
func videoTranscriptTruncation(ctx context.Context, path string, cfg voiceSTTConfig) time.Duration {
	if cfg.MaxDuration <= 0 {
		return 0
	}
	if total := probeVideoDuration(ctx, path); total > cfg.MaxDuration.Seconds()+1 {
		return cfg.MaxDuration
	}
	return 0
}

// videoHasAudioStream 用 ffprobe 看有没有音轨。没装 ffprobe 时当作有，交给 ffmpeg 报错再分辨。
func videoHasAudioStream(ctx context.Context, path string) bool {
	if _, err := exec.LookPath("ffprobe"); err != nil {
		return true
	}
	callCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	out, err := procgroup.CommandContext(callCtx, "ffprobe", "-v", "error", "-select_streams", "a", "-show_entries", "stream=index", "-of", "csv=p=0", path).Output()
	if err != nil {
		return true
	}
	return strings.TrimSpace(string(out)) != ""
}

func fileSHA256(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

// videoTranscriptText 是视频段跟在 <video/> 后面的转写文字，没有转写时为空。
func videoTranscriptText(segment MessageSegment) string {
	transcript := strings.Join(strings.Fields(segment.Data[videoSTTTranscriptKey]), " ")
	if transcript == "" {
		return ""
	}
	label := "[视频语音转写，自动识别可能有错字] "
	if seconds := strings.TrimSpace(segment.Data[videoSTTTruncatedKey]); seconds != "" {
		label = "[视频语音转写，只转了前 " + seconds + " 秒，自动识别可能有错字] "
	}
	return label + transcript
}
