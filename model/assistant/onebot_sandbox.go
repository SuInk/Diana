// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/SuInk/diana/model/agent"
)

// OneBotSandboxRequest only describes virtual messages in the current browser tab.
type OneBotSandboxRequest struct {
	Kind       string `json:"kind"`
	UserID     string `json:"user_id"`
	Text       string `json:"text"`
	MessageIDs []int  `json:"message_ids"`
	Alias      string `json:"alias"`
}

type OneBotSandboxAction struct {
	Action string         `json:"action"`
	Params map[string]any `json:"params"`
	Result map[string]any `json:"result"`
}

type OneBotSandboxResult struct {
	Actions  []OneBotSandboxAction `json:"actions"`
	Warnings []string              `json:"warnings"`
}

// PreviewOneBotReply runs the normal parser and segment encoder without a
// Runtime, channel, history store or media resolver. IDs belong to the caller.
func PreviewOneBotReply(ctx context.Context, req OneBotSandboxRequest) (OneBotSandboxResult, error) {
	out := OneBotSandboxResult{Actions: []OneBotSandboxAction{}, Warnings: []string{}}
	if (req.Kind != "group" && req.Kind != "private") || strings.TrimSpace(req.Text) == "" || len(req.MessageIDs) > 500 || !numericChatID(req.UserID) {
		return out, fmt.Errorf("请检查沙盒会话和回复内容")
	}
	ids := make(map[string]bool)
	next := 10001
	target := ""
	for _, id := range req.MessageIDs {
		if id < next || id > 99999999 {
			return out, fmt.Errorf("沙盒消息编号无效")
		}
		target = strconv.Itoa(id)
		ids[target] = true
		next = id + 1
	}
	if req.Alias != "" {
		if target == "" || !strings.HasPrefix(req.Alias, "m_") || identityPrivacyAliasTokenPattern.FindString(req.Alias) != req.Alias {
			return out, fmt.Errorf("请选择有效的消息别名")
		}
		scope := identityPrivacyScope{aliasToReal: map[string]string{req.Alias: target}}
		req.Text = scope.restoreText(req.Text)
	}
	warn := func(s string) { out.Warnings = append(out.Warnings, s) }
	parser := chatGatewayReplyParser{offered: reactionFinalizeFields(PlatformOneBotV11)}
	parsed, err := parser.parse(&agent.Response{Text: req.Text}, false)
	if err != nil {
		return out, fmt.Errorf("回复中的标记不完整，请检查后重试")
	}
	record := func(_ context.Context, action string, params map[string]any) (map[string]any, error) {
		data := map[string]any{}
		if action != "set_msg_emoji_like" {
			data["message_id"] = next
			next++
		}
		out.Actions = append(out.Actions, OneBotSandboxAction{action, params, map[string]any{"status": "ok", "retcode": 0, "data": data}})
		return data, nil
	}
	if raw := parsed.FinalizeFields[reactionFinalizeFieldName]; raw != "" {
		id := firstNonEmpty(parsed.FinalizeFields[reactionTargetFinalizeFieldName], target)
		emoji, ok := normalizeOneBotReactionEmojiID(raw)
		switch {
		case req.Kind != "group":
			warn("OneBot 私聊不支持贴表情")
		case !ids[id]:
			warn("找不到贴表情的目标消息")
		case !ok:
			warn("不支持这个表情")
		default:
			_, _ = record(ctx, "set_msg_emoji_like", map[string]any{"message_id": oneBotIDParam(id), "emoji_id": emoji, "set": true})
		}
	}
	text, intent := consumeReplyControlIntent(parsed.Text)
	event := MessageEvent{ProfileID: "sandbox", Platform: PlatformOneBotV11, Kind: EventKindPrivate, replyDeliveryMode: intent.DeliveryMode, replyLineBreakMode: intent.LineBreakMode}
	msg := OutgoingMessage{UserID: req.UserID}
	if req.Kind == "group" {
		event.Kind = EventKindGroup
		msg.GroupID = "90001"
	}
	cfg := DefaultBotConfig()
	cfg.Platform = PlatformOneBotV11
	text = normalizeAtTags(text, numericChatID)
	text = applyReplyFilters(cfg.ReplyFilterRules, text)
	for _, part := range splitEventChatReply(normalizeReply(text, 0, markdownToPlainForConfig(cfg)), cfg, event) {
		id, body, _ := extractOutgoingReplyMarker(part)
		if id != "" && !ids[id] {
			warn("引用目标不在当前会话，已省略引用")
			id = ""
		}
		msg.ReplyMessageID = id
		msg.Text = strings.TrimSpace(stripCodeFenceLines(body))
		if _, err := sendOneBotMessage(ctx, msg, record); err != nil {
			return out, err
		}
	}
	if len(out.Actions) == 0 && len(out.Warnings) == 0 {
		warn("没有可发送的文字或表情回应")
	}
	return out, nil
}
