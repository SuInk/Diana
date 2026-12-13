// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package agent

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/SuInk/diana/model/llm"
)

// 线上 10-17：只读到 S45 一个赛季的公告，回复却列出「传送花」「兵线对齐」等整份
// 更新清单。复核把没原文的细节列回去，主模型改写一次后照发，复核不再跑第二次。
func TestResearchDetailReviewSendsDraftBackOnce(t *testing.T) {
	tool := &recordingSearchTool{output: `{"status":"ok","results":[{"title":"9月23日正式服S45赛季版本更新公告","url":"https://pvp.qq.com/808620","snippet":"王维上线"}]}`}
	client := &scriptedClient{responses: []string{
		`{"action":"tool","tool":"web_search","input":{"query":"王者荣耀 更新"}}`,
		`{"action":"final","content":"S45 上了王维，还加了传送花"}`,
		`{"unsupported":["传送花"]}`,
		`{"action":"final","content":"查到的是 S45 上了王维；传送花这些是印象，没查实"}`,
	}}
	runner, err := NewRunner(client, Config{MaxSteps: 4, ProtocolRepairLimit: 3, ResearchDetailReview: true}, NewToolRegistry(tool))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := runner.Run(context.Background(), Request{Messages: []llm.Message{{Role: llm.RoleUser, Content: "王者相比23年更新了哪些"}}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(resp.Text, "没查实") || len(client.requests) != 4 {
		t.Fatalf("text=%q requests=%d", resp.Text, len(client.requests))
	}
	review := requestContent(client.requests[2])
	if !strings.Contains(review, "王维上线") || !strings.Contains(review, "还加了传送花") {
		t.Fatalf("review request lacks evidence or draft:\n%s", review)
	}
	repair := requestContent(client.requests[3])
	if !strings.Contains(repair, "找不到原文：传送花") || !strings.Contains(repair, "能查原文的工具："+WebSearchToolName) {
		t.Fatalf("repair missing listed detail or tools:\n%s", repair)
	}
	if retry := client.requests[3].Messages; strings.Contains(retry[len(retry)-1].Content, "印象") {
		t.Fatalf("repair still offers to pass it off as an impression:\n%s", repair)
	}
}

func TestResearchDetailReviewPassesSupportedOrUnresearchedDrafts(t *testing.T) {
	tool := &recordingSearchTool{output: `{"status":"ok","results":[{"title":"S45","url":"https://pvp.qq.com/808620","snippet":"王维上线"}]}`}
	client := &scriptedClient{responses: []string{
		`{"action":"tool","tool":"web_search","input":{"query":"王者荣耀 更新"}}`,
		`{"action":"final","content":"S45 上了王维"}`,
		`{"unsupported":[]}`,
	}}
	runner, err := NewRunner(client, Config{MaxSteps: 4, ResearchDetailReview: true}, NewToolRegistry(tool))
	if err != nil {
		t.Fatal(err)
	}
	if resp, err := runner.Run(context.Background(), Request{Messages: []llm.Message{{Role: llm.RoleUser, Content: "王者更新了啥"}}}); err != nil || resp.Text != "S45 上了王维" || len(client.requests) != 3 {
		t.Fatalf("resp=%#v err=%v requests=%d", resp, err, len(client.requests))
	}

	chat := &scriptedClient{responses: []string{`{"action":"final","content":"晚安"}`}}
	runner, err = NewRunner(chat, Config{MaxSteps: 2, ResearchDetailReview: true}, NewToolRegistry(tool))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := runner.Run(context.Background(), Request{Messages: []llm.Message{{Role: llm.RoleUser, Content: "晚安"}}}); err != nil || len(chat.requests) != 1 {
		t.Fatalf("review ran without research: err=%v requests=%d", err, len(chat.requests))
	}
}

func TestPlainTextResearchReview(t *testing.T) {
	for _, tc := range []struct {
		name, verdict, want string
		rewrite             bool
	}{
		{"unsupported", `{"unsupported":["所有地区"]}`, "目前只看到三个城市试点", true},
		{"supported", `{"unsupported":[]}`, "所有地区都已开放", false},
		{"malformed", "invalid", unverifiedReply, false},
		{"missing", "{}", unverifiedReply, false},
		{"empty", "", unverifiedReply, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tool := &recordingSearchTool{output: `{"results":[{"title":"试点通知","snippet":"本月仅在三个城市试点"}]}`}
			client := &mixedReplyClient{responses: []*llm.GenerateResponse{
				{ToolCalls: []llm.ToolCall{{ID: "t1", Name: WebSearchToolName, Arguments: map[string]any{"query": "范围"}}}},
				{Text: "所有地区都已开放"},
				{Text: tc.verdict},
				{Text: "目前只看到三个城市试点"},
			}}
			r, err := NewRunner(client, Config{PlainTextReplyMode: true, ResearchDetailReview: true, MaxSteps: 4}, NewToolRegistry(tool))
			if err != nil {
				t.Fatal(err)
			}
			resp, err := r.Run(context.Background(), Request{Messages: []llm.Message{
				{Role: llm.RoleUser, Content: "# 最近消息\n...\n\n# 最后消息\n开放范围呢\n\n# 记忆与背景\n不相干的记忆"},
				{Role: llm.RoleUser, Content: "旁听提示", Transient: true},
			}})
			if err != nil {
				t.Fatal(err)
			}
			want, count := tc.want, 3
			if tc.rewrite {
				count = 4
			}
			if resp.Text != want || len(client.requests) != count || tool.calls != 1 {
				t.Fatalf("text=%q calls=%d tools=%d", resp.Text, len(client.requests), tool.calls)
			}
			check := requestContent(client.requests[2])
			if !strings.Contains(check, "开放范围呢") || !strings.Contains(check, "三个城市") || strings.Contains(check, "不相干的记忆") || strings.Contains(check, "旁听提示") {
				t.Fatalf("unexpected review context: %s", check)
			}
			if tc.rewrite && !strings.Contains(requestContent(client.requests[3]), "找不到原文：所有地区") {
				t.Fatal("missing feedback")
			}
		})
	}
}

func TestDirectDraftReview(t *testing.T) {
	const draft = "当然得先去窗口登记，所有地区都必须在三天内完成这一步"
	for _, tc := range []struct {
		name, question, draft string
		directed, rewrite     bool
	}{
		{"advice", "我该怎么办", draft, true, true},
		{"shortExplanation", "续费怎么算", "得补差价，优惠已结束", true, true},
		{"punctuation", "好久不见", "你来啦！！", true, false},
		{"ambient", "我该怎么办", draft, false, false},
		{"chat", "好久不见", "你来啦", true, false},
		{"decorated", "好久不见", "<message>好久不见</message><sticker>s_abcde</sticker>", true, false},
		{"mentions", "提醒大家", "[CQ:at,qq=u_test] [CQ:at,qq=u_peer] 看一下", true, false},
		{"quote", "没懂\n<quoted_message>刚才的说法</quoted_message>", "怎么啦", true, true},
		{"collapsedQuote", "<quote id='m_demo'/>这个功能真发布了？", "这版本是虚构的", true, true},
		{"oldQuote", "在吗\n\n# 记忆与背景\n<quoted_message>别的事</quoted_message>", "在啊", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := &mixedReplyClient{responses: []*llm.GenerateResponse{
				{Text: tc.draft}, {Text: `{"unsupported":["未经核实"]}`}, {Text: "改写"},
			}}
			r, err := NewRunner(client, Config{PlainTextReplyMode: true, ResearchDetailReview: true}, NewToolRegistry())
			if err != nil {
				t.Fatal(err)
			}
			resp, err := r.Run(context.Background(), Request{Directed: tc.directed, Messages: []llm.Message{
				{Role: llm.RoleUser, Content: "# 最近消息\n<quoted_message>旧引用</quoted_message>\n\n# 最后消息\n" + tc.question},
				{Role: llm.RoleUser, Content: "状态", Transient: true},
			}})
			want, count := tc.draft, 1
			if tc.rewrite {
				want, count = unverifiedReply, 3
				if len(client.requests) == count && strings.Contains(requestContent(client.requests[2]), tc.draft) {
					t.Fatal("不应把未发送的答案当成上文")
				}
			}
			if err != nil || len(client.requests) != count || resp.Text != want {
				t.Fatalf("resp=%v requests=%d err=%v", resp, len(client.requests), err)
			}
		})
	}
}

