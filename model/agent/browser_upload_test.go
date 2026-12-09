// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package agent

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
)

// fixedChatImages 是测试用的聊天取图：每次都给同一张图，或者同一个错误。
type fixedChatImages struct {
	image ChatImage
	err   error
	asked *[]string
}

func (f fixedChatImages) ChatImage(_ context.Context, messageID string, index int) (ChatImage, error) {
	if f.asked != nil {
		*f.asked = append(*f.asked, messageID)
	}
	if f.err != nil {
		return ChatImage{}, f.err
	}
	return f.image, nil
}

// 1x1 的 PNG 文件头，DetectContentType 认得出 image/png。
var tinyPNG = []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00\x00\x00\x01\x00\x00\x00\x01\x08\x06\x00\x00\x00\x1f\x15\xc4\x89")

func TestBrowserUploadRegisteredOnlyWithChatImages(t *testing.T) {
	without := NewToolRegistry()
	without.RegisterBrowserTools(t.TempDir(), Config{}.WithDefaults())
	if _, ok := without.Get("browser_upload"); ok {
		t.Fatal("没有取图来源时不该登记 browser_upload")
	}

	with := NewToolRegistry()
	with.RegisterBrowserTools(t.TempDir(), Config{ChatImages: fixedChatImages{}}.WithDefaults())
	if _, ok := with.Get("browser_upload"); !ok {
		t.Fatal("有取图来源时应登记 browser_upload")
	}

	disabled := NewToolRegistry()
	disabled.RegisterBrowserTools(t.TempDir(), Config{ChatImages: fixedChatImages{}, BrowserOperationDisabled: true}.WithDefaults())
	if _, ok := disabled.Get("browser_upload"); ok {
		t.Fatal("浏览器操作停用时不该登记 browser_upload")
	}
}

// 群友的沙箱和个人浏览器也要有：以图搜图正是群友会让机器人做的事。
func TestBrowserUploadRegisteredForPersonalAndSandbox(t *testing.T) {
	for name, personal := range map[string]PersonalBrowserBridge{
		"personal": &personalBrowserStub{},
		"sandbox":  &sandboxBrowserStub{},
	} {
		registry := NewToolRegistry()
		registry.RegisterBrowserTools(t.TempDir(), Config{ChatImages: fixedChatImages{}, PersonalBrowser: personal}.WithDefaults())
		tool, ok := registry.Get("browser_upload")
		if !ok {
			t.Fatalf("%s: 没有登记 browser_upload", name)
		}
		upload, ok := tool.(*BrowserUploadTool)
		if !ok {
			t.Fatalf("%s: browser_upload is %T", name, tool)
		}
		_, hasIndex := upload.InputSchema()["properties"].(map[string]any)["index"]
		if hasIndex != (name == "sandbox") {
			t.Fatalf("%s: index 参数只在沙箱里有（元素编号只有沙箱给），got %v", name, hasIndex)
		}
	}
}

func TestBrowserFamilyHasUploadAction(t *testing.T) {
	for _, member := range BrowserToolFamily().Members {
		if member.Action == "upload" && member.Tool == "browser_upload" {
			return
		}
	}
	t.Fatal("browser 工具族里没有 upload 动作")
}

// 取图、校验都在连浏览器之前：图不对就别去碰页面。
func TestBrowserUploadRejectsBeforeTouchingBrowser(t *testing.T) {
	cases := []struct {
		name   string
		images ChatImageSource
		want   string
	}{
		{"no source", nil, "拿不到聊天图片"},
		{"lookup error", fixedChatImages{err: errors.New("当前会话里找不到消息 m_x")}, "找不到消息"},
		{"empty", fixedChatImages{image: ChatImage{}}, "空的"},
		{"not image", fixedChatImages{image: ChatImage{Data: []byte("plain text, not a picture")}}, "不是图片"},
		{"too large", fixedChatImages{image: ChatImage{Data: append(append([]byte{}, tinyPNG...), bytes.Repeat([]byte{0}, browserUploadMaxBytes)...)}}, "上传上限"},
	}
	for _, tc := range cases {
		// cdpURL 指向一个不存在的端口：真去连了会报连接错误，而不是这里期望的原因。
		tool := &BrowserUploadTool{base: browserToolBase{cdpURL: "http://127.0.0.1:1", session: &browserSession{}, tabs: newBrowserTabRegistry()}, images: tc.images}
		_, err := tool.Run(context.Background(), map[string]any{"message_id": "m_x"})
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%s: err = %v, want contains %q", tc.name, err, tc.want)
		}
	}
}

func TestBrowserUploadPassesMessageAndIndex(t *testing.T) {
	var asked []string
	tool := &BrowserUploadTool{base: browserToolBase{cdpURL: "http://127.0.0.1:1", session: &browserSession{}, tabs: newBrowserTabRegistry()}, images: fixedChatImages{err: errors.New("stop"), asked: &asked}}
	_, _ = tool.Run(context.Background(), map[string]any{"message_id": "m_abc", "image_index": 2})
	if len(asked) != 1 || asked[0] != "m_abc" {
		t.Fatalf("asked = %v", asked)
	}
}

func TestBrowserUploadScriptCarriesImage(t *testing.T) {
	script := browserUploadScript(browserUploadTarget{Selector: "#drop"}, tinyPNG, "image/png")
	for _, want := range []string{`"selector":"#drop"`, `"mime":"image/png"`, `"name":"image.png"`, "DataTransfer", `"drop"`} {
		if !strings.Contains(script, want) {
			t.Fatalf("script missing %q", want)
		}
	}
	if got := browserUploadExtension("image/jpeg"); got != ".jpg" {
		t.Fatalf("jpeg ext = %q", got)
	}
}
