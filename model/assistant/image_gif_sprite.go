// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/gif"
	"math"
	"sort"

	"github.com/SuInk/diana/model/llm"
)

// 只有 gpt-image-2.6 这类模型能直接出 GIF，其余图片模型（gpt-image-2、Gemini 等）一律
// 做不了动图，群友要动图时只能说「做不了」。上游出 GIF 的办法本身就是把所有帧拼在
// 一张精灵图里一起画（见 dianaImageSize），这里照做：让任意图片模型画一张 N 格分镜，
// 本地按格切开、统一调色板，拼成循环 GIF。
const (
	gifSpriteDefaultFrames  = 9
	gifSpriteDefaultDelayMS = 200
	// gifSpriteInsetPercent 是每格四边各裁掉的比例：模型常在格子之间画细线或留白边。
	gifSpriteInsetPercent = 3
	gifSpriteMaxColors    = 256
)

type gifSpriteLayout struct {
	cols, rows int
	size       string
}

func (l gifSpriteLayout) frames() int { return l.cols * l.rows }

// newGIFSpriteLayout 按帧数排格子：列数取 ⌈√n⌉，行数按需，帧数凑满整格。
// 列比行多时出横图，让每格尽量接近正方形。
func newGIFSpriteLayout(frames int) gifSpriteLayout {
	if frames <= 0 {
		frames = gifSpriteDefaultFrames
	}
	frames = min(max(frames, llm.ImageGIFMinFrames), llm.ImageGIFMaxFrames)
	cols := int(math.Ceil(math.Sqrt(float64(frames))))
	rows := (frames + cols - 1) / cols
	size := "1024x1024"
	if cols > rows {
		size = "1536x1024"
	}
	return gifSpriteLayout{cols: cols, rows: rows, size: size}
}

// gifSpritePrompt 把动图描述包成分镜精灵图的要求。
func gifSpritePrompt(prompt string, layout gifSpriteLayout) string {
	n := layout.frames()
	return fmt.Sprintf("画一张循环动画的分镜精灵图（sprite sheet）：整张画面均分成 %d 列 × %d 行、共 %d 个大小完全相同的格子，"+
		"按从左到右、从上到下的顺序依次是同一段动画的第 1 到第 %d 帧。每一格都是完整的一帧：同一个角色、同样的大小和位置、"+
		"同一个背景和镜头。动作要随帧明显推进：相邻两格之间一眼看得出姿势不同，整段动作在这 %d 帧里完整走一遍，"+
		"最后一帧能自然接回第一帧。格子紧挨着铺满整张图，"+
		"不要留白边、不要画分隔线或边框，不要写帧号或任何说明文字。\n动画内容：%s", layout.cols, layout.rows, n, n, n, prompt)
}

// gifSpriteRequest 把一次 GIF 请求改写成普通静态图请求。
func gifSpriteRequest(req llm.ImageGenerateRequest) (llm.ImageGenerateRequest, gifSpriteLayout) {
	layout := newGIFSpriteLayout(req.FrameCount)
	sprite := req
	sprite.Prompt = gifSpritePrompt(req.Prompt, layout)
	sprite.Size = layout.size
	sprite.OutputFormat = llm.ImageFormatPNG
	sprite.FrameCount = 0
	sprite.FrameDurationMS = 0
	return sprite, layout
}

// gifFromSpriteResponse 把精灵图逐张切帧拼成 GIF，换回 data URI。
func gifFromSpriteResponse(ctx context.Context, resp *llm.ImageGenerateResponse, layout gifSpriteLayout, delayMS int) error {
	if resp == nil || len(resp.Images) == 0 {
		return fmt.Errorf("image response has no images")
	}
	if delayMS <= 0 {
		delayMS = gifSpriteDefaultDelayMS
	}
	for index, raw := range resp.Images {
		data, err := loadGeneratedImage(ctx, raw)
		if err != nil {
			return fmt.Errorf("读取分镜图失败: %w", err)
		}
		sheet, _, err := image.Decode(bytes.NewReader(data))
		if err != nil {
			return fmt.Errorf("解析分镜图失败: %w", err)
		}
		encoded, err := spriteSheetGIF(sheet, layout, delayMS)
		if err != nil {
			return err
		}
		resp.Images[index] = "data:image/gif;base64," + base64.StdEncoding.EncodeToString(encoded)
	}
	return nil
}

