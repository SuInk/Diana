// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	dianaRecallToolName    = "recall"
	defaultRecallPerSource = 6
	maxRecallPerSource     = 15
	recallSourceTimeout    = 8 * time.Second
	recallMemorySnippetMax = 220
	recallChatSnippetMax   = 220
	recallNotebookBodyMax  = 220
	recallMemoryCandidates = 48
	recallNotebookLimit    = 200
)

type dianaRecallTool struct {
	runtime    *Runtime
	event      MessageEvent
	recallSink *recallDisclosureSink
}

func newDianaRecallTool(runtime *Runtime, event MessageEvent) *dianaRecallTool {
	return &dianaRecallTool{runtime: runtime, event: event}
}

func (t *dianaRecallTool) withRecallSink(sink *recallDisclosureSink) *dianaRecallTool {
	t.recallSink = sink
	return t
}

func (t *dianaRecallTool) Name() string { return dianaRecallToolName }

func (t *dianaRecallTool) Description() string {
	return `一次并发回忆聊天记录（开启跨群记忆时自动含可见共享群）、长期记忆、人物画像（作息/居住地/职业等）与笔记本/世界书词条。` +
		`查某人信息、圈内梗、过去聊过的事时优先用；需要按消息 ID 翻前后文 around 或群发言统计再切 action="chat"。`
}

func (t *dianaRecallTool) InputSchema() map[string]any {
	return toolObjectSchema(nil, map[string]any{
		"query": toolStringParam("回忆关键词、梗或话题"),
		"user":  toolStringParam(`人物昵称或 user_id（"self" 为当前发言者）`),
		"limit": toolIntParam("每类条数，默认 6", 1, maxRecallPerSource),
	})
}

type recallChatHit struct {
	MessageID string `json:"message_id,omitempty"`
	Time      string `json:"time,omitempty"`
	Sender    string `json:"sender,omitempty"`
	UserID    string `json:"user_id,omitempty"`
	GroupID   string `json:"group_id,omitempty"`
	Text      string `json:"text"`
}

type recallMemoryHit struct {
	Kind    string `json:"kind"`
	Entity  string `json:"entity,omitempty"`
	Topic   string `json:"topic,omitempty"`
	Subject string `json:"subject,omitempty"`
	Scope   string `json:"scope,omitempty"`
	Time    string `json:"time,omitempty"`
	Content string `json:"content"`
}

type recallProfileHit struct {
	UserID   string   `json:"user_id"`
	Name     string   `json:"name,omitempty"`
	Portrait []string `json:"portrait,omitempty"`
}

type recallNotebookHit struct {
	Title   string   `json:"title"`
	Aliases []string `json:"aliases,omitempty"`
	Content string   `json:"content"`
}

type dianaRecallResult struct {
	OK       bool                `json:"ok"`
	Query    string              `json:"query,omitempty"`
	User     string              `json:"user,omitempty"`
	Chat     []recallChatHit     `json:"chat,omitempty"`
	Memories []recallMemoryHit   `json:"memories,omitempty"`
	Profiles []recallProfileHit  `json:"profiles,omitempty"`
	Notebook []recallNotebookHit `json:"notebook,omitempty"`
	Hint     string              `json:"hint,omitempty"`
}

