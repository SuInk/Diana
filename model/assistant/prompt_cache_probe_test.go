// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"strings"
	"testing"

	"github.com/SuInk/diana/model/llm"
)

func promptCacheRequest(system string, tools []llm.ToolDefinition, contents ...string) llm.GenerateRequest {
	messages := []llm.Message{{Role: llm.RoleSystem, Content: system}}
	for index, content := range contents {
		role := llm.RoleUser
		if index%2 == 1 {
			role = llm.RoleAssistant
		}
		messages = append(messages, llm.Message{Role: role, Content: content})
	}
	return llm.GenerateRequest{Messages: messages, Tools: tools}
}

// 正常的一轮对话只在末尾追加，上一次是这一次的严格前缀，探针不该报任何分叉。
func TestPromptCacheProbeSilentOnCleanAppend(t *testing.T) {
	previous := observePromptCachePayload(promptCacheRequest("人设", nil, "你好", "你好呀"))
	current := observePromptCachePayload(promptCacheRequest("人设", nil, "你好", "你好呀", "在吗", "在的"))

	divergence := comparePromptCachePayload(previous, current)
	if !divergence.Clean() {
		t.Fatalf("干净追加不该报分叉：%#v", divergence)
	}
	// 整个上一轮都还能复用。
	if divergence.ReusablePrefixBytes != previous.totalBytes() {
		t.Fatalf("可复用字节 = %d，期望 %d", divergence.ReusablePrefixBytes, previous.totalBytes())
	}
}

// 系统提示词是最长也最该稳定的一段；它变了要第一时间指出来，并给出首个不同的字节位置。
func TestPromptCacheProbeDetectsSystemDrift(t *testing.T) {
	previous := observePromptCachePayload(promptCacheRequest("你是 Diana，说话简洁。", nil, "你好"))
	current := observePromptCachePayload(promptCacheRequest("你是 Diana，说话啰嗦。", nil, "你好"))

	divergence := comparePromptCachePayload(previous, current)
	if divergence.Segment != "system" {
		t.Fatalf("段 = %q，期望 system", divergence.Segment)
	}
	if divergence.ByteOffset <= 0 {
		t.Fatalf("字节偏移 = %d，期望指向「简/啰」那个字", divergence.ByteOffset)
	}
	// system 就断了，后面什么都复用不了。
	if divergence.ReusablePrefixBytes != 0 {
		t.Fatalf("可复用字节 = %d，期望 0", divergence.ReusablePrefixBytes)
	}
}

// 历史消息被事后改写是最隐蔽的一种：前面几条都对得上，从某一条起全部作废。
func TestPromptCacheProbeLocatesRewrittenHistoryMessage(t *testing.T) {
	previous := observePromptCachePayload(promptCacheRequest("人设", nil, "第一条", "回应一", "第二条", "回应二"))
	current := observePromptCachePayload(promptCacheRequest("人设", nil, "第一条", "回应一", "第二条[图片: 补上的描述]", "回应二"))

	divergence := comparePromptCachePayload(previous, current)
	if divergence.Segment != "messages" {
		t.Fatalf("段 = %q，期望 messages", divergence.Segment)
	}
	if divergence.MessageIndex != 2 {
		t.Fatalf("消息下标 = %d，期望 2", divergence.MessageIndex)
	}
	// 分叉之前的 system 与前两条消息仍然可复用。
	if divergence.ReusablePrefixBytes <= 0 || divergence.ReusablePrefixBytes >= previous.totalBytes() {
		t.Fatalf("可复用字节 = %d，应当是部分复用（总计 %d）", divergence.ReusablePrefixBytes, previous.totalBytes())
	}
}

// 工具描述改一个字，整份工具声明之后的内容全部失效——这类改动最容易被当成无害。
func TestPromptCacheProbeDetectsToolDrift(t *testing.T) {
	before := []llm.ToolDefinition{{Name: "search", Description: "联网搜索"}}
	after := []llm.ToolDefinition{{Name: "search", Description: "联网搜索（可读网页）"}}
	previous := observePromptCachePayload(promptCacheRequest("人设", before, "你好"))
	current := observePromptCachePayload(promptCacheRequest("人设", after, "你好"))

	divergence := comparePromptCachePayload(previous, current)
	if divergence.Segment != "tools" {
		t.Fatalf("段 = %q，期望 tools", divergence.Segment)
	}
	// system 相同，所以它那一段仍然算可复用。
	if divergence.ReusablePrefixBytes != previous.SystemBytes {
		t.Fatalf("可复用字节 = %d，期望 %d（仅 system）", divergence.ReusablePrefixBytes, previous.SystemBytes)
	}
}

