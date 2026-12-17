// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SuInk/diana/model/llm"
)

// TestParseActionAcceptsFencedJSON 验证对应功能场景。
func TestParseActionAcceptsFencedJSON(t *testing.T) {
	action, ok := parseAction("```json\n{\"action\":\"tool\",\"tool\":\"read\",\"input\":{\"path\":\"README.md\"}}\n```")
	if !ok {
		t.Fatal("expected JSON action")
	}
	if action.Action != "tool" || action.Tool != "read" || action.Input["path"] != "README.md" {
		t.Fatalf("action = %#v", action)
	}
}

// TestParseActionAcceptsFunctionCallJSON 验证兼容 Responses API function_call 形状。
func TestParseActionAcceptsFunctionCallJSON(t *testing.T) {
	action, ok := parseAction(`{"type":"function_call","name":"mcp__demo__echo","arguments":"{\"text\":\"hello\"}"}`)
	if !ok {
		t.Fatal("expected JSON action")
	}
	if action.Action != "tool" || action.Tool != "mcp__demo__echo" || action.Input["text"] != "hello" {
		t.Fatalf("action = %#v", action)
	}
}

func TestParseActionAcceptsBareToolJSON(t *testing.T) {
	action, ok := parseAction(`{"tool":"reminder","arguments":{"operation":"create","delay":"1m","message":"睡觉"}}`)
	if !ok {
		t.Fatal("expected bare tool JSON action")
	}
	if action.Action != "tool" || action.Tool != "reminder" || action.Input["delay"] != "1m" {
		t.Fatalf("action = %#v", action)
	}
}

func TestParseActionAcceptsReplyCompatibilityJSON(t *testing.T) {
	action, ok := parseAction(`{"reply":"简单说：湖南米粉重汤和码子，江西米粉重粉和拌炒风味。\n1. 湖南常见汤粉。\n2. 江西常见拌粉。"}`)
	if !ok {
		t.Fatal("expected reply compatibility JSON")
	}
	if action.Action != "final" || action.Content != "简单说：湖南米粉重汤和码子，江西米粉重粉和拌炒风味。\n1. 湖南常见汤粉。\n2. 江西常见拌粉。" {
		t.Fatalf("action = %#v", action)
	}
}

func TestParseActionAcceptsFinalWithRawNewlines(t *testing.T) {
	action, ok := parseAction("{\"action\":\"final\",\"content\":\"第一行\n第二行\"}")
	if !ok {
		t.Fatal("expected lenient final action")
	}
	if action.Action != "final" || action.Content != "第一行\n第二行" {
		t.Fatalf("action = %#v", action)
	}
}

func TestParseActionRestoresDoubleEscapedFinalNewlines(t *testing.T) {
	action, ok := parseAction(`{"action":"final","content":"第一段\\n\\n第二段"}`)
	if !ok {
		t.Fatal("expected final action")
	}
	if action.Action != "final" || action.Content != "第一段\n\n第二段" {
		t.Fatalf("action = %#v", action)
	}
}

func TestParseActionRestoresMixedFinalNewlines(t *testing.T) {
	action, ok := parseAction("{\"action\":\"final\",\"content\":\"第一段\\\\n\\\\n第二段\n第三段\"}")
	if !ok {
		t.Fatal("expected lenient final action")
	}
	if action.Action != "final" || action.Content != "第一段\n\n第二段\n第三段" {
		t.Fatalf("action = %#v", action)
	}
}

func TestParseActionDoesNotRestoreToolInputNewlines(t *testing.T) {
	action, ok := parseAction(`{"action":"tool","tool":"demo","input":{"text":"第一段\\n第二段"}}`)
	if !ok {
		t.Fatal("expected tool action")
	}
	if action.Action != "tool" || action.Input["text"] != `第一段\n第二段` {
		t.Fatalf("action = %#v", action)
	}
}

