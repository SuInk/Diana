// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"time"
)

// 触发词和群里别人的昵称撞名时，这个词在这个群就不算叫机器人。
//
// 生产 2026-12-16：机器人在一个 Telegram 群的触发词里配了「小雪」，同群另有一个
// 叫「小雪」的机器人。群友夸小雪「也有这个 skill 的功劳」，系统提示词里写着
// 「触发词：小雪…上下文里提到这些都是在说你」，模型就把夸奖认领成自己的，还编了
// 「这个 skill 是我查资料的半边脑子」；群友问「小雪 fern 的英文翻译是什么」也被当成
// 点名抢答。撞名的词既叫不准机器人，也不该写进「提到这些都是在说你」，所以从这个群
// 的生效触发词里去掉，提示词、点名判断和记忆里的自我称呼一起跟着变。
//
// 只比整个昵称（忽略大小写和首尾空白）：「Diana粉丝」不会让「Diana」失效。
// 机器人自己的名字（cfg.Name）不动，只动触发词。
const (
	// peerNameRecentWindow 之外没再说过话的人不算在群里，旧昵称不再挡触发词。
	peerNameRecentWindow = 30 * 24 * time.Hour
	peerNameSeedLimit    = 300
	peerNameMaxSessions  = 1024
)

type peerNameIndex struct {
	mu       sync.Mutex
	sessions map[string]*peerNameSession
}

type peerNameSession struct {
	// names 是昵称（小写）→ 最后一次见到的时间。
	names  map[string]time.Time
	warned map[string]bool
}

func normalizePeerName(name string) string {
	return strings.ToLower(strings.TrimSpace(name))
}

// notePeerName 记下这条群消息发送者的昵称。会话第一次出现时先从发言人名录补齐
// 最近的人，免得重启后要等撞名的人再开口才认得出。
func (r *Runtime) notePeerName(ctx context.Context, event MessageEvent) {
	if r == nil || strings.TrimSpace(event.GroupID) == "" {
		return
	}
	key := event.ProfileID + "|" + sessionKey(event)
	if r.peerNames.startSession(key) {
		cutoff := time.Now().Add(-peerNameRecentWindow)
		for _, speaker := range r.sessionSpeakers(ctx, event, peerNameSeedLimit) {
			seen := time.Unix(speaker.LastSeen, 0)
			if seen.Before(cutoff) {
				continue
			}
			for _, name := range speaker.Names {
				r.peerNames.note(key, name, seen)
			}
		}
	}
	r.peerNames.note(key, event.SenderName, time.Now())
}

// startSession 登记会话，第一次登记时返回 true（调用方负责补齐名录）。
func (p *peerNameIndex) startSession(key string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, ok := p.sessions[key]; ok {
		return false
	}
	if p.sessions == nil || len(p.sessions) >= peerNameMaxSessions {
		p.sessions = map[string]*peerNameSession{}
	}
	p.sessions[key] = &peerNameSession{names: map[string]time.Time{}, warned: map[string]bool{}}
	return true
}

func (p *peerNameIndex) note(key, name string, at time.Time) {
	name = normalizePeerName(name)
	if name == "" {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	session := p.sessions[key]
	if session == nil {
		return
	}
	if at.After(session.names[name]) {
		session.names[name] = at
	}
}

// dropClashing 去掉和这个群里别人近期昵称一模一样的触发词。
func (p *peerNameIndex) dropClashing(event MessageEvent, triggers []string) []string {
	if len(triggers) == 0 || strings.TrimSpace(event.GroupID) == "" {
		return triggers
	}
	key := event.ProfileID + "|" + sessionKey(event)
	p.mu.Lock()
	defer p.mu.Unlock()
	session := p.sessions[key]
	if session == nil || len(session.names) == 0 {
		return triggers
	}
	cutoff := time.Now().Add(-peerNameRecentWindow)
	var kept []string
	for i, trigger := range triggers {
		seen, clash := session.names[normalizePeerName(trigger)]
		if !clash || seen.Before(cutoff) {
			if kept != nil {
				kept = append(kept, trigger)
			}
			continue
		}
		if kept == nil {
			kept = append(make([]string, 0, len(triggers)), triggers[:i]...)
		}
		if !session.warned[trigger] {
			session.warned[trigger] = true
			slog.Warn("触发词和群里别人的昵称相同，在这个群里不算叫机器人", "group_id", event.GroupID, "trigger", trigger)
		}
	}
	if kept == nil {
		return triggers
	}
	return kept
}
