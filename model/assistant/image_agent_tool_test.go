// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SuInk/diana/model/agent"
	"github.com/SuInk/diana/model/llm"
)

func TestDianaImageAgentToolGeneratesFromResolvedPrompt(t *testing.T) {
	var submittedPrompt, submittedSize string
	announced := newImageAnnouncementGate(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/media" {
			writeTestPNG(w)
			return
		}
		announced.wait()
		if r.URL.Path != "/v1/images/generations" {
			t.Fatalf("path = %q", r.URL.Path)
		}
		var body struct {
			Prompt string `json:"prompt"`
			Size   string `json:"size"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		submittedPrompt, submittedSize = body.Prompt, body.Size
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"b64_json":"c2VhcmNoLWRlcml2ZWQtaW1hZ2U="}]}`))
	}))
	defer server.Close()

	store := &stubLLMProfileStore{set: llm.NewProfileSet(llm.ProviderConfig{
		Provider:   llm.ProviderOpenAICompatible,
		APIKey:     "secret",
		BaseURL:    server.URL + "/v1",
		Model:      "gpt-test",
		ImageModel: "gpt-image-2",
	})}
	channel := &recordingChannel{apiResponses: map[string]map[string]any{
		"get_group_info": {
			"group_id":   "20005",
			"group_name": "测试群",
		},
		"get_group_member_info": {
			"group_id": "20005",
			"user_id":  "10001",
			"nickname": "Alice",
		},
	}}
	runtime := NewRuntime(BotConfig{}, channel, NewPluginManager(), store, nil, nil, nil)
	mediaCache := mediaStore(t)
	runtime.SetMediaStore(mediaCache)
	sharer := &recordingLocalMediaSharer{url: server.URL + "/media"}
	runtime.SetLocalMediaSharer(sharer)
	logs := &captureAppLogs{}
	runtime.SetAppLogWriter(logs)
	event := MessageEvent{Kind: EventKindGroup, GroupID: "20005", UserID: "10001", MessageID: "agent-image"}
	policy := RelationshipPolicyFor(UserMemoryProfile{Favorability: 20, MessageCount: 10}, "owner", event.UserID)
	tool := newDianaImageTool(context.Background(), runtime, event, policy)

	raw, err := tool.Run(context.Background(), map[string]any{
		"prompt":  "官方检索结果确认主色为靛蓝 #4B0082 与金色 #FFD700；据此创作一张平面海报。",
		"caption": "按检索结果画好了。",
		"aspect":  "portrait",
	})
	announced.open()
	if err != nil {
		t.Fatal(err)
	}
	var queued dianaImageToolResult
	if err := json.Unmarshal([]byte(raw), &queued); err != nil {
		t.Fatalf("queued result = %q: %v", raw, err)
	}
	if !queued.OK || !queued.Queued || !strings.HasPrefix(queued.TaskID, "img-") || queued.Action != "generate" {
		t.Fatalf("queued result = %#v", queued)
	}
	// 只有 queued 的话，模型会当成已经交图，收尾按钮给出「好可爱」「再来一张」。
	if queued.PendingNote != imagePendingNote {
		t.Fatalf("pending_note = %q", queued.PendingNote)
	}
	if _, ok := tool.(agent.TerminalResultTool); ok {
		t.Fatal("image must let the agent continue to its final text reply")
	}
	waitForCondition(t, 2*time.Second, func() bool {
		return runtime.activeSubagentTaskCount() == 0
	})
	// 生图只交模型写的 prompt：群名、群号、成员号码和头像链接对图片模型没用，
	// 以前那段「不要在图片中加入文字」还会压掉 prompt 里明确要写的字。
	if submittedPrompt != "官方检索结果确认主色为靛蓝 #4B0082 与金色 #FFD700；据此创作一张平面海报。" {
		t.Fatalf("submitted prompt = %q", submittedPrompt)
	}
	if submittedSize != "1024x1536" {
		t.Fatalf("portrait size = %q", submittedSize)
	}
	sharedPaths := sharer.pathsSnapshot()
	if len(sharedPaths) != 1 {
		t.Fatalf("shared paths = %#v", sharedPaths)
	}
	if !strings.HasPrefix(sharedPaths[0], filepath.Join(mediaCache.Dir(), "objects")+string(filepath.Separator)) {
		t.Fatalf("generated image did not use media cache: %q", sharedPaths[0])
	}
	data, err := os.ReadFile(sharedPaths[0])
	if err != nil || string(data) != "search-derived-image" {
		t.Fatalf("shared image = %q, err = %v", data, err)
	}
	// 第一条是运行时替模型发的「开始处理」，之后是图片结果。开场白以前留给模型
	// 自己在 final 里写，写不写、写成什么样都不保证。图片和说明分两条发，先图后字。
	sent := channel.sentSnapshot()
	if len(sent) != 3 {
		t.Fatalf("sent = %#v", sent)
	}
	if !strings.Contains(sent[0].Text, "开始生成图片") || strings.Contains(sent[0].Text, "任务编号") {
		t.Fatalf("start announcement = %#v", sent[0])
	}
	if sent[1].Text != "" || len(sent[1].ImageURLs) != 1 || sent[1].ImageURLs[0] != sharer.url {
		t.Fatalf("image = %#v", sent[1])
	}
	if sent[2].Text != "按检索结果画好了。" || len(sent[2].ImageURLs) != 0 {
		t.Fatalf("caption = %#v", sent[2])
	}
	var loggedPrompt string
	imageLogFound := false
	entries := logs.entriesSnapshot()
	for _, entry := range entries {
		if entry.Action == "image_generate" {
			loggedPrompt, _ = entry.Metadata["prompt"].(string)
			imageLogFound = true
			break
		}
	}
	if !imageLogFound {
		t.Fatalf("logs = %#v", entries)
	}
	if loggedPrompt != submittedPrompt {
		t.Fatalf("logged prompt = %q", loggedPrompt)
	}
}

