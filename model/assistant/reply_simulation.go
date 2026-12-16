// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/SuInk/diana/model/agent"
	"github.com/SuInk/diana/model/llm"
)

// SimulationRequest only describes virtual messages in the current browser tab.
type SimulationRequest struct {
	Kind       string `json:"kind"`
	UserID     string `json:"user_id"`
	Text       string `json:"text"`
	MessageIDs []int  `json:"message_ids"`
	Alias      string `json:"alias"`
}

type SimulationAction struct {
	Action   string         `json:"action"`
	Params   map[string]any `json:"params"`
	Result   map[string]any `json:"result"`
	Text     string         `json:"display_text,omitempty"`
	ReplyID  string         `json:"reply_id,omitempty"`
	Reaction string         `json:"reaction,omitempty"`
}

type SimulationResult struct {
	Actions  []SimulationAction `json:"actions"`
	Warnings []string           `json:"warnings"`
}

// SimulationPrompt builds the normal text prompt without attaching any
// real stores, tools, channel or plugins to the temporary runtime.
func SimulationPrompt(cfg BotConfig, private bool) (string, ModelRole) {
	cfg.Platform = NormalizePlatformID(cfg.Platform)
	event := MessageEvent{ProfileID: "simulation", Platform: cfg.Platform, Kind: EventKindGroup}
	if private {
		event.Kind = EventKindPrivate
	}
	runtime := &Runtime{}
	head, _ := runtime.chatGatewaySystemPromptParts(event, nil, cfg, RelationshipPolicy{})
	role, _ := modelRoleFor(cfg.ModelRoles, PurposeReply, llm.GroupChat)
	return head, role
}

