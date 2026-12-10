// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"encoding/json"
	"sort"
	"strings"
	"time"

	"github.com/SuInk/diana/model/llm"
)

// 做梦照 Claude Code 的 Auto Dream 组织：一天一次，先看日志，原话按需检索，不逐条读。
//
// 以前做梦只喂最近 120 条原话，两次做梦之间多出来的都没人看（12-10 生产一个群两次做梦
// 之间积了 471 条，上午那段从没进过摘要）。逐段喂完又太贵：最热闹的频道一天四千条，
// 一段一次要做三十多次。Claude Code 的做梦不读完整对话记录，只按要紧的词去搜
// （第三方转述的提示词原句："don't read transcripts end-to-end, only grep for terms
// you think matter"）。这里的「日志」是短窗合批每次留下的进行状态快照，已经按时间
// 记下了每段在聊什么；做梦模型看着日志决定要核对哪件事，再用主聊天同一套 search 去原话里搜。
const (
	// dreamLookback 是一次做梦最远看多久：上次做梦以来、但不早于这个时间的消息和日志。
	dreamLookback = 7 * 24 * time.Hour
	// dreamMaxBacklogEvents 是检索范围里最多留多少条原话（取最新的）。
	dreamMaxBacklogEvents = 6000
	// dreamRecentEvents 是逐条给出的最近原话条数，用来更新「现在聊到哪」的便签。
	dreamRecentEvents = 40
	// dreamLogMaxEntries / dreamLogMaxRunes：日志太长时均匀抽取，最后一条总保留。
	dreamLogMaxEntries = 120
	dreamLogMaxRunes   = 8000
	// dreamSearchRounds 是最多检索几轮，之后必须提交。
	dreamSearchRounds = 6
)

const dreamSearchToolName = "search"

// dreamMaterial 是一次做梦的全部输入。
type dreamMaterial struct {
	// backlog 是上次做梦以来的原话（按时间排），用来定条数和时间范围；检索走 search。
	backlog []MessageEvent
	// recent 是其中最近的几十条，原样给模型。
	recent []MessageEvent
	// log 是同一时间段里短窗合批留下的进行状态快照。
	log  []string
	from time.Time
}

// loadDreamMaterial 取上次做梦以来的原话和日志。拿不到时间线的存储退回旧办法：
// 最近一段原话，没有日志。
func (r *Runtime) loadDreamMaterial(ctx context.Context, store StructuredMemoryStore, session string, sample MessageEvent, seeded []MessageEvent) dreamMaterial {
	now := r.clock()
	from := now.Add(-dreamLookback)
	ledgerStore, _ := store.(MemoryLedgerStore)
	if ledgerStore != nil {
		if cursor, found, err := ledgerStore.LatestDream(ctx, sample.ProfileID, session); err == nil && found && !cursor.WindowEnd.IsZero() {
			if next := cursor.WindowEnd.Add(time.Second); next.After(from) {
				from = next
			}
		}
	}
	var material dreamMaterial
	material.from = from

	r.mu.RLock()
	msgStore := r.messageStore
	r.mu.RUnlock()
	if timeline, ok := msgStore.(MessageTimelineStore); ok {
		loadCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		events, err := timeline.ListMessageEventsBetween(loadCtx, session, from.Unix(), now.Unix())
		cancel()
		if err == nil {
			material.backlog = events
		}
	}
	if material.backlog == nil {
		material.backlog = r.recentDreamEvents(ctx, msgStore, session, sample, seeded)
	}
	if len(material.backlog) > dreamMaxBacklogEvents {
		material.backlog = material.backlog[len(material.backlog)-dreamMaxBacklogEvents:]
	}
	material.recent = material.backlog[max(0, len(material.backlog)-dreamRecentEvents):]
	if ledgerStore != nil {
		material.log = r.dreamLog(ctx, ledgerStore, sample.ProfileID, session, from)
	}
	return material
}