func TestDianaImageAgentToolEnforcesRelationshipPermissions(t *testing.T) {
	initial := RelationshipPolicyFor(UserMemoryProfile{}, "owner", "user")
	if !initial.allowedAgentToolNames()[dianaImageToolName] {
		t.Fatalf("initial allowlist hid permission-checked image tool: %#v", initial.allowedAgentToolNames())
	}
	runtime := NewRuntime(BotConfig{}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	tool := newDianaImageTool(context.Background(), runtime, MessageEvent{UserID: "user"}, initial)
	for _, operation := range []string{"generate", "edit"} {
		_, err := tool.Run(context.Background(), map[string]any{
			"operation": operation,
			"prompt":    "测试",
		})
		if err == nil || strings.Contains(err.Error(), "好感度不足") {
			t.Fatalf("%s error = %v", operation, err)
		}
	}
	hostile := RelationshipPolicyFor(UserMemoryProfile{Favorability: -20}, "owner", "user")
	if !hostile.allowedAgentToolNames()[dianaImageToolName] {
		t.Fatalf("hostile allowlist hid permission-checked image tool: %#v", hostile.allowedAgentToolNames())
	}
}

// 用户只说了「生成图片」，模型没有别的可回时，开场白就是这一轮的回复——
// 而不是「我这边没有生成有效回复」，更不是一条都不发。
func TestImageAnnouncementBecomesReplyWhenModelSaysNothing(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/media" {
			writeTestPNG(w)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"b64_json":"YWdlbnQtaW1hZ2U="}]}`))
	}))
	defer server.Close()

	provider := &sequenceLLMProvider{replies: []string{
		`tool_calls:[{"id":"exec-1","name":"tools_execute","arguments":{"name":"image","input":{"operation":"generate","prompt":"一只在窗台上打盹的猫"}}}]`,
		`<silent/>`,
	}}
	store := &stubLLMProfileStore{set: llm.NewProfileSet(llm.ProviderConfig{
		Provider:   llm.ProviderOpenAICompatible,
		APIKey:     "secret",
		BaseURL:    server.URL + "/v1",
		Model:      "gpt-test",
		ImageModel: "gpt-image-2",
	})}
	channel := &recordingChannel{}
	runtime := NewRuntime(BotConfig{
		OwnerID:      "owner",
		AgentEnabled: true,
	}, channel, NewPluginManager(), store, nil, nil, func() (LLMProvider, error) {
		return provider, nil
	})
	runtime.SetMediaStore(mediaStore(t))
	runtime.SetLocalMediaSharer(&recordingLocalMediaSharer{url: server.URL + "/media"})
	event := MessageEvent{
		Kind:       EventKindPrivate,
		UserID:     "owner",
		MessageID:  "image-only",
		RawMessage: "生成图片",
		Segments:   []MessageSegment{{Type: "text", Data: map[string]string{"text": "生成图片"}}},
	}

	reply, err := runtime.replyTo(context.Background(), event, event.RawMessage)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(reply, "开始生成图片") {
		t.Fatalf("reply = %q", reply)
	}
	waitForCondition(t, 2*time.Second, func() bool {
		return runtime.activeSubagentTaskCount() == 0
	})
	sent := channel.sentSnapshot()
	texts := 0
	for _, message := range sent {
		if len(message.ImageURLs) == 0 {
			texts++
		}
	}
	if texts != 1 {
		t.Fatalf("发图前的文字应当恰好一条: %#v", sent)
	}
}

func TestRuntimeAgentSearchesBeforeGeneratingImage(t *testing.T) {
	var submittedPrompt string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/media" {
			writeTestPNG(w)
			return
		}
		if r.URL.Path != "/v1/images/generations" {
			t.Fatalf("path = %q", r.URL.Path)
		}
		var body struct {
			Prompt string `json:"prompt"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		submittedPrompt = body.Prompt
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"b64_json":"YWdlbnQtaW1hZ2U="}]}`))
	}))
	defer server.Close()

	search := &recordingAgentSearchTool{result: "检索确认：官方资料使用靛蓝 #4B0082 与金色 #FFD700。"}
	plugins := NewPluginManager(&agentImageSearchPlugin{tool: search})
	provider := &sequenceLLMProvider{replies: []string{
		`tool_calls:[{"id":"s1","name":"search","arguments":{"action":"web","query":"官方主题配色"}}]`,
		`tool_calls:[{"id":"exec-2","name":"tools_execute","arguments":{"name":"image","input":{"operation":"generate","prompt":"根据已核验的官方资料创作平面海报，主色严格使用靛蓝 #4B0082 与金色 #FFD700，简洁几何构图，不添加文字。","caption":"按查到的官方配色画好了。"}}}]`,
		`文字说明先发给你，图片完成后会自动补上。`,
	}}
	store := &stubLLMProfileStore{set: llm.NewProfileSet(llm.ProviderConfig{
		Provider:   llm.ProviderOpenAICompatible,
		APIKey:     "secret",
		BaseURL:    server.URL + "/v1",
		Model:      "gpt-test",
		ImageModel: "gpt-image-2",
	})}
	channel := &recordingChannel{}
	runtime := NewRuntime(BotConfig{
		OwnerID:      "owner",
		AgentEnabled: true,
		// 序列模型按精确次数喂回复，发送前审核的额外往返与本断言无关，关掉。
		ReplySafetyMasterEnabled: boolPointer(false),
	}, channel, plugins, store, nil, nil, func() (LLMProvider, error) {
		return provider, nil
	})
	mediaCache := mediaStore(t)
	runtime.SetMediaStore(mediaCache)
	sharer := &recordingLocalMediaSharer{url: server.URL + "/media"}
	runtime.SetLocalMediaSharer(sharer)
	logs := &captureAppLogs{}
	runtime.SetAppLogWriter(logs)
	event := MessageEvent{
		Kind:       EventKindPrivate,
		UserID:     "owner",
		MessageID:  "search-then-image",
		RawMessage: "先搜索官方主题配色，核验后根据结果生成一张海报",
		Segments:   []MessageSegment{{Type: "text", Data: map[string]string{"text": "先搜索官方主题配色，核验后根据结果生成一张海报"}}},
	}

	reply, err := runtime.replyTo(context.Background(), event, event.RawMessage)
	if err != nil {
		t.Fatal(err)
	}
	waitForCondition(t, 2*time.Second, func() bool {
		return runtime.activeSubagentTaskCount() == 0
	})
	if search.calls != 1 {
		t.Fatalf("search calls = %d", search.calls)
	}
	requests := provider.requestsSnapshot()
	if len(requests) != 3 {
		t.Fatalf("provider requests = %d", len(requests))
	}
	if !requestMessagesContain(requests[1].Messages, search.result) {
		t.Fatalf("primary follow-up did not receive search result: %#v", requests[1].Messages)
	}
	if !strings.Contains(submittedPrompt, "#4B0082") || !strings.Contains(submittedPrompt, "#FFD700") {
		t.Fatalf("submitted prompt = %q", submittedPrompt)
	}
	if reply != "文字说明先发给你，图片完成后会自动补上" {
		t.Fatalf("reply = %q", reply)
	}
	sent := channel.sentSnapshot()
	// 开工前只该有一条文字。模型自己交代了这一轮，运行时的开场白就不再补发——
	// 以前两条都发，用户连着看到两句几乎一样的话。成图的说明和图片各占一条。
	if len(sent) != 3 {
		t.Fatalf("sent = %#v", sent)
	}
	for _, message := range sent {
		if strings.Contains(message.Text, "开始生成图片") {
			t.Fatalf("模型已经说过了，不该再补一条开场白: %#v", sent)
		}
	}
	textFound := false
	captionFound := false
	imageFound := false
	for _, message := range sent {
		if message.Text == reply && len(message.ImageURLs) == 0 {
			textFound = true
		}
		if message.Text == "按查到的官方配色画好了。" && len(message.ImageURLs) == 0 {
			captionFound = true
		}
		if message.Text == "" && len(message.ImageURLs) == 1 && message.ImageURLs[0] == sharer.url {
			imageFound = true
		}
	}
	if !textFound || !captionFound || !imageFound {
		t.Fatalf("sent = %#v", sent)
	}
	sharedPaths := sharer.pathsSnapshot()
	if len(sharedPaths) != 1 {
		t.Fatalf("shared paths = %#v", sharedPaths)
	}
	if !strings.HasPrefix(sharedPaths[0], filepath.Join(mediaCache.Dir(), "objects")+string(filepath.Separator)) {
		t.Fatalf("generated image did not use media cache: %q", sharedPaths[0])
	}
	searchLogFound := false
	imageLogFound := false
	entries := logs.entriesSnapshot()
	for _, entry := range entries {
		if entry.Action == "agent_tool" && (entry.Target == "search" || entry.Target == "web_search") {
			searchLogFound = true
		}
		if entry.Action == "image_generate" {
			imageLogFound = true
		}
	}
	if !searchLogFound || !imageLogFound {
		t.Fatalf("logs = %#v", entries)
	}
}

type recordingAgentSearchTool struct {
	result string
	calls  int
}

func (t *recordingAgentSearchTool) Name() string { return "web_search" }

func (t *recordingAgentSearchTool) Description() string {
	return `测试搜索工具。input: {"query":"搜索词"}`
}

func (t *recordingAgentSearchTool) Run(context.Context, map[string]any) (string, error) {
	t.calls++
	return t.result, nil
}

type agentImageSearchPlugin struct {
	tool agent.Tool
}

func (p *agentImageSearchPlugin) Manifest() PluginManifest {
	return PluginManifest{ID: "test.agent-image-search", Name: "Agent image search test", BuiltIn: true}
}

func (p *agentImageSearchPlugin) Handle(context.Context, PluginRequest) (*PluginResponse, error) {
	return nil, nil
}

func (p *agentImageSearchPlugin) AgentTools() []agent.Tool {
	if p == nil || p.tool == nil {
		return nil
	}
	return []agent.Tool{p.tool}
}

var _ agent.Tool = (*recordingAgentSearchTool)(nil)
var _ Plugin = (*agentImageSearchPlugin)(nil)
var _ AgentToolProviderPlugin = (*agentImageSearchPlugin)(nil)

func writeTestPNG(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "image/png")
	_, _ = w.Write([]byte("\x89PNG\r\n\x1a\nmock-image"))
}

// source_mode="each" 对每张参考图各做一次编辑，产出多张一起发。以前所有参考图被
// 塞进同一次请求（语义是合成一张），「把每个人的头像都改一下」这类请求做不出来。
func TestDianaImageToolEditsEachSourceSeparately(t *testing.T) {
	var (
		editMu    sync.Mutex
		editCalls [][]string
	)
	announced := newImageAnnouncementGate(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/media" {
			writeTestPNG(w)
			return
		}
		announced.wait()
		if r.URL.Path != "/v1/images/edits" {
			t.Errorf("path = %q", r.URL.Path)
			http.Error(w, "unexpected path", http.StatusNotFound)
			return
		}
		if err := r.ParseMultipartForm(8 << 20); err != nil {
			t.Errorf("parse multipart: %v", err)
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		names := make([]string, 0, 2)
		for _, headers := range r.MultipartForm.File {
			for _, header := range headers {
				names = append(names, header.Filename)
			}
		}
		editMu.Lock()
		editCalls = append(editCalls, names)
		editMu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"b64_json":"ZWRpdGVkLWltYWdl"}]}`))
	}))
	defer server.Close()

	store := &stubLLMProfileStore{set: llm.NewProfileSet(llm.ProviderConfig{
		Provider:   llm.ProviderOpenAICompatible,
		APIKey:     "secret",
		BaseURL:    server.URL + "/v1",
		Model:      "gpt-test",
		ImageModel: "gpt-image-2",
	})}
	channel := &recordingChannel{}
	runtime := NewRuntime(BotConfig{BotAccount: "42"}, channel, NewPluginManager(), store, nil, nil, nil)
	runtime.SetMediaStore(mediaStore(t))
	runtime.SetLocalMediaSharer(&recordingLocalMediaSharer{url: server.URL + "/media"})
	event := MessageEvent{
		Kind: EventKindGroup, GroupID: "20005", UserID: "10001", MessageID: "batch-edit",
		Segments: []MessageSegment{
			{Type: "image", Data: map[string]string{"url": server.URL + "/media?a"}},
			{Type: "image", Data: map[string]string{"url": server.URL + "/media?b"}},
			{Type: "text", Data: map[string]string{"text": "这两张都改成赛博风"}},
		},
	}
	policy := RelationshipPolicyFor(UserMemoryProfile{Favorability: 20, MessageCount: 10}, "owner", event.UserID)
	tool := newDianaImageTool(context.Background(), runtime, event, policy)

	raw, err := tool.Run(context.Background(), map[string]any{
		"operation":   "edit",
		"prompt":      "改成赛博朋克风格，保持人物身份特征",
		"source_mode": "each",
	})
	announced.open()
	if err != nil {
		t.Fatal(err)
	}
	var result dianaImageToolResult
	if err := json.Unmarshal([]byte(raw), &result); err != nil {
		t.Fatal(err)
	}
	if !result.OK || result.TaskID == "" || !result.Announced {
		t.Fatalf("result = %#v", result)
	}

	waitForCondition(t, 5*time.Second, func() bool {
		editMu.Lock()
		defer editMu.Unlock()
		return len(editCalls) == 2
	})

	editMu.Lock()
	calls := append([][]string(nil), editCalls...)
	editMu.Unlock()
	for _, names := range calls {
		if len(names) != 1 {
			t.Fatalf("each 模式下每次请求只应带一张参考图：%#v", calls)
		}
	}

	// 逐张模式改为完成一张发一张:应出现两条各带一张图的消息,而不是攒到
	// 最后一条消息里带两张图。
	waitForCondition(t, 5*time.Second, func() bool {
		count := 0
		for _, message := range channel.sentSnapshot() {
			if len(message.ImageURLs) == 1 {
				count++
			}
		}
		return count == 2
	})

	sent := channel.sentSnapshot()
	if !strings.Contains(sent[0].Text, "逐张编辑图片") {
		t.Fatalf("start announcement = %#v", sent[0])
	}
	firstImage := -1
	for index, message := range sent {
		if len(message.ImageURLs) == 2 {
			t.Fatalf("图片不该攒到一条消息里发:%#v", message)
		}
		if len(message.ImageURLs) == 1 && firstImage < 0 {
			firstImage = index
		}
		// 编号是内部标识,处理过程中的任何消息都不该带。
		if strings.Contains(message.Text, "任务 img-") || strings.Contains(message.Text, "任务编号") {
			t.Fatalf("消息里不该出现任务编号:%#v", message)
		}
	}
	if firstImage < 0 {
		t.Fatal("没有逐张发出的图片消息")
	}
	if sent[firstImage].ReplyMessageID != "" {
		t.Fatalf("成图不该引用原消息:%#v", sent[firstImage])
	}
	// 全部成功时安静收尾:最后不再补一条「共 N 张」汇总。
	for _, message := range sent {
		if strings.Contains(message.Text, "共 2 张") {
			t.Fatalf("不该再有汇总消息:%#v", message)
		}
	}
}

