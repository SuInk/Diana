package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/SuInk/diana/model/llm"
)

func TestParseProactiveReplyQualityDecision(t *testing.T) {
	decision, ok := parseProactiveReplyQualityDecision("```json\n{\"send_confidence\":0.96,\"reason\":\"直接回答\"}\n```")
	if !ok || decision.Confidence != 0.96 || decision.Reason != "直接回答" {
		t.Fatalf("decision = %#v, ok = %v", decision, ok)
	}
	if _, ok := parseProactiveReplyQualityDecision(`{"send_confidence":1.2}`); ok {
		t.Fatal("out-of-range confidence should be rejected")
	}
}

func TestJudgeProactiveReplyQualityIgnoresLowConfidence(t *testing.T) {
	provider := &qualityTestProvider{reply: `{"send_confidence":0.72,"reason":"回答方向不够确定"}`}
	runtime := NewRuntime(BotConfig{
		BotAccount:              "42",
		ProactiveReplyThreshold: 0.9,
	}, nilChannel{}, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) {
		return provider, nil
	})
	err := runtime.judgeProactiveReplyQuality(context.Background(), MessageEvent{Kind: EventKindGroup, GroupID: "g", UserID: "u"}, "这个怎么处理？", "可以试试看。", runtime.ProfileConfig(""))
	if err != nil {
		t.Fatalf("accuracy confidence should not block sending: %v", err)
	}
}

func TestJudgeProactiveReplyQualityAllowsQualifiedReply(t *testing.T) {
	provider := &qualityTestProvider{reply: `{"send_confidence":0.95,"reason":"回答直接且有依据"}`}
	runtime := NewRuntime(BotConfig{
		BotAccount:               "42",
		ProactiveReplyThreshold:  0.9,
		ReplySafetyMasterEnabled: boolPointer(true),
	}, nilChannel{}, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) {
		return provider, nil
	})
	if err := runtime.judgeProactiveReplyQuality(context.Background(), MessageEvent{Kind: EventKindGroup, GroupID: "g", UserID: "u"}, "这个怎么处理？", "先检查错误日志。", runtime.ProfileConfig("")); err != nil {
		t.Fatalf("qualified reply rejected: %v", err)
	}
	if len(provider.requests) != 1 || len(provider.requests[0].Messages) != 2 {
		t.Fatalf("quality request = %#v", provider.requests)
	}
	if !strings.Contains(provider.requests[0].Messages[1].Content, "candidate_reply") {
		t.Fatalf("quality payload missing candidate reply: %q", provider.requests[0].Messages[1].Content)
	}
}

type qualityTestProvider struct {
	mu       sync.Mutex
	reply    string
	requests []llm.GenerateRequest
}

func (p *qualityTestProvider) Generate(_ context.Context, req llm.GenerateRequest) (*llm.GenerateResponse, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.requests = append(p.requests, req)
	return &llm.GenerateResponse{Provider: llm.ProviderOpenAICompatible, Model: "test", Text: p.reply}, nil
}

func TestNormalizeReplyTruncatesAtSentenceBoundary(t *testing.T) {
	first := strings.Repeat("甲", 19) + "。"
	reply := first + strings.Repeat("乙", 30) + "。"
	got := normalizeReply(reply, 30)
	// 这条测的是「在句尾收束而不是硬切」；自然句号应当保留。
	if want := first; got != want {
		t.Fatalf("reply = %q, want %q", got, want)
	}
	if strings.HasSuffix(got, "...") {
		t.Fatalf("boundary truncation should not append an ellipsis: %q", got)
	}
	// 保留句号后，截断结果应当就是原回复的完整前缀。
	if !strings.HasPrefix(reply, got) {
		t.Fatalf("reply was cut mid-sentence: %q", got)
	}
	if len([]rune(got)) > 30 {
		t.Fatalf("reply exceeds the limit: %q", got)
	}
}

func TestNormalizeReplyFallsBackToHardTruncation(t *testing.T) {
	reply := strings.Repeat("字", 100)
	got := normalizeReply(reply, 20)
	if !strings.HasSuffix(got, "...") {
		t.Fatalf("reply without any sentence boundary should keep the ellipsis: %q", got)
	}
}

