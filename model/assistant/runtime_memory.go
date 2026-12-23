// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/SuInk/diana/model/applog"
	"github.com/SuInk/diana/model/llm"
)

// SetUserMemoryStore 注入持久用户画像存储，用于记住所有人的长期偏好。
func (r *Runtime) SetUserMemoryStore(store UserMemoryStore) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.userMemory = store
}

// SetStructuredMemoryStore injects the durable extraction queue and layered
// long-term memory view. Relationship profiles remain in UserMemoryStore.
func (r *Runtime) SetStructuredMemoryStore(store StructuredMemoryStore) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.structuredMemory = store
}

// SetNotebookStore 注入笔记本存储。没有它时笔记本整体静默失效：自动命中查不到、
// notebook 明确报错，回复本身不受影响。
func (r *Runtime) SetNotebookStore(store NotebookStore) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.notebook = store
}

// claimSourceRecallEnabled 决定搜索和网页读取的结果要不要留下来，供之后几轮用 search 的 tools 回查。
func (r *Runtime) claimSourceRecallEnabled(event MessageEvent) bool {
	settings, enabled := r.webSearchPluginSettings(event)
	if !enabled {
		return false
	}
	return settings.Bool(webSearchSettingSourceRecall, true)
}

func (r *Runtime) withUserFacingPersona(event MessageEvent, messages []llm.Message) []llm.Message {
	cfg := r.effectiveConfigForEvent(event)
	limits := chatSplitLimitsForEvent(cfg, event)

	var head strings.Builder
	head.WriteString(strings.TrimSpace(cfg.personaPrompt()))
	if name := strings.TrimSpace(cfg.Name); name != "" {
		appendPromptSection(&head, cfg.promptf(promptBotNameSpec, map[string]string{"name": name}))
	}
	if aliases := quotedPromptItems(cfg.GroupTriggers); aliases != "" {
		appendPromptSection(&head, cfg.promptf(promptAliasSpec, map[string]string{"aliases": aliases}))
	}

	var delivery strings.Builder
	appendPromptSection(&delivery, replyPresentationPrompt(!limits.SingleMessage, cfg))
	appendPromptSection(&delivery, replyLineBreakPrompt(cfg))
	appendPromptSection(&delivery, replyLineSplitPrompt(limits))

	var instructions strings.Builder
	wrapXMLSection(&instructions, "delivery_and_format", delivery.String())
	wrapXMLSection(&instructions, "mood", r.moodToneForConfig(cfg, event.ProfileID))
	wrapXMLSection(&instructions, "persona_anchor", personaClosingAnchor(cfg))
	wrapXMLSection(&head, "instructions", instructions.String())

	persona := strings.TrimSpace(head.String())
	if persona == "" {
		return messages
	}
	for _, message := range messages {
		content := strings.TrimSpace(message.Content)
		if message.Role == llm.RoleSystem && (content == persona || strings.HasPrefix(content, persona+"\n")) {
			return messages
		}
	}
	result := make([]llm.Message, 0, len(messages)+1)
	result = append(result, llm.Message{Role: llm.RoleSystem, Content: persona, Priority: llm.MessagePrioritySystem})
	return append(result, messages...)
}

func recallForwardTextFallback(messages []OutgoingMessage) []OutgoingMessage {
	out := make([]OutgoingMessage, 0, len(messages))
	for _, msg := range messages {
		text := strings.TrimSpace(msg.Text)
		if text == "" {
			text = strings.TrimSpace(PlainText(msg.Segments))
		}
		if text == "" && (len(msg.ImageURLs) > 0 || hasReplyCandidateImage(msg.Segments)) {
			text = "图片转发失败，原图未包含在本条文本回退中。"
		}
		if text == "" && len(msg.VideoURLs) > 0 {
			text = mediaTagVideo
		}
		if text == "" {
			text = "[无法转发的消息]"
		}
		out = append(out, OutgoingMessage{
			Text:        text,
			ForwardName: msg.ForwardName,
			ForwardUIN:  msg.ForwardUIN,
			ForwardTime: msg.ForwardTime,
		})
	}
	return out
}

func recallReplyShouldAutoDelete(cfg BotConfig, responses []PluginResponse) bool {
	cfg = cfg.WithDefaults()
	if cfg.RecallReplyAutoDeleteEnabled == nil || !*cfg.RecallReplyAutoDeleteEnabled {
		return false
	}
	for _, response := range responses {
		if response.RecallDisclosure {
			return true
		}
	}
	return false
}

func recallReplyAutoDeleteDelay(cfg BotConfig) time.Duration {
	seconds := cfg.WithDefaults().RecallReplyTTLSeconds
	return time.Duration(seconds) * time.Second
}

