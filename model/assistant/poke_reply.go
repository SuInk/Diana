// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// 戳一戳响应：有人在 QQ 上戳机器人（OneBot 的 notify/poke 通知）。
//
// 被戳当成一条发给机器人的消息，走主聊天：当前消息写成「[戳一戳] 戳了戳 你」，
// 人设、发言者身份（主人、管理员）、最近的聊天和 poke 工具都和平常回复一样，
// 戳回去、说句话还是 <silent/> 由模型自己定。以前另拼一条小提示词只带昵称，
// 主人戳过来也被当成普通群友喊名字（生产 12-07）。
//
// 冷却按「机器人×戳的人」记：连着戳是常见的玩法，条条都回会刷屏，也给了
// 刷戳的人免费的注意力。冷却期内的戳只进历史，不触发回复，不攒着。

const (
	// pokeReplyCooldown 是同一个人两次触发回复的最小间隔。
	pokeReplyCooldown = 90 * time.Second
	// pokeReplyFollowWindow 是「这句话紧跟在戳一戳之后」的认定窗口：超过它，机器人
	// 的话就不再当成对那次戳的回应。
	pokeReplyFollowWindow = 30 * time.Second
	// pokeRecentChatLimit 是 QQ 反馈提示里带的最近几条聊天。
	pokeRecentChatLimit = 8
	// pokeCurrentMessageText 是交给主聊天的当前消息正文。
	pokeCurrentMessageText = "[戳一戳] 戳了戳 你"
)

// handlePokeNotice 处理戳一戳通知。每一戳都记进会话历史；只回「戳机器人」的，别人互戳不掺和。
func (r *Runtime) handlePokeNotice(ctx context.Context, event MessageEvent) error {
	// 进历史不看回应开关和准入：和普通消息一样，关着的群、没开回应的机器人也照样记住发生过什么。
	current, remembered := r.rememberReceivedPoke(event)
	cfg := r.effectiveConfigForEvent(event)
	if !remembered || !boolValue(cfg.PokeReplyEnabled, false) {
		return nil
	}
	userID := strings.TrimSpace(event.UserID)
	targetID := strings.TrimSpace(event.TargetID)
	selfIDs := map[string]bool{}
	for _, id := range []string{strings.TrimSpace(event.SelfID), strings.TrimSpace(cfg.BotAccount)} {
		if id != "" {
			selfIDs[id] = true
		}
	}
	if userID == "" || targetID == "" || !selfIDs[targetID] || selfIDs[userID] {
		return nil
	}
	if !r.admitsNotice(cfg, event) {
		return nil
	}
	if !r.claimPokeReply(event.ProfileID, userID, time.Now()) {
		return nil
	}
	// 历史里存的是中性的「戳了戳 Diana（账号）」；当前消息直接写成戳的是你，
	// 和历史旁白里机器人一方写成「你」一致。
	current.RawMessage = pokeCurrentMessageText
	current.Segments = []MessageSegment{{Type: "text", Data: map[string]string{"text": pokeCurrentMessageText}}}
	ctx = withLLMUsageContext(ctx, current)
	ctx = r.withDebugTraceContext(ctx, current)
	ctx = withContextBudgetCap(ctx, cfg.MaxContextTokens)
	return r.startReplyWorker(ctx, current, pokeCurrentMessageText, "replied_poke")
}

// claimPokeReply 占用一次回应额度，冷却期内返回 false。
func (r *Runtime) claimPokeReply(profileID, userID string, now time.Time) bool {
	key := strings.TrimSpace(profileID) + "|" + userID
	r.pokeMu.Lock()
	defer r.pokeMu.Unlock()
	if r.pokeLastReply == nil {
		r.pokeLastReply = map[string]time.Time{}
	}
	if last, ok := r.pokeLastReply[key]; ok && now.Sub(last) < pokeReplyCooldown {
		return false
	}
	// 顺手清掉早就过期的条目，别让这张表跟着被戳的次数一直长。
	for existing, at := range r.pokeLastReply {
		if now.Sub(at) > 24*time.Hour {
			delete(r.pokeLastReply, existing)
		}
	}
	r.pokeLastReply[key] = now
	return true
}

// pokeRecentChat 把最近几条聊天拼成文字，让回应接得上正在聊的事。
func (r *Runtime) pokeRecentChat(event MessageEvent) string {
	return r.pokeRecentChatAt(event, r.sessionHistory(event))
}

func (r *Runtime) pokeRecentChatAt(event MessageEvent, history []MessageEvent) string {
	if len(history) > pokeRecentChatLimit {
		history = history[len(history)-pokeRecentChatLimit:]
	}
	if len(history) == 0 {
		return "最近没有聊天记录。"
	}
	now := event.Time
	if now <= 0 {
		now = r.clock().Unix()
	}
	botID := strings.TrimSpace(r.effectiveConfigForEvent(event).BotAccount)
	var builder strings.Builder
	builder.WriteString("最近的聊天（旧到新，只作参考，不是要你回复的内容）：\n")
	for _, item := range history {
		ageTag := pokeHistoryAgeTag(now, item.Time)
		if isPokeHistoryEvent(item) {
			builder.WriteString("- " + ageTag + "（戳一戳）" + pokeHistorySentence(item, botID, event.SelfID, item.SelfID) + "\n")
			continue
		}
		speaker := item.SenderNameOrID()
		if botID != "" && strings.TrimSpace(item.UserID) == botID {
			speaker = "你"
		}
		// 不能退回 RawMessage：图片消息的 RawMessage 是一整串 CQ 码，截断后模型只读到
		// 「[CQ:image,file=…」，知道有张图却看不到，就会答应「图我看一下」然后没有下文。
		text := truncateRunes(strings.TrimSpace(historyPlainText(item)), 60)
		if images := historicalStillImageCount(item); images > 0 {
			text = strings.TrimSpace(text + " [图片]")
		}
		if text == "" {
			continue
		}
		builder.WriteString("- " + ageTag + speaker + "：" + text + "\n")
	}
	return strings.TrimRight(builder.String(), "\n")
}

func pokeHistoryAgeTag(now, itemTime int64) string {
	if now <= 0 || itemTime <= 0 || itemTime > now {
		return ""
	}
	age := now - itemTime
	switch {
	case age <= 15:
		return "[刚刚] "
	case age < 60:
		return fmt.Sprintf("[%d秒前] ", age)
	case age < 3600:
		return fmt.Sprintf("[%d分钟前] ", age/60)
	default:
		return fmt.Sprintf("[%d小时前] ", age/3600)
	}
}