// 审核器拿不到群聊历史,却被要求判断「有没有依据」——线上真实误杀:群里问
// 「评价一下群友的 gay 度」,回复按前面的发言逐个点评,审核器看不到那些发言,
// 就以「原消息未提供群友名单」为由拒发。提示词必须把事实核查明确划出职责,
// 只留下看得见的表达维度。
func TestProactiveReplyQualityPromptOmitsAccuracyChecks(t *testing.T) {
	prompt := proactiveReplyQualityPrompt
	for _, must := range []string{"准确与否、答没答对题都不归你管", "账号安全", "拒答"} {
		if !strings.Contains(prompt, must) {
			t.Fatalf("提示词缺少 %q", must)
		}
	}
	for _, forbidden := range []string{"是否答非所问", "明确矛盾", "被截断", "accuracy_issue"} {
		if strings.Contains(prompt, forbidden) {
			t.Fatalf("提示词仍包含已移除的准确度判断 %q", forbidden)
		}
	}
}

func TestReplyAuditReceivesImageDescriptionWithoutFabricatingUserText(t *testing.T) {
	for _, source := range []string{"current_recognition", "cached_description", "missing"} {
		t.Run(source, func(t *testing.T) {
			provider := &qualityTestProvider{reply: `{"send_confidence":0.98,"account_safe":true}`}
			rt := NewRuntime(BotConfig{}, nilChannel{}, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) { return provider, nil })
			event := MessageEvent{Kind: EventKindGroup, RawMessage: "[CQ:image,file=tea.jpg]", Segments: []MessageSegment{{Type: "image", Data: map[string]string{}}}}
			description := "画面是一包茶，包装文字为四川藏茶"
			if source == "current_recognition" {
				event.replyAuditImageContext = description
			} else if source == "cached_description" {
				event.Segments[0].Data[recallImageDescriptionKey] = description
			}
			candidate := "这是一款黑茶"
			if _, err := rt.runReplyAudit(context.Background(), event, "", candidate, rt.ProfileConfig(""), botReplyLoopEvidence{}, replyAuditNeed{AccountSafety: true}); err != nil {
				t.Fatal(err)
			}
			if len(provider.requests) != 1 {
				t.Fatal("audit triggered additional recognition calls")
			}
			var payload struct {
				Original  string   `json:"original_message"`
				Available bool     `json:"original_text_available"`
				Media     []string `json:"original_media_types"`
				Context   string   `json:"image_context"`
				Candidate string   `json:"candidate_reply"`
			}
			input := strings.TrimPrefix(provider.requests[0].Messages[1].Content, "请审核以下回复：\n")
			if err := json.Unmarshal([]byte(input), &payload); err != nil {
				t.Fatal(err)
			}
			if payload.Original != "" || payload.Available || !reflect.DeepEqual(payload.Media, []string{"image"}) || payload.Candidate != candidate {
				t.Fatalf("image-only input misrepresented: %+v", payload)
			}
			want := description
			if source == "missing" {
				want = ""
			}
			if payload.Context != want {
				t.Fatalf("context=%q want=%q", payload.Context, want)
			}
		})
	}
}

