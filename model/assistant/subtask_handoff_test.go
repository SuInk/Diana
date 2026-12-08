// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/SuInk/diana/model/llm"
)

type gatedSubtaskProvider struct {
	release chan struct{}
	reply   string
}

func (p *gatedSubtaskProvider) Generate(ctx context.Context, _ llm.GenerateRequest) (*llm.GenerateResponse, error) {
	select {
	case <-p.release:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return &llm.GenerateResponse{Text: p.reply}, nil
}

// 做得快的子任务照旧在这一轮交回结果，不转后台。
func TestSubtaskFinishedWithinInlineWaitReturnsResult(t *testing.T) {
	runtime, _ := subtaskRuntime("合计对不上")
	tool := newDianaSubtaskTool(runtime, MessageEvent{Kind: EventKindGroup, GroupID: "g1", UserID: "u1"})
	tool.handoffFinish = func(context.Context, MessageEvent, string) (string, error) {
		t.Fatal("fast batch was handed off")
		return "", nil
	}
	out, err := tool.Run(context.Background(), analyzeSubtaskInput("对账", "材料"))
	if err != nil || !strings.Contains(out, "合计对不上") {
		t.Fatalf("out=%s err=%v", out, err)
	}
}

// 超过等待上限的整批转到后台：这一轮马上拿到「已转后台」，做完后由收尾步骤
// 读结果写回复发回会话，这一轮的取消不影响后台那批。
func TestSlowSubtaskHandsOffToBackgroundAndRepliesLater(t *testing.T) {
	provider := &gatedSubtaskProvider{release: make(chan struct{}), reply: "税率写错了"}
	channel := &recordingChannel{}
	runtime := NewRuntime(BotConfig{BotAccount: "42"}.WithDefaults(), channel, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) {
		return provider, nil
	})
	event := MessageEvent{Kind: EventKindGroup, GroupID: "g1", UserID: "u1", Segments: []MessageSegment{{Type: "text", Data: map[string]string{"text": "帮我核一下对账单"}}}}
	tool := newDianaSubtaskTool(runtime, event)
	tool.inlineWait = 20 * time.Millisecond
	finishRequest := make(chan string, 1)
	tool.handoffFinish = func(_ context.Context, _ MessageEvent, request string) (string, error) {
		finishRequest <- request
		return "核完了：税率写错了", nil
	}

	turnCtx, endTurn := context.WithCancel(context.Background())
	out, err := tool.Run(turnCtx, analyzeSubtaskInput("对账", "材料"))
	endTurn()
	if err != nil {
		t.Fatal(err)
	}
	var batch subtaskBatchResult
	if err := json.Unmarshal([]byte(out), &batch); err != nil {
		t.Fatalf("decode: %v out=%s", err, out)
	}
	if len(batch.Results) != 1 || batch.Results[0].Status != "started" || !strings.Contains(batch.Results[0].Output, "后台") {
		t.Fatalf("handoff result = %s", out)
	}

	close(provider.release)
	select {
	case request := <-finishRequest:
		if !strings.Contains(request, "帮我核一下对账单") || !strings.Contains(request, "税率写错了") {
			t.Fatalf("finish request:\n%s", request)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("handed-off batch never reached finish")
	}
	waitForSentText(t, channel, "核完了")
	tool.mu.Lock()
	got := tool.outputs["a"]
	tool.mu.Unlock()
	if !strings.Contains(got, "税率写错了") {
		t.Fatalf("stored output = %q", got)
	}
}