// 标注数量和来源对不上时整组丢弃——错位的标注会把 A 的头像标成 B,
// 比没有标注更糟。
func TestDianaImageToolDiscardsMismatchedSourceLabels(t *testing.T) {
	runtime := NewRuntime(BotConfig{BotAccount: "42"}, nilChannel{}, NewPluginManager(), &stubLLMProfileStore{set: llm.NewProfileSet(llm.ProviderConfig{
		Provider: llm.ProviderOpenAICompatible, APIKey: "secret", Model: "gpt-test", ImageModel: "gpt-image-2",
	})}, nil, nil, nil)
	event := MessageEvent{Kind: EventKindGroup, GroupID: "20005", UserID: "10001", MessageID: "m1"}
	policy := RelationshipPolicyFor(UserMemoryProfile{Favorability: 20, MessageCount: 10}, "owner", event.UserID)
	tool := &dianaImageTool{runtime: runtime, event: event, relationship: policy}

	request, err := tool.prepareRequest(map[string]any{
		"operation":        "edit",
		"prompt":           "加上旗帜元素",
		"source_mode":      "each",
		"identity_sources": []any{"member:10001", "member:10002"},
		"source_labels":    []any{"只有一个标注"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if request.SourceLabels != nil {
		t.Fatalf("数量不匹配的标注应整组丢弃:%#v", request.SourceLabels)
	}

	request, err = tool.prepareRequest(map[string]any{
		"operation":        "edit",
		"prompt":           "加上旗帜元素",
		"source_mode":      "each",
		"identity_sources": []any{"member:10001", "member:10002"},
		"source_labels":    []any{"Autumn 的头像", "海音的头像"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(request.SourceLabels) != 2 || request.SourceLabels[0] != "Autumn 的头像" {
		t.Fatalf("数量匹配的标注应保留:%#v", request.SourceLabels)
	}
}

// 默认仍是 combine：多张参考图交给同一次编辑，合成一张。逐张模式是新增能力，
// 不是把原来的行为改掉。
func TestDianaImageToolCombinesSourcesByDefault(t *testing.T) {
	var (
		editMu     sync.Mutex
		editCalls  [][]string
		editPrompt string
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/media" {
			writeTestPNG(w)
			return
		}
		if err := r.ParseMultipartForm(8 << 20); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		names := make([]string, 0, 2)
		for _, headers := range r.MultipartForm.File {
			for _, header := range headers {
				names = append(names, header.Filename)
			}
		}
		editMu.Lock()
		editCalls = append(editCalls, names)
		editPrompt = r.FormValue("prompt")
		editMu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"b64_json":"ZWRpdGVkLWltYWdl"}]}`))
	}))
	defer server.Close()

	store := &stubLLMProfileStore{set: llm.NewProfileSet(llm.ProviderConfig{
		Provider:   llm.ProviderOpenAICompatible,
		APIKey:     "secret",
		BaseURL:    server.URL + "/v1",
		Model:      "gpt-test",
		ImageModel: "gpt-image-2",
	})}
	channel := &recordingChannel{}
	runtime := NewRuntime(BotConfig{BotAccount: "42"}, channel, NewPluginManager(), store, nil, nil, nil)
	runtime.SetMediaStore(mediaStore(t))
	runtime.SetLocalMediaSharer(&recordingLocalMediaSharer{url: server.URL + "/media"})
	event := MessageEvent{
		Kind: EventKindGroup, GroupID: "20005", UserID: "10001", MessageID: "combine-edit",
		Segments: []MessageSegment{
			{Type: "image", Data: map[string]string{"url": server.URL + "/media?a"}},
			{Type: "image", Data: map[string]string{"url": server.URL + "/media?b"}},
			{Type: "text", Data: map[string]string{"text": "把这两张合成一张"}},
		},
	}
	policy := RelationshipPolicyFor(UserMemoryProfile{Favorability: 20, MessageCount: 10}, "owner", event.UserID)
	tool := newDianaImageTool(context.Background(), runtime, event, policy)

	if _, err := tool.Run(context.Background(), map[string]any{
		"operation": "edit",
		"prompt":    "把两张图合成一张海报",
	}); err != nil {
		t.Fatal(err)
	}

	waitForCondition(t, 5*time.Second, func() bool {
		editMu.Lock()
		defer editMu.Unlock()
		return len(editCalls) == 1
	})
	editMu.Lock()
	calls := append([][]string(nil), editCalls...)
	editMu.Unlock()
	if len(calls) != 1 || len(calls[0]) != 2 {
		t.Fatalf("combine 模式应当把两张参考图交给同一次请求：%#v", calls)
	}
	// 图片模型只收到一串没名字的图，按顺序写明每张的来历，prompt 里的「底图」「另一张」才有着落。
	editMu.Lock()
	prompt := editPrompt
	editMu.Unlock()
	want := "把两张图合成一张海报\n\n" + promptImageReferenceOrder + "\n第1张：当前消息里的图片\n第2张：当前消息里的图片"
	if prompt != want {
		t.Fatalf("edit prompt = %q, want %q", prompt, want)
	}
}

// 点名了原图来源却填 generate：以前打回让模型重调，白多一轮。能改图就直接按 edit 做；
// 动图只能 generate、没有改图权限时仍然打回，不静默丢掉原图。
func TestDianaImageToolGenerateWithSourcesBecomesEdit(t *testing.T) {
	store := &stubLLMProfileStore{set: llm.NewProfileSet(llm.ProviderConfig{Provider: llm.ProviderOpenAICompatible, Model: "gpt-test", ImageModel: "gpt-image-2"})}
	runtime := NewRuntime(BotConfig{BotAccount: "42"}, nilChannel{}, NewPluginManager(), store, nil, nil, nil)
	event := MessageEvent{Kind: EventKindGroup, GroupID: "20005", UserID: "10001", MessageID: "gen-src"}
	input := func(extra map[string]any) map[string]any {
		out := map[string]any{"operation": "generate", "prompt": "参考头像画一张表情包", "identity_sources": []any{"bot_avatar"}}
		for key, value := range extra {
			out[key] = value
		}
		return out
	}

	full := RelationshipPolicyFor(UserMemoryProfile{Favorability: 20, MessageCount: 10}, "owner", event.UserID)
	tool := newDianaImageTool(context.Background(), runtime, event, full).(*dianaImageTool)
	request, err := tool.prepareRequest(input(nil))
	if err != nil || request.Operation != "edit" {
		t.Fatalf("request = %#v, err = %v", request, err)
	}
	if _, err := tool.prepareRequest(input(map[string]any{"format": "gif"})); err == nil || !strings.Contains(err.Error(), "只凭文字生成新图") {
		t.Fatalf("gif with sources err = %v", err)
	}

	generateOnly := full
	generateOnly.AllowImageEditing = false
	tool = newDianaImageTool(context.Background(), runtime, event, generateOnly).(*dianaImageTool)
	if _, err := tool.prepareRequest(input(nil)); err == nil || !strings.Contains(err.Error(), "只凭文字生成新图") {
		t.Fatalf("generate-only err = %v", err)
	}
}

func TestImageReferenceOrderLines(t *testing.T) {
	used := []imageEditSourceUsed{
		{Kind: imageSourceKindMessage, MessageID: "m1", UserID: "10001", User: "Alice", Images: 1},
		{Kind: avatarSourceSender, UserID: "10002", User: "Bob"},
		{Kind: avatarSourceBot, UserID: "42"},
	}
	got := imageReferenceOrderLines(used, 3)
	want := []string{"第1张：聊天里的一张图片（Alice 发的）", "第2张：发送者 Bob 的头像", "第3张：机器人自己的头像"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("lines = %#v", got)
	}
	for _, line := range got {
		if strings.Contains(line, "10001") || strings.Contains(line, "42") {
			t.Fatalf("账号 ID 不该交给图片模型：%q", line)
		}
	}
	// 去重或截断后张数对不上就不标：标错比不标更糟。
	if lines := imageReferenceOrderLines(used, 2); lines != nil {
		t.Fatalf("mismatched count lines = %#v", lines)
	}
	if lines := imageReferenceOrderLines(used[:1], 1); lines != nil {
		t.Fatalf("single source lines = %#v", lines)
	}
}

// 线上 2026-12-06：主模型没看过头像，却把别的表情包里的外貌写进 prompt，图片模型照字
// 画、没照头像。参考图里有头像时补一句外貌以头像图为准；没有头像时不加。
func TestComposeImageEditPromptAvatarAppearance(t *testing.T) {
	cfg := BotConfig{}
	withAvatar := []imageEditSourceUsed{
		{Kind: imageSourceKindMessage, MessageID: "m1", UserID: "10001", User: "星", Images: 1},
		{Kind: "member_avatar", UserID: "10001", User: "星"},
	}
	got := composeImageEditPrompt("把梗图里的角色换成参考头像里的角色", withAvatar, 2, cfg)
	want := "把梗图里的角色换成参考头像里的角色\n\n" + promptImageReferenceOrder +
		"\n第1张：聊天里的一张图片（星 发的）\n第2张：星 的头像\n" + promptImageAvatarAppearance
	if got != want {
		t.Fatalf("prompt = %q, want %q", got, want)
	}

	noAvatar := []imageEditSourceUsed{
		{Kind: imageSourceKindMessage, MessageID: "m1", Images: 1},
		{Kind: imageSourceKindMessage, MessageID: "m2", Images: 1},
	}
	if got := composeImageEditPrompt("合成", noAvatar, 2, cfg); strings.Contains(got, promptImageAvatarAppearance) {
		t.Fatalf("没有头像时不该加外貌说明：%q", got)
	}
	// 只有一张头像就是底图本身，不加顺序说明，也不加外貌说明。
	if got := composeImageEditPrompt("改成像素风", withAvatar[1:], 1, cfg); got != "改成像素风" {
		t.Fatalf("single avatar prompt = %q", got)
	}
}

func TestDianaImageSize(t *testing.T) {
	cases := []struct{ format, aspect, want string }{
		{"", "", "1024x1024"},
		{"", dianaImageAspectPortrait, "1024x1536"},
		{llm.ImageFormatPNG, dianaImageAspectLandscape, "1536x1024"},
		{llm.ImageFormatGIF, dianaImageAspectPortrait, "auto"},
		{"", normalizeDianaImageAspect("XX"), "1024x1024"},
	}
	for _, c := range cases {
		if got := dianaImageSize(c.format, c.aspect); got != c.want {
			t.Fatalf("dianaImageSize(%q, %q) = %q, want %q", c.format, c.aspect, got, c.want)
		}
	}
}

// 开场白只报「开始生成图片」的时候，用户要等到图发出来才知道理解对没对。
// 提示词短到能念出来就得带上；长提示词是给图片模型看的英文堆砌，念出来更糟。
func TestDianaImageStartedMessageCarriesSubject(t *testing.T) {
	ok := dianaImageToolResult{OK: true, TaskID: "img-1"}
	longPrompt := strings.Repeat("a", imageAnnouncementSubjectMaxRunes+1)

	cases := []struct {
		name    string
		request dianaImageToolRequest
		result  dianaImageToolResult
		want    string
	}{
		{
			name:    "短提示词念出来",
			request: dianaImageToolRequest{Operation: "generate", Prompt: "一只戴着草帽的橘猫在海边"},
			result:  ok,
			want:    "开始生成图片：一只戴着草帽的橘猫在海边，完成后我会把结果发出来。",
		},
		{
			name:    "只取第一行",
			request: dianaImageToolRequest{Operation: "generate", Prompt: "赛博朋克风格的东京街头\n\n负面提示：低画质"},
			result:  ok,
			want:    "开始生成图片：赛博朋克风格的东京街头，完成后我会把结果发出来。",
		},
		{
			name:    "长提示词退回原来的说法",
			request: dianaImageToolRequest{Operation: "generate", Prompt: longPrompt},
			result:  ok,
			want:    "开始生成图片，完成后我会把结果发出来。",
		},
		{
			name:    "编辑复用同一个任务",
			request: dianaImageToolRequest{Operation: "edit", Prompt: "把背景换成雪山"},
			result:  dianaImageToolResult{OK: true, TaskID: "img-1", Reused: true},
			want:    "同样的编辑图片任务已经在处理中（把背景换成雪山），完成后我会把结果发出来。",
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			if got := dianaImageStartedMessage(testCase.request, testCase.result); got != testCase.want {
				t.Fatalf("开场白 = %q，想要 %q", got, testCase.want)
			}
		})
	}
}

// 「图还没画出来」这条规则当初连「要画什么」一起禁掉了，开场白就退化成一句
// 「已受理」。现在两处提示词都必须同时要求：说清准备画什么，但不许描述成品。
func TestImagePromptsRequireSubjectWithoutClaimingResult(t *testing.T) {
	prompts := map[string]string{
		"imagePendingNote": imagePendingNote,
	}
	for name, prompt := range prompts {
		t.Run(name, func(t *testing.T) {
			if !strings.Contains(prompt, "准备画什么") {
				t.Fatalf("%s 没有要求说清这次准备画什么：%q", name, prompt)
			}
			if !strings.Contains(prompt, "不要说成「已经生成好了」") && !strings.Contains(prompt, "别说画好了") {
				t.Fatalf("%s 丢了「不许说成画好了」：%q", name, prompt)
			}
			if strings.Contains(prompt, "不要描述图里长什么样") {
				t.Fatalf("%s 仍然一刀切禁掉画面描述：%q", name, prompt)
			}
		})
	}
}

// 群友要「画完直接发成表情」：QQ 上成品按表情包的形状发，别的平台不给这个参数。
func TestDianaImageToolSendsGeneratedStickerAsQQSticker(t *testing.T) {
	announced := newImageAnnouncementGate(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/media" {
			writeTestPNG(w)
			return
		}
		announced.wait()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"b64_json":"c3RpY2tlcg=="}]}`))
	}))
	defer server.Close()
	store := &stubLLMProfileStore{set: llm.NewProfileSet(llm.ProviderConfig{
		Provider: llm.ProviderOpenAICompatible, APIKey: "secret", BaseURL: server.URL + "/v1",
		Model: "gpt-test", ImageModel: "gpt-image-2",
	})}
	channel := &recordingChannel{}
	runtime := NewRuntime(BotConfig{}, channel, NewPluginManager(), store, nil, nil, nil)
	runtime.SetMediaStore(mediaStore(t))
	runtime.SetLocalMediaSharer(&recordingLocalMediaSharer{url: server.URL + "/media"})
	event := MessageEvent{Kind: EventKindGroup, Platform: PlatformOneBotV11, GroupID: "20005", UserID: "10001", MessageID: "agent-sticker"}
	policy := RelationshipPolicyFor(UserMemoryProfile{Favorability: 20, MessageCount: 10}, "owner", event.UserID)

	telegram := newDianaImageTool(context.Background(), runtime, MessageEvent{Kind: EventKindGroup, Platform: PlatformTelegram, GroupID: "-100", UserID: "10001"}, policy)
	if _, ok := telegram.(*dianaImageTool).InputSchema()["properties"].(map[string]any)["sticker"]; ok {
		t.Fatal("telegram image tool must not offer sticker")
	}
	tool := newDianaImageTool(context.Background(), runtime, event, policy)
	if _, ok := tool.(*dianaImageTool).InputSchema()["properties"].(map[string]any)["sticker"]; !ok {
		t.Fatal("QQ image tool must offer sticker")
	}
	_, err := tool.Run(context.Background(), map[string]any{"prompt": "一只举着「收到」牌子的柴犬，白底", "sticker": true})
	announced.open()
	if err != nil {
		t.Fatal(err)
	}
	waitForCondition(t, 2*time.Second, func() bool { return runtime.activeSubagentTaskCount() == 0 })
	sent := channel.sentSnapshot()
	if len(sent) != 2 || !strings.Contains(sent[0].Text, "开始做表情包") {
		t.Fatalf("sent = %#v", sent)
	}
	if !sent[1].ImagesAsStickers || len(sent[1].ImageURLs) != 1 {
		t.Fatalf("sticker message = %#v", sent[1])
	}
	segments := buildOutgoingSegments(sent[1])
	data, _ := segments[len(segments)-1]["data"].(map[string]string)
	if segments[len(segments)-1]["type"] != "image" || data["sub_type"] != "1" || data["summary"] != "[动画表情]" {
		t.Fatalf("segments = %#v", segments)
	}
}