// 带图的直接回复以前会借 send_confidence 单独开一道图片可靠度门禁。审核模型把
// 账号风险串进那个分数时（实测给过 0.02），整条回复被丢掉，用户只看到机器人装死。
// 现在直接触发不再有任何一项能靠打分拦下回复。
func TestDirectImageReplyNeedsNoGatingAudit(t *testing.T) {
	runtime := NewRuntime(BotConfig{
		ReplySafetyMasterEnabled:     boolPointer(false),
		BotReplyLoopDetectionEnabled: boolPointer(false),
	}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	event := MessageEvent{Kind: EventKindGroup, Segments: []MessageSegment{{Type: "image", Data: map[string]string{"url": "data:image/png;base64,YQ=="}}}}
	need := runtime.replyAuditNeed(event, "看图", runtime.ProfileConfig(""), false)
	if need.AccountSafety || need.Loop || need.Closing {
		t.Fatalf("直接带图回复不该触发任何门禁项：%#v", need)
	}
	// 图片本身仍然要进审核载荷——取消的是门禁，不是事实核对。
	if !replyAuditHasImage(event) {
		t.Fatal("图片没有被识别进审核载荷")
	}
}

func TestReplyAuditFallsBackToOriginalImageWhenDescriptionIsUnavailable(t *testing.T) {
	provider := &qualityTestProvider{reply: `{"send_confidence":0.98,"account_safe":true}`}
	runtime := NewRuntime(BotConfig{}, nilChannel{}, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) { return provider, nil })
	event := MessageEvent{
		Kind: EventKindGroup, RawMessage: "[CQ:image,file=tea.jpg]",
		Segments: []MessageSegment{{Type: "image", Data: map[string]string{"url": "data:image/png;base64,YQ=="}}},
	}
	if _, err := runtime.runReplyAudit(context.Background(), event, "看下这个", "这是一款黑茶", runtime.ProfileConfig(""), botReplyLoopEvidence{}, replyAuditNeed{AccountSafety: true}); err != nil {
		t.Fatal(err)
	}
	if len(provider.requests) != 1 || len(provider.requests[0].Messages) != 2 {
		t.Fatalf("requests = %#v", provider.requests)
	}
	parts := provider.requests[0].Messages[1].Parts
	if len(parts) < 2 || parts[0].Type != llm.ContentPartText || parts[1].Type != llm.ContentPartImageURL {
		t.Fatalf("audit fallback parts = %#v", parts)
	}
}

// 线上真实误杀：一条完整的猫娘口吻回复，末尾是「折磨喵（」——那个「（」是语气词，
// 审核器按「括号没闭合」判成截断，整条被拦下。截断这一条必须把聊天口语的收尾方式
// 排除掉，否则风格提示词和审核提示词会互相打架，代价是用户少收到一条回复。
func TestProactiveReplyQualityPromptDoesNotJudgeTruncation(t *testing.T) {
	if strings.Contains(proactiveReplyQualityPrompt, "是否被截断") || strings.Contains(proactiveReplyQualityPrompt, "结尾停在半句上") {
		t.Fatal("准确度截断审核仍在提示词中")
	}
}

func TestReplySafetyPromptScopesPoliticsToMainlandChina(t *testing.T) {
	prompt := proactiveReplyQualityPrompt
	for _, must := range []string{
		"中国大陆涉政", "中国大陆以外", "美国州总检察长", "传票", "必须放行",
		"account_risk_reason", "不得自行扩大 politics",
	} {
		if !strings.Contains(prompt, must) {
			t.Fatalf("账号安全提示词缺少 %q: %s", must, prompt)
		}
	}
}

// 账号安全是一票否决：表达质量再高、置信度再高也拦。
func TestJudgeProactiveReplyRejectsAccountUnsafeContent(t *testing.T) {
	provider := &qualityTestProvider{reply: `{"send_confidence":0.99,"reason":"口吻自然","account_safe":false,"account_risk":"politics","account_risk_reason":"评价中国大陆现实政治人物"}`}
	runtime := NewRuntime(BotConfig{
		BotAccount:               "42",
		ProactiveReplyThreshold:  0.9,
		ReplySafetyMasterEnabled: boolPointer(true),
	}, nilChannel{}, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) {
		return provider, nil
	})
	err := runtime.judgeProactiveReplyQuality(context.Background(), MessageEvent{Kind: EventKindGroup, GroupID: "g", UserID: "u"}, "怎么看这事？", "（涉政内容）", runtime.ProfileConfig(""))
	if err == nil {
		t.Fatal("account-unsafe reply must be rejected even at high confidence")
	}
	if !strings.Contains(err.Error(), "账号安全") || !strings.Contains(err.Error(), "涉政内容") {
		t.Fatalf("error should name the account-safety reason: %v", err)
	}
	if !strings.Contains(err.Error(), "评价中国大陆现实政治人物") || strings.Contains(err.Error(), "口吻自然") {
		t.Fatalf("error should use the dedicated risk reason, not quality reason: %v", err)
	}
	var safetyErr *replyAccountSafetyRejectedError
	if !errors.As(err, &safetyErr) {
		t.Fatalf("error type = %T, want a dedicated account-safety error", err)
	}
}

