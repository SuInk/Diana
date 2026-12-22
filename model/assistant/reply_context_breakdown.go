// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"encoding/json"
	"hash/fnv"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/SuInk/diana/model/agent"
	"github.com/SuInk/diana/model/llm"
)

// 机器人设置「高级」里「每轮带什么」卡片的柱形图：每个会话上一轮主回复第一步实际送到供应商的请求
// （replyRequestRecorder 在装饰链最里层记下，隐私代理改写过、带工具定义），按块算
// token，各会话平均成一次。只存每块的 token 数和每条消息的指纹，不存正文。

// ReplyContextSegment 是请求里的一块。Kind 只分三类，前端按它上色：
//   - prefix：工具定义、开头的 system 消息和常驻资料；
//   - history：群消息行和机器人的历史发言；
//   - changing：其余每轮或按人变化的段（尾部的状态段、记忆、当前消息……）。
//
// NewTokens 是这块里这一轮新发的部分：从请求开头起和同一会话上一轮请求逐条相同的
// 消息（工具定义也相同时）不算。供应商的前缀缓存最多只命中沿用的那部分。
type ReplyContextSegment struct {
	Name      string `json:"name"`
	Kind      string `json:"kind"`
	Tokens    int64  `json:"tokens"`
	NewTokens int64  `json:"new_tokens"`
}

// ReplyContextBreakdown 是这台机器人各会话平均下来的一次主回复请求。
type ReplyContextBreakdown struct {
	// Sessions 是平均了几个会话。RebuiltSessions 是其中上一轮开头就变了、整份重发的
	// 会话（改配置、重启、换 Runner、会话第一轮）：它们的整份请求都算新发，摊进平均会
	// 让头部看起来每轮都在变，所以 NewTokens 只在其余续接的会话上平均；全是重发时才
	// 按全部会话算。
	Sessions        int `json:"sessions"`
	RebuiltSessions int `json:"rebuilt_sessions,omitempty"`
	// SavedAt 是最新一份请求记下的时间。
	SavedAt time.Time `json:"saved_at,omitzero"`
	// TotalTokens 是各块估算之和。InputTokens 和 CachedTokens 是供应商报回的输入用量
	// 和其中命中缓存的部分，0 表示没报。
	TotalTokens  int64                 `json:"total_tokens"`
	NewTokens    int64                 `json:"new_tokens"`
	InputTokens  int64                 `json:"input_tokens,omitempty"`
	CachedTokens int64                 `json:"cached_tokens,omitempty"`
	Segments     []ReplyContextSegment `json:"segments"`
	// ContextWindow 是单次请求上下文上限生效后的窗口，各会话里取最小的。
	ContextWindow int64 `json:"context_window"`
}

const (
	replyContextToolsName   = "工具定义"
	replyContextHistoryName = "聊天历史"
	replyContextCurrentName = "当前消息"
	replyContextMediaName   = "随附媒体"
	// replyContextMaxAge 之前的记录不进图：设置页看的是最近的样子。
	replyContextMaxAge = 24 * time.Hour
)

var replyContextBlockTitle = regexp.MustCompile(`^【([^】]+)】`)

// replyContextBlockTag 认 XML 标签开头的块（<entity_index>、<memory_cues> 这类）。
var replyContextBlockTag = regexp.MustCompile(`^<([a-z][a-z0-9_]*)[\s>/]`)

// replyContextPastCurrentLine 认往轮的当前消息：只追加上下文里它们原样留在前缀中，
// 行首是带年份、时区和星期的「[2026-12-06 18:30:03（UTC+08:00） 星期日 #m_…]」
// （chatGatewayCurrentMessageText），historyLinePattern 只认短日期，认不出来，以前
// 都落进「其他段落」。只在图里归类，不动续接去重用的 historyLinePattern。
var replyContextPastCurrentLine = regexp.MustCompile(`^\[\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2}`)

// replyContextTailName 是头部之后没有【】标题的 system 消息：主聊天尾部的提醒和贴纸
// 目录、搜索后插的调研进度这类运行时提示。
const replyContextTailName = "尾部与运行时提示"