// recentDreamEvents 是没有时间线时的旧取法：任务带来的、内存里攒的、库里最近的，去重后
// 取最近 dreamMaxSampleEvents 条。
func (r *Runtime) recentDreamEvents(ctx context.Context, msgStore MessageHistoryStore, session string, sample MessageEvent, seeded []MessageEvent) []MessageEvent {
	var collected []MessageEvent
	seen := map[string]bool{}
	push := func(items []MessageEvent) {
		for _, item := range items {
			key := messageHistoryDedupeKey(item)
			if key != "" && seen[key] {
				continue
			}
			if key != "" {
				seen[key] = true
			}
			collected = append(collected, item)
		}
	}
	push(seeded)
	r.dreamTracker.mu.Lock()
	if entry := r.dreamTracker.sessions[dreamScopeKey(sample.ProfileID, session)]; entry != nil {
		push(entry.pendingEvents)
	}
	r.dreamTracker.mu.Unlock()
	r.mu.RLock()
	memHistory := append([]MessageEvent(nil), r.history[session]...)
	r.mu.RUnlock()
	if msgStore != nil {
		loadCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		recent, err := msgStore.ListRecentMessageEvents(loadCtx, session, dreamMaxSampleEvents)
		cancel()
		if err == nil {
			push(recent)
		}
	}
	push(memHistory)
	sort.SliceStable(collected, func(i, j int) bool { return collected[i].Time < collected[j].Time })
	if len(collected) > dreamMaxSampleEvents {
		collected = collected[len(collected)-dreamMaxSampleEvents:]
	}
	if collected == nil {
		collected = []MessageEvent{}
	}
	return collected
}

// dreamLog 列出 from 之后短窗合批每次写下的进行状态，按时间排，连续相同的只留一条。
func (r *Runtime) dreamLog(ctx context.Context, ledgerStore MemoryLedgerStore, profileID, session string, from time.Time) []string {
	loadCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	records, err := ledgerStore.ListMemoryLedger(loadCtx, MemoryLedgerFilter{
		BotProfileID: profileID,
		Session:      session,
		Stage:        MemoryLedgerStageWindow,
		Since:        from,
		Limit:        200,
	})
	cancel()
	if err != nil {
		return nil
	}
	sort.SliceStable(records, func(i, j int) bool { return records[i].CreatedAt.Before(records[j].CreatedAt) })
	location := profileLocation(profileID)
	var entries []string
	last := ""
	for _, record := range records {
		for _, change := range record.MemoryChanges {
			if change.Action != "thread" {
				continue
			}
			content := strings.TrimSpace(change.Content)
			if content == "" || content == last {
				continue
			}
			last = content
			entries = append(entries, "["+record.CreatedAt.In(location).Format("01-02 15:04")+"] "+content)
		}
	}
	return thinDreamLog(entries)
}

// thinDreamLog 在日志过长时均匀抽取，最后一条（最接近现在）总保留。
func thinDreamLog(entries []string) []string {
	total := 0
	for _, entry := range entries {
		total += len([]rune(entry))
	}
	keep := len(entries)
	if keep > dreamLogMaxEntries {
		keep = dreamLogMaxEntries
	}
	if total > dreamLogMaxRunes && total > 0 {
		keep = min(keep, max(1, len(entries)*dreamLogMaxRunes/total))
	}
	if keep >= len(entries) {
		return entries
	}
	out := make([]string, 0, keep)
	for index := 0; index < keep; index++ {
		out = append(out, entries[(index+1)*len(entries)/keep-1])
	}
	return out
}

func dreamSearchTool() llm.ToolDefinition {
	return llm.ToolDefinition{
		Name:        dreamSearchToolName,
		Description: "检索本会话上次做梦以来的聊天记录（关键词和语义两路召回），返回命中的消息。日志里提到、需要核对原话或补全细节的事再搜，只搜要紧的词，不必逐段翻。",
		Parameters: toolObjectSchema([]string{"query"}, map[string]any{
			"query":       toolStringParam("要找的内容，关键词或一句话描述"),
			"sender_name": toolStringParam("只看某个人说的，填昵称；不限就留空"),
			"order":       toolEnumParam("结果顺序：relevance 按相关度（默认），oldest 从早到晚，newest 从晚到早", "relevance", "oldest", "newest"),
		}),
	}
}

