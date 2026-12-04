// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SuInk/diana/model/llm"
)

type compactionTestProvider struct {
	requests []llm.GenerateRequest
	reply    string
	err      error
}

func (p *compactionTestProvider) Generate(_ context.Context, req llm.GenerateRequest) (*llm.GenerateResponse, error) {
	p.requests = append(p.requests, req)
	if p.err != nil {
		return nil, p.err
	}
	return &llm.GenerateResponse{Text: p.reply}, nil
}

func TestFindCompactionCutPointNeverSplitsToolPairs(t *testing.T) {
	prefix := []llm.Message{
		{Role: llm.RoleSystem, Content: "人设头部"},
		{Role: llm.RoleUser, Content: "第一轮：" + strings.Repeat("较早背景信息。", 120)},
		{Role: llm.RoleAssistant, ToolCalls: []llm.ToolCall{{ID: "c1", Name: "web_search", Arguments: map[string]any{"query": "a"}}}},
		{Role: llm.RoleTool, ToolCallID: "c1", ToolName: "web_search", Content: strings.Repeat("旧搜索结果。", 150)},
		{Role: llm.RoleAssistant, Content: "第一轮结论"},
		// 下面这轮放在保留尾巴里，刻意让 tool 结果占满 keepRecentTokens，验证切点不会落在 tool 上。
		{Role: llm.RoleUser, Content: "第二轮问题"},
		{Role: llm.RoleAssistant, ToolCalls: []llm.ToolCall{{ID: "c2", Name: "read", Arguments: map[string]any{"path": "a.go"}}}},
		{Role: llm.RoleTool, ToolCallID: "c2", ToolName: "read", Content: strings.Repeat("近期工具输出。", 300)},
		{Role: llm.RoleAssistant, Content: "第二轮回复"},
	}
	cut, ok := findCompactionCutPoint(prefix, 1, 200)
	if !ok {
		t.Fatal("expected a valid compaction cut point")
	}
	if cut != 5 {
		t.Fatalf("cut = %d (role=%s), want 5 (user turn boundary before c2)", cut, prefix[cut].Role)
	}
	if prefix[cut].Role != llm.RoleUser {
		t.Fatalf("cut landed on non-user message: %#v", prefix[cut])
	}

	// 即使后续回合总量低于 keepRecentTokens，也应退回到最早的安全用户边界，而不是放弃压缩整轮大工具历史。
	cutFallback, okFallback := findCompactionCutPoint(prefix, 1, 100000)
	if !okFallback || cutFallback != 5 {
		t.Fatalf("fallback cut = (%d, %v), want (5, true)", cutFallback, okFallback)
	}

	// 只有一轮对话、不存在 compactStart 之后的用户边界时，必须返回 false。
	if cutSingle, okSingle := findCompactionCutPoint(prefix[:5], 1, 100); okSingle || cutSingle != 0 {
		t.Fatalf("single turn cut = (%d, %v), want (0, false)", cutSingle, okSingle)
	}
}