// replyContextNormalizedTitle 归整块标题：24 字以内保持原文，超过 24 字的说明型标题
// （如【较早上下文压缩摘要，仅用于理解背景……】这类）取括号或逗号前的主标题，
// 避免因为括号附注较长而整体落入不透明的「其他段落」。
func replyContextNormalizedTitle(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if utf8.RuneCountInString(raw) <= 24 {
		return "【" + raw + "】"
	}
	if cut := strings.IndexAny(raw, "（(,，"); cut > 0 {
		if head := strings.TrimSpace(raw[:cut]); head != "" && utf8.RuneCountInString(head) <= 24 {
			return "【" + head + "】"
		}
	}
	runes := []rune(raw)
	return "【" + string(runes[:24]) + "】"
}

// replyContextBlock 把请求里的一条消息归到一个块。headEnd 是开头连续 system 消息的条数。
func replyContextBlock(index, last int, message llm.Message, headEnd int) (name, kind string) {
	content := llmMessageAllText(message)
	switch {
	case index < headEnd:
		if strings.Contains(content, "内置 Agent") || strings.HasPrefix(content, "Runner ") || (headEnd >= 2 && index > 0) {
			return "Runner 系统提示", "prefix"
		}
		return "头部（人设、规则）", "prefix"
	case message.Role == llm.RoleUser && message.Priority == llm.MessagePriorityMemory && strings.HasPrefix(content, "# "+replyStableTitle+"\n"):
		return replyStableTitle, "prefix"
	case index == last && message.Role == llm.RoleUser:
		return replyContextCurrentName, "changing"
	case isHistoryLine(content), replyContextPastCurrentLine.MatchString(content), llm.IsHistoryReplyMessage(message), llm.IsHistoryToolMessage(message), message.Priority == llm.MessagePriorityHistory:
		return replyContextHistoryName, "history"
	// 记下的是本轮第一步请求，里面没有工具调用的助手消息都是往轮发出去的回复。
	case message.Role == llm.RoleAssistant && len(message.ToolCalls) == 0 && strings.TrimSpace(content) != "":
		return replyContextHistoryName, "history"
	case strings.Contains(content, agent.RuntimeClockMarker), strings.HasPrefix(content, "当前时间："):
		return "当前运行时钟", "changing"
	}
	if match := replyContextBlockTitle.FindStringSubmatch(content); match != nil {
		return replyContextNormalizedTitle(match[1]), "changing"
	}
	// 尾部 system 那一条由好几段拼成，开头碰巧是哪个标签不代表整条，仍归「尾部与运行时提示」。
	if match := replyContextBlockTag.FindStringSubmatch(content); match != nil && message.Role != llm.RoleSystem {
		return "<" + match[1] + ">", "changing"
	}
	if message.Role == llm.RoleSystem {
		return replyContextTailName, "changing"
	}
	if message.Role == llm.RoleAssistant || message.Role == llm.RoleTool {
		return "工具调用与结果", "changing"
	}
	return "其他段落", "changing"
}

// replyContextTurn 按编排记录的行号切分脱敏后的正文。标题缺失或位置变化时整条统计，
// 不从用户原话里猜边界。图片等附加分段单列，消息本身的固定开销和取整差额留在最后一段。
func replyContextTurn(message llm.Message, tokens int64, fresh bool, add func(string, string, int64, bool)) bool {
	sections := message.TextSections
	if len(sections) == 0 {
		return false
	}
	text := message.Content
	var media int64
	if len(message.Parts) > 0 {
		if message.Parts[0].Type != llm.ContentPartText {
			return false
		}
		text = message.Parts[0].Text
		if len(sections) == 1 {
			// 聊天记录中间会插图，后面几段文字仍算聊天记录。
			message.Parts = slices.DeleteFunc(slices.Clone(message.Parts), func(part llm.ContentPart) bool { return part.Type != llm.ContentPartText })
		} else {
			message.Parts = message.Parts[:1]
		}
		media = tokens - llm.EstimateMessageTokens(message)
		tokens -= media
	}
	starts := make([]int, 0, len(sections))
	line, offset := 0, 0
	for _, section := range sections {
		for line < section.Line {
			end := strings.IndexByte(text[offset:], '\n')
			if end < 0 {
				return false
			}
			offset += end + 1
			line++
		}
		if !strings.HasPrefix(text[offset:], "# "+section.Title+"\n") {
			return false
		}
		starts = append(starts, offset)
	}
	for i, section := range sections {
		kind := "changing"
		if section.Title == replyRecentTitle {
			kind = "history"
		}
		part := tokens
		if i+1 < len(starts) {
			part = llm.EstimateTextTokens(text[starts[i]:starts[i+1]])
		}
		add(section.Title, kind, part, fresh)
		tokens -= part
	}
	add(replyContextMediaName, "changing", media, fresh)
	return true
}

