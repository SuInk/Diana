package assistant

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/SuInk/diana/model/llm"
)

type rejectionRewriteProvider struct {
	rewriteCalls int
	rewrite      llm.GenerateRequest
	rewriteError error
	text         string
}

func (p *rejectionRewriteProvider) Generate(ctx context.Context, req llm.GenerateRequest) (*llm.GenerateResponse, error) {
	if llmUsagePurposeFromContext(ctx) != "upstream_rejection_notice" {
		return nil, llm.ErrUnverifiedRejection
	}
	p.rewriteCalls++
	p.rewrite = req
	if p.rewriteError != nil {
		return nil, p.rewriteError
	}
	return &llm.GenerateResponse{Text: p.text}, nil
}

func TestRejectionNoticeUsesNaturalModelReplyAndKeepsFailureRecord(t *testing.T) {
	withFastSendTiming(t)
	channel := &recordingChannel{}
	provider := &rejectionRewriteProvider{text: "这次上游没接住，原因还不确定，晚点再试试喵。"}
	runtime := NewRuntime(BotConfig{SystemPrompt: "你叫测试嘉然，语气温和。"}, channel, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) { return provider, nil })
	event := MessageEvent{Kind: EventKindPrivate, UserID: "user", MessageID: "notice-rewrite"}
	outcome, err := runtime.replyAndRecord(context.Background(), event, "ORIGINAL_PRIVATE_REQUEST_NOT_FOR_NOTICE", "replied")
	if err != nil || outcome != "error_replied_upstream_rejection" {
		t.Fatalf("outcome=%s err=%v", outcome, err)
	}
	if len(channel.sent) != 1 || channel.sent[0].Text != provider.text {
		t.Fatalf("sent=%+v", channel.sent)
	}
	if provider.rewriteCalls != 1 || len(provider.rewrite.Tools) != 0 {
		t.Fatalf("rewrite calls=%d tools=%d", provider.rewriteCalls, len(provider.rewrite.Tools))
	}
	var prompt strings.Builder
	for _, m := range provider.rewrite.Messages {
		prompt.WriteString(m.Content)
	}
	if strings.Contains(prompt.String(), "ORIGINAL_PRIVATE_REQUEST_NOT_FOR_NOTICE") || !strings.Contains(prompt.String(), llm.UnverifiedRejectionNotice) || !strings.Contains(prompt.String(), "测试嘉然") {
		t.Fatal("rewrite did not isolate notice or use persona")
	}
	if !strings.Contains(runtime.Status().LastError, llm.ErrUnverifiedRejection.Error()) {
		t.Fatal("original failure diagnostic lost")
	}
}

func TestRejectionRewriteFailureFallsBackOnce(t *testing.T) {
	withFastSendTiming(t)
	for _, tc := range []struct {
		name, text string
		err        error
	}{
		{"error", "", errors.New("rewrite unavailable")},
		{"repeated rejection", llm.UnverifiedRejectionNotice, nil},
		{"empty", "", nil},
		{"internal marker", "<diana-quote id=\"im_message_bad\"/>稍后再试", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			channel := &recordingChannel{}
			provider := &rejectionRewriteProvider{text: tc.text, rewriteError: tc.err}
			runtime := NewRuntime(BotConfig{}, channel, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) { return provider, nil })
			outcome, err := runtime.replyAndRecord(context.Background(), MessageEvent{Kind: EventKindPrivate, UserID: "user", MessageID: "fallback"}, "request", "replied")
			if err != nil || outcome != "error_replied_upstream_rejection" {
				t.Fatalf("outcome=%s err=%v", outcome, err)
			}
			if provider.rewriteCalls != 1 || len(channel.sent) != 1 || !strings.Contains(channel.sent[0].Text, "不能据此判断") {
				t.Fatalf("calls=%d sent=%+v", provider.rewriteCalls, channel.sent)
			}
		})
	}
}

