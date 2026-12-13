// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SuInk/diana/model/llm"
)

// reaskProvider 模拟一次慢调查：先调一次工具，然后卡住直到放行才交结果。
// 同一个人追问「在吗」的那一轮直接回一句，并记下它看到的提示词。
type reaskProvider struct {
	t           *testing.T
	mu          sync.Mutex
	relation    string
	release     chan struct{}
	reaskPrompt string
	searched    bool
	steered     bool
}

func (p *reaskProvider) Generate(ctx context.Context, req llm.GenerateRequest) (*llm.GenerateResponse, error) {
	body := requestText(req)
	last := ""
	// 回复风格提示可能追加在工具结果之后，按最近的业务消息识别测试阶段。
	for i := len(req.Messages) - 1; i >= 0; i-- {
		content := req.Messages[i].Content
		if strings.Contains(content, "【你处理这一轮期间，又有人直接找你") {
			// 接进来的追问随调查那一轮的下一步一起答，不算追问自己开的一轮。
			continue
		}
		if strings.Contains(content, "search 执行成功") || strings.Contains(content, "chat_history 执行成功") || strings.Contains(content, "<at>42</at> 在吗") || strings.Contains(content, "<at>42</at> 查一下") {
			last = content
			break
		}
	}
	finalize := func(text string) (*llm.GenerateResponse, error) {
		return &llm.GenerateResponse{ToolCalls: []llm.ToolCall{{ID: "final", Name: "send", Arguments: map[string]any{"content": text}}}}, nil
	}
	if strings.Contains(body, "【你处理这一轮期间，又有人直接找你") {
		p.mu.Lock()
		p.steered = true
		p.mu.Unlock()
	}
	switch {
	case strings.Contains(body, directReplyTopicPrompt):
		return &llm.GenerateResponse{Text: `{"relation":"` + p.relation + `","confidence":0.9}`}, nil
	case strings.Contains(body, "发送前审核器"):
		return &llm.GenerateResponse{Text: `{"send_confidence":0.99,"account_safe":true,"count_refusal":false}`}, nil
	case len(req.Tools) == 0:
		return &llm.GenerateResponse{Text: `{}`}, nil
	case strings.Contains(last, "<at>42</at> 在吗"):
		p.mu.Lock()
		p.reaskPrompt = body
		p.mu.Unlock()
		return finalize("还在查")
	case strings.Contains(last, "search 执行成功") || strings.Contains(last, "chat_history 执行成功"):
		p.mu.Lock()
		p.searched = true
		p.mu.Unlock()
		select {
		case <-p.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		return finalize("调查结果：确有其事")
	case strings.Contains(last, "<at>42</at> 查一下"):
		return &llm.GenerateResponse{ToolCalls: []llm.ToolCall{{ID: "t1", Name: "search", Arguments: map[string]any{"action": "chat", "operation": "recent"}}}}, nil
	}
	p.t.Errorf("unexpected research request: last=%q", last)
	return finalize("意外的请求")
}

func runReask(t *testing.T, relation string) (*reaskProvider, []string) {
	t.Helper()
	return runReaskFrom(t, relation, "10001")
}

func runReaskFrom(t *testing.T, relation, reaskUser string) (*reaskProvider, []string) {
	t.Helper()
	disabled := false
	provider := &reaskProvider{t: t, relation: relation, release: make(chan struct{})}
	channel := &recordingChannel{}
	runtime := NewRuntime(BotConfig{BotAccount: "42", AgentEnabled: true, BotReplyLoopDetectionEnabled: &disabled}.WithDefaults(),
		channel, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) { return provider, nil })
	done := make(chan struct{})
	go func() {
		defer close(done)
		root := directedGroupMessage("20001", "10001", "查一下某发布会是不是真的")
		root.Time = 1_800_000_000
		_ = runtime.HandleEvent(withOutboundTurn(context.Background(), "turn-1"), root)
	}()
	waitForCondition(t, 5*time.Second, func() bool {
		provider.mu.Lock()
		defer provider.mu.Unlock()
		return provider.searched
	})
	// 慢调查跑了一阵才追问，不算紧接着说，合不合并只看判断器。
	reask := directedGroupMessage("20002", reaskUser, "在吗")
	reask.Time = 1_800_000_000 + int64(senderQuickFollowUpWindow/time.Second) + 30
	_ = runtime.HandleEvent(withOutboundTurn(context.Background(), "turn-2"), reask)
	if sent := channel.sentSnapshot(); reaskUser == "10001" && len(sent) != 0 {
		t.Fatalf("reask sent its own reply while the first turn was running: %+v", sent)
	}
	close(provider.release)
	<-done
	texts := func() []string {
		out := []string{}
		for _, message := range channel.sentSnapshot() {
			out = append(out, message.Text)
		}
		return out
	}
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(strings.Join(texts(), "\n"), "调查结果") || (reaskUser != "10001" && len(texts()) < 2) {
		if time.Now().After(deadline) {
			t.Fatalf("调查结果没发出来: %q", texts())
		}
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(200 * time.Millisecond)
	return provider, texts()
}

// 重复追问合并后只等待最终结果，不再额外发送固定进度。
func TestReaskMergedIntoLongReplyStaysSilent(t *testing.T) {
	_, texts := runReask(t, "repeat")
	if len(texts) != 1 || texts[0] != "调查结果：确有其事" {
		t.Fatalf("sent = %q", texts)
	}
}

// 同一个人在前一轮还在跑时追问别的事，追问接进那一轮的下一步，一起回一次，
// 不另起一轮、不各发一遍。
func TestIndependentReaskSteersIntoRunningTurn(t *testing.T) {
	provider, texts := runReask(t, "independent")
	if strings.Join(texts, "|") != "调查结果：确有其事" {
		t.Fatalf("sent = %q", texts)
	}
	provider.mu.Lock()
	steered, reaskPrompt := provider.steered, provider.reaskPrompt
	provider.mu.Unlock()
	if !steered || reaskPrompt != "" {
		t.Fatalf("reask should be steered into the running turn, steered=%v separatePrompt=%v", steered, reaskPrompt != "")
	}
}

// 不同发言人的请求各自答复，完成顺序不限。
func TestOtherSenderGetsIndependentReply(t *testing.T) {
	provider, texts := runReaskFrom(t, "independent", "10002")
	if len(texts) != 2 || !slices.Contains(texts, "调查结果：确有其事") || !slices.Contains(texts, "还在查") {
		t.Fatalf("sent = %q", texts)
	}
	provider.mu.Lock()
	defer provider.mu.Unlock()
	if provider.steered || provider.reaskPrompt == "" {
		t.Fatal("other sender's mention did not get its own turn")
	}
}
