// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"os"
	"strings"

	"github.com/SuInk/diana/internal/upright"
	golangdraw "golang.org/x/image/draw"
)

const (
	stickerVisualPickLimit    = 4
	stickerPreviewMaxSide     = 384
	stickerPreviewGIFMaxSide  = 680
	stickerPreviewJPEGQuality = 80
)

// stickerPreviewDataURLs 生成给显式搜索工具看的紧凑预览：多帧 GIF 走既有的带序号分镜图；
// 静态图统一铺在白底上（透明底深色字直接给模型常会糊在暗底里看不清），长边压到 384px 以内。
func stickerPreviewDataURLs(path string) ([]string, error) {
	path = strings.TrimSpace(strings.TrimPrefix(path, "file://"))
	if path == "" {
		return nil, fmt.Errorf("sticker path is empty")
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if info.IsDir() || info.Size() <= 0 || info.Size() > maxLLMImageSourceBytes {
		return nil, fmt.Errorf("invalid sticker file")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	contentType := imageContentType("", data)
	if !strings.HasPrefix(contentType, "image/") {
		return nil, fmt.Errorf("sticker content is not an image: %s", contentType)
	}
	if storyboard, _, ok := gifStoryboard(data); ok {
		return downscaleStickerJPEG(storyboard, stickerPreviewGIFMaxSide)
	}
	decoded, _, err := upright.Decode(data)
	if err != nil {
		return localImageAsDataURLs(path)
	}
	bounds := decoded.Bounds()
	width, height := bounds.Dx(), bounds.Dy()
	if width <= 0 || height <= 0 {
		return nil, errLLMImageDimensions
	}
	targetW, targetH := width, height
	if max(width, height) > stickerPreviewMaxSide {
		if width >= height {
			targetW = stickerPreviewMaxSide
			targetH = max(1, height*stickerPreviewMaxSide/width)
		} else {
			targetH = stickerPreviewMaxSide
			targetW = max(1, width*stickerPreviewMaxSide/height)
		}
	}
	canvas := image.NewRGBA(image.Rect(0, 0, targetW, targetH))
	draw.Draw(canvas, canvas.Bounds(), image.NewUniform(color.White), image.Point{}, draw.Src)
	if targetW == width && targetH == height {
		draw.Draw(canvas, canvas.Bounds(), decoded, bounds.Min, draw.Over)
	} else {
		golangdraw.ApproxBiLinear.Scale(canvas, canvas.Bounds(), decoded, bounds, draw.Over, nil)
	}
	var encoded bytes.Buffer
	if err := jpeg.Encode(&encoded, canvas, &jpeg.Options{Quality: stickerPreviewJPEGQuality}); err != nil {
		return localImageAsDataURLs(path)
	}
	return []string{imageBytesAsDataURL(encoded.Bytes(), "image/jpeg")}, nil
}

func downscaleStickerJPEG(rawJPEG []byte, maxSide int) ([]string, error) {
	decoded, _, err := image.Decode(bytes.NewReader(rawJPEG))
	if err != nil {
		return []string{imageBytesAsDataURL(rawJPEG, "image/jpeg")}, nil
	}
	bounds := decoded.Bounds()
	width, height := bounds.Dx(), bounds.Dy()
	if width <= 0 || height <= 0 || max(width, height) <= maxSide {
		return []string{imageBytesAsDataURL(rawJPEG, "image/jpeg")}, nil
	}
	targetW, targetH := maxSide, max(1, height*maxSide/width)
	if height > width {
		targetH = maxSide
		targetW = max(1, width*maxSide/height)
	}
	canvas := image.NewRGBA(image.Rect(0, 0, targetW, targetH))
	golangdraw.ApproxBiLinear.Scale(canvas, canvas.Bounds(), decoded, bounds, draw.Src, nil)
	var encoded bytes.Buffer
	if err := jpeg.Encode(&encoded, canvas, &jpeg.Options{Quality: stickerPreviewJPEGQuality}); err != nil {
		return []string{imageBytesAsDataURL(rawJPEG, "image/jpeg")}, nil
	}
	return []string{imageBytesAsDataURL(encoded.Bytes(), "image/jpeg")}, nil
}
