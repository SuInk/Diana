// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"bytes"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"testing"
)

// rotatedPhoto 是一张竖拍照片：像素横着存，EXIF 写着要顺时针转 90 度，转正后上半红、下半蓝。
func rotatedPhoto(t *testing.T, width, height int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	draw.Draw(img, image.Rect(0, 0, width/2, height), image.NewUniform(color.RGBA{R: 255, A: 255}), image.Point{}, draw.Src)
	draw.Draw(img, image.Rect(width/2, 0, width, height), image.NewUniform(color.RGBA{B: 255, A: 255}), image.Point{}, draw.Src)
	var out bytes.Buffer
	if err := jpeg.Encode(&out, img, nil); err != nil {
		t.Fatal(err)
	}
	exif := []byte{0xff, 0xe1, 0, 34, 'E', 'x', 'i', 'f', 0, 0, 'M', 'M', 0, 42, 0, 0, 0, 8, 0, 1, 1, 0x12, 0, 3, 0, 0, 0, 1, 0, 6, 0, 0, 0, 0, 0, 0}
	return append(append([]byte{0xff, 0xd8}, exif...), out.Bytes()[2:]...)
}

func assertUpright(t *testing.T, img image.Image, width, height int) {
	t.Helper()
	b := img.Bounds()
	if b.Dx() != width || b.Dy() != height {
		t.Fatalf("尺寸 %dx%d，应为 %dx%d", b.Dx(), b.Dy(), width, height)
	}
	topR, _, topB, _ := img.At(b.Min.X+width/2, b.Min.Y+height/8).RGBA()
	bottomR, _, bottomB, _ := img.At(b.Min.X+width/2, b.Min.Y+height*7/8).RGBA()
	if topR < topB || bottomB < bottomR {
		t.Fatal("照片没有转正：应为上红下蓝")
	}
}

func TestResizedPhotosStandUpright(t *testing.T) {
	large := rotatedPhoto(t, 2400, 1800)
	normalized, err := normalizeLLMImageBytes(large, "image/jpeg")
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := decodeDataURLImage(normalized)
	if err != nil {
		t.Fatal(err)
	}
	assertUpright(t, decoded, 1500, 2000)

	shrunk, changed := shrinkDataURLImageLongSide(imageBytesAsDataURL(large, "image/jpeg"), 512)
	if !changed {
		t.Fatal("超过预算的照片应被缩小")
	}
	if decoded, err = decodeDataURLImage(shrunk); err != nil {
		t.Fatal(err)
	}
	assertUpright(t, decoded, 384, 512)

	sticker, err := resizeStickerForSend(rotatedPhoto(t, 800, 600), 400)
	if err != nil {
		t.Fatal(err)
	}
	if decoded, _, err = image.Decode(bytes.NewReader(sticker)); err != nil {
		t.Fatal(err)
	}
	assertUpright(t, decoded, 300, 400)
}

// 不用缩小的照片原样转发，EXIF 还在，不重新编码。
func TestSmallPhotoIsPassedThroughUnchanged(t *testing.T) {
	body := rotatedPhoto(t, 640, 480)
	got, err := normalizeLLMImageBytes(body, "image/jpeg")
	if err != nil {
		t.Fatal(err)
	}
	if got != imageBytesAsDataURL(body, "image/jpeg") {
		t.Fatal("小图应原样返回")
	}
}
