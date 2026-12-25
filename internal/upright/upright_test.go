// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package upright

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"testing"
)

var corners = [4]color.RGBA{{R: 255, A: 255}, {G: 255, A: 255}, {B: 255, A: 255}, {R: 255, G: 255, B: 255, A: 255}}

// photo 画一张 64×32 的四色图：左上红、右上绿、左下蓝、右下白，并写入方向标记。
func photo(t *testing.T, orientation int, order binary.AppendByteOrder) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 64, 32))
	for i, c := range corners {
		x, y := i%2*32, i/2*16
		draw.Draw(img, image.Rect(x, y, x+32, y+16), image.NewUniform(c), image.Point{}, draw.Src)
	}
	var out bytes.Buffer
	if err := jpeg.Encode(&out, img, &jpeg.Options{Quality: 95}); err != nil {
		t.Fatal(err)
	}
	if orientation == 0 {
		return out.Bytes()
	}
	tiff := []byte("MM")
	if order == binary.AppendByteOrder(binary.LittleEndian) {
		tiff = []byte("II")
	}
	tiff = order.AppendUint16(tiff, 42)
	tiff = order.AppendUint32(tiff, 8)
	tiff = order.AppendUint16(tiff, 1)
	tiff = order.AppendUint16(tiff, 0x0112)
	tiff = order.AppendUint16(tiff, 3)
	tiff = order.AppendUint32(tiff, 1)
	tiff = order.AppendUint16(tiff, uint16(orientation))
	tiff = append(tiff, 0, 0, 0, 0, 0, 0)
	seg := append([]byte("Exif\x00\x00"), tiff...)
	app1 := binary.BigEndian.AppendUint16([]byte{0xff, 0xe1}, uint16(len(seg)+2))
	body := append([]byte{0xff, 0xd8}, append(app1, seg...)...)
	return append(body, out.Bytes()[2:]...)
}

func TestDecodeTurnsEveryOrientation(t *testing.T) {
	// 每个方向转正后，左上、右上、左下、右下各是原图的哪个角。
	want := map[int][4]int{
		0: {0, 1, 2, 3}, 1: {0, 1, 2, 3}, 2: {1, 0, 3, 2}, 3: {3, 2, 1, 0}, 4: {2, 3, 0, 1},
		5: {0, 2, 1, 3}, 6: {2, 0, 3, 1}, 7: {3, 1, 2, 0}, 8: {1, 3, 0, 2},
	}
	for _, order := range []binary.AppendByteOrder{binary.BigEndian, binary.LittleEndian} {
		for orientation, expected := range want {
			img, format, err := Decode(photo(t, orientation, order))
			if err != nil || format != "jpeg" {
				t.Fatalf("方向 %d: format=%s err=%v", orientation, format, err)
			}
			w, h := 64, 32
			if orientation >= 5 {
				w, h = h, w
			}
			if b := img.Bounds(); b.Dx() != w || b.Dy() != h {
				t.Fatalf("方向 %d: 尺寸 %v，应为 %dx%d", orientation, b, w, h)
			}
			for i, source := range expected {
				r, g, b, _ := img.At(w/4+i%2*w/2, h/4+i/2*h/2).RGBA()
				c := corners[source]
				if (r > 0x8000) != (c.R > 0) || (g > 0x8000) != (c.G > 0) || (b > 0x8000) != (c.B > 0) {
					t.Fatalf("方向 %d: 第 %d 个角颜色不对", orientation, i)
				}
			}
		}
	}
}

func TestDecodeSurvivesBrokenExif(t *testing.T) {
	body := photo(t, 6, binary.BigEndian)
	for cut := range 40 {
		_ = Orientation(body[:cut])
	}
	body[16] = 0xff // IFD 偏移指到段外，按没有方向处理。
	img, _, err := Decode(body)
	if err != nil || img.Bounds().Dx() != 64 {
		t.Fatalf("坏掉的 EXIF 应按原样解码: err=%v", err)
	}
}
