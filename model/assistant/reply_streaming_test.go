// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"testing"
	"time"
)

// Telegram 草稿只是临时预览，快模型一两秒就出完正文，节流要短到能多推几帧；
// QQ 的流式帧发出去就是正式消息，仍按较长的间隔推。
func TestReplyDraftThrottleDiffersByPlatform(t *testing.T) {
	sinceLast := (telegramDraftUpdateInterval + qqStreamUpdateInterval) / 2

	telegram := &deliveryDraftChannel{}
	draft := &replyDraft{channel: telegram}
	draft.ObserveTextDelta(context.Background(), "第一帧正文")
	draft.lastSent = time.Now().Add(-sinceLast)
	draft.ObserveTextDelta(context.Background(), "第一帧正文，第二帧")
	if len(telegram.messages) != 2 {
		t.Fatalf("telegram draft frames = %+v, want 2 after %s", telegram.messages, sinceLast)
	}

	qq := &deliveryDraftChannel{}
	stream := &replyDraft{channel: qq, qqStream: true, chunks: func(text string, _ replyControlIntent) []string {
		return []string{text}
	}}
	stream.ObserveTextDelta(context.Background(), "第一帧正文已经够长了")
	stream.lastSent = time.Now().Add(-sinceLast)
	stream.ObserveTextDelta(context.Background(), "第一帧正文已经够长了，第二帧")
	if len(qq.messages) != 1 {
		t.Fatalf("qq stream frames = %+v, want 1 within %s", qq.messages, qqStreamUpdateInterval)
	}
}

func TestDraftInternalMarkup(t *testing.T) {
	for _, block := range []string{"<tool_call>\n<tool_name>lookup</tool_name>\n<args>{}</args></tool_call>", "<span sticker>2vzn4</span>", "<tool_status>\n{\"recent\":[{}]}\n</tool_status>", "<interjections>补充</interjections>", "<image_descriptions>隐私</image_descriptions>"} {
		for i := range block + "!" {
			channel := &deliveryDraftChannel{}
			draft := &replyDraft{channel: channel}
			draft.ObserveTextDelta(context.Background(), "前面这句正常发出"+block[:i])
			for _, m := range channel.messages {
				if m.Text != "前面这句正常发出" {
					t.Fatalf("prefix %q exposed %q", block[:i], m.Text)
				}
			}
		}
		if got := stripChatGatewayExpressionsForPreview("前" + block + "后"); got != "前后" {
			t.Errorf("%q", got)
		}
	}
}
