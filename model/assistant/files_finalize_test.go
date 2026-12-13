// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SuInk/diana/model/agent"
)

func testTinyPNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 4, 4))
	img.Set(0, 0, color.RGBA{R: 255, G: 100, B: 50, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestPrepareFinalizeFilesAutoPhotoDocumentAndValidation(t *testing.T) {
	t.Setenv("APP_DB_PATH", filepath.Join(t.TempDir(), "diana.db"))
	workDir := AgentWorkspaceDir()

	pngBytes := testTinyPNG(t)
	if err := os.MkdirAll(filepath.Join(workDir, "out"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workDir, "out", "chart.png"), pngBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workDir, "out", "fix.patch"), []byte("diff --git a/a b/a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workDir, "out", "bad.exe"), []byte("MZ"), 0o644); err != nil {
		t.Fatal(err)
	}

	rt := NewRuntime(BotConfig{BotAccount: "42", Platform: PlatformTelegram}, &concurrentRecordingChannel{}, NewPluginManager(), nil, nil, nil, nil)
	event := MessageEvent{Platform: PlatformTelegram, Kind: EventKindGroup, GroupID: "g1", UserID: "10001"}

	// auto 模式：PNG 自动走 photo，.patch 自动走 document；显式 document 把 PNG 当原文件发。
	prepared, err := rt.prepareFinalizeFiles(context.Background(), event, true, []agent.FinalizeFile{
		{Path: "out/chart.png"},
		{Path: "out/fix.patch"},
		{Path: "out/chart.png", As: "document"},
	})
	if err != nil {
		t.Fatalf("prepareFinalizeFiles failed: %v", err)
	}
	if len(prepared.photos) != 1 || prepared.photos[0].name != "chart.png" {
		t.Fatalf("photos = %+v, want 1 chart.png", prepared.photos)
	}
	if len(prepared.documents) != 2 || prepared.documents[0].name != "fix.patch" || prepared.documents[1].name != "chart.png" {
		t.Fatalf("documents = %+v, want fix.patch + chart.png", prepared.documents)
	}

	// as=photo 传非图片文件必须被拦截。
	if _, err := rt.prepareFinalizeFiles(context.Background(), event, true, []agent.FinalizeFile{
		{Path: "out/fix.patch", As: "photo"},
	}); err == nil || !strings.Contains(err.Error(), "不是图片") {
		t.Fatalf("expected non-image photo error, got: %v", err)
	}

	// 可执行文件被拦。
	if _, err := rt.prepareFinalizeFiles(context.Background(), event, true, []agent.FinalizeFile{
		{Path: "out/bad.exe"},
	}); err == nil || !strings.Contains(err.Error(), "可执行") {
		t.Fatalf("expected blocked exe error, got: %v", err)
	}

	// 非主人不能直接读取未经本群授权的宿主机工作区文件。
	if _, err := rt.prepareFinalizeFiles(context.Background(), event, false, []agent.FinalizeFile{
		{Path: "out/fix.patch"},
	}); err == nil {
		t.Fatal("non-owner should not read ungranted host workspace file")
	}
}

func TestDeliverPreparedFinalizeFilesAndMidTurnPreflight(t *testing.T) {
	t.Setenv("APP_DB_PATH", filepath.Join(t.TempDir(), "diana.db"))
	workDir := AgentWorkspaceDir()

	pngBytes := testTinyPNG(t)
	if err := os.MkdirAll(filepath.Join(workDir, "out"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workDir, "out", "a.png"), pngBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workDir, "out", "b.png"), pngBytes, 0o644); err != nil {
		t.Fatal(err)
	}

	ch := &concurrentRecordingChannel{}
	cfg := DefaultBotConfig()
	cfg.BotAccount = "42"
	cfg.Platform = PlatformTelegram
	rt := NewRuntime(cfg, ch, NewPluginManager(), nil, nil, nil, nil)
	event := MessageEvent{Platform: PlatformTelegram, Kind: EventKindGroup, GroupID: "-10020001", UserID: "10001"}

	// 多张图片合在一条 OutgoingMessage{ImageURLs: [...]} 发出。
	if !rt.sendFinalizeFiles(context.Background(), event, true, []agent.FinalizeFile{
		{Path: "out/a.png"},
		{Path: "out/b.png"},
	}) {
		t.Fatal("expected sendFinalizeFiles to deliver images")
	}
	msgs := ch.messages()
	if len(msgs) != 1 || len(msgs[0].ImageURLs) != 2 {
		t.Fatalf("expected 1 batched message with 2 images, got: %+v", msgs)
	}

	// 中途 send 若 files 里有不存在的文件，必须在发送文字前就 preflight 失败，不发出半截文字。
	beforeCount := len(ch.messages())
	ctx, _ := withFinalizeReaction(context.Background(), false)
	midSend := rt.makeMidTurnSendFunc(ctx, cfg, event, true, nil)
	if _, err := midSend(ctx, agent.MidTurnSendInput{
		Text:          "马上发你",
		FinalizeFiles: []agent.FinalizeFile{{Path: "out/missing.png"}},
	}); err == nil {
		t.Fatal("expected mid-turn send to fail on missing file")
	}
	if len(ch.messages()) != beforeCount {
		t.Fatalf("preflight failure must not send partial text, got %d new messages", len(ch.messages())-beforeCount)
	}
}
