// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"bytes"
	"fmt"
	"hash/fnv"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"math"
	"math/rand/v2"

	"golang.org/x/image/font"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/font/sfnt"
	"golang.org/x/image/math/fixed"
)

// 词云照 Python wordcloud 的默认样式画：白底、viridis 随机取色、约一成竖排，
// 按词频从大到小逐个找空位。空位按字形的真实像素判断（不是整块包围盒），小词
// 能塞进大字笔画之间的缝里，整张图才铺得满。网页端（GroupWordCloudChart.vue）
// 是同一套算法，改了参数或配色记得一起改。
const (
	wordCloudImageWidth  = 800
	wordCloudImageHeight = 600
	// wordCloudMinFont 以下的词不画，整轮布局到此为止（和 wordcloud 一样，后面
	// 的词频只会更小）。
	wordCloudMinFont = 7
	// wordCloudMargin 是词与词之间至少留的像素。
	wordCloudMargin = 2
	// wordCloudPreferHorizontal 是横排的概率；横着放不下时也会先试竖排再缩字。
	wordCloudPreferHorizontal = 0.9
	// wordCloudRelativeScaling 决定字号跟词频走多紧：0 只看排名，1 严格按词频比例。
	wordCloudRelativeScaling = 0.5
)

var wordCloudBackground = color.NRGBA{R: 0xff, G: 0xff, B: 0xff, A: 0xff}

// viridisStops 是 matplotlib viridis 色图每隔 0.1 的取样，中间线性插值。
var viridisStops = []color.NRGBA{
	{R: 0x44, G: 0x01, B: 0x54, A: 0xff},
	{R: 0x48, G: 0x24, B: 0x75, A: 0xff},
	{R: 0x41, G: 0x44, B: 0x87, A: 0xff},
	{R: 0x35, G: 0x5f, B: 0x8d, A: 0xff},
	{R: 0x2a, G: 0x78, B: 0x8e, A: 0xff},
	{R: 0x21, G: 0x91, B: 0x8c, A: 0xff},
	{R: 0x22, G: 0xa8, B: 0x84, A: 0xff},
	{R: 0x44, G: 0xbf, B: 0x70, A: 0xff},
	{R: 0x7a, G: 0xd1, B: 0x51, A: 0xff},
	{R: 0xbd, G: 0xdf, B: 0x26, A: 0xff},
	{R: 0xfd, G: 0xe7, B: 0x25, A: 0xff},
}

func viridisColor(t float64) color.NRGBA {
	t = math.Max(0, math.Min(1, t)) * float64(len(viridisStops)-1)
	index := int(t)
	if index >= len(viridisStops)-1 {
		return viridisStops[len(viridisStops)-1]
	}
	frac := t - float64(index)
	from, to := viridisStops[index], viridisStops[index+1]
	mix := func(a, b uint8) uint8 { return uint8(math.Round(float64(a) + (float64(b)-float64(a))*frac)) }
	return color.NRGBA{R: mix(from.R, to.R), G: mix(from.G, to.G), B: mix(from.B, to.B), A: 0xff}
}

