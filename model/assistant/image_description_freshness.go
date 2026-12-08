// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"bytes"
	"context"
	"encoding/base64"
	"io"
	"os"
	"strings"
)

// GIFStoryboardSince 是动图改按多帧分镜识图的那次提交时间（2026-09-28，1ec1a613）。
// 早于它写下的 GIF 描述只看了第一帧。
const GIFStoryboardSince int64 = 1790526756

// 图片描述按内容哈希缓存，同一张图只识别一次。动图改成多帧分镜之前写的那批 GIF 描述
// 只看了第一帧，存储层的一次性修复只改得到当时已经进了表情包库的图：修复跑过之后才
// 再次出现的旧动图，照旧拿第一帧的描述进聊天（线上一张 20 帧的动图至今还是「一张方形
// 二次元人物表情图」）。所以读缓存时再判一次：分镜之前写的、内容是 GIF 的描述当作没有，
// 交给后台描述队列按分镜重新识别，覆盖写回后就不再命中这条规则。静态图的旧描述照常用。
func loadImageDescription(ctx context.Context, store ImageDescriptionStore, hash string, isGIF func() bool) (ImageDescriptionRecord, bool, error) {
	record, found, err := store.GetImageDescription(ctx, hash)
	if err != nil || !found {
		return record, found, err
	}
	if imageDescriptionPredatesStoryboard(record) && isGIF != nil && isGIF() {
		return ImageDescriptionRecord{}, false, nil
	}
	return record, true, nil
}

func imageDescriptionPredatesStoryboard(record ImageDescriptionRecord) bool {
	return record.UpdatedAt > 0 && record.UpdatedAt < GIFStoryboardSince
}

// imageSegmentIsGIF 按缓存时嗅出的类型判断，没记类型时看缓存文件的文件头。
func imageSegmentIsGIF(segment MessageSegment) bool {
	if mime := strings.ToLower(strings.TrimSpace(segment.Data["cached_mime"])); mime != "" {
		return mime == "image/gif"
	}
	for _, key := range []string{"cached_file", "path", "file_path", "filePath", "source_path", "sourcePath"} {
		if path := normalizedLocalImagePath(segment.Data[key]); path != "" {
			return imageSourceIsGIF(path)
		}
	}
	return false
}

// imageSourceIsGIF 看本地文件或 data URL 的文件头；远程地址不下载，按不是 GIF 处理。
func imageSourceIsGIF(source string) bool {
	source = strings.TrimSpace(source)
	if strings.HasPrefix(source, "data:") {
		_, encoded, ok := strings.Cut(source, ",")
		if !ok {
			return false
		}
		header, err := base64.StdEncoding.DecodeString(encoded[:min(len(encoded), 8)])
		return err == nil && imageBytesAreGIF(header)
	}
	path := normalizedLocalImagePath(source)
	if path == "" {
		return false
	}
	file, err := os.Open(path)
	if err != nil {
		return false
	}
	defer file.Close()
	header := make([]byte, 4)
	if _, err := io.ReadFull(file, header); err != nil {
		return false
	}
	return imageBytesAreGIF(header)
}

func imageBytesAreGIF(body []byte) bool {
	return bytes.HasPrefix(body, []byte("GIF8"))
}
