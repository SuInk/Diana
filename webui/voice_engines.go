// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package webui

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"

	"github.com/SuInk/diana/model/assistant"
	"github.com/SuInk/diana/model/voiceengine"
	"github.com/gin-gonic/gin"
)

const maxReferenceAudioUploadBytes = 8 << 20

// VoiceSlotBinder 允许引擎管理页在安装完成或点「一键切换」时把本地引擎写入机器人模型分配。
type VoiceSlotBinder interface {
	Profiles() assistant.ProfileSet
	SaveBotFields(ctx context.Context, profileID string, patch func(assistant.BotConfig) (assistant.BotConfig, error)) (assistant.BotConfig, error)
}

// Profiles 返回当前持久化的机器人配置集。
func (h *BotHandler) Profiles() assistant.ProfileSet {
	if h == nil || h.profiles == nil {
		return assistant.ProfileSet{}
	}
	return h.profiles.Profiles()
}

// VoiceEngineHandler 暴露本地语音与唱歌引擎中心的 HTTP 管理接口。
type VoiceEngineHandler struct {
	manager *voiceengine.Manager
	binder  VoiceSlotBinder
	logs    AppLogWriter
}

// NewVoiceEngineHandler 创建本地语音与唱歌引擎管理接口处理器。
func NewVoiceEngineHandler(manager *voiceengine.Manager, binder VoiceSlotBinder) *VoiceEngineHandler {
	return &VoiceEngineHandler{manager: manager, binder: binder}
}

// SetLogStore 注入操作审计日志写入器。
func (h *VoiceEngineHandler) SetLogStore(logs AppLogWriter) {
	h.logs = logs
}

// Register 注册本地语音引擎中心相关路由。
func (h *VoiceEngineHandler) Register(router gin.IRouter) {
	router.GET("/api/llm/voice-engines", h.getSnapshot)
	router.POST("/api/llm/voice-engines/settings", h.saveSettings)
	router.POST("/api/llm/voice-engines/action", h.performAction)
	router.POST("/api/llm/voice-engines/voices", h.uploadVoice)
	router.GET("/api/llm/voice-engines/voices/:id/audio", h.serveVoiceAudio)
	router.POST("/api/llm/voice-engines/voices/delete", h.deleteVoice)
	router.POST("/api/llm/voice-engines/apply-slot", h.applySlot)
	router.POST("/api/llm/voice-engines/test", h.testEngine)
}

func (h *VoiceEngineHandler) getSnapshot(c *gin.Context) {
	if h.manager == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "本地语音引擎中心未启用"})
		return
	}
	c.JSON(http.StatusOK, h.snapshotWithBindings())
}

type voiceEngineSnapshotResponse struct {
	voiceengine.Snapshot
	SlotBindings []voiceSlotBindingSummary `json:"slot_bindings"`
}

type voiceSlotBindingSummary struct {
	BotID      string `json:"bot_id"`
	BotName    string `json:"bot_name"`
	TTSProfile string `json:"tts_profile,omitempty"`
	STTProfile string `json:"stt_profile,omitempty"`
}

func (h *VoiceEngineHandler) snapshotWithBindings() voiceEngineSnapshotResponse {
	snap := h.manager.Snapshot()
	var bindings []voiceSlotBindingSummary
	if h.binder != nil {
		for _, bot := range h.binder.Profiles().Profiles {
			bindings = append(bindings, voiceSlotBindingSummary{
				BotID:      bot.ID,
				BotName:    bot.Name,
				TTSProfile: firstRoleProfile(bot.ModelRoles["tts"]),
				STTProfile: firstRoleProfile(bot.ModelRoles["stt"]),
			})
		}
	}
	if bindings == nil {
		bindings = []voiceSlotBindingSummary{}
	}
	return voiceEngineSnapshotResponse{Snapshot: snap, SlotBindings: bindings}
}

func firstRoleProfile(role assistant.ModelRole) string {
	if role.ProviderID != "" {
		return role.ProviderID
	}
	return role.ProfileID
}

func (h *VoiceEngineHandler) saveSettings(c *gin.Context) {
	if h.manager == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "本地语音引擎中心未启用"})
		return
	}
	var payload voiceengine.Settings
	if err := c.ShouldBindJSON(&payload); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "设置参数格式无效"})
		return
	}
	saved, err := h.manager.UpdateSettings(payload)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	recordRequestOperation(c, h.logs, "voice_engine_settings", "更新本地语音引擎设置", "", map[string]any{
		"mirror_mode":          saved.MirrorMode,
		"idle_timeout_minutes": saved.IdleTimeoutMinutes,
		"whisper_tier":         saved.WhisperTier,
		"active_voice_id":      saved.ActiveVoiceID,
	})
	c.JSON(http.StatusOK, h.snapshotWithBindings())
}

