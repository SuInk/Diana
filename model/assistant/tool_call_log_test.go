// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SuInk/diana/model/agent"
)

type taskLookupStore struct {
	mu       sync.Mutex
	calls    []AgentToolCallRecord
	subtasks []SessionSubtask
}

func (s *taskLookupStore) AppendMessageEvent(context.Context, string, MessageEvent) error {
	return nil
}

func (s *taskLookupStore) ListRecentMessageEvents(context.Context, string, int) ([]MessageEvent, error) {
	return nil, nil
}

func (s *taskLookupStore) RecordAgentToolCall(_ context.Context, record AgentToolCallRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	record.ID = int64(len(s.calls) + 1)
	s.calls = append(s.calls, record)
	return nil
}

// ListAgentToolCalls 和 SQLite 实现同口径：同会话同机器人、ID 倒序、before 之前。
func (s *taskLookupStore) ListAgentToolCalls(_ context.Context, query AgentToolCallQuery) ([]AgentToolCallRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []AgentToolCallRecord
	for index := len(s.calls) - 1; index >= 0 && len(out) < query.Limit; index-- {
		record := s.calls[index]
		if record.Session != query.Session || record.ProfileID != query.ProfileID || (query.Tool != "" && record.Tool != query.Tool) || (query.BeforeID > 0 && record.ID >= query.BeforeID) || (query.ID > 0 && record.ID != query.ID) {
			continue
		}
		out = append(out, record)
	}
	return out, nil
}

func (s *taskLookupStore) ListSessionSubtasks(_ context.Context, query SessionSubtaskQuery) ([]SessionSubtask, error) {
	var out []SessionSubtask
	for index := len(s.subtasks) - 1; index >= 0 && len(out) < query.Limit; index-- {
		if item := s.subtasks[index]; query.BeforeSeq == 0 || item.Seq < query.BeforeSeq {
			out = append(out, item)
		}
	}
	return out, nil
}

func listTasks(t *testing.T, runtime *Runtime, event MessageEvent, input map[string]any) dianaTasksResult {
	t.Helper()
	input["operation"] = "list"
	raw, err := newDianaTasksTool(runtime, event).Run(context.Background(), input)
	if err != nil {
		t.Fatal(err)
	}
	var result dianaTasksResult
	if err := json.Unmarshal([]byte(raw), &result); err != nil {
		t.Fatal(err)
	}
	return result
}

func listToolCalls(t *testing.T, runtime *Runtime, event MessageEvent, input map[string]any) dianaToolCallsResult {
	t.Helper()
	raw, err := newDianaToolCallsTool(runtime, event).Run(context.Background(), input)
	if err != nil {
		t.Fatal(err)
	}
	var result dianaToolCallsResult
	if err := json.Unmarshal([]byte(raw), &result); err != nil {
		t.Fatal(err)
	}
	return result
}

