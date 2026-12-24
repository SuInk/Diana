package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/SuInk/diana/model/llm"
)

// 可回答不再是单独一道闸：它拦的两类消息分别由相关度和闲聊的评分标准接住。
// 旧配置里存着的 answerability_level 读进来也不再起作用，相关度或闲聊达标就放行。
func TestAnswerabilityNoLongerGatesReplies(t *testing.T) {
	var p ParticipationPreferences
	if err := json.Unmarshal([]byte(`{"relevance_level":"medium","chat_level":"medium","answerability_level":"minimal"}`), &p); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		directed bool
		chat     float64
		want     bool
	}{
		{true, 0.1, true}, {false, 0.8, true}, {false, 0.49, false},
	} {
		if got, _ := p.ratingsAllow(testRatings(tc.directed, tc.chat)); got != tc.want {
			t.Fatalf("%+v got %v", tc, got)
		}
	}
	// 提示词里不能再让模型评可回答，也不能再写它是程序判断的一部分。
	prompt := p.prompt()
	if strings.Contains(prompt, "answerability") || strings.Contains(prompt, "可回答") {
		t.Fatalf("提示词里还有可回答：%s", prompt)
	}
	// 它原来拦的两类消息要分别出现在相关度和闲聊的标准里。
	for _, want := range []string{"问某个具体群友本人才知道的事", "原样复读别人刚说过的话", "对无法核实的事实或原因凭印象编造理由不超过 0.30"} {
		if !strings.Contains(prompt, want) {
			t.Errorf("评分标准缺少原可回答的判据：%s", want)
		}
	}
}

// 「回应提问」开关去掉后，旧配置照旧意读：回应提问和闲聊都关的读成仅 @ 和提及，
// 只关回应提问的读成语义判断，旧值不再带出去。
func TestLegacyRelevanceOffMigratesToMentionMode(t *testing.T) {
	for _, tc := range []struct {
		name string
		in   ParticipationPreferences
		want string
	}{
		{"both off", ParticipationPreferences{RelevanceLevel: "off", ChatLevel: "off"}, triggerModeMention},
		{"both off semantic", ParticipationPreferences{TriggerMode: triggerModeSemantic, RelevanceLevel: "off", ChatLevel: "off"}, triggerModeMention},
		{"legacy desire 0", ParticipationPreferences{Desire: 0}, triggerModeMention},
		{"relevance off chat on", ParticipationPreferences{RelevanceLevel: "off", ChatLevel: "low"}, ""},
		{"rules keeps rules", ParticipationPreferences{TriggerMode: triggerModeRules, RelevanceLevel: "off", ChatLevel: "off"}, triggerModeRules},
		// 迁移过的配置再选回语义判断，不能又被读成 mention。
		{"chosen semantic", ParticipationPreferences{TriggerMode: triggerModeSemantic, Desire: 0}, triggerModeSemantic},
	} {
		got := copyParticipation(&tc.in)
		if got.TriggerMode != tc.want || got.RelevanceLevel != "" {
			t.Fatalf("%s: got %+v", tc.name, got)
		}
	}
	if p := (BotConfig{ChatInEnabled: boolPointer(false)}).participationPreferences(); p.TriggerMode != triggerModeMention {
		t.Fatalf("legacy chat_in off = %+v", p)
	}
}

func testRatings(directed bool, c float64) participationRatings {
	return participationRatings{Relevance: participationRelevance{Directed: &directed, Reason: "相关度原因"}, ChatIn: participationRating{Score: &c, Reason: "闲聊原因"}}
}
func TestParticipationRatingsORAndOff(t *testing.T) {
	for _, tc := range []struct {
		b        string
		directed bool
		c        float64
		want     bool
	}{
		// 在跟机器人说话只看是或否，不看分数，也不看闲聊档位。
		{"medium", true, 0.1, true},
		{"medium", false, 0.8, true}, {"medium", false, 0.49, false},
		{"off", false, 1, false}, {"off", true, 0, true},
		{"always", false, 0.01, true},
		// 没在叫机器人、闲聊又记 0 是叫停，always 也不越过。
		{"always", false, 0, false},
	} {
		p := ParticipationPreferences{ChatLevel: tc.b}
		got, _ := p.ratingsAllow(testRatings(tc.directed, tc.c))
		if got != tc.want {
			t.Fatalf("%+v got %v", tc, got)
		}
	}
}