func TestDirectReviewClarificationIsPlainTextOnly(t *testing.T) {
	for _, tc := range []struct {
		verdict string
		want    string
	}{
		{`{"unsupported":["一定要续费"],"clarification":"你用的哪个方案？"}`, "你用的哪个方案？"},
		{`{"unsupported":["一定要续费"],"clarification":"<silent/>"}`, unverifiedReply},
		{`{"unsupported":["一定要续费"],"clarification":"看看 u_12345"}`, unverifiedReply},
		{`{"unsupported":[],"clarification":"多余的追问"}`, "一定要续费，所有地区都涨价了"},
	} {
		client := &mixedReplyClient{responses: []*llm.GenerateResponse{
			{Text: "一定要续费，所有地区都涨价了"}, {Text: tc.verdict}, {Text: "重新核实"},
		}}
		r, err := NewRunner(client, Config{PlainTextReplyMode: true, ResearchDetailReview: true}, NewToolRegistry())
		if err != nil {
			t.Fatal(err)
		}
		resp, err := r.Run(context.Background(), Request{Directed: true, Messages: []llm.Message{{Role: llm.RoleUser, Content: "能继续用吗"}}})
		if err != nil || resp.Text != tc.want || (tc.want != unverifiedReply && len(client.requests) != 2) {
			t.Fatalf("verdict=%s resp=%v err=%v requests=%d", tc.verdict, resp, err, len(client.requests))
		}
	}
}

func TestDirectReviewDistinguishesSentHistoryFromDraft(t *testing.T) {
	for _, tc := range []struct {
		name     string
		previous llm.Message
		sent     bool
	}{
		{"transcript", llm.Message{Role: llm.RoleAssistant, Content: "以前的回答", Priority: llm.MessagePriorityHistory}, true},
		{"draft", llm.Message{Role: llm.RoleAssistant, Content: "以前的回答"}, false},
		{"temporary", llm.Message{Role: llm.RoleAssistant, Content: "以前的回答", Priority: llm.MessagePriorityHistory, Transient: true}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := &purposeCapturingReviewClient{}
			r, err := NewRunner(client, Config{ResearchDetailReview: true}, NewToolRegistry())
			if err != nil {
				t.Fatal(err)
			}
			r.reviewUnsupportedDetails(context.Background(), []llm.Message{tc.previous, {Role: llm.RoleUser, Content: "何时开放"}}, "已经开放，马上就能用", nil)
			if len(client.requests) != 1 {
				t.Fatalf("requests=%d", len(client.requests))
			}
			check := requestContent(client.requests[0])
			if strings.Contains(check, "以前的回答") != tc.sent || strings.Contains(check, reviewPreviousReply) != tc.sent {
				t.Fatalf("review context = %s", check)
			}
		})
	}
}

