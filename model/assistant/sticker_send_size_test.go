// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeStickerTestImage(t *testing.T, dir, name string, width, height int) (string, string) {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, width, height))
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			// 左半透明、右半实色，用来确认缩放后透明通道还在。
			if x < width/2 {
				img.SetNRGBA(x, y, color.NRGBA{})
			} else {
				img.SetNRGBA(x, y, color.NRGBA{R: 200, G: 40, B: 90, A: 255})
			}
		}
	}
	var body bytes.Buffer
	var err error
	switch filepath.Ext(name) {
	case ".jpg":
		err = jpeg.Encode(&body, img, &jpeg.Options{Quality: 95})
	case ".gif":
		err = gif.Encode(&body, img, nil)
	default:
		err = png.Encode(&body, img)
	}
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, body.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return path, imageBytesSHA256(body.Bytes())
}

func TestStickerSendSizeOnlyShrinksPastQQThreshold(t *testing.T) {
	for _, tc := range []struct{ w, h, wantW, wantH int }{
		{723, 723, 723, 723},
		{40, 40, 40, 40},
		{724, 724, 720, 720},
		{1000, 500, 720, 360},
		{300, 1200, 180, 720},
		{5000, 1, 720, 1},
	} {
		if w, h := stickerSendSize(tc.w, tc.h); w != tc.wantW || h != tc.wantH {
			t.Errorf("%dx%d -> %dx%d, want %dx%d", tc.w, tc.h, w, h, tc.wantW, tc.wantH)
		}
	}
}

func TestStickerSendPathResizesLargePNGKeepingAlpha(t *testing.T) {
	t.Setenv("DIANA_HISTORY_MEDIA_DIR", t.TempDir())
	src := t.TempDir()
	path, hash := writeStickerTestImage(t, src, "big.png", 724, 724)
	original, _ := os.ReadFile(path)

	got := stickerSendPath(path, hash)
	if got == path || !strings.HasSuffix(got, hash+"-720.png") {
		t.Fatalf("send path = %q", got)
	}
	file, err := os.Open(got)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	decoded, format, err := image.Decode(file)
	if err != nil || format != "png" {
		t.Fatalf("decode resized: format=%q err=%v", format, err)
	}
	if b := decoded.Bounds(); b.Dx() != 720 || b.Dy() != 720 {
		t.Fatalf("resized = %v", b)
	}
	if _, _, _, a := decoded.At(10, 360).RGBA(); a != 0 {
		t.Fatalf("transparent area alpha = %d", a)
	}
	if after, _ := os.ReadFile(path); !bytes.Equal(after, original) {
		t.Fatal("original sticker was modified")
	}
	if again := stickerSendPath(path, hash); again != got {
		t.Fatalf("cached variant not reused: %q vs %q", again, got)
	}
}

