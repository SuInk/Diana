// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"sync"

	"github.com/SuInk/diana/model/applog"
	"github.com/SuInk/diana/model/llm"
)

// 供应商的前缀缓存只认逐字节相同的前缀：从第一个不一样的字节起，后面全部要重算。
// 命中率掉下来时，`cached_input_tokens` 只告诉你「没命中」，不告诉你「哪里开始不一样」——
// 而能改的恰恰是后者。这个探针在每次请求前把 payload 拆成 system / tools / 逐条消息，
// 各算一个哈希，和同一会话同一用途的上一次请求逐段比对，定位到首个分叉的段、消息下标
// 和字节偏移。
//
// 指纹观测只读 payload；同一包装器另行补充稳定的匿名路由键，供兼容网关保持会话亲和。
// 顺利追加（上一次是这一次的严格前缀）时什么都不记——那是期望状态，用量日志里的
// cached_input_tokens 已经能说明问题；只有前缀真的断了才留一条 debug 记录。

const (
	// promptCacheProbeMaxTracked 限制同时跟踪的会话数。每条记录只有若干哈希字符串，
	// 但群数量没有上限，必须有个天花板；超出时整体清空而不是逐个淘汰——探针是诊断
	// 工具，丢掉几次比对只是少一条日志，不值得为它维护一个 LRU。
	promptCacheProbeMaxTracked = 512
	// promptCacheProbeMaxHashedMessages 限制逐条哈希的消息数。超长历史下逐条哈希会
	// 变成每次请求的固定开销，而分叉点几乎总在靠前的位置——真正要盯的是稳定前缀。
	promptCacheProbeMaxHashedMessages = 200
)

// promptCachePayloadObservation 是一次请求的分段指纹。
type promptCachePayloadObservation struct {
	SystemHash string
	ToolsHash  string
	// MessageHashes 只覆盖非 system 消息，顺序与请求一致。
	MessageHashes []string
	// SegmentBytes 与 MessageHashes 等长，记录每段的字节数，用于估算可复用前缀规模。
	SegmentBytes []int
	SystemBytes  int
	ToolsBytes   int
	// SegmentTokens 与 MessageHashes 等长，是 llm.EstimateMessageTokens 的估算值；
	// MessagesTokens 覆盖全部非 system 消息（含超出逐条哈希上限的部分），两者相减
	// 得到分叉点之后的尾部规模，Gemini 的隐式缓存只看这个数（见 geminiImplicitCacheTailTokens）。
	SegmentTokens  []int64
	MessagesTokens int64
	// StableBoundary 是「本轮期望能复用到哪」的下标，取调用方标出的缓存断点
	//（markStablePromptPrefix 打在历史末尾）。它之后的消息本来就每轮都变：
	// 发言者尾部、实时时钟、当前消息。-1 表示非 system 消息里没标断点。
	// SystemBreakpoint 表示断点标在开头连续的 system 段上（即整条静态前缀只有 system + tools，
	// 第 0 条非 system 消息本就每轮动态变化）。
	// 这个「期望」只对最长公共前缀型缓存成立；Gemini 另看尾部规模，见 GeminiTailOverflow。
	StableBoundary   int
	SystemBreakpoint bool
	// 明文快照只活在内存里，用来算字节偏移；不落库、不进日志。
	systemText  string
	toolsText   string
	messageText []string
}

// promptCacheDivergence 描述两次请求之间第一个不同的位置。
type promptCacheDivergence struct {
	// Segment 是 system / tools / messages 之一；为空表示上一次是这一次的严格前缀。
	Segment string
	// MessageIndex 只在 Segment == "messages" 时有意义。
	MessageIndex int
	// ByteOffset 是该段内首个不同的字节位置，-1 表示一段整体缺失或新增。
	ByteOffset int
	// ReusablePrefixBytes 是分叉之前仍然逐字节相同的部分，用来衡量「还剩多少能复用」。
	ReusablePrefixBytes int
	// PreviousTotalBytes 是上一次请求的分段总字节，配合上一项看损失比例。
	PreviousTotalBytes int
	// ToolsHash 标出这条记录属于哪一套工具集，方便按主人/成员分别看命中率。
	ToolsHash string
	// PreviousTailTokens 是上一次请求在分叉点之后的估算 token 数，只在 Segment ==
	// "messages" 时有意义。
	PreviousTailTokens int64
}