// 工具顺序本身就是缓存可见的一部分，换个顺序同样要报。
func TestPromptCacheProbeDetectsToolReordering(t *testing.T) {
	before := []llm.ToolDefinition{{Name: "search"}, {Name: "image"}}
	after := []llm.ToolDefinition{{Name: "image"}, {Name: "search"}}
	previous := observePromptCachePayload(promptCacheRequest("人设", before, "你好"))
	current := observePromptCachePayload(promptCacheRequest("人设", after, "你好"))

	if divergence := comparePromptCachePayload(previous, current); divergence.Segment != "tools" {
		t.Fatalf("段 = %q，期望 tools", divergence.Segment)
	}
}

// 历史被压缩后这一次比上一次短，上一次的前缀不再完整存在，同样要报出来。
func TestPromptCacheProbeDetectsTruncatedHistory(t *testing.T) {
	previous := observePromptCachePayload(promptCacheRequest("人设", nil, "第一条", "回应一", "第二条", "回应二"))
	current := observePromptCachePayload(promptCacheRequest("人设", nil, "第一条", "回应一"))

	divergence := comparePromptCachePayload(previous, current)
	if divergence.Segment != "messages" || divergence.MessageIndex != 2 {
		t.Fatalf("段 = %q 下标 = %d，期望 messages/2", divergence.Segment, divergence.MessageIndex)
	}
}

// 本地编排元数据不会发给供应商，跟着它变会误报分叉。
func TestPromptCacheProbeIgnoresLocalOrchestrationFields(t *testing.T) {
	base := llm.Message{Role: llm.RoleUser, Content: "你好"}
	tagged := base
	tagged.Priority = llm.MessagePrioritySystem
	tagged.ContextGroup = "memory"
	tagged.CacheBreakpoint = true

	previous := observePromptCachePayload(llm.GenerateRequest{Messages: []llm.Message{{Role: llm.RoleSystem, Content: "人设"}, base}})
	current := observePromptCachePayload(llm.GenerateRequest{Messages: []llm.Message{{Role: llm.RoleSystem, Content: "人设"}, tagged}})

	if divergence := comparePromptCachePayload(previous, current); !divergence.Clean() {
		t.Fatalf("本地元数据不该被当成分叉：%#v", divergence)
	}
}

// 不同用途（意图路由 / 主回复）的提示词天然不同，必须各记各的，否则每次都报分叉。
// 工具集同理：真机上主人拿到 44 个工具、普通成员 21 个，这是两条并存的缓存前缀，
// 互相比较必然报「从头就不同」，而两条线各自都在正常复用。
func TestPromptCacheProbeKeysByPurposeAndToolSet(t *testing.T) {
	event := MessageEvent{Kind: EventKindGroup, GroupID: "123", UserID: "10001"}
	if promptCacheProbeKey(event, "chat", "t1") == promptCacheProbeKey(event, "intent", "t1") {
		t.Fatal("不同用途应当得到不同的键")
	}
	other := MessageEvent{Kind: EventKindGroup, GroupID: "456", UserID: "10001"}
	if promptCacheProbeKey(event, "chat", "t1") == promptCacheProbeKey(other, "chat", "t1") {
		t.Fatal("不同会话应当得到不同的键")
	}
	if promptCacheProbeKey(event, "chat", "owner-tools") == promptCacheProbeKey(event, "chat", "member-tools") {
		t.Fatal("不同工具集应当得到不同的键")
	}
}