// 2026-12-24 线上：机器人插了一句，群友接着吐槽的每条都算在跟它说话、条条必回。没 @、没引用、
// 也没在等它回应的，改看闲聊分；在等的照旧一定接，模型没填这一项按在等处理。
func TestAsideToBotFollowsChatScore(t *testing.T) {
	yes, no := true, false
	for _, tc := range []struct {
		level              string
		expects            *bool
		score              float64
		allowed, chatReply bool
	}{
		{"medium", &no, 0.45, false, false},
		{"medium", &no, 0.80, true, true},
		{"low", &no, 0.60, false, false},
		{"off", &no, 1, false, false},
		{"always", &no, 0.05, true, true},
		{"always", &no, 0, false, false},
		{"medium", &yes, 0.10, true, false},
		{"off", &yes, 0, true, false},
		{"medium", nil, 0.10, true, false},
	} {
		ratings := testRatings(true, tc.score)
		ratings.Relevance.ExpectsReply = tc.expects
		allowed, chatReply := ParticipationPreferences{ChatLevel: tc.level}.ratingsAllow(ratings)
		if allowed != tc.allowed || chatReply != tc.chatReply {
			t.Errorf("%+v got allowed=%v chatReply=%v", tc, allowed, chatReply)
		}
	}
	// 群友之间的话不会因为填了在等回应就变成必回。
	ratings := testRatings(false, 0.10)
	ratings.Relevance.ExpectsReply = &yes
	if allowed, _ := (ParticipationPreferences{ChatLevel: "medium"}).ratingsAllow(ratings); allowed {
		t.Error("没在跟机器人说话的消息不该必回")
	}
}

func TestParticipationRatingsProtocol(t *testing.T) {
	good := `{"relevance":{"directed":false,"reason":"未直接对机器人说话"},"chat_in":{"score":0.80,"reason":"自然接梗"}}`
	if _, err := parseParticipationRatings(good); err != nil {
		t.Fatal(err)
	}
	// directed 不接受分数，也不接受字符串形式的布尔值；闲聊分仍要在 0~1。
	for _, raw := range []string{`true`, `0.8`, `{"score":0.8,"reason":"x"}`,
		strings.Replace(good, `"directed":false`, `"score":0.25`, 1), strings.Replace(good, `"directed":false`, `"directed":"false"`, 1),
		strings.Replace(good, "0.80", "1.25", 1), strings.Replace(good, "0.80", `"0.80"`, 1)} {
		if _, err := parseParticipationRatings(raw); err == nil {
			t.Fatalf("accepted %s", raw)
		}
	}
}

// 线上 14 天里 139/1780 条评分因为这些形状被整条丢弃，全部按可解析处理。
func TestParticipationRatingsLenientParsing(t *testing.T) {
	body := `"relevance":{"directed":false,"reason":"群友在延续话题"},"chat_in":{"score":0.82,"reason":"顺着当前玩笑接一句很合适"}`
	good := "{" + body + "}"
	for _, tc := range []struct {
		name, raw string
		want      float64
	}{
		{"clean", good, 0.82},
		{"trailing_devanagari", good + "િ", 0.82},
		{"trailing_brace_and_words", good + "} krwar", 0.82},
		{"trailing_prose", good + "\n以上是我的评分。", 0.82},
		{"leading_prose", "好的，评分如下：\n" + good, 0.82},
		{"code_fence", "```json\n" + good + "\n```", 0.82},
		{"code_fence_bare", "```\n" + good + "\n```", 0.82},
		{"truncated_outer_brace", "{" + body, 0.82},
		// 中转把最后一个右花括号顶成了乱码：对象少一个闭合，尾巴上多出几个字符。
		{"junk_replaces_outer_brace", "{" + body + "\u0ac7\u0aa3", 0.82},
		{"junk_replaces_outer_brace_cjk", "{" + body + "】【。", 0.82},
		// 零宽字符夹在最后两个右花括号之间：对象是配平的，但 JSON 解析当场报错。
		{"zero_width_between_braces", "{" + body + "\u200c}", 0.82},
		{"zero_width_inside_object", "{" + body[:len(body)-1] + "\u200c" + body[len(body)-1:] + "}", 0.82},
		{"truncated_outer_brace_with_fence", "```json\n{" + body, 0.82},
		{"unknown_fields", `{"should_reply":true,"category":"chat_in",` + body + `,"note":{"a":1}}`, 0.82},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ratings, err := parseParticipationRatings(tc.raw)
			if err != nil {
				t.Fatalf("rejected %q: %v", tc.raw, err)
			}
			if *ratings.ChatIn.Score != tc.want || *ratings.Relevance.Directed {
				t.Fatalf("ratings=%+v", ratings)
			}
			if ratings.ChatIn.Reason != "顺着当前玩笑接一句很合适" {
				t.Fatalf("reason=%q", ratings.ChatIn.Reason)
			}
		})
	}
	for _, tc := range []struct{ name, raw string }{
		{"empty", ""},
		{"no_object", "抱歉，我无法评分。"},
		{"truncated_mid_string", `{"relevance":{"directed":true,"reason":"群友在延续`},
		{"truncated_before_chat_in", `{"relevance":{"directed":true,"reason":"群友"}`},
		{"missing_reason", `{"relevance":{"directed":true,"reason":" "},"chat_in":{"score":0.8,"reason":"接梗"}}`},
		{"score_out_of_range", `{"relevance":{"directed":true,"reason":"高"},"chat_in":{"score":1.8,"reason":"接梗"}}`},
		{"missing_directed", `{"relevance":{"reason":"高"},"chat_in":{"score":0.8,"reason":"接梗"}}`},
		{"first_object_is_not_ratings", `{"note":"thinking"} ` + good},
	} {
		t.Run("reject_"+tc.name, func(t *testing.T) {
			if _, err := parseParticipationRatings(tc.raw); err == nil {
				t.Fatalf("accepted %q", tc.raw)
			}
		})
	}
}