// replyContextSegments 按请求顺序分块：同名同类的块并到第一次出现的位置。reused 是从头
// 起和上一轮相同的消息条数，sameTools 说明工具定义是否沿用。
func replyContextSegments(messages []llm.Message, tools []llm.ToolDefinition, reused int, sameTools bool) []ReplyContextSegment {
	headEnd := leadingSystemMessages(messages)
	var segments []ReplyContextSegment
	at := map[string]int{}
	add := func(name, kind string, tokens int64, fresh bool) {
		if tokens <= 0 {
			return
		}
		key := kind + "\x00" + name
		index, ok := at[key]
		if !ok {
			index = len(segments)
			at[key] = index
			segments = append(segments, ReplyContextSegment{Name: name, Kind: kind})
		}
		segments[index].Tokens += tokens
		if fresh {
			segments[index].NewTokens += tokens
		}
	}
	add(replyContextToolsName, "prefix", llm.EstimateToolDefinitionsTokens(tools), !sameTools)
	for index, message := range messages {
		tokens, fresh := llm.EstimateMessageTokens(message), !sameTools || index >= reused
		if replyContextTurn(message, tokens, fresh, add) {
			continue
		}
		name, kind := replyContextBlock(index, len(messages)-1, message, headEnd)
		add(name, kind, tokens, fresh)
	}
	return segments
}

func leadingSystemMessages(messages []llm.Message) int {
	for index, message := range messages {
		if message.Role != llm.RoleSystem {
			return index
		}
	}
	return len(messages)
}

// replyContextRecord 是一个会话上一轮请求的构成。fingerprints 是每条消息的指纹，
// 下一轮拿来算沿用了多少；tools 是工具定义的指纹。
type replyContextRecord struct {
	savedAt  time.Time
	provider string
	model    string
	segments []ReplyContextSegment
	// rebuilt 说明这一轮开头就和上一轮不同（会话第一轮、头部或 Runner 提示变了、工具
	// 定义变了），整份请求都是新发的。
	rebuilt      bool
	fingerprints []uint64
	tools        uint64
	inputTokens  int64
	cachedTokens int64
	window       int64
}

// replyContextStore 按「配置档 \x00 会话」存每个会话最近一轮的构成，只在内存里。
type replyContextStore struct {
	mu      sync.Mutex
	records map[string]replyContextRecord
}

func replyContextFingerprint(message llm.Message) uint64 {
	hash := fnv.New64a()
	hash.Write([]byte(message.Role))
	hash.Write([]byte{0})
	hash.Write([]byte(llmMessageAllText(message)))
	hash.Write([]byte{0})
	hash.Write([]byte(message.ToolCallID))
	for _, call := range message.ToolCalls {
		hash.Write([]byte{0})
		hash.Write([]byte(call.ID))
		hash.Write([]byte(call.Name))
	}
	return hash.Sum64()
}

func replyContextToolsFingerprint(tools []llm.ToolDefinition) uint64 {
	raw, _ := json.Marshal(tools)
	hash := fnv.New64a()
	hash.Write(raw)
	return hash.Sum64()
}

// note 记下一个会话这一轮实际发出的请求。
func (s *replyContextStore) note(key string, request llm.GenerateRequest, usage llm.Usage, window int64, now time.Time) {
	s.noteWithModel(key, request, usage, "", "", window, now)
}