// PreviewChatReply runs the normal parser and segment encoder without a
// Runtime, channel, history store or media resolver. IDs belong to the caller.
func PreviewChatReply(ctx context.Context, cfg BotConfig, req SimulationRequest) (SimulationResult, error) {
	out := SimulationResult{Actions: []SimulationAction{}, Warnings: []string{}}
	if (req.Kind != "group" && req.Kind != "private") || strings.TrimSpace(req.Text) == "" || len(req.MessageIDs) > 500 || !numericChatID(req.UserID) {
		return out, fmt.Errorf("请检查模拟会话和回复内容")
	}
	cfg.Platform = NormalizePlatformID(cfg.Platform)
	if cfg.Platform == PlatformWeixin && req.Kind != "private" {
		return out, fmt.Errorf("微信仅支持私聊")
	}
	ids := make(map[string]bool)
	next := 10001
	target := ""
	for _, id := range req.MessageIDs {
		if id < next || id > 99999999 {
			return out, fmt.Errorf("模拟消息编号无效")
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
	chatID := req.UserID
	if req.Kind == "group" {
		chatID = "90001"
		if cfg.Platform == PlatformTelegram {
			chatID = "-10020090001"
		}
	}
	parser := chatGatewayReplyParser{offered: reactionFinalizeFields(cfg.Platform)}
	parsed, err := parser.parse(&agent.Response{Text: req.Text}, false)
	if err != nil {
		return out, fmt.Errorf("回复中的标记不完整，请检查后重试")
	}
	record := func(_ context.Context, action string, params map[string]any) (map[string]any, error) {
		data := map[string]any{}
		if action != "set_msg_emoji_like" && action != "setMessageReaction" {
			data["message_id"] = next
			next++
		}
		out.Actions = append(out.Actions, SimulationAction{Action: action, Params: params, Result: map[string]any{"status": "ok", "simulated": true, "data": data}})
		return data, nil
	}
	if raw := parsed.FinalizeFields[reactionFinalizeFieldName]; raw != "" {
		id := firstNonEmpty(parsed.FinalizeFields[reactionTargetFinalizeFieldName], target)
		switch {
		case cfg.Platform == PlatformOneBotV11 && req.Kind != "group":
			warn("OneBot 私聊不支持贴表情")
		case !ids[id]:
			warn("找不到贴表情的目标消息")
		case cfg.Platform == PlatformTelegram:
			if emoji, ok := normalizeTelegramReactionEmoji(raw); ok {
				_, _ = record(ctx, "setMessageReaction", map[string]any{"chat_id": chatID, "message_id": oneBotIDParam(id), "reaction": []map[string]any{{"type": "emoji", "emoji": emoji}}})
				out.Actions[len(out.Actions)-1].Reaction = emoji
			} else {
				warn("Telegram 不支持这个表情")
			}
		case cfg.Platform == PlatformOneBotV11:
			if emoji, ok := normalizeOneBotReactionEmojiID(raw); ok {
				_, _ = record(ctx, "set_msg_emoji_like", map[string]any{"message_id": oneBotIDParam(id), "emoji_id": emoji, "set": true})
			} else {
				warn("不支持这个表情")
			}
		default:
			warn("当前平台不支持贴表情回应")
		}
	}
	text, intent := consumeReplyControlIntent(parsed.Text)
	event := MessageEvent{ProfileID: "simulation", Platform: cfg.Platform, Kind: EventKindPrivate, replyDeliveryMode: intent.DeliveryMode, replyLineBreakMode: intent.LineBreakMode}
	msg := OutgoingMessage{UserID: req.UserID}
	if req.Kind == "group" {
		event.Kind = EventKindGroup
		msg.GroupID = chatID
	}
	text = normalizeAtTags(text, numericChatID)
	text = applyReplyFilters(cfg.ReplyFilterRules, text)
	for index, part := range splitEventChatReply(normalizeReply(text, 0, markdownToPlainForConfig(cfg)), cfg, event) {
		id, body, _ := extractOutgoingReplyMarker(part)
		switch replyReferenceMode(cfg) {
		case ReplyDecorationOff:
			id = ""
		case ReplyDecorationOn:
			id = ""
			if index == 0 && req.Kind == "group" {
				id = target
			}
		}
		msg.MentionUserID = ""
		if index == 0 && req.Kind == "group" && mentionUserMode(cfg) == ReplyDecorationOn {
			msg.MentionUserID = req.UserID
		}
		if id != "" && !ids[id] {
			warn("引用目标不在当前会话，已省略引用")
			id = ""
		}
		msg.ReplyMessageID = id
		msg.Text = strings.TrimSpace(body)
		if msg.Text == "" {
			continue
		}
		if IsOneBotPlatform(cfg.Platform) {
			msg.Text = stripCodeFenceLines(msg.Text)
			if _, err := sendOneBotMessage(ctx, msg, record); err != nil {
				return out, err
			}
			continue
		}
		action, params, display, err := simulationTextParams(cfg, msg, chatID, target, index+1)
		if err != nil {
			return out, err
		}
		_, _ = record(ctx, action, params)
		last := &out.Actions[len(out.Actions)-1]
		last.Text = display
		if cfg.Platform == PlatformTelegram || cfg.Platform == PlatformLocal {
			last.ReplyID = msg.ReplyMessageID
		}
	}
	if len(out.Actions) == 0 && len(out.Warnings) == 0 {
		warn("没有可发送的文字或表情回应")
	}
	return out, nil
}

// 只构造文本参数。不开通道、不解析媒体地址，不访问平台凭据或真实会话令牌。
func simulationTextParams(cfg BotConfig, msg OutgoingMessage, chatID, target string, seq int) (string, map[string]any, string, error) {
	switch cfg.Platform {
	case PlatformTelegram:
		if rich := telegramRichParams(boolValue(cfg.TelegramRichMessages, true), msg, chatID); rich != nil {
			payload, _ := rich["rich_message"].(map[string]any)
			text, _ := payload["markdown"].(string)
			return "sendRichMessage", rich, text, nil
		}
		params, err := telegramTextParams(msg, chatID, msg.Text)
		if err != nil {
			return "", nil, "", err
		}
		text, _ := params["text"].(string)
		return "sendMessage", params, text, nil
	case PlatformQQOfficial:
		text := qqOfficialPlainText(msg)
		source := text
		endpoint := "/v2/users/" + chatID + "/messages"
		var mentions []string
		if msg.GroupID != "" {
			endpoint = "/v2/groups/" + chatID + "/messages"
			source, mentions = qqOfficialMentionPlaceholders(msg.Text)
		}
		params := map[string]any{"msg_type": 0, "content": text}
		markdown, rich := qqOfficialMarkdownContent(source)
		if !rich && len(mentions) > 0 {
			markdown, rich = qqMarkdownLineBreaks(source), true
		}
		if rich {
			delete(params, "content")
			params["msg_type"] = 2
			params["markdown"] = map[string]any{"content": qqOfficialRestoreMentions(markdown, mentions)}
		}
		if target != "" {
			params["msg_id"] = target
			params["msg_seq"] = seq
		}
		return endpoint, params, text, nil
	case PlatformWeixin:
		text := platformOutboundText(msg)
		item := weixinMessageItem{Type: weixinItemText}
		item.TextItem = &struct {
			Text string `json:"text,omitempty"`
		}{Text: text}
		payload := weixinMessage{ToUserID: chatID, ClientID: "simulation", MessageType: weixinMessageTypeBot, MessageState: weixinMessageStateEnd, ItemList: []weixinMessageItem{item}, ContextToken: "simulation"}
		return "ilink/bot/sendmessage", map[string]any{"msg": payload, "base_info": weixinBaseInfoPayload()}, text, nil
	case PlatformIMessage:
		text := platformOutboundText(msg)
		return "/api/v1/message/text", map[string]any{"chatGuid": "iMessage;+;" + chatID, "message": text, "tempGuid": "simulation", "method": "apple-script"}, text, nil
	case PlatformLocal:
		return "本地消息", map[string]any{"text": msg.Text, "reply_id": msg.ReplyMessageID}, msg.Text, nil
	}
	return "", nil, "", fmt.Errorf("该平台暂不支持模拟")
}