func TestDirectReviewAcceptsNewEvidence(t *testing.T) {
	tool := &recordingSearchTool{output: `{"results":[{"title":"公告","snippet":"下周开始试点"}]}`}
	client := &mixedReplyClient{responses: []*llm.GenerateResponse{
		{Text: "已经全部开放了，可以直接用"},
		{Text: `{"needs_search":true,"clarification":"你问的是哪天？"}`},
		{ToolCalls: []llm.ToolCall{{ID: "s", Name: WebSearchToolName, Arguments: map[string]any{"query": "开放时间"}}}},
		{Text: "公告写的是下周开始试点"},
		{Text: `{"unsupported":[]}`},
	}}
	r, err := NewRunner(client, Config{PlainTextReplyMode: true, ResearchDetailReview: true, MaxSteps: 4}, NewToolRegistry(tool))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := r.Run(context.Background(), Request{Directed: true, Messages: []llm.Message{{Role: llm.RoleUser, Content: "开放了吗"}}})
	if err != nil || resp.Text != "公告写的是下周开始试点" || tool.calls != 1 || len(client.requests) != 5 {
		t.Fatalf("resp=%v err=%v tools=%d requests=%d", resp, err, tool.calls, len(client.requests))
	}
	if !strings.Contains(requestContent(client.requests[1]), "needs_search") || !strings.Contains(requestContent(client.requests[4]), "下周开始试点") {
		t.Fatal("补查前应判断是否需要搜索，补查后应按实际材料核对")
	}
	lookup := client.requests[2]
	if lookup.ToolChoice != "" || len(lookup.Tools) != 1 || lookup.Tools[0].Name != WebSearchToolName ||
		!strings.Contains(requestContent(lookup), "开放了吗") || strings.Contains(requestContent(lookup), "全部开放") {
		t.Fatal("补查应只提供网页检索和原问题，不强制 tool_choice 或重复草稿")
	}
}

func TestDirectReviewHistoryIsNotExternalEvidence(t *testing.T) {
	history := &familyTestTool{name: "chat_history", schema: toolObjectSchema([]string{"query"}, map[string]any{"query": toolStringParam("关键词")})}
	web := &recordingSearchTool{output: `{"results":[{"title":"文档","snippet":"面向试用用户"}]}`}
	client := &mixedReplyClient{responses: []*llm.GenerateResponse{
		{ToolCalls: []llm.ToolCall{{ID: "h", Name: history.name, Arguments: map[string]any{"query": "试用"}}}},
		{Text: "大家说行，那肯定都开放了"},
		{Text: `{"needs_search":true}`},
		{ToolCalls: []llm.ToolCall{{ID: "w", Name: WebSearchToolName, Arguments: map[string]any{"query": "试用范围"}}}},
		{Text: "文档写的是试用用户"},
		{Text: `{"unsupported":[]}`},
	}}
	r, err := NewRunner(client, Config{PlainTextReplyMode: true, ResearchDetailReview: true, MaxSteps: 5}, NewToolRegistry(history, web))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := r.Run(context.Background(), Request{Directed: true, Messages: []llm.Message{{Role: llm.RoleUser, Content: "这个项目的试用有条件吗"}}})
	if err != nil || len(history.inputs) != 1 || web.calls != 1 || len(client.requests) != 6 || resp.Text != "文档写的是试用用户" {
		t.Fatalf("resp=%v err=%v history=%d web=%d requests=%d", resp, err, len(history.inputs), web.calls, len(client.requests))
	}
	if len(client.requests[3].Tools) != 1 || len(client.requests[4].Tools) != 2 || strings.Contains(requestContent(client.requests[3]), history.name) {
		t.Fatal("补查应隔离历史工具，下一步应恢复正常工具")
	}
	if strings.Contains(requestContent(client.requests[2]), history.name) || strings.Contains(requestContent(client.requests[5]), history.name) {
		t.Fatal("不应把群聊检索交给外部证据复核")
	}
}

func TestDirectReviewEmptySearchCannotSupportReply(t *testing.T) {
	tool := &familyTestTool{name: WebSearchToolName, schema: WebSearchInputSchema()}
	registry := NewToolRegistry(tool)
	registry.RegisterFamily(SearchToolFamily())
	client := &mixedReplyClient{responses: []*llm.GenerateResponse{
		{Text: "没问题，最新版已经支持了"},
		{Text: `{"needs_search":true}`},
		{ToolCalls: []llm.ToolCall{{ID: "lookup", Name: SearchFamilyName, Arguments: map[string]any{"action": "web", "query": "支持范围"}}}},
		{Text: "我查过了，最新版支持"},
	}}
	r, err := NewRunner(client, Config{PlainTextReplyMode: true, ResearchDetailReview: true, MaxSteps: 4}, registry)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := r.Run(context.Background(), Request{Directed: true, Messages: []llm.Message{{Role: llm.RoleUser, Content: "现在支持了吗"}}})
	if err != nil || resp.Text != unverifiedReply || len(tool.inputs) != 1 || len(client.requests) != 4 {
		t.Fatalf("resp=%v err=%v tools=%d requests=%d", resp, err, len(tool.inputs), len(client.requests))
	}
	if got := client.requests[2]; len(got.Tools) != 1 || got.Tools[0].Name != SearchFamilyName || got.ToolChoice != "" {
		t.Fatal("合并工具只在补查步指定搜索族")
	}
}