// TestRunnerCallsToolAndReturnsFinal 验证对应功能场景。
func TestRunnerCallsToolAndReturnsFinal(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TZ", "UTC")
	writeTestFile(t, dir, "note.txt", "hello from file")

	client := &scriptedClient{responses: []string{
		`{"action":"tool","tool":"read","input":{"path":"note.txt"}}`,
		`{"action":"final","content":"文件里写着 hello from file"}`,
	}}
	runner, err := NewRunner(client, Config{WorkDir: dir, MaxSteps: 3}, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := runner.Run(context.Background(), Request{Messages: []llm.Message{{Role: llm.RoleUser, Content: "读一下 note.txt"}}})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Text != "文件里写着 hello from file" {
		t.Fatalf("Text = %q", resp.Text)
	}
	if len(resp.Steps) != 1 || resp.Steps[0].Tool != "read" {
		t.Fatalf("Steps = %#v", resp.Steps)
	}
	if len(client.requests) != 2 {
		t.Fatalf("requests = %d, want 2", len(client.requests))
	}
	foundToolResult := false
	for _, msg := range client.requests[1].Messages {
		if strings.Contains(msg.Content, "hello from file") {
			foundToolResult = true
			break
		}
	}
	if !foundToolResult {
		t.Fatalf("second request did not include tool result: %#v", client.requests[1].Messages)
	}
}

func TestRunnerCarriesRichToolResultPartsIntoNextModelTurn(t *testing.T) {
	tool := &richResultTestTool{imageURL: "data:image/png;base64,YQ=="}
	client := &scriptedClient{responses: []string{
		`{"action":"tool","tool":"history_images","input":{"message_ids":["m1"]}}`,
		`{"action":"final","content":"看完了"}`,
	}}
	runner, err := NewRunner(client, Config{WorkDir: t.TempDir(), MaxSteps: 2}, NewToolRegistry(tool))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := runner.Run(context.Background(), Request{Messages: []llm.Message{{Role: llm.RoleUser, Content: "看原图"}}})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Text != "看完了" || len(client.requests) != 2 {
		t.Fatalf("response=%#v requests=%d", resp, len(client.requests))
	}
	var found bool
	for _, message := range client.requests[1].Messages {
		if !strings.Contains(message.Content, `"loaded":1`) {
			continue
		}
		for _, part := range message.Parts {
			if part.Type == llm.ContentPartImageURL && part.ImageURL == tool.imageURL {
				found = true
			}
		}
	}
	if !found {
		t.Fatalf("second request did not include rich image result: %#v", client.requests[1].Messages)
	}
}

func TestRunnerPreservesCompleteToolErrors(t *testing.T) {
	longError := strings.Repeat("tool-error-segment-", 180) + "tail-marker"
	tool := &errorTestTool{message: longError}
	client := &scriptedClient{responses: []string{
		`{"action":"tool","tool":"error","input":{}}`,
		`{"action":"final","content":"reported"}`,
	}}
	var completedEvent RunEvent
	runner, err := NewRunner(client, Config{WorkDir: t.TempDir(), MaxSteps: 2}, NewToolRegistry(tool))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := runner.Run(context.Background(), Request{
		Messages: []llm.Message{{Role: llm.RoleUser, Content: "执行"}},
		Observer: func(_ context.Context, event RunEvent) {
			if event.Phase == RunPhaseToolCompleted {
				completedEvent = event
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.Steps) != 1 || resp.Steps[0].Error != longError {
		t.Fatalf("tool error was truncated: %#v", resp.Steps)
	}
	if completedEvent.Error != longError {
		t.Fatalf("observer error length = %d, want %d", len(completedEvent.Error), len(longError))
	}
	if len(client.requests) != 2 {
		t.Fatalf("requests = %d, want 2", len(client.requests))
	}
	foundCompleteError := false
	for _, message := range client.requests[1].Messages {
		if strings.Contains(message.Content, longError) {
			foundCompleteError = true
			break
		}
	}
	if !foundCompleteError {
		t.Fatal("the next model turn did not receive the complete tool error")
	}
	var diagnostic string
	for _, message := range client.requests[1].Messages {
		if strings.Contains(message.Content, "TOOL_EXECUTION_ERROR") && strings.Contains(message.Content, "registered: true") {
			diagnostic = message.Content
			break
		}
	}
	for _, want := range []string{"tool: error", "registered: true", "不得声称工具不存在"} {
		if !strings.Contains(diagnostic, want) {
			t.Fatalf("tool diagnostic missing %q: %q", want, diagnostic)
		}
	}
}

func TestRunnerPromptDistinguishesQueuedImageTaskFromCompletion(t *testing.T) {
	// 「queued 不等于画好了」跟着 image 的工具结果给（pending_note），这里守的是通用的
	// 执行失败不等于工具不存在。
	runner, err := NewRunner(&scriptedClient{}, Config{WorkDir: t.TempDir()}, NewToolRegistry(&countingTool{name: "image"}))
	if err != nil {
		t.Fatal(err)
	}
	prompt := runner.systemPrompt()
	if strings.Contains(prompt, "queued=true") {
		t.Fatal("image 受理后怎么说属于它自己的结果，不该再写进系统提示词")
	}
	for _, want := range []string{"TOOL_EXECUTION_ERROR", "工具不存在"} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("runner prompt missing %q: %s", want, prompt)
		}
	}
}

// TestRunnerFinalizesAfterToolBudgetExhausted 验证最后一次工具结果始终有额外收尾机会。
func TestRunnerFinalizesAfterToolBudgetExhausted(t *testing.T) {
	dir := t.TempDir()
	writeTestFile(t, dir, "note.txt", "hello from file")

	client := &scriptedClient{responses: []string{
		`{"action":"tool","tool":"read","input":{"path":"note.txt"}}`,
		`{"action":"final","content":"文件内容是 hello from file"}`,
	}}
	runner, err := NewRunner(client, Config{WorkDir: dir, MaxSteps: 1}, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := runner.Run(context.Background(), Request{Messages: []llm.Message{{Role: llm.RoleUser, Content: "读一下 note.txt"}}})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Text != "文件内容是 hello from file" {
		t.Fatalf("Text = %q", resp.Text)
	}
	if len(resp.Steps) != 1 || resp.Steps[0].Tool != "read" {
		t.Fatalf("Steps = %#v", resp.Steps)
	}
	if len(client.requests) != 2 || !strings.Contains(client.requests[1].Messages[len(client.requests[1].Messages)-1].Content, "禁止再调用任何工具") {
		t.Fatalf("finalization request = %#v", client.requests)
	}
}

func TestRunnerRepairsEmptyFinalize(t *testing.T) {
	client := &scriptedClient{responses: []string{
		`{"action":"final","content":""}`,
		`{"action":"final","content":"补上正文了"}`,
	}}
	runner, err := NewRunner(client, Config{WorkDir: t.TempDir()}, NewToolRegistry())
	if err != nil {
		t.Fatal(err)
	}
	resp, err := runner.Run(context.Background(), Request{Messages: []llm.Message{{Role: llm.RoleUser, Content: "你好"}}})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Text != "补上正文了" {
		t.Fatalf("Text = %q", resp.Text)
	}
	if len(client.requests) != 2 {
		t.Fatalf("requests = %d, want 2", len(client.requests))
	}
	repairSeen := false
	for _, msg := range client.requests[1].Messages {
		if strings.Contains(msg.Content, "没有携带任何正文") {
			repairSeen = true
			break
		}
	}
	if !repairSeen {
		t.Fatal("repair prompt for empty finalize was not sent back to the model")
	}
}

func TestRunnerFailsWithEmptyFinalizeAfterRepairsExhausted(t *testing.T) {
	// 默认修复预算 3 次；收尾阶段是最后一次机会，仍为空则按协议错误失败，
	// 不能返回空文本让下游兜底发送。
	client := &scriptedClient{responses: []string{
		`{"action":"final","content":""}`,
		`{"action":"final","content":""}`,
		`{"action":"final","content":""}`,
		`{"action":"final","content":""}`,
	}}
	runner, err := NewRunner(client, Config{WorkDir: t.TempDir()}, NewToolRegistry())
	if err != nil {
		t.Fatal(err)
	}
	_, err = runner.Run(context.Background(), Request{Messages: []llm.Message{{Role: llm.RoleUser, Content: "你好"}}})
	if !errors.Is(err, errEmptyFinalize) {
		t.Fatalf("err = %v, want errEmptyFinalize", err)
	}
}

// 最终答复的正文不再被扫描：模型说「接下来我会查询」也按它的原话发出去，不退回去
// 修。判断一句话是不是在承诺调工具是语义问题，正则只认得固定句式，误中误漏都有。
func TestRunnerDoesNotRepairFinalByScanningItsText(t *testing.T) {
	tool := &countingTool{name: "lookup"}
	client := &scriptedClient{responses: []string{
		`{"action":"final","content":"接下来我会调用你给的那个比喻来解释一下这道题。"}`,
	}}
	runner, err := NewRunner(client, Config{WorkDir: t.TempDir()}, NewToolRegistry(tool))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := runner.Run(context.Background(), Request{Messages: []llm.Message{{Role: llm.RoleUser, Content: "换个说法讲讲"}}})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Text != "接下来我会调用你给的那个比喻来解释一下这道题。" || tool.calls != 0 || len(client.requests) != 1 {
		t.Fatalf("resp=%#v tool.calls=%d requests=%d", resp, tool.calls, len(client.requests))
	}
}

// 图片任务受理后 send 写了正文却没填 task_state：直接按 pending 发出，不为补一个
// 标记字段打回重写。
func TestRunnerTreatsQueuedImageSendWithTextAsPending(t *testing.T) {
	tool := &queuedImageTestTool{}
	client := &scriptedClient{responses: []string{
		`{"action":"tool","tool":"image","input":{"prompt":"画一只奶鼠"}}`,
		`{"action":"final","content":"在画了，画好自动发出来。"}`,
	}}
	runner, err := NewRunner(client, Config{WorkDir: t.TempDir(), MaxSteps: 3}, NewToolRegistry(tool))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := runner.Run(context.Background(), Request{Messages: []llm.Message{{Role: llm.RoleUser, Content: "画一只奶鼠"}}})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Text != "在画了，画好自动发出来。" || len(client.requests) != 2 || tool.calls != 1 {
		t.Fatalf("resp=%#v requests=%d calls=%d", resp, len(client.requests), tool.calls)
	}
}

// 空正文、又没填 pending 的收尾仍然要打回：这一轮得让用户知道图在画。
func TestRunnerRepairsEmptyFinalAfterQueuedImage(t *testing.T) {
	tool := &queuedImageTestTool{}
	client := &scriptedClient{responses: []string{
		`{"action":"tool","tool":"image","input":{"prompt":"画一只奶鼠"}}`,
		`{"action":"final","content":""}`,
		`{"action":"final","task_state":"pending","content":"已经开始画啦，完成后会自动发出来。"}`,
	}}
	runner, err := NewRunner(client, Config{WorkDir: t.TempDir(), MaxSteps: 3}, NewToolRegistry(tool))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := runner.Run(context.Background(), Request{Messages: []llm.Message{{Role: llm.RoleUser, Content: "画一只奶鼠"}}})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Text != "已经开始画啦，完成后会自动发出来。" || len(client.requests) != 3 || tool.calls != 1 {
		t.Fatalf("resp=%#v requests=%d calls=%d", resp, len(client.requests), tool.calls)
	}
	if !strings.Contains(client.requests[2].Messages[len(client.requests[2].Messages)-1].Content, "task_state 必须是 pending") {
		t.Fatalf("repair prompt = %#v", client.requests[2].Messages)
	}
}

func TestRunnerAcceptsPendingImageStatus(t *testing.T) {
	tool := &queuedImageTestTool{}
	client := &scriptedClient{responses: []string{
		`{"action":"tool","tool":"image","input":{"prompt":"画一只奶鼠"}}`,
		`{"action":"final","task_state":"pending","content":"已经开始生成，完成后会自动发送。"}`,
	}}
	runner, err := NewRunner(client, Config{WorkDir: t.TempDir(), MaxSteps: 3}, NewToolRegistry(tool))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := runner.Run(context.Background(), Request{Messages: []llm.Message{{Role: llm.RoleUser, Content: "画一只奶鼠"}}})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Text != "已经开始生成，完成后会自动发送。" || len(client.requests) != 2 || tool.calls != 1 {
		t.Fatalf("resp=%#v requests=%d calls=%d", resp, len(client.requests), tool.calls)
	}
}

func TestRunnerDoesNotLeakMalformedToolEnvelopeAfterMaxSteps(t *testing.T) {
	client := &scriptedClient{responses: []string{
		`{"action":"tool","tool":"read","input":{"path":"broken.txt}`,
		`{"action":"final","content":"工具请求格式有误，无法读取文件。"}`,
	}}
	runner, err := NewRunner(client, Config{WorkDir: t.TempDir(), MaxSteps: 1}, NewToolRegistry())
	if err != nil {
		t.Fatal(err)
	}
	resp, err := runner.Run(context.Background(), Request{Messages: []llm.Message{{Role: llm.RoleUser, Content: "读取"}}})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Text != "工具请求格式有误，无法读取文件。" {
		t.Fatalf("Text = %q", resp.Text)
	}
}

func TestRunnerDoesNotExecuteToolRequestedDuringFinalization(t *testing.T) {
	dir := t.TempDir()
	writeTestFile(t, dir, "note.txt", "hello")
	client := &scriptedClient{responses: []string{
		`{"action":"tool","tool":"read","input":{"path":"note.txt"}}`,
		`{"action":"tool","tool":"read","input":{"path":"note.txt"}}`,
	}}
	runner, err := NewRunner(client, Config{WorkDir: dir, MaxSteps: 1}, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := runner.Run(context.Background(), Request{Messages: []llm.Message{{Role: llm.RoleUser, Content: "读取"}}})
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.Steps) != 1 {
		t.Fatalf("finalization executed another tool: %#v", resp.Steps)
	}
	if !strings.Contains(resp.Text, "已经执行过的操作不会重复执行") {
		t.Fatalf("Text = %q", resp.Text)
	}
}

func TestRunnerStopsAfterTerminalTool(t *testing.T) {
	tool := &terminalTestTool{}
	client := &scriptedClient{responses: []string{
		`{"action":"tool","tool":"terminal","input":{}}`,
		`{"action":"final","content":"should not be requested"}`,
	}}
	runner, err := NewRunner(client, Config{WorkDir: t.TempDir()}, NewToolRegistry(tool))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := runner.Run(context.Background(), Request{Messages: []llm.Message{{Role: llm.RoleUser, Content: "执行"}}})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Text != "任务已启动" || len(client.requests) != 1 || len(resp.Steps) != 1 {
		t.Fatalf("resp = %#v requests = %d", resp, len(client.requests))
	}
}

// TestRunnerPromptKeepsSkillsOutOfStableProtocol 验证 skills 清单不进系统提示词，
// 只有「先 read_skill」这条规则常驻。
func TestRunnerPromptKeepsSkillsOutOfStableProtocol(t *testing.T) {
	registry := NewToolRegistry(&SkillsReadTool{})
	registry.SetSkills([]SkillMetadata{{Name: "demo-skill", Description: "Use demo.", Path: "/tmp/demo/SKILL.md"}})
	runner := &Runner{cfg: Config{SkillsListBudget: 8000}.WithDefaults(), registry: registry}
	protocol := runner.systemPrompt()
	hint := runner.explicitSkillPrompt(Request{Messages: []llm.Message{{Role: llm.RoleUser, Content: "请用 $demo-skill"}}}, nil)
	if strings.Contains(protocol, "demo-skill") || strings.Contains(protocol, "Available skills") {
		t.Fatalf("skills catalog leaked into the stable protocol: %s", protocol)
	}
	if !strings.Contains(protocol, "read_skill") {
		t.Fatalf("stable protocol lost the read_skill rule: %s", protocol)
	}
	if !strings.Contains(hint, "demo-skill") || !strings.Contains(hint, "Explicitly Mentioned Skills") {
		t.Fatalf("request hint = %s", hint)
	}
}

// TestRunnerSkillsCatalogRidesInTrailingBlock 验证目录挂在消息尾部的易变块里，
// 且当前轮仍是最后一条。
func TestRunnerSkillsCatalogSitsBeforeHistory(t *testing.T) {
	client := &scriptedClient{}
	registry := NewToolRegistry(&SkillsReadTool{})
	registry.SetSkills([]SkillMetadata{{Name: "demo-skill", Description: "Use demo.", Path: "/tmp/demo/SKILL.md"}})
	runner := &Runner{client: client, cfg: Config{}.WithDefaults(), registry: registry}
	caller := []llm.Message{
		{Role: llm.RoleSystem, Content: "人设提示词"},
		{Role: llm.RoleUser, Content: "【历史参考消息】旧问题"},
		{Role: llm.RoleUser, Content: "【当前需要回复的消息】用一下 skill"},
	}
	if _, err := runner.Run(context.Background(), Request{Messages: caller}); err != nil {
		t.Fatal(err)
	}
	messages := client.requests[0].Messages
	catalogIndex := -1
	for index, message := range messages {
		if strings.Contains(message.Content, "## Skills") {
			catalogIndex = index
		}
	}
	if catalogIndex < 0 {
		t.Fatalf("skills catalog missing from the request: %#v", messages)
	}
	if !strings.Contains(messages[catalogIndex].Content, "demo-skill") {
		t.Fatalf("catalog = %q", messages[catalogIndex].Content)
	}
	// 人设排最前，紧跟 Agent 协议，再接 skills 目录与历史，全部跟着前缀缓存走。
	if catalogIndex != 2 || !strings.Contains(messages[0].Content, "人设提示词") || !strings.Contains(messages[1].Content, "内置 Agent") || !strings.Contains(messages[3].Content, "旧问题") {
		t.Fatalf("catalog should sit after persona+agent system and before history, got %d: %#v", catalogIndex, messages)
	}
	if !strings.Contains(messages[len(messages)-1].Content, "【当前需要回复的消息】") {
		t.Fatalf("current turn is no longer last: %#v", messages)
	}
}

// 主人比群成员多几份 skill：目录对两个人是同一份（多出来的注明对谁开放），历史之前那段
// 和续接校验键都一样，交替说话不再让续接作废；成员去读用不了的那份时直接被拒绝。
func TestRunnerSkillCatalogIsSameForEverySpeaker(t *testing.T) {
	dir := t.TempDir()
	ownerPath := filepath.Join(dir, "SKILL.md")
	if err := os.WriteFile(ownerPath, []byte("# owner skill body"), 0o600); err != nil {
		t.Fatal(err)
	}
	shared := SkillMetadata{Name: "demo-skill", Description: "Use demo.", Path: "/tmp/demo/SKILL.md"}
	ownerOnly := SkillMetadata{Name: "another-skill", Description: "Owner only.", Path: ownerPath}
	audience := map[string]string{"another-skill": "只对主人开放"}
	run := func(usable []SkillMetadata, locked []SkillMetadata) ([]llm.Message, *ToolRegistry) {
		client := &scriptedClient{}
		registry := NewToolRegistry()
		registry.RegisterScopedSkills(nil, usable, nil)
		registry.SetSkillAudience(audience, locked)
		runner := &Runner{client: client, cfg: Config{}.WithDefaults(), registry: registry}
		_, err := runner.Run(context.Background(), Request{Messages: []llm.Message{
			{Role: llm.RoleSystem, Content: "人设提示词"},
			{Role: llm.RoleUser, Content: "【历史参考消息】旧问题"},
			{Role: llm.RoleUser, Content: "【当前需要回复的消息】用一下 skill"},
		}})
		if err != nil {
			t.Fatal(err)
		}
		return client.requests[0].Messages, registry
	}
	member, memberRegistry := run([]SkillMetadata{shared}, []SkillMetadata{ownerOnly})
	owner, ownerRegistry := run([]SkillMetadata{shared, ownerOnly}, nil)
	if member[2].Content != owner[2].Content {
		t.Fatalf("历史之前的 skill 目录应当是同一份：\nmember=%q\nowner=%q", member[2].Content, owner[2].Content)
	}
	if !strings.Contains(member[2].Content, "- another-skill: Owner only.〔只对主人开放〕") || !strings.Contains(member[2].Content, "- demo-skill: Use demo.") {
		t.Fatalf("目录应当列出全部 skill 并注明开放范围：%q", member[2].Content)
	}
	read := func(registry *ToolRegistry) (string, error) {
		tool, ok := registry.Get("read_skill")
		if !ok {
			t.Fatal("read_skill missing")
		}
		return tool.Run(context.Background(), map[string]any{"name": "another-skill"})
	}
	if _, err := read(memberRegistry); err == nil || !strings.Contains(err.Error(), "只对主人开放") || !strings.Contains(err.Error(), "当前发言者不能用") {
		t.Fatalf("成员读用不了的 skill 应当被拒绝并说明对谁开放：%v", err)
	}
	if output, err := read(ownerRegistry); err != nil || !strings.Contains(output, "owner skill body") {
		t.Fatalf("主人应当照常读到：%q %v", output, err)
	}
}

func TestToolDescriptionsAreCompactedForAgentProtocol(t *testing.T) {
	description := strings.Repeat("very long tool guidance ", 100) + "input: {\"query\":\"string\"}"
	registry := NewToolRegistry(&longDescriptionTestTool{description: description})
	compact := registry.Descriptions()
	if !strings.Contains(compact, `input: {"query":"string"}`) {
		t.Fatalf("compact description lost its input schema: %q", compact)
	}
	if len([]rune(compact)) > 760 {
		t.Fatalf("compact description is still too large: %d runes", len([]rune(compact)))
	}
	if !strings.Contains(compact, "... input:") {
		t.Fatalf("purpose was not compacted ahead of the complete input schema: %q", compact)
	}
}

func TestRunnerKeepsTrustedRuntimeClockOutsideStableProtocol(t *testing.T) {
	client := &scriptedClient{}
	runner := &Runner{client: client, cfg: Config{}.WithDefaults(), registry: NewToolRegistry()}
	if _, err := runner.Run(context.Background(), Request{Messages: []llm.Message{{Role: llm.RoleUser, Content: "现在几点"}}}); err != nil {
		t.Fatal(err)
	}
	if len(client.requests) != 1 || len(client.requests[0].Messages) < 3 {
		t.Fatalf("requests = %#v", client.requests)
	}
	protocol := client.requests[0].Messages[0].Content
	clock := client.requests[0].Messages[1].Content
	if strings.Contains(protocol, "当前运行时钟") {
		t.Fatalf("volatile clock leaked into stable protocol: %s", protocol)
	}
	if !strings.Contains(clock, "当前运行时钟") || !strings.Contains(clock, time.Now().Format("2006-01-02")) || !strings.Contains(clock, "不要声称无法访问实时时钟") {
		t.Fatalf("clock message = %q", clock)
	}
}

func TestRunnerAppendsVolatileClockAfterCallerPrompt(t *testing.T) {
	client := &scriptedClient{}
	runner := &Runner{client: client, cfg: Config{}.WithDefaults(), registry: NewToolRegistry()}
	caller := []llm.Message{
		{Role: llm.RoleSystem, Content: "人设提示词"},
		{Role: llm.RoleUser, Content: "【历史参考消息】旧问题"},
		{Role: llm.RoleUser, Content: "【当前需要回复的消息】现在几点"},
	}
	if _, err := runner.Run(context.Background(), Request{Messages: caller}); err != nil {
		t.Fatal(err)
	}
	messages := client.requests[0].Messages
	// 时钟必须排在调用方的人设、Agent 协议和历史之后，否则前缀缓存从开头就断了。
	if !strings.Contains(messages[0].Content, "人设提示词") || !strings.Contains(messages[1].Content, "内置 Agent") || !strings.Contains(messages[2].Content, "【历史参考消息】") {
		t.Fatalf("caller prompt was displaced: %#v", messages)
	}
	if !strings.Contains(messages[3].Content, RuntimeClockMarker) {
		t.Fatalf("clock is not in the trailing block: %#v", messages)
	}
	// 当前消息必须仍是最后一条，下游按最后下标判定当前轮。
	if !strings.Contains(messages[len(messages)-1].Content, "【当前需要回复的消息】") {
		t.Fatalf("current turn is no longer last: %#v", messages)
	}
}

func TestRunnerOrdersPersonaFirstAndCallerTailAnchorsAdjacentToCurrentTurn(t *testing.T) {
	client := &scriptedClient{responses: []string{`{"action":"final","content":"好的"}`}}
	registry := NewToolRegistry(&countingTool{name: "common"}, &countingTool{name: "owner_only"})
	runner, err := NewRunner(client, Config{
		WorkDir:     t.TempDir(),
		MaxSteps:    6,
		CoreTools:   []string{"common"},
		SharedTools: map[string]bool{"common": true},
	}, registry)
	if err != nil {
		t.Fatal(err)
	}
	caller := []llm.Message{
		{Role: llm.RoleSystem, Content: "# 内置默认\n你是 Diana"},
		{Role: llm.RoleUser, Content: "[历史 10:00] 甲: 你好", CacheBreakpoint: true},
		{Role: llm.RoleUser, Content: "【关系、权限与分层长期记忆】…"},
		{Role: llm.RoleSystem, Content: "【收尾人设提醒】\n温柔自然"},
		{Role: llm.RoleSystem, Content: RuntimeClockMarker + "2026-12-02 20:00:00"},
		{Role: llm.RoleSystem, Content: `本条引用标记：<diana-quote id="m1"/>`},
		{Role: llm.RoleUser, Content: "【当前需要回复的消息】甲: 帮我看看"},
	}
	_, err = runner.Run(context.Background(), Request{Messages: caller})
	if err != nil {
		t.Fatal(err)
	}
	msgs := client.requests[0].Messages
	if !strings.HasPrefix(msgs[0].Content, "# 内置默认") {
		t.Fatalf("persona must be first leading system message, got msgs[0]=%q", msgs[0].Content)
	}
	if !strings.Contains(msgs[1].Content, "内置 Agent") {
		t.Fatalf("agent protocol must follow persona as msgs[1], got %q", msgs[1].Content)
	}
	reminderIdx, quoteIdx := -1, -1
	for i, m := range msgs {
		if strings.Contains(m.Content, "【收尾人设提醒】") {
			reminderIdx = i
		}
		if strings.Contains(m.Content, "<diana-quote") {
			quoteIdx = i
		}
	}
	if reminderIdx < 0 || quoteIdx < 0 {
		t.Fatalf("missing expected tail blocks: reminder=%d quote=%d msgs=%#v", reminderIdx, quoteIdx, msgs)
	}
	if !(reminderIdx < quoteIdx && quoteIdx == len(msgs)-2) {
		t.Fatalf("caller closing anchors must sit right before the current turn: reminder=%d quote=%d total=%d", reminderIdx, quoteIdx, len(msgs))
	}
}

func TestRunnerSkipsClockWhenCallerAlreadyProvidesOne(t *testing.T) {
	client := &scriptedClient{}
	runner := &Runner{client: client, cfg: Config{}.WithDefaults(), registry: NewToolRegistry()}
	caller := []llm.Message{
		{Role: llm.RoleSystem, Content: RuntimeClockMarker + "2026-08-12 23:00:00（时区 CST，UTC+08:00）"},
		{Role: llm.RoleUser, Content: "现在几点"},
	}
	if _, err := runner.Run(context.Background(), Request{Messages: caller}); err != nil {
		t.Fatal(err)
	}
	clocks := 0
	for _, message := range client.requests[0].Messages {
		if strings.Contains(message.Content, RuntimeClockMarker) {
			clocks++
		}
	}
	if clocks != 1 {
		t.Fatalf("clock injected %d times, want 1: %#v", clocks, client.requests[0].Messages)
	}
}

func TestRunnerPromptExplainsBoundedIterativeWebSearch(t *testing.T) {
	runner := &Runner{cfg: Config{MaxSteps: 8}.WithDefaults(), registry: NewToolRegistry(&countingWebSearchTool{})}
	prompt := runner.systemPrompt()
	for _, expected := range []string{"本轮最多调用 8 次工具", "insufficient_evidence", "别重复同一个 query", "搜索词只写公开问题需要的名称"} {
		if !strings.Contains(prompt, expected) {
			t.Fatalf("prompt does not contain %q: %s", expected, prompt)
		}
	}
}

func TestRunnerPromptRequiresToolsForCurrentState(t *testing.T) {
	runner := &Runner{cfg: Config{}.WithDefaults(), registry: NewToolRegistry(&countingTool{name: "current_state"})}
	prompt := runner.systemPrompt()
	for _, expected := range []string{"当前状态、动态数据或受控信息", "必须先调用最相关的工具", "不得用提示词、历史消息、记忆摘要或先前回复"} {
		if !strings.Contains(prompt, expected) {
			t.Fatalf("prompt does not contain %q: %s", expected, prompt)
		}
	}
}

func TestRunnerPreservesWebSearchCandidatesAndDropsUnrelatedInput(t *testing.T) {
	tool := &countingWebSearchTool{}
	client := &scriptedClient{responses: []string{
		`{"action":"tool","tool":"web_search","input":{"query":"precise","queries":["alias","translated"],"chat_history":"private"}}`,
		`{"action":"final","content":"done"}`,
	}}
	runner, err := NewRunner(client, Config{WorkDir: t.TempDir()}, NewToolRegistry(tool))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := runner.Run(context.Background(), Request{Messages: []llm.Message{{Role: llm.RoleUser, Content: "查一下"}}}); err != nil {
		t.Fatal(err)
	}
	if len(tool.lastInput) != 2 || tool.lastInput["query"] != "precise" {
		t.Fatalf("input = %#v", tool.lastInput)
	}
	queries, ok := tool.lastInput["queries"].([]any)
	if !ok || len(queries) != 2 || queries[0] != "alias" || queries[1] != "translated" {
		t.Fatalf("queries = %#v", tool.lastInput["queries"])
	}
}

func TestRunnerPromptOmitsRulesForUnselectedTools(t *testing.T) {
	runner := &Runner{cfg: Config{MaxSteps: 8}.WithDefaults(), registry: NewToolRegistry(&countingWebSearchTool{})}
	prompt := runner.systemPrompt()
	for _, unexpected := range []string{"reminder", "schedule", "image", "browser_open", "read_skill"} {
		if strings.Contains(prompt, unexpected) {
			t.Fatalf("prompt unexpectedly contains unselected tool %q: %s", unexpected, prompt)
		}
	}
}

func TestRunnerOnlyPassesQueryToWebSearch(t *testing.T) {
	tool := &countingWebSearchTool{}
	client := &scriptedClient{responses: []string{
		`{"action":"tool","tool":"web_search","input":{"query":"长鑫存储 IPO 时间","num_results":10,"chat_history":"irrelevant"}}`,
		`{"action":"final","content":"done"}`,
	}}
	runner, err := NewRunner(client, Config{WorkDir: t.TempDir()}, NewToolRegistry(tool))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := runner.Run(context.Background(), Request{Messages: []llm.Message{{Role: llm.RoleUser, Content: "查一下"}}})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Text != "done" {
		t.Fatalf("Text = %q", resp.Text)
	}
	if len(tool.lastInput) != 1 || tool.lastInput["query"] != "长鑫存储 IPO 时间" {
		t.Fatalf("web search input = %#v, want query only", tool.lastInput)
	}
	if len(resp.Steps) != 1 || len(resp.Steps[0].Input) != 1 {
		t.Fatalf("steps = %#v, want sanitized input", resp.Steps)
	}
}

// 联网搜索不再单独限次：只受每轮规划步数（MaxSteps）约束。
func TestRunnerAllowsWebSearchUpToStepBudget(t *testing.T) {
	tool := &countingWebSearchTool{}
	client := &scriptedClient{responses: []string{
		`{"action":"tool","tool":"web_search","input":{"query":"first"}}`,
		`{"action":"tool","tool":"web_search","input":{"query":"second"}}`,
		`{"action":"tool","tool":"web_search","input":{"query":"third"}}`,
		`{"action":"tool","tool":"web_search","input":{"query":"fourth"}}`,
		`{"action":"final","content":"根据四次搜索结果回答"}`,
	}}
	runner, err := NewRunner(client, Config{WorkDir: t.TempDir(), MaxSteps: 5}, NewToolRegistry(tool))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := runner.Run(context.Background(), Request{Messages: []llm.Message{{Role: llm.RoleUser, Content: "查询"}}})
	if err != nil {
		t.Fatal(err)
	}
	if tool.calls != 4 || len(resp.Steps) != 4 {
		t.Fatalf("search calls = %d steps = %#v", tool.calls, resp.Steps)
	}
	if resp.Text != "根据四次搜索结果回答" {
		t.Fatalf("Text = %q", resp.Text)
	}
}

func TestRunnerProtocolRepairDoesNotConsumeToolBudget(t *testing.T) {
	tool := &countingTool{name: "demo"}
	client := &scriptedClient{responses: []string{
		`{"action":"none"}`,
		`{"action":"tool","tool":"demo","input":{"value":"ok"}}`,
		`{"action":"final","content":"done"}`,
	}}
	runner, err := NewRunner(client, Config{WorkDir: t.TempDir(), MaxSteps: 1}, NewToolRegistry(tool))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := runner.Run(context.Background(), Request{Messages: []llm.Message{{Role: llm.RoleUser, Content: "执行"}}})
	if err != nil {
		t.Fatal(err)
	}
	if tool.calls != 1 || len(resp.Steps) != 1 || resp.Steps[0].Skipped {
		t.Fatalf("tool calls=%d steps=%#v", tool.calls, resp.Steps)
	}
	if resp.Text != "done" || resp.ModelTurns != 3 || resp.FinishReason != "tool_budget_exhausted" {
		t.Fatalf("response = %#v", resp)
	}
}

func TestRunnerSkipsConsecutiveDuplicateToolCall(t *testing.T) {
	tool := &countingTool{name: "demo"}
	client := &scriptedClient{responses: []string{
		`{"action":"tool","tool":"demo","input":{"value":"same"}}`,
		`{"action":"tool","tool":"demo","input":{"value":"same"}}`,
		`{"action":"final","content":"used the first result"}`,
	}}
	var events []RunEvent
	runner, err := NewRunner(client, Config{WorkDir: t.TempDir(), MaxSteps: 2}, NewToolRegistry(tool))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := runner.Run(context.Background(), Request{
		Messages: []llm.Message{{Role: llm.RoleUser, Content: "执行"}},
		TraceID:  "trace-test",
		Observer: func(_ context.Context, event RunEvent) { events = append(events, event) },
	})
	if err != nil {
		t.Fatal(err)
	}
	if tool.calls != 1 || len(resp.Steps) != 2 || !resp.Steps[1].Skipped {
		t.Fatalf("tool calls=%d steps=%#v", tool.calls, resp.Steps)
	}
	if resp.TraceID != "trace-test" || resp.Text != "used the first result" {
		t.Fatalf("response = %#v", resp)
	}
	phases := make([]RunPhase, 0, len(events))
	for _, event := range events {
		if event.TraceID != "trace-test" {
			t.Fatalf("event trace = %q", event.TraceID)
		}
		phases = append(phases, event.Phase)
	}
	for _, want := range []RunPhase{RunPhaseStarted, RunPhaseToolStarted, RunPhaseToolCompleted, RunPhaseProtocolRepair, RunPhaseCompleted} {
		if !containsRunPhase(phases, want) {
			t.Fatalf("phases=%#v, missing %q", phases, want)
		}
	}
	// 被跳过的重复调用没有真正执行，不算进工具次数。
	if last := events[len(events)-1]; last.Phase != RunPhaseCompleted || last.ToolsExecuted != 1 {
		t.Fatalf("completed event = %#v", last)
	}
	// 收尾事件的工具耗时是各次工具完成事件耗时之和，跳过的那次不占时间。
	var toolMS int64
	for _, event := range events {
		if event.Phase == RunPhaseToolCompleted {
			toolMS += event.DurationMS
		}
	}
	if last := events[len(events)-1]; last.ToolsDurationMS != toolMS {
		t.Fatalf("ToolsDurationMS = %d, want %d", last.ToolsDurationMS, toolMS)
	}
}

func TestRunnerBoundsEveryToolCall(t *testing.T) {
	tool := &blockingTool{}
	client := &scriptedClient{responses: []string{
		`{"action":"tool","tool":"blocking","input":{}}`,
		`{"action":"final","content":"tool timed out"}`,
	}}
	runner, err := NewRunner(client, Config{WorkDir: t.TempDir(), MaxSteps: 1, ToolTimeoutMS: 10}, NewToolRegistry(tool))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := runner.Run(context.Background(), Request{Messages: []llm.Message{{Role: llm.RoleUser, Content: "执行"}}})
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.Steps) != 1 || !strings.Contains(resp.Steps[0].Error, "工具执行超时") {
		t.Fatalf("steps = %#v", resp.Steps)
	}
	if resp.Text != "tool timed out" {
		t.Fatalf("Text = %q", resp.Text)
	}
}

// 工具自己内部超时（比如渲染 10 秒没响应）时，模型要拿到工具给的原因，不能被改写成
// Runner 的「工具执行超时（上限 60000ms）」——那一句会让模型以为是自己调用太慢。
func TestRunnerKeepsToolsOwnTimeoutError(t *testing.T) {
	for name, toolErr := range map[string]error{
		"browser timeout":  &browserTimeoutError{message: "渲染 https://example.com/ 超时：10s 内页面没有响应，已停止加载"},
		"wrapped deadline": fmt.Errorf("渲染 https://example.com/ 超时：10s 内页面没有响应：%w", context.DeadlineExceeded),
	} {
		t.Run(name, func(t *testing.T) {
			tool := &errorTestTool{err: toolErr}
			client := &scriptedClient{responses: []string{
				`{"action":"tool","tool":"error","input":{}}`,
				`{"action":"final","content":"done"}`,
			}}
			runner, err := NewRunner(client, Config{WorkDir: t.TempDir(), MaxSteps: 1, ToolTimeoutMS: 60_000}, NewToolRegistry(tool))
			if err != nil {
				t.Fatal(err)
			}
			resp, err := runner.Run(context.Background(), Request{Messages: []llm.Message{{Role: llm.RoleUser, Content: "执行"}}})
			if err != nil {
				t.Fatal(err)
			}
			if len(resp.Steps) != 1 || !strings.Contains(resp.Steps[0].Error, "10s 内页面没有响应") || strings.Contains(resp.Steps[0].Error, "工具执行超时") {
				t.Fatalf("工具自己的超时原因被改写了：%#v", resp.Steps)
			}
		})
	}
}

func containsRunPhase(phases []RunPhase, wanted RunPhase) bool {
	for _, phase := range phases {
		if phase == wanted {
			return true
		}
	}
	return false
}

type scriptedClient struct {
	responses []string
	requests  []llm.GenerateRequest
}

type terminalTestTool struct{}

type longDescriptionTestTool struct {
	description string
}

func (*longDescriptionTestTool) Name() string          { return "long_description" }
func (t *longDescriptionTestTool) Description() string { return t.description }
func (*longDescriptionTestTool) Run(context.Context, map[string]any) (string, error) {
	return "ok", nil
}

type countingWebSearchTool struct {
	calls     int
	lastInput map[string]any
}

type countingTool struct {
	name  string
	calls int
}

type blockingTool struct{}

type errorTestTool struct {
	message string
	err     error
}

type richResultTestTool struct {
	imageURL string
}

type queuedImageTestTool struct {
	calls int
}

func (*countingWebSearchTool) Name() string        { return webSearchToolName }
func (*countingWebSearchTool) Description() string { return "test web search tool" }
func (t *countingWebSearchTool) Run(_ context.Context, input map[string]any) (string, error) {
	t.calls++
	t.lastInput = input
	return `{"status":"ok"}`, nil
}

func (t *countingTool) Name() string      { return t.name }
func (*countingTool) Description() string { return "test tool" }
func (t *countingTool) Run(context.Context, map[string]any) (string, error) {
	t.calls++
	return `{"status":"ok"}`, nil
}

func (*blockingTool) Name() string        { return "blocking" }
func (*blockingTool) Description() string { return "waits for context cancellation" }
func (*blockingTool) Run(ctx context.Context, _ map[string]any) (string, error) {
	<-ctx.Done()
	return "", ctx.Err()
}

func (*errorTestTool) Name() string        { return "error" }
func (*errorTestTool) Description() string { return "returns a test error" }
func (t *errorTestTool) Run(context.Context, map[string]any) (string, error) {
	if t.err != nil {
		return "", t.err
	}
	return "", errors.New(t.message)
}

func (*richResultTestTool) Name() string        { return "history_images" }
func (*richResultTestTool) Description() string { return "loads historical images" }
func (*richResultTestTool) Run(context.Context, map[string]any) (string, error) {
	return `{"loaded":1}`, nil
}
func (t *richResultTestTool) ToolResultParts(string) []llm.ContentPart {
	return []llm.ContentPart{{Type: llm.ContentPartImageURL, ImageURL: t.imageURL, Detail: "auto"}}
}

func (*queuedImageTestTool) Name() string        { return dianaImageToolName }
func (*queuedImageTestTool) Description() string { return "queues an image task" }
func (t *queuedImageTestTool) Run(context.Context, map[string]any) (string, error) {
	t.calls++
	return `{"ok":true,"queued":true,"task_id":"img-test","action":"generate"}`, nil
}

func (*terminalTestTool) Name() string        { return "terminal" }
func (*terminalTestTool) Description() string { return "test terminal tool" }
func (*terminalTestTool) Run(context.Context, map[string]any) (string, error) {
	return `{"message":"任务已启动"}`, nil
}
func (*terminalTestTool) TerminalResult(string) (string, bool) { return "任务已启动", true }

// Generate 调用当前模型 provider 生成回复。
func (c *scriptedClient) Generate(_ context.Context, req llm.GenerateRequest) (*llm.GenerateResponse, error) {
	c.requests = append(c.requests, req)
	if len(c.responses) == 0 {
		return &llm.GenerateResponse{Text: `{"action":"final","content":"done"}`}, nil
	}
	next := c.responses[0]
	c.responses = c.responses[1:]
	return &llm.GenerateResponse{Text: next}, nil
}

type nativeToolClient struct {
	requests []llm.GenerateRequest
}

func (c *nativeToolClient) Generate(_ context.Context, req llm.GenerateRequest) (*llm.GenerateResponse, error) {
	c.requests = append(c.requests, req)
	if len(c.requests) == 1 {
		return &llm.GenerateResponse{
			ToolCalls: []llm.ToolCall{{ID: "call-1", Name: "lookup", Arguments: map[string]any{"query": "Diana"}}},
			ResponsesOutput: []json.RawMessage{
				json.RawMessage(`{"type":"reasoning","id":"rs_1","encrypted_content":"opaque-state","summary":[]}`),
				json.RawMessage(`{"type":"function_call","id":"fc_1","call_id":"call-1","name":"lookup","arguments":"{\"query\":\"Diana\"}","status":"completed"}`),
			},
		}, nil
	}
	return &llm.GenerateResponse{Text: `{"action":"final","content":"native done"}`}, nil
}

func TestRunnerUsesNativeToolCallsAndReturnsToolResult(t *testing.T) {
	client := &nativeToolClient{}
	tool := &countingTool{name: "lookup"}
	runner, err := NewRunner(client, Config{MaxSteps: 2}, NewToolRegistry(tool))
	if err != nil {
		t.Fatal(err)
	}
	response, err := runner.Run(context.Background(), Request{Messages: []llm.Message{{Role: llm.RoleUser, Content: "look it up"}}})
	if err != nil {
		t.Fatal(err)
	}
	if response.Text != "native done" || tool.calls != 1 || len(client.requests) != 2 {
		t.Fatalf("response=%#v calls=%d requests=%d", response, tool.calls, len(client.requests))
	}
	if len(client.requests[0].Tools) != 2 || client.requests[0].Tools[0].Name != "lookup" || client.requests[0].Tools[1].Name != finalizeToolName {
		t.Fatalf("tools=%#v", client.requests[0].Tools)
	}
	messages := client.requests[1].Messages
	if len(messages) < 2 || messages[len(messages)-2].ToolCalls[0].ID != "call-1" || messages[len(messages)-1].Role != llm.RoleTool || messages[len(messages)-1].ToolCallID != "call-1" {
		t.Fatalf("native tool history=%#v", messages)
	}
	if len(messages[len(messages)-2].ResponsesOutput) != 2 {
		t.Fatalf("native Responses output history=%#v", messages[len(messages)-2].ResponsesOutput)
	}
}

// nativeFinalizeClient answers with a tool call, then with prose plus a native
// agent_finalize call, which is the shape providers produce when text and a
// tool call share one turn.
type nativeFinalizeClient struct {
	requests []llm.GenerateRequest
}

func (c *nativeFinalizeClient) Generate(_ context.Context, req llm.GenerateRequest) (*llm.GenerateResponse, error) {
	c.requests = append(c.requests, req)
	if len(c.requests) == 1 {
		return &llm.GenerateResponse{
			ToolCalls: []llm.ToolCall{{ID: "call-1", Name: "lookup", Arguments: map[string]any{"query": "Diana"}}},
		}, nil
	}
	return &llm.GenerateResponse{
		Text:      "文件内容是<diana-br/>第二行「带引号」的正文",
		ToolCalls: []llm.ToolCall{{ID: "call-2", Name: finalizeToolName, Arguments: map[string]any{}}},
	}, nil
}

func TestRunnerTakesFinalReplyFromTextWhenFinalizeCarriesNoContent(t *testing.T) {
	client := &nativeFinalizeClient{}
	tool := &countingTool{name: "lookup"}
	runner, err := NewRunner(client, Config{MaxSteps: 3}, NewToolRegistry(tool))
	if err != nil {
		t.Fatal(err)
	}
	response, err := runner.Run(context.Background(), Request{Messages: []llm.Message{{Role: llm.RoleUser, Content: "look it up"}}})
	if err != nil {
		t.Fatal(err)
	}
	if response.Text != "文件内容是<diana-br/>第二行「带引号」的正文" || response.FinishReason != "final" {
		t.Fatalf("response=%#v", response)
	}
	if tool.calls != 1 || len(client.requests) != 2 {
		t.Fatalf("calls=%d requests=%d", tool.calls, len(client.requests))
	}
}

type finalizeNewlineClient struct{ calls int }

func (c *finalizeNewlineClient) Generate(_ context.Context, _ llm.GenerateRequest) (*llm.GenerateResponse, error) {
	c.calls++
	content := "第一行\n第二行"
	if c.calls > 1 {
		content = "第一行<diana-br/>第二行"
	}
	return &llm.GenerateResponse{ToolCalls: []llm.ToolCall{{
		ID: "final", Name: finalizeToolName, Arguments: map[string]any{"content": content},
	}}}, nil
}

// 真实换行不再打回：发送层把它当 <diana-br/> 处理（见 assistant.normalizeExplicitReplyLayout）。
func TestRunnerKeepsLiteralNewlinesInFinalizeContent(t *testing.T) {
	client := &finalizeNewlineClient{}
	runner, err := NewRunner(client, Config{MaxSteps: 2}, NewToolRegistry(&countingTool{name: "unused"}))
	if err != nil {
		t.Fatal(err)
	}
	response, err := runner.Run(context.Background(), Request{Messages: []llm.Message{{Role: llm.RoleUser, Content: "reply"}}})
	if err != nil {
		t.Fatal(err)
	}
	if client.calls != 1 || response.Text != "第一行\n第二行" {
		t.Fatalf("calls=%d response=%#v", client.calls, response)
	}
}

// nativeBudgetClient never finishes on its own, so the run reaches the reserved
// finalization turn after the tool budget is exhausted.
type nativeBudgetClient struct {
	requests []llm.GenerateRequest
}

func (c *nativeBudgetClient) Generate(_ context.Context, req llm.GenerateRequest) (*llm.GenerateResponse, error) {
	c.requests = append(c.requests, req)
	if len(c.requests) == 1 {
		return &llm.GenerateResponse{
			ToolCalls: []llm.ToolCall{{ID: "call-1", Name: "lookup", Arguments: map[string]any{"query": "Diana"}}},
		}, nil
	}
	return &llm.GenerateResponse{
		ToolCalls: []llm.ToolCall{{ID: "call-2", Name: finalizeToolName, Arguments: map[string]any{"content": "已经查到了。"}}},
	}, nil
}

func TestRunnerForcesFinalizeToolOnFinalizationTurn(t *testing.T) {
	client := &nativeBudgetClient{}
	tool := &countingTool{name: "lookup"}
	runner, err := NewRunner(client, Config{MaxSteps: 1}, NewToolRegistry(tool))
	if err != nil {
		t.Fatal(err)
	}
	response, err := runner.Run(context.Background(), Request{Messages: []llm.Message{{Role: llm.RoleUser, Content: "look it up"}}})
	if err != nil {
		t.Fatal(err)
	}
	if response.Text != "已经查到了。" || response.FinishReason != "tool_budget_exhausted" {
		t.Fatalf("response=%#v", response)
	}
	finalization := client.requests[len(client.requests)-1]
	if finalization.ToolChoice != finalizeToolName || len(finalization.Tools) != 1 || finalization.Tools[0].Name != finalizeToolName {
		t.Fatalf("finalization request=%#v", finalization)
	}
}

// 调用方在历史之后还会放记忆块、发言者身份和时钟这类逐轮变化的消息。它标出的
// 稳定前缀末尾必须被沿用，否则断点落在易变消息上，前缀缓存每轮都要重写。
func TestRunnerHonorsCallerCacheBreakpoint(t *testing.T) {
	client := &scriptedClient{responses: []string{`{"action":"final","content":"好的"}`}}
	runner, err := NewRunner(client, Config{WorkDir: t.TempDir()}, NewToolRegistry())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := runner.Run(context.Background(), Request{Messages: []llm.Message{
		{Role: llm.RoleSystem, Content: "人设"},
		{Role: llm.RoleUser, Content: "历史"},
		{Role: llm.RoleAssistant, Content: "历史回复", CacheBreakpoint: true},
		{Role: llm.RoleUser, Content: "【当前发言者长期记忆】…"},
		{Role: llm.RoleSystem, Content: "当前发言者是主人"},
		{Role: llm.RoleUser, Content: "当前消息"},
	}}); err != nil {
		t.Fatal(err)
	}
	var marked []string
	for _, message := range client.requests[0].Messages {
		if message.CacheBreakpoint {
			marked = append(marked, message.Content)
		}
	}
	if len(marked) != 2 || marked[0] != "历史回复" || marked[1] != "当前消息" {
		t.Fatalf("cache breakpoints=%#v", marked)
	}
}

func TestRunnerMarksCacheBreakpointsAroundVolatilePrefix(t *testing.T) {
	client := &scriptedClient{responses: []string{`{"action":"final","content":"好的"}`}}
	runner, err := NewRunner(client, Config{WorkDir: t.TempDir()}, NewToolRegistry())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := runner.Run(context.Background(), Request{Messages: []llm.Message{
		{Role: llm.RoleUser, Content: "第一轮"},
		{Role: llm.RoleAssistant, Content: "第一轮回复"},
		{Role: llm.RoleUser, Content: "第二轮"},
	}}); err != nil {
		t.Fatal(err)
	}
	messages := client.requests[0].Messages
	var marked []string
	for _, message := range messages {
		if message.CacheBreakpoint {
			marked = append(marked, message.Content)
		}
	}
	// The stable prefix ends at the settled history; the moving breakpoint sits
	// on the newest message so the next turn reads this turn's cached prefix.
	if len(marked) != 2 || marked[0] != "第一轮回复" || marked[1] != "第二轮" {
		t.Fatalf("cache breakpoints=%#v", marked)
	}
}

// 搜索插件关掉之后浏览器还在，模型就该知道能用浏览器开搜索结果页查，而不是只能凭
// 印象答；那段只对 web_search 有意义的 claims 规则也不该再带。
func TestRunnerPromptSearchesThroughBrowserWithoutWebSearch(t *testing.T) {
	runner := &Runner{cfg: Config{MaxSteps: 8}.WithDefaults(), registry: NewToolRegistry(&countingTool{name: "browser_render"})}
	prompt := runner.systemPrompt()
	for _, want := range []string{"没有 web_search 时", "用 browser_render 打开 https://www.google.com/search?q=", "https://www.bing.com/search?q=", "人机验证页"} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("prompt missing %q: %s", want, prompt)
		}
	}
	for _, unexpected := range []string{"多部分检索必须先拆成可独立验证的通用 claims", "不要改用其他方式爬取搜索引擎"} {
		if strings.Contains(prompt, unexpected) {
			t.Fatalf("prompt unexpectedly contains %q", unexpected)
		}
	}

	// 两样都有时：web_search 优先，浏览器是它全部 provider 失败后的退路。
	runner = &Runner{cfg: Config{MaxSteps: 8}.WithDefaults(), registry: NewToolRegistry(&countingWebSearchTool{}, &countingTool{name: "browser_render"})}
	prompt = runner.systemPrompt()
	if !strings.Contains(prompt, "全部失败时有浏览器就用浏览器搜索") || !strings.Contains(prompt, "- 用浏览器搜索：用 browser_render") {
		t.Fatalf("fallback rule missing: %s", prompt)
	}

	// 什么浏览器都没有就不提。
	runner = &Runner{cfg: Config{MaxSteps: 8}.WithDefaults(), registry: NewToolRegistry(&countingTool{name: "common"})}
	if prompt = runner.systemPrompt(); strings.Contains(prompt, "bing.com") {
		t.Fatal("no browser tool, but prompt still suggests browser search")
	}
}