func TestRejectionRewriteRespectsDisabledNoticesAndOtherErrors(t *testing.T) {
	provider := &rejectionRewriteProvider{text: "unused"}
	channel := &recordingChannel{}
	runtime := NewRuntime(BotConfig{ErrorNotifyEnabled: boolPointer(false)}, channel, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) { return provider, nil })
	outcome, err := runtime.replyAndRecord(context.Background(), MessageEvent{Kind: EventKindPrivate, UserID: "user", MessageID: "disabled"}, "request", "replied")
	if err != nil || outcome != "error_silent" || provider.rewriteCalls != 0 || len(channel.sent) != 0 {
		t.Fatal("disabled notices still rewrote or sent")
	}
	if _, ok := runtime.rewriteRejectionNotice(context.Background(), MessageEvent{}, errors.New("content_policy_violation")); ok || provider.rewriteCalls != 0 {
		t.Fatal("unrelated policy error rewritten")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, ok := runtime.rewriteRejectionNotice(ctx, MessageEvent{}, llm.ErrUnverifiedRejection); ok || provider.rewriteCalls != 0 {
		t.Fatal("canceled request rewritten")
	}
}

// 关掉错误提示的人不想在聊天里看到报错，但可能也不想说了话没反应：开了「出错时仍用
// 人设回一句」就让模型按人设回一句。改写失败时保持静默，绝不退回带前缀的错误原文。
func TestDisabledErrorNoticeStillRepliesInPersona(t *testing.T) {
	withFastSendTiming(t)
	channel := &recordingChannel{}
	provider := &rejectionRewriteProvider{text: "这次没接住，晚点再找我试试喵。"}
	runtime := NewRuntime(BotConfig{ErrorNotifyEnabled: boolPointer(false), ErrorPersonaReplyEnabled: boolPointer(true)}, channel, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) { return provider, nil })
	outcome, err := runtime.replyAndRecord(context.Background(), MessageEvent{Kind: EventKindPrivate, UserID: "user", MessageID: "persona"}, "request", "replied")
	if err != nil || outcome != "error_replied_upstream_rejection" {
		t.Fatalf("outcome=%s err=%v", outcome, err)
	}
	if provider.rewriteCalls != 1 || len(channel.sent) != 1 || channel.sent[0].Text != provider.text {
		t.Fatalf("calls=%d sent=%+v", provider.rewriteCalls, channel.sent)
	}

	failing := &rejectionRewriteProvider{rewriteError: errors.New("rewrite unavailable")}
	quiet := &recordingChannel{}
	runtime = NewRuntime(BotConfig{ErrorNotifyEnabled: boolPointer(false), ErrorPersonaReplyEnabled: boolPointer(true)}, quiet, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) { return failing, nil })
	outcome, err = runtime.replyAndRecord(context.Background(), MessageEvent{Kind: EventKindPrivate, UserID: "user", MessageID: "persona-failed"}, "request", "replied")
	if err != nil || outcome != "error_silent" || failing.rewriteCalls != 1 || len(quiet.sent) != 0 {
		t.Fatalf("改写失败后应当静默：outcome=%s calls=%d sent=%+v", outcome, failing.rewriteCalls, quiet.sent)
	}
}

// 错误提示关掉后，连续失败的技术汇总也不该在安静下来之后补发。
func TestDisabledErrorNoticeDropsBurstSummary(t *testing.T) {
	channel := &recordingChannel{}
	runtime := NewRuntime(BotConfig{ErrorNotifyEnabled: boolPointer(false)}, channel, NewPluginManager(), nil, nil, nil, nil)
	event := MessageEvent{Kind: EventKindPrivate, UserID: "user"}
	if err := runtime.sendErrorNoticeSummary(context.Background(), event, "有 3 条消息没能回复：上游超时"); err != nil {
		t.Fatal(err)
	}
	if len(channel.sent) != 0 {
		t.Fatalf("summary sent while error notices disabled: %+v", channel.sent)
	}
}

// 账号安全拦截的内部理由里写着「候选回复评价了什么」——那正是被拦下来的内容摘要。
// 对外只能给中性说法，内部理由留在事件记录和日志里。
func TestAccountSafetyNoticeHidesInternalReason(t *testing.T) {
	internal := "候选回复直接评价某敏感政治事件并作立场性判断"
	err := &replyAccountSafetyRejectedError{reason: "回复未通过账号安全审核（politics）：" + internal}

	public := publicChatErrorMessage(err)
	if public != accountSafetyPublicNotice {
		t.Fatalf("public = %q", public)
	}
	if strings.Contains(public, internal) || strings.Contains(public, "politics") {
		t.Fatalf("内部理由或风险类别泄漏到了聊天文案里：%q", public)
	}

	source, prompt, purpose, ok := rejectionNoticeRewriteSource(err, nil)
	if !ok || purpose != "account_safety_notice" {
		t.Fatalf("source ok=%v purpose=%q", ok, purpose)
	}
	// 交给改写模型的同样只有中性文案，不给它被拦内容的任何线索。
	if source != accountSafetyPublicNotice || strings.Contains(source, internal) {
		t.Fatalf("改写来源带上了内部理由：%q", source)
	}
	if !strings.Contains(prompt, "不要复述、概括或暗示被拦下的内容") {
		t.Fatalf("改写提示词没有禁止复述被拦内容：%q", prompt)
	}
}