// RenderGroupWordCloudPNG 把词云画成 PNG。找不到中文字体时返回错误。
func RenderGroupWordCloudPNG(cloud GroupWordCloud) ([]byte, error) {
	if len(cloud.Words) == 0 {
		return nil, fmt.Errorf("没有可画的词")
	}
	sfntFont, _, err := LoadCJKFont()
	if err != nil {
		return nil, err
	}
	layout := &wordCloudLayout{font: sfntFont, faces: map[int]font.Face{}}
	defer layout.close()

	// 起始字号和 wordcloud 一样先试排前两个词：从画布高度起缩到放得下，再取两者
	// 的调和平均，免得头一个词独占半张图、第二个词又被挤得很小。
	trial := layout.place(cloud.Words[:min(2, len(cloud.Words))], wordCloudImageHeight, wordCloudSeed(cloud.Words), nil)
	if len(trial) == 0 {
		return nil, fmt.Errorf("第一个词就放不下")
	}
	start := trial[0].size
	if len(trial) > 1 {
		start = int(2 * float64(trial[0].size*trial[1].size) / float64(trial[0].size+trial[1].size))
	}
	canvas := image.NewRGBA(image.Rect(0, 0, wordCloudImageWidth, wordCloudImageHeight))
	draw.Draw(canvas, canvas.Bounds(), image.NewUniform(wordCloudBackground), image.Point{}, draw.Src)
	if placed := layout.place(cloud.Words, start, wordCloudSeed(cloud.Words), canvas); len(placed) == 0 {
		return nil, fmt.Errorf("一个词都没放下")
	}
	if layout.err != nil {
		return nil, layout.err
	}

	var buffer bytes.Buffer
	if err := png.Encode(&buffer, canvas); err != nil {
		return nil, fmt.Errorf("编码词云 PNG：%w", err)
	}
	return buffer.Bytes(), nil
}

// wordCloudSeed 让同一批词每次排出来一样，方便对比和测试。
func wordCloudSeed(words []GroupWordCloudWord) uint64 {
	hash := fnv.New64a()
	for _, word := range words {
		_, _ = fmt.Fprintf(hash, "%s:%d;", word.Text, word.Count)
	}
	return hash.Sum64()
}

type wordCloudLayout struct {
	font  *sfnt.Font
	faces map[int]font.Face
	err   error
}

type wordCloudPlacement struct {
	size int
}

func (l *wordCloudLayout) close() {
	for _, face := range l.faces {
		_ = face.Close()
	}
}

func (l *wordCloudLayout) face(size int) font.Face {
	if face, ok := l.faces[size]; ok {
		return face
	}
	face, err := opentype.NewFace(l.font, &opentype.FaceOptions{Size: float64(size), DPI: 72, Hinting: font.HintingNone})
	if err != nil {
		l.err = fmt.Errorf("创建 %dpx 字体：%w", size, err)
		return nil
	}
	l.faces[size] = face
	return face
}

// place 按词频从大到小逐个放词，dst 不为空时把放下的词画上去。
func (l *wordCloudLayout) place(words []GroupWordCloudWord, startSize int, seed uint64, dst *image.RGBA) []wordCloudPlacement {
	random := rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))
	grid := newWordCloudOccupancy(wordCloudImageWidth, wordCloudImageHeight)
	var placed []wordCloudPlacement
	size := float64(startSize)
	lastCount := words[0].Count
	for _, word := range words {
		if word.Count <= 0 {
			continue
		}
		size = math.Round((wordCloudRelativeScaling*float64(word.Count)/float64(lastCount) + 1 - wordCloudRelativeScaling) * size)
		vertical := random.Float64() >= wordCloudPreferHorizontal
		triedFlip := false
		var mask *image.Alpha
		var x, y int
		found := false
		for int(size) >= wordCloudMinFont {
			face := l.face(int(size))
			if face == nil {
				return placed
			}
			mask = wordCloudGlyphMask(face, word.Text, vertical)
			if mask != nil {
				bounds := mask.Bounds()
				x, y, found = grid.sample(bounds.Dx()+wordCloudMargin, bounds.Dy()+wordCloudMargin, random)
				if found {
					break
				}
			}
			if !triedFlip {
				vertical, triedFlip = !vertical, true
			} else {
				// 大字号一次缩 5%，小字号一次缩 1px：大字试错次数少，小字照样能贴着缝塞进去。
				size -= math.Max(1, math.Floor(size/20))
				vertical = false
			}
		}
		if !found {
			// 最小字号都放不下，后面的词只会更小，到此为止。
			break
		}
		x += wordCloudMargin / 2
		y += wordCloudMargin / 2
		grid.mark(mask, x, y)
		if dst != nil {
			bounds := mask.Bounds()
			draw.DrawMask(dst, image.Rect(x, y, x+bounds.Dx(), y+bounds.Dy()),
				image.NewUniform(viridisColor(random.Float64())), image.Point{}, mask, image.Point{}, draw.Over)
		}
		placed = append(placed, wordCloudPlacement{size: int(size)})
		lastCount = word.Count
	}
	return placed
}