// 群友的 browser 有 captcha 没有 handoff：提示词得把「验证你来过」授权写清，
// 不然模型会学旧措辞直接放弃或自称不被允许。
func TestRunnerPromptSandboxCaptchaSelfSolve(t *testing.T) {
	member := &Runner{cfg: Config{MaxSteps: 8}.WithDefaults(), registry: NewToolRegistry(&countingTool{name: "browser_captcha"})}
	prompt := member.systemPrompt()
	for _, want := range []string{"撞人机验证先调 browser 的 captcha 自动过", "照指引自己 screenshot 截图", "别说自己不被允许"} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("prompt missing %q: %s", want, prompt)
		}
	}
	owner := &Runner{cfg: Config{MaxSteps: 8}.WithDefaults(), registry: NewToolRegistry(&countingTool{name: "browser_captcha"}, &countingTool{name: "browser_handoff"})}
	if prompt = owner.systemPrompt(); strings.Contains(prompt, "照指引自己 screenshot") {
		t.Fatal("主人有 handoff，不该出群友的自助验证规则")
	}
}

// 模拟群友发言时的真实上下文：注册表按群友沙箱配置建，runner 不带 handoff。
func TestMemberContextSimulation(t *testing.T) {
	reg := NewToolRegistry()
	reg.RegisterBrowserTools(t.TempDir(), Config{PersonalBrowser: &sandboxBrowserStub{personalBrowserStub{}}, BrowserSessionKey: "m1"})
	runner := &Runner{cfg: Config{MaxSteps: 8}.WithDefaults(), registry: reg}
	prompt := runner.systemPrompt()

	// 工具层面：captcha/screenshot/click 在、handoff 不在
	for _, name := range []string{"browser_captcha", "browser_screenshot", "browser_click"} {
		if _, ok := reg.getRegistered(name); !ok {
			t.Fatalf("群友注册表缺 %s", name)
		}
	}
	if _, ok := reg.getRegistered("browser_handoff"); ok {
		t.Fatal("群友不该有 handoff")
	}

	// 提示词层面：授权规则在，退缩措辞不在
	for _, want := range []string{"撞人机验证先调 browser 的 captcha 自动过", "照指引自己 screenshot", "别说自己不被允许"} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("群友提示词缺 %q", want)
		}
	}
	for _, bad := range []string{"别试图过验证"} {
		if strings.Contains(prompt, bad) {
			t.Fatalf("提示词还留着退缩措辞 %q", bad)
		}
	}

	// 找到规则段打出来人工核对
	for _, line := range strings.Split(prompt, "\n") {
		if strings.Contains(line, "人机验证") || strings.Contains(line, "captcha") {
			t.Logf("规则行: %s", line)
		}
	}
}