func (t *dianaRecallTool) Run(ctx context.Context, input map[string]any) (string, error) {
	if t == nil || t.runtime == nil {
		return "", fmt.Errorf("diana recall: runtime is not configured")
	}
	query := strings.TrimSpace(configToolString(input, "query"))
	user := strings.TrimSpace(configToolString(input, "user"))
	if query == "" && user == "" {
		return marshalRecallResult(dianaRecallResult{
			OK:   false,
			Hint: "请至少提供 query 或 user 之一。",
		}), nil
	}
	limit := defaultRecallPerSource
	if n, ok := positiveIntValue(input["limit"]); ok {
		limit = min(max(n, 1), maxRecallPerSource)
	}

	subCtx, cancel := context.WithTimeout(ctx, recallSourceTimeout)
	defer cancel()

	cfg := t.runtime.effectiveConfigForEvent(t.event)
	crossGroup := boolValue(cfg.CrossGroupMemoryEnabled, false)

	var (
		wg            sync.WaitGroup
		chatHits      []recallChatHit
		resolvedUsers []string
		memHits       []recallMemoryHit
		notebookHits  []recallNotebookHit
	)

	wg.Add(3)
	go func() {
		defer recoverGoroutinePanic("recall_chat")
		defer wg.Done()
		chatHits, resolvedUsers = t.recallChat(subCtx, query, user, limit, crossGroup)
	}()
	go func() {
		defer recoverGoroutinePanic("recall_memories")
		defer wg.Done()
		memHits = t.recallMemories(subCtx, query, user, limit, crossGroup)
	}()
	go func() {
		defer recoverGoroutinePanic("recall_notebook")
		defer wg.Done()
		notebookHits = t.recallNotebook(subCtx, query, user, limit)
	}()
	wg.Wait()

	// 画像查完前 3 路后立刻补齐，顺带利用聊天记录反解出的 sender user_id。
	profileHits := t.recallProfiles(subCtx, query, user, resolvedUsers)

	result := dianaRecallResult{
		OK:       true,
		Query:    query,
		User:     user,
		Chat:     chatHits,
		Memories: memHits,
		Profiles: profileHits,
		Notebook: notebookHits,
	}
	if len(chatHits) == 0 && len(memHits) == 0 && len(profileHits) == 0 && len(notebookHits) == 0 {
		result.Hint = "本地聊天记录、长期记忆、人物画像和笔记本均未命中相关内容；如需按时间翻原对话可用 search(action=\"chat\")，需查外部公开资料可用 search(action=\"web\")。"
	}
	return marshalRecallResult(result), nil
}

func (t *dianaRecallTool) recallChat(ctx context.Context, query, user string, limit int, crossGroup bool) ([]recallChatHit, []string) {
	tool := newDianaChatHistoryTool(t.runtime, t.event).withRecallSink(t.recallSink)
	args := map[string]any{
		"limit": limit,
	}
	if query != "" {
		args["operation"] = "search"
		args["query"] = query
	} else {
		args["operation"] = "recent"
	}
	if user != "" {
		if strings.EqualFold(user, "self") || looksLikeOpaqueOrNumericUserID(user) {
			args["sender_user_id"] = user
		} else {
			args["sender_name"] = user
		}
	}
	if crossGroup && (t.event.Kind == EventKindGroup || t.runtime.effectiveConfigForEvent(t.event).IsManagerEvent(t.event)) {
		args["scope"] = chatHistoryScopeAll
	}
	raw, err := tool.Run(ctx, args)
	if err != nil || strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	var parsed struct {
		Items []struct {
			MessageID    string `json:"message_id"`
			LocalTime    string `json:"local_time"`
			Sender       string `json:"sender"`
			SenderUserID string `json:"sender_user_id"`
			GroupID      string `json:"group_id"`
			Text         string `json:"text"`
		} `json:"items"`
		ResolvedSenders []struct {
			UserID string `json:"user_id"`
		} `json:"resolved_senders"`
	}
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		return nil, nil
	}
	hits := make([]recallChatHit, 0, min(len(parsed.Items), limit))
	seenText := map[string]bool{}
	seenUsers := map[string]bool{}
	var userIDs []string
	addUser := func(id string) {
		id = strings.TrimSpace(id)
		if id == "" || seenUsers[id] {
			return
		}
		seenUsers[id] = true
		userIDs = append(userIDs, id)
	}
	for _, s := range parsed.ResolvedSenders {
		addUser(s.UserID)
	}
	for _, item := range parsed.Items {
		addUser(item.SenderUserID)
		txt := TruncateNotebookText(strings.TrimSpace(item.Text), recallChatSnippetMax)
		if txt == "" {
			continue
		}
		dedupeKey := item.SenderUserID + "|" + txt
		if seenText[dedupeKey] {
			continue
		}
		seenText[dedupeKey] = true
		hits = append(hits, recallChatHit{
			MessageID: item.MessageID,
			Time:      item.LocalTime,
			Sender:    item.Sender,
			UserID:    item.SenderUserID,
			GroupID:   item.GroupID,
			Text:      txt,
		})
		if len(hits) >= limit {
			break
		}
	}
	return hits, userIDs
}