// geminiImplicitCacheTailTokens 是 Gemini 隐式缓存能容忍的「上一次请求分叉后尾部」上限。
//
// Gemini 不是最长公共前缀缓存：#1140 的直连实验显示，可命中的位置只有
// systemInstruction + tools 之后和「上一次请求总长 − g」处，g 实测约 1.7K～2.0K token
// 且随请求大小变化。上一次请求在分叉点之后的部分超过 g，这一次就只能命中静态前缀，
// 历史整段按全价重算——哪怕分叉正好落在缓存断点之后，探针按最长公共前缀判成「正常」。
// 取 1.5K 给 g 的波动和本地估算误差留余量。
const geminiImplicitCacheTailTokens = 1500

// usesGeminiImplicitCache 判断这次响应是否落在 Gemini 的隐式缓存语义上：原生 Gemini
// 适配层，或经 OpenAI 兼容网关转发的 gemini 模型（#1140 在两条路径上观察到同样现象）。
func usesGeminiImplicitCache(response *llm.GenerateResponse) bool {
	if response == nil {
		return false
	}
	return response.Provider == llm.ProviderGemini ||
		strings.Contains(strings.ToLower(response.Model), "gemini")
}

// GeminiTailOverflow 表示分叉虽然落在缓存断点之后，但上一次请求的尾部已经大到
// Gemini 隐式缓存够不着历史。
func (d promptCacheDivergence) GeminiTailOverflow() bool {
	return d.Segment == "messages" && d.PreviousTailTokens > geminiImplicitCacheTailTokens
}

// Clean 表示上一次请求是这一次的严格前缀，前缀缓存理论上可以完整复用。
func (d promptCacheDivergence) Clean() bool { return d.Segment == "" }

// Expected 表示分叉发生在本来就该每轮变化的尾部（发言者身份、实时时钟、当前消息），
// 稳定前缀完好。这种情况不记日志——真机上它每条消息都会出现一次，记了就是噪声，
// 反而把真正的前缀断裂淹掉。
func (d promptCacheDivergence) Expected(previous promptCachePayloadObservation) bool {
	if d.Clean() {
		return true
	}
	if d.Segment != "messages" {
		return false
	}
	if previous.StableBoundary < 0 {
		return previous.SystemBreakpoint
	}
	return d.MessageIndex > previous.StableBoundary
}

func promptCacheHash(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:8])
}

// promptCacheCanonicalMessage 把一条消息压成确定性文本。只取真正会进 payload 的字段：
// Priority、ContextGroup 这些是本地编排元数据，不发给供应商，跟着它们变会误报分叉。
func promptCacheCanonicalMessage(message llm.Message) string {
	var builder strings.Builder
	builder.WriteString(string(message.Role))
	builder.WriteString("\x1f")
	builder.WriteString(message.Content)
	for _, part := range message.Parts {
		builder.WriteString("\x1f")
		if encoded, err := json.Marshal(part); err == nil {
			builder.Write(encoded)
		}
	}
	for _, call := range message.ToolCalls {
		builder.WriteString("\x1f")
		if encoded, err := json.Marshal(call); err == nil {
			builder.Write(encoded)
		}
	}
	if message.ToolCallID != "" || message.ToolName != "" {
		builder.WriteString("\x1f")
		builder.WriteString(message.ToolName)
		builder.WriteString("\x1e")
		builder.WriteString(message.ToolCallID)
	}
	return builder.String()
}

func promptCacheCanonicalTools(tools []llm.ToolDefinition) string {
	if len(tools) == 0 {
		return ""
	}
	// 工具顺序本身就是缓存可见的一部分，这里不排序：顺序变了就该报分叉。
	encoded, err := json.Marshal(tools)
	if err != nil {
		return ""
	}
	return string(encoded)
}