// TestAppendToolRepairKeepsContinuationScope 钉住被拒调用回填时也带上作用域。
// 丢了作用域，这批调用会被当成调用方自拼的原生历史：中途切到 DeepSeek 时不会被
// 改写成文本，缺思考内容直接 400；切到 Claude 时外来思考也不会被剥掉。
func TestAppendToolRepairKeepsContinuationScope(t *testing.T) {
	resp := &llm.GenerateResponse{ContinuationScope: "gemini-scope", ToolCalls: []llm.ToolCall{{ID: "call_0", Name: "unknown_tool"}}}
	messages := appendToolRepair(nil, resp, "", "工具不存在")
	if len(messages) != 2 || messages[0].ContinuationScope != "gemini-scope" {
		t.Fatalf("回填的工具调用丢了作用域：%+v", messages)
	}
}

type deadlineProbeTool struct {
	hasDeadline bool
	remaining   time.Duration
}

func (*deadlineProbeTool) Name() string        { return "research" }
func (*deadlineProbeTool) Description() string { return "multi-step research" }
func (t *deadlineProbeTool) Run(ctx context.Context, _ map[string]any) (string, error) {
	var deadline time.Time
	deadline, t.hasDeadline = ctx.Deadline()
	t.remaining = time.Until(deadline)
	return "ok", nil
}