func TestPromptCacheProbeKeysByBotScope(t *testing.T) {
	event := MessageEvent{Kind: EventKindGroup, Platform: PlatformOneBotV11, ProfileID: "profile-a", SelfID: "bot-a", ContextNamespace: "scope-a", GroupID: "group-a", UserID: "alice"}
	key := promptCacheProbeKey(event, "reply", "tools")
	for _, tc := range []struct {
		name string
		edit func(*MessageEvent)
	}{
		{"platform", func(e *MessageEvent) { e.Platform = "telegram" }},
		{"profile", func(e *MessageEvent) { e.ProfileID = "profile-b" }},
		{"self", func(e *MessageEvent) { e.SelfID = "bot-b" }},
		{"namespace", func(e *MessageEvent) { e.ContextNamespace = "scope-b" }},
		{"group", func(e *MessageEvent) { e.GroupID = "group-b" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			other := event
			tc.edit(&other)
			if key == promptCacheProbeKey(other, "reply", "tools") {
				t.Fatal("different scopes share a probe baseline")
			}
		})
	}
	event.UserID = "bob"
	if key != promptCacheProbeKey(event, "reply", "tools") {
		t.Fatal("sender switch must reuse the group probe baseline")
	}
}

// 群数量没有上限，跟踪表必须有天花板，否则常驻内存会一直涨。
func TestPromptCacheProbeStoreIsBounded(t *testing.T) {
	store := &promptCacheProbeStore{}
	observation := observePromptCachePayload(promptCacheRequest("人设", nil, "你好"))
	for index := 0; index < promptCacheProbeMaxTracked+50; index++ {
		store.swap("group:"+itoa(index), observation)
	}
	store.mu.Lock()
	tracked := len(store.last)
	store.mu.Unlock()
	if tracked > promptCacheProbeMaxTracked {
		t.Fatalf("跟踪数 = %d，超过上限 %d", tracked, promptCacheProbeMaxTracked)
	}
}

// 同一个键第二次调用要能拿到上一次的观测，这是整个探针的前提。
func TestPromptCacheProbeStoreReturnsPrevious(t *testing.T) {
	store := &promptCacheProbeStore{}
	first := observePromptCachePayload(promptCacheRequest("人设", nil, "你好"))
	if _, ok := store.swap("k", first); ok {
		t.Fatal("首次调用不该有上一次")
	}
	second := observePromptCachePayload(promptCacheRequest("人设", nil, "你好", "你好呀"))
	previous, ok := store.swap("k", second)
	if !ok || previous.SystemHash != first.SystemHash || len(previous.MessageHashes) != 1 {
		t.Fatalf("第二次应当拿到第一次的观测：ok=%v previous=%#v", ok, previous)
	}
}

// 日志里的段落标签要指到人能看懂的位置。
func TestPromptCacheSegmentLabel(t *testing.T) {
	if label := promptCacheSegmentLabel(promptCacheDivergence{Segment: "system"}); label != "系统提示词" {
		t.Fatalf("label = %q", label)
	}
	label := promptCacheSegmentLabel(promptCacheDivergence{Segment: "messages", MessageIndex: 7})
	if !strings.Contains(label, "第 7 条") {
		t.Fatalf("label = %q，应当带上消息下标", label)
	}
}

// 分叉落在断点之后、按最长公共前缀算是正常；但上一次请求的尾部超过 Gemini 隐式缓存
// 的容忍范围时，要能单独标出来（#1140），尾部小时则不标。
func TestPromptCacheProbeFlagsGeminiTailOverflow(t *testing.T) {
	request := func(tail string) llm.GenerateRequest {
		req := promptCacheRequest("人设", nil, "历史一", "回应一")
		req.Messages[len(req.Messages)-1].CacheBreakpoint = true
		req.Messages = append(req.Messages, llm.Message{Role: llm.RoleUser, Content: tail})
		return req
	}
	longTail := func(seed string) string { return seed + strings.Repeat("本轮资料与当前消息。", 600) }

	previous := observePromptCachePayload(request(longTail("甲")))
	current := observePromptCachePayload(request(longTail("乙")))
	divergence := comparePromptCachePayload(previous, current)
	if !divergence.Expected(previous) {
		t.Fatalf("断点后的分叉应判为预期：%#v", divergence)
	}
	if divergence.PreviousTailTokens != llm.EstimateMessageTokens(llm.Message{Role: llm.RoleUser, Content: longTail("甲")}) {
		t.Fatalf("尾部 token = %d，应只算分叉点之后的那条", divergence.PreviousTailTokens)
	}
	if !divergence.GeminiTailOverflow() {
		t.Fatalf("尾部约 %d token 应超过 Gemini 容忍范围", divergence.PreviousTailTokens)
	}

	short := comparePromptCachePayload(observePromptCachePayload(request("甲：在吗")), observePromptCachePayload(request("乙：在的")))
	if short.GeminiTailOverflow() {
		t.Fatalf("短尾部不该标超限：%d token", short.PreviousTailTokens)
	}
}