func TestLookupRejectsOtherActionsAndUnverifiedText(t *testing.T) {
	for _, reply := range []*llm.GenerateResponse{
		{Text: "我已经查到，支持了"},
		{ToolCalls: []llm.ToolCall{
			{ID: "a", Name: SearchFamilyName, Arguments: map[string]any{"action": "web", "query": "发布说明"}},
			{ID: "b", Name: SearchFamilyName, Arguments: map[string]any{"action": "chat", "query": "成员"}},
		}},
	} {
		web := &recordingSearchTool{}
		history := &familyTestTool{name: "chat_history", schema: toolObjectSchema([]string{"query"}, map[string]any{"query": toolStringParam("关键词")})}
		registry := NewToolRegistry(web, history)
		registry.RegisterFamily(ToolFamily{Name: SearchFamilyName, Members: []ToolFamilyMember{
			{Action: "web", Tool: WebSearchToolName}, {Action: "chat", Tool: history.name},
		}})
		client := &mixedReplyClient{responses: []*llm.GenerateResponse{
			{Text: "我记得，最新版本支持了"}, {Text: `{"needs_search":true}`}, reply,
		}}
		r, err := NewRunner(client, Config{PlainTextReplyMode: true, ResearchDetailReview: true, MaxSteps: 4}, registry)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := r.Run(context.Background(), Request{Directed: true, Messages: []llm.Message{{Role: llm.RoleUser, Content: "新版支持吗"}}})
		if err != nil || resp.Text != unverifiedReply || web.calls != 0 || len(history.inputs) != 0 || len(client.requests) != 3 {
			t.Fatalf("补查不能混入其他操作或无依据断言：%v %v", resp, err)
		}
	}
}

func TestResearchStepsFilterByExecutionAndSource(t *testing.T) {
	steps := []Step{
		{Tool: "browser_render", Skipped: true, Output: "skipped"},
		{Tool: "read", Error: "missing", Output: "failed"},
		{Tool: "bash", Output: `{"exit_code":1,"output":"failed"}`},
		{Tool: "bash", Output: `{"exit_code":0,"output":" "}`},
		{Tool: "bash", Output: `{"exit_code":0,"output":"data","cwd":"private"}`},
		{Tool: "github_read_file", Output: "source"},
		{Tool: "memory", Output: "private"},
		{Tool: "send", Output: "sent"},
		{Tool: "bash", Output: `{"output":"still running"}`},
		{Tool: WebSearchToolName, Output: `{"status":"no_results","results":[]}`},
	}
	got := researchSteps(steps)
	if len(got) != 2 || got[0].Output != "data" || got[1].Output != "source" || !strings.Contains(steps[4].Output, "cwd") {
		t.Fatalf("sources = %#v", got)
	}
}

func TestParseUnsupportedDetails(t *testing.T) {
	for text, want := range map[string]string{
		"```json\n{\"unsupported\":[\"传送花\",\" \",\"兵线对齐\"]}\n```": "传送花、兵线对齐",
		`{"unsupported":[]}`: "",
		"看不懂":                "",
	} {
		if got := parseUnsupportedDetails(text).unsupported; got != want {
			t.Errorf("parse(%q) = %q, want %q", text, got, want)
		}
	}
}

type purposeCapturingReviewClient struct {
	deadline  time.Time
	hidden    bool
	purpose   string
	fallbacks []string
	requests  []llm.GenerateRequest
	failFirst bool
}

func (c *purposeCapturingReviewClient) Generate(ctx context.Context, req llm.GenerateRequest) (*llm.GenerateResponse, error) {
	c.deadline, _ = ctx.Deadline()
	c.hidden = llm.HiddenOutput(ctx)
	c.purpose = llm.CallPurpose(ctx)
	c.fallbacks = append(c.fallbacks, req.ReasoningEffortFallback)
	c.requests = append(c.requests, req)
	if c.failFirst && len(c.requests) == 1 {
		return nil, errors.New("image unsupported")
	}
	return &llm.GenerateResponse{Text: `{"unsupported":[]}`}, nil
}

