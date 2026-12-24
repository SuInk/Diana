// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"

	"github.com/SuInk/diana/internal/secretmask"
	"github.com/SuInk/diana/model/agent"
	"github.com/SuInk/diana/model/llm"
)

// 密钥用拼接造出来，免得仓库里出现能被密钥扫描当真的整串；证件号、卡号、手机号
// 都是按校验规则合成的。
var (
	testSecretKey = "sk-" + "proj-" + strings.Repeat("Ab3_xY9-", 19) + "upkA"
	testIDCard    = "110105199003071239"
	testPhone     = "13912340000"
	// 以下银行卡号均按 BIN 与 Luhn 规则算法合成，不对应任何真实卡片。
	testMastercard2Series = "2221000000000009"
	testAmexGrouped       = "3782 820000 00008"
	testUnionPay19Grouped = "6222 0200 0000 0000 000"
	testUnionPay81        = "8100000000000002"
	testDiners14          = "36000000000008"
	testMaestro16         = "5018000000000009"
	testNonBINOrder16     = "5900000000000000" // 满足 Luhn 但不属于任何卡组织 BIN
)

// recordingSecretProvider 记下发给模型的请求，并把请求里的第一个占位符抄进回复，
// 模拟模型照抄占位符调用工具。
type recordingSecretProvider struct {
	requests []llm.GenerateRequest
	reply    func(request string) *llm.GenerateResponse
}

func (p *recordingSecretProvider) Generate(_ context.Context, req llm.GenerateRequest) (*llm.GenerateResponse, error) {
	p.requests = append(p.requests, req)
	var all strings.Builder
	for _, message := range req.Messages {
		all.WriteString(message.Content)
		all.WriteString("\n")
	}
	return p.reply(all.String()), nil
}

func newTestSecretPrivacyProvider(inner LLMProvider) *secretPrivacyProvider {
	return &secretPrivacyProvider{provider: inner, salt: "test-salt", known: &secretContextRegistry{}, policy: defaultSecretPrivacyPolicy()}
}

