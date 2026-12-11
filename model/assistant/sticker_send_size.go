// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"bytes"
	"fmt"
	"image"
	"image/draw"
	"image/jpeg"
	"image/png"
	"log"
	"os"
	"path/filepath"
	"strings"

	golangdraw "golang.org/x/image/draw"
)

const (
	// stickerSendDefaultLongEdge 是官方机器人发表情包默认的最大长边，插件设置里可改。
	// QQ 把普通图片显示成一个固定大小的方框（实测 499～723 一样大，724 起撑满气泡），
	// 对表情包来说都太大；实发对比下来缩到 160 看着才像表情。
	stickerSendDefaultLongEdge = 160
	stickerSendDirName         = "sticker-send"
)

// stickerSendPath 返回 QQ 官方机器人上实际要发的那张文件：长边不超过 longEdge 的原样发，超了就
// 等比缩到长边 longEdge，缩好的按原图哈希缓存在历史媒体目录下，下次直接复用。
//
// 只有官方机器人需要：它发不了 QQ 表情，表情包只能当普通图片发，大图就撑满气泡。
// 个人号（OneBot）按表情形式发（sub_type=1），QQ 本来就按小表情显示，不用缩。
//
// 只缩不放：小图 QQ 会自己撑到最小显示尺寸，这边补不出像素。动图（GIF、APNG）不缩：
// 标准库只解第一帧，缩了就成了静图；读不出尺寸、解不了码或写不了缓存的也原样发，不能因为想
// 压一下让表情包发不出去。PNG 保持 PNG 和透明通道，JPEG 按高质量重编码，其他能
// 解码的格式（如 WebP）编成 PNG。
func stickerSendPath(path, hash string, longEdge int) string {
	body, err := os.ReadFile(path)
	if err != nil {
		return path
	}
	config, format, err := image.DecodeConfig(bytes.NewReader(body))
	if err != nil || format == "gif" || isAnimatedPNG(format, body) ||
		longEdge <= 0 || max(config.Width, config.Height) <= longEdge ||
		int64(config.Width)*int64(config.Height) > maxLLMImagePixels {
		return path
	}
	dir, err := historyMediaDir()
	if err != nil {
		return path
	}
	hash = strings.ToLower(strings.TrimSpace(hash))
	if !validSHA256(hash) {
		hash = imageBytesSHA256(body)
	}
	ext := ".png"
	if format == "jpeg" {
		ext = ".jpg"
	}
	target := filepath.Join(dir, stickerSendDirName, fmt.Sprintf("%s-%d%s", hash, longEdge, ext))
	if info, err := os.Stat(target); err == nil && info.Mode().IsRegular() && info.Size() > 0 {
		touchMediaFile(target)
		return target
	}
	resized, err := resizeStickerForSend(body, format, longEdge)
	if err != nil {
		log.Printf("diana sticker resize skipped: %v", err)
		return path
	}
	if err := writeAtomicMediaFile(target, resized); err != nil {
		log.Printf("diana sticker resize cache failed: %v", err)
		return path
	}
	return target
}

func resizeStickerForSend(body []byte, format string, longEdge int) ([]byte, error) {
	decoded, _, err := image.Decode(bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("decode sticker: %w", err)
	}
	bounds := decoded.Bounds()
	width, height := stickerSendSize(bounds.Dx(), bounds.Dy(), longEdge)
	// NRGBA 保留透明通道，CatmullRom 缩小时边缘最干净。
	canvas := image.NewNRGBA(image.Rect(0, 0, width, height))
	golangdraw.CatmullRom.Scale(canvas, canvas.Bounds(), decoded, bounds, draw.Src, nil)
	var out bytes.Buffer
	if format == "jpeg" {
		err = jpeg.Encode(&out, canvas, &jpeg.Options{Quality: 92})
	} else {
		err = png.Encode(&out, canvas)
	}
	if err != nil {
		return nil, fmt.Errorf("encode sticker: %w", err)
	}
	return out.Bytes(), nil
}

// isAnimatedPNG 认 APNG：动画控制块 acTL 必须出现在第一个 IDAT 之前。
func isAnimatedPNG(format string, body []byte) bool {
	if format != "png" {
		return false
	}
	head := body
	if end := bytes.Index(body, []byte("IDAT")); end >= 0 {
		head = body[:end]
	}
	return bytes.Contains(head, []byte("acTL"))
}

// stickerSendSize 把长边压到 limit，短边按比例跟着走，至少留 1 像素。
func stickerSendSize(width, height, limit int) (int, int) {
	long := max(width, height)
	if long <= limit {
		return width, height
	}
	scale := func(side int) int {
		return max(1, (side*limit+long/2)/long)
	}
	return scale(width), scale(height)
}

// restoreStickerOriginalFiles 把发出去的缩小版换回原图再进聊天记录：cached_file 指向原图，
// 记录里的哈希就还是原图的，按哈希缓存的识图描述能直接复用，不会把缩小版当成一张新图
// 再识一遍。originals 按发出去的地址索引原图。
func restoreStickerOriginalFiles(segments []MessageSegment, originals map[string]string) []MessageSegment {
	for index, segment := range segments {
		original := strings.TrimSpace(originals[segment.Data["file"]])
		if segment.Type != "image" || original == "" {
			continue
		}
		data := cloneSegmentData(segment.Data)
		data["cached_file"] = original
		segments[index].Data = data
	}
	return segments
}