// observePromptCachePayload 计算一次请求的分段指纹。
//
// 只有开头连续的 system 消息算作 "system" 段——和适配层 splitSystemPrompt 的切法
// 一致。靠后的 system 消息（发言者尾部、实时时钟）按原位置进消息序列：它们本来就
// 每轮都变，混进 system 段会让探针每条消息都报「system 分叉、可复用前缀 0 字节」，
// 而真实命中率有九成。这个误报是拿真机跑一轮 QQ 群聊才发现的。
func observePromptCachePayload(req llm.GenerateRequest) promptCachePayloadObservation {
	var systemBuilder strings.Builder
	observation := promptCachePayloadObservation{StableBoundary: -1}
	leadingSystem := true
	for _, message := range req.Messages {
		if message.Role == llm.RoleSystem && !message.TrailingSystem && leadingSystem {
			if message.CacheBreakpoint {
				observation.SystemBreakpoint = true
			}
			if systemBuilder.Len() > 0 {
				systemBuilder.WriteString("\x1d")
			}
			systemBuilder.WriteString(promptCacheCanonicalMessage(message))
			continue
		}
		leadingSystem = false
		tokens := llm.EstimateMessageTokens(message)
		observation.MessagesTokens += tokens
		if len(observation.MessageHashes) >= promptCacheProbeMaxHashedMessages {
			continue
		}
		text := promptCacheCanonicalMessage(message)
		if message.CacheBreakpoint && observation.StableBoundary < 0 {
			observation.StableBoundary = len(observation.MessageHashes)
		}
		observation.MessageHashes = append(observation.MessageHashes, promptCacheHash(text))
		observation.SegmentBytes = append(observation.SegmentBytes, len(text))
		observation.SegmentTokens = append(observation.SegmentTokens, tokens)
		observation.messageText = append(observation.messageText, text)
	}
	observation.systemText = systemBuilder.String()
	observation.toolsText = promptCacheCanonicalTools(req.Tools)
	observation.SystemHash = promptCacheHash(observation.systemText)
	observation.ToolsHash = promptCacheHash(observation.toolsText)
	observation.SystemBytes = len(observation.systemText)
	observation.ToolsBytes = len(observation.toolsText)
	return observation
}

// firstByteDifference 返回两段文本首个不同的字节位置；完全相同返回 -1。
func firstByteDifference(left, right string) int {
	limit := len(left)
	if len(right) < limit {
		limit = len(right)
	}
	for index := 0; index < limit; index++ {
		if left[index] != right[index] {
			return index
		}
	}
	if len(left) == len(right) {
		return -1
	}
	return limit
}

// comparePromptCachePayload 找出上一次与这一次之间第一个分叉的位置。
//
// 判定顺序刻意和供应商匹配前缀的顺序一致：system 在最前，其次是工具声明，最后才是
// 逐条消息。前面的段一旦不同，后面比对就没有意义——那部分本来就已经失效了。
func comparePromptCachePayload(previous, current promptCachePayloadObservation) promptCacheDivergence {
	divergence := promptCacheDivergence{
		MessageIndex:       -1,
		ByteOffset:         -1,
		PreviousTotalBytes: previous.totalBytes(),
		ToolsHash:          current.ToolsHash,
	}
	if previous.SystemHash != current.SystemHash {
		divergence.Segment = "system"
		divergence.ByteOffset = firstByteDifference(previous.systemText, current.systemText)
		return divergence
	}
	divergence.ReusablePrefixBytes = previous.SystemBytes
	if previous.ToolsHash != current.ToolsHash {
		divergence.Segment = "tools"
		divergence.ByteOffset = firstByteDifference(previous.toolsText, current.toolsText)
		return divergence
	}
	divergence.ReusablePrefixBytes += previous.ToolsBytes
	for index := range previous.MessageHashes {
		if index >= len(current.MessageHashes) {
			// 这一次比上一次短：历史被裁剪或压缩过，上一次的前缀不再完整存在。
			divergence.Segment = "messages"
			divergence.MessageIndex = index
			divergence.PreviousTailTokens = previous.messageTokensFrom(index)
			return divergence
		}
		if previous.MessageHashes[index] == current.MessageHashes[index] {
			divergence.ReusablePrefixBytes += previous.SegmentBytes[index]
			continue
		}
		divergence.Segment = "messages"
		divergence.MessageIndex = index
		divergence.ByteOffset = firstByteDifference(previous.messageText[index], current.messageText[index])
		divergence.PreviousTailTokens = previous.messageTokensFrom(index)
		return divergence
	}
	return divergence
}

// messageTokensFrom 估算从第 index 条非 system 消息到请求末尾的 token 数。
func (o promptCachePayloadObservation) messageTokensFrom(index int) int64 {
	tail := o.MessagesTokens
	for i := 0; i < index && i < len(o.SegmentTokens); i++ {
		tail -= o.SegmentTokens[i]
	}
	return tail
}