func (s *replyContextStore) noteWithModel(key string, request llm.GenerateRequest, usage llm.Usage, provider, model string, window int64, now time.Time) {
	fingerprints := make([]uint64, len(request.Messages))
	for index, message := range request.Messages {
		fingerprints[index] = replyContextFingerprint(message)
	}
	tools := replyContextToolsFingerprint(request.Tools)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.records == nil {
		s.records = map[string]replyContextRecord{}
	}
	previous, ok := s.records[key]
	reused := 0
	if ok {
		for reused < len(previous.fingerprints) && reused < len(fingerprints) && previous.fingerprints[reused] == fingerprints[reused] {
			reused++
		}
	}
	s.records[key] = replyContextRecord{
		savedAt:      now,
		provider:     strings.TrimSpace(provider),
		model:        strings.TrimSpace(model),
		segments:     replyContextSegments(request.Messages, request.Tools, reused, ok && previous.tools == tools),
		rebuilt:      !ok || previous.tools != tools || reused < leadingSystemMessages(request.Messages),
		fingerprints: fingerprints,
		tools:        tools,
		inputTokens:  usage.InputTokens,
		cachedTokens: usage.CachedInputTokens,
		window:       window,
	}
	for other, record := range s.records {
		if now.Sub(record.savedAt) > replyContextMaxAge {
			delete(s.records, other)
		}
	}
}

// sessionRecord 返回某个会话最近 24 小时内的上一轮主回复请求记录，供 /status 等即时观测复用。
func (s *replyContextStore) sessionRecord(key string, now time.Time) (replyContextRecord, bool) {
	if s == nil || strings.TrimSpace(key) == "" {
		return replyContextRecord{}, false
	}
	s.mu.Lock()
	record, ok := s.records[key]
	s.mu.Unlock()
	if !ok || now.Sub(record.savedAt) > replyContextMaxAge {
		return replyContextRecord{}, false
	}
	return record, true
}

// overview 把一台机器人最近 24 小时各会话的记录平均成一次：每块取平均，块按第一次
// 出现的先后排（头部各会话都一样，排在最前面）。
func (s *replyContextStore) overview(profileID string, now time.Time) (ReplyContextBreakdown, bool) {
	prefix := strings.TrimSpace(profileID) + "\x00"
	s.mu.Lock()
	keys := make([]string, 0, len(s.records))
	for key, record := range s.records {
		if strings.HasPrefix(key, prefix) && now.Sub(record.savedAt) <= replyContextMaxAge {
			keys = append(keys, key)
		}
	}
	// 最近的会话排前面，块的先后跟着它。
	sort.Slice(keys, func(a, b int) bool {
		left, right := s.records[keys[a]].savedAt, s.records[keys[b]].savedAt
		if !left.Equal(right) {
			return left.After(right)
		}
		return keys[a] < keys[b]
	})
	records := make([]replyContextRecord, 0, len(keys))
	for _, key := range keys {
		records = append(records, s.records[key])
	}
	s.mu.Unlock()
	if len(records) == 0 {
		return ReplyContextBreakdown{}, false
	}
	var overview ReplyContextBreakdown
	at := map[string]int{}
	// continuedNew 是续接会话各块新发之和，allNew 是全部会话的；见 RebuiltSessions。
	var continuedNew, allNew []int64
	for _, record := range records {
		overview.Sessions++
		if record.rebuilt {
			overview.RebuiltSessions++
		}
		overview.InputTokens += record.inputTokens
		overview.CachedTokens += record.cachedTokens
		if record.savedAt.After(overview.SavedAt) {
			overview.SavedAt = record.savedAt
		}
		if record.window > 0 && (overview.ContextWindow == 0 || record.window < overview.ContextWindow) {
			overview.ContextWindow = record.window
		}
		for _, segment := range record.segments {
			key := segment.Kind + "\x00" + segment.Name
			index, ok := at[key]
			if !ok {
				index = len(overview.Segments)
				at[key] = index
				overview.Segments = append(overview.Segments, ReplyContextSegment{Name: segment.Name, Kind: segment.Kind})
				continuedNew, allNew = append(continuedNew, 0), append(allNew, 0)
			}
			overview.Segments[index].Tokens += segment.Tokens
			allNew[index] += segment.NewTokens
			if !record.rebuilt {
				continuedNew[index] += segment.NewTokens
			}
		}
	}
	sessions := int64(overview.Sessions)
	freshSum, freshSessions := continuedNew, sessions-int64(overview.RebuiltSessions)
	if freshSessions == 0 {
		freshSum, freshSessions = allNew, sessions
	}
	overview.InputTokens /= sessions
	overview.CachedTokens /= sessions
	// 逐块丢弃余数会让同一条消息拆得越细，平均总量越小。累计后再取差值，
	// 保证各块之和等于整份请求的平均数。新发量单独按续接会话数算。
	var total, fresh int64
	for index := range overview.Segments {
		total += overview.Segments[index].Tokens
		fresh += freshSum[index]
		overview.Segments[index].Tokens = total/sessions - overview.TotalTokens
		overview.Segments[index].NewTokens = fresh/freshSessions - overview.NewTokens
		overview.TotalTokens = total / sessions
		overview.NewTokens = fresh / freshSessions
	}
	// 最新会话可能没有常驻资料、记忆或提示。只调整这些块的相对顺序，保留其他块的位置。
	var slots []int
	var turn []ReplyContextSegment
	for _, key := range []string{
		"prefix\x00" + replyStableTitle, "history\x00" + replyRecentTitle, "changing\x00" + replyBackgroundTitle,
		"changing\x00" + replyHintsTitle, "changing\x00" + replyLastTitle, "changing\x00" + replyContextMediaName,
	} {
		if index, ok := at[key]; ok {
			slots = append(slots, index)
			turn = append(turn, overview.Segments[index])
		}
	}
	sort.Ints(slots)
	for i, slot := range slots {
		overview.Segments[slot] = turn[i]
	}
	return overview, true
}