// spriteSheetGIF 按格切开分镜图，所有帧共用一套调色板（帧间颜色不跳），循环播放。
func spriteSheetGIF(sheet image.Image, layout gifSpriteLayout, delayMS int) ([]byte, error) {
	bounds := sheet.Bounds()
	cellW, cellH := bounds.Dx()/layout.cols, bounds.Dy()/layout.rows
	insetX, insetY := cellW*gifSpriteInsetPercent/100, cellH*gifSpriteInsetPercent/100
	frameW, frameH := cellW-2*insetX, cellH-2*insetY
	if frameW < 8 || frameH < 8 {
		return nil, fmt.Errorf("分镜图太小，切不出帧（%dx%d）", bounds.Dx(), bounds.Dy())
	}
	frames := make([]*image.RGBA, 0, layout.frames())
	for row := 0; row < layout.rows; row++ {
		for col := 0; col < layout.cols; col++ {
			origin := image.Pt(bounds.Min.X+col*cellW+insetX, bounds.Min.Y+row*cellH+insetY)
			frame := image.NewRGBA(image.Rect(0, 0, frameW, frameH))
			draw.Draw(frame, frame.Bounds(), sheet, origin, draw.Src)
			frames = append(frames, frame)
		}
	}
	palette := popularityPalette(frames, gifSpriteMaxColors)
	lookup := newPaletteLookup(palette)
	animation := &gif.GIF{Config: image.Config{Width: frameW, Height: frameH, ColorModel: palette}}
	delay := max(1, delayMS/10)
	for _, frame := range frames {
		paletted := image.NewPaletted(frame.Bounds(), palette)
		for y := 0; y < frameH; y++ {
			for x := 0; x < frameW; x++ {
				offset := frame.PixOffset(x, y)
				pixel := frame.Pix[offset : offset+3 : offset+3]
				paletted.SetColorIndex(x, y, lookup.index(pixel[0], pixel[1], pixel[2]))
			}
		}
		animation.Image = append(animation.Image, paletted)
		animation.Delay = append(animation.Delay, delay)
		animation.Disposal = append(animation.Disposal, gif.DisposalNone)
	}
	var out bytes.Buffer
	if err := gif.EncodeAll(&out, animation); err != nil {
		return nil, fmt.Errorf("合成 GIF 失败: %w", err)
	}
	return out.Bytes(), nil
}

// rgb555 把颜色压到每通道 5 位，作直方图和查找表的键。
func rgb555(r, g, b uint8) int { return int(r>>3)<<10 | int(g>>3)<<5 | int(b>>3) }

// popularityPalette 取所有帧里最常见的颜色（每通道 5 位分桶，桶内取平均）做调色板。
// 插画和表情包色块多，按出现次数挑比固定调色板加抖动干净。
func popularityPalette(frames []*image.RGBA, limit int) color.Palette {
	type bucket struct {
		count, r, g, b, key int
	}
	buckets := make([]bucket, 1<<15)
	for _, frame := range frames {
		for offset := 0; offset+3 < len(frame.Pix); offset += 4 {
			r, g, b := frame.Pix[offset], frame.Pix[offset+1], frame.Pix[offset+2]
			item := &buckets[rgb555(r, g, b)]
			item.count++
			item.r += int(r)
			item.g += int(g)
			item.b += int(b)
		}
	}
	used := make([]bucket, 0, 4096)
	for key, item := range buckets {
		if item.count > 0 {
			item.key = key
			used = append(used, item)
		}
	}
	sort.Slice(used, func(i, j int) bool {
		if used[i].count != used[j].count {
			return used[i].count > used[j].count
		}
		return used[i].key < used[j].key
	})
	if len(used) > limit {
		used = used[:limit]
	}
	palette := make(color.Palette, 0, max(len(used), 2))
	for _, item := range used {
		palette = append(palette, color.RGBA{R: uint8(item.r / item.count), G: uint8(item.g / item.count), B: uint8(item.b / item.count), A: 0xff})
	}
	for len(palette) < 2 {
		palette = append(palette, color.RGBA{A: 0xff})
	}
	return palette
}

// paletteLookup 按 5 位分桶缓存最近的调色板下标，每个桶只算一次距离。
type paletteLookup struct {
	palette color.Palette
	cache   []int16
}

func newPaletteLookup(palette color.Palette) *paletteLookup {
	cache := make([]int16, 1<<15)
	for i := range cache {
		cache[i] = -1
	}
	return &paletteLookup{palette: palette, cache: cache}
}

func (l *paletteLookup) index(r, g, b uint8) uint8 {
	key := rgb555(r, g, b)
	if cached := l.cache[key]; cached >= 0 {
		return uint8(cached)
	}
	// 用桶中心找最近色，同一桶里的像素共用结果。
	cr, cg, cb := int(r&^7)+4, int(g&^7)+4, int(b&^7)+4
	best, bestDistance := 0, math.MaxInt
	for i, entry := range l.palette {
		c := entry.(color.RGBA)
		dr, dg, db := cr-int(c.R), cg-int(c.G), cb-int(c.B)
		if distance := dr*dr + dg*dg + db*db; distance < bestDistance {
			best, bestDistance = i, distance
		}
	}
	l.cache[key] = int16(best)
	return uint8(best)
}