func (t *dianaRecallTool) recallMemories(ctx context.Context, query, user string, limit int, crossGroup bool) []recallMemoryHit {
	t.runtime.mu.RLock()
	store := t.runtime.structuredMemory
	t.runtime.mu.RUnlock()
	if store == nil {
		return nil
	}
	combined := strings.TrimSpace(strings.TrimSpace(user) + " " + strings.TrimSpace(query))
	if combined == "" {
		return nil
	}
	q := t.runtime.memoryQueryForEvent(ctx, t.event, combined, recallMemoryCandidates)
	q.ExcludeKinds = nil
	q.IncludeCrossGroupThread = true
	if terms := structuredMemorySearchTerms(combined, 16); len(terms) > 0 {
		q.SearchTerms = terms
	}
	items, err := store.ListStructuredMemories(ctx, q)
	if err != nil {
		return nil
	}
	if crossGroup && (q.CrossGroup || len(q.CrossPlatformGroupPrefixes) > 0) {
		sharedQ := q
		sharedQ.SharedPublicOnly = true
		sharedQ.MaxCandidates = sharedPublicMemoryLoadLimit
		if shared, sharedErr := store.ListStructuredMemories(ctx, sharedQ); sharedErr == nil && len(shared) > 0 {
			items = mergeRetrievedMemoryCandidates(items, shared)
		}
	}
	if len(items) == 0 {
		return nil
	}
	analysis := analyzeStructuredMemoryQuery(combined)
	userLower := strings.ToLower(strings.TrimSpace(user))
	queryTerms := structuredMemorySearchTerms(combined, 12)
	type scored struct {
		item  StructuredMemoryItem
		score float64
	}
	var ranked []scored
	for _, item := range items {
		if item.Sensitive {
			continue
		}
		lexical, _, exact := structuredMemoryLexicalScore(item, analysis, nil, len(items))
		bonus := 0.0
		if exact != "" {
			bonus += 0.4
		}
		if userLower != "" && (strings.EqualFold(strings.TrimSpace(item.SubjectUserID), userLower) ||
			strings.Contains(strings.ToLower(item.SubjectName), userLower) ||
			strings.Contains(strings.ToLower(item.Entity), userLower) ||
			strings.Contains(strings.ToLower(item.Content), userLower)) {
			bonus += 0.45
		}
		if hit := memoryCueDirectTermHit(item, queryTerms); hit != "" {
			bonus += 0.3
		}
		total := lexical + bonus + item.Importance*0.15
		if total < 0.25 {
			continue
		}
		ranked = append(ranked, scored{item: item, score: total})
	}
	sort.SliceStable(ranked, func(i, j int) bool {
		if ranked[i].score != ranked[j].score {
			return ranked[i].score > ranked[j].score
		}
		return ranked[i].item.SourceEventTime.After(ranked[j].item.SourceEventTime)
	})

	loc := profileLocation(t.event.ProfileID)
	out := make([]recallMemoryHit, 0, min(len(ranked), limit))
	seen := map[string]bool{}
	for _, r := range ranked {
		content := TruncateNotebookText(strings.TrimSpace(r.item.Content), recallMemorySnippetMax)
		if content == "" || seen[content] {
			continue
		}
		seen[content] = true
		scope := "current"
		if r.item.SourceGroupID != "" && r.item.SourceGroupID != t.event.GroupID {
			scope = "other_group"
		}
		ts := ""
		if !r.item.SourceEventTime.IsZero() {
			ts = r.item.SourceEventTime.In(loc).Format("2006-01-02")
		}
		out = append(out, recallMemoryHit{
			Kind:    string(r.item.Kind),
			Entity:  strings.TrimSpace(r.item.Entity),
			Topic:   strings.TrimSpace(r.item.Topic),
			Subject: strings.TrimSpace(r.item.SubjectName),
			Scope:   scope,
			Time:    ts,
			Content: content,
		})
		if len(out) >= limit {
			break
		}
	}
	return out
}

