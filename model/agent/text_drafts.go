// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package agent

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"maps"
	"strings"
	"sync"
)

// 每次 Runner.Run 独立持有最近几个不可变正文版本。只接受模型内联的文本，
// 不缓存工具读出的文件或其他外部数据。工具主动接入，不能借此改写任意调用。
type textDraftsKey struct{}

type textDrafts struct {
	mu       sync.Mutex
	versions []textDraft
}

type textDraft struct {
	id, content string
}

const maxTextDrafts = 4

// SaveTextDraft 在预览或交付成功后记下正文，返回供后续工具引用的编号。
// 超出内存预算仍可正常预览和直接交付。
func SaveTextDraft(ctx context.Context, input map[string]any) string {
	d, _ := ctx.Value(textDraftsKey{}).(*textDrafts)
	content := rawStringFromInput(input, "content")
	if d == nil || len(content) > MaxAllowedReadFileMaxBytes || strings.TrimSpace(content) == "" || stringFromInput(input, "path") != "" || input["paths"] != nil {
		return ""
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, v := range d.versions {
		if v.content == content {
			return v.id
		}
	}
	var key [8]byte
	rand.Read(key[:])
	id := hex.EncodeToString(key[:])
	if len(d.versions) == maxTextDrafts {
		copy(d.versions, d.versions[1:])
		d.versions = d.versions[:maxTextDrafts-1]
	}
	d.versions = append(d.versions, textDraft{id, content})
	return id
}

// TextDraftSchema 供接受内联正文的工具复用。只有支持内部预览的工具才提供编辑。
func TextDraftSchema(editable bool) map[string]any {
	props := map[string]any{"draft_id": toolStringParam("本轮工具返回的正文版本，替代 content，不与来源路径混用。其他参数仍须照填")}
	if editable {
		edits := textEditsSchema()
		edits["description"] = "只在 draft_id + preview=true 时局部替换，原文须唯一且不重叠，保留空白；预览返回新版本"
		props["edits"] = edits
	}
	return props
}

// ResolveTextDraft 只展开正文，保留调用方原始参数用于审计，之后仍须走消费工具
// 原有的格式、权限和大小检查。失败时不能退回旧版本继续发送。
func ResolveTextDraft(ctx context.Context, input map[string]any, allowEdits bool) (map[string]any, error) {
	id := stringFromInput(input, "draft_id")
	raw, editing := input["edits"]
	if id == "" {
		if editing || input["draft_id"] != nil {
			return nil, errors.New("请提供本轮工具返回的 draft_id")
		}
		return input, nil
	}
	if input["content"] != nil || input["path"] != nil || input["paths"] != nil {
		return nil, errors.New("draft_id 不能和 content、path 或 paths 同时使用")
	}
	if editing && !allowEdits {
		return nil, errors.New("修改草稿请先带 preview=true 预览，再用返回的 draft_id 交付")
	}
	content, err := loadTextDraft(ctx, id)
	if err != nil {
		return nil, err
	}
	if editing {
		edits, err := parseFileEdits(raw)
		if err != nil {
			return nil, err
		}
		content, err = applyTextEdits(content, "草稿", edits)
		if err != nil {
			return nil, err
		}
		if len(content) > MaxAllowedReadFileMaxBytes || strings.TrimSpace(content) == "" {
			return nil, errors.New("修改后草稿为空或超过 512 KiB，请改用 content")
		}
	}
	out := maps.Clone(input)
	delete(out, "draft_id")
	delete(out, "edits")
	out["content"] = content
	return out, nil
}

func loadTextDraft(ctx context.Context, id string) (string, error) {
	d, _ := ctx.Value(textDraftsKey{}).(*textDrafts)
	if d != nil {
		d.mu.Lock()
		defer d.mu.Unlock()
		for _, v := range d.versions {
			if v.id == id {
				return v.content, nil
			}
		}
	}
	return "", errors.New("draft_id 无效或已过期，请用 content 重新预览")
}
