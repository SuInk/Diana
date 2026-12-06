package assistant

import (
	"context"
	"fmt"
	"strings"
)

type dianaTelegramImagesTool struct {
	runtime *Runtime
	event   MessageEvent
}

func (t *dianaTelegramImagesTool) Name() string { return "telegram_images" }
func (t *dianaTelegramImagesTool) Description() string {
	return "按历史消息 ID（当前会话，或 scope=all 检索到的其他群/私聊消息）复用 Telegram 原图 file_id 直接发送，1 条为单图、2～10 条为相册，每条取第一张照片。要判断图片内容先用 history_media 看图。"
}

func (t *dianaTelegramImagesTool) InputSchema() map[string]any {
	return toolObjectSchema([]string{"message_ids"}, map[string]any{"message_ids": toolStringArrayParam("含照片的 1～10 个消息 ID，按发送顺序")})
}

func attachmentInputStrings(value any) []string {
	var result []string
	switch values := value.(type) {
	case []string:
		result = append(result, values...)
	case []any:
		for _, item := range values {
			text, ok := item.(string)
			if !ok {
				return nil
			}
			result = append(result, text)
		}
	}
	return result
}
func (t *dianaTelegramImagesTool) Run(ctx context.Context, input map[string]any) (string, error) {
	if t.event.Platform != PlatformTelegram {
		return "", fmt.Errorf("此工具仅支持 Telegram")
	}
	ids := attachmentInputStrings(input["message_ids"])
	if len(ids) < 1 || len(ids) > 10 {
		return "", fmt.Errorf("需要 1 至 10 个消息 ID")
	}
	images := make([]string, 0, len(ids))
	for _, id := range ids {
		source, found := t.runtime.findSemanticReferenceEvent(ctx, t.event, strings.TrimSpace(id))
		if quote := t.event.Quoted; quote != nil && quote.MessageID == strings.TrimSpace(id) && (quote.GroupID == "" || quote.GroupID == t.event.GroupID) {
			source = t.event
			source.Segments = quote.Segments
			found = true
		}
		if strings.TrimSpace(id) == t.event.MessageID {
			source = t.event
			found = true
		}
		if !found {
			source, found = t.runtime.findMessageOutsideSession(ctx, t.event, strings.TrimSpace(id))
		}
		if !found {
			return "", fmt.Errorf("当前会话和你能读的其他群、私聊里都找不到图片消息 %s", id)
		}
		fileID := ""
		for _, segment := range source.Segments {
			if segment.Type == "image" && segment.Data["sub_type"] != "telegram_sticker" {
				fileID = strings.TrimSpace(segment.Data["file_id"])
				if fileID != "" {
					break
				}
			}
		}
		if fileID == "" {
			return "", fmt.Errorf("消息 %s 没有可复用的 Telegram 照片 file_id", id)
		}
		images = append(images, fileID)
	}
	if err := t.runtime.sendOutgoing(ctx, t.event, OutgoingMessage{ImageURLs: images, ImageAlbum: len(images) > 1}); err != nil {
		return "", err
	}
	return `{"status":"sent","message":"已复用 Telegram 图片发送到当前会话。"}`, nil
}
