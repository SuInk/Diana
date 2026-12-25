// 移植自 yetone/alma 的 server-go/internal/upright/upright.go
// （6a851f1bf1a057da6aaac926fbd06a68681941bc）。
// Copyright (c) 2025-2026 yetone，MIT 协议，全文见 LICENSE-alma-MIT.txt。

// Package upright 按 EXIF 方向把照片转正再解码。
//
// 相机按传感器方向写像素，该转多少度记在 EXIF 里。image/jpeg 不看这个数，重新编码
// 又会丢掉 EXIF，所以「解码再编码」过的竖拍照片会一直躺着。凡是这样处理用户图片的
// 地方都用这里的 Decode。
package upright

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/draw"
)

// Decode 等于 image.Decode，JPEG 会按 EXIF 方向转正；没有方向标记的图原样返回。
func Decode(data []byte) (image.Image, string, error) {
	img, format, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, "", err
	}
	if o := Orientation(data); o > 1 && o <= 8 {
		img = turn(img, o)
	}
	return img, format, nil
}

// turn 把每个像素挪到方向 o（2 到 8）该显示的位置。
func turn(src image.Image, o int) image.Image {
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	from := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.Draw(from, from.Rect, src, b.Min, draw.Src)
	dw, dh := w, h
	if o >= 5 {
		dw, dh = h, w
	}
	to := image.NewRGBA(image.Rect(0, 0, dw, dh))
	for y := range dh {
		for x := range dw {
			sx, sy := x, y
			switch o {
			case 2:
				sx = w - 1 - x
			case 3:
				sx, sy = w-1-x, h-1-y
			case 4:
				sy = h - 1 - y
			case 5:
				sx, sy = y, x
			case 6:
				sx, sy = y, h-1-x
			case 7:
				sx, sy = w-1-y, h-1-x
			case 8:
				sx, sy = w-1-y, x
			}
			copy(to.Pix[4*(y*dw+x):4*(y*dw+x)+4], from.Pix[4*(sy*w+sx):])
		}
	}
	return to
}

// Orientation 取 JPEG 的 EXIF 方向（1 到 8）；没有标记或不是 JPEG 时为 0。
func Orientation(b []byte) int {
	if len(b) < 4 || b[0] != 0xff || b[1] != 0xd8 {
		return 0
	}
	for i := 2; i+4 <= len(b); {
		if b[i] != 0xff {
			return 0
		}
		marker := b[i+1]
		if marker == 0xff {
			i++
			continue
		}
		if marker == 0xda || marker == 0xd9 {
			return 0
		}
		n := int(binary.BigEndian.Uint16(b[i+2:]))
		if n < 2 || i+2+n > len(b) {
			return 0
		}
		seg := b[i+4 : i+2+n]
		if marker == 0xe1 && len(seg) >= 6 && string(seg[:6]) == "Exif\x00\x00" {
			if o := tiffOrientation(seg[6:]); o > 1 {
				return o
			}
		}
		i += 2 + n
	}
	return 0
}

// tiffOrientation 取 IFD0 里的 Orientation 标签，没有时为 0。
func tiffOrientation(t []byte) int {
	if len(t) < 8 {
		return 0
	}
	var bo binary.ByteOrder
	switch string(t[:2]) {
	case "II":
		bo = binary.LittleEndian
	case "MM":
		bo = binary.BigEndian
	default:
		return 0
	}
	off := int(bo.Uint32(t[4:]))
	if off < 8 || off+2 > len(t) {
		return 0
	}
	count := int(bo.Uint16(t[off:]))
	for k := 0; k < count; k++ {
		e := off + 2 + k*12
		if e+12 > len(t) {
			return 0
		}
		if bo.Uint16(t[e:]) == 0x0112 {
			return int(bo.Uint16(t[e+8:]))
		}
	}
	return 0
}