// wordCloudGlyphMask 把词画进一张紧贴字形的灰度蒙版；竖排是整体逆时针转 90°，
// 从下往上读，和 wordcloud 一样。
func wordCloudGlyphMask(face font.Face, text string, vertical bool) *image.Alpha {
	bounds, _ := font.BoundString(face, text)
	minX, minY := bounds.Min.X.Floor(), bounds.Min.Y.Floor()
	width, height := bounds.Max.X.Ceil()-minX, bounds.Max.Y.Ceil()-minY
	if width <= 0 || height <= 0 {
		return nil
	}
	mask := image.NewAlpha(image.Rect(0, 0, width, height))
	drawer := &font.Drawer{Dst: mask, Src: image.Opaque, Face: face, Dot: fixed.P(-minX, -minY)}
	drawer.DrawString(text)
	if !vertical {
		return mask
	}
	rotated := image.NewAlpha(image.Rect(0, 0, height, width))
	for ny := 0; ny < width; ny++ {
		for nx := 0; nx < height; nx++ {
			rotated.Pix[ny*rotated.Stride+nx] = mask.Pix[nx*mask.Stride+width-1-ny]
		}
	}
	return rotated
}

// wordCloudOccupancy 记录画布上哪些像素已经有字，用积分图一次扫出所有能放下
// 某个框的位置。
type wordCloudOccupancy struct {
	width, height int
	used          []bool
	integral      []int32 // (width+1)*(height+1)
}

func newWordCloudOccupancy(width, height int) *wordCloudOccupancy {
	return &wordCloudOccupancy{
		width: width, height: height,
		used:     make([]bool, width*height),
		integral: make([]int32, (width+1)*(height+1)),
	}
}

// sample 在所有放得下 w×h 框的左上角里随机挑一个。
func (o *wordCloudOccupancy) sample(w, h int, random *rand.Rand) (int, int, bool) {
	if w > o.width || h > o.height {
		return 0, 0, false
	}
	stride := o.width + 1
	free := func(x, y int) bool {
		return o.integral[(y+h)*stride+x+w]-o.integral[y*stride+x+w]-o.integral[(y+h)*stride+x]+o.integral[y*stride+x] == 0
	}
	hits := 0
	for y := 0; y <= o.height-h; y++ {
		for x := 0; x <= o.width-w; x++ {
			if free(x, y) {
				hits++
			}
		}
	}
	if hits == 0 {
		return 0, 0, false
	}
	pick := random.IntN(hits)
	for y := 0; y <= o.height-h; y++ {
		for x := 0; x <= o.width-w; x++ {
			if free(x, y) {
				if pick == 0 {
					return x, y, true
				}
				pick--
			}
		}
	}
	return 0, 0, false
}

// mark 把蒙版里有墨的像素记成已占用，再从受影响的行起重算积分图。
func (o *wordCloudOccupancy) mark(mask *image.Alpha, left, top int) {
	bounds := mask.Bounds()
	for y := 0; y < bounds.Dy(); y++ {
		for x := 0; x < bounds.Dx(); x++ {
			if mask.Pix[y*mask.Stride+x] > 0x20 {
				o.used[(top+y)*o.width+left+x] = true
			}
		}
	}
	stride := o.width + 1
	for y := top; y < o.height; y++ {
		var row int32
		for x := 0; x < o.width; x++ {
			if o.used[y*o.width+x] {
				row++
			}
			o.integral[(y+1)*stride+x+1] = o.integral[y*stride+x+1] + row
		}
	}
}
