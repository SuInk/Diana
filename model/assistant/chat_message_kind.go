// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"strings"
	"time"
)

// 接入口（session_turn_gate.go）判断一条消息能不能接进正在跑的那一轮时用到的几样东西。
// 以前连发交接（sender_burst.go）和追发合并（direct_reply_merge.go）也用，那两套删了，
// 留下的搬到这里。

// burstChatMessage 判断这条消息是不是一轮对话回复：shouldHandle 对链接解析、插件
// 指令和主人命令（含编码任务确认码）同样返回 "replied"，得把它们单独剔出去——
// 它们必须在自己那一轮生效，回复又是固定内容，接不住别人的问题。
//
// 链接解析和插件指令按几种写法都认一遍：原文、cleanInput 之后的文本（和回复入口派发
// 插件时一样），以及去掉 @机器人、开头触发词之后的文本——「@机器人 #命令」「diana #命令」
// 这类带前缀的指令只认原文会漏掉，漏掉就会被当成普通聊天接走。宁可多排除几条（它们
// 只是各回各的），也不能把一条指令吞掉。
func (r *Runtime) burstChatMessage(event MessageEvent, text string) bool {
	text = firstNonEmpty(strings.TrimSpace(text), directedInboundText(event))
	if r.statusCommandActive(event, text) || r.isSlashControlCommand(event, text) {
		return false
	}
	if r.repositoryApprovalCodePending(event, text) {
		return false
	}
	for _, candidate := range r.burstCommandTexts(event, text) {
		if r.shouldHandleResolver(event, candidate) || r.shouldHandlePlugin(event, candidate) {
			return false
		}
	}
	return !r.wouldHandleOwnerCommand(event, text)
}

// repositoryApprovalCodePending 判断消息里是否带着本会话一份待确认的 GitHub 草稿码。
//
// 草稿确认不是文本插件指令，也不是主人命令，而是模型工具根据用户原样回复的六位码
// 执行。若把两条连续确认码当成普通聊天合并，后一轮只可能调用一次工具，前一份草稿
// 就会永远停在 pending。这里只把已存在、未过期、属于当前机器人的确认码排除出连发
// 合并；不执行写操作，也不靠任意六位字符串猜用户意图。
func (r *Runtime) repositoryApprovalCodePending(event MessageEvent, text string) bool {
	text = strings.ToLower(strings.TrimSpace(text))
	if !containsStandaloneHexCode(text, repositoryIssueConfirmationCodeLength) || r == nil || r.plugins == nil {
		return false
	}
	r.plugins.mu.RLock()
	plugin, _ := r.plugins.catalog[repositoryPublishPluginID].(*RepositoryPublishPlugin)
	r.plugins.mu.RUnlock()
	if plugin == nil {
		return false
	}
	scope := strings.TrimSpace(event.GroupID)
	if event.Kind != EventKindGroup {
		if strings.TrimSpace(event.UserID) == "" {
			return false
		}
		scope = "private:" + strings.TrimSpace(event.UserID)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	drafts, err := plugin.listDrafts(ctx, scope, "pending")
	if err != nil {
		return false
	}
	now := time.Now()
	for _, draft := range drafts {
		if draft.Expired(now) || !r.sameProfileAsEvent(draft.ProfileID, event) {
			continue
		}
		if containsStandaloneCode(text, strings.ToLower(draftConfirmationCode(draft))) {
			return true
		}
	}
	return false
}

func containsStandaloneHexCode(text string, length int) bool {
	if length <= 0 {
		return false
	}
	run := 0
	for index := 0; index <= len(text); index++ {
		hex := index < len(text) && ((text[index] >= '0' && text[index] <= '9') || (text[index] >= 'a' && text[index] <= 'f'))
		if hex {
			run++
			continue
		}
		if run == length {
			return true
		}
		run = 0
	}
	return false
}

// burstCommandTexts 是判断「是不是指令」时要看的几种写法，去重。
func (r *Runtime) burstCommandTexts(event MessageEvent, text string) []string {
	cfg := r.effectiveConfigForEvent(event)
	botID := firstNonEmpty(strings.TrimSpace(event.SelfID), strings.TrimSpace(cfg.BotAccount))
	stripped := botMentionStrippedText(event, text, botID)
	candidates := []string{text, r.cleanInput(event, text), stripped, stripLeadingTriggerWord(stripped, cfg.GroupTriggers)}
	seen := make(map[string]bool, len(candidates))
	out := make([]string, 0, len(candidates))
	for _, candidate := range candidates {
		candidate = strings.TrimSpace(candidate)
		if candidate == "" || seen[candidate] {
			continue
		}
		seen[candidate] = true
		out = append(out, candidate)
	}
	return out
}

// stripLeadingTriggerWord 去掉开头的称呼（「diana #命令」里的 diana）和紧跟的标点空白。
func stripLeadingTriggerWord(text string, triggers []string) string {
	trimmed := strings.TrimSpace(text)
	for _, trigger := range triggers {
		trigger = strings.TrimSpace(trigger)
		if trigger == "" || len(trimmed) < len(trigger) || !strings.EqualFold(trimmed[:len(trigger)], trigger) {
			continue
		}
		rest := trimmed[len(trigger):]
		return strings.TrimLeft(rest, " \t,，:：、")
	}
	return trimmed
}

// directReplyMergeKey 按会话、机器人和发送者分组：直呼登记按它记「这个人最新叫了机器人哪条」。
func directReplyMergeKey(event MessageEvent) string {
	// 私聊同样合并：连发「戳我」「戳我」「戳我」这类消息以前每句单独排队回一遍。
	if (event.Kind != EventKindGroup && event.Kind != EventKindPrivate) || strings.TrimSpace(event.UserID) == "" {
		return ""
	}
	return sessionKey(event) + "|profile:" + strings.TrimSpace(event.ProfileID) + "|sender:" + strings.TrimSpace(event.UserID)
}

// defaultReplyMergeConfidencePercent 是旧版追发合并的话题判断门槛。话题判断已经删了，
// 设置项暂时保留（配置文件和控制台里还有它），读进来不生效。
const defaultReplyMergeConfidencePercent = 75

func normalizeReplyMergeConfidencePercent(value int) int {
	if value <= 0 {
		return defaultReplyMergeConfidencePercent
	}
	return min(100, value)
}

func directReplyQuotedContext(quoted *QuotedMessage) map[string]any {
	if quoted == nil {
		return nil
	}
	text := strings.TrimSpace(quotedPlainText(quoted))
	images := imageSegmentCount(quoted.Segments)
	source := "explicit_quote"
	if quoted.Semantic {
		source = "semantic_reference"
	}
	return map[string]any{
		"source":             source,
		"content_available":  text != "" || images > 0,
		"message_id":         strings.TrimSpace(quoted.MessageID),
		"sender_id":          strings.TrimSpace(quoted.UserID),
		"sender":             strings.TrimSpace(firstNonEmpty(quoted.SenderName, quoted.UserID)),
		"text":               text,
		"images":             images,
		"mentioned_user_ids": mentionedUserIDs(quoted.Segments),
	}
}