// 附和、捧场、顺口接一句本身是正常闲聊（2026-09-16 主人明确的口径），评分不能因为
// 没带新信息就把它压低。当初线上 6% 的插话以「确实/没错」开头，真正的问题不是附和，
// 是顺手给一个无法核实的判断补了一段听起来内行的理由——那是编造，仍然要压低。
func TestChatInTreatsAgreementAsChatButNotFabrication(t *testing.T) {
	prompt := ParticipationPreferences{Desire: 50}.prompt()
	for _, want := range []string{
		"像真实群友一样把握发言时机",
		"原样复读别人刚说过的话不超过 0.10",
		"对无法核实的事实或原因凭印象编造理由不超过 0.30",
	} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("闲聊评分口径缺少 %q", want)
		}
	}
	// 刻度分成三栏加换算，两头的情形和分数都还得在。
	for _, want := range []string{"群友之间正在认真私聊/争执", "向全群提出、还没人回答的问题或求助", "落在愿意接的给 0.70 到 0.95", "落在不接的给 0.05 到 0.25"} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("闲聊刻度缺失 %q", want)
		}
	}
}

func TestChatInExemptsBanterFromEvidenceTest(t *testing.T) {
	prompt := ParticipationPreferences{Desire: 50}.prompt()
	for _, want := range []string{
		"群里公开抛出的梗、吃瓜名场面或轻松话题",
		"原样复读别人刚说过的话不超过 0.10",
		"对无法核实的事实或原因凭印象编造理由不超过 0.30",
	} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("banter rule missing %q", want)
		}
	}
}

func TestParticipationLevelBoundaries(t *testing.T) {
	for level, threshold := range map[string]float64{"minimal": 0.90, "low": 0.70, "medium": 0.50, "high": 0.18} {
		if !ratingPasses(threshold, level) || ratingPasses(threshold-0.01, level) {
			t.Fatalf("boundary %s %.2f", level, threshold)
		}
		if c := (ParticipationPreferences{ChatLevel: level}).chatLevel(); c != level {
			t.Fatalf("lost %s: chat=%s", level, c)
		}
	}
	// 旧配置里存的 extreme 读作「积极参与（≥0.18）」，0.10 的明确硬噪声仍不放行。
	if c := (ParticipationPreferences{ChatLevel: "extreme"}).chatLevel(); c != "high" {
		t.Fatalf("extreme 读成了 %s，应当按 high 执行", c)
	}
	if allowed, _ := (ParticipationPreferences{ChatLevel: "extreme"}).ratingsAllow(testRatings(false, 0.10)); allowed {
		t.Fatal("旧的 extreme 配置不该放行 0.10 的硬噪声")
	}
	if ratingPasses(1, "off") || !ratingPasses(0, "always") || ratingPasses(1, "invalid") {
		t.Fatal("off/always/invalid mismatch")
	}
}
func TestParticipationRoutingWithoutHourlyQuota(t *testing.T) {
	for _, level := range []string{"minimal", "low", "medium", "high", "always"} {
		t.Run(level, func(t *testing.T) {
			provider := &capturingLLMProvider{reply: `{"relevance":{"directed":false,"reason":"群内闲聊"},"chat_in":{"score":0.9,"reason":"适合接话"}}`}
			r := NewRuntime(BotConfig{Participation: &ParticipationPreferences{ChatLevel: level, CooldownSeconds: 0}}, nilChannel{}, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) { return provider, nil })
			event := MessageEvent{Kind: EventKindGroup, GroupID: "g", UserID: "u", MessageID: "m", RawMessage: "接着聊"}
			// 关闭冷却后，已发送的闲聊数不能产生隐藏配额。
			for i := 0; i < 30; i++ {
				_, _, _, allowed := r.routeProactiveReplyBatch(context.Background(), []proactiveReplyCandidate{{Event: event, Text: event.RawMessage}})
				if !allowed {
					t.Fatalf("qualifying chat blocked after %d replies", i)
				}
				r.markChatInReplied(event)
			}
		})
	}
}

