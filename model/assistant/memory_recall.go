// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"strings"
	"time"
)

// memoryQueryForEvent 组装记忆检索条件。text 里点到的人（@、引用、昵称或旧昵称）
// 经发言人名录解析成账号，他们的个人记忆提权：问「小明喜欢什么」时，记在小明账号下
// 的记忆正文主语就是他、往往不写名字，他改过昵称时 subject_name 也对不上，只靠关键词
// 排不进候选。
func (r *Runtime) memoryQueryForEvent(ctx context.Context, event MessageEvent, text string, limit int) StructuredMemoryQuery {
	cfg := r.effectiveConfigForEvent(event)
	var mentioned []string
	if strings.TrimSpace(text) != "" {
		mentioned = r.mentionedSubjectUserIDs(ctx, event, text)
	}
	crossGroup := boolValue(cfg.CrossGroupMemoryEnabled, false) && (event.Kind == EventKindGroup || event.Kind == EventKindPrivate)
	var view crossGroupView
	if crossGroup {
		view = r.crossGroupVisibility(ctx, event)
	}
	profiles, prefixes := r.crossPlatformMemorySources(event, cfg)
	return StructuredMemoryQuery{
		PersonaID: MemoryPersonaID(cfg.SystemPrompt), RecentSpeakerIDs: r.recentMemorySpeakers(event),
		CrossGroupRestricted: view.restricted, CrossGroupSessions: view.sessions,
		MentionedSubjectUserIDs: mentioned,
		SubjectUserID:           event.UserID, LinkedSubjects: r.linkedMemorySubjects(event), Session: sessionKey(event), GroupID: event.GroupID,
		Text: text, SearchTerms: structuredMemorySearchTerms(text, 48), Now: time.Now(), MaxCandidates: limit,
		ExcludeKinds:       []MemoryKind{MemoryKindThread},
		CrossGroup:         crossGroup,
		GroupSessionPrefix: groupHistorySessionPrefix(event), CrossPlatformGroupPrefixes: prefixes, CrossPlatformProfiles: profiles,
	}
}

// Exact entity/topic links supply one bounded hop, never a recursive graph
// walk. The store re-applies visibility, namespace, status and expiry filters.
func (r *Runtime) expandMemoryAssociations(ctx context.Context, store StructuredMemoryStore, query StructuredMemoryQuery, event MessageEvent, items []StructuredMemoryItem) []StructuredMemoryItem {
	rank := injectionMemoryRank
	if query.Unlimited {
		// 工具检索翻页：种子也按稳定排序选，翻页之间关联分不随 last_verified_at 变；
		// 关联到的邻居不设条数上限（linked 继承 Unlimited）。
		rank = toolMemoryRank
	}
	seeds := rankStructuredMemoriesWith(items, event, query.Text, query.Now, rank)
	linked := query
	linked.SharedPublicOnly = false
	linked.Text, linked.SearchTerms = "", nil
	linked.MaxCandidates = 24
	linked.Kinds = []MemoryKind{MemoryKindFact, MemoryKindSummary}
	scores := map[string]float64{}
	for _, seed := range seeds {
		if seed.SubjectUserID != "" || seed.Sensitive || seed.SourceGroupID == "" || seed.Visibility != MemoryVisibilitySession || (seed.Kind != MemoryKindFact && seed.Kind != MemoryKindSummary) {
			continue
		}
		// Core preferences and coincidentally important items are not query seeds.
		lexical, _, exact := structuredMemoryLexicalScore(seed, analyzeStructuredMemoryQuery(query.Text), nil, len(items))
		if lexical < 0.08 && exact == "" {
			continue
		}
		label, field := strings.TrimSpace(seed.Entity), "entity"
		if label == "" {
			label, field = strings.TrimSpace(seed.Topic), "topic"
		}
		if len([]rune(label)) < 2 || len([]rune(label)) > 80 {
			continue
		}
		key := field + ":" + strings.ToLower(label)
		if _, ok := scores[key]; ok {
			continue
		}
		scores[key] = seed.RetrievalScore * 0.6
		if field == "entity" {
			linked.RelatedEntities = append(linked.RelatedEntities, label)
		} else {
			linked.RelatedTopics = append(linked.RelatedTopics, label)
		}
		if len(scores) >= 3 {
			break
		}
	}
	if len(scores) == 0 {
		return items
	}
	neighbors, err := store.ListStructuredMemories(ctx, linked)
	if err != nil {
		return items
	}
	linkedItems := make([]StructuredMemoryItem, 0, len(neighbors))
	for _, neighbor := range neighbors {
		item := &neighbor
		if item.SubjectUserID != "" || item.Sensitive || item.SourceGroupID == "" || item.Visibility != MemoryVisibilitySession || (item.Kind != MemoryKindFact && item.Kind != MemoryKindSummary) {
			continue
		}
		for _, field := range []struct{ name, value string }{{"entity", item.Entity}, {"topic", item.Topic}} {
			if score := scores[field.name+":"+strings.ToLower(strings.TrimSpace(field.value))]; score > item.AssociationScore {
				item.AssociationScore, item.AssociationLabel = score, field.value
			}
		}
		if item.AssociationScore > 0 {
			linkedItems = append(linkedItems, *item)
		}
	}
	for index := range items {
		for _, linkedItem := range linkedItems {
			if items[index].ID != "" && items[index].ID == linkedItem.ID {
				items[index].AssociationScore = linkedItem.AssociationScore
				items[index].AssociationLabel = linkedItem.AssociationLabel
			}
		}
	}
	return mergeRetrievedMemoryCandidates(items, linkedItems)
}