func (h *VoiceEngineHandler) performAction(c *gin.Context) {
	if h.manager == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "本地语音引擎中心未启用"})
		return
	}
	var payload struct {
		Engine string `json:"engine"`
		Action string `json:"action"`
		Tier   string `json:"tier,omitempty"`
	}
	if err := c.ShouldBindJSON(&payload); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "操作请求格式无效"})
		return
	}
	engineID, ok := voiceengine.KnownEngine(payload.Engine)
	if !ok {
		c.JSON(http.StatusBadRequest, gin.H{"error": "未知的本地引擎"})
		return
	}
	action := strings.ToLower(strings.TrimSpace(payload.Action))
	var err error
	switch action {
	case "install":
		err = h.manager.StartInstall(engineID, payload.Tier)
	case "cancel":
		err = h.manager.CancelInstall(engineID)
	case "uninstall":
		err = h.manager.Uninstall(engineID)
	case "wakeup":
		err = h.manager.Wakeup(c.Request.Context(), engineID)
	case "sleep":
		err = h.manager.Sleep(engineID)
	default:
		c.JSON(http.StatusBadRequest, gin.H{"error": "不支持的操作：" + action})
		return
	}
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	recordRequestOperation(c, h.logs, "voice_engine_action", "执行本地语音引擎操作", string(engineID), map[string]any{
		"action": action,
		"tier":   payload.Tier,
	})
	c.JSON(http.StatusOK, h.snapshotWithBindings())
}

func (h *VoiceEngineHandler) uploadVoice(c *gin.Context) {
	if h.manager == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "本地语音引擎中心未启用"})
		return
	}
	if err := c.Request.ParseMultipartForm(maxReferenceAudioUploadBytes); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请上传不超过 8 MB 的音频文件"})
		return
	}
	file, header, err := c.Request.FormFile("file")
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请选择一段 3～15 秒的角色参考音频"})
		return
	}
	defer func() { _ = file.Close() }()

	raw, err := io.ReadAll(io.LimitReader(file, maxReferenceAudioUploadBytes+1))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "读取上传音频失败"})
		return
	}
	if len(raw) > maxReferenceAudioUploadBytes {
		c.JSON(http.StatusRequestEntityTooLarge, gin.H{"error": "参考音频不能超过 8 MB"})
		return
	}
	name := strings.TrimSpace(c.Request.FormValue("name"))
	if name == "" && header != nil {
		name = strings.TrimSuffix(header.Filename, filepathExt(header.Filename))
	}
	promptText := strings.TrimSpace(c.Request.FormValue("prompt_text"))
	pack, err := h.manager.SaveVoice(c.Request.Context(), name, promptText, raw)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	recordRequestOperation(c, h.logs, "voice_pack_upload", "上传本地角色参考音频", pack.ID, map[string]any{"name": pack.Name})
	c.JSON(http.StatusOK, h.snapshotWithBindings())
}

func filepathExt(name string) string {
	if idx := strings.LastIndexByte(name, '.'); idx >= 0 {
		return name[idx:]
	}
	return ""
}

func (h *VoiceEngineHandler) serveVoiceAudio(c *gin.Context) {
	if h.manager == nil {
		c.Status(http.StatusServiceUnavailable)
		return
	}
	id := strings.TrimSpace(c.Param("id"))
	if id == "" {
		c.Status(http.StatusNotFound)
		return
	}
	_, wavPath, ok := h.manager.ResolveVoice(id)
	if !ok {
		c.JSON(http.StatusNotFound, gin.H{"error": "未找到该角色参考音频"})
		return
	}
	c.Header("Content-Type", "audio/wav")
	c.File(wavPath)
}

func (h *VoiceEngineHandler) deleteVoice(c *gin.Context) {
	if h.manager == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "本地语音引擎中心未启用"})
		return
	}
	var payload struct {
		ID string `json:"id"`
	}
	if err := c.ShouldBindJSON(&payload); err != nil || strings.TrimSpace(payload.ID) == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "缺少角色参考音频 ID"})
		return
	}
	if err := h.manager.DeleteVoice(payload.ID); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	recordRequestOperation(c, h.logs, "voice_pack_delete", "删除本地角色参考音频", payload.ID, nil)
	c.JSON(http.StatusOK, h.snapshotWithBindings())
}

func (h *VoiceEngineHandler) applySlot(c *gin.Context) {
	if h.binder == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "机器人配置存储不可用"})
		return
	}
	var payload struct {
		Engine    string `json:"engine"`
		BotID     string `json:"bot_id,omitempty"`
		Overwrite bool   `json:"overwrite,omitempty"`
	}
	if err := c.ShouldBindJSON(&payload); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请求格式无效"})
		return
	}
	engineID, ok := voiceengine.KnownEngine(payload.Engine)
	if !ok {
		c.JSON(http.StatusBadRequest, gin.H{"error": "不支持的本地引擎"})
		return
	}
	updatedCount, err := bindEngineToBots(c.Request.Context(), h.binder, engineID, strings.TrimSpace(payload.BotID), payload.Overwrite)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	recordRequestOperation(c, h.logs, "voice_engine_bind", "切换机器人本地语音插槽", string(engineID), map[string]any{
		"bot_id":        payload.BotID,
		"updated_count": updatedCount,
	})
	c.JSON(http.StatusOK, h.snapshotWithBindings())
}