func TestParticipationRatingsRouting(t *testing.T) {
	provider := &capturingLLMProvider{}
	r := NewRuntime(BotConfig{Participation: &ParticipationPreferences{ChatLevel: "high", CooldownSeconds: 30}}, nilChannel{}, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) { return provider, nil })
	event := MessageEvent{Kind: EventKindGroup, GroupID: "g", UserID: "u", MessageID: "m", RawMessage: "接着聊"}
	// 新会话、没有历史需求或插话配额，达到档位评分就应放行。
	for _, tc := range []struct {
		directed bool
		chat     float64
		want     bool
	}{{true, 0.1, true}, {false, 0.18, true}, {false, 0.17, false}, {false, 0, false}} {
		provider.reply = fmt.Sprintf(`{"relevance":{"directed":%t,"reason":"相关度"},"chat_in":{"score":%.2f,"reason":"闲聊"}}`, tc.directed, tc.chat)
		routed, _, _, got := r.routeProactiveReplyBatch(context.Background(), []proactiveReplyCandidate{{Event: event, Text: event.RawMessage}})
		if strings.Contains(routed.routingReason, "插话概率") || strings.Contains(routed.routingReason, "闲聊门控") {
			t.Fatalf("obsolete probability gate in reason: %s", routed.routingReason)
		}
		if got != tc.want {
			t.Fatalf("%+v got %v", tc, got)
		}
	}
	r.markChatInReplied(event)
	provider.reply = `{"relevance":{"directed":false,"reason":"群内闲聊"},"chat_in":{"score":0.9,"reason":"适合接话"}}`
	// 语义判断没有闲聊冷却：刚插过话，闲聊分达标照样放行。
	if _, _, _, allowed := r.routeProactiveReplyBatch(context.Background(), []proactiveReplyCandidate{{Event: event}}); !allowed {
		t.Fatal("semantic chat-in must not be blocked by a cooldown")
	}
	provider.reply = `{"relevance":{"directed":true,"reason":"直接接话"},"chat_in":{"score":0.1,"reason":"不适合闲聊"}}`
	_, _, _, got := r.routeProactiveReplyBatch(context.Background(), []proactiveReplyCandidate{{Event: event}})
	if !got {
		t.Fatal("chat cooldown blocked relevance branch")
	}
}

// scriptedRouterProvider 按顺序返回预设回复，最后一条会一直重复。
type scriptedRouterProvider struct {
	mu      sync.Mutex
	replies []string
	calls   []llm.GenerateRequest
}

// Generate 记录请求并返回脚本里的下一条回复。
func (p *scriptedRouterProvider) Generate(_ context.Context, req llm.GenerateRequest) (*llm.GenerateResponse, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls = append(p.calls, req)
	reply := ""
	if len(p.replies) > 0 {
		reply = p.replies[0]
		if len(p.replies) > 1 {
			p.replies = p.replies[1:]
		}
	}
	return &llm.GenerateResponse{Provider: llm.ProviderOpenAICompatible, Model: "test", Text: reply}, nil
}

func (p *scriptedRouterProvider) callSnapshot() []llm.GenerateRequest {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]llm.GenerateRequest(nil), p.calls...)
}

func requestContains(req llm.GenerateRequest, needle string) bool {
	for _, message := range req.Messages {
		if strings.Contains(message.Content, needle) {
			return true
		}
	}
	return false
}

