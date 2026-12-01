// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package webui

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/SuInk/diana/model/assistant"
	"github.com/SuInk/diana/model/voiceengine"
	"github.com/gin-gonic/gin"
)

type stubVoiceSlotBinder struct {
	set assistant.ProfileSet
}

func (s *stubVoiceSlotBinder) Profiles() assistant.ProfileSet {
	return s.set
}

func (s *stubVoiceSlotBinder) SaveBotFields(_ context.Context, profileID string, patch func(assistant.BotConfig) (assistant.BotConfig, error)) (assistant.BotConfig, error) {
	for i, cfg := range s.set.Profiles {
		if cfg.ID == profileID {
			next, err := patch(cfg)
			if err != nil {
				return assistant.BotConfig{}, err
			}
			s.set.Profiles[i] = next
			return next, nil
		}
	}
	return assistant.BotConfig{}, nil
}

func buildHandlerTestWAV() []byte {
	pcm := make([]byte, 24000*2)
	var out bytes.Buffer
	out.WriteString("RIFF")
	_ = binary.Write(&out, binary.LittleEndian, uint32(36+len(pcm)))
	out.WriteString("WAVEfmt ")
	_ = binary.Write(&out, binary.LittleEndian, uint32(16))
	_ = binary.Write(&out, binary.LittleEndian, uint16(1))
	_ = binary.Write(&out, binary.LittleEndian, uint16(1))
	_ = binary.Write(&out, binary.LittleEndian, uint32(24000))
	_ = binary.Write(&out, binary.LittleEndian, uint32(48000))
	_ = binary.Write(&out, binary.LittleEndian, uint16(2))
	_ = binary.Write(&out, binary.LittleEndian, uint16(16))
	out.WriteString("data")
	_ = binary.Write(&out, binary.LittleEndian, uint32(len(pcm)))
	out.Write(pcm)
	return out.Bytes()
}

func TestVoiceEngineHandlerSettingsVoicesAndSlotBinding(t *testing.T) {
	gin.SetMode(gin.TestMode)
	binder := &stubVoiceSlotBinder{
		set: assistant.ProfileSet{
			Profiles: []assistant.BotConfig{
				{ID: "bot-1", Name: "小雪", ModelRoles: map[string]assistant.ModelRole{}},
				{ID: "bot-2", Name: "阿梓", ModelRoles: map[string]assistant.ModelRole{
					"tts": {ProfileID: "builtin:edge-tts", Model: "edge-tts"},
				}},
			},
		},
	}
	mgr := voiceengine.NewManager(voiceengine.Options{RootDir: t.TempDir()})
	defer mgr.Close()

	router := gin.New()
	NewVoiceEngineHandler(mgr, binder).Register(router)

	// 1. 保存设置
	settingsReq := httptest.NewRequest(http.MethodPost, "/api/llm/voice-engines/settings", bytes.NewBufferString(`{"mirror_mode":"mirror","idle_timeout_minutes":10,"whisper_tier":"small"}`))
	settingsReq.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, settingsReq)
	if rec.Code != http.StatusOK {
		t.Fatalf("saveSettings status=%d body=%s", rec.Code, rec.Body.String())
	}

	// 2. 上传角色参考音频并在线试听
	var formBuf bytes.Buffer
	mw := multipart.NewWriter(&formBuf)
	_ = mw.WriteField("name", "猫娘参考音")
	_ = mw.WriteField("prompt_text", "主人今天想听什么歌喵")
	part, err := mw.CreateFormFile("file", "catgirl.wav")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = part.Write(buildHandlerTestWAV())
	_ = mw.Close()

	uploadReq := httptest.NewRequest(http.MethodPost, "/api/llm/voice-engines/voices", &formBuf)
	uploadReq.Header.Set("Content-Type", mw.FormDataContentType())
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, uploadReq)
	if rec.Code != http.StatusOK {
		t.Fatalf("uploadVoice status=%d body=%s", rec.Code, rec.Body.String())
	}
	var snap voiceEngineSnapshotResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &snap); err != nil {
		t.Fatal(err)
	}
	if len(snap.Voices) != 1 || snap.Settings.ActiveVoiceID != snap.Voices[0].ID {
		t.Fatalf("unexpected voices snapshot: %+v", snap)
	}

	audioReq := httptest.NewRequest(http.MethodGet, "/api/llm/voice-engines/voices/"+snap.Voices[0].ID+"/audio", nil)
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, audioReq)
	if rec.Code != http.StatusOK || rec.Body.Len() < 44 {
		t.Fatalf("serveVoiceAudio status=%d len=%d", rec.Code, rec.Body.Len())
	}

	// 3. 安装完成后自动绑定只填未配过的 bot-1，不动已配 Edge 的 bot-2
	AutoBindEngineOnInstall(binder, voiceengine.EngineCosyVoice)
	if binder.set.Profiles[0].ModelRoles["tts"].ProfileID != "builtin:cosyvoice" {
		t.Fatalf("expected bot-1 auto-bound to cosyvoice, got %+v", binder.set.Profiles[0].ModelRoles["tts"])
	}
	if binder.set.Profiles[1].ModelRoles["tts"].ProfileID != "builtin:edge-tts" {
		t.Fatalf("expected bot-2 existing tts kept untouched, got %+v", binder.set.Profiles[1].ModelRoles["tts"])
	}

	// 4. 用户点「一键切换」显式覆盖全部机器人到本机 CosyVoice
	applyReq := httptest.NewRequest(http.MethodPost, "/api/llm/voice-engines/apply-slot", bytes.NewBufferString(`{"engine":"cosyvoice","overwrite":true}`))
	applyReq.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, applyReq)
	if rec.Code != http.StatusOK {
		t.Fatalf("applySlot status=%d body=%s", rec.Code, rec.Body.String())
	}
	if binder.set.Profiles[1].ModelRoles["tts"].ProfileID != "builtin:cosyvoice" {
		t.Fatalf("expected bot-2 overwritten to cosyvoice, got %+v", binder.set.Profiles[1].ModelRoles["tts"])
	}
}
