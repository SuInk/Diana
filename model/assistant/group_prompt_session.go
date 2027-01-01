package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/SuInk/diana/model/agent"
	"github.com/SuInk/diana/model/llm"
)

// GroupPromptSession contains only group-public history, its summary and tool names. Never
// persist retrieved memories, private thread state, credentials or tool objects.
// The archive remains authoritative for edits, deletions and context resets.
type GroupPromptSession struct {
	Generation  int64    `json:"generation"`
	Anchor      string   `json:"anchor,omitempty"`
	Checkpoint  string   `json:"checkpoint,omitempty"`
	LoadedTools []string `json:"loaded_tools,omitempty"`
	// ToolLastUsed 记着每个已加载工具最近一次加载或调用的时间（Unix 秒），
	// loadedTools 按它淘汰久未使用的工具。没有记录的视同很久没用。
	ToolLastUsed map[string]int64          `json:"tool_last_used,omitempty"`
	History      []GroupPromptHistoryEntry `json:"history,omitempty"`
}

// promptContextSummary reads the source at assembly time, not the earlier routing
// snapshot. Taking the session lock before reading prevents an older request from
// publishing its checkpoint after a newer one. Store I/O never holds r.mu.
func (r *Runtime) promptContextSummary(event MessageEvent, sessionThread string, budget int64) (string, bool) {
	s := r.groupPromptSession(event)
	r.mu.RLock()
	if s != nil {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.invalidated {
			r.mu.RUnlock()
			return "", false
		}
	}
	var summary string
	if r.structuredMemory == nil && strings.TrimSpace(sessionThread) == "" {
		var present bool
		summary, present = r.contextSummaries[sessionKey(event)]
		if !present && s != nil {
			summary = s.data.Checkpoint
		}
	}
	summary, recompressed := r.fitOlderSummaryToBudget(rawMessageWithoutImagePlaceholders(summary), budget)
	changed := s != nil && s.data.Checkpoint != summary
	if changed {
		s.data.Checkpoint = summary
	}
	r.mu.RUnlock()
	if changed {
		s.saveLocked()
		if s.invalidated {
			return "", false
		}
	}
	return summary, recompressed
}

type GroupPromptHistoryEntry struct {
	Key        string        `json:"key"`
	SourceHash string        `json:"source_hash"`
	Messages   []llm.Message `json:"messages"`
}

// Save must atomically reject a stale generation after ResetContextHistory.
type GroupPromptSessionStore interface {
	LoadGroupPromptSession(context.Context, string, string) (GroupPromptSession, error)
	SaveGroupPromptSession(context.Context, string, string, GroupPromptSession) (bool, error)
}

type groupPromptSession struct {
	mu                  sync.Mutex
	key, session        string
	store               GroupPromptSessionStore
	data                GroupPromptSession
	loaded, invalidated bool
	historyRevision     uint64
	chatGPTWindowStart  string
	recallsLoaded       bool
	recalledIDs         map[string]bool
}

// The short legacy history still drives background memory extraction. Its
// compaction must not evict a warm prompt's raw messages.
type groupPromptHistoryBuffer struct {
	Session string
	Events  []MessageEvent
}

func groupPromptSessionKey(event MessageEvent) string {
	// sessionKey alone is not sufficient when a Runtime serves multiple bots or
	// when two platforms use the same numeric group ID.
	return fmt.Sprintf("%q/%q/%q/%q", event.Platform, event.ProfileID, event.SelfID, sessionKey(event))
}

func samePromptGroupScope(current, item MessageEvent) bool {
	return (item.GroupID == "" || item.GroupID == current.GroupID) &&
		(item.ProfileID == "" || item.ProfileID == current.ProfileID) &&
		(item.Platform == "" || item.Platform == current.Platform) &&
		(item.SelfID == "" || item.SelfID == current.SelfID) &&
		(item.ContextNamespace == "" || item.ContextNamespace == current.ContextNamespace)
}