func (o promptCachePayloadObservation) totalBytes() int {
	total := o.SystemBytes + o.ToolsBytes
	for _, size := range o.SegmentBytes {
		total += size
	}
	return total
}

// promptCacheProbeStore 按「会话 + 用途」记住上一次请求的指纹。
//
// 用途必须进键：意图路由、记忆抽取、主回复用的是完全不同的提示词，混在一起比对
// 只会每次都报分叉，等于没有信号。
type promptCacheProbeStore struct {
	mu   sync.Mutex
	last map[string]promptCachePayloadObservation
}

func (s *promptCacheProbeStore) swap(key string, observation promptCachePayloadObservation) (promptCachePayloadObservation, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.last == nil {
		s.last = make(map[string]promptCachePayloadObservation)
	}
	if len(s.last) >= promptCacheProbeMaxTracked {
		if _, tracked := s.last[key]; !tracked {
			s.last = make(map[string]promptCachePayloadObservation)
		}
	}
	previous, ok := s.last[key]
	s.last[key] = observation
	return previous, ok
}

type promptCacheScopeKey struct{}

// withPromptCacheScope 给同一条消息下并发运行的独立多轮轨迹（如并行 subtask worker）
// 分配各自的缓存路由与探针作用域，避免彼此互相覆盖探针基线或争抢同一上游亲和桶。
func withPromptCacheScope(ctx context.Context, scope string) context.Context {
	scope = strings.TrimSpace(scope)
	if ctx == nil || scope == "" {
		return ctx
	}
	return context.WithValue(ctx, promptCacheScopeKey{}, scope)
}

func promptCacheScopeFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	scope, _ := ctx.Value(promptCacheScopeKey{}).(string)
	return scope
}

// promptCacheProbeKey 决定「这一次该和哪一次比」。
//
// 用途必须进键：意图路由、记忆抽取、主回复用的是完全不同的提示词，混在一起比对
// 只会每次都报分叉，等于没有信号。
//
// 工具集指纹同样要进键。主人和普通成员拿到的工具不一样（真机实测 21 个 vs 44 个），
// 工具声明排在缓存层级最前面，两者本来就是两条独立的缓存前缀，供应商侧并存。
// 拿主人那轮去比成员那轮，必然报「system 从头就不同」——那不是故障，是两条线各自
// 都在正常复用。不区分的话，一个爱说话的主人能让这份日志永远在报警。
func promptCacheProbeKey(event MessageEvent, purpose string, toolsHash string) string {
	return promptCacheProbeKeyWithScope(event, purpose, toolsHash, "")
}

func promptCacheProbeKeyWithScope(event MessageEvent, purpose string, toolsHash string, scope string) string {
	purpose = strings.TrimSpace(purpose)
	if purpose == "" {
		purpose = "unknown"
	}
	key := groupPromptSessionKey(event) + "|" + purpose + "|" + toolsHash
	if scope = strings.TrimSpace(scope); scope != "" {
		key += "|" + scope
	}
	return key
}

// withPromptCacheProbeRun 把探针接进 provider 装饰链。
func (r *Runtime) withPromptCacheProbeRun(ctx context.Context, run llmProviderRunFunc) llmProviderRunFunc {
	state := llmUsageFromContext(ctx)
	if state == nil {
		// 没有消息事件就没有会话可归属，也就没有「上一次」可比。
		return run
	}
	return func(provider LLMProvider) (string, error) {
		return run(&promptCacheProbeLLMProvider{runtime: r, event: state.event, provider: provider})
	}
}

type promptCacheProbeLLMProvider struct {
	runtime  *Runtime
	event    MessageEvent
	provider LLMProvider
}

