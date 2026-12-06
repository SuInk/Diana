// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package agent

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/SuInk/diana/model/llm"
)

func continuationTestMessages(current string) []llm.Message {
	return []llm.Message{
		{Role: llm.RoleSystem, Content: "人设"},
		{Role: llm.RoleUser, Content: "[历史] 甲: 早"},
		{Role: llm.RoleSystem, Content: "本轮尾部"},
		{Role: llm.RoleUser, Content: current},
	}
}

// 第二轮续接时，发出的请求必须以第一轮的记录逐条开头，后面才是新内容，当前消息最后。
func TestRunnerContinuationIsPureAppend(t *testing.T) {
	client := &silentFinalizeClient{arguments: map[string]any{"text": "好"}}
	runner, err := NewRunner(client, Config{WorkDir: t.TempDir(), MaxSteps: 2, SharedTools: map[string]bool{}}, NewToolRegistry())
	if err != nil {
		t.Fatal(err)
	}
	first, err := runner.Run(context.Background(), Request{Messages: continuationTestMessages("第一问")})
	if err != nil {
		t.Fatal(err)
	}
	if first.Continued || len(first.Transcript) < 2 || first.ConversationKey == "" {
		t.Fatalf("first = %#v", first)
	}
	call, result := first.Transcript[len(first.Transcript)-2], first.Transcript[len(first.Transcript)-1]
	if call.Role != llm.RoleAssistant || len(call.ToolCalls) != 1 || sendText(call.ToolCalls[0]) != "好" ||
		result.Role != llm.RoleTool || result.ToolCallID != call.ToolCalls[0].ID || result.Content != historyReplyResult {
		t.Fatalf("a send-only finish must stay a send call with its result: %#v / %#v", call, result)
	}
	second, err := runner.Run(context.Background(), Request{
		Messages: continuationTestMessages("第二问"),
		Continuation: &Continuation{
			Prefix: first.Transcript,
			Append: []llm.Message{{Role: llm.RoleUser, Content: "[历史] 乙: 在吗"}, {Role: llm.RoleUser, Content: "第二问"}},
			Key:    first.ConversationKey,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !second.Continued {
		t.Fatal("matching key must continue")
	}
	sent := client.requests[1].Messages
	if len(sent) <= len(first.Transcript) {
		t.Fatalf("second request did not grow: %d", len(sent))
	}
	for index, message := range first.Transcript {
		got := sent[index]
		got.CacheBreakpoint = false
		if !reflect.DeepEqual(got, message) {
			t.Fatalf("prefix differs at %d:\n got %#v\nwant %#v", index, got, message)
		}
	}
	if sent[len(sent)-1].Content != "第二问" {
		t.Fatalf("current message is not last: %#v", sent[len(sent)-1])
	}
}

// 主人和群友交替说话时目录是同一份：主人专属工具列在「仅主人可用」里，对谁都一样，
// 续接照常命中，不再在历史后面追加或撤回发言者工具段；群友去调主人工具按没权限回话。
func TestRunnerOwnerToolsCatalogSameForOwnerAndMember(t *testing.T) {
	shared := map[string]bool{"common": true}
	ownerReg := NewToolRegistry(&countingTool{name: "common"}, &countingTool{name: "owner_only"})
	ownerTools := ownerReg.OwnerToolCatalog(shared, []string{"common"})
	if len(ownerTools) != 1 || ownerTools[0].Name != "owner_only" || !reflect.DeepEqual(ownerTools[0].Tools, []string{"owner_only"}) {
		t.Fatalf("owner tool snapshot = %#v", ownerTools)
	}
	cfg := Config{WorkDir: t.TempDir(), MaxSteps: 8, CoreTools: []string{"common"}, SharedTools: shared, OwnerTools: ownerTools}
	ownerClient := &silentFinalizeClient{arguments: map[string]any{"text": "好"}}
	ownerRunner, err := NewRunner(ownerClient, cfg, ownerReg)
	if err != nil {
		t.Fatal(err)
	}
	first, err := ownerRunner.Run(context.Background(), Request{Messages: continuationTestMessages("主人第一问")})
	if err != nil {
		t.Fatal(err)
	}
	memberReg := NewToolRegistry(&countingTool{name: "common"})
	memberClient := &silentFinalizeClient{arguments: map[string]any{"text": "好"}}
	memberRunner, err := NewRunner(memberClient, cfg, memberReg)
	if err != nil {
		t.Fatal(err)
	}
	second, err := memberRunner.Run(context.Background(), Request{
		Messages: continuationTestMessages("群友第二问"),
		Continuation: &Continuation{
			Prefix: first.Transcript,
			Append: []llm.Message{{Role: llm.RoleUser, Content: "群友第二问"}},
			Key:    first.ConversationKey,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !second.Continued || second.ConversationKey != first.ConversationKey {
		t.Fatalf("member turn must continue the owner's prefix: continued=%v", second.Continued)
	}
	head := ownerRunner.systemPrompt()
	if !strings.Contains(head, ownerToolsLead) || !strings.Contains(head, "- owner_only: ") {
		t.Fatalf("owner tools missing from catalog:\n%s", head)
	}
	if memberHead := memberRunner.systemPrompt(); memberHead != ownerRunner.systemPrompt() {
		t.Fatalf("catalog must be identical for owner and member:\nowner:\n%s\nmember:\n%s", ownerRunner.systemPrompt(), memberHead)
	}
	for _, message := range memberClient.requests[0].Messages[len(first.Transcript):] {
		if message.Role == llm.RoleSystem && strings.Contains(message.Content, "owner_only") {
			t.Fatalf("member turn must not append a speaker tool block: %q", message.Content)
		}
	}
	if !memberReg.PolicyDenied("owner_only") {
		t.Fatal("member calling a listed owner tool must get a permission denial, not 'tool not found'")
	}
}

// 续接前缀被压缩（assistant.compactAppendContext：保留开头连续的非尾部 system，中间换成
// 【上下文压缩摘要】，末尾保留最近几轮）之后，「仅主人可用」目录仍在保留下来的头部里，
// 群友接着说话照常续接，不需要从中间找回什么发言者工具段。
func TestRunnerOwnerToolsSurviveContextCompaction(t *testing.T) {
	shared := map[string]bool{"common": true}
	ownerReg := NewToolRegistry(&countingTool{name: "common"}, &countingTool{name: "owner_only"})
	cfg := Config{WorkDir: t.TempDir(), MaxSteps: 8, CoreTools: []string{"common"}, SharedTools: shared, OwnerTools: ownerReg.OwnerToolCatalog(shared, []string{"common"})}
	ownerClient := &silentFinalizeClient{arguments: map[string]any{"text": "好"}}
	ownerRunner, err := NewRunner(ownerClient, cfg, ownerReg)
	if err != nil {
		t.Fatal(err)
	}
	first, err := ownerRunner.Run(context.Background(), Request{Messages: continuationTestMessages("主人第一问")})
	if err != nil {
		t.Fatal(err)
	}
	headEnd := 0
	for headEnd < len(first.Transcript) && first.Transcript[headEnd].Role == llm.RoleSystem && !first.Transcript[headEnd].TrailingSystem {
		headEnd++
	}
	var head strings.Builder
	for _, message := range first.Transcript[:headEnd] {
		head.WriteString(message.Content)
	}
	if !strings.Contains(head.String(), ownerToolsLead+"\n- owner_only: ") {
		t.Fatalf("owner catalog must live in the head that compaction keeps:\n%s", head.String())
	}
	compacted := append([]llm.Message(nil), first.Transcript[:headEnd]...)
	compacted = append(compacted, llm.Message{Role: llm.RoleUser, Content: "【上下文压缩摘要】\n- 主人问过一次"})
	compacted = append(compacted, first.Transcript[len(first.Transcript)-2:]...)
	memberClient := &silentFinalizeClient{arguments: map[string]any{"text": "好"}}
	memberRunner, err := NewRunner(memberClient, cfg, NewToolRegistry(&countingTool{name: "common"}))
	if err != nil {
		t.Fatal(err)
	}
	second, err := memberRunner.Run(context.Background(), Request{
		Messages:     continuationTestMessages("群友第二问"),
		Continuation: &Continuation{Prefix: compacted, Append: []llm.Message{{Role: llm.RoleUser, Content: "群友第二问"}}, Key: first.ConversationKey},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !second.Continued {
		t.Fatal("member turn must continue the compacted prefix")
	}
	sent := memberClient.requests[0].Messages
	for index, message := range compacted {
		got := sent[index]
		got.CacheBreakpoint = false
		message.CacheBreakpoint = false
		if !reflect.DeepEqual(got, message) {
			t.Fatalf("compacted prefix changed at %d:\n got %#v\nwant %#v", index, got, message)
		}
	}
	for _, message := range sent[len(compacted):] {
		if strings.Contains(message.Content, "owner_only") {
			t.Fatalf("no speaker tool block may be appended after compaction: %q", message.Content)
		}
	}
}

// 指纹对不上（系统提示、契约或工具定义变了）就退回完整组装。
func TestRunnerContinuationFallsBackOnKeyMismatch(t *testing.T) {
	client := &silentFinalizeClient{arguments: map[string]any{"text": "好"}}
	runner, err := NewRunner(client, Config{WorkDir: t.TempDir(), MaxSteps: 2}, NewToolRegistry())
	if err != nil {
		t.Fatal(err)
	}
	resp, err := runner.Run(context.Background(), Request{
		Messages: continuationTestMessages("问题"),
		Continuation: &Continuation{
			Prefix: []llm.Message{{Role: llm.RoleSystem, Content: "旧的"}},
			Append: []llm.Message{{Role: llm.RoleUser, Content: "问题"}},
			Key:    "stale",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Continued {
		t.Fatal("stale key must not continue")
	}
	for _, message := range client.requests[0].Messages {
		if message.Content == "旧的" {
			t.Fatal("stale prefix leaked into the request")
		}
	}
}

// 只调 send 的收尾原样留成 send 调用加结果，和重新组装时历史里自己的发言同一个形态；
// 不说话的一轮什么都不留。
func TestTranscriptAfterKeepsSendOnlyFinishAsCalls(t *testing.T) {
	request := llm.GenerateRequest{Messages: continuationTestMessages("问题")}
	cases := []struct {
		name  string
		calls []llm.ToolCall
		want  []string
	}{
		{"one send", []llm.ToolCall{{ID: "s1", Name: finalizeToolName, Arguments: map[string]any{"text": "好"}}}, []string{"好"}},
		{"two sends", []llm.ToolCall{
			{ID: "s1", Name: finalizeToolName, Arguments: map[string]any{"text": "第一条"}},
			{ID: "s2", Name: finalizeToolName, Arguments: map[string]any{"text": "第二条"}},
		}, []string{"第一条", "第二条"}},
		{"silent", []llm.ToolCall{{ID: "s1", Name: finalizeToolName, Arguments: map[string]any{"text": "", "silent": true}}}, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			transcript := transcriptAfter(request.Messages, &llm.GenerateResponse{ToolCalls: tc.calls, ResponsesOutput: []json.RawMessage{json.RawMessage(`{"type":"function_call"}`)}}, "")
			added := transcript[len(request.Messages):]
			if tc.want == nil {
				if len(added) != 0 {
					t.Fatalf("silent finish left messages behind: %#v", added)
				}
				return
			}
			if len(added) != 1+len(tc.calls) || len(added[0].ToolCalls) != len(tc.calls) || len(added[0].ResponsesOutput) == 0 {
				t.Fatalf("send-only finish must keep its native calls: %#v", added)
			}
			var got []string
			for index, call := range added[0].ToolCalls {
				got = append(got, sendText(call))
				if result := added[1+index]; result.Role != llm.RoleTool || result.ToolCallID != call.ID || result.Content != historyReplyResult {
					t.Fatalf("result %d not paired: %#v", index, result)
				}
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

// 和 send 同一步的别的工具调用不进下一轮前缀，那一步的原生输出带着这些调用，一起丢掉。
func TestTranscriptAfterDropsNonSendCallsInFinishStep(t *testing.T) {
	request := llm.GenerateRequest{Messages: continuationTestMessages("问题")}
	calls := []llm.ToolCall{
		{ID: "s1", Name: finalizeToolName, Arguments: map[string]any{"text": "我去查一下"}},
		{ID: "t1", Name: "web_search", Arguments: map[string]any{"query": "x"}},
	}
	added := transcriptAfter(request.Messages, &llm.GenerateResponse{ToolCalls: calls, ResponsesOutput: []json.RawMessage{json.RawMessage(`{"type":"function_call"}`)}}, "")[len(request.Messages):]
	if len(added) != 2 || len(added[0].ToolCalls) != 1 || added[0].ToolCalls[0].ID != "s1" || len(added[0].ResponsesOutput) != 0 || added[1].ToolCallID != "s1" {
		t.Fatalf("only the send call may stay: %#v", added)
	}
}

// 对齐 pi-agent 全量纯追加：上一轮调过工具时，Transcript 完整保留最后一次规划请求
// （含真实的 tool_call 和 tool_result）再接上收尾的 send。下一轮续接时是上一轮末尾的
// 严格纯追加，不在工具调用处分叉，避免 Gemini 隐式缓存因尾部超限导致整段历史全 miss。
func TestRunnerTranscriptKeepsFullToolStepsForPrefixCache(t *testing.T) {
	search := &recordingSearchTool{output: `{"results":[{"title":"查证结果"}]}`}
	client := &mixedReplyClient{responses: []*llm.GenerateResponse{
		{ToolCalls: []llm.ToolCall{{ID: "w1", Name: WebSearchToolName, Arguments: map[string]any{"query": "x"}}}, Usage: llm.Usage{InputTokens: 1200}},
		{ToolCalls: []llm.ToolCall{{ID: "s1", Name: finalizeToolName, Arguments: map[string]any{"text": "查到了"}}}, Usage: llm.Usage{InputTokens: 1650}},
	}}
	runner, err := NewRunner(client, Config{WorkDir: t.TempDir(), MaxSteps: 4, SharedTools: map[string]bool{}}, NewToolRegistry(search))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := runner.Run(context.Background(), Request{Messages: continuationTestMessages("查一下")})
	if err != nil {
		t.Fatal(err)
	}
	if search.calls != 1 || len(client.requests) != 2 {
		t.Fatalf("calls=%d requests=%d", search.calls, len(client.requests))
	}
	if resp.LastInputTokens != 1650 {
		t.Fatalf("LastInputTokens = %d, want 1650", resp.LastInputTokens)
	}
	lastReq := client.requests[1].Messages
	// 最后一次规划请求末尾可能附有临时工具结果提醒，去掉该提醒后应与 Transcript 前缀完全一致。
	baseLen := len(resp.Transcript) - 2
	if baseLen > len(lastReq) || baseLen < len(client.requests[0].Messages)+2 {
		t.Fatalf("unexpected transcript length %d (lastReq=%d)", len(resp.Transcript), len(lastReq))
	}
	for index := 0; index < baseLen; index++ {
		got, want := resp.Transcript[index], lastReq[index]
		got.CacheBreakpoint, want.CacheBreakpoint = false, false
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("prefix differs from last planning request at %d:\n got %#v\nwant %#v", index, got, want)
		}
	}
	sawRealResult := false
	for _, message := range resp.Transcript {
		if message.Role == llm.RoleTool && message.ToolCallID == "w1" && strings.Contains(message.Content, "查证结果") {
			sawRealResult = true
		}
	}
	if !sawRealResult {
		t.Fatalf("real tool result missing from transcript: %#v", resp.Transcript)
	}
	call := resp.Transcript[len(resp.Transcript)-2]
	if len(call.ToolCalls) != 1 || sendText(call.ToolCalls[0]) != "查到了" || resp.Transcript[len(resp.Transcript)-1].Content != historyReplyResult {
		t.Fatalf("final send missing: %#v", resp.Transcript[len(resp.Transcript)-2:])
	}
}

func contractTestRunner(t *testing.T, client llm.LLMClient, names ...string) *Runner {
	t.Helper()
	tools := []Tool{&countingTool{name: "common"}}
	for _, name := range names {
		tools = append(tools, &countingTool{name: name})
	}
	runner, err := NewRunner(client, Config{WorkDir: t.TempDir(), MaxSteps: 2, CoreTools: []string{"common"}}, NewToolRegistry(tools...))
	if err != nil {
		t.Fatal(err)
	}
	return runner
}

func contractMessagesIn(messages []llm.Message) (blocks []string) {
	for _, message := range messages {
		if strings.HasPrefix(message.Content, systemNoteHeader) && strings.Contains(message.Content, sharedContractsLead) {
			blocks = append(blocks, message.Content)
		}
	}
	return blocks
}

// 群里又加载了一个工具时，续接照旧：历史之前的契约块一个字不改，新契约接在尾部，
// 再下一轮不重复发。以前契约算在续接指纹里，多加载一个工具就整条重新组装，契约块
// 排在历史之前，它一变后面的缓存全部作废。
func TestRunnerContinuationAppendsNewlyLoadedContract(t *testing.T) {
	client := &silentFinalizeClient{arguments: map[string]any{"text": "好"}}
	runner := contractTestRunner(t, client, "platform", "bot_config")
	first, err := runner.Run(context.Background(), Request{Messages: continuationTestMessages("第一问"), LoadedTools: []string{"platform"}})
	if err != nil {
		t.Fatal(err)
	}
	if blocks := contractMessagesIn(first.Transcript); len(blocks) != 1 || !strings.Contains(blocks[0], "- platform(") || strings.Contains(blocks[0], "bot_config") {
		t.Fatalf("first contract blocks = %q", blocks)
	}
	next := func(prefix []llm.Message, key, current string) *Response {
		t.Helper()
		resp, err := runner.Run(context.Background(), Request{
			Messages:     continuationTestMessages(current),
			LoadedTools:  []string{"platform", "bot_config"},
			Continuation: &Continuation{Prefix: prefix, Append: []llm.Message{{Role: llm.RoleUser, Content: current}}, Key: key},
		})
		if err != nil {
			t.Fatal(err)
		}
		if !resp.Continued {
			t.Fatalf("loading one more tool must not break the continuation (key %s -> %s)", key, resp.ConversationKey)
		}
		return resp
	}
	second := next(first.Transcript, first.ConversationKey, "第二问")
	sent := client.requests[1].Messages
	for index, message := range first.Transcript {
		got := sent[index]
		got.CacheBreakpoint = false
		if !reflect.DeepEqual(got, message) {
			t.Fatalf("prefix changed at %d:\n got %#v\nwant %#v", index, got, message)
		}
	}
	blocks := contractMessagesIn(sent)
	if len(blocks) != 2 || !strings.Contains(blocks[1], "- bot_config(") || strings.Contains(blocks[1], "- platform(") {
		t.Fatalf("the new contract must be appended alone: %q", blocks)
	}
	if sent[len(sent)-1].Content != "第二问" {
		t.Fatalf("current message is not last: %#v", sent[len(sent)-1])
	}
	next(second.Transcript, second.ConversationKey, "第三问")
	if blocks := contractMessagesIn(client.requests[2].Messages); len(blocks) != 2 {
		t.Fatalf("a delivered contract was sent again: %d blocks", len(blocks))
	}
}

// 前缀里有、当前发言者却用不了的契约留在原处，补一句说明；说明只在变化时发，换回
// 能用的人也要明说。
func TestContractDeltaReportsAvailabilityOnlyWhenItChanges(t *testing.T) {
	platform := loadedContract{name: "platform", raw: `{"name":"platform","description":"群管","inputSchema":{}}`}
	config := loadedContract{name: "bot_config", raw: `{"name":"bot_config","description":"配置","inputSchema":{}}`}
	prefix := []llm.Message{
		{Role: llm.RoleSystem, Content: "人设"},
		{Role: llm.RoleUser, Content: sharedContractsMessage(renderLoadedContracts([]loadedContract{platform, config})) + "\n\n## Skills"},
	}
	if delta := contractDelta([]loadedContract{platform, config}, prefix, nil); len(delta) != 0 {
		t.Fatalf("nothing changed, nothing to append: %#v", delta)
	}
	// 普通成员：bot_config 用不了。
	delta := contractDelta([]loadedContract{platform}, prefix, nil)
	if len(delta) != 1 || delta[0].Role != llm.RoleSystem || !strings.Contains(delta[0].Content, "用不了：bot_config。") {
		t.Fatalf("blocked contract notice = %#v", delta)
	}
	prefix = append(prefix, delta...)
	if delta := contractDelta([]loadedContract{platform}, prefix, nil); len(delta) != 0 {
		t.Fatalf("the same notice was repeated: %#v", delta)
	}
	// 换回管理员：要明说都能用，否则模型沿用上一句。
	delta = contractDelta([]loadedContract{platform, config}, prefix, nil)
	if len(delta) != 1 || !strings.Contains(delta[0].Content, "都能用") {
		t.Fatalf("restored availability notice = %#v", delta)
	}
	// 定义变了的契约按新的再发一次。
	changed := loadedContract{name: "platform", raw: `{"name":"platform","description":"群管（新）","inputSchema":{}}`}
	delta = contractDelta([]loadedContract{changed, config}, prefix[:2], nil)
	if len(delta) != 1 || !strings.Contains(delta[0].Content, "群管（新）") || strings.Contains(delta[0].Content, "bot_config") {
		t.Fatalf("changed contract delta = %#v", delta)
	}
	if got := deliveredContracts(append(prefix[:2:2], delta...)); got["platform"] != changed.raw {
		t.Fatalf("latest delivery must win: %q", got["platform"])
	}
}

// 没执行的、执行失败的调用和 send 不进历史；成功的按顺序留下，ID 换成历史前缀。
func TestSucceededToolCallsSkipsFailedAndUnexecuted(t *testing.T) {
	executed := []llm.Message{
		{Role: llm.RoleAssistant, ToolCalls: []llm.ToolCall{
			{ID: "a", Name: "image", Arguments: map[string]any{"prompt": "猫"}},
			{ID: "b", Name: WebSearchToolName, Arguments: map[string]any{"query": "x"}},
			{ID: "c", Name: finalizeToolName, Arguments: map[string]any{"text": "好"}},
		}},
		{Role: llm.RoleTool, ToolCallID: "a", Content: "queued"},
		{Role: llm.RoleTool, ToolCallID: "b", Content: "timeout", ToolError: true},
		{Role: llm.RoleTool, ToolCallID: "c", Content: "这次 send 没有发出", ToolError: true},
		{Role: llm.RoleSystem, Content: "提醒"},
	}
	calls := SucceededToolCalls(executed)
	if len(calls) != 1 || calls[0].ID != "a" || calls[0].Name != "image" {
		t.Fatalf("calls = %#v", calls)
	}
	messages := HistoryToolMessages("k", calls)
	if len(messages) != 2 || !llm.IsHistoryToolMessage(messages[0]) || !llm.IsHistoryToolMessage(messages[1]) || messages[1].Content != historyToolResult || strings.Contains(messages[1].Content, "queued") {
		t.Fatalf("messages = %#v", messages)
	}
	if HistoryToolMessages("k", nil) != nil {
		t.Fatal("no calls should render nothing")
	}
}

func TestHistoryToolMessagesCompactsOversizedArguments(t *testing.T) {
	longScript := "const a = 1;\n" + strings.Repeat("console.log('line');\n", 40)
	longNested := strings.Repeat("长参数", 80)
	original := map[string]any{
		"name": "codemode",
		"input": map[string]any{
			"code":   longScript,
			"short":  "保持原样",
			"items":  []any{"短项", longNested},
			"limit":  10,
			"enable": true,
		},
	}
	messages := HistoryToolMessages("c1", []llm.ToolCall{{ID: "x1", Name: ToolsExecuteToolName, Arguments: original}})
	if len(messages) != 2 {
		t.Fatalf("messages = %#v", messages)
	}
	args := messages[0].ToolCalls[0].Arguments
	input := args["input"].(map[string]any)
	code := input["code"].(string)
	if strings.ContainsAny(code, "\r\n") || !strings.HasSuffix(code, "…") || len([]rune(code)) != historyToolArgMaxRunes+1 {
		t.Fatalf("code not compacted properly (len=%d): %q", len([]rune(code)), code)
	}
	if input["short"] != "保持原样" || input["limit"] != 10 || input["enable"] != true {
		t.Fatalf("short/non-string args altered: %#v", input)
	}
	items := input["items"].([]any)
	if items[0] != "短项" || !strings.HasSuffix(items[1].(string), "…") {
		t.Fatalf("nested slice args = %#v", items)
	}
	// 调用方持有的原始参数映射不能被原地改写。
	if original["input"].(map[string]any)["code"] != longScript {
		t.Fatal("caller arguments map was mutated in place")
	}
}
