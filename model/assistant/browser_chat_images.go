// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"net/http"

	"github.com/SuInk/diana/model/agent"
)

// chatImageSource 让 browser_upload 取到本轮会话里的图片：取图规则和识图溯源一样，
// 只认得当前群或当前私聊里的消息。
type chatImageSource struct {
	runtime *Runtime
	event   MessageEvent
}

func (s chatImageSource) ChatImage(ctx context.Context, messageID string, index int) (agent.ChatImage, error) {
	data, resolvedID, err := resolveChatImageBytes(ctx, s.runtime, s.event, messageID, index)
	if err != nil {
		return agent.ChatImage{}, err
	}
	return agent.ChatImage{Data: data, MIME: http.DetectContentType(data), MessageID: resolvedID}, nil
}