func lastParticipationRatingLog(t *testing.T, logs *captureAppLogs) map[string]any {
	t.Helper()
	for _, entry := range logs.entriesSnapshot() {
		if entry.Action == "proactive_reply_route" && entry.Metadata["ratings"] != nil {
			return entry.Metadata
		}
	}
	t.Fatal("no participation rating log")
	return nil
}

func TestParticipationRatingsRetryOnceOnParseFailure(t *testing.T) {
	valid := `{"relevance":{"directed":true,"reason":"直接问机器人"},"chat_in":{"score":0.10,"reason":"不需要闲聊"}}`
	newRuntime := func(replies ...string) (*Runtime, *scriptedRouterProvider, *captureAppLogs, MessageEvent) {
		provider := &scriptedRouterProvider{replies: replies}
		logs := &captureAppLogs{}
		r := NewRuntime(BotConfig{Participation: &ParticipationPreferences{ChatLevel: "medium", CooldownSeconds: 30}}, nilChannel{}, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) { return provider, nil })
		r.SetAppLogWriter(logs)
		return r, provider, logs, MessageEvent{Kind: EventKindGroup, GroupID: "g", UserID: "u", MessageID: "m", RawMessage: "Diana 这个怎么弄"}
	}

	r, provider, logs, event := newRuntime("我先想想怎么打分。", valid)
	routed, _, _, allowed := r.routeProactiveReplyBatch(context.Background(), []proactiveReplyCandidate{{Event: event, Text: event.RawMessage}})
	if !allowed {
		t.Fatalf("retry result ignored: %s", routed.routingReason)
	}
	calls := provider.callSnapshot()
	if len(calls) != 2 {
		t.Fatalf("calls=%d want 2", len(calls))
	}
	if requestContains(calls[0], participationRatingsRetryReminder) || !requestContains(calls[1], participationRatingsRetryReminder) {
		t.Fatalf("reminder must appear only on the retry: %+v", calls[1].Messages)
	}
	if !requestContains(calls[1], "Diana 这个怎么弄") || !requestContains(calls[1], "接话评分模块") {
		t.Fatal("retry dropped the original payload")
	}
	if metadata := lastParticipationRatingLog(t, logs); metadata["retried"] != true || metadata["parsed"] != true || metadata["allowed"] != true {
		t.Fatalf("retry log: %+v", metadata)
	}

	r, provider, logs, event = newRuntime("我先想想怎么打分。", "还是想不好。")
	routed, _, _, allowed = r.routeProactiveReplyBatch(context.Background(), []proactiveReplyCandidate{{Event: event, Text: event.RawMessage}})
	if allowed || !strings.Contains(routed.routingReason, "接话评分格式无效") {
		t.Fatalf("second failure must stay silent: allowed=%t reason=%s", allowed, routed.routingReason)
	}
	if calls := provider.callSnapshot(); len(calls) != 2 {
		t.Fatalf("retried more than once: calls=%d", len(calls))
	}
	if metadata := lastParticipationRatingLog(t, logs); metadata["retried"] != true || metadata["parsed"] != false {
		t.Fatalf("failed retry log: %+v", metadata)
	}

	r, provider, logs, event = newRuntime(valid)
	if _, _, _, allowed = r.routeProactiveReplyBatch(context.Background(), []proactiveReplyCandidate{{Event: event, Text: event.RawMessage}}); !allowed {
		t.Fatal("valid rating rejected")
	}
	if calls := provider.callSnapshot(); len(calls) != 1 {
		t.Fatalf("retried a parseable answer: calls=%d", len(calls))
	}
	if metadata := lastParticipationRatingLog(t, logs); metadata["retried"] != false {
		t.Fatalf("unexpected retry flag: %+v", metadata)
	}
}

func TestParticipationRatingsPromptAndConfig(t *testing.T) {
	for _, level := range []string{"off", "low", "medium", "high", "always"} {
		p := ParticipationPreferences{ChatLevel: level}
		prompt := p.prompt()
		// 旧协议的开关字段不能回来；directed 的 true/false 是新协议本身，不在禁用之列。
		for _, banned := range []string{"should_reply", "substance", "confidence", "category"} {
			if strings.Contains(prompt, banned) {
				t.Fatalf("prompt contains %s", banned)
			}
		}
		if !strings.Contains(prompt, `"directed"`) {
			t.Fatal("prompt must ask for directed")
		}
		if !strings.Contains(prompt, level) {
			t.Fatal("level missing")
		}
		encoded, _ := json.Marshal(PayloadFromConfig(BotConfig{Participation: &p}))
		var payload ConfigPayload
		if err := json.Unmarshal(encoded, &payload); err != nil {
			t.Fatal(err)
		}
		restored := ConfigFromPayload(payload, BotConfig{}).participationPreferences()
		if b := restored.chatLevel(); b != level {
			t.Fatalf("lost level %s", b)
		}
	}
}

