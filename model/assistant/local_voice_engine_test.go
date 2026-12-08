// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

type stubLocalVoiceEngine struct {
	whisperCmd   string
	whisperModel string
	whisperOK    bool
	cosyReady    bool
	cosyWAV      []byte
	lastStyle    string
	seedVCReady  bool
	coverWAV     []byte
	lastPitch    int
}

func (s *stubLocalVoiceEngine) WhisperRouteDefaults() (string, string, bool) {
	return s.whisperCmd, s.whisperModel, s.whisperOK
}

func (s *stubLocalVoiceEngine) CosyVoiceInstalled() bool { return s.cosyReady }

func (s *stubLocalVoiceEngine) SynthesizeCosyVoice(_ context.Context, _ string, _, instruct string, _ float64) ([]byte, error) {
	s.lastStyle = instruct
	return s.cosyWAV, nil
}

func (s *stubLocalVoiceEngine) SeedVCInstalled() bool { return s.seedVCReady }

func (s *stubLocalVoiceEngine) ConvertSongCover(_ context.Context, sourceAudioPath, _ string, pitchShift int) (string, error) {
	s.lastPitch = pitchShift
	out := filepath.Join(filepath.Dir(sourceAudioPath), "converted-cover.wav")
	if err := os.WriteFile(out, s.coverWAV, 0o600); err != nil {
		return "", err
	}
	return out, nil
}

func TestBuiltinCosyVoiceSlotAndWhisperAutoDefaults(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script whisper stub uses sh")
	}
	dir := t.TempDir()
	fakeWhisper := filepath.Join(dir, "whisper-cli")
	fakeModel := filepath.Join(dir, "ggml-small.bin")
	_ = os.WriteFile(fakeModel, []byte("weights"), 0o600)
	script := "#!/bin/sh\nout=\"\"\nprev=\"\"\nfor arg in \"$@\"; do\n  if [ \"$prev\" = \"-of\" ]; then out=\"$arg\"; fi\n  if [ \"$prev\" = \"-m\" ]; then model=\"$arg\"; fi\n  prev=\"$arg\"\ndone\nprintf '模型=%s 转写成功喵' \"$model\" > \"${out}.txt\"\n"
	if err := os.WriteFile(fakeWhisper, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	r := mediaSlotTestRuntime(t, map[string]ModelRole{
		"tts": {ProfileID: "builtin:cosyvoice", Model: "cosyvoice2-0.5b"},
		"stt": {ProfileID: "builtin:whisper-cli", Model: "whisper-cli"},
	})
	engine := &stubLocalVoiceEngine{
		whisperCmd:   fakeWhisper,
		whisperModel: fakeModel,
		whisperOK:    true,
		cosyReady:    true,
		cosyWAV:      []byte("RIFF\x24\x00\x00\x00WAVEfmt "),
	}
	r.SetLocalVoiceEngine(engine)

	resp, err := r.synthesizeSpeechWithStyle(context.Background(), "轻轻哼唱两句喵", "", "唱歌")
	if err != nil {
		t.Fatalf("synthesizeSpeechWithStyle: %v", err)
	}
	if resp.Format != "wav" || engine.lastStyle != "唱歌" {
		t.Fatalf("unexpected cosyvoice response: %+v style=%q", resp, engine.lastStyle)
	}

	tr, _, err := r.transcribeAudio(context.Background(), []byte("RIFFxxxxWAVE"), "voice.wav", "zh")
	if err != nil {
		t.Fatalf("transcribeAudio: %v", err)
	}
	if !strings.Contains(tr.Text, fakeModel) {
		t.Fatalf("expected managed model path in transcript output, got %q", tr.Text)
	}
}

