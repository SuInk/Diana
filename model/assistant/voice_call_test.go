// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/SuInk/diana/model/llm"
)

func newVoiceCallTestRuntime(t *testing.T, reply string) (*Runtime, *recordingChannel, *capturingLLMProvider) {
	t.Helper()
	channel := &recordingChannel{}
	provider := &capturingLLMProvider{reply: reply}
	runtime := NewRuntime(BotConfig{ID: "bot", OwnerID: "10001"}, channel, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) {
		return provider, nil
	})
	return runtime, channel, provider
}

func TestVoiceCallInfoRequiresSlots(t *testing.T) {
	runtime, _, _ := newVoiceCallTestRuntime(t, "")
	info := runtime.VoiceCallInfo(context.Background(), "bot")
	if info.STT || info.TTS || !strings.Contains(info.Problem, "语音识别和语音合成") {
		t.Fatalf("没配语音插槽时应拒绝，info = %#v", info)
	}
	if _, err := runtime.NewVoiceCall(context.Background(), "bot", "x"); err == nil {
		t.Fatal("NewVoiceCall() 应在插槽没配时报错")
	}
}

func TestVoiceCallSpeechFormatAvoidsUnplayableFormats(t *testing.T) {
	for in, want := range map[string]string{"": "mp3", "pcm": "mp3", "silk": "mp3", "wav": "wav", "opus": "opus"} {
		if got := voiceCallSpeechFormat(in); got != want {
			t.Fatalf("voiceCallSpeechFormat(%q) = %q, want %q", in, got, want)
		}
	}
}

// Breeze 必须在上游结束之前交出音频，不能退回整段合成。
func TestVoiceCallBreezeStreamsBeforeCompletion(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/text-to-speech/voc_test/stream" || r.URL.Query().Get("output_format") != "mp3" {
			t.Errorf("request = %s", r.URL)
		}
		w.Header().Set("Content-Type", "audio/mpeg")
		_, _ = w.Write([]byte("first audio"))
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	runtime, _, _ := newVoiceCallTestRuntime(t, "")
	stopped := errors.New("playback stopped")
	err := runtime.synthesizeCallSpeech(ctx, mediaSlotRoute{
		Config: llm.ProviderConfig{Provider: llm.ProviderOpenAICompatible, BaseURL: server.URL, APIKey: "test"},
		Model:  "breeze-tts-2",
		Params: map[string]string{"api": "breeze", "voice": "voc_test", "format": "pcm"},
	}, "你好", false, func(mime string, data []byte) error {
		if mime != "audio/mpeg" || len(data) == 0 {
			t.Errorf("mime=%s data=%q", mime, data)
		}
		return stopped
	})
	if !errors.Is(err, stopped) {
		t.Fatalf("expected early playback callback, got %v", err)
	}
}