func TestLookupReviewDeadline(t *testing.T) {
	client := &purposeCapturingReviewClient{}
	runner, err := NewRunner(client, Config{MaxSteps: 2, ResearchDetailReview: true}, NewToolRegistry(&recordingSearchTool{}))
	if err != nil {
		t.Fatal(err)
	}
	review := func(ctx context.Context, steps []Step) {
		t.Helper()
		client.deadline = time.Time{}
		runner.reviewUnsupportedDetails(ctx, []llm.Message{{Role: llm.RoleUser, Content: "申请有条件吗"}}, "可以直接报名，所有人都参加得了", steps)
		if client.deadline.IsZero() {
			t.Fatal("复核须有截止时间")
		}
	}
	start := time.Now()
	review(context.Background(), nil)
	if !client.deadline.After(start.Add(15*time.Second)) || client.deadline.After(time.Now().Add(30*time.Second)) {
		t.Fatalf("补查判断截止时间 %v", client.deadline)
	}
	review(context.Background(), []Step{{Tool: WebSearchToolName, Output: "有年龄限制"}})
	if client.deadline.After(time.Now().Add(15 * time.Second)) {
		t.Fatal("已有资料的复核不延长")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	review(ctx, nil)
	if limit, _ := ctx.Deadline(); !client.deadline.Equal(limit) {
		t.Fatal("补查判断应遵守本轮截止时间")
	}
}

func TestResearchDetailReviewTagsCallPurpose(t *testing.T) {
	client := &purposeCapturingReviewClient{}
	runner, err := NewRunner(client, Config{MaxSteps: 2, ResearchDetailReview: true}, NewToolRegistry(&recordingSearchTool{}))
	if err != nil {
		t.Fatal(err)
	}
	steps := []Step{{Tool: WebSearchToolName, Output: `{"results":[{"title":"t","snippet":"王维上线"}]}`}}
	if got := runner.reviewUnsupportedDetails(context.Background(), []llm.Message{{Role: llm.RoleUser, Content: "更新了啥"}}, "王维上线", steps).unsupported; got != "" {
		t.Fatalf("unexpected unsupported details: %q", got)
	}
	if !client.hidden || client.purpose != ResearchDetailReviewPurpose {
		t.Fatalf("hidden=%v purpose=%q, want true %q", client.hidden, client.purpose, ResearchDetailReviewPurpose)
	}
	if len(client.fallbacks) != 1 || client.fallbacks[0] != researchReviewReasoningFallback {
		t.Fatalf("ReasoningEffortFallback = %v, want [%q]", client.fallbacks, researchReviewReasoningFallback)
	}
}

func TestResearchDetailReviewPreservesRecentHistoryPartsAndImagesOverMemoryNoise(t *testing.T) {
	history := []llm.Message{
		{Role: llm.RoleUser, Content: "[历史 15:25] E：发了图「Pro 和 Ultra 的 Neon 指纹不一样」", Priority: llm.MessagePriorityHistory},
		{Role: llm.RoleUser, Content: "[历史 17:29] 平行四边形：测出来 Neon 置信度 59.3%，混了 35% Hydrogen", Priority: llm.MessagePriorityRecentHistory},
		{Role: llm.RoleAssistant, ToolCalls: []llm.ToolCall{{ID: llm.HistoryReplyCallIDPrefix + "1", Name: finalizeToolName, Arguments: map[string]any{"text": "我帮你看看"}}}, Priority: llm.MessagePriorityRecentHistory},
		{Role: llm.RoleTool, ToolCallID: llm.HistoryReplyCallIDPrefix + "1", ToolName: finalizeToolName, Content: historyReplyResult, Priority: llm.MessagePriorityRecentHistory},
		{Role: llm.RoleUser, Content: "[跨群历史 2026-10-01] 无关跨群发言 " + strings.Repeat("甲", 1800), Priority: llm.MessagePriorityMemory},
		{Role: llm.RoleUser, Content: "【关系、权限与分层长期记忆】\n" + strings.Repeat("记忆噪声", 900), Priority: llm.MessagePriorityMemory},
		{Role: llm.RoleUser, Content: "【你的零花钱】\n余额 100", Priority: llm.MessagePriorityMemory},
		{
			Role:     llm.RoleUser,
			Priority: llm.MessagePriorityCurrent,
			Parts: []llm.ContentPart{
				{Type: llm.ContentPartText, Text: "<sender_earlier_images>\n同一发言者稍早发的图（候选）\n图1：菜单价格 18 块\n</sender_earlier_images>"},
				{Type: llm.ContentPartImageURL, ImageURL: "https://example.test/menu.png"},
			},
		},
		{Role: llm.RoleUser, Content: "【你另一条回复刚发到了这里，由运行时告知】\n- 刚发过：推文 @zeddotdev", Priority: llm.MessagePriorityCurrent},
		{Role: llm.RoleUser, Content: "【当前需要回复的消息】你觉得呢", Priority: llm.MessagePriorityCurrent},
	}

	question, images := researchReviewQuestionAndImages(history)
	for _, want := range []string{"Neon 指纹不一样", "59.3%", "我帮你看看", "菜单价格 18 块", "推文 @zeddotdev", "你觉得呢"} {
		if !strings.Contains(question, want) {
			t.Fatalf("question missing %q:\n%s", want, question)
		}
	}
	for _, noise := range []string{"无关跨群发言", "记忆噪声", "你的零花钱"} {
		if strings.Contains(question, noise) {
			t.Fatalf("question retained noise %q:\n%s", noise, question)
		}
	}
	if len(images) != 1 || images[0].ImageURL != "https://example.test/menu.png" {
		t.Fatalf("images = %#v", images)
	}

	// 即使为复核单独配了纯文本模型并在带图请求失败时，也要自动退回纯文本完成复核。
	client := &purposeCapturingReviewClient{failFirst: true}
	runner, err := NewRunner(client, Config{MaxSteps: 2, ResearchDetailReview: true}, NewToolRegistry(&recordingSearchTool{}))
	if err != nil {
		t.Fatal(err)
	}
	steps := []Step{{Tool: WebSearchToolName, Output: `{"results":[{"title":"t","snippet":"s"}]}`}}
	runner.reviewUnsupportedDetails(context.Background(), history, `<diana-quote id="im_message_123"/>就选 18 块的<diana-message/>补充一句`, steps)
	if len(client.requests) != 2 || len(client.requests[0].Messages[1].Parts) == 0 || len(client.requests[1].Messages[1].Parts) != 0 {
		t.Fatalf("expected multimodal attempt then text fallback, requests = %#v", client.requests)
	}
	// 续接多轮时前缀里保留着前几轮的【当前需要回复的消息】，只能按最后一轮起算 current，
	// 不能让旧轮次把最新【当前需要回复的消息】和【你另一条回复刚发到了这里】挤出预算。
	continued := []llm.Message{
		{Role: llm.RoleUser, Content: "【当前需要回复的消息】" + strings.Repeat("旧轮问题与长图描述", 450)},
		{Role: llm.RoleUser, Content: "【当前需要回复的消息】" + strings.Repeat("上一轮长图描述", 450)},
		{Role: llm.RoleUser, Content: "【当前需要回复的消息】小霜看下这是哪个推文"},
		{Role: llm.RoleUser, Content: "【你另一条回复刚发到了这里，由运行时告知】\n- 刚发过：Twitter @mizorewww 引用推文 @zeddotdev"},
	}
	contQuestion, _ := researchReviewQuestionAndImages(continued)
	if !strings.Contains(contQuestion, "小霜看下这是哪个推文") || !strings.Contains(contQuestion, "引用推文 @zeddotdev") {
		t.Fatalf("continuation current/interjection squeezed out by older turns:\n%s", contQuestion)
	}
}

func TestResearchReviewEvidencePrioritizesRecentStepsAndCompactChatHistory(t *testing.T) {
	steps := []Step{
		{Tool: WebSearchToolName, Output: `{"results":[{"title":"早先搜索","snippet":"噪声内容"}]}`},
		{Tool: browserRenderToolName, Output: `{"pages":[{"title":"JS Bundle","url":"https://x.test","text":"` + strings.Repeat("bundle ", 2000) + `"}]}`},
		{Tool: WebSearchToolName, Output: `{"results":[{"title":"早先搜索","snippet":"噪声内容"}]}`},
		{Tool: codeModeToolName, Output: strings.Repeat("codemode聚合", 1500)},
		{Tool: browserRenderToolName, Output: `{"pages":[{"title":"Winc Issue #551","url":"https://github.com/DEEIX-AI/Winc/issues/551","text":"维护者在 Issue #551 回复后续将模块化支持 LSP"}]}`},
		{Tool: "chat_history", Output: `{"guidance":"` + strings.Repeat("模板说明", 500) + `","message":"` + strings.Repeat("规则话术", 500) + `","query":"zeddotdev","page_window":"16:00~16:30","items":[{"local_time":"16:20","sender":"雨夹雪","text":"刚发了引用 @zeddotdev 的推文"}]}`},
	}

	got := researchReviewEvidence(steps)
	if !strings.Contains(got, "Issue #551") || !strings.Contains(got, "刚发了引用 @zeddotdev 的推文") {
		t.Fatalf("latest browser/chat_history evidence dropped:\n%s", got)
	}
	if strings.Contains(got, "模板说明") || strings.Contains(got, "规则话术") {
		t.Fatalf("chat_history boilerplate leaked into review evidence:\n%s", got)
	}
	if strings.Count(got, "早先搜索") != 1 {
		t.Fatalf("duplicate search evidence count = %d, want 1", strings.Count(got, "早先搜索"))
	}
	// 原始顺序保留（Issue #551 在 chat_history 之前）。
	if strings.Index(got, "Issue #551") > strings.Index(got, "刚发了引用 @zeddotdev 的推文") {
		t.Fatalf("chronological order broken:\n%s", got)
	}
}

func TestParseUnsupportedDetailsSkipsInternalAliasesAndTags(t *testing.T) {
	raw := `{"unsupported":["im_message_f4dc16875641","im_user_3bc0ac665dc3","<diana-quote id=\"im_message_1\"/>","<diana-message/>","2027年1月8日"]}`
	if got := parseUnsupportedDetails(raw).unsupported; got != "2027年1月8日" {
		t.Fatalf("parseUnsupportedDetails = %q, want %q", got, "2027年1月8日")
	}
}

func TestRunnerPassesMidLoopInterjectionToResearchDetailReview(t *testing.T) {
	q := &queuedInterjections{}
	tool := &recordingSearchTool{output: `{"status":"ok","results":[{"title":"zed","snippet":"Zed blog"}]}`}
	var seenInterjection bool
	client := &scriptedClient{responses: []string{
		`{"action":"tool","tool":"web_search","input":{"query":"zed"}}`,
		`{"action":"final","content":"刚才那条推文是 @zeddotdev 的"}`,
		`{"unsupported":[]}`,
	}}
	// 通过 Interjections 在 tool 结束后、send 前插入运行通知，再让 review 检查请求体是否包含该通知。
	wrapped := &interjectionCheckingReviewClient{
		inner: client,
		onTurn: func(turn int, req llm.GenerateRequest) {
			if turn == 2 {
				q.push("【你另一条回复刚发到了这里，由运行时告知】\n- 刚发出：推文 @zeddotdev")
			}
			if turn == 3 {
				seenInterjection = strings.Contains(requestContent(req), "推文 @zeddotdev")
			}
		},
	}
	runner, err := NewRunner(wrapped, Config{MaxSteps: 4, ResearchDetailReview: true}, NewToolRegistry(tool))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := runner.Run(context.Background(), Request{Messages: []llm.Message{{Role: llm.RoleUser, Content: "是哪条推文"}}, Interjections: q})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Text == "" || !seenInterjection {
		t.Fatalf("review did not observe mid-loop interjection: seen=%v text=%q", seenInterjection, resp.Text)
	}
}

type interjectionCheckingReviewClient struct {
	inner  *scriptedClient
	turn   int
	onTurn func(int, llm.GenerateRequest)
}

func (c *interjectionCheckingReviewClient) Generate(ctx context.Context, req llm.GenerateRequest) (*llm.GenerateResponse, error) {
	c.turn++
	if c.onTurn != nil {
		c.onTurn(c.turn, req)
	}
	return c.inner.Generate(ctx, req)
}

func TestReviewSeparatesSearchSnippetsFromPageText(t *testing.T) {
	evidence := researchReviewEvidence([]Step{
		{Tool: WebSearchToolName, Output: `{"results":[{"title":"全线提速","snippet":"部分线路试点"}]}`},
		{Tool: browserRenderToolName, Output: `{"url":"https://example.org","text":"东线试运行"}`},
	})
	if strings.Count(evidence, "未核对正文") != 1 || !strings.Contains(evidence, "部分线路试点") || !strings.Contains(evidence, "东线试运行") {
		t.Fatal(evidence)
	}
}

func TestChatReviewDecidesByEvidenceNotLengthOrEnvelope(t *testing.T) {
	for _, tc := range []struct {
		name, question, draft   string
		proactive, send, search bool
	}{
		{"casual", "一起玩吗", "好呀", true, false, false},
		{"calculation", "三加四", "七", false, false, false},
		{"shortFact", "报名开放了吗", "开放了", false, false, true},
		{"proactiveFact", "报名开放了吗", "大概只有受邀用户可以参加，你再等几天就行", true, false, true},
		{"sendFact", "报名开放了吗", "没开放", false, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			draft := &llm.GenerateResponse{Text: tc.draft}
			if tc.send {
				draft = &llm.GenerateResponse{ToolCalls: []llm.ToolCall{{ID: "s", Name: finalizeToolName, Arguments: map[string]any{"messages": []any{tc.draft}}}}}
			}
			verdict, want, calls, searches := `{"unsupported":[]}`, tc.draft, 2, 0
			if tc.search {
				verdict, want, calls, searches = `{"needs_search":true}`, "公告说已开放报名", 5, 1
			}
			web := &recordingSearchTool{output: `{"results":[{"title":"公告","snippet":"已开放报名"}]}`}
			client := &mixedReplyClient{responses: []*llm.GenerateResponse{
				draft, {Text: verdict},
				{ToolCalls: []llm.ToolCall{{ID: "a", Name: WebSearchToolName, Arguments: map[string]any{"query": "开放报名"}}}},
				{Text: "公告说已开放报名"}, {Text: `{"unsupported":[]}`},
			}}
			r, err := NewRunner(client, Config{PlainTextReplyMode: true, PlainTextAllowSendTool: true, ResearchDetailReview: true, MaxSteps: 4}, NewToolRegistry(web))
			if err != nil {
				t.Fatal(err)
			}
			defer r.Close()
			resp, err := r.Run(context.Background(), Request{Directed: !tc.proactive, Proactive: tc.proactive, Messages: []llm.Message{{Role: llm.RoleUser, Content: tc.question}}})
			if err != nil || len(client.requests) != calls || web.calls != searches || resp.Text != want {
				t.Fatalf("reply=%v err=%v calls=%d searches=%d", resp, err, len(client.requests), web.calls)
			}
		})
	}
}