func (h *VoiceEngineHandler) testEngine(c *gin.Context) {
	if h.manager == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "本地语音引擎中心未启用"})
		return
	}
	var (
		engineRaw string
		text      string
		instruct  string
		audio     []byte
	)
	contentType := strings.ToLower(strings.TrimSpace(c.GetHeader("Content-Type")))
	if strings.HasPrefix(contentType, "multipart/form-data") {
		if err := c.Request.ParseMultipartForm(maxReferenceAudioUploadBytes); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "测试音频不能超过 8 MB"})
			return
		}
		engineRaw = c.Request.FormValue("engine")
		text = c.Request.FormValue("text")
		instruct = c.Request.FormValue("instruct")
		if file, _, err := c.Request.FormFile("file"); err == nil {
			defer func() { _ = file.Close() }()
			raw, readErr := io.ReadAll(io.LimitReader(file, maxReferenceAudioUploadBytes+1))
			if readErr != nil || len(raw) > maxReferenceAudioUploadBytes {
				c.JSON(http.StatusBadRequest, gin.H{"error": "读取测试音频失败或文件过大"})
				return
			}
			audio = raw
		}
	} else {
		var payload struct {
			Engine   string `json:"engine"`
			Text     string `json:"text,omitempty"`
			Instruct string `json:"instruct,omitempty"`
		}
		if err := c.ShouldBindJSON(&payload); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "测试请求格式无效"})
			return
		}
		engineRaw = payload.Engine
		text = payload.Text
		instruct = payload.Instruct
	}
	engineID, ok := voiceengine.KnownEngine(engineRaw)
	if !ok {
		c.JSON(http.StatusBadRequest, gin.H{"error": "未知的本地引擎"})
		return
	}
	result, err := h.manager.TestEngine(c.Request.Context(), engineID, text, instruct, audio)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	recordRequestOperation(c, h.logs, "voice_engine_test", "测试本地语音引擎", string(engineID), map[string]any{
		"duration_ms": result.DurationMS,
		"device":      result.Device,
	})
	c.JSON(http.StatusOK, result)
}

// AutoBindEngineOnInstall 在本地引擎首次下载就绪后，自动替尚未配置对应语音插槽的机器人填好绑定。
// 已经配置过其他语音提供商的机器人保留原样，用户可在面板点「一键切换」随时切过来。
func AutoBindEngineOnInstall(binder VoiceSlotBinder, engine voiceengine.EngineID) {
	if binder == nil || (engine != voiceengine.EngineWhisper && engine != voiceengine.EngineCosyVoice) {
		return
	}
	updated, err := bindEngineToBots(context.Background(), binder, engine, "", false)
	if err != nil {
		log.Printf("本地引擎 %s 自动写入机器人插槽失败：%v", engine, err)
		return
	}
	if updated > 0 {
		log.Printf("本地引擎 %s 安装完成，已自动为 %d 台未配置该插槽的机器人启用", engine, updated)
	}
}

func bindEngineToBots(ctx context.Context, binder VoiceSlotBinder, engine voiceengine.EngineID, targetBotID string, overwrite bool) (int, error) {
	var slot, profileID, modelID string
	switch engine {
	case voiceengine.EngineWhisper:
		slot, profileID, modelID = "stt", "builtin:whisper-cli", "whisper-cli"
	case voiceengine.EngineCosyVoice:
		slot, profileID, modelID = "tts", "builtin:cosyvoice", "cosyvoice2-0.5b"
	default:
		return 0, errors.New("Seed-VC 翻唱引擎已自动接入「音乐增强」插件，无需单独绑定插槽")
	}

	profiles := binder.Profiles().Profiles
	updated := 0
	for _, bot := range profiles {
		if targetBotID != "" && bot.ID != targetBotID {
			continue
		}
		current := bot.ModelRoles[slot]
		if !overwrite && roleBound(current) {
			continue
		}
		_, err := binder.SaveBotFields(ctx, bot.ID, func(cfg assistant.BotConfig) (assistant.BotConfig, error) {
			nextRole := assistant.ModelRole{
				ProfileID: profileID,
				Model:     modelID,
				Params:    cloneParams(cfg.ModelRoles[slot].Params),
			}
			// 切回本机引擎时清掉旧提供商遗留的手动路径或协议名，走托管默认值。
			delete(nextRole.Params, "api")
			delete(nextRole.Params, "command")
			delete(nextRole.Params, "model_path")
			setModelRole(&cfg, slot, nextRole)
			return cfg, nil
		})
		if err != nil {
			return updated, fmt.Errorf("更新机器人「%s」插槽失败：%w", bot.Name, err)
		}
		updated++
	}
	return updated, nil
}
