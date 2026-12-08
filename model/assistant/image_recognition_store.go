// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"encoding/base64"
	"errors"
	"strings"
)

// 图片识别结果按图片内容哈希落库，同一张图在不同人、不同群、重启之后都只算一次。
// kind 区分用途，目前只有以图搜图在用。

// ImageRecognitionRecord 是一张图在某套识别配置下的结果。
type ImageRecognitionRecord struct {
	CacheKey      string `json:"cache_key"`
	ContentSHA256 string `json:"content_sha256"`
	Kind          string `json:"kind"`
	Backend       string `json:"backend"`
	Model         string `json:"model,omitempty"`
	Text          string `json:"text"`
	CreatedAt     int64  `json:"created_at"`
}

type ImageRecognitionStore interface {
	LoadImageRecognition(context.Context, string) (ImageRecognitionRecord, bool, error)
	SaveImageRecognition(context.Context, ImageRecognitionRecord) error
}

func (r *Runtime) imageRecognitionStore() ImageRecognitionStore {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	store, _ := r.messageStore.(ImageRecognitionStore)
	return store
}

// imageDataURLBytes 解出 base64 data URL 的原始图片字节。上下文里的图片在
// loadLLMImageURLs 之后都是 data URL；不是的直接报错。
func imageDataURLBytes(imageURL string) ([]byte, error) {
	prefix, encoded, ok := strings.Cut(strings.TrimSpace(imageURL), ",")
	lower := strings.ToLower(prefix)
	if !ok || !strings.HasPrefix(lower, "data:image/") || !strings.Contains(lower, ";base64") {
		return nil, errors.New("image is not a base64 data URL")
	}
	return base64.StdEncoding.DecodeString(encoded)
}
