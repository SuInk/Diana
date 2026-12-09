package assistant

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/SuInk/diana/model/llm"
)

func quotedPowerEvent(id, watts string) MessageEvent {
	event := directedGroupMessage(id, "user", "")
	event.Quoted = &QuotedMessage{MessageID: "quote-" + id, UserID: "author", SenderName: "TeaSU", RawMessage: "按" + watts + "W算吧"}
	return event
}

func TestReplyRequestDistinguishesUnavailableAndInferredQuotes(t *testing.T) {
	event := MessageEvent{Segments: []MessageSegment{{Type: "reply", Data: map[string]string{"id": "missing"}}}}
	q := requestContextForReply(event, "").Quoted
	if q["message_id"] != "missing" || q["content_available"] != false {
		t.Fatalf("unavailable quote lost: %v", q)
	}
	event.Quoted = &QuotedMessage{MessageID: "inferred", RawMessage: "参考背景", Semantic: true}
	q = requestContextForReply(event, "").Quoted
	if q["source"] != "semantic_reference" {
		t.Fatalf("inferred quote promoted: %v", q)
	}
	event.Quoted = &QuotedMessage{MessageID: "image", Segments: []MessageSegment{{Type: "image", Data: map[string]string{"file": "image"}}}}
	q = requestContextForReply(event, "").Quoted
	if q["images"] != 1 || q["text"] != "" {
		t.Fatalf("image context=%v", q)
	}
	if requestContextForReply(MessageEvent{}, "ordinary").Quoted != nil {
		t.Fatal("invented quote")
	}
}

type quotedCorrectionProvider struct {
	base *directReplyMergeProvider
	t    *testing.T
}

func (p *quotedCorrectionProvider) Generate(ctx context.Context, req llm.GenerateRequest) (*llm.GenerateResponse, error) {
	resp, err := p.base.Generate(ctx, req)
	if err == nil && resp != nil && !strings.Contains(resp.Text, "send_confidence") && len(p.base.requestsSnapshot()) == 2 {
		var found bool
		for _, m := range req.Messages {
			if strings.Contains(m.Content, sessionSteerPrompt) && strings.Contains(m.Content, "按80W算吧") {
				found = true
			}
		}
		if !found {
			p.t.Error("regenerated request lost quoted 80W correction")
		}
		return asSendReply(req, &llm.GenerateResponse{Text: "按80W计算，一小时耗电0.08度"}), nil
	}
	return resp, err
}

func TestQuotedCorrectionRegeneratesWithEffectiveRequest(t *testing.T) {
	base := &directReplyMergeProvider{firstStarted: make(chan struct{}), releaseFirst: make(chan struct{})}
	provider := &quotedCorrectionProvider{base: base, t: t}
	r := topicTestRuntime(provider)
	root := directedGroupMessage("root", "user", "45W工作一小时耗电多少")
	r.remember(root)
	done := make(chan error, 1)
	go func() {
		_, err := r.replyAndRecord(context.Background(), root, root.RawMessage, "replied")
		done <- err
	}()
	select {
	case <-base.firstStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("no first generation")
	}
	follow := quotedPowerEvent("correction", "80")
	r.noteDirectedInbound(follow)
	_, _, handled, outcome := r.prepareMessageEvent(context.Background(), follow)
	close(base.releaseFirst)
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("reply did not finish")
	}
	if handled || outcome != inboundOutcomeSteeredIntoTurn {
		t.Fatalf("correction not steered in: %s", outcome)
	}
	if sent := r.channel.(*recordingChannel).sentSnapshot(); len(sent) != 1 || sent[0].Text != "按80W计算，一小时耗电0.08度" {
		t.Fatalf("stale reply sent: %+v", sent)
	}
}
