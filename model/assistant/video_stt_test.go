// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/SuInk/diana/model/llm"
)

// 视频转写放进 <video> 标签里进正文；超出时长上限时写明只转了前多少秒。
func TestVideoTranscriptRendersAfterVideoPlaceholder(t *testing.T) {
	segments := []MessageSegment{
		{Type: "text", Data: map[string]string{"text": "看这个 "}},
		{Type: "video", Data: map[string]string{"file": "a.mp4", videoSTTTranscriptKey: "大家好\n今天  教你做饭"}},
	}
	got := PlainText(segments)
	if !strings.Contains(got, `<video transcript_note="视频语音转写，自动识别可能有错字">大家好 今天 教你做饭</video>`) {
		t.Fatalf("plain text = %q", got)
	}
	file := MessageSegment{Type: "file", Data: map[string]string{"name": "clip.mp4", videoSTTTranscriptKey: "前面一段", videoSTTTruncatedKey: "300"}}
	if got := PlainText([]MessageSegment{file}); !strings.Contains(got, `<file name="clip.mp4" transcript_note="视频语音转写，自动识别可能有错字" truncated_seconds="300">前面一段</file>`) {
		t.Fatalf("file plain text = %q", got)
	}
	if got := PlainText([]MessageSegment{{Type: "video", Data: map[string]string{"file": "a.mp4"}}}); got != "<video/>" {
		t.Fatalf("untranscribed video = %q", got)
	}
}

// 已有转写或失败记录的视频不再转；普通文件、图片不算视频。
func TestVideoNeedsTranscript(t *testing.T) {
	tests := []struct {
		segment MessageSegment
		want    bool
	}{
		{MessageSegment{Type: "video", Data: map[string]string{"file": "a.mp4"}}, true},
		{MessageSegment{Type: "file", Data: map[string]string{"name": "b.mov"}}, true},
		{MessageSegment{Type: "file", Data: map[string]string{"name": "b.pdf"}}, false},
		{MessageSegment{Type: "image", Data: map[string]string{"file": "c.gif"}}, false},
		{MessageSegment{Type: "video", Data: map[string]string{"file": "a.mp4", videoSTTTranscriptKey: "有了"}}, false},
		{MessageSegment{Type: "video", Data: map[string]string{"file": "a.mp4", videoSTTErrorKey: "no_audio"}}, false},
	}
	for index, test := range tests {
		if got := videoNeedsTranscript([]MessageSegment{test.segment}); got != test.want {
			t.Fatalf("case %d: got %v want %v", index, got, test.want)
		}
	}
}

// 没配语音识别插槽、或关了视频自动预处理时原样返回，不碰视频文件。
func TestVideoTranscriptSkippedWithoutSTTSlotOrWhenAutoVideoOff(t *testing.T) {
	event := MessageEvent{Kind: EventKindGroup, GroupID: "1", Segments: []MessageSegment{{Type: "video", Data: map[string]string{"file": "/nonexistent/a.mp4"}}}}
	runtime := mediaSlotTestRuntime(t, nil)
	got := runtime.prepareIncomingVideoTranscripts(context.Background(), event)
	if got.Segments[0].Data[videoSTTErrorKey] != "" || got.Segments[0].Data[videoSTTTranscriptKey] != "" {
		t.Fatalf("segment changed without stt slot: %#v", got.Segments[0].Data)
	}
	off := context.WithValue(context.Background(), skipAutomaticVideoKey{}, true)
	if got := runtime.prepareIncomingVideoTranscripts(off, event); got.Segments[0].Data[videoSTTErrorKey] != "" {
		t.Fatalf("segment changed with auto video off: %#v", got.Segments[0].Data)
	}
}

// 带声音的视频抽出音轨交给语音识别插槽，同一个视频再来一次走缓存；
// 引用里的视频也转；没有音轨的视频记 no_audio，不调用服务商。
func TestVideoTranscriptUsesSTTSlotAndCache(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg is unavailable")
	}
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		calls.Add(1)
		if err := req.ParseMultipartForm(8 << 20); err != nil {
			t.Errorf("parse multipart: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"text": "视频里说的话"})
	}))
	defer server.Close()

	dir := t.TempDir()
	withAudio := filepath.Join(dir, "with-audio.mp4")
	silent := filepath.Join(dir, "silent.mp4")
	makeVideo := func(path string, audio bool) {
		args := []string{"-hide_banner", "-loglevel", "error", "-y", "-f", "lavfi", "-i", "testsrc2=size=160x90:rate=10:duration=2"}
		if audio {
			args = append(args, "-f", "lavfi", "-i", "sine=frequency=440:duration=2", "-shortest")
		}
		args = append(args, "-pix_fmt", "yuv420p", path)
		if out, err := exec.Command("ffmpeg", args...).CombinedOutput(); err != nil {
			t.Fatalf("create video: %v: %s", err, out)
		}
	}
	makeVideo(withAudio, true)
	makeVideo(silent, false)

	profile := llm.Profile{ID: "whisper", Name: "whisper", Group: "stt", Config: llm.ProviderConfig{Provider: llm.ProviderOpenAICompatible, APIKey: "secret-token", BaseURL: server.URL}}
	runtime := mediaSlotTestRuntime(t, map[string]ModelRole{"stt": {ProfileID: "whisper", Model: "whisper-test"}}, profile)
	store := &voiceTestStore{transcripts: map[string]VoiceTranscriptRecord{}}
	runtime.SetMessageHistoryStore(store)

	video := MessageSegment{Type: "video", Data: map[string]string{"file": withAudio}}
	first := runtime.prepareIncomingVideoTranscripts(context.Background(), MessageEvent{Kind: EventKindGroup, GroupID: "1", MessageID: "v1", Segments: []MessageSegment{video}})
	if got := first.Segments[0].Data[videoSTTTranscriptKey]; got != "视频里说的话" {
		t.Fatalf("transcript=%q data=%#v", got, first.Segments[0].Data)
	}
	if video.Data[videoSTTTranscriptKey] != "" {
		t.Fatal("caller's segment data was mutated")
	}
	quoted := runtime.prepareIncomingVideoTranscripts(context.Background(), MessageEvent{Kind: EventKindGroup, GroupID: "1", MessageID: "v2", Quoted: &QuotedMessage{MessageID: "v1", Segments: []MessageSegment{video}}})
	if quoted.Quoted == nil || quoted.Quoted.Segments[0].Data[videoSTTTranscriptKey] != "视频里说的话" {
		t.Fatalf("quoted=%#v", quoted.Quoted)
	}
	if calls.Load() != 1 {
		t.Fatalf("provider calls=%d, want 1 (second read should hit the cache)", calls.Load())
	}

	mute := runtime.prepareIncomingVideoTranscripts(context.Background(), MessageEvent{Kind: EventKindGroup, GroupID: "1", MessageID: "v3", Segments: []MessageSegment{{Type: "video", Data: map[string]string{"file": silent}}}})
	if got := mute.Segments[0].Data[videoSTTErrorKey]; got != "no_audio" {
		t.Fatalf("silent video error=%q data=%#v", got, mute.Segments[0].Data)
	}
	if calls.Load() != 1 {
		t.Fatalf("provider called for a silent video: calls=%d", calls.Load())
	}
}