func runDeadlineProbe(t *testing.T, ctx context.Context, cfg Config) *deadlineProbeTool {
	t.Helper()
	tool := &deadlineProbeTool{}
	client := &scriptedClient{responses: []string{`{"action":"tool","tool":"research","input":{}}`, `{"action":"final","content":"done"}`}}
	cfg.MaxSteps = 4
	runner, err := NewRunner(client, cfg, NewToolRegistry(tool))
	if err != nil {
		t.Fatal(err)
	}
	defer runner.Close()
	if _, err := runner.Run(ctx, Request{Messages: []llm.Message{{Role: llm.RoleUser, Content: "research"}}}); err != nil {
		t.Fatal(err)
	}
	return tool
}

// 默认不给单次工具调用加期限：密字长截图逐字转写要 110 秒，统一 60 秒会把它掐掉。
func TestRunnerDoesNotAddDeadlineToToolCallsByDefault(t *testing.T) {
	if tool := runDeadlineProbe(t, context.Background(), Config{}); tool.hasDeadline {
		t.Fatalf("runner added a %s deadline to a tool call", tool.remaining)
	}
}

func TestRunnerExplicitToolTimeoutStaysWithinParentDeadline(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	tool := runDeadlineProbe(t, ctx, Config{ToolTimeoutMS: 1000, FinalizationReserveMS: 1})
	if !tool.hasDeadline || tool.remaining >= 100*time.Millisecond {
		t.Fatalf("explicit tool timeout escaped the parent deadline: %v %s", tool.hasDeadline, tool.remaining)
	}
}