func TestUsesGeminiImplicitCache(t *testing.T) {
	cases := []struct {
		response *llm.GenerateResponse
		want     bool
	}{
		{nil, false},
		{&llm.GenerateResponse{Provider: llm.ProviderGemini, Model: "flash"}, true},
		{&llm.GenerateResponse{Provider: llm.ProviderOpenAICompatible, Model: "Gemini-3.8-Flash"}, true},
		{&llm.GenerateResponse{Provider: llm.ProviderOpenAICompatible, Model: "deepseek-flash"}, false},
	}
	for _, tc := range cases {
		if got := usesGeminiImplicitCache(tc.response); got != tc.want {
			t.Fatalf("usesGeminiImplicitCache(%#v) = %v，期望 %v", tc.response, got, tc.want)
		}
	}
}

// 旁路静态前缀调用（审核、记忆抽取等）应跨群共享路由键，
// 且不写会话分叉日志；系统提示词或工具集变化时自动切槽。
func TestPromptCacheSharedPrefixPurposesShareKeyAndSkipDivergence(t *testing.T) {
	runtime := NewRuntime(BotConfig{}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	logs := &captureAppLogs{}
	runtime.SetAppLogWriter(logs)

	var keys []string
	base := &capturingKeyProvider{onGenerate: func(req llm.GenerateRequest) {
		keys = append(keys, req.PromptCacheKey)
	}}
	groupA := MessageEvent{Kind: EventKindGroup, ProfileID: "bot-1", GroupID: "g-1", MessageID: "m-1"}
	groupB := MessageEvent{Kind: EventKindGroup, ProfileID: "bot-1", GroupID: "g-2", MessageID: "m-2"}

	for _, tc := range []struct {
		event  MessageEvent
		ctx    context.Context
		system string
		user   string
	}{
		{groupA, withLLMUsagePurpose(context.Background(), PurposeReplySendAudit), "固定审核规则", "消息 A"},
		{groupB, withLLMUsagePurpose(context.Background(), PurposeReplySendAudit), "固定审核规则", "消息 B"},
		{groupB, withLLMUsagePurpose(context.Background(), PurposeReplySendAudit), "自定义审核规则", "消息 C"},
		// 外层是 reply，但内层用 llm.WithCallPurpose 标成 memory_extract 时必须走共享槽且不记分叉。
		{groupA, llm.WithCallPurpose(withLLMUsagePurpose(context.Background(), PurposeReply), PurposeMemoryExtract), "记忆提取规则", "草稿 A"},
		{groupB, llm.WithCallPurpose(withLLMUsagePurpose(context.Background(), PurposeReply), PurposeMemoryExtract), "记忆提取规则", "草稿 B"},
	} {
		p := &promptCacheProbeLLMProvider{runtime: runtime, event: tc.event, provider: base}
		if _, err := p.Generate(tc.ctx, promptCacheRequest(tc.system, nil, tc.user)); err != nil {
			t.Fatal(err)
		}
	}

	if keys[0] == "" || keys[0] != keys[1] {
		t.Fatalf("不同群相同审核前缀应共享 PromptCacheKey: %q vs %q", keys[0], keys[1])
	}
	if base.sessions[0] == "" || base.sessions[0] == base.sessions[1] || base.sessions[1] != base.sessions[2] {
		t.Fatalf("审核会话应按群隔离，不随静态前缀变化: %q", base.sessions)
	}
	if base.sessions[0] == base.sessions[3] || base.sessions[3] == base.sessions[4] {
		t.Fatalf("记忆提取会话应区分用途和群组: %q", base.sessions)
	}
	if keys[1] == keys[2] {
		t.Fatalf("系统提示词覆写后应落到不同共享槽: %q", keys[2])
	}
	if keys[3] == "" || keys[3] != keys[4] {
		t.Fatalf("记忆提取应跨群共享 PromptCacheKey: %q vs %q", keys[3], keys[4])
	}
	if keys[3] == promptCacheRoutingKey(groupA, PurposeReply) {
		t.Fatalf("记忆提取不该与主回复共用路由键: %q", keys[3])
	}
	for _, entry := range logs.entries {
		if entry.Action == "prompt_cache_divergence" {
			t.Fatalf("共享前缀旁路调用不应记会话分叉日志: %#v", entry)
		}
	}
}

// 同一条消息并发跑多个 subtask worker 时，带各自 scope 后路由键与探针基线隔离，
// 交替推进多轮不会刷虚假的 prompt_cache_divergence 日志。
func TestPromptCacheScopeIsolatesParallelSubtasks(t *testing.T) {
	runtime := NewRuntime(BotConfig{}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	logs := &captureAppLogs{}
	runtime.SetAppLogWriter(logs)

	var keys []string
	base := &capturingKeyProvider{onGenerate: func(req llm.GenerateRequest) {
		keys = append(keys, req.PromptCacheKey)
	}}
	event := MessageEvent{Kind: EventKindPrivate, ProfileID: "bot-1", UserID: "u-1", MessageID: "747"}
	p := &promptCacheProbeLLMProvider{runtime: runtime, event: event, provider: base}

	ctxA := withPromptCacheScope(withLLMUsagePurpose(context.Background(), PurposeSubtask), "subtask-search:a")
	ctxB := withPromptCacheScope(withLLMUsagePurpose(context.Background(), PurposeSubtask), "subtask-search:b")

	// 两个 worker 交替跑第 1、第 2 轮，各自内部都是严格追加。
	if _, err := p.Generate(ctxA, promptCacheRequest("worker", nil, "任务 A")); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Generate(ctxB, promptCacheRequest("worker", nil, "任务 B")); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Generate(ctxA, promptCacheRequest("worker", nil, "任务 A", "结果 A", "继续 A")); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Generate(ctxB, promptCacheRequest("worker", nil, "任务 B", "结果 B", "继续 B")); err != nil {
		t.Fatal(err)
	}

	if keys[0] == keys[1] {
		t.Fatalf("并行子任务不应共用同一 PromptCacheKey: %q", keys[0])
	}
	if keys[0] != keys[2] || keys[1] != keys[3] {
		t.Fatalf("同一子任务前后轮次应保持相同 PromptCacheKey: %#v", keys)
	}
	for _, entry := range logs.entries {
		if entry.Action == "prompt_cache_divergence" {
			t.Fatalf("隔离作用域后的并行子任务不应报分叉: %#v", entry)
		}
	}
}

func TestSystemBreakpointSuppressesExpectedSingleShotDivergence(t *testing.T) {
	prev := observePromptCachePayload(llm.GenerateRequest{
		Messages: []llm.Message{
			{Role: llm.RoleSystem, Content: "静态系统规则", CacheBreakpoint: true},
			{Role: llm.RoleUser, Content: "动态输入 A"},
		},
	})
	curr := observePromptCachePayload(llm.GenerateRequest{
		Messages: []llm.Message{
			{Role: llm.RoleSystem, Content: "静态系统规则", CacheBreakpoint: true},
			{Role: llm.RoleUser, Content: "动态输入 B"},
		},
	})
	div := comparePromptCachePayload(prev, curr)
	if !div.Expected(prev) {
		t.Fatalf("expected SystemBreakpoint to treat messages[0] change as expected, got %+v", div)
	}
	for _, purpose := range []string{PurposeRSSWatchJudge, "image_question", "mobile_social_curate"} {
		if !isSharedPrefixPromptCachePurpose(purpose) {
			t.Errorf("purpose %q should use shared prefix cache routing", purpose)
		}
	}
}

type capturingKeyProvider struct {
	onGenerate func(req llm.GenerateRequest)
	sessions   []string
}

func (p *capturingKeyProvider) Generate(ctx context.Context, req llm.GenerateRequest) (*llm.GenerateResponse, error) {
	p.sessions = append(p.sessions, llm.SessionRoutingKey(ctx, req))
	if p.onGenerate != nil {
		p.onGenerate(req)
	}
	return &llm.GenerateResponse{Provider: llm.ProviderOpenAICompatible, Model: "test", Text: "ok"}, nil
}