// ReplyContextOverview 是设置页柱形图的数据：这台机器人最近 24 小时各会话上一轮主回复
// 第一步请求的平均构成。没有记录时 ok 为 false。
func (r *Runtime) ReplyContextOverview(profileID string) (ReplyContextBreakdown, bool) {
	return r.replyContexts.overview(profileID, time.Now())
}

// replyRequestRecorder 记下主回复这一轮第一个送到供应商面前的请求和它的用量。它挂在
// provider 装饰链里紧挨着真正供应商的那一层（隐私代理、标记、预算这些改写请求的层都
// 在它外面），记下的就是模型实际收到的那份。
type replyRequestRecorder struct {
	mu       sync.Mutex
	request  llm.GenerateRequest
	usage    llm.Usage
	provider string
	model    string
	done     bool
}

type replyRequestRecorderKey struct{}

func withReplyRequestRecorder(ctx context.Context) (context.Context, *replyRequestRecorder) {
	recorder := &replyRequestRecorder{}
	return context.WithValue(ctx, replyRequestRecorderKey{}, recorder), recorder
}

// first 返回记下的请求、用量与实际模型信息；还没有成功的请求时 ok 为 false。
func (r *replyRequestRecorder) first() (llm.GenerateRequest, llm.Usage, string, string, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.request, r.usage, r.provider, r.model, r.done
}

func withReplyRequestRecordRun(ctx context.Context, run llmProviderRunFunc) llmProviderRunFunc {
	if _, ok := ctx.Value(replyRequestRecorderKey{}).(*replyRequestRecorder); !ok {
		return run
	}
	return func(provider LLMProvider) (string, error) {
		return run(&replyRequestRecordProvider{provider: provider})
	}
}

type replyRequestRecordProvider struct {
	provider LLMProvider
}

func (p *replyRequestRecordProvider) Generate(ctx context.Context, req llm.GenerateRequest) (*llm.GenerateResponse, error) {
	response, err := p.provider.Generate(ctx, req)
	recorder, _ := ctx.Value(replyRequestRecorderKey{}).(*replyRequestRecorder)
	if err == nil && response != nil && recorder != nil && !llm.HiddenOutput(ctx) {
		recorder.mu.Lock()
		if !recorder.done {
			recorder.request = req
			recorder.usage = response.Usage
			recorder.provider = strings.TrimSpace(string(response.Provider))
			recorder.model = strings.TrimSpace(response.Model)
			recorder.done = true
		}
		recorder.mu.Unlock()
	}
	return response, err
}

// recordReplyContext 把这一轮记下的请求存进柱形图的记录。
func (r *Runtime) recordReplyContext(event MessageEvent, cfg BotConfig, recorder *replyRequestRecorder) {
	request, usage, provider, model, ok := recorder.first()
	if !ok {
		return
	}
	r.replyContexts.noteWithModel(replySessionKey(event), request, usage, provider, model, r.promptContextWindowTokens(event, cfg), time.Now())
}