func (p *promptCacheProbeLLMProvider) Generate(ctx context.Context, req llm.GenerateRequest) (*llm.GenerateResponse, error) {
	purpose := llmCallPurpose(ctx)
	if isSharedPrefixPromptCachePurpose(purpose) {
		if req.PromptCacheKey == "" {
			req.PromptCacheKey = sharedPrefixPromptCacheRoutingKey(p.event, purpose, req)
		}
		return p.provider.Generate(ctx, req)
	}
	scope := promptCacheScopeFromContext(ctx)
	if req.PromptCacheKey == "" {
		req.PromptCacheKey = promptCacheRoutingKeyWithScope(p.event, purpose, scope)
	}
	observation := observePromptCachePayload(req)
	previous, ok := p.runtime.promptCacheProbe.swap(promptCacheProbeKeyWithScope(p.event, purpose, observation.ToolsHash, scope), observation)
	response, err := p.provider.Generate(ctx, req)
	if ok {
		divergence := comparePromptCachePayload(previous, observation)
		switch {
		case !divergence.Expected(previous):
			p.runtime.recordPromptCacheDivergence(ctx, p.event, purpose, divergence, response)
		case usesGeminiImplicitCache(response) && divergence.GeminiTailOverflow():
			p.runtime.recordPromptCacheGeminiTailOverflow(ctx, p.event, purpose, divergence, response)
		}
	}
	return response, err
}

// isSharedPrefixPromptCachePurpose 列出无会话历史前缀、只复用静态系统提示词与工具定义的
// 旁路调用用途。按群/私聊分片路由键会把同一份静态前缀拆散到几十个冷桶里，且这些调用的
// 非 system 消息每轮都不同，放进会话分叉探针只会刷噪声日志并挤占探针容量。
func isSharedPrefixPromptCachePurpose(purpose string) bool {
	switch strings.TrimSpace(purpose) {
	case PurposeRelationshipEvaluate,
		PurposeReplySendAudit,
		PurposeProactiveReplyRouter,
		PurposeProactiveReplyQuality,
		PurposeReplyAccountSafety,
		PurposeResearchDetailReview,
		PurposeMemoryExtract,
		PurposeMemorySummary,
		PurposeMemoryDream,
		PurposeGroupStyle,
		PurposeRSSWatchJudge,
		PurposeDirectReplyTopic,
		PurposeReplyRuleRouter,
		PurposeReplyIntentRouter,
		PurposeStickerPersonaFit,
		"sticker_description",
		"image_description_cache",
		"image_description",
		"image_describe",
		"emoji_description",
		"emoji_description_cache",
		"image_question",
		"media_parse",
		"ocr",
		"image_ocr",
		"mobile_social_curate",
		"semantic_reference",
		"semantic_text_reference",
		"inbound_media_reference",
		"reply_semantic_dedup",
		"reply_compression",
		"reply_tone",
		PurposeBotReplyLoop,
		PurposeMarkedBotPrivate,
		PurposeMarkedBotMention,
		PurposeForwardContentSafety,
		PurposeOutboundImageSafety:
		return true
	default:
		return false
	}
}

// sharedPrefixPromptCacheRoutingKey 为无会话历史前缀的旁路调用生成跨群共享的匿名路由键。
// 只哈希配置档、用途、开头连续 system 提示词和工具定义：不同群用相同静态提示词时共用同一个
// 温暖前缀槽；某个群单独覆写提示词或工具开关时自动落到各自对应的槽位，绝不把用户/群标识
// 发给供应商。
func sharedPrefixPromptCacheRoutingKey(event MessageEvent, purpose string, req llm.GenerateRequest) string {
	var systemBuilder strings.Builder
	for _, message := range req.Messages {
		if message.Role != llm.RoleSystem {
			break
		}
		if systemBuilder.Len() > 0 {
			systemBuilder.WriteString("\x1d")
		}
		systemBuilder.WriteString(promptCacheCanonicalMessage(message))
	}
	systemHash := promptCacheHash(systemBuilder.String())
	toolsHash := promptCacheHash(promptCacheCanonicalTools(req.Tools))
	sum := sha256.Sum256([]byte(
		"shared\x00" +
			strings.TrimSpace(event.ProfileID) + "\x00" +
			strings.TrimSpace(purpose) + "\x00" +
			systemHash + "\x00" +
			toolsHash,
	))
	return "diana-" + hex.EncodeToString(sum[:24])
}

func promptCacheRoutingKey(event MessageEvent, purpose string) string {
	return promptCacheRoutingKeyWithScope(event, purpose, "")
}