func TestStickerSendPathLeavesOthersUntouched(t *testing.T) {
	t.Setenv("DIANA_HISTORY_MEDIA_DIR", t.TempDir())
	src := t.TempDir()
	small, smallHash := writeStickerTestImage(t, src, "small.png", 723, 500)
	if got := stickerSendPath(small, smallHash); got != small {
		t.Fatalf("small sticker resized: %q", got)
	}
	animated, gifHash := writeStickerTestImage(t, src, "big.gif", 800, 800)
	if got := stickerSendPath(animated, gifHash); got != animated {
		t.Fatalf("gif resized: %q", got)
	}
	apng, apngHash := writeStickerTestImage(t, src, "big-apng.png", 800, 800)
	body, _ := os.ReadFile(apng)
	// 在 IHDR（8 字节签名 + 25 字节块）之后插一个 acTL 块，模拟 APNG。
	actl := []byte{0, 0, 0, 8, 'a', 'c', 'T', 'L', 0, 0, 0, 2, 0, 0, 0, 0, 0, 0, 0, 0}
	body = append(append(append([]byte(nil), body[:33]...), actl...), body[33:]...)
	if err := os.WriteFile(apng, body, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := stickerSendPath(apng, apngHash); got != apng {
		t.Fatalf("apng resized: %q", got)
	}
	broken := filepath.Join(src, "broken.png")
	if err := os.WriteFile(broken, []byte("not an image"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := stickerSendPath(broken, ""); got != broken {
		t.Fatalf("undecodable sticker changed: %q", got)
	}
	if got := stickerSendPath(filepath.Join(src, "missing.png"), ""); got != filepath.Join(src, "missing.png") {
		t.Fatalf("missing sticker changed: %q", got)
	}
	photo, photoHash := writeStickerTestImage(t, src, "photo.jpg", 1440, 900)
	got := stickerSendPath(photo, photoHash)
	if !strings.HasSuffix(got, photoHash+"-720.jpg") {
		t.Fatalf("jpeg send path = %q", got)
	}
	file, err := os.Open(got)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if config, format, err := image.DecodeConfig(file); err != nil || format != "jpeg" || config.Width != 720 || config.Height != 450 {
		t.Fatalf("jpeg resized = %+v %q %v", config, format, err)
	}
}

// 发出去的是缩小版，接入端拿不到原图路径；进聊天记录时指回原图、原图哈希不变，
// 这张表情包下次还按原图认、按原图校验。
func TestStickerSendVariantRecordsOriginalInHistory(t *testing.T) {
	t.Setenv("DIANA_HISTORY_MEDIA_DIR", t.TempDir())
	src := t.TempDir()
	path, hash := writeStickerTestImage(t, src, "big.png", 900, 900)
	send := stickerSendPath(path, hash)
	msg := stickerOutgoingMessage(PlatformOneBotV11, "", stickerCandidate{Path: path, Hash: hash, SendPath: send, Summary: "无语"})
	data := msg.Segments[0].Data
	if data["file"] != send || data[stickerOriginalFileKey] != path || data[imageContentSHA256Key] != hash {
		t.Fatalf("segment = %#v", data)
	}
	built := buildOutgoingSegments(msg)
	if _, leaked := built[0]["data"].(map[string]string)[stickerOriginalFileKey]; leaked {
		t.Fatalf("original path sent to bridge: %#v", built[0])
	}

	history := outgoingSegmentsForHistory(msg)
	if history[0].Data["cached_file"] != path || history[0].Data[stickerOriginalFileKey] != "" {
		t.Fatalf("history segment = %#v", history[0].Data)
	}
	if data[stickerOriginalFileKey] != path {
		t.Fatal("caller's message was mutated")
	}
	cached, failures := cacheImageSegmentsDetailed(context.Background(), PlatformOneBotV11, 1, "group", "g", "bot", "m1", history)
	if len(failures) != 0 || cached[0].Data[imageContentSHA256Key] != hash || cached[0].Data["cached_file"] != path {
		t.Fatalf("cached = %#v failures=%v", cached[0].Data, failures)
	}

	unchanged := stickerOutgoingMessage(PlatformOneBotV11, "", stickerCandidate{Path: path, Hash: hash, SendPath: path})
	if _, ok := unchanged.Segments[0].Data[stickerOriginalFileKey]; ok {
		t.Fatalf("unresized sticker carries original key: %#v", unchanged.Segments[0].Data)
	}
}

// QQ 官方机器人按普通图片上传表情包，同样由 QQ 客户端渲染：发缩小版，聊天记录指回原图。
func TestStickerSendVariantForQQOfficial(t *testing.T) {
	t.Setenv("DIANA_HISTORY_MEDIA_DIR", t.TempDir())
	if !stickerSizedForQQ(PlatformQQOfficial) || !stickerSizedForQQ(PlatformOneBotV11) || stickerSizedForQQ(PlatformTelegram) {
		t.Fatal("unexpected platforms sized for QQ")
	}
	path, hash := writeStickerTestImage(t, t.TempDir(), "big.png", 1000, 800)
	send := stickerSendPath(path, hash)
	msg := stickerOutgoingMessage(PlatformQQOfficial, "", stickerCandidate{Path: path, Hash: hash, SendPath: send, Summary: "无语"})
	if len(msg.ImageURLs) != 1 || msg.ImageURLs[0] != send || msg.StickerOriginalFiles[send] != path || len(msg.Segments) != 0 {
		t.Fatalf("qq official msg = %#v", msg)
	}
	history := outgoingSegmentsForHistory(msg)
	if len(history) != 1 || history[0].Data["cached_file"] != path {
		t.Fatalf("history = %#v", history)
	}
	cached, failures := cacheImageSegmentsDetailed(context.Background(), PlatformQQOfficial, 1, "group", "g", "bot", "m1", history)
	if len(failures) != 0 || cached[0].Data[imageContentSHA256Key] != hash {
		t.Fatalf("cached = %#v failures=%v", cached[0].Data, failures)
	}
	plain := stickerOutgoingMessage(PlatformTelegram, "", stickerCandidate{Path: path})
	if plain.ImageURLs[0] != path || plain.StickerOriginalFiles != nil {
		t.Fatalf("telegram msg = %#v", plain)
	}
}