func TestReviewOnlyUsesReadOnlyConversationTools(t *testing.T) {
	for _, op := range []string{"search", "read", "forget", ""} {
		steps := []Step{{Tool: "memory", Input: map[string]any{"operation": op}}, {Tool: finalizeToolName}}
		if canReviewWithoutSources(steps) != (op == "search" || op == "read") {
			t.Fatalf("unexpected review for memory %q", op)
		}
	}
}

func TestDirectReplyUnavailableReviewDoesNotPublishGuess(t *testing.T) {
	for _, proactive := range []bool{true, false} {
		client := &mixedReplyClient{responses: []*llm.GenerateResponse{{Text: "大概是这里还没有开放预约，你下个月再来就行了"}, {Text: "invalid"}}}
		r, err := NewRunner(client, Config{PlainTextReplyMode: true, ResearchDetailReview: true, MaxSteps: 4}, NewToolRegistry(&recordingSearchTool{}))
		if err != nil {
			t.Fatal(err)
		}
		resp, err := r.Run(context.Background(), Request{Directed: !proactive, Proactive: proactive, Messages: []llm.Message{{Role: llm.RoleUser, Content: "能约了吗"}}})
		if err != nil || len(client.requests) != 2 || resp.Silent != proactive || (!proactive && resp.Text != unverifiedReply) || (proactive && resp.Text != "") {
			t.Fatalf("reply=%v err=%v calls=%d", resp, err, len(client.requests))
		}
	}
}