func (r *Runtime) recordRecallReplyDelete(event MessageEvent, messageID string, delay time.Duration, deleteErr error) {
	writer := r.appLogWriter()
	if deleteErr != nil {
		log.Printf("diana recall disclosure auto-delete failed: message_id=%s: %v", messageID, deleteErr)
	}
	if writer == nil {
		return
	}
	entry := applog.Entry{
		Kind:    applog.KindOperation,
		Level:   applog.LevelInfo,
		Action:  "recall_reply_auto_delete",
		Message: "撤回记录回复已自动撤回",
		Actor:   oneBotEventActor(event),
		Target:  messageID,
		Metadata: map[string]any{
			"group_id":      event.GroupID,
			"source_id":     event.MessageID,
			"delay_seconds": int64(delay.Seconds()),
		},
	}
	if deleteErr != nil {
		entry.Kind = applog.KindError
		entry.Level = applog.LevelError
		entry.Message = "撤回记录回复自动撤回失败"
		entry.Detail = deleteErr.Error()
	}
	_ = writer.AppendLog(context.Background(), entry)
}

func (r *Runtime) updateUserMemory(event MessageEvent) (UserMemoryProfile, bool) {
	// 从积压包里取出来当回复对象的消息，进包时已经记过这一次互动，别再数一遍。
	if event.backlogHeld && event.userProfileLoaded {
		return event.userProfile, true
	}
	profile, stored := r.writeUserMemory(event, UserMemoryUpdate{})
	if stored {
		// 写入只落当前账号，供主回复用的快照仍需合并关联账号的画像、互动次数和时区。
		profile = r.mergeUserMemoryProfileWithLinks(context.Background(), event, profile)
	}
	return profile, stored
}