// groupPromptSessionSlot 只取内存中的会话。撤回通知可能先于首次对话，不为它读库。
func (r *Runtime) groupPromptSessionSlot(event MessageEvent) *groupPromptSession {
	key := groupPromptSessionKey(event)
	r.mu.Lock()
	if r.groupPromptSessions == nil {
		r.groupPromptSessions = make(map[string]*groupPromptSession)
	}
	s := r.groupPromptSessions[key]
	if s != nil {
		s.mu.Lock()
		invalidated := s.invalidated
		s.mu.Unlock()
		if invalidated {
			s = nil
		}
	}
	if s == nil {
		store, _ := r.messageStore.(GroupPromptSessionStore)
		s = &groupPromptSession{key: key, session: sessionKey(event), store: store}
		r.groupPromptSessions[key] = s
	}
	r.mu.Unlock()
	return s
}

func (r *Runtime) groupPromptSession(event MessageEvent) *groupPromptSession {
	if event.Kind != EventKindGroup || strings.TrimSpace(event.GroupID) == "" {
		return nil
	}
	s := r.groupPromptSessionSlot(event)
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.loaded {
		if s.store != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			data, err := s.store.LoadGroupPromptSession(ctx, s.key, s.session)
			cancel()
			if err != nil {
				log.Printf("diana group prompt session load failed: %v", err)
				return nil // retry next turn; do not overwrite a snapshot we could not read
			}
			s.data = data
		}
		s.loaded = true
	}
	if s.invalidated {
		return nil
	}
	return s
}