// imageAnnouncementGate 让假图片接口等工具把开场白发完再出图。
//
// 工具先把任务交给后台、再同步发开场白，假接口又是瞬间返回：机器一忙（CI 上几个
// 测试进程并行时），后台任务的成品就会抢在开场白前面发出去，断言「先开场白后成品」
// 就看调度脸色。真实生图要好几秒，碰不上这种抢跑。用例在 Run 返回（开场白已发）后
// open，接口才放行。
type imageAnnouncementGate struct {
	ch   chan struct{}
	once sync.Once
}

func newImageAnnouncementGate(t *testing.T) *imageAnnouncementGate {
	gate := &imageAnnouncementGate{ch: make(chan struct{})}
	// 用例中途失败没走到 open 时也放行，免得假接口一直挂着拖住 server.Close。
	t.Cleanup(gate.open)
	return gate
}

func (g *imageAnnouncementGate) open() { g.once.Do(func() { close(g.ch) }) }

func (g *imageAnnouncementGate) wait() {
	select {
	case <-g.ch:
	case <-time.After(10 * time.Second):
	}
}

// slowTextChannel 让纯文字消息晚一点才落地，模拟开场白发送慢于生图接口返回。
type slowTextChannel struct {
	*recordingChannel
	delay time.Duration
}