func TestDirectLookupChecksRewrittenClaimOnce(t *testing.T) {
	for _, verdict := range []string{`{"unsupported":["设备太旧"]}`, `{"unsupported":[]}`, "invalid"} {
		web := &recordingSearchTool{output: `{"results":[{"title":"公告","snippet":"需要更新客户端"}]}`}
		rewritten := "设备太旧了，换一台吧"
		if verdict == `{"unsupported":[]}` {
			rewritten = "公告说要更新客户端"
		}
		client := &mixedReplyClient{responses: []*llm.GenerateResponse{
			{Text: "看来是账号还没开通，等一天再试试"},
			{Text: `{"needs_search":true}`},
			{ToolCalls: []llm.ToolCall{{ID: "a", Name: WebSearchToolName, Arguments: map[string]any{"query": "故障公告"}}}},
			{Text: "服务器维护中"}, {Text: `{"unsupported":["服务器维护"]}`},
			{Text: rewritten}, {Text: verdict},
		}}
		r, err := NewRunner(client, Config{PlainTextReplyMode: true, ResearchDetailReview: true, MaxSteps: 5, ProtocolRepairLimit: 3}, NewToolRegistry(web))
		if err != nil {
			t.Fatal(err)
		}
		resp, err := r.Run(context.Background(), Request{Directed: true, Messages: []llm.Message{{Role: llm.RoleUser, Content: "怎么连不上了"}}})
		want := unverifiedReply
		if verdict == `{"unsupported":[]}` {
			want = rewritten
		}
		if err != nil || resp.Text != want || len(client.requests) != 7 || web.calls != 1 {
			t.Fatalf("reply=%v err=%v requests=%d", resp, err, len(client.requests))
		}
	}
}