func promptCacheRoutingKeyWithScope(event MessageEvent, purpose string, scope string) string {
	// Do not put account IDs or group names on the wire. Tool additions must not
	// change routing; current tool authorization remains enforced by the registry.
	raw := groupPromptSessionKey(event) + "\x00" + strings.TrimSpace(purpose)
	if scope = strings.TrimSpace(scope); scope != "" {
		raw += "\x00" + scope
	}
	sum := sha256.Sum256([]byte(raw))
	return "diana-" + hex.EncodeToString(sum[:24])
}

// recordPromptCacheDivergence 记录一次前缀断裂。写 debug 类日志：它不是错误，
// 也不是用户可感知的操作，只在排查命中率时才需要翻出来。
func (r *Runtime) recordPromptCacheDivergence(
	ctx context.Context,
	event MessageEvent,
	purpose string,
	divergence promptCacheDivergence,
	response *llm.GenerateResponse,
) {
	writer := r.appLogWriter()
	if writer == nil {
		return
	}
	metadata := map[string]any{
		"tools_hash":            divergence.ToolsHash,
		"group_id":              event.GroupID,
		"user_id":               event.UserID,
		"message_id":            event.MessageID,
		"purpose":               purpose,
		"segment":               divergence.Segment,
		"byte_offset":           divergence.ByteOffset,
		"reusable_prefix_bytes": divergence.ReusablePrefixBytes,
		"previous_total_bytes":  divergence.PreviousTotalBytes,
	}
	if divergence.MessageIndex >= 0 {
		metadata["message_index"] = divergence.MessageIndex
	}
	if response != nil {
		metadata["provider"] = string(response.Provider)
		metadata["model"] = response.Model
		metadata["cached_input_tokens"] = response.Usage.CachedInputTokens
		metadata["input_tokens"] = response.Usage.InputTokens
	}
	_ = writer.AppendLog(ctx, applog.Entry{
		Kind:     applog.KindDebug,
		Level:    applog.LevelInfo,
		Action:   "prompt_cache_divergence",
		Message:  "提示词前缀在 " + promptCacheSegmentLabel(divergence) + " 处与上一次请求分叉",
		Actor:    oneBotEventActor(event),
		Target:   event.MessageID,
		Metadata: metadata,
	})
}

// recordPromptCacheGeminiTailOverflow 记录「按最长公共前缀算是正常、在 Gemini 上历史
// 却命中不了」的请求。和断裂记录分开一个 Action，免得两类问题混在一起看命中率。
func (r *Runtime) recordPromptCacheGeminiTailOverflow(
	ctx context.Context,
	event MessageEvent,
	purpose string,
	divergence promptCacheDivergence,
	response *llm.GenerateResponse,
) {
	writer := r.appLogWriter()
	if writer == nil {
		return
	}
	metadata := map[string]any{
		"tools_hash":            divergence.ToolsHash,
		"group_id":              event.GroupID,
		"user_id":               event.UserID,
		"message_id":            event.MessageID,
		"purpose":               purpose,
		"message_index":         divergence.MessageIndex,
		"previous_tail_tokens":  divergence.PreviousTailTokens,
		"tail_budget_tokens":    geminiImplicitCacheTailTokens,
		"reusable_prefix_bytes": divergence.ReusablePrefixBytes,
		"previous_total_bytes":  divergence.PreviousTotalBytes,
		"provider":              string(response.Provider),
		"model":                 response.Model,
		"cached_input_tokens":   response.Usage.CachedInputTokens,
		"input_tokens":          response.Usage.InputTokens,
	}
	_ = writer.AppendLog(ctx, applog.Entry{
		Kind:     applog.KindDebug,
		Level:    applog.LevelInfo,
		Action:   "prompt_cache_gemini_tail_overflow",
		Message:  "上一次请求在缓存断点后的尾部约 " + itoa(int(divergence.PreviousTailTokens)) + " token，超过 Gemini 隐式缓存能覆盖的范围，历史无法命中",
		Actor:    oneBotEventActor(event),
		Target:   event.MessageID,
		Metadata: metadata,
	})
}

func promptCacheSegmentLabel(divergence promptCacheDivergence) string {
	switch divergence.Segment {
	case "system":
		return "系统提示词"
	case "tools":
		return "工具声明"
	case "messages":
		if divergence.MessageIndex >= 0 {
			return "历史消息第 " + itoa(divergence.MessageIndex) + " 条"
		}
		return "历史消息"
	default:
		return divergence.Segment
	}
}
