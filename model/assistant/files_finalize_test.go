// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/SuInk/diana/model/agent"
	"github.com/SuInk/diana/model/llm"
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

	// 安装包、可执行文件不再按扩展名拦截。
	if got, err := rt.prepareFinalizeFiles(context.Background(), event, true, []agent.FinalizeFile{
		{Path: "out/bad.exe"},
	}); err != nil || len(got.documents) != 1 || got.documents[0].name != "bad.exe" {
		t.Fatalf("exe should be sent as document, got %+v err=%v", got.documents, err)
	} else if got.documents[0].data != nil || got.documents[0].path == "" {
		t.Fatalf("owner host file should pass through by path, got %+v", got.documents[0])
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
	prepared, err := rt.prepareFinalizeFiles(context.Background(), event, true, []agent.FinalizeFile{
		{Path: "out/a.png"},
		{Path: "out/b.png"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := rt.deliverPreparedFinalizeFiles(context.Background(), event, prepared); err != nil {
		t.Fatal(err)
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

type groupPhotoProvider struct {
	capturingLLMProvider
	paths     []string
	attempts  int
	filesOnly bool
}

func (p *groupPhotoProvider) Generate(ctx context.Context, req llm.GenerateRequest) (*llm.GenerateResponse, error) {
	for _, tool := range req.Tools {
		if tool.Name != "send" {
			continue
		}
		path := p.paths[min(p.attempts, len(p.paths)-1)]
		p.attempts++
		args := map[string]any{"files": []any{map[string]any{"as": "photo", "path": path}}}
		if !p.filesOnly {
			args["messages"] = []any{"这张图给你"}
		}
		return &llm.GenerateResponse{ToolCalls: []llm.ToolCall{{ID: fmt.Sprint(p.attempts), Name: "send", Arguments: args}}}, nil
	}
	return p.capturingLLMProvider.Generate(ctx, req)
}

func TestGroupToolPhotoDelivery(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell fixture")
	}
	withFastSendTiming(t)
	for _, box := range []bool{false, true} {
		t.Run(fmt.Sprintf("box=%v", box), func(t *testing.T) {
			t.Setenv("APP_DB_PATH", filepath.Join(t.TempDir(), "diana.db"))
			if box {
				forceBoxStore(t, t.TempDir())
			} else {
				forceBox(t, false)
			}
			cfg := BotConfig{ID: "bot", BotAccount: "42", Platform: PlatformOneBotV11, OwnerID: "99999", AgentEnabled: true, AgentMode: AgentModeStandard, AgentBoxAccess: BoxAccessOwner}.WithDefaults()
			event := MessageEvent{Kind: EventKindGroup, Platform: cfg.Platform, GroupID: "12345", SelfID: "42", UserID: cfg.OwnerID, MessageID: "11112", RawMessage: "给我找张图", ToMe: true}
			const name = "downloads/iidx-pro-example.png"
			p := &groupPhotoProvider{paths: []string{"downloads/wrong.png", name}}
			ch := &recordingChannel{}
			r := NewRuntime(cfg, ch, NewDefaultPluginManager(), nil, nil, nil, func() (LLMProvider, error) { return p, nil })
			defer r.closeAgentRegistryCache()
			r.SetLocalMediaSharer(&recordingLocalMediaSharer{url: "http://127.0.0.1:18080/media/token"})
			ctx := context.Background()
			root := t.TempDir()
			if err := os.MkdirAll(AgentWorkspaceDir(), 0700); err != nil {
				t.Fatal(err)
			}
			png := testTinyPNG(t)
			if err := os.WriteFile(filepath.Join(root, "fixture.png"), png, 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, "draw.sh"), []byte("set -e\nmkdir -p downloads\ncp \"$1\" \"$2\"\necho \"$2\"\n"), 0600); err != nil {
				t.Fatal(err)
			}
			script := agent.NewPluginScriptTool("photo", root, agent.Config{WorkDir: AgentWorkspaceDir(), CommandSandbox: agent.CommandSandboxOff}, map[string]agent.PluginScript{"draw": {Command: "sh", Entry: "draw.sh", Args: []string{filepath.Join(root, "fixture.png"), name}}})
			if _, err := script.Run(r.withGroupImageGrants(ctx, event), map[string]any{"script": "draw"}); err != nil {
				t.Fatal(err)
			}
			event.UserID = "10002"
			if r.relationshipPolicy(ctx, event).Manages() {
				t.Fatal("expected ordinary member")
			}
			if _, err := r.replyTo(ctx, event, event.RawMessage); err != nil {
				t.Fatal(err)
			}
			sent := ch.sentSnapshot()
			if p.attempts != 2 || len(sent) != 2 || sent[0].Text == "" || len(sent[1].ImageURLs) != 1 {
				t.Fatalf("attempts=%d sent=%+v", p.attempts, sent)
			}
			p.filesOnly = true
			event.MessageID = "next"
			if _, err := r.replyTo(ctx, event, event.RawMessage); err != nil {
				t.Fatal(err)
			}
			if sent = ch.sentSnapshot(); len(sent) != 3 || len(sent[2].ImageURLs) != 1 {
				t.Fatalf("files-only: %+v", sent)
			}
			other := event
			other.GroupID = "999"
			if _, err := r.replyTo(ctx, other, event.RawMessage); err == nil || len(ch.sentSnapshot()) != 3 {
				t.Fatalf("other group: %v", err)
			}
			if err := os.WriteFile(filepath.Join(AgentWorkspaceDir(), name), workspaceTestPNG(t, 9, 9), 0600); err != nil {
				t.Fatal(err)
			}
			p.filesOnly = false
			if _, err := r.replyTo(ctx, event, event.RawMessage); err == nil || len(ch.sentSnapshot()) != 3 {
				t.Fatalf("changed file: %v", err)
			}
		})
	}
}

func TestReplyAttachmentShareFailureStopsText(t *testing.T) {
	t.Setenv("APP_DB_PATH", filepath.Join(t.TempDir(), "diana.db"))
	r := NewRuntime(BotConfig{Platform: PlatformOneBotV11}, &recordingChannel{}, NewPluginManager(), nil, nil, nil, nil)
	event := MessageEvent{Kind: EventKindGroup, Platform: PlatformOneBotV11, GroupID: "123"}
	prepared := preparedFinalizeFiles{photos: []preparedFinalizePhoto{{name: "picture.png", data: testTinyPNG(t), mediaType: "image/png"}}}
	sent := false
	err := r.deliverReplyWithFiles(context.Background(), event, prepared, func() error { sent = true; return nil })
	if !errors.Is(err, errReplyAttachment) || sent {
		t.Fatalf("sent=%v err=%v", sent, err)
	}
}

func TestReplyAttachmentPlatformErrorReported(t *testing.T) {
	t.Setenv("APP_DB_PATH", filepath.Join(t.TempDir(), "diana.db"))
	withFastSendTiming(t)
	ch := &failNthSendChannel{recordingChannel: &recordingChannel{}, failAt: 2}
	r := NewRuntime(BotConfig{Platform: PlatformOneBotV11}, ch, NewPluginManager(), nil, nil, nil, nil)
	r.SetLocalMediaSharer(&recordingLocalMediaSharer{url: "http://127.0.0.1:18080/media/token"})
	event := MessageEvent{Kind: EventKindGroup, Platform: PlatformOneBotV11, GroupID: "123"}
	prepared := preparedFinalizeFiles{photos: []preparedFinalizePhoto{{name: "picture.png", data: testTinyPNG(t), mediaType: "image/png"}}}
	ctx := context.Background()
	err := r.deliverReplyWithFiles(ctx, event, prepared, func() error {
		return r.sendOutgoing(ctx, event, routeOutgoingToEvent(event, OutgoingMessage{Text: "进步图"}))
	})
	if !errors.Is(err, errReplyAttachment) || len(ch.sentSnapshot()) != 1 || ch.calls != 2 {
		t.Fatalf("calls=%v err=%v", ch.calls, err)
	}
}

// send(files=[{message_id}]) 直接发出聊天记录里的原图，不经工作区；别的群的消息取不到。
func TestPrepareFinalizeFilesFromMessageID(t *testing.T) {
	t.Setenv("APP_DB_PATH", filepath.Join(t.TempDir(), "diana.db"))
	photo := testTinyPNG(t)
	photoPath := filepath.Join(t.TempDir(), "cached.image")
	if err := os.WriteFile(photoPath, photo, 0o600); err != nil {
		t.Fatal(err)
	}
	rt := NewRuntime(BotConfig{OwnerID: "owner", AgentMode: AgentModeStandard}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	rt.remember(MessageEvent{
		Kind: EventKindGroup, GroupID: "group-1", UserID: "user-1", MessageID: "chart",
		Segments: []MessageSegment{{Type: "image", Data: map[string]string{"cached_file": photoPath}}},
	})
	rt.remember(MessageEvent{
		Kind: EventKindGroup, GroupID: "group-2", UserID: "user-1", MessageID: "other-group",
		Segments: []MessageSegment{{Type: "image", Data: map[string]string{"cached_file": photoPath}}},
	})
	event := MessageEvent{Kind: EventKindGroup, GroupID: "group-1", UserID: "user-2", MessageID: "ask"}
	prepared, err := rt.prepareFinalizeFiles(context.Background(), event, false, []agent.FinalizeFile{{MessageID: "chart"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(prepared.photos) != 1 || !bytes.Equal(prepared.photos[0].data, photo) || !strings.HasSuffix(prepared.photos[0].name, ".png") {
		t.Fatalf("原图没按图片发出: %+v", prepared)
	}
	if _, err := rt.prepareFinalizeFiles(context.Background(), event, false, []agent.FinalizeFile{{MessageID: "other-group"}}); err == nil {
		t.Fatal("别的群的消息不应能发出")
	}
}