// 线上被叫闭嘴、被说「没问你」之前，几乎都是这几种：几个人正快速你来我往时插进去、
// 抢答@了别人的问题、把「讨论机器人」当成「对机器人说」。自然度要先于话题有没有意思，
// 「可有可无」的分数也不能落在高档位的门槛（0.30）上。实际效果看
// TestLiveParticipationScoreAccuracy。
func TestChatInPutsNaturalnessFirst(t *testing.T) {
	prompt := ParticipationPreferences{Desire: 50}.prompt()
	for _, want := range []string{
		"插一句会打断的，最高 0.10",
		"群友之间正在认真私聊/争执",
		"问题已经被别的 bot 或群友认真回答",
		"只有 bot 在互相接话（会造成刷屏循环）",
		"只是表情、表情包、贴纸、附和、单独的链接",
		"一般不要对别人发的表情包回复",
		"梗图或普通截图里自带的问题",
		"引用本人的消息但实际是在跟别人说话",
		"已过去超过 10 分钟",
		"延迟回复后才看到当时留下的催促",
		"机器人刚说过话且没人接话",
		"真实恶意攻击、严重违规敏感话题",
		"在讨论本人（本人的功能、配置、刚才说的话）而不是对本人说",
		"“你”“你这里”默认指正在对话的那个人",
		"叫它停、闭嘴、嫌它吵、多嘴或负面嫌弃",
		"可有可无就是不接",
	} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("接话评分缺少 %q", want)
		}
	}
	levels, values := participationChatInLevelsFor(nil)
	for index, value := range values {
		if strings.Contains(levels[index], "只是纯日常无槽点的表情、表情包、贴纸、附和") && value >= 0.3 {
			t.Fatalf("“表情/附和/裸链接”一档是 %.2f，高档位会照样放行", value)
		}
	}
}

func TestParseParticipationRatingsChatInTarget(t *testing.T) {
	nested := `{"relevance":{"directed":false,"reason":"尾条在喊别人"},"chat_in":{"score":0.82,"reason":"前面截图有槽点","target":"burst_1"},"burst_1":{"directed":false,"reason":"全群分享"}}`
	ratings, err := parseParticipationRatings(nested)
	if err != nil {
		t.Fatalf("parse nested chat_in.target: %v", err)
	}
	if ratings.ChatIn.Target != "burst_1" {
		t.Fatalf("ChatIn.Target = %q, want burst_1", ratings.ChatIn.Target)
	}

	topLevel := `{"relevance":{"directed":false,"reason":"尾条在喊别人"},"chat_in":{"score":0.76,"reason":"前面截图有槽点"},"chat_in_target":"burst_2","burst_1":{"directed":false,"reason":"图"},"burst_2":{"directed":false,"reason":"配文"}}`
	ratings, err = parseParticipationRatings(topLevel)
	if err != nil {
		t.Fatalf("parse top-level chat_in_target: %v", err)
	}
	if ratings.ChatIn.Target != "burst_2" {
		t.Fatalf("fallback ChatIn.Target = %q, want burst_2", ratings.ChatIn.Target)
	}
}

func TestParticipationDecisionSpecIncludesChatInTarget(t *testing.T) {
	single := participationDecisionSpec(nil, 0)
	for _, q := range single.Questions {
		if q.Key == "chat_in_target" {
			t.Fatal("single-message decision spec should not include chat_in_target")
		}
	}

	batched := participationDecisionSpec(nil, 2)
	var targetQ *llm.DecisionQuestion
	for i := range batched.Questions {
		if batched.Questions[i].Key == "chat_in_target" {
			targetQ = &batched.Questions[i]
			break
		}
	}
	if targetQ == nil {
		t.Fatal("batched decision spec missing chat_in_target question")
	}
	if targetQ.Kind != llm.DecisionChoice || targetQ.Path != "chat_in.target" {
		t.Fatalf("unexpected chat_in_target question: %+v", *targetQ)
	}
	if len(targetQ.Options) != 3 || targetQ.Options[0].Value != "current" || targetQ.Options[1].Value != "burst_1" || targetQ.Options[2].Value != "burst_2" {
		t.Fatalf("unexpected chat_in_target options: %+v", targetQ.Options)
	}
}
