// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"testing"

	"github.com/SuInk/diana/model/agent"
	"github.com/SuInk/diana/model/llm"
)

type privacyRequestProvider struct {
	request llm.GenerateRequest
	reply   string
}

func (p *privacyRequestProvider) Generate(_ context.Context, req llm.GenerateRequest) (*llm.GenerateResponse, error) {
	p.request = req
	return &llm.GenerateResponse{Text: p.reply}, nil
}

type privacyAwareTestProvider struct {
	requests []llm.GenerateRequest
	generate func(call int, req llm.GenerateRequest) (string, error)
}

func (p *privacyAwareTestProvider) Generate(_ context.Context, req llm.GenerateRequest) (*llm.GenerateResponse, error) {
	// 发送前审核不进脚本：这个 provider 按第几次调用发脚本，审核插在中间会把
	// 后面的全部错位。用例关心的是被测那几次调用。
	if isReplyAuditRequest(req) {
		return &llm.GenerateResponse{Provider: llm.ProviderOpenAICompatible, Model: "test", Text: testReplyAuditPass}, nil
	}
	p.requests = append(p.requests, req)
	if p.generate == nil {
		return nil, fmt.Errorf("privacy test provider has no response for call %d", len(p.requests))
	}
	text, err := p.generate(len(p.requests), req)
	if err != nil {
		return nil, err
	}
	if raw, ok := strings.CutPrefix(text, "tool_calls:"); ok {
		var calls []llm.ToolCall
		if err := json.Unmarshal([]byte(raw), &calls); err != nil {
			return nil, err
		}
		return &llm.GenerateResponse{Provider: llm.ProviderOpenAICompatible, Model: "test", ToolCalls: calls}, nil
	}
	return &llm.GenerateResponse{Provider: llm.ProviderOpenAICompatible, Model: "test", Text: text}, nil
}

func TestIdentityPrivacyProviderMasksRequestsAndRestoresReplies(t *testing.T) {
	scope := newIdentityPrivacyScope()
	ownerAlias := scope.register("10001", "owner")
	currentAlias := scope.register("10002", "current_user")
	groupAlias := scope.register("20001", "group")
	provider := &privacyRequestProvider{
		reply: fmt.Sprintf(`{"action":"final","content":"[CQ:at,qq=%s] 已处理 %s"}`, currentAlias, groupAlias),
	}
	client := &identityPrivacyProvider{provider: provider, scope: scope}

	response, err := client.Generate(context.Background(), llm.GenerateRequest{Messages: []llm.Message{
		{Role: llm.RoleSystem, Content: `owner_id=10001；日期 20260716；message_id=30003`},
		{Role: llm.RoleUser, Content: `{"source_user_id":"10002","target_group_id":"20001","message_id":"30003"}\nQQ号：10001\n[CQ:at,qq=10002]`},
	}})
	if err != nil {
		t.Fatal(err)
	}
	protected := requestTextForPrivacyTest(provider.request)
	for _, realID := range []string{"10001", "10002", "20001"} {
		if containsRealIDForPrivacyTest(protected, realID) {
			t.Fatalf("protected request leaked %s: %s", realID, protected)
		}
	}
	for _, alias := range []string{ownerAlias, currentAlias, groupAlias} {
		if !strings.Contains(protected, alias) {
			t.Fatalf("protected request missing alias %q: %s", alias, protected)
		}
	}
	if !strings.Contains(protected, llmIdentityPrivacyPrompt) {
		t.Fatalf("protected request missing privacy instructions: %s", protected)
	}
	if !strings.Contains(protected, "20260716") {
		t.Fatalf("non-ID date was changed: %s", protected)
	}
	if strings.Contains(protected, "30003") {
		t.Fatalf("message id leaked: %s", protected)
	}
	want := `{"action":"final","content":"[CQ:at,qq=10002] 已处理 20001"}`
	if response.Text != want {
		t.Fatalf("response = %q, want %q", response.Text, want)
	}
}

type privacyRoundTripTool struct {
	targetUserID string
}

func (*privacyRoundTripTool) Name() string { return "test.qq_lookup" }

