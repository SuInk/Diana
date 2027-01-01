// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/SuInk/diana/model/llm"
)

// historySourceIDs 只用平台事件的结构化来源。正文里写的 #消息号、引用标签都不算。
// 引用、合并气泡和历史补充块渲染后无法可靠拆分，任一来源撤回就整块跳过。
func historySourceIDs(events ...MessageEvent) []string {
	var ids []string
	for _, item := range events {
		if id := strings.TrimSpace(item.MessageID); id != "" {
			ids = append(ids, id)
		}
		ids = appendReferenceIDs(ids, item)
	}
	return ids
}

// 当前提问及本轮补充保留原有处理规则，只检查它们携带的引用。
func appendReferenceIDs(ids []string, item MessageEvent) []string {
	if ref := item.recentTextReference; ref != nil && ref.SourceMessageID != "" {
		ids = append(ids, ref.SourceMessageID)
	}
	if item.SemanticSourceMessageID != "" || len(item.SemanticSourceMessageIDs) != 0 {
		ids = append(ids, eventSemanticSourceMessageIDs(item)...)
	}
	if q := item.Quoted; q != nil && q.GroupID != "" && q.GroupID != item.GroupID {
		return ids
	}
	if id := quotedMessageID(item.Quoted); id != "" {
		ids = append(ids, id)
	}
	ids = append(ids, quotedSemanticSourceMessageIDs(item.Quoted)...)
	ids = append(ids, replyReferenceIDs(item.Segments)...)
	return ids
}

func withoutSupplementQuotes(items []proactiveReplyCandidate) []proactiveReplyCandidate {
	plain := slices.Clone(items)
	for i := range plain {
		plain[i].Event.Quoted = nil
	}
	return plain
}

func (s *groupPromptSession) rememberRecallID(id string) {
	if id = strings.TrimSpace(id); id == "" {
		return
	}
	if s.recalledIDs == nil {
		s.recalledIDs = make(map[string]bool)
	}
	s.recalledIDs[id] = true
}

func (r *Runtime) noteChatGPTRecall(event MessageEvent) {
	if event.SubType != "group_recall" || event.GroupID == "" || event.MessageID == "" {
		return
	}
	// 普通撤回有归档时，未启用 OAuth 的群无需为通知单独创建会话。
	// 自撤回和主动删除未必会入库，需立即记录。
	if isRecallNotice(event) && !r.isBotOwnRecall(event) {
		r.mu.RLock()
		_, archived := r.messageStore.(GroupRecallHistoryStore)
		session := r.groupPromptSessions[groupPromptSessionKey(event)]
		r.mu.RUnlock()
		if archived {
			if session != nil {
				session.mu.Lock()
				if session.recallsLoaded {
					session.rememberRecallID(event.MessageID)
				}
				session.mu.Unlock()
			}
			return
		}
	}
	r.groupPromptSessionSlot(event).rememberUnarchivedRecall(event)
}

func (s *groupPromptSession) rememberUnarchivedRecall(event MessageEvent) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rememberRecallID(event.MessageID)
}

// 每个群会话首次使用 ChatGPT 时读一次已归档的撤回，之后只接收新的通知。
// 只在内存中保留 ID，不把撤回记录写进群提示快照。当前触发本身不算历史来源，
// 即使它已被撤回，仍按项目的回复规则处理。
func (r *Runtime) withoutChatGPTRecalls(ctx context.Context, event MessageEvent, messages []llm.Message) []llm.Message {
	if event.Kind != EventKindGroup || event.GroupID == "" {
		return messages
	}
	s := r.groupPromptSessionSlot(event)
	r.mu.RLock()
	store, _ := r.messageStore.(GroupRecallHistoryStore)
	r.mu.RUnlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.invalidated && !s.recallsLoaded && store != nil {
		loadCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		records, err := store.ListGroupRecallEvents(loadCtx, event.GroupID)
		cancel()
		if err != nil {
			log.Printf("diana group recall lookup failed, omitting history for this reply: %v", err)
		} else {
			for _, record := range records {
				if sameRecallScope(event, record) && (record.ContextNamespace == "" || record.ContextNamespace == event.ContextNamespace) {
					s.rememberRecallID(record.MessageID)
				}
			}
			s.recallsLoaded = true
		}
	}
	// 读取失败时不发送无法确认的历史，下轮再读。
	omitHistory := s.invalidated || store != nil && !s.recallsLoaded
	if !omitHistory && len(s.recalledIDs) == 0 {
		return messages
	}
	out := make([]llm.Message, 0, len(messages))
	for _, msg := range messages {
		// 旧的压缩摘要是原文和引用的拼接，缺少逐条来源。存在撤回或归档不可用时
		// 不回放这份摘要。本轮生成的会话便签不属于该摘要。
		if msg.Priority == llm.MessagePrioritySummary && !msg.Transient && strings.HasPrefix(msg.Content, "<earlier_summary>") {
			continue
		}
		if slices.ContainsFunc(msg.HistorySourceIDs, func(id string) bool { return omitHistory || s.recalledIDs[id] }) {
			if msg.ContentWithoutHistory == "" {
				continue
			}
			// 引用的图片和本轮附件可能已经合并，无法可靠拆开时只发提问文字。
			msg.Content, msg.Parts = msg.ContentWithoutHistory, nil
		}
		out = append(out, msg)
	}
	return out
}