func (r *Runtime) writeUserMemory(event MessageEvent, update UserMemoryUpdate) (UserMemoryProfile, bool) {
	if strings.TrimSpace(event.UserID) == "" {
		return UserMemoryProfile{}, false
	}
	r.mu.RLock()
	store := r.userMemory
	r.mu.RUnlock()
	if store == nil {
		return UserMemoryProfile{}, false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	profile, err := r.saveUserMemory(ctx, store, event, update)
	if err != nil {
		log.Printf("diana user memory update failed: %v", err)
		r.recordBackgroundFailure("user_memory_write_failed", "人员档案写入失败，这次的画像或互动次数没有记上", "", err,
			map[string]any{"user_id": event.UserID, "group_id": event.GroupID, "message_id": event.MessageID})
		return UserMemoryProfile{}, false
	}
	return profile, true
}

// saveUserMemory 是写人员档案的唯一入口，别处不要直接调 store.UpdateUserMemory
// （TestUserMemoryWritesGoThroughSaveUserMemory 盯着）。
//
// 档案按机器人分行存，写到哪一行只看 event.ProfileID，读却是调用方显式传归属——
// 两边各拿各的，手拼事件漏了 ProfileID，写就落进空归属那一行，读的人照旧读本机
// 那一行：工具报「已更新」，实际什么都没变。这里统一补归属：只有一台机器人时补上
// 它；几台机器人又说不清是哪台时直接报错，不去猜，也不写进空归属。
func (r *Runtime) saveUserMemory(ctx context.Context, store UserMemoryStore, event MessageEvent, update UserMemoryUpdate) (UserMemoryProfile, error) {
	event.ProfileID = r.eventProfileID(event)
	if event.ProfileID == "" {
		r.mu.RLock()
		bots := len(r.profileConfigs)
		r.mu.RUnlock()
		if bots > 1 {
			return UserMemoryProfile{}, fmt.Errorf("人员档案写入缺少机器人归属：user=%s message=%s", event.UserID, event.MessageID)
		}
	}
	return store.UpdateUserMemory(ctx, event, update)
}

func (r *Runtime) loadUserMemoryProfile(ctx context.Context, event MessageEvent) (UserMemoryProfile, bool) {
	userID := strings.TrimSpace(event.UserID)
	if userID == "" {
		return UserMemoryProfile{}, false
	}
	r.mu.RLock()
	store := r.userMemory
	r.mu.RUnlock()
	if store == nil {
		return UserMemoryProfile{UserID: userID, DisplayName: event.SenderNameOrID()}, false
	}
	loadCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	profile, ok, err := store.GetUserMemory(loadCtx, strings.TrimSpace(event.ProfileID), userID)
	if err != nil {
		log.Printf("diana user memory load failed: %v", err)
		return UserMemoryProfile{UserID: userID, DisplayName: event.SenderNameOrID()}, false
	}
	// 关联账号（已核实是同一个人）的画像读进来合并，写入仍只落当前账号，见
	// identity_link_context.go。
	linked := r.loadLinkedUserMemoryProfiles(loadCtx, store, event)
	if !ok {
		profile = UserMemoryProfile{UserID: userID, DisplayName: event.SenderNameOrID()}
	}
	if len(linked) > 0 {
		profile = MergeLinkedUserProfiles(profile, linked)
		ok = true
	}
	if !ok {
		return profile, false
	}
	if profile.DisplayName == "" {
		profile.DisplayName = event.SenderNameOrID()
	}
	return profile, true
}

func formatUserMemoryContext(profile UserMemoryProfile) string {
	if profile.UserID == "" {
		return ""
	}
	var builder strings.Builder
	displayName := strings.TrimSpace(profile.DisplayName)
	if displayName == "" {
		displayName = profile.UserID
	}
	builder.WriteString("【当前发言者长期记忆，仅用于理解语气和关系，不要直接复述】\n")
	builder.WriteString("用户：")
	builder.WriteString(displayName)
	builder.WriteString("（")
	builder.WriteString(profile.UserID)
	builder.WriteString("）\n")
	// 累计互动次数每条消息都变，写进这里会切断前缀缓存。身份和权限由运行时提供。
	if lines := FormatPortraitLines(profile.Portrait); lines != "" {
		builder.WriteString(portraitContextHeader)
		builder.WriteString(lines)
		builder.WriteString(portraitContextEnd)
	}
	// 这里不再列 profile.Memories。那份东西是原始发言的环形缓冲，不是长期记忆：
	// 没有模型参与，不做相关性检索，@ 和回复标记也原样留着。同群聊天时它和最近
	// 历史逐条重复，跨群带过去的也只是几句原话。真正的长期记忆由结构化记忆检索
	// 负责（见 formatStructuredMemoryContextWithTokenBudgetDetailed），这条兜底
	// 路径只保留关系核心和画像。
	return truncateRunesFromStart(builder.String(), 1800)
}

func (r *Runtime) recallHistory(event MessageEvent) []MessageEvent {
	if event.Kind != EventKindGroup || strings.TrimSpace(event.GroupID) == "" {
		return nil
	}
	r.mu.RLock()
	store := r.messageStore
	r.mu.RUnlock()
	recallStore, ok := store.(GroupRecallHistoryStore)
	if !ok {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	events, err := recallStore.ListGroupRecallEvents(ctx, event.GroupID)
	if err != nil {
		log.Printf("diana recall history load failed: %v", err)
		return nil
	}
	return recallEventsForScope(events, event)
}

func (r *Runtime) enrichRecallNotice(ctx context.Context, event MessageEvent) MessageEvent {
	if !isRecallNotice(event) || recallEventHasContent(event) || strings.TrimSpace(event.MessageID) == "" {
		return event
	}
	r.mu.RLock()
	store := r.messageStore
	r.mu.RUnlock()
	lookup, ok := store.(MessageEventLookupStore)
	var record MessageEvent
	found := false
	if ok {
		loadCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		var err error
		record, found, err = lookup.FindMessageEvent(loadCtx, sessionKey(event), event.MessageID)
		cancel()
		if err != nil {
			log.Printf("diana recalled message load failed: %v", err)
		}
	}
	if !found && r.channel != nil {
		callCtx, callCancel := context.WithTimeout(ctx, 3*time.Second)
		data, callErr := r.callOneBotAPIForEvent(callCtx, event, "get_msg", map[string]any{"message_id": oneBotMessageIDParam(event.MessageID)})
		callCancel()
		if callErr != nil {
			log.Printf("diana recalled message get_msg failed: message_id=%s: %v", event.MessageID, callErr)
		} else {
			session := HistorySession{Kind: EventKindPrivate, ID: event.UserID}
			if event.GroupID != "" {
				session = HistorySession{Kind: EventKindGroup, ID: event.GroupID}
			}
			if recovered, ok := r.historyEventFromData(session, data); ok {
				record = recovered
				found = true
				r.persistMessageEvent(recovered)
			}
		}
	}
	if !found {
		return event
	}
	event.OriginalTime = record.Time
	event.RawMessage = record.RawMessage
	event.Segments = append([]MessageSegment(nil), record.Segments...)
	event.SenderName = record.SenderName
	event.Quoted = record.Quoted
	if event.UserID == "" {
		event.UserID = record.UserID
	}
	return event
}

func isRecallNotice(event MessageEvent) bool {
	return event.Kind == EventKindNotice && (event.SubType == "group_recall" || event.SubType == "friend_recall")
}

func (r *Runtime) isBotOwnRecall(event MessageEvent) bool {
	if !isRecallNotice(event) {
		return false
	}
	botAccount := firstNonEmpty(r.profileConfig(event.ProfileID).BotAccount, event.SelfID)
	return botAccount != "" && event.UserID == botAccount && event.OperatorID == botAccount
}
