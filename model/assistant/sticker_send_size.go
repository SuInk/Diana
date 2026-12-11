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
	// stickerSendMaxLongEdge 是 QQ 按原尺寸显示图片的最大长边：群友实测 723×723 照原样占位，
	// 724×724 就被当成大图按气泡宽度重新渲染，比原图还大一圈。
	stickerSendMaxLongEdge = 723
	// stickerSendTargetLongEdge 是超线后缩到的长边，离临界值留几个像素的余量。
	stickerSendTargetLongEdge = 720
	// stickerOriginalFileKey 记着发出去的缩小版对应的原图。聊天记录要指回原图：机器人
	// 自己发的表情包也按「哈希 + 缓存文件」进表情包库，缓存文件换成缩小版，下次发之前
	// 按原图哈希校验就对不上了。组装 OneBot 消息时去掉，不发给接入端。
	stickerOriginalFileKey = "diana_original_file"
	stickerSendDirName     = "sticker-send"
)

// stickerSendPath 返回 QQ（个人号和官方机器人）上实际要发的那张文件：长边不超过 723 的原样发，超了就
// 等比缩到长边 720，缩好的按原图哈希缓存在历史媒体目录下，下次直接复用。
//
// 只缩不放：小图 QQ 会自己撑到最小显示尺寸，这边补不出像素。动图（GIF、APNG）不缩：
// 标准库只解第一帧，缩了就成了静图；读不出尺寸、解不了码或写不了缓存的也原样发，不能因为想
// 压一下让表情包发不出去。PNG 保持 PNG 和透明通道，JPEG 按高质量重编码，其他能
// 解码的格式（如 WebP）编成 PNG。
func stickerSendPath(path, hash string) string {
	body, err := os.ReadFile(path)
	if err != nil {
		return path
	}
	config, format, err := image.DecodeConfig(bytes.NewReader(body))
	if err != nil || format == "gif" || isAnimatedPNG(format, body) ||
		max(config.Width, config.Height) <= stickerSendMaxLongEdge ||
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
	target := filepath.Join(dir, stickerSendDirName, fmt.Sprintf("%s-%d%s", hash, stickerSendTargetLongEdge, ext))
	if info, err := os.Stat(target); err == nil && info.Mode().IsRegular() && info.Size() > 0 {
		touchMediaFile(target)
		return target
	}
	resized, err := resizeStickerForSend(body, format)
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

func resizeStickerForSend(body []byte, format string) ([]byte, error) {
	decoded, _, err := image.Decode(bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("decode sticker: %w", err)
	}
	bounds := decoded.Bounds()
	width, height := stickerSendSize(bounds.Dx(), bounds.Dy())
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

// stickerSendSize 把长边压到 720，短边按比例跟着走，至少留 1 像素。
func stickerSendSize(width, height int) (int, int) {
	long := max(width, height)
	if long <= stickerSendMaxLongEdge {
		return width, height
	}
	scale := func(side int) int {
		return max(1, (side*stickerSendTargetLongEdge+long/2)/long)
	}
	return scale(width), scale(height)
}

// stickerSizedForQQ 判断表情包要不要按 QQ 的显示阈值缩：走桥的 OneBot（QQ 个人号）
// 和 QQ 官方机器人发出去都由 QQ 客户端渲染，同一条 723 的线。
func stickerSizedForQQ(platform string) bool {
	return IsOneBotPlatform(platform) || platform == PlatformQQOfficial
}

// restoreStickerOriginalFiles 把发出去的缩小版换回原图再进聊天记录：cached_file 指向原图，
// 原图哈希也就随之保住（见 cacheImageSegmentsDetailed 对已有 cached_file 的处理）。
// 原图记在消息段的 stickerOriginalFileKey 上（OneBot 表情包段），或按发出去的地址记在
// originals 里（按普通图片发的通道，如 QQ 官方机器人）。
func restoreStickerOriginalFiles(segments []MessageSegment, originals map[string]string) []MessageSegment {
	for index, segment := range segments {
		if segment.Type != "image" {
			continue
		}
		original := strings.TrimSpace(segment.Data[stickerOriginalFileKey])
		if original == "" {
			original = strings.TrimSpace(originals[segment.Data["file"]])
		}
		if original == "" {
			continue
		}
		data := cloneSegmentData(segment.Data)
		delete(data, stickerOriginalFileKey)
		data["cached_file"] = original
		segments[index].Data = data
	}
	return segments
}