func TestDirectLookupFocusesOnReferencedImage(t *testing.T) {
	r, err := NewRunner(&mixedReplyClient{}, Config{}, NewToolRegistry(&recordingSearchTool{}))
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	const history = "# 最近消息\n旁人在聊旅行计划\n\n# 最后消息\n"
	const image = "<quote id='m_demo'/>这是什么\n【当前消息引用的历史图片仍未附加原图】\n<image message_id=m_demo>圈出 Example Pro 2</image>"
	for _, tc := range []struct {
		question    string
		keepHistory bool
	}{
		{image, false},
		{"这个计划还有哪些条件？", true},
		{image + "\n# 最后消息\n那旅行计划呢？", true},
	} {
		req := llm.GenerateRequest{Tools: []llm.ToolDefinition{{Name: WebSearchToolName}}}
		if !r.prepareLookup(&req, []llm.Message{{Role: llm.RoleUser, Content: history + tc.question}}) {
			t.Fatal("未生成补查请求")
		}
		got := req.Messages[1].Content
		if strings.Contains(got, "旁人在聊") != tc.keepHistory || !strings.Contains(got, tc.question) {
			t.Fatalf("补查上下文不匹配 %q", got)
		}
	}
}

func TestDirectReviewAfterProgressAndChatSearch(t *testing.T) {
	history := &familyTestTool{name: "chat_history", schema: toolObjectSchema([]string{"query"}, map[string]any{"query": toolStringParam("关键词")})}
	web := &recordingSearchTool{output: `{"results":[{"title":"项目说明","snippet":"本地网关，可以接入已有订阅"}]}`}
	registry := NewToolRegistry(web, history)
	registry.RegisterFamily(ToolFamily{Name: SearchFamilyName, Members: []ToolFamilyMember{
		{Action: "web", Tool: WebSearchToolName}, {Action: "chat", Tool: history.name},
	}})
	client := &mixedReplyClient{responses: []*llm.GenerateResponse{
		{Text: "我去翻翻之前的记录", ToolCalls: []llm.ToolCall{{ID: "h", Name: SearchFamilyName, Arguments: map[string]any{"action": "chat", "query": "Example"}}}},
		{Text: "Example 是个中转站，按月订阅的那种"},
		{Text: `{"needs_search":true}`},
		{ToolCalls: []llm.ToolCall{{ID: "w", Name: SearchFamilyName, Arguments: map[string]any{"action": "web", "query": "Example 网关"}}}},
		{Text: "项目说明写的是本地网关，可以接入已有订阅"},
		{Text: `{"unsupported":[]}`},
	}}
	sends := 0
	r, err := NewRunner(client, Config{
		PlainTextReplyMode: true, PlainTextAllowSendTool: true, PlainTextSendToolCallText: true,
		ResearchDetailReview: true, MaxSteps: 5,
		MidTurnSend: func(context.Context, MidTurnSendInput) (string, error) {
			sends++
			return "进度已发送", nil
		},
	}, registry)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	resp, err := r.Run(context.Background(), Request{Directed: true, Messages: []llm.Message{{Role: llm.RoleUser, Content: "Example 是什么"}}})
	if err != nil || sends != 1 || len(history.inputs) != 1 || web.calls != 1 || resp.Text != "项目说明写的是本地网关，可以接入已有订阅" {
		t.Fatalf("resp=%v err=%v sends=%d chat=%d web=%d", resp, err, sends, len(history.inputs), web.calls)
	}
}