func (*privacyRoundTripTool) Description() string {
	return `测试 QQ 标识往返。input: {"target_user_id":"QQ 用户标识"}`
}

func (t *privacyRoundTripTool) Run(_ context.Context, input map[string]any) (string, error) {
	t.targetUserID = strings.TrimSpace(fmt.Sprint(input["target_user_id"]))
	return fmt.Sprintf(`{"user_id":"%s","mention_cq":"[CQ:at,qq=%s]"}`, t.targetUserID, t.targetUserID), nil
}

type privacyRoundTripProvider struct {
	calls       int
	realID      string
	alias       string
	requests    []llm.GenerateRequest
	leakedReal  bool
	sawToolData bool
}

func (p *privacyRoundTripProvider) Generate(_ context.Context, req llm.GenerateRequest) (*llm.GenerateResponse, error) {
	p.calls++
	p.requests = append(p.requests, req)
	requestText := requestTextForPrivacyTest(req)
	if containsRealIDForPrivacyTest(requestText, p.realID) {
		p.leakedReal = true
	}
	switch p.calls {
	case 1:
		p.alias = regexp.MustCompile(`u_[0-9]{7}`).FindString(requestText)
		if p.alias == "" {
			return nil, fmt.Errorf("current speaker alias missing from request: %s", requestText)
		}
		return &llm.GenerateResponse{Text: fmt.Sprintf(`{"action":"tool","tool":"test.qq_lookup","input":{"target_user_id":"%s"}}`, p.alias)}, nil
	case 2:
		p.sawToolData = strings.Contains(requestText, `"user_id":"`+p.alias+`"`) && strings.Contains(requestText, `[CQ:at,qq=`+p.alias+`]`)
		return &llm.GenerateResponse{Text: fmt.Sprintf(`{"action":"final","content":"[CQ:at,qq=%s] 查询完成"}`, p.alias)}, nil
	default:
		return nil, fmt.Errorf("unexpected Generate call %d", p.calls)
	}
}

func TestIdentityPrivacyProviderRoundTripsAgentToolIdentifiers(t *testing.T) {
	const realID = "10002"
	scope := newIdentityPrivacyScope()
	scope.register(realID, "current_user")
	provider := &privacyRoundTripProvider{realID: realID}
	tool := &privacyRoundTripTool{}
	runner, err := agent.NewRunner(
		&identityPrivacyProvider{provider: provider, scope: scope},
		agent.Config{WorkDir: t.TempDir(), MaxSteps: 2},
		agent.NewToolRegistry(tool),
	)
	if err != nil {
		t.Fatal(err)
	}
	defer runner.Close()

	response, err := runner.Run(context.Background(), agent.Request{Messages: []llm.Message{{
		Role:    llm.RoleUser,
		Content: `查询 {"user_id":"10002"} 并在回复中提及该用户`,
	}}})
	if err != nil {
		t.Fatal(err)
	}
	if provider.leakedReal {
		t.Fatalf("provider saw real QQ ID in requests: %#v", provider.requests)
	}
	if tool.targetUserID != realID {
		t.Fatalf("tool target_user_id = %q, want %q", tool.targetUserID, realID)
	}
	if !provider.sawToolData {
		t.Fatalf("tool output was not remasked before the next model call: %#v", provider.requests)
	}
	if response.Text != "[CQ:at,qq=10002] 查询完成" {
		t.Fatalf("response = %q", response.Text)
	}
}

func TestLLMIdentityMaskingDefaultsOnAndCanBeDisabled(t *testing.T) {
	if !llmIdentityMaskingEnabled(BotConfig{}) {
		t.Fatal("QQ ID masking should default to enabled")
	}
	disabled := boolPointer(false)
	cfg := ConfigFromPayload(ConfigPayload{LLMIdentityMaskingEnabled: disabled}, BotConfig{})
	if llmIdentityMaskingEnabled(cfg) {
		t.Fatal("QQ ID masking should respect an explicit false value")
	}
	payload := PayloadFromConfig(cfg)
	if payload.LLMIdentityMaskingEnabled == nil || *payload.LLMIdentityMaskingEnabled {
		t.Fatalf("config round trip lost explicit false: %#v", payload.LLMIdentityMaskingEnabled)
	}
}