func TestAppendContextCompactionSummarizesOlderTurnsAndKeepsRecent(t *testing.T) {
	provider := &compactionTestProvider{reply: "- 进行中的话题与目标：核查部署方案\n- 已确认的事实与工具查证结论：端口 18080 已通，配置在 config.yaml"}
	rt := NewRuntime(BotConfig{BotAccount: "42", AgentEnabled: true}.WithDefaults(), &recordingChannel{}, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) {
		return provider, nil
	})
	event := MessageEvent{Kind: EventKindGroup, GroupID: "1001", UserID: "u1", MessageID: "m-new"}

	head := llm.Message{Role: llm.RoleSystem, Content: "人设与规则头部"}
	olderUser := llm.Message{Role: llm.RoleUser, Content: "[历史 10:00] 甲: 帮我查一下部署端口 " + strings.Repeat("背景细节。", 2500)}
	olderCall := llm.Message{Role: llm.RoleAssistant, ToolCalls: []llm.ToolCall{{ID: "t1", Name: "run_command", Arguments: map[string]any{"command": "cat config.yaml"}}}}
	olderResult := llm.Message{Role: llm.RoleTool, ToolCallID: "t1", ToolName: "run_command", Content: "port: 18080\n" + strings.Repeat("日志行。\n", 2500)}
	olderReply := llm.Message{Role: llm.RoleAssistant, Content: "查到了，端口是 18080"}
	recentUser := llm.Message{Role: llm.RoleUser, Content: "[历史 10:10] 甲: 顺便看下最近的改动 " + strings.Repeat("近期内容。", 2400)}
	recentReply := llm.Message{Role: llm.RoleAssistant, Content: "最近改了路由和缓存"}

	prev := &appendContextLog{
		prefix:             []llm.Message{head, olderUser, olderCall, olderResult, olderReply, recentUser, recentReply},
		key:                "run-key",
		headKey:            appendContextHeadKey([]llm.Message{head}),
		overhead:           1000,
		actualPrefixTokens: 42000,
		answered:           map[string]bool{"m-old": true},
	}
	prev.index()

	// 窗口 50000：keepRecentTokens=10000，当前前缀超过 70%（35000），应先报 context_limit。
	nextMessages := []llm.Message{
		head,
		{Role: llm.RoleUser, Content: "【当前需要回复的消息】甲: 接下来怎么发布？"},
	}
	if cont, dec := appendContextContinuationWithLimit(prev, nextMessages, 50000); cont != nil || dec.reason != "context_limit" {
		t.Fatalf("expected context_limit before compaction, got cont=%v reason=%q", cont != nil, dec.reason)
	}

	compacted, info, ok := rt.compactAppendContext(context.Background(), event, prev, 50000)
	if !ok || compacted == nil {
		t.Fatal("compaction failed unexpectedly")
	}
	if len(provider.requests) != 1 {
		t.Fatalf("compaction LLM calls = %d, want 1", len(provider.requests))
	}
	promptBody := provider.requests[0].Messages[1].Content
	if !strings.Contains(promptBody, "run_command") || !strings.Contains(promptBody, "port: 18080") {
		t.Fatalf("compaction prompt missing older tool history: %s", promptBody)
	}
	if info.afterTokens >= info.beforeTokens || info.compactedMessages != 4 {
		t.Fatalf("unexpected compaction info: %+v", info)
	}
	if compacted.prefix[0].Content != head.Content {
		t.Fatalf("head not preserved: %#v", compacted.prefix[0])
	}
	if !strings.HasPrefix(compacted.prefix[1].Content, appendContextCompactionPrefix) || !strings.Contains(compacted.prefix[1].Content, "18080") {
		t.Fatalf("summary message missing at index 1: %#v", compacted.prefix[1])
	}
	if compacted.prefix[2].Content != recentUser.Content || compacted.prefix[3].Content != recentReply.Content {
		t.Fatalf("recent turns not preserved verbatim: %#v", compacted.prefix[2:])
	}
	if !compacted.answered["m-old"] {
		t.Fatal("answered keys must survive compaction")
	}
	if cont, dec := appendContextContinuationWithLimit(compacted, nextMessages, 50000); cont == nil {
		t.Fatalf("compacted prefix should continue cleanly, reason=%q", dec.reason)
	}
}

func TestAppendContextCompactionIterativeUpdate(t *testing.T) {
	provider := &compactionTestProvider{reply: "- 更新后的完整摘要：端口 18080，第二阶段已迁移到 19090"}
	rt := NewRuntime(BotConfig{BotAccount: "42", AgentEnabled: true}.WithDefaults(), &recordingChannel{}, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) {
		return provider, nil
	})
	event := MessageEvent{Kind: EventKindGroup, GroupID: "1001", UserID: "u1", MessageID: "m-2"}

	head := llm.Message{Role: llm.RoleSystem, Content: "人设头部"}
	oldSummary := llm.Message{Role: llm.RoleUser, Content: appendContextCompactionPrefix + "第一阶段结论：端口 18080"}
	midUser := llm.Message{Role: llm.RoleUser, Content: "第二阶段改端口 " + strings.Repeat("迁移细节。", 2500)}
	midReply := llm.Message{Role: llm.RoleAssistant, Content: "已经改到 19090"}
	recentUser := llm.Message{Role: llm.RoleUser, Content: "近期测试 " + strings.Repeat("测试输出。", 2000)}
	recentReply := llm.Message{Role: llm.RoleAssistant, Content: "测试通过"}

	prev := &appendContextLog{
		prefix:   []llm.Message{head, oldSummary, midUser, midReply, recentUser, recentReply},
		key:      "run-key",
		headKey:  appendContextHeadKey([]llm.Message{head}),
		answered: map[string]bool{},
	}
	prev.index()

	compacted, _, ok := rt.compactAppendContext(context.Background(), event, prev, 40000)
	if !ok || compacted == nil {
		t.Fatal("iterative compaction failed")
	}
	promptBody := provider.requests[0].Messages[1].Content
	if !strings.Contains(promptBody, "【已有摘要】") || !strings.Contains(promptBody, "第一阶段结论：端口 18080") || !strings.Contains(promptBody, "【新增对话与工具记录】") {
		t.Fatalf("iterative update prompt missing previous summary or new section: %s", promptBody)
	}
	// 压缩后只应有一条摘要消息紧跟在 head 后，不能叠多层旧摘要。
	summaryCount := 0
	for _, msg := range compacted.prefix {
		if strings.HasPrefix(msg.Content, appendContextCompactionPrefix) {
			summaryCount++
		}
	}
	if summaryCount != 1 {
		t.Fatalf("summaryCount = %d, want 1", summaryCount)
	}
}

