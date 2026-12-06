// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SuInk/diana/model/agent"
	"github.com/SuInk/diana/model/llm"
)

// 扫码、验证码、人机验证三种 reason 各走各路；分错的后果是答案递错地方。
func TestConversationalHandoffPatterns(t *testing.T) {
	for _, tc := range []struct {
		reason  string
		qr      bool
		code    bool
		captcha bool
	}{
		{"扫码登录小红书", true, false, false},
		{"扫二维码确认", true, false, false},
		{"输入短信验证码", false, true, true},
		{"填邮箱收到的验证码", false, true, true},
		{"过人机验证", false, false, true},
		{"拖动滑块验证", false, false, true},
		{"登录账号", false, false, false},
		{"确认付款", false, false, false},
	} {
		if got := qrishBrowserHandoff(tc.reason); got != tc.qr {
			t.Fatalf("%q qrish=%v，要 %v", tc.reason, got, tc.qr)
		}
		if got := codeishBrowserHandoff(tc.reason); got != tc.code {
			t.Fatalf("%q codeish=%v，要 %v", tc.reason, got, tc.code)
		}
		if got := captchaishBrowserHandoff(tc.reason); got != tc.captcha {
			t.Fatalf("%q captchaish=%v，要 %v", tc.reason, got, tc.captcha)
		}
	}
}

// 挂起的验证码请求：本人的下一条带数字的回复直接当答案，唤醒挂着的那轮接着做；
// 没数字的闲聊不吃，过期的也不吃。
func TestConsumeBrowserAnswer(t *testing.T) {
	var mu sync.Mutex
	var prompts []string
	answered := make(chan struct{}, 1)
	// 唤醒在后台 goroutine 里跑，生成完还要调 browserHandoffSend 发出去：等它发完再结束，
	// 不然 Cleanup 还原全局钩子时会和那次读取撞上（-race 报数据竞争）。
	sent := make(chan struct{}, 1)
	previousReply, previousSend := browserHandoffReply, browserHandoffSend
	t.Cleanup(func() { browserHandoffReply, browserHandoffSend = previousReply, previousSend })
	browserHandoffSend = func(_ *Runtime, _ context.Context, _ MessageEvent, text string) error {
		select {
		case sent <- struct{}{}:
		default:
		}
		return nil
	}
	browserHandoffReply = func(_ *Runtime, _ context.Context, _ BotConfig, _ MessageEvent, _ RelationshipPolicy, messages []llm.Message, _ ...agent.Tool) (string, error) {
		mu.Lock()
		defer mu.Unlock()
		prompts = append(prompts, messages[len(messages)-1].Content)
		select {
		case answered <- struct{}{}:
		default:
		}
		return "登上了", nil
	}

	runtime := newHandoffTestRuntime(t, &handoffBrowser{})
	owner := MessageEvent{Kind: EventKindPrivate, ProfileID: "bot", UserID: "owner"}
	runtime.notePendingBrowserAsk(pendingBrowserAskKey(owner), &pendingBrowserAsk{
		kind: "code",
		job: browserHandoffJob{
			event:    owner,
			reason:   "输入短信验证码",
			task:     "把验证码填进登录页，登上之后把收藏导出来",
			original: "帮我登录小红书",
			wait:     15 * time.Minute,
		},
		expiresAt: time.Now().Add(15 * time.Minute),
	})

	if runtime.consumeBrowserAnswer(owner, "在忙，等下") {
		t.Fatal("不带数字的闲聊不该被当答案吃掉")
	}
	if !runtime.consumeBrowserAnswer(owner, "验证码 482913") {
		t.Fatal("带验证码的回复该被当答案吃掉")
	}
	select {
	case <-answered:
	case <-time.After(5 * time.Second):
		t.Fatal("消费了答案但没唤醒续跑")
	}
	select {
	case <-sent:
	case <-time.After(5 * time.Second):
		t.Fatal("唤醒续跑生成了结果但没发出去")
	}
	mu.Lock()
	if len(prompts) != 1 || !strings.Contains(prompts[0], "482913") || !strings.Contains(prompts[0], "收藏导出来") {
		mu.Unlock()
		t.Fatalf("唤醒语里缺验证码或待办：%v", prompts)
	}
	mu.Unlock()
	if runtime.consumeBrowserAnswer(owner, "验证码 111111") {
		t.Fatal("答案只能消费一次")
	}

	// 过期挂起不消费，顺手清掉。
	runtime.notePendingBrowserAsk(pendingBrowserAskKey(owner), &pendingBrowserAsk{
		kind: "code", job: browserHandoffJob{event: owner, reason: "输入验证码", task: "x", wait: time.Minute},
		expiresAt: time.Now().Add(-time.Minute),
	})
	if runtime.consumeBrowserAnswer(owner, "482913") {
		t.Fatal("过期的挂起不该再消费回复")
	}
}

// 扫码挂起不吃文字回复：扫没扫完由后台盯着页面说了算，人说「扫完了」照常当消息走。
func TestConsumeBrowserAnswerSkipsQRPending(t *testing.T) {
	runtime := newHandoffTestRuntime(t, &handoffBrowser{})
	owner := MessageEvent{Kind: EventKindPrivate, ProfileID: "bot", UserID: "owner"}
	runtime.notePendingBrowserAsk(pendingBrowserAskKey(owner), &pendingBrowserAsk{
		kind: "qr", job: browserHandoffJob{event: owner, reason: "扫码登录", task: "x", wait: 15 * time.Minute},
		expiresAt: time.Now().Add(15 * time.Minute),
	})
	if runtime.consumeBrowserAnswer(owner, "扫完了") {
		t.Fatal("扫码挂起不该消费文字回复")
	}
}
