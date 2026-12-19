// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"fmt"
	"strings"
	"sync"
	"time"
)

// 一轮跑太久会交出回复权转到后台（见 session_turn_gate.go 的 detachLongTurn），这时它还没
// 发出任何东西，后面的轮次从聊天记录里看不出有人在做。有人追问「好了没」，新一轮只能
// 当成没人接过，从头再做一遍。所以后台还在跑的那几轮作为尾部一段注入，跑完就撤掉。

// detachedTurnRequestMaxRunes 限制列出来的原消息长度。
const detachedTurnRequestMaxRunes = 60

type detachedTurn struct {
	messageID string
	sender    string
	request   string
	since     time.Time
}

// detachedTurnLog 按会话（机器人 + 会话）记还在后台跑的轮次，只在内存里。零值可用。
type detachedTurnLog struct {
	mu      sync.Mutex
	entries map[string][]detachedTurn
}

func (l *detachedTurnLog) add(event MessageEvent, since time.Time) func() {
	request := strings.TrimSpace(PlainText(event.Segments))
	if request == "" {
		request = rawMessagePlainText(event.RawMessage)
	}
	turn := detachedTurn{
		messageID: strings.TrimSpace(event.MessageID),
		sender:    event.SenderNameOrID(),
		request:   truncateRunes(strings.Join(strings.Fields(request), " "), detachedTurnRequestMaxRunes),
		since:     since,
	}
	key := failedSubagentTaskKey(event)
	l.mu.Lock()
	if l.entries == nil {
		l.entries = map[string][]detachedTurn{}
	}
	l.entries[key] = append(l.entries[key], turn)
	l.mu.Unlock()
	removed := false
	return func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		if removed {
			return
		}
		removed = true
		items := l.entries[key]
		for i, item := range items {
			if item == turn {
				items = append(items[:i], items[i+1:]...)
				break
			}
		}
		if len(items) == 0 {
			delete(l.entries, key)
			return
		}
		l.entries[key] = items
	}
}

func (l *detachedTurnLog) running(event MessageEvent) []detachedTurn {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]detachedTurn(nil), l.entries[failedSubagentTaskKey(event)]...)
}

// detachedTurnsPrompt 是回复尾部那段「后台还在跑的回复」，没有时返回空串。正在跑的
// 那一轮自己也在列表里时跳过它。
func (r *Runtime) detachedTurnsPrompt(event MessageEvent, cfg BotConfig) string {
	items := r.detachedTurns.running(event)
	lines := make([]string, 0, len(items))
	self := strings.TrimSpace(event.MessageID)
	for _, item := range items {
		if self != "" && item.messageID == self {
			continue
		}
		line := fmt.Sprintf("- %s 起，%s 的消息", formatZonedTime(item.since.In(cfg.Location()), "15:04"), item.sender)
		if item.messageID != "" {
			line += "（message_id=" + item.messageID + "）"
		}
		if item.request != "" {
			line += "：" + item.request
		}
		lines = append(lines, line)
	}
	if len(lines) == 0 {
		return ""
	}
	return cfg.promptf(promptDetachedTurnsSpec, map[string]string{"turns": strings.Join(lines, "\n")})
}

const promptDetachedTurns = "【后台还在跑的回复】下面这些消息你之前已经接下，还没答完，正在后台接着做，做完会自己发出：\n{turns}"

var promptDetachedTurnsSpec = tailSpec("detached_turns", "后台还在跑的回复", "本会话有回复跑太久、交出回复权转到后台接着做时注入，列出还在做的消息，免得后面的轮次以为没人接过、从头再做一遍。那一轮跑完就不再列。",
	promptDetachedTurns,
	PromptVar{Name: "turns", Description: "还在后台跑的消息列表，每行是开始时间、发送者、message_id 和原消息摘要"})