func TestAppendContextCompactionFallsBackOnError(t *testing.T) {
	provider := &compactionTestProvider{err: errors.New("upstream 503")}
	rt := NewRuntime(BotConfig{BotAccount: "42", AgentEnabled: true}.WithDefaults(), &recordingChannel{}, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) {
		return provider, nil
	})
	head := llm.Message{Role: llm.RoleSystem, Content: "人设头部"}
	prev := &appendContextLog{
		prefix: []llm.Message{
			head,
			{Role: llm.RoleUser, Content: strings.Repeat("旧记录。", 2500)},
			{Role: llm.RoleAssistant, Content: "旧答复"},
			{Role: llm.RoleUser, Content: strings.Repeat("新记录。", 2000)},
			{Role: llm.RoleAssistant, Content: "新答复"},
		},
		key:      "k",
		headKey:  appendContextHeadKey([]llm.Message{head}),
		answered: map[string]bool{},
	}
	if compacted, _, ok := rt.compactAppendContext(context.Background(), MessageEvent{Kind: EventKindGroup, GroupID: "1"}, prev, 40000); ok || compacted != nil {
		t.Fatal("compaction error should return ok=false so caller falls back to rebuild")
	}
}

func TestStickerCatalogRefreshDoesNotChangeSystemHead(t *testing.T) {
	dir := t.TempDir()
	pathA := filepath.Join(dir, "a.webp")
	pathB := filepath.Join(dir, "b.webp")
	if err := os.WriteFile(pathA, []byte("sticker-a"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pathB, []byte("sticker-b"), 0o600); err != nil {
		t.Fatal(err)
	}
	hashA, hashB := imageBytesSHA256([]byte("sticker-a")), imageBytesSHA256([]byte("sticker-b"))
	event := MessageEvent{ProfileID: "bot-1", Platform: PlatformTelegram, Kind: EventKindGroup, GroupID: "-1001", UserID: "u1", SelfID: "bot", MessageID: "1"}
	store := &stickerPersonaTestStore{
		stickerAssetTestStore: stickerAssetTestStore{
			stickerHistoryStore: stickerHistoryStore{events: map[string][]MessageEvent{}},
			assets: []StickerAsset{{
				Session: sessionKey(event), Kind: EventKindGroup, GroupID: event.GroupID,
				Path: pathA, ContentSHA256: hashA, Tagged: true, Tags: []string{"开心"}, Gist: "笑脸",
			}},
		},
		verdicts: map[string]bool{hashA: true, hashB: true},
	}
	cfg := BotConfig{ID: "bot-1", Platform: PlatformTelegram, AgentEnabled: true}.WithDefaults()
	rt := NewRuntime(cfg, &recordingChannel{}, NewDefaultPluginManager(), nil, nil, nil, nil)
	rt.SetMessageHistoryStore(store)

	head1, tail1 := rt.systemPromptPartsWithRelationshipAndAgentTools(event, nil, false, RelationshipPolicy{}, true, nil)
	if strings.Contains(head1, "【可用贴纸目录】") {
		t.Fatal("sticker catalog must live in systemTail, not systemHead")
	}
	if !strings.Contains(tail1, "【可用贴纸目录】") || !strings.Contains(tail1, stickerShortID(hashA)) {
		t.Fatalf("sticker catalog missing from systemTail: %s", tail1)
	}

	// 模拟 6 小时 TTL 过期并换了一套贴纸目录：systemHead 必须逐字不变，避免触发 head_changed。
	rt.stickerCatalogMu.Lock()
	rt.stickerCatalogCache = nil
	rt.stickerCatalogMu.Unlock()
	store.assets = []StickerAsset{{
		Session: sessionKey(event), Kind: EventKindGroup, GroupID: event.GroupID,
		Path: pathB, ContentSHA256: hashB, Tagged: true, Tags: []string{"惊讶"}, Gist: "震惊",
	}}

	head2, tail2 := rt.systemPromptPartsWithRelationshipAndAgentTools(event, nil, false, RelationshipPolicy{}, true, nil)
	if head1 != head2 {
		t.Fatal("refreshing sticker catalog mutated systemHead and would cause head_changed")
	}
	if !strings.Contains(tail2, stickerShortID(hashB)) {
		t.Fatalf("refreshed sticker catalog missing from systemTail: %s", tail2)
	}
}