func (s *groupPromptSession) saveLocked() {
	if s.store == nil || s.invalidated {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	ok, err := s.store.SaveGroupPromptSession(ctx, s.key, s.session, s.data)
	if err != nil {
		log.Printf("diana group prompt session save failed: %v", err)
		return
	}
	if !ok {
		s.invalidated = true
	}
}

// 群里加载过的工具以前只增不减：模型某一轮用过一次的工具，契约（description 加
// schema）此后每轮都带着。线上一个活跃群攒到 20 个、近 2 万字，比人设还长。现在
// 超过 loadedToolIdleTTL 没用过的退回按需目录，再用时模型重新 tool_search 一次；
// 同时最多保留 maxPersistedLoadedTools 个最近用过的。淘汰只在工具跨过期限时发生，
// 前缀缓存只在那一轮断一次。
const (
	loadedToolIdleTTL       = 48 * time.Hour
	maxPersistedLoadedTools = 8
	// loadedToolTouchInterval 内重复调用不再刷新时间，免得每轮都写库。
	loadedToolTouchInterval = time.Hour
)

var groupPromptSessionNow = time.Now

func (s *groupPromptSession) loadedTools() []string {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.invalidated {
		return nil
	}
	if kept := s.data.liveLoadedTools(groupPromptSessionNow()); len(kept) != len(s.data.LoadedTools) {
		s.data.LoadedTools = kept
		for name := range s.data.ToolLastUsed {
			if !slices.Contains(kept, name) {
				delete(s.data.ToolLastUsed, name)
			}
		}
		s.saveLocked()
	}
	return append([]string(nil), s.data.LoadedTools...)
}

// liveLoadedTools 去掉过期的工具，超出上限时只留最近用过的那几个，其余保持原顺序：
// 契约按这个顺序渲染，顺序不动前缀才稳。
func (d GroupPromptSession) liveLoadedTools(now time.Time) []string {
	cutoff := now.Add(-loadedToolIdleTTL).Unix()
	live := make([]string, 0, len(d.LoadedTools))
	for _, name := range d.LoadedTools {
		if d.ToolLastUsed[name] > cutoff {
			live = append(live, name)
		}
	}
	if len(live) <= maxPersistedLoadedTools {
		return live
	}
	recent := slices.Clone(live)
	slices.SortStableFunc(recent, func(a, b string) int {
		return cmp.Compare(d.ToolLastUsed[b], d.ToolLastUsed[a])
	})
	keep := make(map[string]bool, maxPersistedLoadedTools)
	for _, name := range recent[:maxPersistedLoadedTools] {
		keep[name] = true
	}
	return slices.DeleteFunc(live, func(name string) bool { return !keep[name] })
}

func (s *groupPromptSession) rememberTools(names []string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.invalidated {
		return
	}
	seen := make(map[string]bool, len(s.data.LoadedTools))
	for _, name := range s.data.LoadedTools {
		seen[name] = true
	}
	now := groupPromptSessionNow().Unix()
	changed := false
	for _, name := range names {
		if name != "" && !seen[name] {
			seen[name] = true
			s.data.LoadedTools = append(s.data.LoadedTools, name)
			s.touchToolLocked(name, now)
			changed = true
		}
	}
	if changed {
		s.saveLocked()
	}
}

// touchTools 在一轮回复结束后刷新本轮实际调用过的已加载工具。
func (s *groupPromptSession) touchTools(steps []agent.Step) {
	if s == nil || len(steps) == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.invalidated {
		return
	}
	now := groupPromptSessionNow().Unix()
	changed := false
	for _, step := range steps {
		if step.Skipped || !slices.Contains(s.data.LoadedTools, step.Tool) {
			continue
		}
		if now-s.data.ToolLastUsed[step.Tool] >= int64(loadedToolTouchInterval/time.Second) {
			s.touchToolLocked(step.Tool, now)
			changed = true
		}
	}
	if changed {
		s.saveLocked()
	}
}

func (s *groupPromptSession) touchToolLocked(name string, now int64) {
	if s.data.ToolLastUsed == nil {
		s.data.ToolLastUsed = map[string]int64{}
	}
	s.data.ToolLastUsed[name] = now
}

func (s *groupPromptSession) anchor() string {
	if s == nil {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.invalidated {
		return ""
	}
	return s.data.Anchor
}

func (s *groupPromptSession) rememberAnchor(anchor string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.invalidated || s.data.Anchor == anchor {
		return
	}
	s.data.Anchor = anchor
	s.saveLocked()
}

// historyRenderVersion 进渲染缓存的源哈希：历史的渲染形态变了就加一，已存的条目
// 下一轮按新形态重渲染，不会新旧两种形态混在一份请求里。2 起机器人发言是 send 调用；
// 3～6 是 v0.9.11 前后试过又退回的形态（表情包一句话标注、同天只写时分秒、雨夹雪格式、
// 引用不展开），7 起回到 2 的形态，8 起历史和引用里的 @ 提及补上显示名，9 起压短历史
// 工具调用里过长的参数并把系统报错提示按旁白渲染，10 起历史行补上 message_id 供 send.reply_to 引用。
const historyRenderVersion = 15

// historyReplyCoalesceMaxGapSeconds 是相邻两条机器人纯发言合并回同一次 send 调用的
// 最大时间间隔。一次 send 拆成多条气泡发出时各段间隔通常在几秒内；超过这个间隔多半是
// 另一次主动发言或新的一轮，保留为独立调用，避免改写前面已经进前缀缓存的轮次。
const historyReplyCoalesceMaxGapSeconds int64 = 60

// stableGroupHistory reuses each rendered public event across turns/restarts.
// The previous ordering wins for surviving entries; late backfills append.
// Removed/edited events deliberately invalidate the prefix instead of retaining
// withdrawn content. Memory retrieval is never part of this journal.
//
// 返回值第二项是「历史媒体补充描述」块：条目带着「尚无缓存描述」占位进 journal
// 后就冻住了，不再因为描述迟到落地而原地重画（每补一张图就在窗口中间断一次前缀
// 缓存）；补好的描述按 #消息号 收在这个块里，由调用方放到缓存断点之后。
func (r *Runtime) stableGroupHistory(ctx context.Context, event MessageEvent, cfg BotConfig, history []MessageEvent, direct bool, skip map[string]bool) ([]llm.Message, string) {
	s := r.groupPromptSession(event)
	var previous []GroupPromptHistoryEntry
	var revision uint64
	if s != nil {
		s.mu.Lock()
		s.historyRevision++
		revision = s.historyRevision
		previous = append(previous, s.data.History...)
		s.mu.Unlock()
	}
	old := make(map[string]GroupPromptHistoryEntry, len(previous))
	for _, entry := range previous {
		old[entry.Key] = entry
	}
	var localHistory []MessageEvent
	for _, item := range history {
		if event.Kind != EventKindGroup || samePromptGroupScope(event, item) {
			localHistory = append(localHistory, item)
		}
	}
	groups, recent := historyContextMetadata(localHistory, event.Time, cfg.BotAccount)
	if direct {
		r.prioritizePromptHistoryImages(ctx, event, cfg, history, old)
	}
	resolveAt := r.atMentionNameResolver(ctx, event, history...)
	entries := make(map[string]GroupPromptHistoryEntry, len(history))
	eventsByKey := make(map[string]MessageEvent, len(history))
	rendered := make(map[string]struct{})
	var order []string
	for _, item := range history {
		if item.MessageID != "" && (item.MessageID == event.MessageID || skip[item.MessageID]) {
			continue
		}
		if event.Kind == EventKindGroup && !samePromptGroupScope(event, item) {
			continue
		}
		key := messageHistoryDedupeKey(item)
		if key == "" {
			continue
		}
		// Source data, not asynchronous image descriptions or request-relative
		// timestamps, controls replacement. Edits must become visible immediately.
		source, _ := json.Marshal(struct {
			Event  MessageEvent
			Reply  string
			Direct bool
			Bot    string
			Render int
		}{withoutReplyRuntimeState(item), item.botReply, direct, cfg.BotAccount, historyRenderVersion})
		hash := promptCacheHash(string(source))
		entry, ok := old[key]
		if !ok || entry.SourceHash != hash {
			entry = GroupPromptHistoryEntry{Key: key, SourceHash: hash, Messages: r.renderPromptHistoryEvent(ctx, event, item, cfg, direct, resolveAt)}
			rendered[key] = struct{}{}
		}
		if _, exists := entries[key]; !exists {
			order = append(order, key)
		}
		entries[key] = entry
		eventsByKey[key] = item
	}
	var next []GroupPromptHistoryEntry
	for _, entry := range previous {
		if current, ok := entries[entry.Key]; ok {
			next = append(next, current)
			delete(entries, entry.Key)
		}
	}
	for _, key := range order {
		if entry, ok := entries[key]; ok {
			next = append(next, entry)
			delete(entries, key)
		}
	}
	// 冻结占位只为不在窗口中间断前缀。窗口前端滑走、某条历史被编辑这类变化会让
	// 前缀从 diverge 起本来就断，这之后还挂着占位的条目顺手按现有描述重画，不多断
	// 一次缓存，补充描述块也随之清空，不会一直攒到条目滑出窗口。
	for i := historyJournalDivergence(previous, next); i < len(next); i++ {
		if _, fresh := rendered[next[i].Key]; fresh || !historyEntryImagePending(next[i]) {
			continue
		}
		next[i].Messages = r.renderPromptHistoryEvent(ctx, event, eventsByKey[next[i].Key], cfg, direct, resolveAt)
	}
	if s != nil {
		s.mu.Lock()
		before, _ := json.Marshal(s.data.History)
		after, _ := json.Marshal(next)
		if !s.invalidated && s.historyRevision == revision && string(before) != string(after) {
			s.data.History = next
			s.saveLocked()
		}
		s.mu.Unlock()
	}
	var stable []llm.Message
	var prevReplyItem MessageEvent
	hasPrevReply := false
	for _, entry := range next {
		item := eventsByKey[entry.Key]
		sourceIDs := historySourceIDs(item)
		if hasPrevReply && len(stable) >= 2 && canCoalesceHistoryReplyEntry(stable[len(stable)-2], stable[len(stable)-1], prevReplyItem, entry.Messages, item) {
			stable[len(stable)-2] = appendHistoryReplyText(stable[len(stable)-2], llm.HistoryReplyText(entry.Messages[0]))
			merged := append(stable[len(stable)-2].HistorySourceIDs, sourceIDs...)
			stable[len(stable)-2].HistorySourceIDs = merged
			stable[len(stable)-1].HistorySourceIDs = merged
			if recent[entry.Key] {
				stable[len(stable)-2].Priority = llm.MessagePriorityRecentHistory
				stable[len(stable)-1].Priority = llm.MessagePriorityRecentHistory
			}
			prevReplyItem = item
			continue
		}
		for _, message := range entry.Messages {
			message.Priority = llm.MessagePriorityHistory
			if recent[entry.Key] {
				message.Priority = llm.MessagePriorityRecentHistory
			}
			message.ContextGroup = groups[entry.Key]
			message.SourceKey = entry.Key
			message.HistorySourceIDs = sourceIDs
			message.HistoryTime = item.Time
			// 和用户行一样用这份历史的原始事件，合并气泡时留首条的时间和消息号。
			if message.Role == llm.RoleAssistant {
				message.HistoryPrefix = historyLinePrefix(item)
				message.HistoryReplyTo = historyReplyTarget(item)
			}
			stable = append(stable, message)
		}
		hasPrevReply = len(stable) >= 2 && isPureHistoryReplyPair(stable[len(stable)-2], stable[len(stable)-1])
		if hasPrevReply {
			prevReplyItem = item
		}
	}
	return stable, r.historyLateImageDescriptions(ctx, next, eventsByKey)
}

// historyJournalDivergence 返回 next 和上一轮 journal 第一次不一样的位置：此前的
// 条目逐字节没变，前缀缓存能用到这里。只是在尾部追加时返回 len(previous)。
func historyJournalDivergence(previous, next []GroupPromptHistoryEntry) int {
	for i := range next {
		if i >= len(previous) || previous[i].Key != next[i].Key || previous[i].SourceHash != next[i].SourceHash {
			return i
		}
	}
	return len(next)
}

// historyLateImageDescriptions 收集仍带「尚无缓存描述」占位的历史条目里、此刻已经
// 补好的媒体描述，并成一个块按 #消息号 标出来源。占位条目自进 journal 起冻结，
// 迟到的描述只能走这里给模型——它比埋在几百行历史中段更显眼，也不动前缀。
func (r *Runtime) historyLateImageDescriptions(ctx context.Context, entries []GroupPromptHistoryEntry, eventsByKey map[string]MessageEvent) string {
	// 引用里的图按原消息的 ID 补。原消息自己那行已有描述或已经补过的，不再补一遍。
	settled := map[string]bool{}
	for _, entry := range entries {
		if id := strings.TrimSpace(eventsByKey[entry.Key].MessageID); id != "" && !historyEntryImagePending(entry) {
			settled[id] = true
		}
	}
	var blocks []string
	add := func(id string, lines []string) {
		if id = strings.TrimSpace(id); id == "" {
			id = "不可用"
		} else if settled[id] {
			return
		}
		var resolved []string
		for _, line := range lines {
			if !strings.Contains(line, historyImageDescriptionPending) && !historyStickerPendingPattern.MatchString(line) {
				resolved = append(resolved, line)
			}
		}
		if len(resolved) > 0 {
			settled[id] = true
			blocks = append(blocks, "#"+id+"\n"+strings.Join(resolved, "\n"))
		}
	}
	for _, entry := range entries {
		if !historyEntryImagePending(entry) {
			continue
		}
		item, ok := eventsByKey[entry.Key]
		if !ok {
			continue
		}
		add(item.MessageID, r.historyPromptImageDescriptions(ctx, item))
		if item.Quoted != nil {
			add(item.Quoted.MessageID, r.historyQuotedMediaDescriptions(ctx, item))
		}
	}
	if len(blocks) == 0 {
		return ""
	}
	return "【历史媒体补充描述】上面历史里当时没描述的图，描述已按 #消息号 补在下面：\n" + strings.Join(blocks, "\n")
}

// isPureHistoryReplyPair 报告这两条消息是不是一对单纯的历史 send 调用加「已发送」结果。
func isPureHistoryReplyPair(assistant, tool llm.Message) bool {
	if assistant.Role != llm.RoleAssistant || len(assistant.ToolCalls) != 1 {
		return false
	}
	if assistant.Content != "" || len(assistant.Parts) > 0 || len(assistant.ResponsesOutput) > 0 || assistant.ReasoningContent != nil || len(assistant.AnthropicThinking) > 0 {
		return false
	}
	call := assistant.ToolCalls[0]
	if !strings.HasPrefix(call.ID, llm.HistoryReplyCallIDPrefix) || call.Name != agent.FinalizeToolName || len(call.Arguments) != 1 {
		return false
	}
	if len(agent.SendMessages(call)) == 0 {
		return false
	}
	return tool.Role == llm.RoleTool && tool.ToolCallID == call.ID && tool.ToolName == agent.FinalizeToolName && !tool.ToolError
}

// canCoalesceHistoryReplyEntry 判断相邻的两段机器人发言是否应当合并为一次带分条标记的
// send 调用。一次 send 拆成多条气泡发出后，历史里如果逐条保留成连续多次「send → 已发送」，
// 模型容易照着模仿成「这一轮只发开场第一句、等下一轮再说后面的」，同时每条气泡都重复一遍
// 工具调用壳子浪费上下文。
//
// 合并只发生在连续纯发言气泡之间：带前置工具调用、带媒体/旁注、以引用标记 <quote id/> 开头开启
// 新回复、主动发言标识变化、或时间间隔超过阈值的条目保持独立。
func canCoalesceHistoryReplyEntry(prevAssistant, prevTool llm.Message, prevItem MessageEvent, nextMessages []llm.Message, nextItem MessageEvent) bool {
	if len(nextMessages) != 2 || !isPureHistoryReplyPair(prevAssistant, prevTool) || !isPureHistoryReplyPair(nextMessages[0], nextMessages[1]) {
		return false
	}
	nextText := strings.TrimSpace(llm.HistoryReplyText(nextMessages[0]))
	if nextText == "" || strings.HasPrefix(nextText, replyMarkerPrefix) {
		return false
	}
	if strings.TrimSpace(prevItem.Initiative) != strings.TrimSpace(nextItem.Initiative) {
		return false
	}
	// 接连回两个人的两句话并成一条，后一句就只剩前一句的消息号和回复对象了。
	if !prevItem.ReplyTarget.same(nextItem.ReplyTarget) {
		return false
	}
	if prevItem.Time > 0 && nextItem.Time > 0 {
		gap := nextItem.Time - prevItem.Time
		if gap < 0 || gap > historyReplyCoalesceMaxGapSeconds {
			return false
		}
	}
	return true
}

// appendHistoryReplyText 返回把 nextText 追加进历史 send 调用 messages 数组后的新消息副本，
// 不改动缓存里原消息持有的 ToolCalls 和 Arguments。
func appendHistoryReplyText(prev llm.Message, nextText string) llm.Message {
	merged := prev
	calls := make([]llm.ToolCall, len(prev.ToolCalls))
	copy(calls, prev.ToolCalls)
	args := make(map[string]any, len(calls[0].Arguments))
	for key, value := range calls[0].Arguments {
		args[key] = value
	}
	parts := agent.SendMessages(calls[0])
	if trimmed := strings.TrimSpace(nextText); trimmed != "" {
		parts = append(parts, trimmed)
	}
	delete(args, "text")
	args["messages"] = parts
	calls[0].Arguments = args
	merged.ToolCalls = calls
	return merged
}

// prioritizePromptHistoryImages 把上下文里要渲染、却还没有描述的图加急排进描述队列，
// 回复不等它们：没写好的条目带着占位渲染，下一轮重画（historyEntryImagePending），
// 不会一直停在占位上。
//
// 以前这里最多等 replyImageDescriptionWait（45 秒）。起因是 11-20 线上 Diana 18:48:43
// 发出改图，群友 18:49:21 问「文字是什么」，那张图的历史条目只有「尚无缓存描述」。
// 可等的代价落在每一轮上：12-09～12-10 生产 QQ 带图的回复调模型前中位多等 21 秒，
// 等的多是没人在问的图（表情包、几条之前的截图）。用户真在问的那张图走引用和指代
// 解析，按当前图处理（原图或当场描述），不靠这里兜底；模型要看历史里的图还有
// chat_history。
//
// 图片描述选「按需」、对话模型又能看图时，普通图片不排队，占位一直留着，见
// contextImagesStayUndescribed。
func (r *Runtime) prioritizePromptHistoryImages(ctx context.Context, event MessageEvent, cfg BotConfig, history []MessageEvent, rendered map[string]GroupPromptHistoryEntry) {
	plainSkipped := r.contextImagesStayUndescribed(ctx, cfg)
	queued := 0
	for _, item := range history {
		if historicalStillImageCount(item) == 0 || (item.MessageID != "" && item.MessageID == event.MessageID) {
			continue
		}
		if entry, ok := rendered[messageHistoryDedupeKey(item)]; ok && !historyEntryImagePending(entry) {
			continue
		}
		if r.historyImageDescriptionsGivenUp(item) {
			// 自动路径已经放弃的图（下不下来、识图一直失败）不每轮再催一遍。
			continue
		}
		if plainSkipped {
			item = withoutPlainImages(item)
		}
		queued += len(r.enqueueHistoryImageDescriptionsWithPolicy(item, true, true))
		if queued >= replyImageDescriptionMaxImages {
			return
		}
	}
}

// historyEntryImagePending 报告这条渲染好的历史里还有图没描述。
func historyEntryImagePending(entry GroupPromptHistoryEntry) bool {
	for _, message := range entry.Messages {
		if strings.Contains(message.Content, "摘要="+historyImageDescriptionPending) || strings.Contains(message.Content, ">"+historyImageDescriptionPending+"</image>") || historyStickerPendingPattern.MatchString(message.Content) {
			return true
		}
	}
	return false
}

// historyReplyMessages 把机器人自己发过的一句话写成 send 调用加「已发送」，不写成
// assistant 纯文本，原因见 llm.HistoryReplyCallIDPrefix。调用 ID 由这条历史的去重键
// 算出，逐轮不变，前缀缓存照常命中。
//
// 这条发言发出前执行成功的工具调用排在它前面，结果是占位（见 replyHistoryToolMessages）。
func historyReplyMessages(item MessageEvent, text string) []llm.Message {
	text = cleanStickerHistory(upgradeLegacyChatMarkers(text))
	key := messageHistoryDedupeKey(item)
	if key == "" {
		key = strconv.FormatInt(item.Time, 10) + "|" + text
	}
	id := promptCacheHash(key)
	return append(replyHistoryToolMessages(id, item.ToolCalls), agent.HistoryReplyMessages(id, text)...)
}

func (r *Runtime) renderPromptHistoryEvent(ctx context.Context, current, item MessageEvent, cfg BotConfig, direct bool, resolvers ...AtMentionNameResolver) []llm.Message {
	if strings.TrimSpace(item.botReply) != "" {
		return historyReplyMessages(item, item.botReply)
	}
	if isPokeHistoryEvent(item) {
		text := pokeHistoryPromptText(item, cfg.BotAccount, current.SelfID, item.SelfID)
		return []llm.Message{{Role: llm.RoleUser, Content: text, Priority: llm.MessagePriorityHistory}}
	}
	if isReactionHistoryEvent(item) {
		return []llm.Message{{Role: llm.RoleUser, Content: reactionHistoryPromptText(item), Priority: llm.MessagePriorityHistory}}
	}
	if isCallHistoryEvent(item) {
		return []llm.Message{{Role: llm.RoleUser, Content: callHistoryPromptText(item), Priority: llm.MessagePriorityHistory}}
	}
	if isQQFeedbackHistoryEvent(item) {
		return []llm.Message{{Role: llm.RoleUser, Content: qqFeedbackHistoryPromptText(item), Priority: llm.MessagePriorityHistory}}
	}
	if isSubscriptionPushEvent(item) {
		// 订阅推送不当 assistant 发言给模型看，否则模型会照着卡片格式自己拼一张。
		if text := subscriptionPushHistoryPromptText(item); text != "" {
			return []llm.Message{{Role: llm.RoleUser, Content: text, Priority: llm.MessagePriorityHistory}}
		}
		return nil
	}
	var result []llm.Message
	mediaOnly := false
	if assistantHistoryEvent(item, firstNonEmpty(strings.TrimSpace(cfg.BotAccount), strings.TrimSpace(current.SelfID))) {
		if text := strings.TrimSpace(assistantHistoryPlainText(item)); text != "" {
			result = append(result, historyReplyMessages(item, text)...)
			if note, ok := replyToolTraceNote(item.ToolCalls); ok {
				result = append(result, note)
			}
			// 正文已经是上面那条回复，媒体行只列媒体。12-14 生产里一条带视频的回复
			// 连同七十行文案在上下文里出现了两遍。
			mediaOnly = true
		}
		if !direct || historicalMediaCount(item) == 0 {
			return result
		}
	}
	if eventHasUnnamedAt(item) {
		var resolveAt AtMentionNameResolver
		if len(resolvers) > 0 {
			resolveAt = resolvers[0]
		} else {
			resolveAt = r.atMentionNameResolver(ctx, current)
		}
		item = applyAtMentionNames(item, resolveAt)
	}
	text := historyPromptTextAt(item, current.Time, cfg)
	if direct && historicalMediaCount(item) > 0 {
		text = historyMediaPromptTextWithQuote(item, r.historyPromptImageDescriptions(ctx, item), r.historyQuotedMediaDescriptions(ctx, item), !mediaOnly, cfg)
	}
	if strings.TrimSpace(text) != "" {
		result = append(result, llm.Message{Role: llm.RoleUser, Content: text, Priority: llm.MessagePriorityHistory})
	}
	return result
}