// 线上：模型第二次重抄 164 位密钥时漏了一个字符，接口回 401。换成占位符后模型只抄
// 占位符，执行前换回的必须是完整原文；回复正文里只给掩码。
func TestSecretPrivacyRestoresExactValueForToolsAndMasksReply(t *testing.T) {
	inner := &recordingSecretProvider{reply: func(request string) *llm.GenerateResponse {
		placeholder := secretmask.PlaceholderPattern.FindString(request)
		return &llm.GenerateResponse{
			Text: "已用 " + placeholder + " 测试",
			ToolCalls: []llm.ToolCall{{
				ID:   "call-1",
				Name: "host_access",
				Arguments: map[string]any{
					"command": "/usr/bin/curl",
					"args":    []any{"-H", "Authorization: Bearer " + placeholder, "https://api.openai.com/v1/models"},
				},
			}},
		}
	}}
	provider := newTestSecretPrivacyProvider(inner)
	response, err := provider.Generate(context.Background(), llm.GenerateRequest{Messages: []llm.Message{
		{Role: llm.RoleSystem, Content: "你是助手"},
		{Role: llm.RoleUser, Content: testSecretKey + " 帮忙测试下这个 apikey"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	sent := inner.requests[0]
	for _, message := range sent.Messages {
		if strings.Contains(message.Content, testSecretKey) {
			t.Fatalf("key reached the model: %q", message.Content)
		}
	}
	if !strings.Contains(sent.Messages[0].Content, "【敏感信息隐私代理】") {
		t.Fatalf("privacy prompt missing from system message: %q", sent.Messages[0].Content)
	}
	args := response.ToolCalls[0].Arguments["args"].([]any)
	if args[1] != "Authorization: Bearer "+testSecretKey {
		t.Fatalf("tool argument not restored to the exact key: %q", args[1])
	}
	if strings.Contains(response.Text, testSecretKey) || !strings.Contains(response.Text, secretmask.Mask(testSecretKey)) {
		t.Fatalf("reply should carry the masked key only: %q", response.Text)
	}
}

// 同一个值换哪都是同一个占位符，历史逐字不变，前缀缓存才能命中。
func TestSecretPrivacyPlaceholderIsStable(t *testing.T) {
	first := newSecretPrivacyScope("test-salt", nil).protectText("key " + testSecretKey)
	second := newSecretPrivacyScope("test-salt", nil).protectText("又发了一次 " + testSecretKey)
	placeholder := secretmask.PlaceholderPattern.FindString(first)
	if placeholder == "" || !strings.Contains(second, placeholder) {
		t.Fatalf("placeholder changed between scopes: %q vs %q", first, second)
	}
	if !strings.HasPrefix(placeholder, secretmask.PlaceholderPrefix+"openai_api_key_") {
		t.Fatalf("unexpected placeholder %q", placeholder)
	}
}

func TestSecretPrivacyFindsPersonalDataAndSkipsLookalikes(t *testing.T) {
	scope := newSecretPrivacyScope("test-salt", nil)
	text := strings.Join([]string{
		"身份证 " + testIDCard,
		"身份证4开头 440304200111294567",
		"卡号 6222 0210 0000 0005",
		"万事达2段 " + testMastercard2Series,
		"运通 " + testAmexGrouped,
		"银联19 " + testUnionPay19Grouped,
		"银联81 " + testUnionPay81,
		"大来 " + testDiners14,
		"Maestro " + testMaestro16,
		"电话 " + testPhone,
		"邮箱 alice.w@mail.test.cn",
		// 下面这些不该换。
		"订单 110105199003071230",   // 校验位不对
		"卡 6222021000000006",      // Luhn 不过
		"单号 " + testNonBINOrder16, // 过 Luhn 但非卡组织 BIN
		"max_tokens: 4096",
		"git@github.com:SuInk/diana.git",
		"群 1234567890",
	}, "\n")
	protected := scope.protectText(text)
	for _, kind := range []string{"id_card", "bank_card", "phone", "email"} {
		if !strings.Contains(protected, secretmask.PlaceholderPrefix+kind+"_") {
			t.Errorf("%s not masked:\n%s", kind, protected)
		}
	}
	for _, hidden := range []string{
		testIDCard, "440304200111294567",
		"6222 0210 0000 0005", testMastercard2Series, testAmexGrouped,
		testUnionPay19Grouped, testUnionPay81, testDiners14, testMaestro16,
		testPhone, "alice.w@mail.test.cn",
	} {
		if strings.Contains(protected, hidden) {
			t.Errorf("%q should be masked:\n%s", hidden, protected)
		}
	}
	if restored := scope.restoreForReply(protected); restored != text {
		t.Errorf("personal data should round-trip in reply:\ngot:\n%s\nwant:\n%s", restored, text)
	}
	for _, keep := range []string{"110105199003071230", "6222021000000006", testNonBINOrder16, "max_tokens: 4096", "git@github.com", "1234567890"} {
		if !strings.Contains(protected, keep) {
			t.Errorf("%q should stay as written:\n%s", keep, protected)
		}
	}
}

// 「密码是 xxx」只能靠上下文认出来；同一个值出现在别处（工具输出、下一条命令）
// 也得换成同一个占位符。
func TestSecretPrivacyMasksContextSecretEverywhereInRequest(t *testing.T) {
	scope := newSecretPrivacyScope("test-salt", &secretContextRegistry{})
	protected := scope.protectRequest(llm.GenerateRequest{Messages: []llm.Message{
		{Role: llm.RoleUser, Content: "数据库密码是 Hunter2pass"},
		{Role: llm.RoleTool, Content: "mysql -pHunter2pass 连接成功；Hunter2pass"},
	}})
	for _, message := range protected.Messages {
		if strings.Contains(message.Content, "Hunter2pass ") || strings.HasSuffix(message.Content, "Hunter2pass") {
			t.Fatalf("context secret leaked: %q", message.Content)
		}
	}
	// 进程级名单记住了它：下一次请求里它单独出现也认得。
	next := newSecretPrivacyScope("test-salt", scope.known).protectText("结果：Hunter2pass")
	if strings.Contains(next, "Hunter2pass") {
		t.Fatalf("remembered secret not masked in a later request: %q", next)
	}
}

// Agent 回放上一轮的工具调用时，参数已经换回了原值，重新发给模型前要再换回去。
func TestSecretPrivacyRemasksReplayedToolCalls(t *testing.T) {
	scope := newSecretPrivacyScope("test-salt", nil)
	protected := scope.protectRequest(llm.GenerateRequest{Messages: []llm.Message{{
		Role: llm.RoleAssistant,
		ToolCalls: []llm.ToolCall{{ID: "call-1", Name: "host_access", Arguments: map[string]any{
			"args": []any{"-H", "Authorization: Bearer " + testSecretKey},
		}}},
	}}})
	arg := protected.Messages[1].ToolCalls[0].Arguments["args"].([]any)[1].(string)
	if strings.Contains(arg, testSecretKey) || !secretmask.PlaceholderPattern.MatchString(arg) {
		t.Fatalf("replayed tool call not masked: %q", arg)
	}
}

// 说给人看的话：个人信息不管从哪来都给原文（联网搜到的电话、记忆里的号码以前被打成
// 138****1234），密钥只给掩码；send 工具的参数按回复处理，其余工具一律换回原值。
func TestSecretPrivacyReplyRestoresPersonalDataAndMasksSecrets(t *testing.T) {
	scope := newSecretPrivacyScope("test-salt", nil)
	protected := scope.protectText("搜到 " + testPhone + "，记忆里 " + testIDCard + "，密钥 " + testSecretKey)
	reply := scope.restoreForReply(protected)
	if !strings.Contains(reply, testPhone) || !strings.Contains(reply, testIDCard) {
		t.Fatalf("personal data should be restored: %q", reply)
	}
	if strings.Contains(reply, testSecretKey) || !strings.Contains(reply, secretmask.Mask(testSecretKey)) {
		t.Fatalf("secret should be masked: %q", reply)
	}
	calls := scope.restoreToolCalls([]llm.ToolCall{
		{Name: agent.FinalizeToolName, Arguments: map[string]any{"text": protected}},
		{Name: "reminder", Arguments: map[string]any{"note": protected}},
	})
	if text := calls[0].Arguments["text"].(string); strings.Contains(text, testSecretKey) || !strings.Contains(text, testPhone) {
		t.Fatalf("send text should follow the reply policy: %q", text)
	}
	if note := calls[1].Arguments["note"].(string); !strings.Contains(note, testSecretKey) || !strings.Contains(note, testIDCard) {
		t.Fatalf("other tools get the original value: %q", note)
	}
}

func TestMaskSecretsForTraceUsesModelPlaceholders(t *testing.T) {
	runtime := NewRuntime(
		BotConfig{LLMSecretMaskingEnabled: boolPointer(true)},
		nilChannel{}, NewPluginManager(), nil, nil, nil,
		func() (LLMProvider, error) { return &sequenceLLMProvider{}, nil },
	)
	input, output := runtime.maskSecretsForTrace(context.Background(),
		map[string]any{"args": []any{"-H", "Authorization: Bearer " + testSecretKey}},
		"HTTP 200 for "+testSecretKey,
	)
	arg := input["args"].([]any)[1].(string)
	if strings.Contains(arg, testSecretKey) || strings.Contains(output, testSecretKey) {
		t.Fatalf("trace kept the key: %q / %q", arg, output)
	}
	if !strings.HasPrefix(arg, "Authorization: Bearer "+secretmask.PlaceholderPrefix+"openai_api_key_") {
		t.Fatalf("auth scheme should stay readable: %q", arg)
	}
	if secretmask.PlaceholderPattern.FindString(arg) != secretmask.PlaceholderPattern.FindString(output) {
		t.Fatalf("trace placeholders differ: %q / %q", arg, output)
	}
}

// 记忆提取这类输出要存起来再用，换回原值；按回复规则给掩码的话，记忆里存的就是
// sk-p****upkA，以后要用这个密钥时还原不出来。
func TestSecretPrivacyDataPurposeRestoresFullText(t *testing.T) {
	inner := &recordingSecretProvider{reply: func(request string) *llm.GenerateResponse {
		return &llm.GenerateResponse{Text: "用户的密钥是 " + secretmask.PlaceholderPattern.FindString(request)}
	}}
	provider := newTestSecretPrivacyProvider(inner)
	ctx := withLLMUsagePurpose(withLLMUsageContext(context.Background(), MessageEvent{}), PurposeMemoryExtract)
	response, err := provider.Generate(ctx, llm.GenerateRequest{Messages: []llm.Message{{Role: llm.RoleUser, Content: "我的密钥 " + testSecretKey}}})
	if err != nil {
		t.Fatal(err)
	}
	if response.Text != "用户的密钥是 "+testSecretKey {
		t.Fatalf("memory output should keep the original value: %q", response.Text)
	}
}

// api_key=sk-… 这一段同时被键值规则和令牌规则认出来；类别必须每次一样，不然占位符
// 跟着变，历史缓存就断了。逗号隔开的两个证件号都要认出来。
func TestSecretPrivacyKindIsDeterministicAndAdjacentValuesFound(t *testing.T) {
	text := "api_key=" + testSecretKey + "\n证件 " + testIDCard + ",440304200111294567"
	want := newSecretPrivacyScope("test-salt", nil).protectText(text)
	for i := 0; i < 20; i++ {
		if got := newSecretPrivacyScope("test-salt", nil).protectText(text); got != want {
			t.Fatalf("placeholders changed between runs:\n%s\n%s", want, got)
		}
	}
	if !strings.Contains(want, secretmask.PlaceholderPrefix+"openai_api_key_") {
		t.Fatalf("token should keep its own kind: %q", want)
	}
	if strings.Contains(want, testIDCard) || strings.Contains(want, "440304200111294567") {
		t.Fatalf("adjacent id cards not both masked: %q", want)
	}
}

// 线上事故：`"sent":"…token:","remaining":2,"message":"已经发出去了"` 被中文口令规则跨引号截出
// `,"remaining":2,"message":` 记入全局密码表，导致之后每次 send 工具结果 JSON 都被替换成坏串。
func TestSecretPrivacyDoesNotCaptureJSONFragmentsAsContextSecrets(t *testing.T) {
	registry := &secretContextRegistry{}
	scope := newSecretPrivacyScope("test-salt", registry)
	poisonCandidate := `{"ok":true,"sent":"看下token:","remaining":2,"message":"已经发出去了，对方看得到。"}`
	protected := scope.protectRequest(llm.GenerateRequest{Messages: []llm.Message{
		{Role: llm.RoleTool, Content: poisonCandidate},
	}})
	if got := protected.Messages[1].Content; got != poisonCandidate {
		t.Fatalf("JSON tool output was corrupted: %q", got)
	}
	if remembered := registry.snapshot(); len(remembered) != 0 {
		t.Fatalf("JSON fragment leaked into global secret registry: %#v", remembered)
	}
	laterJSON := `{"ok":true,"sent":"看下记录 别真是Blonde（","remaining":2,"message":"已经发出去了，对方看得到。"}`
	if got := newSecretPrivacyScope("test-salt", registry).protectText(laterJSON); got != laterJSON {
		t.Fatalf("subsequent interim JSON corrupted: %q", got)
	}
}

func TestPrivacyPromptsAppendToLastLeadingSystemKeepingPersonaFirst(t *testing.T) {
	idScope := newIdentityPrivacyScope()
	secScope := newSecretPrivacyScope("salt", nil)
	req := llm.GenerateRequest{Messages: []llm.Message{
		{Role: llm.RoleSystem, Content: "# 内置默认\n你是 Diana"},
		{Role: llm.RoleSystem, Content: "你是 Diana 的内置 Agent"},
		{Role: llm.RoleUser, Content: "你好"},
	}}
	req = idScope.protectRequest(req)
	req = secScope.protectRequest(req)
	if !strings.HasPrefix(req.Messages[0].Content, "# 内置默认") {
		t.Fatalf("persona displaced from top of Messages[0]: %q", req.Messages[0].Content)
	}
	if strings.Contains(req.Messages[0].Content, "隐私代理") {
		t.Fatalf("privacy prompt leaked into persona message: %q", req.Messages[0].Content)
	}
	if !strings.Contains(req.Messages[1].Content, "【会话标识隐私代理】") || !strings.Contains(req.Messages[1].Content, "【敏感信息隐私代理】") {
		t.Fatalf("privacy prompts missing from trailing leading system message: %q", req.Messages[1].Content)
	}
}

func TestSecretPrivacyPolicySplitsSecretsAndPersonalInfoSwitches(t *testing.T) {
	sample := strings.Join([]string{
		"密钥 " + testSecretKey,
		"数据库密码是 Hunter2pass",
		"身份证 " + testIDCard,
		"银行卡 6222 0210 0000 0005",
		"手机 " + testPhone,
		"邮箱 alice.w@mail.test.cn",
	}, "\n")

	t.Run("only secrets enabled", func(t *testing.T) {
		cfg := BotConfig{
			LLMSecretMaskingEnabled:       boolPointer(true),
			LLMPersonalInfoMaskingEnabled: boolPointer(false),
		}
		inner := &recordingSecretProvider{reply: func(request string) *llm.GenerateResponse {
			return &llm.GenerateResponse{Text: "ok"}
		}}
		runtime := NewRuntime(cfg, nilChannel{}, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) {
			return inner, nil
		})
		wrapped := runtime.wrapLLMProviderForContext(context.Background(), inner)
		if _, err := wrapped.Generate(context.Background(), llm.GenerateRequest{Messages: []llm.Message{
			{Role: llm.RoleSystem, Content: "你是助手"},
			{Role: llm.RoleUser, Content: sample},
		}}); err != nil {
			t.Fatal(err)
		}
		sent := inner.requests[0]
		sys := sent.Messages[0].Content
		if !strings.Contains(sys, "密钥和凭据已换成") || strings.Contains(sys, "个人信息") {
			t.Fatalf("unexpected compact notice for secrets-only mode: %q", sys)
		}
		fullScope := newSecretPrivacyScopeWithPolicy("test-salt", nil, llmSecretPrivacyPolicy(cfg))
		fullProtected := fullScope.protectRequest(llm.GenerateRequest{Messages: []llm.Message{
			{Role: llm.RoleSystem, Content: "你是助手"},
			{Role: llm.RoleUser, Content: sample},
		}})
		fullSys := fullProtected.Messages[0].Content
		if !strings.Contains(fullSys, "密钥、令牌、密码") || strings.Contains(fullSys, "手机号") || strings.Contains(fullSys, "邮箱") {
			t.Fatalf("unexpected full system notice for secrets-only mode: %q", fullSys)
		}
		if !strings.Contains(fullSys, "密钥只会显示成掩码") {
			t.Fatalf("secrets-only contract should still keep mask warning: %q", fullSys)
		}
		userMsg := sent.Messages[1].Content
		if strings.Contains(userMsg, testSecretKey) || strings.Contains(userMsg, "Hunter2pass") {
			t.Fatalf("secrets should be masked: %q", userMsg)
		}
		for _, kept := range []string{testIDCard, "6222 0210 0000 0005", testPhone, "alice.w@mail.test.cn"} {
			if !strings.Contains(userMsg, kept) {
				t.Fatalf("personal info %q should remain plain when personal toggle is off:\n%s", kept, userMsg)
			}
		}
	})

	t.Run("only personal info enabled", func(t *testing.T) {
		cfg := BotConfig{
			LLMSecretMaskingEnabled:       boolPointer(false),
			LLMPersonalInfoMaskingEnabled: boolPointer(true),
		}
		registry := &secretContextRegistry{}
		policy := llmSecretPrivacyPolicy(cfg)
		scope := newSecretPrivacyScopeWithPolicy("test-salt", registry, policy)
		protected := scope.protectRequest(llm.GenerateRequest{Messages: []llm.Message{
			{Role: llm.RoleSystem, Content: "你是助手"},
			{Role: llm.RoleUser, Content: sample},
		}})
		sys := protected.Messages[0].Content
		if strings.Contains(sys, "密钥、令牌、密码") || strings.Contains(sys, "密钥只会显示成掩码") {
			t.Fatalf("personal-only notice should not mention secret masking: %q", sys)
		}
		if !strings.Contains(sys, "身份证号、银行卡号、手机号和邮箱") {
			t.Fatalf("personal-only notice missing expected categories: %q", sys)
		}
		userMsg := protected.Messages[1].Content
		if !strings.Contains(userMsg, testSecretKey) || !strings.Contains(userMsg, "Hunter2pass") {
			t.Fatalf("secrets should stay plain when secret toggle is off:\n%s", userMsg)
		}
		if len(registry.snapshot()) != 0 {
			t.Fatalf("secret context registry must stay empty when secret toggle is off: %#v", registry.snapshot())
		}
		for _, masked := range []string{testIDCard, "6222 0210 0000 0005", testPhone, "alice.w@mail.test.cn"} {
			if strings.Contains(userMsg, masked) {
				t.Fatalf("personal info %q should be masked:\n%s", masked, userMsg)
			}
		}
	})

	t.Run("granular personal info toggles", func(t *testing.T) {
		cases := []struct {
			name   string
			mutate func(*BotConfig)
			kept   string
			masked []string
		}{
			{
				name:   "disable id_card only",
				mutate: func(c *BotConfig) { c.LLMIDCardMaskingEnabled = boolPointer(false) },
				kept:   testIDCard,
				masked: []string{"6222 0210 0000 0005", testPhone, "alice.w@mail.test.cn"},
			},
			{
				name:   "disable bank_card only",
				mutate: func(c *BotConfig) { c.LLMBankCardMaskingEnabled = boolPointer(false) },
				kept:   "6222 0210 0000 0005",
				masked: []string{testIDCard, testPhone, "alice.w@mail.test.cn"},
			},
			{
				name:   "disable phone only",
				mutate: func(c *BotConfig) { c.LLMPhoneMaskingEnabled = boolPointer(false) },
				kept:   testPhone,
				masked: []string{testIDCard, "6222 0210 0000 0005", "alice.w@mail.test.cn"},
			},
			{
				name:   "disable email only",
				mutate: func(c *BotConfig) { c.LLMEmailMaskingEnabled = boolPointer(false) },
				kept:   "alice.w@mail.test.cn",
				masked: []string{testIDCard, "6222 0210 0000 0005", testPhone},
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				cfg := BotConfig{
					LLMSecretMaskingEnabled:       boolPointer(false),
					LLMPersonalInfoMaskingEnabled: boolPointer(true),
				}
				tc.mutate(&cfg)
				out := newSecretPrivacyScopeWithPolicy("test-salt", nil, llmSecretPrivacyPolicy(cfg)).protectText(sample)
				if !strings.Contains(out, tc.kept) {
					t.Fatalf("expected %q to stay plain, got:\n%s", tc.kept, out)
				}
				for _, item := range tc.masked {
					if strings.Contains(out, item) {
						t.Fatalf("expected %q to be masked, got:\n%s", item, out)
					}
				}
			})
		}
	})

	t.Run("all sub-toggles off skips privacy proxy", func(t *testing.T) {
		cfg := BotConfig{
			LLMIdentityMaskingEnabled:     boolPointer(false),
			LLMSecretMaskingEnabled:       boolPointer(false),
			LLMPersonalInfoMaskingEnabled: boolPointer(true),
			LLMIDCardMaskingEnabled:       boolPointer(false),
			LLMBankCardMaskingEnabled:     boolPointer(false),
			LLMPhoneMaskingEnabled:        boolPointer(false),
			LLMEmailMaskingEnabled:        boolPointer(false),
		}
		inner := &recordingSecretProvider{reply: func(request string) *llm.GenerateResponse {
			return &llm.GenerateResponse{Text: "done"}
		}}
		runtime := NewRuntime(cfg, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
		wrapped := runtime.wrapLLMProviderForContext(context.Background(), inner)
		if _, err := wrapped.Generate(context.Background(), llm.GenerateRequest{Messages: []llm.Message{
			{Role: llm.RoleSystem, Content: "你是助手"},
			{Role: llm.RoleUser, Content: sample},
		}}); err != nil {
			t.Fatal(err)
		}
		sent := inner.requests[0]
		if strings.Contains(sent.Messages[0].Content, "隐私代理") {
			t.Fatalf("privacy prompt should not be injected when all switches are effectively off: %q", sent.Messages[0].Content)
		}
		if sent.Messages[1].Content != sample {
			t.Fatalf("message should pass through untouched when all switches are effectively off")
		}
	})
}

func TestSecretPrivacyPartialNotice(t *testing.T) {
	scope := newSecretPrivacyScopeWithPolicy("test", nil, secretPrivacyPolicy{phone: true})
	for _, compact := range []bool{true, false} {
		scope.compactNotice = compact
		scope.overrides = nil
		notice := scope.privacyNotice()
		if !strings.Contains(notice, "手机号") || strings.Contains(notice, "邮箱") || strings.Contains(notice, "密钥") {
			t.Fatalf("wrong categories for compact=%v: %s", compact, notice)
		}
		scope.overrides = PromptOverrides{"reply.secret_privacy.format": "自定义格式"}
		if got := scope.privacyNotice(); !strings.Contains(got, "手机号") || !strings.HasSuffix(got, "自定义格式") {
			t.Fatalf("format override lost: %s", got)
		}
		scope.overrides = PromptOverrides{"reply.secret_privacy": "自定义正文"}
		if got := scope.privacyNotice(); got != "自定义正文"+llmSecretPrivacyToolRule {
			t.Fatalf("unexpected contract: %s", got)
		}
	}
}

func TestSecretPrivacyToolHistoryAlwaysMasked(t *testing.T) {
	for _, cfg := range []BotConfig{
		{LLMPhoneMaskingEnabled: boolPointer(false), LLMEmailMaskingEnabled: boolPointer(false)},
		{LLMSecretMaskingEnabled: boolPointer(false), LLMPersonalInfoMaskingEnabled: boolPointer(false)},
	} {
		r := NewRuntime(cfg, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
		logs := &captureAppLogs{}
		r.SetAppLogWriter(logs)
		store := &taskLookupStore{}
		r.SetMessageHistoryStore(store)
		event := MessageEvent{Kind: EventKindGroup, GroupID: "101", UserID: "201", MessageID: "m1"}
		ctx := r.withDebugTraceContext(t.Context(), event)
		email := "alice@mail.test.cn"
		input := map[string]any{"prompt": strings.Join([]string{testPhone, email, testSecretKey}, " ")}
		r.agentRunObserver(event)(ctx, agent.RunEvent{
			Phase: agent.RunPhaseToolCompleted, Tool: dianaImageToolName,
			ToolInput: input, ToolOutput: email, Error: "error " + testPhone,
		})
		event.UserID = "202"
		result := listToolCalls(t, r, event, map[string]any{})
		if len(result.Calls) != 1 || !strings.Contains(string(result.Calls[0].Input), "pv_phone_") {
			t.Fatalf("expected masked history: %#v", result.Calls)
		}
		data, err := json.Marshal([]any{store.calls, logs.entriesSnapshot(), result})
		if err != nil {
			t.Fatal(err)
		}
		for _, raw := range []string{testPhone, email, testSecretKey} {
			if strings.Contains(string(data), raw) {
				t.Fatal("sensitive value in tool history or logs")
			}
		}
	}
}

func TestSecretPrivacyConfigCompatibility(t *testing.T) {
	// 旧配置关闭密钥脱敏时，未指定的个人信息开关也默认关闭。
	legacyOff := BotConfig{LLMSecretMaskingEnabled: boolPointer(false)}.WithDefaults()
	if boolValue(legacyOff.LLMPersonalInfoMaskingEnabled, true) {
		t.Fatalf("legacy disabled secret masking should default personal info masking to false")
	}
	snapLegacy := dianaBotConfigFromConfig(legacyOff)
	if snapLegacy.LLMSecretMaskingEnabled || snapLegacy.LLMPersonalInfoMaskingEnabled ||
		snapLegacy.LLMIDCardMaskingEnabled || snapLegacy.LLMBankCardMaskingEnabled ||
		snapLegacy.LLMPhoneMaskingEnabled || snapLegacy.LLMEmailMaskingEnabled {
		t.Fatalf("snapshot should reflect disabled personal info sub-fields when master is off: %+v", snapLegacy)
	}

	// 显式打开个人信息并关闭部分子项，经 Payload 往返不丢失
	payload := ConfigPayload{
		LLMSecretMaskingEnabled:       boolPointer(false),
		LLMPersonalInfoMaskingEnabled: boolPointer(true),
		LLMIDCardMaskingEnabled:       boolPointer(true),
		LLMBankCardMaskingEnabled:     boolPointer(false),
		LLMPhoneMaskingEnabled:        boolPointer(true),
		LLMEmailMaskingEnabled:        boolPointer(false),
	}
	cfg := ConfigFromPayload(payload, BotConfig{})
	roundTrip := PayloadFromConfig(cfg)
	if roundTrip.LLMSecretMaskingEnabled == nil || *roundTrip.LLMSecretMaskingEnabled {
		t.Fatalf("LLMSecretMaskingEnabled explicit false lost: %#v", roundTrip.LLMSecretMaskingEnabled)
	}
	if roundTrip.LLMPersonalInfoMaskingEnabled == nil || !*roundTrip.LLMPersonalInfoMaskingEnabled {
		t.Fatalf("LLMPersonalInfoMaskingEnabled explicit true lost: %#v", roundTrip.LLMPersonalInfoMaskingEnabled)
	}
	if roundTrip.LLMBankCardMaskingEnabled == nil || *roundTrip.LLMBankCardMaskingEnabled {
		t.Fatalf("LLMBankCardMaskingEnabled explicit false lost: %#v", roundTrip.LLMBankCardMaskingEnabled)
	}
	if roundTrip.LLMEmailMaskingEnabled == nil || *roundTrip.LLMEmailMaskingEnabled {
		t.Fatalf("LLMEmailMaskingEnabled explicit false lost: %#v", roundTrip.LLMEmailMaskingEnabled)
	}
	snap := dianaBotConfigFromConfig(cfg)
	if snap.LLMSecretMaskingEnabled || !snap.LLMPersonalInfoMaskingEnabled ||
		!snap.LLMIDCardMaskingEnabled || snap.LLMBankCardMaskingEnabled ||
		!snap.LLMPhoneMaskingEnabled || snap.LLMEmailMaskingEnabled {
		t.Fatalf("unexpected snapshot state: %+v", snap)
	}
}

// 群友发来 Bearer JWT，占位符写成 api_key，模型就说「一个点都没有，不是 JWT」。完整的
// 和被历史截短的都要写明是 jwt；原文仍不给模型，工具拿原值，回复只给掩码。
func TestSecretPrivacyLabelsJWT(t *testing.T) {
	segment := func(text string) string { return base64.RawURLEncoding.EncodeToString([]byte(text)) }
	jwt := segment(`{"alg":"HS256","typ":"JWT"}`) + "." + segment(`{"sub":"demo","name":"tester"}`) + "." + strings.Repeat("s", 43)
	for _, value := range []string{jwt, jwt[:len(jwt)-50]} {
		scope := newSecretPrivacyScope("test-salt", &secretContextRegistry{})
		protected := scope.protectRequest(llm.GenerateRequest{Messages: []llm.Message{
			{Role: llm.RoleUser, Content: "网关报 401：\nBearer " + value},
		}}).Messages[1].Content
		if strings.Contains(protected, "eyJ") || !strings.Contains(protected, "Bearer "+secretmask.PlaceholderPrefix+"jwt_") {
			t.Fatalf("JWT 没换成 jwt 占位符：%q", protected)
		}
		if got := scope.restoreForTool(protected); !strings.HasSuffix(got, "Bearer "+value) {
			t.Fatalf("工具参数没换回原值：%q", got)
		}
		if got := scope.restoreForReply(protected); strings.Contains(got, value) || !strings.Contains(got, secretmask.Mask(value)) {
			t.Fatalf("回复应只给掩码：%q", got)
		}
	}
}
