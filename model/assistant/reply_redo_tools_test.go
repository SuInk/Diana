// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SuInk/diana/model/llm"
)

// rewriteImageProvider 第一次规划就调画图；看到画图已受理后，先让同一个人补一张图进来
// （触发整轮重写），再交出这一版回复。重写的那一版看得到上一版的画图结果，不再调用。
type rewriteImageProvider struct {
	mu         sync.Mutex
	supplement func()
	imageCalls int
	redoSeen   bool
}

func (p *rewriteImageProvider) Generate(_ context.Context, req llm.GenerateRequest) (*llm.GenerateResponse, error) {
	body := requestText(req)
	switch {
	case strings.Contains(body, "你是机器人回复的发送前审核器"):
		return &llm.GenerateResponse{Text: `{"send_confidence":0.99,"account_safe":true,"count_refusal":false}`}, nil
	case !requestOffersSend(req):
		return &llm.GenerateResponse{Text: `{}`}, nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	switch {
	case strings.Contains(body, redoNoteMarker):
		p.redoSeen = true
		return asSendReply(req, &llm.GenerateResponse{Text: "银发眼镜娘，图在画了，表情包也收到了"}), nil
	case p.redoSeen:
		// 整轮没发出去时，并进来的那条会被退回去单独再答一次，和这里要测的无关。
		return asSendReply(req, &llm.GenerateResponse{Text: "收到"}), nil
	case strings.Contains(body, `"queued":true`):
		p.supplement()
		return asSendReply(req, &llm.GenerateResponse{Text: "银发眼镜娘，图在画了"}), nil
	}
	p.imageCalls++
	return &llm.GenerateResponse{ToolCalls: []llm.ToolCall{{ID: "exec-1", Name: "tools_execute", Arguments: map[string]any{
		"name": dianaImageToolName, "input": map[string]any{"operation": "generate", "prompt": "银发眼镜娘智能伙伴"},
	}}}}, nil
}

// rejectingChannel 每次发送都失败。
type rejectingChannel struct{ *recordingChannel }

func (c rejectingChannel) Send(context.Context, OutgoingMessage) error {
	return errors.New("send rejected")
}

func (c rejectingChannel) SendWithResult(ctx context.Context, msg OutgoingMessage) (map[string]any, error) {
	return nil, c.Send(ctx, msg)
}

type rewriteImageTurn struct {
	runtime   *Runtime
	channel   *recordingChannel
	provider  *rewriteImageProvider
	root      MessageEvent
	generated *atomic.Int64
}

func newRewriteImageTurn(t *testing.T, reject bool) rewriteImageTurn {
	t.Helper()
	generated := &atomic.Int64{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/images/generations" {
			writeTestPNG(w)
			return
		}
		generated.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"b64_json":"YWdlbnQtaW1hZ2U="}]}`))
	}))
	t.Cleanup(server.Close)
	store := &stubLLMProfileStore{set: llm.NewProfileSet(llm.ProviderConfig{
		Provider: llm.ProviderOpenAICompatible, APIKey: "secret", BaseURL: server.URL + "/v1", Model: "gpt-test", ImageModel: "gpt-image-2",
	})}
	disabled := false
	provider := &rewriteImageProvider{}
	channel := &recordingChannel{}
	var outbound Channel = channel
	if reject {
		outbound = rejectingChannel{channel}
	}
	runtime := NewRuntime(BotConfig{BotAccount: "42", AgentEnabled: true, BotReplyLoopDetectionEnabled: &disabled},
		outbound, NewPluginManager(), store, nil, nil, func() (LLMProvider, error) { return provider, nil })
	runtime.SetMediaStore(mediaStore(t))
	runtime.SetLocalMediaSharer(&recordingLocalMediaSharer{url: server.URL + "/media"})
	root := directedGroupMessage("root", "user-1", "为你自己创建一个智能伙伴形象")
	root.Time = time.Now().Unix()
	provider.supplement = func() {
		follow := stickerEvent("follow", "user-1", root.Time)
		follow.Segments[0].Data["url"] = server.URL + "/sticker"
		if _, merged := runtime.mergeIntoActiveDirectReply(context.Background(), follow, follow.RawMessage); !merged {
			t.Error("the follow-up image did not join the running reply")
		}
	}
	runtime.remember(root)
	return rewriteImageTurn{runtime: runtime, channel: channel, provider: provider, root: root, generated: generated}
}

// 12-24：画图任务受理后，对方在回复发出前又补了一张图，整轮重写。旧的一版把排着队的
// 画图任务取消了，结果却照样带给下一版，下一版只说「图在画了」，图永远不来。
func TestReplyRewriteKeepsQueuedImageTask(t *testing.T) {
	turn := newRewriteImageTurn(t, false)
	if _, err := turn.runtime.replyAndRecord(withOutboundTurn(context.Background(), "root-turn"), turn.root, turn.root.RawMessage, "replied"); err != nil {
		t.Fatal(err)
	}
	if !turn.provider.redoSeen || turn.provider.imageCalls != 1 {
		t.Fatalf("redoSeen=%v imageCalls=%d, want one rewrite that reuses the queued image", turn.provider.redoSeen, turn.provider.imageCalls)
	}
	waitForCondition(t, 5*time.Second, func() bool { return turn.runtime.activeSubagentTaskCount() == 0 })
	if got := turn.generated.Load(); got != 1 {
		t.Fatalf("image requests = %d, want the queued image drawn exactly once", got)
	}
	sent := turn.channel.sentSnapshot()
	if len(sent) < 2 || !strings.Contains(sent[0].Text, "表情包也收到了") {
		t.Fatalf("the rewritten reply must come first: %#v", sent)
	}
	images := 0
	for _, message := range sent {
		images += len(message.ImageURLs)
		if strings.Contains(message.Text, "开始生成图片") {
			t.Fatalf("model already announced the image: %#v", sent)
		}
	}
	if images != 1 {
		t.Fatalf("delivered images = %d: %#v", images, sent)
	}
}

// 重写之后还是没发出去，这一轮就没有回复，排着队的任务跟着作废，不留在预约表里。
func TestReplyRewriteCancelsQueuedImageWhenNothingIsSent(t *testing.T) {
	turn := newRewriteImageTurn(t, true)
	if _, err := turn.runtime.replyAndRecord(withOutboundTurn(context.Background(), "root-turn"), turn.root, turn.root.RawMessage, "replied"); err == nil {
		t.Fatal("undelivered reply reported success")
	}
	if !turn.provider.redoSeen {
		t.Fatal("the reply was not rewritten")
	}
	if active := turn.runtime.activeSubagentTaskCount(); active != 0 {
		t.Fatalf("active tasks = %d after an undelivered reply", active)
	}
	if got := turn.generated.Load(); got != 0 {
		t.Fatalf("image requests = %d for a reply nobody saw", got)
	}
}