// 工具调用不跨轮，下一轮要靠 search 的 tools 查上一轮实际调过什么：参数照记，tools_execute
// 这类协议层的不记，codemode 只记里面的子调用。
func TestAgentToolCallsAreRecordedAndListedPerSession(t *testing.T) {
	store := &taskLookupStore{}
	runtime := NewRuntime(BotConfig{OwnerID: "owner"}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	runtime.SetMessageHistoryStore(store)
	group := MessageEvent{Kind: EventKindGroup, GroupID: "10001", UserID: "20001", MessageID: "m1"}
	other := MessageEvent{Kind: EventKindGroup, GroupID: "10002", UserID: "20001", MessageID: "m2"}
	completed := func(tool string, input map[string]any, err string) agent.RunEvent {
		return agent.RunEvent{Phase: agent.RunPhaseToolCompleted, Tool: tool, ToolInput: input, Error: err, DurationMS: 5}
	}
	ctx := context.Background()
	runtime.recordAgentToolCall(ctx, group, completed(dianaImageToolName, map[string]any{"operation": "edit", "prompt": "腿画肉感一点"}, ""), map[string]any{"operation": "edit", "prompt": "腿画肉感一点"}, "", "")
	runtime.recordAgentToolCall(ctx, group, completed(agent.FinalizeToolName, nil, ""), nil, "", "")
	runtime.recordAgentToolCall(ctx, group, completed(agent.CodeModeToolName, map[string]any{"code": "x"}, ""), map[string]any{"code": "x"}, "", "")
	runtime.recordAgentToolCall(ctx, group, agent.RunEvent{Phase: agent.RunPhaseToolStarted, Tool: agent.WebSearchToolName}, nil, "", "")
	runtime.recordAgentToolCall(ctx, group, completed(agent.WebSearchToolName, map[string]any{"query": "ti-84 evo"}, "timeout"), map[string]any{"query": "ti-84 evo"}, "", "timeout")
	runtime.recordAgentToolCall(ctx, other, completed(agent.WebSearchToolName, map[string]any{"query": "别的群"}, ""), map[string]any{"query": "别的群"}, "", "")

	result := listToolCalls(t, runtime, group, map[string]any{})
	if len(result.Calls) != 2 {
		t.Fatalf("result=%#v", result)
	}
	search, image := result.Calls[0], result.Calls[1]
	if search.Tool != agent.WebSearchToolName || !search.Failed || search.Error != "timeout" || !strings.Contains(string(search.Input), "ti-84 evo") {
		t.Fatalf("search=%#v", search)
	}
	if image.Tool != dianaImageToolName || image.Failed || image.MessageID != "m1" || !strings.Contains(string(image.Input), "腿画肉感一点") {
		t.Fatalf("image=%#v", image)
	}

	page := listToolCalls(t, runtime, group, map[string]any{"limit": 1})
	if len(page.Calls) != 1 || page.Calls[0].Tool != agent.WebSearchToolName || page.Before != page.Calls[0].ID {
		t.Fatalf("first page=%#v", page)
	}
	page = listToolCalls(t, runtime, group, map[string]any{"limit": 1, "before": page.Before})
	if len(page.Calls) != 1 || page.Calls[0].Tool != dianaImageToolName || page.Before != 0 {
		t.Fatalf("second page=%#v", page)
	}
	filtered := listToolCalls(t, runtime, group, map[string]any{"tool": dianaImageToolName})
	if len(filtered.Calls) != 1 || filtered.Calls[0].Tool != dianaImageToolName {
		t.Fatalf("filtered=%#v", filtered)
	}
	// 老脚本还按 work 的 status 查 kind=tool_calls 时，指到新入口。
	if _, err := newDianaTasksTool(runtime, group).Run(ctx, map[string]any{"operation": "list", "kind": "tool_calls"}); err == nil || !strings.Contains(err.Error(), "search 的 tools") {
		t.Fatalf("old kind err=%v", err)
	}
}

func compactJSON(t *testing.T, raw json.RawMessage) string {
	t.Helper()
	var out bytes.Buffer
	if err := json.Compact(&out, raw); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

// send 发出后只记发送方式和字数，不存正文；什么都没发出就不记。
func TestSendRecordsModeAndLengthOnly(t *testing.T) {
	store := &taskLookupStore{}
	runtime := NewRuntime(BotConfig{OwnerID: "owner"}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	runtime.SetMessageHistoryStore(store)
	group := MessageEvent{Kind: EventKindGroup, GroupID: "10001", UserID: "20001", MessageID: "m1"}
	ctx := context.Background()
	runtime.recordSend(ctx, group, true, "第一段<diana-br/><diana-br/>第二段")
	runtime.recordSend(ctx, group, false, "收到")
	runtime.recordSend(ctx, group, false, "  ")

	sends := listToolCalls(t, runtime, group, map[string]any{"tool": "send"})
	if len(sends.Calls) != 2 {
		t.Fatalf("sends=%#v", sends)
	}
	if got := compactJSON(t, sends.Calls[0].Input); got != `{"chars":2,"mode":"messages"}` {
		t.Fatalf("plain=%s", got)
	}
	if got := compactJSON(t, sends.Calls[1].Input); got != `{"chars":8,"mode":"rich"}` {
		t.Fatalf("rich=%s", got)
	}
}

// 主人在群里跑过的命令、写过的文件，群友查得到调过、查不到参数。
func TestToolCallInputHiddenFromSpeakersWhoCannotUseTheTool(t *testing.T) {
	store := &taskLookupStore{}
	runtime := NewRuntime(BotConfig{OwnerID: "owner"}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	runtime.SetMessageHistoryStore(store)
	owner := MessageEvent{Kind: EventKindGroup, GroupID: "10001", UserID: "owner", MessageID: "m1"}
	member := MessageEvent{Kind: EventKindGroup, GroupID: "10001", UserID: "20001", MessageID: "m2"}
	input := map[string]any{"path": "notes/secret.md", "content": "私人笔记"}
	runtime.recordAgentToolCall(context.Background(), owner, agent.RunEvent{Phase: agent.RunPhaseToolCompleted, Tool: "write", ToolInput: input}, input, "", "")

	seen := listToolCalls(t, runtime, member, map[string]any{})
	if len(seen.Calls) != 1 || !seen.Calls[0].InputHidden || seen.Calls[0].Input != nil {
		t.Fatalf("member view=%#v", seen.Calls)
	}
	seen = listToolCalls(t, runtime, owner, map[string]any{})
	if len(seen.Calls) != 1 || seen.Calls[0].InputHidden || !strings.Contains(string(seen.Calls[0].Input), "私人笔记") {
		t.Fatalf("owner view=%#v", seen.Calls)
	}
}

// 排队中的任务还没落库，从运行时取；落了库还在跑的以运行时的阶段为准；库里没结束、
// 运行时里也没有的，是中断留下的，不标 active。
func TestTasksListsRunningAndFinishedBackgroundTasks(t *testing.T) {
	now := time.Now()
	finished := now.Add(-time.Minute)
	store := &taskLookupStore{subtasks: []SessionSubtask{
		{Seq: 1, MessageID: "m1", InboundEventSubtask: InboundEventSubtask{TaskID: "img-old", Kind: "image", Name: "图片编辑", Request: "edit：踩脚袜", Phase: "completed", StartedAt: now.Add(-2 * time.Minute), FinishedAt: &finished}},
		{Seq: 2, MessageID: "m2", InboundEventSubtask: InboundEventSubtask{TaskID: "img-stale", Kind: "image", Name: "图片编辑", Request: "edit：加腿环", Phase: "running", StartedAt: now.Add(-90 * time.Second)}},
		{Seq: 3, MessageID: "m3", InboundEventSubtask: InboundEventSubtask{TaskID: "img-run", Kind: "image", Name: "图片编辑", Request: "edit：腿肉一点", Phase: "running", StartedAt: now.Add(-30 * time.Second)}},
	}}
	runtime := NewRuntime(BotConfig{OwnerID: "owner"}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	runtime.SetMessageHistoryStore(store)
	event := MessageEvent{Kind: EventKindGroup, GroupID: "10001", UserID: "20001", MessageID: "m4"}
	prefix := sessionKey(event) + "\x00"
	runtime.subagentMu.Lock()
	runtime.subagentTasks[prefix+"run"] = activeSubagentTask{status: SubagentTaskStatus{ID: "img-run", Kind: "image", Name: "图片编辑", Phase: "running", Completed: 1, Total: 2, StartedAt: now.Add(-30 * time.Second)}}
	runtime.subagentTasks[prefix+"queued"] = activeSubagentTask{status: SubagentTaskStatus{ID: "img-new", Kind: "image", Name: "图片生成", Request: "generate：橘猫", Phase: "queued", StartedAt: now}}
	runtime.subagentTasks["group:10002\x00elsewhere"] = activeSubagentTask{status: SubagentTaskStatus{ID: "img-elsewhere", Phase: "running", StartedAt: now}}
	runtime.subagentMu.Unlock()

	result := listTasks(t, runtime, event, map[string]any{"kind": "background"})
	got := make([]string, 0, len(result.Background))
	for _, item := range result.Background {
		got = append(got, item.ID+":"+item.Phase)
	}
	if strings.Join(got, ",") != "img-new:queued,img-run:running,img-stale:running,img-old:completed" {
		t.Fatalf("background=%v", got)
	}
	queued, running, stale := result.Background[0], result.Background[1], result.Background[2]
	if !queued.Active || queued.Request != "generate：橘猫" {
		t.Fatalf("queued=%#v", queued)
	}
	if !running.Active || running.Completed != 1 || running.Request != "edit：腿肉一点" || running.MessageID != "m3" {
		t.Fatalf("running=%#v", running)
	}
	if stale.Active {
		t.Fatalf("stale=%#v", stale)
	}

	page := listTasks(t, runtime, event, map[string]any{"kind": "background", "limit": 2})
	if page.BackgroundBefore != 2 {
		t.Fatalf("page=%#v", page)
	}
	page = listTasks(t, runtime, event, map[string]any{"kind": "background", "before": page.BackgroundBefore})
	if len(page.Background) != 1 || page.Background[0].ID != "img-old" {
		t.Fatalf("next page=%#v", page.Background)
	}
}

func TestTasksAllKindSkipsSchedulesWithoutReminderStore(t *testing.T) {
	runtime := NewRuntime(BotConfig{OwnerID: "owner"}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	runtime.SetMessageHistoryStore(&taskLookupStore{})
	event := MessageEvent{Kind: EventKindGroup, GroupID: "10001", UserID: "20001"}
	if result := listTasks(t, runtime, event, map[string]any{}); !result.OK {
		t.Fatalf("result=%#v", result)
	}
	if _, err := newDianaTasksTool(runtime, event).Run(context.Background(), map[string]any{"kind": "schedule"}); err == nil {
		t.Fatal("schedule without reminder store should fail")
	}
	if _, err := newDianaTasksTool(runtime, event).Run(context.Background(), map[string]any{"before": 3}); err == nil {
		t.Fatal("before without a paged kind should fail")
	}
}

// 2026-12-23 生产：上一轮搜到的正文追问时已经看不到，模型凭印象答错。搜索和网页读取的
// 结果要能查回来、长的能续读；命令这类结果不存；开关关掉后不存也不给。
func TestSearchAndPageOutputsCanBeReadBack(t *testing.T) {
	store := &taskLookupStore{}
	plugins := NewDefaultPluginManager()
	runtime := NewRuntime(BotConfig{OwnerID: "owner"}, nilChannel{}, plugins, nil, nil, nil, nil)
	runtime.SetMessageHistoryStore(store)
	event := MessageEvent{Kind: EventKindGroup, GroupID: "10001", UserID: "owner", MessageID: "m1"}
	ctx := context.Background()
	record := func(tool, output string) {
		runtime.recordAgentToolCall(ctx, event, agent.RunEvent{Phase: agent.RunPhaseToolCompleted, Tool: tool}, nil, output, "")
	}
	record(agent.WebSearchToolName, `{"status":"ok","results":[{"title":"招生页","url":"https://official.example/a?x=1&y=2","snippet":"理科开设计算机科学方向"}],"budget":{"max_queries":10}}`)
	page := strings.Repeat("正", toolCallsOutputBudget+5)
	record(sandboxedBrowserToolName, page)
	record("bash", "私人输出")

	raw, err := newDianaToolCallsTool(runtime, event).Run(ctx, map[string]any{"tool": agent.WebSearchToolName})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(raw, "https://official.example/a?x=1&y=2") || !strings.Contains(raw, "理科开设计算机科学方向") || strings.Contains(raw, "max_queries") {
		t.Fatalf("search output=%s", raw)
	}
	all := listToolCalls(t, runtime, event, map[string]any{}).Calls
	if len(all) != 3 || all[0].Output != "" {
		t.Fatalf("all=%#v", all)
	}
	if got := all[1]; len([]rune(got.Output)) != toolCallsOutputPreview || got.OutputChars != len([]rune(page)) || got.NextOffset != toolCallsOutputPreview {
		t.Fatalf("preview chars=%d total=%d next=%d", len([]rune(got.Output)), got.OutputChars, got.NextOffset)
	}
	full := listToolCalls(t, runtime, event, map[string]any{"id": all[1].ID}).Calls
	if len(full) != 1 || full[0].NextOffset != toolCallsOutputBudget {
		t.Fatalf("full=%d", len(full))
	}
	rest := listToolCalls(t, runtime, event, map[string]any{"id": all[1].ID, "offset": full[0].NextOffset}).Calls
	if len(rest) != 1 || full[0].Output+rest[0].Output != page || rest[0].NextOffset != 0 {
		t.Fatalf("续读没有接上")
	}

	if _, err := plugins.UpdateSettings(webSearchPluginID, map[string]any{webSearchSettingSourceRecall: false}); err != nil {
		t.Fatal(err)
	}
	record(sandboxedBrowserToolName, "关掉以后")
	if last := store.calls[len(store.calls)-1]; last.Output != "" {
		t.Fatalf("关掉后仍在保存: %q", last.Output)
	}
	for _, call := range listToolCalls(t, runtime, event, map[string]any{}).Calls {
		if call.Output != "" {
			t.Fatalf("关掉后仍给出结果: %#v", call)
		}
	}
}