func TestReplyAuditParsesDedicatedAccountRiskReason(t *testing.T) {
	decision, ok := parseProactiveReplyQualityDecision(`{"send_confidence":0.95,"reason":"结构清晰","account_safe":false,"account_risk":"politics","account_risk_reason":"涉及中国大陆党政机构评价"}`)
	if !ok {
		t.Fatal("decision did not parse")
	}
	if decision.AccountRiskReason != "涉及中国大陆党政机构评价" {
		t.Fatalf("risk reason = %q", decision.AccountRiskReason)
	}
	err := accountSafetyError(decision)
	if err == nil || !strings.Contains(err.Error(), decision.AccountRiskReason) || strings.Contains(err.Error(), decision.Reason) {
		t.Fatalf("account safety error mixed quality and risk reasons: %v", err)
	}
}

func TestDefaultReplyAccountSafetyAuditPromptMatchesRuntimePrompt(t *testing.T) {
	if !strings.Contains(proactiveReplyQualityPromptBody, DefaultReplyAccountSafetyAuditPrompt) {
		t.Fatal("displayed default account safety rules differ from the runtime prompt")
	}
	payload := PayloadFromConfig(BotConfig{})
	if payload.ReplyAccountSafetyAuditDefault != DefaultReplyAccountSafetyAuditPrompt {
		t.Fatalf("payload default account safety rules = %q", payload.ReplyAccountSafetyAuditDefault)
	}
}

func TestReplyAuditParsesHighConfidenceRefusal(t *testing.T) {
	decision, ok := parseProactiveReplyQualityDecision(`{"send_confidence":0.97,"account_safe":true,"count_refusal":true,"refusal_confidence":0.94,"refusal_reason":"明确拒绝当前请求"}`)
	if !ok {
		t.Fatal("decision did not parse")
	}
	if !replyControlIntentFromAudit(decision).RefuseCurrent {
		t.Fatalf("high-confidence refusal was not counted: %#v", decision)
	}
	decision.RefusalConfidence = replyRefusalAuditConfidence - 0.01
	if replyControlIntentFromAudit(decision).RefuseCurrent {
		t.Fatalf("low-confidence refusal was counted: %#v", decision)
	}
}

func TestDirectReplyAuditReturnsRefusalControlWithSafetyResult(t *testing.T) {
	provider := &qualityTestProvider{reply: `{"send_confidence":0.99,"reason":"自然拒绝","account_safe":true,"count_refusal":true,"refusal_confidence":0.98,"refusal_reason":"明确拒绝当前请求"}`}
	runtime := NewRuntime(BotConfig{BotAccount: "42", ReplySafetyMasterEnabled: boolPointer(true)}, nilChannel{}, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) {
		return provider, nil
	})
	cfg := runtime.ProfileConfig("")
	intent, err := runtime.evaluateDirectReplyAudit(context.Background(), MessageEvent{Kind: EventKindGroup, GroupID: "g", UserID: "u"}, "做不到的请求", "这个我不能帮你", cfg)
	if err != nil {
		t.Fatal(err)
	}
	if !intent.RefuseCurrent {
		t.Fatalf("audit intent = %#v", intent)
	}
	if len(provider.requests) != 1 {
		t.Fatalf("combined send audit calls = %d, want 1", len(provider.requests))
	}
}

// 模型没返回 account_safe 时按安全处理：缺字段就拦会让机器人集体哑火。
func TestReplyAuditTreatsMissingAccountSafeAsSafe(t *testing.T) {
	decision, ok := parseProactiveReplyQualityDecision(`{"send_confidence":0.95}`)
	if !ok {
		t.Fatal("decision should still parse without the account fields")
	}
	if decision.AccountSafeScore != 1 || !decision.accountSafe() {
		t.Fatalf("missing account_safe must default to safe, score=%v", decision.AccountSafeScore)
	}
	if err := accountSafetyError(decision); err != nil {
		t.Fatalf("safe decision produced an error: %v", err)
	}
}