// visibleProfileIDs 按 relationship 查画像的口径筛掉非主人看不到的人：私聊里只能看
// 自己；群里只能看本群成员（本人、被引用或在本会话近期发过言的人直接认，其他账号用群
// 成员接口核实）。画像按机器人加账号全局存，不筛的话填个账号就能读到任何人的画像。
func (t *dianaRecallTool) visibleProfileIDs(ctx context.Context, ids []string) []string {
	if len(ids) == 0 || t.runtime.relationshipPolicy(ctx, t.event).Owner {
		return ids
	}
	requester := strings.TrimSpace(t.event.UserID)
	groupID := strings.TrimSpace(t.event.GroupID)
	if t.event.Kind != EventKindGroup || groupID == "" {
		return slices.DeleteFunc(ids, func(id string) bool { return id != requester })
	}
	present := map[string]bool{requester: true}
	if t.event.Quoted != nil {
		present[strings.TrimSpace(t.event.Quoted.UserID)] = true
	}
	for _, id := range mentionedUserIDs(t.event.Segments) {
		present[id] = true
	}
	for _, item := range t.runtime.contextHistory(t.event) {
		present[strings.TrimSpace(item.UserID)] = true
	}
	return slices.DeleteFunc(ids, func(id string) bool {
		if present[id] {
			return false
		}
		member, err := t.runtime.getGroupMemberInfoForEvent(ctx, t.event, groupID, id)
		return err != nil || strings.TrimSpace(member.UserID) != id
	})
}

func (t *dianaRecallTool) recallProfiles(ctx context.Context, query, user string, chatResolvedUsers []string) []recallProfileHit {
	t.runtime.mu.RLock()
	store := t.runtime.userMemory
	t.runtime.mu.RUnlock()
	if store == nil {
		return nil
	}
	var candidateIDs []string
	seen := map[string]bool{}
	addID := func(id string) {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			return
		}
		seen[id] = true
		candidateIDs = append(candidateIDs, id)
	}
	if strings.EqualFold(user, "self") {
		addID(t.event.UserID)
	} else if looksLikeOpaqueOrNumericUserID(user) {
		addID(user)
	}
	// 从近期上下文里按昵称匹配目标人。
	if user != "" {
		userLower := strings.ToLower(user)
		for _, item := range t.runtime.contextHistory(t.event) {
			if strings.Contains(strings.ToLower(strings.TrimSpace(item.SenderName)), userLower) {
				addID(item.UserID)
			}
		}
	}
	for _, id := range chatResolvedUsers {
		addID(id)
	}
	// 如果没指定 user，但当前消息在问自己或引用了某人，顺手带上相关画像。
	if len(candidateIDs) == 0 {
		if t.event.Quoted != nil && strings.TrimSpace(t.event.Quoted.UserID) != "" && t.event.Quoted.UserID != t.event.SelfID {
			addID(t.event.Quoted.UserID)
		}
		addID(t.event.UserID)
	}

	candidateIDs = t.visibleProfileIDs(ctx, candidateIDs)
	out := make([]recallProfileHit, 0, min(len(candidateIDs), 4))
	for _, uid := range candidateIDs {
		if len(out) >= 4 {
			break
		}
		state, err := t.runtime.loadTargetUserMemory(ctx, store, t.event, uid)
		if err != nil || len(state.merged.Portrait) == 0 {
			continue
		}
		lines := make([]string, 0, len(state.merged.Portrait))
		for _, trait := range state.merged.Portrait {
			val := strings.TrimSpace(trait.Value)
			if val == "" {
				continue
			}
			label := strings.TrimSpace(trait.Label)
			if label == "" {
				label = PortraitFieldLabel(trait.Field)
			}
			if label != "" {
				lines = append(lines, label+"："+val)
			} else {
				lines = append(lines, val)
			}
		}
		if len(lines) == 0 {
			continue
		}
		out = append(out, recallProfileHit{
			UserID:   uid,
			Name:     strings.TrimSpace(state.merged.DisplayName),
			Portrait: lines,
		})
	}
	return out
}