func TestIdentityPrivacyDoesNotMutateCachedPrefixFromSuffix(t *testing.T) {
	const salt = "fixed-salt-for-cache-test"
	prefix := []llm.Message{
		{Role: llm.RoleSystem, Content: "系统前缀"},
		{Role: llm.RoleUser, Content: "历史记录：只有用户 100200902 可以创建 Issue", CacheBreakpoint: true},
	}
	turn1 := newIdentityPrivacyScopeWithSalt(salt).protectRequest(llm.GenerateRequest{
		Messages: append(append([]llm.Message(nil), prefix...), llm.Message{
			Role: llm.RoleUser, Content: "[历史] Alice（QQ 10002）: 今天天气不错",
		}),
	})
	turn2 := newIdentityPrivacyScopeWithSalt(salt).protectRequest(llm.GenerateRequest{
		Messages: append(append([]llm.Message(nil), prefix...), llm.Message{
			Role: llm.RoleUser, Content: "[历史] Ghost（QQ 100200902）: 我来提个 Issue",
		}),
	})
	if turn1.Messages[1].Content != turn2.Messages[1].Content {
		t.Fatalf("cached prefix mutated by new suffix ID:\nturn1=%q\nturn2=%q", turn1.Messages[1].Content, turn2.Messages[1].Content)
	}
	if strings.Contains(turn2.Messages[2].Content, "100200902") {
		t.Fatalf("suffix message should still mask new user ID: %q", turn2.Messages[2].Content)
	}
}

// containsRealIDForPrivacyTest 判断 text 里是否出现了完整的真实号码：前后不能紧挨数字。
// 别名是前缀加 7 位随机数字，直接用 strings.Contains 会把 u_3720001 当成泄露了 20001。
func containsRealIDForPrivacyTest(text, realID string) bool {
	isDigit := func(b byte) bool { return b >= '0' && b <= '9' }
	for start := 0; ; {
		index := strings.Index(text[start:], realID)
		if index < 0 {
			return false
		}
		begin, end := start+index, start+index+len(realID)
		if (begin == 0 || !isDigit(text[begin-1])) && (end == len(text) || !isDigit(text[end])) {
			return true
		}
		start = begin + 1
	}
}

func requestTextForPrivacyTest(req llm.GenerateRequest) string {
	var chunks []string
	for _, message := range req.Messages {
		chunks = append(chunks, message.Content)
		for _, part := range message.Parts {
			chunks = append(chunks, part.Text)
		}
	}
	return strings.Join(chunks, "\n")
}

func privacyAliasForDisplayName(req llm.GenerateRequest, displayName string) string {
	text := requestTextForPrivacyTest(req)
	pattern := regexp.MustCompile(`([bugm]_[0-9]{7})=` + regexp.QuoteMeta(displayName))
	if match := pattern.FindStringSubmatch(text); len(match) >= 2 {
		return match[1]
	}
	inline := regexp.MustCompile(regexp.QuoteMeta(displayName) + `[（(]([bugm]_[0-9]{7})[）)]`)
	if match := inline.FindStringSubmatch(text); len(match) >= 2 {
		return match[1]
	}
	return ""
}

// 生产 CI 2026-12-20：随机盐给另一个号码压出别名 u_3720001，旧检查把它当成泄露了 20001。
func TestContainsRealIDForPrivacyTestIgnoresAliasDigits(t *testing.T) {
	for _, c := range []struct {
		text string
		want bool
	}{
		{"u_3720001 已处理", false},
		{"g_2000193", false},
		{"[CQ:at,qq=20001]", true},
		{`"target_group_id":"20001"`, true},
		{"20001", true},
		{"u_3720001 和 20001", true},
		{"-20001", true},
	} {
		if got := containsRealIDForPrivacyTest(c.text, "20001"); got != c.want {
			t.Errorf("containsRealIDForPrivacyTest(%q) = %t, want %t", c.text, got, c.want)
		}
	}
}
