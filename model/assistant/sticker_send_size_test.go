// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/draw"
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

func TestStickerSendSizeOnlyShrinksPastLimit(t *testing.T) {
	for _, tc := range []struct{ w, h, wantW, wantH int }{
		{160, 160, 160, 160},
		{40, 40, 40, 40},
		{161, 161, 160, 160},
		{1000, 500, 160, 80},
		{300, 1200, 40, 160},
		{5000, 1, 160, 1},
	} {
		if w, h := stickerSendSize(tc.w, tc.h, 160); w != tc.wantW || h != tc.wantH {
			t.Errorf("%dx%d -> %dx%d, want %dx%d", tc.w, tc.h, w, h, tc.wantW, tc.wantH)
		}
	}
}

func TestStickerSendPathResizesLargePNGKeepingAlpha(t *testing.T) {
	cacheDir := t.TempDir()
	t.Setenv("DIANA_HISTORY_MEDIA_DIR", cacheDir)
	src := t.TempDir()
	path, hash := writeStickerTestImage(t, src, "big.png", 161, 161)
	original, _ := os.ReadFile(path)

	// 旧版可能已经为同一原图生成了同尺寸的 PNG。
	old := filepath.Join(cacheDir, stickerSendDirName, hash+"-160.png")
	if err := writeAtomicMediaFile(old, original); err != nil {
		t.Fatal(err)
	}
	got := stickerSendPath(path, hash, 160)
	if got == path || got == old || !strings.HasSuffix(got, hash+"-160.png") {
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
	if b := decoded.Bounds(); b.Dx() != 160 || b.Dy() != 160 {
		t.Fatalf("resized = %v", b)
	}
	if _, _, _, a := decoded.At(10, 80).RGBA(); a != 0 {
		t.Fatalf("transparent area alpha = %d", a)
	}
	if after, _ := os.ReadFile(path); !bytes.Equal(after, original) {
		t.Fatal("original sticker was modified")
	}
	if again := stickerSendPath(path, hash, 160); again != got {
		t.Fatalf("cached variant not reused: %q vs %q", again, got)
	}
}

func TestStickerSendPathLeavesOthersUntouched(t *testing.T) {
	t.Setenv("DIANA_HISTORY_MEDIA_DIR", t.TempDir())
	src := t.TempDir()
	small, smallHash := writeStickerTestImage(t, src, "small.png", 160, 120)
	if got := stickerSendPath(small, smallHash, 160); got != small {
		t.Fatalf("small sticker resized: %q", got)
	}
	animated, gifHash := writeStickerTestImage(t, src, "big.gif", 800, 800)
	if got := stickerSendPath(animated, gifHash, 160); got != animated {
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
	if got := stickerSendPath(apng, apngHash, 160); got != apng {
		t.Fatalf("apng resized: %q", got)
	}
	broken := filepath.Join(src, "broken.png")
	if err := os.WriteFile(broken, []byte("not an image"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := stickerSendPath(broken, "", 160); got != broken {
		t.Fatalf("undecodable sticker changed: %q", got)
	}
	if got := stickerSendPath(filepath.Join(src, "missing.png"), "", 160); got != filepath.Join(src, "missing.png") {
		t.Fatalf("missing sticker changed: %q", got)
	}
}

func TestStickerSendJPEGResizesToLosslessPNG(t *testing.T) {
	t.Setenv("DIANA_HISTORY_MEDIA_DIR", t.TempDir())
	photo, photoHash := writeStickerTestImage(t, t.TempDir(), "photo.jpg", 1440, 900)
	got := stickerSendPath(photo, photoHash, 160)
	if !strings.HasSuffix(got, photoHash+"-160.png") {
		t.Fatalf("jpeg send path = %q", got)
	}
	file, err := os.Open(got)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if config, format, err := image.DecodeConfig(file); err != nil || format != "png" || config.Width != 160 || config.Height != 100 {
		t.Fatalf("jpeg resized = %+v %q %v", config, format, err)
	}
}

// 只编码直接缩图的像素，不附加原图数据或做二次像素处理。
func TestStickerResizesDirectlyWithoutPostprocessing(t *testing.T) {
	src := image.NewNRGBA(image.Rect(0, 0, 480, 240))
	for y := 0; y < 240; y++ {
		for x := 0; x < 480; x++ {
			v := uint8(180)
			if x%15 < 4 {
				v = 60
			}
			src.SetNRGBA(x, y, color.NRGBA{R: v, G: v, B: v, A: 255})
		}
	}
	var original bytes.Buffer
	if err := png.Encode(&original, src); err != nil {
		t.Fatal(err)
	}
	body, err := resizeStickerForSend(original.Bytes(), 160)
	if err != nil {
		t.Fatal(err)
	}
	want := image.NewNRGBA(image.Rect(0, 0, 160, 80))
	stickerLanczos3.Scale(want, want.Bounds(), src, src.Bounds(), draw.Src, nil)
	var expected bytes.Buffer
	if err := png.Encode(&expected, want); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(body, expected.Bytes()) {
		t.Fatal("sticker differs from the direct PNG thumbnail")
	}
}

// 发送缩图后，聊天记录仍指回原图，哈希不变。
func TestStickerSendVariantForQQOfficial(t *testing.T) {
	t.Setenv("DIANA_HISTORY_MEDIA_DIR", t.TempDir())
	path, hash := writeStickerTestImage(t, t.TempDir(), "big.png", 1000, 800)
	send := stickerSendPath(path, hash, 160)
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
	if history := outgoingSegmentsForHistory(plain); history[0].Data["cached_file"] != "" {
		t.Fatalf("unresized sticker history = %#v", history[0].Data)
	}
}

func TestQQOfficialStickerDefaultsTo150AndRespectsOverrides(t *testing.T) {
	specs := NewStickerPlugin().Manifest().Settings
	defaults := effectivePluginSettings(specs, nil)
	if defaults[stickerSettingQQOfficialShrink] != true {
		t.Fatalf("shrink default = %v", defaults[stickerSettingQQOfficialShrink])
	}
	path, hash := writeStickerTestImage(t, t.TempDir(), "sticker.jpg", 720, 720)
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name     string
		settings SettingValues
		wantEdge int // 0 表示原文件
	}{
		{"no settings", nil, 150},
		{"default", defaults, 150},
		{"saved size only", SettingValues{stickerSettingQQOfficialLongEdge: 120}, 120},
		{"off", effectivePluginSettings(specs, SettingValues{stickerSettingQQOfficialShrink: false}), 0},
		{"saved size", effectivePluginSettings(specs, SettingValues{stickerSettingQQOfficialShrink: true, stickerSettingQQOfficialLongEdge: 160}), 160},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("DIANA_HISTORY_MEDIA_DIR", t.TempDir())
			api := newQQFakeAPI(t)
			runtime := NewRuntime(BotConfig{Platform: PlatformQQOfficial}, api.channel(), NewPluginManager(), nil, nil, nil, nil)
			event := MessageEvent{Platform: PlatformQQOfficial, Kind: EventKindPrivate, UserID: "U", MessageID: "in1"}
			tool := newDianaStickerTool(runtime, event, tc.settings)
			if reason, err := tool.deliver(t.Context(), stickerCandidate{Path: path, Hash: hash}); err != nil || reason != "" {
				t.Fatalf("deliver: reason=%q err=%v", reason, err)
			}
			if len(api.messages) != 1 || api.messages[0]["msg_type"] != float64(7) {
				t.Fatalf("expected a single media message, got %#v", api.messages)
			}
			if tc.wantEdge == 0 {
				if !bytes.Equal(api.put, original) {
					t.Fatal("original sticker changed before upload")
				}
				return
			}
			cfg, format, err := image.DecodeConfig(bytes.NewReader(api.put))
			if err != nil || format != "png" || cfg.Width != tc.wantEdge || cfg.Height != tc.wantEdge {
				t.Fatalf("thumbnail = %+v %q %v", cfg, format, err)
			}
		})
	}
}

// 长边可在设置里改，缓存按尺寸分开存；设成 0 不缩。
func TestStickerSendPathHonorsConfiguredLongEdge(t *testing.T) {
	t.Setenv("DIANA_HISTORY_MEDIA_DIR", t.TempDir())
	path, hash := writeStickerTestImage(t, t.TempDir(), "big.png", 600, 300)
	got := stickerSendPath(path, hash, 300)
	if !strings.HasSuffix(got, hash+"-300.png") {
		t.Fatalf("send path = %q", got)
	}
	file, err := os.Open(got)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if config, _, err := image.DecodeConfig(file); err != nil || config.Width != 300 || config.Height != 150 {
		t.Fatalf("resized = %+v %v", config, err)
	}
	if other := stickerSendPath(path, hash, 160); other == got || !strings.HasSuffix(other, hash+"-160.png") {
		t.Fatalf("160 variant = %q", other)
	}
	if same := stickerSendPath(path, hash, 0); same != path {
		t.Fatalf("zero limit resized: %q", same)
	}
}
