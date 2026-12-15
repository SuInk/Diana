// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

const dianaStickerFavoriteToolName = "sticker_favorite"

// StickerAssetFavoriter 把一张图收进 profileID 的收藏（和控制台导入同一个池子），顺带解除拉黑。
// 返回 false 表示本来就在收藏里。
type StickerAssetFavoriter interface {
	FavoriteStickerAsset(ctx context.Context, profileID string, favorite StickerFavorite) (bool, error)
}

// StickerFavorite 是要收藏的一张图：原图已经按内容寻址落进 StickerImportDir。
type StickerFavorite struct {
	Hash    string
	Path    string
	MIME    string
	Summary string
}

var errStickerFavoriteNoStore = errors.New("表情包库没有配置，无法收藏")

// stickerFavoriteResult 是一次「收藏引用里的图」的结果：Added 是新收进来的张数，
// Existing 是本来就在收藏里的，Unreadable 是读不到的图。
type stickerFavoriteResult struct {
	Added      int
	Existing   int
	Unreadable int
}

// favoriteQuotedStickers 把这条消息引用里的图收进这台机器人的收藏。原图另存一份到导入目录，
// 不随历史媒体的保留期清掉。/fav 和 sticker_favorite 工具都走这里，谁能调由调用方把关。
func (r *Runtime) favoriteQuotedStickers(ctx context.Context, event MessageEvent) (stickerFavoriteResult, error) {
	var result stickerFavoriteResult
	r.mu.RLock()
	store := r.messageStore
	r.mu.RUnlock()
	favoriter, ok := store.(StickerAssetFavoriter)
	if !ok {
		return result, errStickerFavoriteNoStore
	}
	if event.Quoted == nil || !hasImageSegment(event.Quoted.Segments) {
		return result, errStickerRemoveNoQuote
	}
	ctx, cancel := context.WithTimeout(ctx, stickerRemoveReadTimeout)
	defer cancel()
	dir, err := StickerImportDir()
	if err == nil {
		err = os.MkdirAll(dir, 0o755)
	}
	if err != nil {
		return result, fmt.Errorf("create sticker import dir: %w", err)
	}
	seen := map[string]bool{}
	for _, segment := range event.Quoted.Segments {
		if segment.Type != "image" {
			continue
		}
		body, _, err := ReadMessageImageSegment(ctx, segment)
		mime := http.DetectContentType(body)
		if err != nil || len(body) == 0 || !strings.HasPrefix(mime, "image/") {
			result.Unreadable++
			continue
		}
		hash := imageBytesSHA256(body)
		if seen[hash] {
			continue
		}
		seen[hash] = true
		path := filepath.Join(dir, hash+StickerImageExtension(mime, body))
		if err := WriteStickerImportFile(path, body); err != nil {
			return result, fmt.Errorf("save favorite sticker: %w", err)
		}
		summary, _ := StickerSegmentLabel(segment)
		added, err := favoriter.FavoriteStickerAsset(ctx, event.ProfileID, StickerFavorite{Hash: hash, Path: path, MIME: mime, Summary: summary})
		if err != nil {
			return result, fmt.Errorf("favorite sticker: %w", err)
		}
		if added {
			result.Added++
		} else {
			result.Existing++
		}
	}
	return result, nil
}

func (result stickerFavoriteResult) summary() string {
	switch {
	case result.Added == 0 && result.Existing == 0:
		return fmt.Sprintf("引用里的 %d 张图都读取失败，没收藏上，请稍后再试。", result.Unreadable)
	case result.Added == 0:
		return "这张已经在收藏里了。"
	default:
		return fmt.Sprintf("已收藏 %d 张表情包；开了「只发收藏的表情包」后只从收藏里挑。", result.Added)
	}
}

// runOwnerStickerFavorite 执行 /fav：回复那张表情包发这句，直接收藏，不过模型。
// 别的说法交给 Agent 的 sticker_favorite 工具去理解。
func runOwnerStickerFavorite(ctx context.Context, r *Runtime, event MessageEvent) string {
	result, err := r.favoriteQuotedStickers(ctx, event)
	switch {
	case errors.Is(err, errStickerFavoriteNoStore):
		return err.Error() + "。"
	case errors.Is(err, errStickerRemoveNoQuote):
		return "请回复要收藏的那张表情包，再发 /fav。"
	case err != nil:
		log.Printf("diana owner sticker favorite failed: %v", err)
		return "收藏表情包失败，请稍后重试或检查服务日志。"
	}
	return result.summary()
}

// dianaStickerFavoriteTool 让主人用任意说法收藏表情包，「收藏这张」「这个存一下」之类由模型理解后来调。
// 只给主人注册，Run 里再按事件核一次。
type dianaStickerFavoriteTool struct {
	runtime *Runtime
	event   MessageEvent
}

func (t *dianaStickerFavoriteTool) Name() string { return dianaStickerFavoriteToolName }

func (t *dianaStickerFavoriteTool) Description() string {
	return "主人要求收藏某张表情包时调用：把当前消息引用的那条消息里的图收进表情包收藏。" +
		"只在主人明确要求时用；没有引用图片时请主人回复那张表情包再说。"
}

func (t *dianaStickerFavoriteTool) InputSchema() map[string]any {
	return toolObjectSchema(nil, map[string]any{})
}

func (t *dianaStickerFavoriteTool) Run(ctx context.Context, _ map[string]any) (string, error) {
	if t == nil || t.runtime == nil {
		return "", fmt.Errorf("机器人运行时不可用")
	}
	if !t.runtime.effectiveConfigForEvent(t.event).IsManagerEvent(t.event) {
		return "", fmt.Errorf("只有本机主人或管理员可以收藏表情包")
	}
	result, err := t.runtime.favoriteQuotedStickers(ctx, t.event)
	switch {
	case errors.Is(err, errStickerRemoveNoQuote):
		return "", fmt.Errorf("当前消息没有引用带图的消息；请主人回复要收藏的那张表情包再说")
	case err != nil:
		return "", err
	}
	return result.summary(), nil
}