// 改写只是换个说法。模型调用失败时必须退回固定文案，而不是把这条提示丢掉——
// 用户那边的观感是「说了话没反应」，比一句生硬的提示糟得多。
func TestAccountSafetyNoticeFallsBackToFixedTextWhenRewriteFails(t *testing.T) {
	provider := &rejectionRewriteProvider{rewriteError: errors.New("rewrite model down")}
	runtime := NewRuntime(BotConfig{}, &recordingChannel{}, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) { return provider, nil })
	err := &replyAccountSafetyRejectedError{reason: "回复未通过账号安全审核（politics）：内部理由"}

	rewritten, ok := runtime.rewriteRejectionNotice(context.Background(), MessageEvent{Kind: EventKindPrivate, UserID: "u"}, err)
	if ok || rewritten != "" {
		t.Fatalf("改写失败时不该给出结果：rewritten=%q ok=%v", rewritten, ok)
	}
	// 调用点据此保留原文案，用户仍然会收到一句说明。
	if publicChatErrorMessage(err) == "" {
		t.Fatal("退回的固定文案不能为空")
	}
}

// 上游拒绝那条路径的用途标签不能被这次改动串掉：运行日志靠它区分两种改写。
func TestUpstreamRejectionRewriteKeepsItsOwnPurpose(t *testing.T) {
	source, prompt, purpose, ok := rejectionNoticeRewriteSource(llm.ErrUnverifiedRejection, nil)
	if !ok || purpose != "upstream_rejection_notice" || source != llm.UnverifiedRejectionNotice {
		t.Fatalf("source=%q purpose=%q ok=%v", source, purpose, ok)
	}
	if prompt != rejectionNoticeRewritePrompt {
		t.Fatal("上游拒绝用错了改写提示词")
	}
	// 普通错误现在也交给改写：给模型的是 publicChatErrorMessage 的结果，
	// 也就是不改写时会原样发进聊天的那句，经手改写不多暴露任何东西。
	source, _, purpose, ok = rejectionNoticeRewriteSource(errors.New("普通错误"), nil)
	if !ok || purpose != PurposeErrorNotice || source == "" {
		t.Fatalf("普通错误应当走通用改写：source=%q purpose=%q ok=%v", source, purpose, ok)
	}
	// 模型本身用不了时不做无谓的尝试：那只会等满超时再退回原文。
	for _, down := range []error{
		errors.New("llm: provider request failed: Error 429, All accounts exhausted"),
		errors.New("context deadline exceeded"),
		errors.New("502 bad gateway"),
	} {
		if _, _, _, ok := rejectionNoticeRewriteSource(down, nil); ok {
			t.Fatalf("模型不可用时不该再调改写：%v", down)
		}
	}
}

type errorNoticeRewriteProvider struct {
	calls  int
	source string
	text   string
}

func (p *errorNoticeRewriteProvider) Generate(ctx context.Context, req llm.GenerateRequest) (*llm.GenerateResponse, error) {
	if llmUsagePurposeFromContext(ctx) != PurposeErrorNotice {
		return nil, errors.New("unexpected purpose")
	}
	p.calls++
	p.source = req.Messages[len(req.Messages)-1].Content
	return &llm.GenerateResponse{Text: p.text}, nil
}

