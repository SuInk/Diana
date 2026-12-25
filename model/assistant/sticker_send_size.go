// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"bytes"
	"fmt"
	"image"
	"image/draw"
	"image/png"
	"log"
	"math"
	"os"
	"path/filepath"
	"strings"

	"github.com/SuInk/diana/internal/upright"
	golangdraw "golang.org/x/image/draw"
)

const (
	// QQ 官方机器人默认将静态表情包等比缩到这个长边上限，只缩不放。
	stickerSendDefaultLongEdge = 150
	stickerSendDirName         = "sticker-send"
)

// stickerSendPath 返回 QQ 官方机器人上实际要发的那张文件：长边不超过 longEdge 的原样发，超了就
// 等比缩到长边 longEdge，缩好的按原图哈希缓存在历史媒体目录下，下次直接复用。
//
// 只有官方机器人需要：它发不了 QQ 表情，表情包只能当普通图片发，大图就撑满气泡。
// 个人号（OneBot）按表情形式发（sub_type=1），QQ 本来就按小表情显示，不用缩。
//
// 只缩不放。动图、读不出尺寸、解不了码或写不了缓存的原样发。静态缩图统一用 PNG，
// 保留透明度，避免小字和细线因 JPEG 再次编码、色度降采样损失细节。
func stickerSendPath(path, hash string, longEdge int) string {
	if longEdge <= 0 {
		return path
	}
	body, err := os.ReadFile(path)
	if err != nil {
		return path
	}
	config, format, err := image.DecodeConfig(bytes.NewReader(body))
	if err != nil || format == "gif" || isAnimatedPNG(format, body) ||
		max(config.Width, config.Height) <= longEdge ||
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
	// 算法名参与缓存键，避免复用旧版缩图。
	target := filepath.Join(dir, stickerSendDirName, fmt.Sprintf("lanczos3-%s-%d.png", hash, longEdge))
	if info, err := os.Stat(target); err == nil && info.Mode().IsRegular() && info.Size() > 0 {
		touchMediaFile(target)
		return target
	}
	resized, err := resizeStickerForSend(body, longEdge)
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

func resizeStickerForSend(body []byte, longEdge int) ([]byte, error) {
	decoded, _, err := upright.Decode(body)
	if err != nil {
		return nil, fmt.Errorf("decode sticker: %w", err)
	}
	bounds := decoded.Bounds()
	width, height := stickerSendSize(bounds.Dx(), bounds.Dy(), longEdge)
	canvas := image.NewNRGBA(image.Rect(0, 0, width, height))
	stickerLanczos3.Scale(canvas, canvas.Bounds(), decoded, bounds, draw.Src, nil)
	var out bytes.Buffer
	if err := png.Encode(&out, canvas); err != nil {
		return nil, fmt.Errorf("encode sticker: %w", err)
	}
	return out.Bytes(), nil
}

// Lanczos3 的权重为 sinc(t) × sinc(t/3)。直接采样到目标尺寸，不再放大或锐化。
var stickerLanczos3 = &golangdraw.Kernel{
	Support: 3,
	At: func(t float64) float64 {
		if t == 0 {
			return 1
		}
		x := math.Pi * t
		return 3 * math.Sin(x) * math.Sin(x/3) / (x * x)
	},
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