// musicCoverTestTool 搭一个只有《晴天》的假歌源，挂上装好 Seed-VC 的假引擎。
func musicCoverTestTool(t *testing.T, rt *Runtime) (*dianaMusicTool, *stubLocalVoiceEngine) {
	t.Helper()
	songServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.URL.Path, "/cloudsearch"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"result": map[string]any{
					"songs": []map[string]any{{
						"id":   186016,
						"name": "晴天",
						"ar":   []map[string]any{{"name": "周杰伦"}},
						"al":   map[string]any{"name": "叶惠美"},
						"dt":   180000,
					}},
				},
			})
		case strings.Contains(r.URL.Path, "/song/url"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{{
					"id":  186016,
					"url": "http://" + r.Host + "/audio/qingtian.mp3",
				}},
			})
		case strings.HasPrefix(r.URL.Path, "/audio/"):
			w.Header().Set("Content-Type", "audio/mpeg")
			_, _ = w.Write([]byte("ID3-fake-original-song-bytes"))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(songServer.Close)

	engine := &stubLocalVoiceEngine{
		seedVCReady: true,
		coverWAV:    []byte("RIFF\x24\x00\x00\x00WAVEfmt -converted-cover"),
	}
	rt.SetLocalVoiceEngine(engine)

	plugin := NewMusicPlugin(songServer.Client())
	plugin.bindRuntime(rt)
	sharer := NewLocalMediaStore("http://127.0.0.1:18080/media/resolver")
	plugin.SetLocalMediaSharer(sharer)

	settings := SettingValues{
		musicSettingSources:                  []string{"netease"},
		musicSourceAPIBaseSetting("netease"): songServer.URL,
		musicSettingCoverMode:                musicCoverOnDemand,
		musicSettingTimeout:                  10,
	}
	tool := &dianaMusicTool{plugin: plugin, settings: settings, platform: "onebot"}

	return tool, engine
}

func TestMusicToolSingCoverWithSeedVC(t *testing.T) {
	tool, engine := musicCoverTestTool(t, mediaSlotTestRuntime(t, nil))
	raw, err := tool.Run(context.Background(), map[string]any{
		"query":       "晴天 周杰伦",
		"sing_cover":  true,
		"pitch_shift": 3,
	})
	if err != nil {
		t.Fatalf("music tool sing_cover failed: %v", err)
	}
	var result musicToolResult
	if err := json.Unmarshal([]byte(raw), &result); err != nil {
		t.Fatal(err)
	}
	if result.Action != "song_cover_ready" || !strings.Contains(result.Reply, "🎤 AI 翻唱") || engine.lastPitch != 3 {
		t.Fatalf("unexpected cover result: %+v pitch=%d", result, engine.lastPitch)
	}
}

// 回复里点了翻唱：这一轮马上拿到「在唱了」，翻唱在后台做完后把语音发回会话。
func TestMusicToolSingCoverRunsInBackground(t *testing.T) {
	channel := &recordingChannel{}
	rt := NewRuntime(BotConfig{}, channel, NewDefaultPluginManager(), &stubLLMProfileStore{}, nil, nil, nil)
	tool, engine := musicCoverTestTool(t, rt)
	event := MessageEvent{Kind: EventKindGroup, Platform: PlatformOneBotV11, GroupID: "g1", UserID: "u1"}
	ctx := withLLMUsageContext(context.Background(), event)

	raw, err := tool.Run(ctx, map[string]any{"query": "晴天 周杰伦", "sing_cover": true, "pitch_shift": 2})
	if err != nil {
		t.Fatal(err)
	}
	var result musicToolResult
	if err := json.Unmarshal([]byte(raw), &result); err != nil {
		t.Fatal(err)
	}
	if result.Action != "song_cover_queued" || result.TaskID == "" {
		t.Fatalf("cover not queued: %s", raw)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		for _, msg := range channel.sentSnapshot() {
			if strings.Contains(msg.Text, "[CQ:record,") {
				if engine.lastPitch != 2 {
					t.Fatalf("pitch = %d", engine.lastPitch)
				}
				return
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("cover voice never sent: %#v", channel.sentSnapshot())
}

func TestVoiceSendModeMirrorAutoSwitchesOnIncomingRecord(t *testing.T) {
	r := mediaSlotTestRuntime(t, map[string]ModelRole{
		"tts": {
			ProfileID: "builtin:cosyvoice",
			Model:     "cosyvoice2-0.5b",
			Params:    map[string]string{mediaParamSendMode: voiceTTSSendModeMirror},
		},
	})
	textEvent := MessageEvent{
		Kind:     EventKindGroup,
		Platform: PlatformOneBotV11,
		Segments: []MessageSegment{{Type: "text", Data: map[string]string{"text": "晚上好"}}},
	}
	if _, _, ok := r.persistentVoiceConfig(context.Background(), textEvent); ok {
		t.Fatal("mirror mode should stay text when incoming message has no voice record")
	}
	voiceEvent := MessageEvent{
		Kind:     EventKindGroup,
		Platform: PlatformOneBotV11,
		Segments: []MessageSegment{{Type: "record", Data: map[string]string{"file": "a.amr"}}},
	}
	if _, _, ok := r.persistentVoiceConfig(context.Background(), voiceEvent); !ok {
		t.Fatal("mirror mode should auto-switch to voice when incoming message contains a record segment")
	}
}