func TestUnboundedToolStillInheritsCancellation(t *testing.T) {
	parent, cancel := context.WithCancel(context.Background())
	ctx, cleanup := contextWithToolBudget(parent, 0, time.Second)
	defer cleanup()
	cancel()
	if !errors.Is(ctx.Err(), context.Canceled) {
		t.Fatal("parent cancellation did not reach tool")
	}
	parent, stop := context.WithTimeout(context.Background(), time.Second)
	defer stop()
	ctx, cleanup = contextWithToolBudget(parent, 0, time.Second)
	defer cleanup()
	want, _ := parent.Deadline()
	got, ok := ctx.Deadline()
	if !ok || !got.Equal(want) {
		t.Fatal("explicit parent deadline was detached")
	}
}

func TestSplitToolObservationRoundTripsEveryGuidance(t *testing.T) {
	output := "{\"ok\":true}\n\n第二段：中间也有空行"
	for _, test := range []struct {
		tool      string
		success   bool
		remaining int
		guidance  string
	}{
		{"chat_history", true, -1, toolGuidanceContinue},
		{"chat_history", true, 3, toolGuidanceContinue},
		{WebSearchToolName, true, 2, toolGuidanceWebSearch},
		{browserRenderToolName, true, 2, toolGuidanceBrowserRender},
		{WebSearchToolName, false, 0, toolGuidanceFailed},
	} {
		message := toolObservationMessage(test.tool, output, test.success, test.remaining)
		head, got, tail, ok := SplitToolObservation(message)
		if !ok || got != output || tail != "\n\n"+test.guidance || head+got+tail != message || !strings.HasPrefix(head, "工具 "+test.tool+" 执行") {
			t.Fatalf("%s success=%v: head=%q output=%q tail=%q ok=%v", test.tool, test.success, head, got, tail, ok)
		}
	}
	for _, text := range []string{
		"普通的聊天记录，没有工具框架",
		"工具 chat_history 执行成功：\n结果后面没有续写指引",
		"工具 x\n执行成功：\n跨行的开头不算\n\n" + toolGuidanceContinue,
	} {
		if _, _, _, ok := SplitToolObservation(text); ok {
			t.Fatalf("split unframed text: %q", text)
		}
	}
}

