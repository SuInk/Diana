// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/SuInk/diana/model/applog"
)

const promptPersistentVoice = "你这条回复会被合成为语音发出去：写成能直接念出口的口语，不用 Markdown、列表、表情符号和括号里的动作描写，不超过 {max_chars} 字。确实要给链接、代码或长清单时照常写，这种回复会改发文字。"

var promptPersistentVoiceSpec = tailSpec("persistent_voice", "常驻语音模式", "模型分配里语音合成的发送模式设为“常驻”时注入：告诉模型回复会被念出来，写成口语、控制字数。",
	promptPersistentVoice,
	PromptVar{Name: "max_chars", Description: "语音合成的单次字数上限"})

// synthesizeVoiceReply 把一段回复合成为单条 record CQ 码。
func synthesizeVoiceReply(ctx context.Context, tool *dianaTTSTool, reply string) (string, error) {
	output, err := tool.Run(ctx, map[string]any{"text": reply})
	if err != nil {
		return "", err
	}
	cq, ok := tool.TerminalResult(output)
	if !ok || strings.TrimSpace(cq) == "" {
		return "", fmt.Errorf("语音合成未生成可发送的 record")
	}
	return cq, nil
}

// persistentVoiceConfig 返回当前消息是否应自动合成为语音回复：
//   - always（常驻）：所有可朗读回复均自动发语音；
//   - mirror（跟随）：对方发语音或引用语音消息时自动切语音回复，发纯文字时保持文字回复。
func (r *Runtime) persistentVoiceConfig(ctx context.Context, event MessageEvent) (*dianaTTSTool, voiceTTSSettings, bool) {
	tool, settings, ok := r.voiceTTSToolForEvent(ctx, event)
	if !ok {
		return nil, voiceTTSSettings{}, false
	}
	switch settings.SendMode {
	case voiceTTSSendModeAlways:
		return tool, settings, true
	case voiceTTSSendModeMirror:
		if hasRecordSegment(event.Segments) || (event.Quoted != nil && hasRecordSegment(event.Quoted.Segments)) {
			return tool, settings, true
		}
	}
	return nil, voiceTTSSettings{}, false
}

// persistentVoicePrompt 在常驻语音模式下提醒模型：回复会被念出来。
func (r *Runtime) persistentVoicePrompt(ctx context.Context, event MessageEvent, cfg BotConfig) string {
	_, voiceCfg, ok := r.persistentVoiceConfig(ctx, event)
	if !ok {
		return ""
	}
	return cfg.promptf(promptPersistentVoiceSpec, map[string]string{"max_chars": strconv.Itoa(voiceCfg.MaxChars)})
}

// persistentVoiceReply 在常驻语音模式下把回复换成语音。念不出来的回复原样返回：
// 合成失败只记日志，文字照发，不让一次 TTS 故障吞掉整条回复。
func (r *Runtime) persistentVoiceReply(ctx context.Context, event MessageEvent, reply string) string {
	tool, cfg, ok := r.persistentVoiceConfig(ctx, event)
	if !ok {
		return reply
	}
	text, ok := r.persistentVoiceText(event, reply)
	if !ok || !persistentVoiceSpeakable(text, cfg.MaxChars) {
		return reply
	}
	voiceReply, err := synthesizeVoiceReply(ctx, tool, text)
	if err != nil {
		r.recordPersistentVoiceError(ctx, event, err)
		return reply
	}
	return voiceReply
}

// persistentVoiceText 按发送层的规则还原这条回复真正会发出去的文字：发送方式前缀、
// <diana-message/> / <diana-br/> 这些排版标记都在这里消费掉，不然会被原样念出来。分条
// 之间补一个句号，念的时候有停顿。开头带引用标记的回复不转：语音发出去是单独一条，
// 引用框会丢。
func (r *Runtime) persistentVoiceText(event MessageEvent, reply string) (string, bool) {
	reply, event = prepareReplyDelivery(reply, event)
	if _, _, quoted := consumeOutgoingReplyControl(normalizeDianaReplyVariants(reply)); quoted {
		return "", false
	}
	var text strings.Builder
	for _, chunk := range splitEventChatReply(reply, r.effectiveConfigForEvent(event), event) {
		chunk = strings.TrimSpace(chunk)
		if chunk == "" {
			continue
		}
		text.WriteString(chunk)
		if !strings.ContainsRune("。！？!?…~～，,、；;：:", []rune(chunk)[len([]rune(chunk))-1]) {
			text.WriteString("。")
		}
	}
	return text.String(), true
}

// persistentVoiceSpeakable 判断一条回复能不能整条念出来。带图片、@、引用之类的
// 非文字段，或者带链接、代码块的，念出来就丢了东西；超过单次合成字数的，合成时会
// 被截断。这些都留给文字发。QQ 表情（face）念不出来也不影响意思，放行。
func persistentVoiceSpeakable(reply string, maxChars int) bool {
	reply = strings.TrimSpace(reply)
	if reply == "" {
		return false
	}
	segments := TextToOneBotSegments(reply)
	var text strings.Builder
	for _, segment := range segments {
		switch segment.Type {
		case "text":
			text.WriteString(segment.Data["text"])
		case "face":
		default:
			return false
		}
	}
	plain := strings.Join(strings.Fields(text.String()), " ")
	if plain == "" {
		return false
	}
	lower := strings.ToLower(plain)
	if strings.Contains(lower, "http://") || strings.Contains(lower, "https://") || strings.Contains(plain, "```") {
		return false
	}
	return maxChars <= 0 || len([]rune(plain)) <= maxChars
}

func (r *Runtime) recordPersistentVoiceError(ctx context.Context, event MessageEvent, err error) {
	writer := r.appLogWriter()
	if writer == nil || err == nil {
		return
	}
	_ = writer.AppendLog(ctx, applog.Entry{
		Kind:    applog.KindError,
		Level:   applog.LevelError,
		Action:  "persistent_voice_reply",
		Message: "常驻语音合成失败，已回退文字回复",
		Detail:  err.Error(),
		Actor:   oneBotEventActor(event),
		Target:  event.MessageID,
		Metadata: map[string]any{
			"group_id": event.GroupID,
			"user_id":  event.UserID,
		},
	})
}