// 错误提示关着、开了「出错时仍用人设回一句」时，生图失败也要像主回复出错一样按人设
// 说一句，不然群友只看到「在画了」就再没下文。交给改写的只有群友能照做的部分，
// 不带「请管理员检查配置档」。
func TestImageFailureRepliesInPersonaWhenNoticesOff(t *testing.T) {
	withFastSendTiming(t)
	event := MessageEvent{Kind: EventKindGroup, GroupID: "20005", UserID: "10001", MessageID: "img-fail"}
	task := reservedSubagentTask{id: "img-1", task: PluginTask{Kind: "image", Name: "图片编辑"}, event: event}
	blocked := errors.New("llm: openai-compatible request failed: 400 Bad Request: code=moderation_blocked; message=Your request was rejected by the safety system.")
	auth := errors.New("llm: openai-compatible request failed: status=401 invalid api key")

	for _, tc := range []struct {
		name      string
		persona   bool
		err       error
		wantSent  bool
		wantInSrc string
		notInSrc  string
	}{
		{"审核拒绝", true, blocked, true, "换个说法", "管理员"},
		{"鉴权失败不带管理员建议", true, auth, true, "鉴权失败", "管理员"},
		{"没开人设回复就静默", false, blocked, false, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			channel := &recordingChannel{}
			provider := &errorNoticeRewriteProvider{text: "这张没画出来，换个说法再叫我试试～"}
			runtime := NewRuntime(BotConfig{ErrorNotifyEnabled: boolPointer(false), ErrorPersonaReplyEnabled: boolPointer(tc.persona)}, channel, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) { return provider, nil })
			runtime.handleImageTaskFailure(context.Background(), task, tc.err, false, 0)
			sent := channel.sentSnapshot()
			if !tc.wantSent {
				if len(sent) != 0 || provider.calls != 0 {
					t.Fatalf("应当静默: calls=%d sent=%+v", provider.calls, sent)
				}
				return
			}
			if provider.calls != 1 || len(sent) != 1 || sent[0].Text != provider.text {
				t.Fatalf("calls=%d sent=%+v", provider.calls, sent)
			}
			if !strings.Contains(provider.source, tc.wantInSrc) || strings.Contains(provider.source, tc.notInSrc) {
				t.Fatalf("改写来源 = %q", provider.source)
			}
		})
	}
}

type proactiveFailureProvider struct {
	modelDown bool
	purposes  []string
}

func (p *proactiveFailureProvider) Generate(ctx context.Context, req llm.GenerateRequest) (*llm.GenerateResponse, error) {
	purpose := llmUsagePurposeFromContext(ctx)
	p.purposes = append(p.purposes, purpose)
	switch purpose {
	case PurposeReplySendAudit:
		return &llm.GenerateResponse{Text: `{"send_confidence":0.99,"reason":"ok","account_safe":false,"account_safe_score":0,"account_risk":"politics","account_risk_reason":"涉政"}`}, nil
	case PurposeAccountSafetyNotice, PurposeErrorNotice, PurposeUpstreamRejectionNotice:
		return &llm.GenerateResponse{Text: "这句我就不发啦"}, nil
	case "reply":
		if p.modelDown {
			return nil, llm.ErrUnverifiedRejection
		}
	}
	return &llm.GenerateResponse{Text: "我觉得这事吧（涉政内容）"}, nil
}

// 主动插话没人在等回答：被账号安全审核拦下、模型拒答时都不能再冒一句「这条不发了」，
// 不然等于告诉群里它刚才想说点不该说的。有人问它时照旧按人设回一句。
func TestProactiveReplyFailureStaysSilent(t *testing.T) {
	withFastSendTiming(t)
	for _, tc := range []struct {
		name      string
		proactive bool
		modelDown bool
		want      string
	}{
		{"主动插话被审核拦", true, false, "error_silent_proactive"},
		{"主动插话模型拒答", true, true, "error_silent_proactive"},
		{"直接回复被审核拦照旧说明", false, false, "error_replied"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			channel := &recordingChannel{}
			provider := &proactiveFailureProvider{modelDown: tc.modelDown}
			runtime := NewRuntime(BotConfig{BotAccount: "42", ReplySafetyMasterEnabled: boolPointer(true), ErrorNotifyEnabled: boolPointer(false), ErrorPersonaReplyEnabled: boolPointer(true)}, channel, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) { return provider, nil })
			event := MessageEvent{Kind: EventKindGroup, GroupID: "20005", SelfID: "42", UserID: "10001", MessageID: "m1", RawMessage: "怎么看这事", proactiveReply: tc.proactive, chatInReply: tc.proactive}
			outcome, err := runtime.replyAndRecord(context.Background(), event, "怎么看这事", "replied")
			if err != nil || outcome != tc.want {
				t.Fatalf("outcome=%s err=%v purposes=%v", outcome, err, provider.purposes)
			}
			sent := channel.sentSnapshot()
			if tc.proactive && len(sent) != 0 {
				t.Fatalf("主动插话出错不该出声: %+v", sent)
			}
			if !tc.proactive && (len(sent) != 1 || sent[0].Text != "这句我就不发啦") {
				t.Fatalf("直接回复应按人设说明: %+v", sent)
			}
		})
	}
}