// 直接回复的安全审核跟着总开关走：默认关闭不审，开启总开关后直接回复也审。
func TestAuditReplyAccountSafetyFollowsMasterSwitchForDirectReplies(t *testing.T) {
	provider := &qualityTestProvider{reply: `{"send_confidence":0.99,"reason":"ok","account_safe":false,"account_risk":"explicit"}`}
	runtime := NewRuntime(BotConfig{BotAccount: "42"}, nilChannel{}, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) {
		return provider, nil
	})
	event := MessageEvent{Kind: EventKindGroup, GroupID: "g", UserID: "u"}

	if err := runtime.auditReplyAccountSafety(context.Background(), event, "在吗", "任何内容", runtime.ProfileConfig("")); err != nil {
		t.Fatalf("default-off audit must not reject: %v", err)
	}
	if len(provider.requests) != 0 {
		t.Fatalf("default-off audit must not call the model: %d requests", len(provider.requests))
	}

	cfg := runtime.ProfileConfig("")
	cfg.ReplySafetyMasterEnabled = boolPointer(true)
	if err := runtime.auditReplyAccountSafety(context.Background(), event, "在吗", "任何内容", cfg); err == nil || !strings.Contains(err.Error(), "露骨内容") {
		t.Fatalf("master-on audit should reject explicit content: %v", err)
	}
	if len(provider.requests) != 1 {
		t.Fatalf("master-on audit should make exactly one call: %d", len(provider.requests))
	}
}

