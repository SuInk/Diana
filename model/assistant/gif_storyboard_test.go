// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"bytes"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"strings"
	"testing"
	"time"
)

// syntheticGIF 生成 frames 帧的动图：第一帧整幅纯色，之后每帧只画左上角一小块（GIF 常见的增量帧）。
func syntheticGIF(t *testing.T, frames int) []byte {
	t.Helper()
	palette := color.Palette{color.White, color.Black, color.RGBA{R: 255, A: 255}, color.RGBA{G: 255, A: 255}, color.RGBA{B: 255, A: 255}}
	animation := &gif.GIF{Config: image.Config{Width: 60, Height: 40, ColorModel: palette}}
	for index := 0; index < frames; index++ {
		bounds := image.Rect(0, 0, 60, 40)
		if index > 0 {
			bounds = image.Rect(0, 0, 10, 10)
		}
		frame := image.NewPaletted(bounds, palette)
		for i := range frame.Pix {
			frame.Pix[i] = uint8(2 + index%3)
		}
		animation.Image = append(animation.Image, frame)
		animation.Delay = append(animation.Delay, 5)
		animation.Disposal = append(animation.Disposal, gif.DisposalNone)
	}
	var out bytes.Buffer
	if err := gif.EncodeAll(&out, animation); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

// 动图最多抽 16 帧拼成分镜，首末帧都在；增量帧叠在前一帧上，不是一小片碎图。
func TestGIFStoryboardSamplesFramesInOrder(t *testing.T) {
	if got := gifStoryboardFrameIndexes(40); len(got) != 16 || got[0] != 0 || got[15] != 39 {
		t.Fatalf("indexes = %v", got)
	}
	if got := gifStoryboardFrameIndexes(3); len(got) != 3 {
		t.Fatalf("indexes = %v", got)
	}
	body := syntheticGIF(t, 12)
	board, frames, ok := gifStoryboard(body)
	if !ok || frames != 12 {
		t.Fatalf("ok=%v frames=%d", ok, frames)
	}
	decoded, err := jpeg.Decode(bytes.NewReader(board))
	if err != nil {
		t.Fatal(err)
	}
	const gap = gifStoryboardGap
	columns := 4
	if bounds := decoded.Bounds(); bounds.Dx() != columns*gifStoryboardCellSide+(columns+1)*gap {
		t.Fatalf("storyboard size = %v", bounds)
	}
	cellWidth, cellHeight := gifStoryboardCellSide, gifStoryboardCellSide*40/60
	header := gap + 13*2 + 4*2
	// 第二格是第 2 次抽到的帧：右下角仍是第一帧铺满的红色，说明增量帧叠在了完整画面上。
	r, g, b, _ := decoded.At(gap+cellWidth+gap+cellWidth-5, header+gap+cellHeight-5).RGBA()
	if r>>8 < 200 || g>>8 > 60 || b>>8 > 60 {
		t.Fatalf("second cell corner = %d,%d,%d, want the red base frame", r>>8, g>>8, b>>8)
	}
	// 顶上一行是白字说明，网格上方那条深色底里要有亮的笔画。
	bright := 0
	for y := gap; y < header; y++ {
		for x := gap; x < gap+400; x++ {
			if r, _, _, _ := decoded.At(x, y).RGBA(); r>>8 > 200 {
				bright++
			}
		}
	}
	if bright < 200 {
		t.Fatalf("caption strokes = %d bright pixels, want a visible caption", bright)
	}
}

// 说明写清是动图、抽了几帧、总帧数和时长：九宫格静图被说成动图、动图被说成九宫格，
// 都是模型分不清这两者造成的。
func TestGIFStoryboardCaption(t *testing.T) {
	if got := gifStoryboardCaption(16, 38, 2280*time.Millisecond); got != "GIF ANIMATION  16/38 FRAMES  2.3S  IN ORDER" {
		t.Fatalf("caption = %q", got)
	}
	if got := gifStoryboardCaption(3, 3, 0); got != "GIF ANIMATION  3/3 FRAMES  IN ORDER" {
		t.Fatalf("caption without delay = %q", got)
	}
	animation := &gif.GIF{Delay: []int{5, 5, 10}}
	if got := gifDuration(animation); got != 200*time.Millisecond {
		t.Fatalf("duration = %v", got)
	}
	if gifCaptionScale(strings.Repeat("X", 40), 2000) != 2 || gifCaptionScale(strings.Repeat("X", 40), 300) != 1 {
		t.Fatal("caption scale should shrink only when the canvas is too narrow")
	}
}

// 单帧 GIF 和普通图片不走分镜；送给模型的动图只剩一张 JPEG。
func TestAnimatedGIFPartsOnlyForAnimations(t *testing.T) {
	if _, ok := animatedGIFParts(syntheticGIF(t, 1)); ok {
		t.Fatal("single-frame gif was turned into a storyboard")
	}
	var pngBody bytes.Buffer
	_ = png.Encode(&pngBody, image.NewRGBA(image.Rect(0, 0, 4, 4)))
	if _, ok := animatedGIFParts(pngBody.Bytes()); ok {
		t.Fatal("png was treated as gif")
	}
	parts, err := normalizeLLMImageParts(syntheticGIF(t, 5), "image/gif")
	if err != nil || len(parts) != 1 || !strings.HasPrefix(parts[0], "data:image/jpeg;base64,") {
		t.Fatalf("parts=%d err=%v prefix=%q", len(parts), err, parts[0][:min(30, len(parts[0]))])
	}
}