func (c *slowTextChannel) Send(ctx context.Context, msg OutgoingMessage) error {
	if len(msg.ImageURLs) == 0 {
		time.Sleep(c.delay)
	}
	return c.recordingChannel.Send(ctx, msg)
}

func (c *slowTextChannel) SendWithResult(ctx context.Context, msg OutgoingMessage) (map[string]any, error) {
	if err := c.Send(ctx, msg); err != nil {
		return nil, err
	}
	return map[string]any{"message_id": int64(42)}, nil
}

// 不在回复轮次里时开场白当场发送，后台任务要等它发完才启动：以前任务先启动，
// 生图接口回得快时成图抢在「开始生成图片…」前面发了出去。
func TestDianaImageToolSendsAnnouncementBeforeImage(t *testing.T) {
	generated := workspaceTestPNG(t, 4, 4)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/media" {
			writeTestPNG(w)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"data": []map[string]string{{"b64_json": base64.StdEncoding.EncodeToString(generated)}}})
	}))
	defer server.Close()
	store := &stubLLMProfileStore{set: llm.NewProfileSet(llm.ProviderConfig{
		Provider: llm.ProviderOpenAICompatible, APIKey: "secret", BaseURL: server.URL + "/v1",
		Model: "gpt-test", ImageModel: "gpt-image-2",
	})}
	channel := &slowTextChannel{recordingChannel: &recordingChannel{}, delay: 200 * time.Millisecond}
	runtime := NewRuntime(BotConfig{}, channel, NewPluginManager(), store, nil, nil, nil)
	runtime.SetMediaStore(mediaStore(t))
	runtime.SetLocalMediaSharer(&recordingLocalMediaSharer{url: server.URL + "/media"})
	event := MessageEvent{Kind: EventKindGroup, GroupID: "20005", UserID: "10001", MessageID: "order-image"}
	policy := RelationshipPolicyFor(UserMemoryProfile{Favorability: 20, MessageCount: 10}, "owner", event.UserID)
	tool := newDianaImageTool(context.Background(), runtime, event, policy)

	if _, err := tool.Run(context.Background(), map[string]any{"operation": "generate", "prompt": "一只坐在窗台上的橘猫"}); err != nil {
		t.Fatal(err)
	}
	waitForCondition(t, 3*time.Second, func() bool { return runtime.activeSubagentTaskCount() == 0 })
	sent := channel.sentSnapshot()
	if len(sent) < 2 || !strings.Contains(sent[0].Text, "开始生成图片") || len(sent[0].ImageURLs) != 0 {
		t.Fatalf("开场白要先于成图发出: %#v", sent)
	}
	if len(sent[1].ImageURLs) != 1 {
		t.Fatalf("成图没在开场白之后发出: %#v", sent)
	}
}