// dreamChatSearch 把 dream 的检索交给主聊天的 search(action=chat) 后端：会话锁在本会话，
// 时间锁在 [from, through]，模型只能给 query、sender_name 和 order。
func (r *Runtime) dreamChatSearch(sample MessageEvent, from, through time.Time) func(context.Context, map[string]any) string {
	event := withoutReplyRuntimeState(sample)
	event.Time = through.Unix()
	event.Quoted = nil
	event.SemanticSourceMessageID = ""
	tool := &dianaChatHistoryTool{runtime: r, event: event}
	return func(ctx context.Context, args map[string]any) string {
		input := map[string]any{
			"operation":    "search",
			"scope":        "current",
			"query":        strings.TrimSpace(configToolString(args, "query")),
			"sender_name":  strings.TrimSpace(configToolString(args, "sender_name")),
			"order":        firstNonEmpty(strings.TrimSpace(configToolString(args, "order")), "relevance"),
			"from_time":    from.Unix(),
			"through_time": through.Unix(),
		}
		if input["query"] == "" && input["sender_name"] == "" {
			return "query 不能为空。"
		}
		result, err := tool.search(ctx, input)
		if err != nil {
			return "检索失败：" + err.Error()
		}
		text, err := marshalDianaChatHistoryResult(ctx, result)
		if err != nil {
			return "检索失败：" + err.Error()
		}
		return text
	}
}

// runDreamAgent 让做梦模型先按需检索、再提交：每轮可以调 search，最多
// dreamSearchRounds 轮，之后只给 dream_submit 且必须调用。第一轮就调不通（不支持工具
// 之类）时退回原来的单次提交。各轮用量累加。
func runDreamAgent(ctx context.Context, client LLMProvider, messages []llm.Message, search func(context.Context, map[string]any) string) (memoryLLMOutput, error) {
	submit := dreamSubmitTool()
	searchTool := dreamSearchTool()
	messages = append([]llm.Message(nil), messages...)
	var out memoryLLMOutput
	for round := 0; ; round++ {
		req := llm.GenerateRequest{
			Messages:                messages,
			Tools:                   []llm.ToolDefinition{searchTool, submit},
			ReasoningEffortFallback: "low",
		}
		if round >= dreamSearchRounds || search == nil {
			req.Tools = []llm.ToolDefinition{submit}
			req.ToolChoice = submit.Name
		}
		response, err := client.Generate(ctx, req)
		if err != nil {
			if round == 0 {
				return generateMemoryToolEnvelope(ctx, client, messages, submit)
			}
			return out, err
		}
		out.Model = firstNonEmpty(response.Model, out.Model)
		out.Usage.Add(response.Usage)
		var searches []llm.ToolCall
		for _, call := range response.ToolCalls {
			switch call.Name {
			case submit.Name:
				raw, marshalErr := json.Marshal(call.Arguments)
				if marshalErr != nil {
					return out, marshalErr
				}
				out.Raw = string(raw)
				return out, nil
			case searchTool.Name:
				searches = append(searches, call)
			}
		}
		if len(searches) == 0 {
			// 没调工具：按旧约定把正文当 JSON 结果。
			out.Raw = response.Text
			return out, nil
		}
		messages = append(messages, llm.Message{
			Role:              llm.RoleAssistant,
			Content:           response.Text,
			ToolCalls:         response.ToolCalls,
			ResponsesOutput:   response.ResponsesOutput,
			ContinuationScope: response.ContinuationScope,
			AnthropicThinking: response.AnthropicThinking,
			ReasoningContent:  response.ReasoningContent,
		})
		for _, call := range response.ToolCalls {
			content := "本轮只能检索或提交。"
			if call.Name == searchTool.Name {
				content = search(ctx, call.Arguments)
			}
			messages = append(messages, llm.Message{Role: llm.RoleTool, ToolCallID: call.ID, ToolName: call.Name, Content: content})
		}
	}
}