func TestChatSaveSkipsPlaceholderRetriesButAcceptsCorrectedID(t *testing.T) {
	tool := &countingTool{name: DownloadToolName}
	registry := NewToolRegistry(tool)

	client := &scriptedClient{responses: []string{
		`{"action":"tool","tool":"download","input":{"url":"x"}}`,
		`{"action":"tool","tool":"download","input":{"url":"ignore"}}`,
		`{"action":"tool","tool":"download","input":{"message_id":"42"}}`,
		`{"action":"tool","tool":"download","input":{"url":"https://example.org/pic.webp"}}`,
		`{"action":"final","content":"ok"}`,
	}}
	runner, err := NewRunner(client, Config{WorkDir: t.TempDir(), MaxSteps: 4}, registry)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := runner.Run(context.Background(), Request{Messages: []llm.Message{{Role: llm.RoleUser, Content: "保存贴纸"}}})
	if err != nil {
		t.Fatal(err)
	}
	if tool.calls != 3 || len(resp.Steps) != 4 || !resp.Steps[1].Skipped || resp.Steps[2].Skipped ||
		resp.Steps[2].Input["message_id"] != "42" || resp.Steps[3].Input["url"] != "https://example.org/pic.webp" {
		t.Fatalf("calls=%d steps=%+v", tool.calls, resp.Steps)
	}
}