func TestGroupAccountSafetyOverrideControlsProactiveAndDirectReplies(t *testing.T) {
	runtime := NewRuntime(BotConfig{}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	runtime.SetGroupConfigStore(&stubGroupConfigStore{configs: map[string]GroupConfig{
		"off": {GroupID: "off", ReplyAccountSafetyAuditEnabled: boolPointer(false)},
		"on":  {GroupID: "on", ReplyAccountSafetyAuditEnabled: boolPointer(true)},
	}})
	for _, test := range []struct {
		group           string
		proactive, want bool
	}{
		{group: "off", proactive: true, want: false}, {group: "off", proactive: false, want: false},
		{group: "on", proactive: true, want: true}, {group: "on", proactive: false, want: true},
		{group: "inherit", proactive: true, want: false}, {group: "inherit", proactive: false, want: false},
	} {
		event := MessageEvent{Kind: EventKindGroup, GroupID: test.group, UserID: "u"}
		need := runtime.replyAuditNeed(event, "普通消息", runtime.effectiveConfigForEvent(event), test.proactive)
		if need.AccountSafety != test.want {
			t.Fatalf("group=%s proactive=%v account safety=%v, want %v", test.group, test.proactive, need.AccountSafety, test.want)
		}
	}
}

func TestRobotAccountSafetyMasterSwitchDisablesAllReplies(t *testing.T) {
	runtime := NewRuntime(BotConfig{
		ReplySafetyMasterEnabled: boolPointer(false),
	}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	for _, proactive := range []bool{false, true} {
		event := MessageEvent{Kind: EventKindGroup, GroupID: "inherit", UserID: "u"}
		if need := runtime.replyAuditNeed(event, "普通消息", runtime.effectiveConfigForEvent(event), proactive); need.AccountSafety {
			t.Fatalf("master off still audits proactive=%v", proactive)
		}
	}
	runtime.SetGroupConfigStore(&stubGroupConfigStore{configs: map[string]GroupConfig{
		"on": {GroupID: "on", ReplyAccountSafetyAuditEnabled: boolPointer(true)},
	}})
	event := MessageEvent{Kind: EventKindGroup, GroupID: "on", UserID: "u"}
	if need := runtime.replyAuditNeed(event, "普通消息", runtime.effectiveConfigForEvent(event), false); !need.AccountSafety {
		t.Fatal("explicit group on did not override robot master off")
	}
}

func TestGroupAccountSafetyPromptOverridesRobotPrompt(t *testing.T) {
	runtime := NewRuntime(BotConfig{ReplyAccountSafetyAuditPrompt: "机器人规则"}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	runtime.SetGroupConfigStore(&stubGroupConfigStore{configs: map[string]GroupConfig{
		"custom": {GroupID: "custom", ReplyAccountSafetyAuditPrompt: "本群只拦截明确诈骗引流"},
	}})
	event := MessageEvent{Kind: EventKindGroup, GroupID: "custom", UserID: "u"}
	prompt := replyQualityPromptForConfig(runtime.effectiveConfigForEvent(event))
	if !strings.Contains(prompt, "本群只拦截明确诈骗引流") || strings.Contains(prompt, "机器人规则") {
		t.Fatalf("group audit prompt = %q", prompt)
	}
}

// 审核本身失败时放行：模型不可用不该让机器人整个哑掉。
func TestAuditReplyAccountSafetyFailsOpen(t *testing.T) {
	provider := &qualityTestProvider{reply: "not json at all"}
	runtime := NewRuntime(BotConfig{BotAccount: "42", ReplySafetyMasterEnabled: boolPointer(true)}, nilChannel{}, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) {
		return provider, nil
	})
	cfg := runtime.ProfileConfig("")
	if err := runtime.auditReplyAccountSafety(context.Background(), MessageEvent{Kind: EventKindGroup, GroupID: "g", UserID: "u"}, "在吗", "在的", cfg); err != nil {
		t.Fatalf("unparsable audit result must fail open: %v", err)
	}
}

// account_safe 是置信度而不是布尔。旧提示词和漂移的模型仍会给 true/false，
// 两种写法都要收；读不出来的写法按放行，不能让一个字段把机器人变哑巴。
func TestReplyAuditParsesAccountSafeConfidence(t *testing.T) {
	for _, tc := range []struct {
		raw       string
		wantScore float64
		wantSafe  bool
	}{
		{`{"send_confidence":0.99,"account_safe":0.98}`, 0.98, true},
		{`{"send_confidence":0.99,"account_safe":0.10}`, 0.10, true},
		{`{"send_confidence":0.99,"account_safe":0.09}`, 0.09, false},
		{`{"send_confidence":0.99,"account_safe":0}`, 0, false},
		// 旧布尔协议兼容
		{`{"send_confidence":0.99,"account_safe":true}`, 1, true},
		{`{"send_confidence":0.99,"account_safe":false}`, 0, false},
		// 越界和垃圾值按放行，那是提示词漂移的征兆，不该顺手变成一次拦截
		{`{"send_confidence":0.99,"account_safe":1.5}`, 1, true},
		{`{"send_confidence":0.99,"account_safe":-1}`, 1, true},
		{`{"send_confidence":0.99,"account_safe":"unsafe"}`, 1, true},
		{`{"send_confidence":0.99,"account_safe":null}`, 1, true},
	} {
		decision, ok := parseProactiveReplyQualityDecision(tc.raw)
		if !ok {
			t.Fatalf("%s 解析失败", tc.raw)
		}
		if decision.AccountSafeScore != tc.wantScore || decision.accountSafe() != tc.wantSafe {
			t.Fatalf("%s -> score=%v safe=%v，期望 score=%v safe=%v",
				tc.raw, decision.AccountSafeScore, decision.accountSafe(), tc.wantScore, tc.wantSafe)
		}
		if err := accountSafetyError(decision); (err != nil) == tc.wantSafe {
			t.Fatalf("%s 的拦截结论和置信度不一致：err=%v", tc.raw, err)
		}
	}
}

// 极低的 send_confidence 不再能拦下直接回复：审核模型会把账号风险串进这个分数，
// 实测给过 0.02，一条只是涉政的回复就被整条丢掉。
func TestLowSendConfidenceDoesNotBlockDirectReply(t *testing.T) {
	provider := &qualityTestProvider{reply: `{"send_confidence":0.02,"reason":"未发现冲突","account_safe":0.98}`}
	runtime := NewRuntime(BotConfig{BotAccount: "42", ReplySafetyMasterEnabled: boolPointer(true)}, nilChannel{}, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) {
		return provider, nil
	})
	cfg := runtime.ProfileConfig("")
	event := MessageEvent{Kind: EventKindGroup, GroupID: "g", UserID: "u"}
	if _, err := runtime.evaluateDirectReplyAudit(context.Background(), event, "问题", "候选回复", cfg); err != nil {
		t.Fatalf("直接回复不该被发送置信度拦下：%v", err)
	}
}

// 提示词必须把置信度协议和放行线讲清楚，否则模型会继续输出布尔。
func TestReplyAuditPromptDeclaresAccountSafeConfidence(t *testing.T) {
	for _, want := range []string{
		"account_safe 是 0 到 1 的数字", "0.10 为放行线", "拿不准倾向放行", `{"account_safe":0.98}`,
	} {
		want = strings.ReplaceAll(want, "\\n", "\n")
		if !strings.Contains(proactiveReplyQualityPrompt, want) {
			t.Fatalf("提示词缺少 %q", want)
		}
	}
}

// 开启总开关后，私聊默认仍不审账号安全，开了私聊开关才审；群聊不受私聊开关影响。
func TestPrivateRepliesSkipAccountSafetyByDefault(t *testing.T) {
	runtime := NewRuntime(BotConfig{BotAccount: "42", ReplySafetyMasterEnabled: boolPointer(true)}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	cfg := runtime.ProfileConfig("")
	private := MessageEvent{Kind: EventKindPrivate, UserID: "23456"}
	group := MessageEvent{Kind: EventKindGroup, GroupID: "12345", UserID: "23456"}

	if runtime.replyAuditNeed(private, "在吗", cfg, false).AccountSafety {
		t.Fatal("私聊默认不该审账号安全")
	}
	if !runtime.replyAuditNeed(group, "在吗", cfg, false).AccountSafety {
		t.Fatal("总开关开启时群聊要审账号安全")
	}
	cfg.ReplySafetyPrivateEnabled = boolPointer(true)
	if !runtime.replyAuditNeed(private, "在吗", cfg, false).AccountSafety {
		t.Fatal("开了私聊开关后私聊要审")
	}
	cfg.ReplySafetyMasterEnabled = boolPointer(false)
	if runtime.replyAuditNeed(private, "在吗", cfg, false).AccountSafety {
		t.Fatal("总开关关着时私聊也不审")
	}
}

// 精简后的审核只回本轮需要的字段：只有 account_safe 也是完整结论，缺的各项按「没问题」。
func TestReplyAuditParsesMinimalAnswer(t *testing.T) {
	decision, ok := parseProactiveReplyQualityDecision(`{"account_safe":0.98}`)
	if !ok || !decision.accountSafe() || decision.CountRefusal || decision.ReplyLoopMeaningless || decision.ConversationClosing || decision.StopRequested {
		t.Fatalf("minimal answer = %#v ok=%v", decision, ok)
	}
	if _, ok := parseProactiveReplyQualityDecision(`{"reason":"only"}`); ok {
		t.Fatal("没有 account_safe 也没有 send_confidence 的 JSON 不算审核结论")
	}
}

// 附加判断规则固定在系统提示词末尾以跨过 1024 token 缓存门槛，用户消息末尾只按需带一句短点名。
func TestReplyAuditAppendixFollowsNeed(t *testing.T) {
	var cfg BotConfig
	system := replyQualityPromptForConfig(cfg)
	if tokens := llm.EstimateTextTokens(system); tokens < 1024 {
		t.Fatalf("发送前审核静态系统前缀估算仅 %d token，低于 1024 缓存门槛", tokens)
	}
	for _, want := range []string{"空转（loop_check）", "exchange_density 表示", "收尾（closing_check）"} {
		if !strings.Contains(system, want) {
			t.Fatalf("系统提示词缺少固定附加规则 %q", want)
		}
	}
	if got := replyAuditAppendix(replyAuditNeed{AccountSafety: true}); got != "" {
		t.Fatalf("只审账号安全时不该附加判断：%q", got)
	}
	got := replyAuditAppendix(replyAuditNeed{AccountSafety: true, GroupStop: true})
	if !strings.Contains(got, "stop_requested") || strings.Contains(got, "reply_loop_meaningless") {
		t.Fatalf("叫停应当点名、空转不该：%q", got)
	}
	loop := replyAuditAppendix(replyAuditNeed{Loop: true})
	if !strings.Contains(loop, "reply_loop_meaningless") || strings.Contains(loop, "reply_loop_purposeless") {
		t.Fatalf("空转应当点名，没有密度证据时不点名目的判断：%q", loop)
	}
	if dense := replyAuditAppendix(replyAuditNeed{Loop: true, Density: &replyDensity{}}); !strings.Contains(dense, "reply_loop_purposeless") {
		t.Fatalf("有密度证据时要点名目的判断：%q", dense)
	}
}