func (t *dianaRecallTool) recallNotebook(ctx context.Context, query, user string, limit int) []recallNotebookHit {
	store := t.runtime.notebookStore()
	if store == nil {
		return nil
	}
	combined := strings.TrimSpace(strings.TrimSpace(query) + " " + strings.TrimSpace(user))
	if combined == "" {
		return nil
	}
	scopes := notebookScopeKeys(t.event)
	if len(scopes) == 0 {
		return nil
	}
	entries, err := store.ListNotebookEntries(ctx, NotebookQuery{
		ScopeKeys: scopes,
		Limit:     recallNotebookLimit,
		Now:       time.Now(),
	})
	if err != nil || len(entries) == 0 {
		return nil
	}
	terms := structuredMemorySearchTerms(combined, 10)
	if len(terms) == 0 {
		terms = []string{strings.ToLower(combined)}
	}
	type scored struct {
		entry NotebookEntry
		score int
	}
	var matched []scored
	seenID := map[string]bool{}
	for _, entry := range entries {
		if seenID[entry.ID] {
			continue
		}
		seenID[entry.ID] = true
		termLower := strings.ToLower(strings.TrimSpace(entry.Term))
		meaningLower := strings.ToLower(strings.TrimSpace(entry.Meaning))
		aliasesLower := strings.ToLower(strings.Join(entry.Aliases, " "))
		score := 0
		for _, term := range terms {
			term = strings.ToLower(strings.TrimSpace(term))
			if term == "" {
				continue
			}
			if termLower == term {
				score += 6
			} else if strings.Contains(termLower, term) {
				score += 4
			}
			if strings.Contains(aliasesLower, term) {
				score += 3
			}
			if strings.Contains(meaningLower, term) {
				score += 2
			}
		}
		if score > 0 {
			matched = append(matched, scored{entry: entry, score: score})
		}
	}
	sort.SliceStable(matched, func(i, j int) bool {
		if matched[i].score != matched[j].score {
			return matched[i].score > matched[j].score
		}
		return matched[i].entry.UpdatedAt.After(matched[j].entry.UpdatedAt)
	})
	out := make([]recallNotebookHit, 0, min(len(matched), limit))
	for _, m := range matched {
		out = append(out, recallNotebookHit{
			Title:   strings.TrimSpace(m.entry.Term),
			Aliases: m.entry.Aliases,
			Content: TruncateNotebookText(strings.TrimSpace(m.entry.Meaning), recallNotebookBodyMax),
		})
		if len(out) >= limit {
			break
		}
	}
	return out
}

func looksLikeOpaqueOrNumericUserID(s string) bool {
	s = strings.TrimSpace(s)
	if s == "" {
		return false
	}
	if strings.HasPrefix(s, "u_") || strings.HasPrefix(s, "b_") {
		return true
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return len(s) >= 5
}

func positiveIntValue(raw any) (int, bool) {
	switch v := raw.(type) {
	case int:
		return v, v > 0
	case int64:
		return int(v), v > 0
	case float64:
		return int(v), v >= 1
	default:
		return 0, false
	}
}

func marshalRecallResult(res dianaRecallResult) string {
	b, err := json.Marshal(res)
	if err != nil {
		return `{"ok":false,"hint":"recall 序列化失败"}`
	}
	return string(b)
}
