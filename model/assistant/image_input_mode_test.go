// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SuInk/diana/model/llm"
)

// 1x1 透明 PNG，够加载链路当成一张真图。
const imageInputModeTestPNG = "data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNkYPhfDwAChwGA60e6kgAAAABJRU5ErkJggg=="

type imageModeFailureProvider struct {
	calls atomic.Int32
	wait  bool
}

func (p *imageModeFailureProvider) Generate(ctx context.Context, _ llm.GenerateRequest) (*llm.GenerateResponse, error) {
	p.calls.Add(1)
	if p.wait {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return nil, errors.New("vision unavailable")
}

func TestImageTextModeFailureFallsBackWithoutSecondVisionCall(t *testing.T) {
	p := &imageModeFailureProvider{}
	runtime := NewRuntime(BotConfig{}, nilChannel{}, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) { return p, nil })
	body, _, err := decodeInlineHistoryImage(imageInputModeTestPNG)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "image.png")
	if err := os.WriteFile(path, body, 0600); err != nil {
		t.Fatal(err)
	}
	event := MessageEvent{MessageID: "vision-failure", Segments: []MessageSegment{{Type: "image", Data: map[string]string{"cached_file": path, "url": imageInputModeTestPNG}}}}
	ctx := withImageTextMode(context.Background(), runtime, event)
	mode := imageTextModeFromContext(ctx)
	message, failures := mode.message(ctx, event, "评价一下", nil, "high")
	if len(failures) != 0 || !messagesContainImages([]llm.Message{message}) {
		t.Fatalf("fallback lost original: %v", failures)
	}
	before := p.calls.Load()
	if before != 1 {
		t.Fatalf("vision calls = %d", before)
	}
	for i := 0; i < 2; i++ {
		out := mode.replaceImageParts(ctx, []llm.Message{message})
		if !messagesContainImages(out) {
			t.Fatal("failed description must retain pixels")
		}
	}
	if p.calls.Load() != before {
		t.Fatal("model adapter retried failed description")
	}
}

// 同一张图并发要描述时只发一次请求；这次请求按单次模型请求上限计时，不再和
// 本轮其它图共用一个总期限——换一张图照样拿到自己的一份。
func TestImageTextModeConcurrentDescriptionsDeduplicate(t *testing.T) {
	p := &imageModeFailureProvider{wait: true}
	runtime := NewRuntime(BotConfig{ModelRequestTimeout: 100 * time.Millisecond}, nilChannel{}, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) { return p, nil })
	ctx := withImageTextMode(context.Background(), runtime, MessageEvent{})
	mode := imageTextModeFromContext(ctx)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); mode.sourceDescription(ctx, imageInputModeTestPNG) }()
	}
	wg.Wait()
	if p.calls.Load() != 1 {
		t.Fatalf("concurrent calls = %d", p.calls.Load())
	}
	mode.sources = map[string]string{}
	mode.sourceDescription(ctx, imageInputModeTestPNG)
	if p.calls.Load() != 2 {
		t.Fatalf("a later description should get its own request budget: calls=%d", p.calls.Load())
	}
	if ctx.Err() != nil {
		t.Fatal("vision timeout canceled the reply context")
	}
}

// finalReplyProvider 每次都直接给最终回复，并记下每次请求。这里要看的是请求里有没有
// 原图、有没有描述，agent 多走一轮也不该让测试崩。
type finalReplyProvider struct {
	mu       sync.Mutex
	requests []llm.GenerateRequest
}

func (p *finalReplyProvider) Generate(_ context.Context, req llm.GenerateRequest) (*llm.GenerateResponse, error) {
	p.mu.Lock()
	p.requests = append(p.requests, cloneGenerateRequestForTest(req))
	p.mu.Unlock()
	return &llm.GenerateResponse{Text: `{"action":"final","content":"是只猫"}`}, nil
}

func (p *finalReplyProvider) snapshot() []llm.GenerateRequest {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]llm.GenerateRequest(nil), p.requests...)
}

func imageInputModeTestStore() *stubLLMProfileStore {
	return imageInputModeTestStoreWith()
}

// imageInputModeTestStoreWith 的对话模型在模型清单里标了这些输入模态；不传就是没标。
func imageInputModeTestStoreWith(modalities ...string) *stubLLMProfileStore {
	cfg := llm.ProviderConfig{Provider: llm.ProviderOpenAICompatible, APIKey: "key", Model: "chat-model"}
	if len(modalities) > 0 {
		cfg.Models = []llm.ModelInfo{{ID: "chat-model", InputModalities: modalities}}
	}
	return &stubLLMProfileStore{set: llm.ProfileSet{Profiles: []llm.Profile{{ID: "chat", Group: llm.GroupChat, Config: cfg}}}}
}

func TestImageInputModeNormalizeAndPayload(t *testing.T) {
	for input, want := range map[ImageInputMode]ImageInputMode{"": ImageInputModeAuto, "TEXT": ImageInputModeText, "off": ImageInputModeAuto, "native": ImageInputModeAuto} {
		if got := normalizeImageInputMode(input); got != want {
			t.Fatalf("normalize(%q) = %q, want %q", input, got, want)
		}
	}
	cfg := DefaultBotConfig()
	cfg.ImageInputMode = ImageInputModeText
	payload := PayloadFromConfig(cfg)
	if payload.ImageInputMode != ImageInputModeText {
		t.Fatalf("payload lost image_input_mode: %q", payload.ImageInputMode)
	}
	// 只改别的字段的保存不能把已选的档位冲掉。
	payload.ImageInputMode = ""
	if got := ConfigFromPayload(payload, cfg).WithDefaults().ImageInputMode; got != ImageInputModeText {
		t.Fatalf("partial payload reset image_input_mode to %q", got)
	}
}

// 自动档：对话模型确认能收图才给原图，没标模态的照旧给描述；仅文字描述档一律给描述。
// 删掉的 off 档存在旧配置里也照样写描述。
func TestImageInputModeDecidesDescriptions(t *testing.T) {
	ctx := context.Background()
	raw := BotConfig{}
	runtime := NewRuntime(BotConfig{}, nilChannel{}, NewPluginManager(), imageInputModeTestStore(), nil, nil, nil)
	if !runtime.imageDescriptionsInPrompt(ctx, raw) {
		t.Fatal("a chat model without known modalities should get descriptions")
	}
	textOnly := NewRuntime(BotConfig{}, nilChannel{}, NewPluginManager(), imageInputModeTestStoreWith("text"), nil, nil, nil)
	if !textOnly.imageDescriptionsInPrompt(ctx, raw) {
		t.Fatal("a text-only chat model should get descriptions")
	}
	vision := NewRuntime(BotConfig{}, nilChannel{}, NewPluginManager(), imageInputModeTestStoreWith("text", "image"), nil, nil, nil)
	if vision.imageDescriptionsInPrompt(ctx, raw) {
		t.Fatal("auto mode should hand images to a chat model that accepts them")
	}
	if !vision.imageDescriptionsInPrompt(ctx, BotConfig{ImageInputMode: ImageInputModeText}) {
		t.Fatal("text mode always uses descriptions")
	}
	if !(BotConfig{ImageInputMode: "off", AutoImageDescription: boolPointer(true)}).backgroundImageDescriptionEnabled() {
		t.Fatal("a legacy off config must still honor always-describe")
	}
	if (BotConfig{}).backgroundImageDescriptionEnabled() {
		t.Fatal("the default describes images on demand only")
	}
	if (BotConfig{AutoImageDescription: boolPointer(false)}).backgroundImageDescriptionEnabled() {
		t.Fatal("turning auto description off stops the background queue")
	}
	// 没有模型配置库时写描述和回答是同一个模型，照原样给图。
	embedded := NewRuntime(BotConfig{}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	if embedded.imageDescriptionsInPrompt(ctx, BotConfig{}) {
		t.Fatal("without an llm store the image should be attached as is")
	}
}

// 消息里的图换成描述，一张原图都不附。
func TestImageTextModeMessageReplacesImagesWithDescriptions(t *testing.T) {
	runtime := NewRuntime(BotConfig{}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	event := photoEvent("30001", "10001", 1_800_000_000)
	event.Segments[0].Data[recallImageDescriptionKey] = "一只橘猫张大嘴在笑"
	ctx := withImageTextMode(context.Background(), runtime, event)

	message, failures := llmMessageFromEventWithImageDetail(ctx, event, "这是啥", nil, "high")
	if len(failures) != 0 || llmMessageHasImagePart(message) || len(message.Parts) != 0 {
		t.Fatalf("descriptions mode must not attach pixels: %+v failures=%v", message, failures)
	}
	for _, want := range []string{"这是啥", "图片1：一只橘猫张大嘴在笑", "chat_history"} {
		if !strings.Contains(message.Content, want) {
			t.Fatalf("message should contain %q:\n%s", want, message.Content)
		}
	}
}

// 模型出口兜底：工具返回的截图也换成描述，整轮不再切到视觉路由。
func TestImageTextModeReplacesLeftoverImageParts(t *testing.T) {
	runtime := NewRuntime(BotConfig{}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	ctx := withImageTextMode(context.Background(), runtime, MessageEvent{MessageID: "30002"})
	mode := imageTextModeFromContext(ctx)
	mode.sources[sha256Hex(imageInputModeTestPNG)] = "网页截图：价格 99 元"

	messages := []llm.Message{{Role: llm.RoleUser, Content: "工具观察", Parts: []llm.ContentPart{{Type: llm.ContentPartImageURL, ImageURL: imageInputModeTestPNG}}}}
	out := mode.replaceImageParts(ctx, messages)
	if messagesContainImages(out) {
		t.Fatal("leftover image parts must be replaced")
	}
	if text := out[0].Parts[0].Text; !strings.Contains(text, "工具观察") || !strings.Contains(text, "价格 99 元") {
		t.Fatalf("replacement should keep the content and carry the description: %q", text)
	}
	if !messagesContainImages(messages) {
		t.Fatal("the caller's messages must not be mutated")
	}
}

// 自动档的 chat_history 带着问题让视觉理解看图，只回文字；只有自动档才有 question。
func TestHistoryMediaAutoAsksVisionModel(t *testing.T) {
	provider := &capturingLLMProvider{reply: "是猫，橘色，张着嘴"}
	runtime := NewRuntime(BotConfig{}, nilChannel{}, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) { return provider, nil })
	hasQuestion := func(tool *dianaChatHistoryTool) bool {
		_, ok := tool.InputSchema()["properties"].(map[string]any)["question"]
		return ok
	}
	event := MessageEvent{MessageID: "30003"}
	if hasQuestion(newDianaChatHistoryTool(runtime, event)) || hasQuestion(newDianaChatHistoryTool(runtime, event).withImageInput(true, ImageInputModeText)) {
		t.Fatal("only auto mode asks the vision model a question")
	}
	if !hasQuestion(newDianaChatHistoryTool(runtime, event).withImageInput(true, ImageInputModeAuto)) {
		t.Fatal("auto mode schema needs a question field")
	}

	answer, err := runtime.askImages(context.Background(), event, []llm.ContentPart{{Type: llm.ContentPartImageURL, ImageURL: imageInputModeTestPNG}}, "这是猫还是狗")
	if err != nil || answer != "是猫，橘色，张着嘴" {
		t.Fatalf("answer=%q err=%v", answer, err)
	}
	request := provider.requestSnapshot()
	if !messagesContainImages(request.Messages) || !strings.Contains(requestTextForPrivacyTest(request), "这是猫还是狗") {
		t.Fatalf("vision model should receive the image and the question: %+v", request)
	}
}

// 当前这条的图在提示词里只有描述：不传消息 ID 也能读到当前这条，哪怕它还没进历史。
// 自动档交给视觉理解作答，仅文字描述档只回描述，关闭时当前这条本来就附着原图。
func TestHistoryMediaReadsDescribedCurrentImage(t *testing.T) {
	provider := &capturingLLMProvider{reply: "右下角写着 99 元"}
	runtime := NewRuntime(BotConfig{}, nilChannel{}, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) { return provider, nil })
	current := MessageEvent{
		Kind: EventKindGroup, GroupID: "123456", UserID: "10001", MessageID: "30005",
		Segments: []MessageSegment{{Type: "image", Data: map[string]string{"file": "price.png", "url": imageInputModeTestPNG, recallImageDescriptionKey: "一张价签"}}},
	}
	ctx := withImageTextMode(context.Background(), runtime, current)

	asking := newDianaChatHistoryTool(runtime, current).withImageInput(true, ImageInputModeAuto)
	output, err := asking.Run(ctx, map[string]any{"question": "价格是多少"})
	if err != nil {
		t.Fatal(err)
	}
	if len(asking.ToolResultParts(output)) != 0 || !strings.Contains(output, "右下角写着 99 元") {
		t.Fatalf("auto mode should return the vision model's answer, not pixels: %s", output)
	}

	describing := newDianaChatHistoryTool(runtime, current).withImageInput(true, ImageInputModeText)
	output, err = describing.Run(ctx, map[string]any{"message_id": "30005"})
	if err != nil {
		t.Fatal(err)
	}
	if len(describing.ToolResultParts(output)) != 0 || !strings.Contains(output, "一张价签") {
		t.Fatalf("descriptions-only mode should return the description: %s", output)
	}

	// 没有模型配置库时原图本来就附在当前消息里，不传消息 ID 不再重读当前这条。
	native := newDianaChatHistoryTool(runtime, current).withImageInput(false, ImageInputModeAuto)
	if _, err := native.Run(context.Background(), map[string]any{"detail": "auto"}); err == nil {
		t.Fatal("attached-pixels mode should not default to re-reading the current message")
	}
}

func TestHasCaptionedImage(t *testing.T) {
	text := MessageSegment{Type: "text", Data: map[string]string{"text": "真麻烦"}}
	at := MessageSegment{Type: "at", Data: map[string]string{"qq": "42"}}
	image := MessageSegment{Type: "image", Data: map[string]string{"url": imageInputModeTestPNG, "summary": "[图片]"}}
	for _, tc := range []struct {
		name     string
		segments []MessageSegment
		want     bool
	}{
		{"caption after image", []MessageSegment{at, image, text}, true},
		{"multiple images", []MessageSegment{text, image, image}, true},
		{"no caption", []MessageSegment{at, image, {Type: "text", Data: map[string]string{"text": " "}}}, false},
		{"text only", []MessageSegment{text}, false},
		{"missing source", []MessageSegment{text, {Type: "image"}}, false},
	} {
		if got := hasCaptionedImage(tc.segments); got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
	captioned := MessageEvent{Segments: []MessageSegment{text, image}}
	if !captionedImageNoteApplies(captioned) {
		t.Error("a captioned image without a quote should get the caption note")
	}
	captioned.Quoted = &QuotedMessage{MessageID: "1", Segments: []MessageSegment{{Type: "text", Data: map[string]string{"text": "被引用的话"}}}}
	if captionedImageNoteApplies(captioned) {
		t.Error("a captioned image that also quotes a message should not push the reply onto the caption")
	}
	for key, value := range map[string]string{
		"sub_type": "1", "source_type": "video_frame", imageUnavailableKey: "true",
		inboundTurnMediaKey: "true", "forward_id": "123",
	} {
		other := MessageSegment{Type: "image", Data: map[string]string{"url": imageInputModeTestPNG, key: value}}
		if hasCaptionedImage([]MessageSegment{text, other}) {
			t.Errorf("%s should not count as a captioned image", key)
		}
	}
}

// 附原图和只给描述都要把配文提示放到当前消息里，旧配置里的 off 按自动档走。
func TestReplyImageInputModeEndToEnd(t *testing.T) {
	requestsFor := func(t *testing.T, mode ImageInputMode, store *stubLLMProfileStore) []llm.GenerateRequest {
		t.Helper()
		provider := &finalReplyProvider{}
		runtime := NewRuntime(BotConfig{OwnerID: "owner", AgentEnabled: true, ImageInputMode: mode, ReplySafetyMasterEnabled: boolPointer(false)}, nilChannel{}, NewDefaultPluginManager(), store, nil, nil, nil)
		runtime.SetLLMProviderConfigFactory(func(llm.ProviderConfig) (LLMProvider, error) { return provider, nil })
		event := MessageEvent{
			Kind: EventKindPrivate, UserID: "owner", MessageID: "30004", ProfileID: "qq", RawMessage: "这是啥",
			Segments: []MessageSegment{
				{Type: "text", Data: map[string]string{"text": "这是啥"}},
				{Type: "image", Data: map[string]string{"file": "cat.png", "url": imageInputModeTestPNG, recallImageDescriptionKey: "一只橘猫张大嘴在笑"}},
			},
		}
		if _, err := runtime.replyTo(context.Background(), event, "这是啥"); err != nil {
			t.Fatal(err)
		}
		requests := provider.snapshot()
		if len(requests) == 0 {
			t.Fatal("provider was not called")
		}
		// 首轮可能以临时工具提示收尾，配文仍须和触发消息在同一条。
		var current llm.Message
		for _, message := range requests[0].Messages {
			if message.Role == llm.RoleUser && !message.Transient {
				current = message
			}
		}
		if got := llmMessageText(current); strings.Count(got, promptNoteCaptionedImageSpec.Default) != 1 || !strings.Contains(got, "这是啥") {
			t.Fatalf("%s: expected the caption and one image note in the current message: %s", mode, got)
		}
		return requests
	}

	for _, mode := range []ImageInputMode{ImageInputModeAuto, "off"} {
		found := false
		for _, request := range requestsFor(t, mode, imageInputModeTestStore()) {
			if messagesContainImages(request.Messages) {
				t.Fatalf("%s: leaked pixels into a request: %s", mode, requestTextForPrivacyTest(request))
			}
			found = found || strings.Contains(requestTextForPrivacyTest(request), "一只橘猫张大嘴在笑")
		}
		if !found {
			t.Fatalf("%s: the reply request should carry the image description", mode)
		}
	}

	// 对话模型标了能收图：自动档把原图直接交给它；仅文字描述档照旧只给描述。
	vision := requestsFor(t, ImageInputModeAuto, imageInputModeTestStoreWith("text", "image"))
	attached := false
	for _, request := range vision {
		attached = attached || messagesContainImages(request.Messages)
	}
	if !attached {
		t.Fatal("auto with an image-capable chat model should attach the original image")
	}
	for _, request := range requestsFor(t, ImageInputModeText, imageInputModeTestStoreWith("text", "image")) {
		if messagesContainImages(request.Messages) {
			t.Fatalf("text mode leaked pixels into a request: %s", requestTextForPrivacyTest(request))
		}
	}
}

// 视频关键帧合成一次交给视觉理解，不逐帧各识一次；同一轮重拼消息不再重复识别。
func TestImageTextModeDescribesVideoFramesInOneCall(t *testing.T) {
	provider := &capturingLLMProvider{reply: "一只猫从沙发跳到桌上"}
	runtime := NewRuntime(BotConfig{}, nilChannel{}, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) { return provider, nil })
	mode := imageTextModeFromContext(withImageTextMode(context.Background(), runtime, MessageEvent{MessageID: "30006"}))
	frames := []string{imageInputModeTestPNG, imageInputModeTestPNG + "#2", imageInputModeTestPNG + "#3"}
	for range 2 {
		if text := mode.framesDescription(context.Background(), frames); !strings.Contains(text, "一只猫从沙发跳到桌上") {
			t.Fatalf("frames description = %q", text)
		}
	}
	provider.mu.Lock()
	calls := provider.calls
	provider.mu.Unlock()
	if calls != 1 {
		t.Fatalf("frames should be described in one vision call per turn, got %d", calls)
	}
}

// 描述拿不到的图退回附原图：对话模型要看过图才答，不能对着一句「未能识别」硬答。
func TestImageTextModeFallsBackToPixelsWhenDescriptionFails(t *testing.T) {
	provider := &capturingLLMProvider{reply: ""}
	runtime := NewRuntime(BotConfig{}, nilChannel{}, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) { return provider, nil })
	event := MessageEvent{
		Kind: EventKindGroup, GroupID: "123456", UserID: "10001", MessageID: "30007",
		Segments: []MessageSegment{{Type: "image", Data: map[string]string{"file": "cat.png", "url": imageInputModeTestPNG}}},
	}
	ctx := withImageTextMode(context.Background(), runtime, event)
	message, failures := llmMessageFromEventWithImageDetail(ctx, event, "这是啥", nil, "high")
	if len(failures) != 0 || !llmMessageHasImagePart(message) {
		t.Fatalf("an undescribed image must be attached as is: %+v failures=%v", message, failures)
	}
	if !strings.Contains(message.Content, "直接看原图") {
		t.Fatalf("the model should be told the original is attached: %s", message.Content)
	}

	mode := imageTextModeFromContext(ctx)
	leftover := []llm.Message{{Role: llm.RoleUser, Parts: []llm.ContentPart{{Type: llm.ContentPartImageURL, ImageURL: imageInputModeTestPNG}}}}
	if !messagesContainImages(mode.replaceImageParts(ctx, leftover)) {
		t.Fatal("a tool image without a description must stay attached")
	}
	if mode.framesDescription(ctx, []string{imageInputModeTestPNG}) != "" {
		t.Fatal("failed frame descriptions should return empty so the frames stay attached")
	}
}

// 这一轮自己带的表情包和聊天记录一个写法：描述填进 <sticker message_id=…>，不进图片描述段。
func TestImageTextModeInlinesCurrentStickers(t *testing.T) {
	runtime := NewRuntime(BotConfig{}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	event := photoEvent("30003", "10001", 1_800_000_000)
	event.Segments[0].Data[recallImageDescriptionKey] = "猫猫歪头，表示没听懂"
	event.Segments[0].Data["sub_type"] = "1"
	ctx := withImageTextMode(context.Background(), runtime, event)

	message, _ := llmMessageFromEventWithImageDetail(ctx, event, "<sticker message_id=30003/>", nil, "high")
	if message.Content != "<sticker message_id=30003>猫猫歪头，表示没听懂</sticker>" {
		t.Fatalf("sticker should be written inline like history:\n%s", message.Content)
	}

	// 2026-12-09 线上：先说一句、再追发一张表情包，合并成一轮。追发在 JSON 里写占位，
	// 识图描述填回占位，不再单独列成「表情包1：……」。
	root := MessageEvent{Kind: EventKindGroup, GroupID: "123456", UserID: "10001", MessageID: "root",
		Segments: []MessageSegment{{Type: "text", Data: map[string]string{"text": "虽然胜率只有不到 5%"}}}}
	follow := photoEvent("m_s", "10001", 1_800_000_001)
	follow.Segments[0].Data[recallImageDescriptionKey] = `男人侧目假笑，像"心虚"`
	follow.Segments[0].Data["sub_type"] = "1"
	text := updatedReplyRequestText("虽然胜率只有不到 5%", []replyRequestContext{requestContextForReply(follow, "")}, false)
	merged := attachInboundTurnMedia(root, []MessageEvent{follow})
	message, _ = llmMessageFromEventWithImageDetail(withImageTextMode(context.Background(), runtime, merged), merged, text, nil, "high")
	if !strings.Contains(message.Content, `"text":"<sticker message_id=m_s>男人侧目假笑，像'心虚'</sticker>"`) || strings.Contains(message.Content, "image_descriptions") {
		t.Fatalf("follow-up sticker should be filled into its placeholder:\n%s", message.Content)
	}

	// 普通照片照旧进图片描述段。
	photo := photoEvent("30004", "10001", 1_800_000_000)
	photo.Segments[0].Data[recallImageDescriptionKey] = "一盘刚出锅的红烧肉"
	message, _ = llmMessageFromEventWithImageDetail(withImageTextMode(context.Background(), runtime, photo), photo, "", nil, "high")
	if !strings.Contains(message.Content, "图片1：一盘刚出锅的红烧肉") {
		t.Fatalf("a photo should stay in the description block:\n%s", message.Content)
	}
}

// 自己发过的表情包在历史里只带简介的第一句画面，不带后面的潜台词和适合什么时候发：
// 带全了模型下一轮会回头解释自己刚发的图，什么都不带它又不知道自己发的是哪张。
// 别人发的表情包照常带简介，写成 <sticker>…</sticker>。
func TestHistoryPromptHidesOwnStickerDescriptions(t *testing.T) {
	runtime := NewRuntime(BotConfig{}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	sticker := func(description string) MessageSegment {
		return MessageSegment{Type: "image", Data: map[string]string{"sub_type": "1", "summary": "[动画表情]", recallImageDescriptionKey: description}}
	}
	own := MessageEvent{Kind: EventKindPrivate, UserID: "10001", MessageID: "40001", Outbound: true, Segments: []MessageSegment{sticker("猫猫钻进被窝探头。适合晚安时发")}}
	own.Quoted = &QuotedMessage{MessageID: "40000", Segments: []MessageSegment{sticker("猫猫歪头，表示没听懂")}}

	lines := runtime.historyPromptImageDescriptions(context.Background(), own)
	if len(lines) != 1 || lines[0] != "<sticker>猫猫钻进被窝探头</sticker>" {
		t.Fatalf("own sticker lines = %#v", lines)
	}
	if quoted := runtime.historyQuotedMediaDescriptions(context.Background(), own); len(quoted) != 1 || quoted[0] != "<sticker>猫猫歪头，表示没听懂</sticker>" {
		t.Fatalf("quoted sticker lines = %#v", quoted)
	}
	// 历史检索、媒体索引这些不是拼进对话的地方，自己的表情包照样留着简介。
	if lines := runtime.historyImageCachedDescriptions(context.Background(), own); len(lines) != 2 || !strings.Contains(lines[0], "适合晚安时发") {
		t.Fatalf("cached descriptions should keep own sticker text: %#v", lines)
	}
	inbound := own
	inbound.Outbound = false
	if lines := runtime.historyPromptImageDescriptions(context.Background(), inbound); len(lines) != 1 || lines[0] != "<sticker>猫猫钻进被窝探头。适合晚安时发</sticker>" {
		t.Fatalf("someone else's sticker keeps its description: %#v", lines)
	}
}

// 自己发的表情包在历史里写成和别人一样的 <sticker message_id=…>画面</sticker>，不再是一句
// 「表情包1=你自己发的表情包…，发出去就算说完了」：2026-12-22 线上模型把那句原文当消息发了。
// 模型照抄这行时，发送出口把标签清掉，既不留字也不当成再发一张的指令。
func TestOwnStickerHistoryLineEchoIsNotSent(t *testing.T) {
	runtime := NewRuntime(BotConfig{}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	sticker := MessageSegment{Type: "image", Data: map[string]string{"sub_type": "1", "summary": "[动画表情]", recallImageDescriptionKey: "猫耳少女眯眼抿嘴憋笑。适合想笑又忍住时发"}}
	own := MessageEvent{Kind: EventKindGroup, GroupID: "100200", UserID: "10086", SelfID: "10086", SenderName: "Diana", MessageID: "40001", Outbound: true, Segments: []MessageSegment{sticker}}
	descriptions := runtime.historyPromptImageDescriptions(context.Background(), own)
	line := historyMediaPromptText(own, descriptions, true)
	if strings.Contains(line, "发出去就算说完了") || strings.Contains(line, "你自己发的表情包") || !strings.Contains(line, "<sticker message_id=40001>猫耳少女眯眼抿嘴憋笑</sticker>") {
		t.Fatalf("own sticker history line = %q", line)
	}
	_, body, _ := strings.Cut(line, ": ")
	pending := historyImageTag("40002", ownStickerHistoryLine(""))
	for _, echo := range []string{body, pending, body + "\n我这叫出道即表情"} {
		clean, found := parseStickerMarkup(echo, nil)
		if found.query != "" {
			t.Fatalf("echoed own sticker %q must not pick a sticker, got %q", echo, found.query)
		}
		clean = sanitizeOutgoingPlaceholders(clean, PlatformOneBotV11)
		if strings.Contains(clean, "sticker") || strings.Contains(clean, "憋笑") {
			t.Fatalf("echoed own sticker %q left %q", echo, clean)
		}
	}
	if historyStickerPendingPattern.MatchString(pending) {
		t.Fatalf("own sticker without a picture should not count as a pending description: %q", pending)
	}
}

func TestImageDeliveryFollowsReplyProfileOverride(t *testing.T) {
	store := imageInputModeTestStoreWith("text", "image")
	override := imageInputModeTestStoreWith("text").set.Profiles[0]
	override.ID = "plain"
	store.set.Profiles = append(store.set.Profiles, override)
	r := NewRuntime(BotConfig{}, nilChannel{}, NewPluginManager(), store, nil, nil, nil)
	for _, tc := range []struct {
		profile  string
		wantText bool
	}{{"plain", true}, {"chat", false}, {"unknown", true}} {
		ctx := context.WithValue(context.Background(), replyRuleContextKey{}, tc.profile)
		if got := r.imageDescriptionsInPrompt(ctx, BotConfig{}); got != tc.wantText {
			t.Fatalf("profile=%q text=%v", tc.profile, got)
		}
	}
}

func TestReplyAuditOnlyAttachesImagesToVisionModels(t *testing.T) {
	for _, tc := range []struct {
		modalities []string
		want       bool
	}{{[]string{"text", "image"}, true}, {[]string{"text"}, false}} {
		r := NewRuntime(BotConfig{}, nilChannel{}, NewPluginManager(), imageInputModeTestStoreWith(tc.modalities...), nil, nil, nil)
		if got := r.auditModelsAcceptImages(context.Background()); got != tc.want {
			t.Fatalf("modalities=%v accept=%v", tc.modalities, got)
		}
	}
	if !NewRuntime(BotConfig{}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil).auditModelsAcceptImages(context.Background()) {
		t.Fatal("没有模型配置库时应照原样给图")
	}
}

// 图片描述选「按需」、对话模型又能看图：上下文里的普通图片不再顺手识图，表情包和视频
// 关键帧照旧（它们不附原图）。其余组合维持原样。
func TestContextImagesStayUndescribedOnlyWhenOnDemandAndVisible(t *testing.T) {
	path, _ := writeRecallImageFixture(t)
	image := func(hash string, extra map[string]string) MessageSegment {
		data := map[string]string{"cached_file": path, imageContentSHA256Key: strings.Repeat(hash, 64)}
		for key, value := range extra {
			data[key] = value
		}
		return MessageSegment{Type: "image", Data: data}
	}
	const photo, sticker, frame, quoted = "a", "b", "c", "d"
	for _, tc := range []struct {
		name   string
		cfg    BotConfig
		vision bool
		text   bool
		want   string
	}{
		{name: "on demand, model sees images", vision: true, want: sticker + frame},
		{name: "always", cfg: BotConfig{AutoImageDescription: boolPointer(true)}, vision: true, want: photo + sticker + frame + quoted},
		{name: "on demand, model cannot see", want: photo + sticker + frame + quoted},
		{name: "text mode", cfg: BotConfig{ImageInputMode: ImageInputModeText}, vision: true, want: photo + sticker + frame + quoted},
		{name: "turn fell back to descriptions", vision: true, text: true, want: photo + sticker + frame + quoted},
	} {
		t.Run(tc.name, func(t *testing.T) {
			modality := "text"
			if tc.vision {
				modality = "image"
			}
			r := NewRuntime(tc.cfg, nilChannel{}, NewPluginManager(), imageInputModeTestStoreWith("text", modality), nil, nil, nil)
			r.SetMessageHistoryStore(newRecallImageTestStore())
			// 当作识图协程已经在跑：任务只排队、没人取，下面数的就是入队的图。
			r.historyImageDescWorker = true
			item := MessageEvent{Kind: EventKindGroup, GroupID: "group-1", UserID: "user-1", MessageID: "m_old", Time: time.Now().Unix() - 600, Segments: []MessageSegment{
				image(photo, nil), image(sticker, map[string]string{"sub_type": "1"}), image(frame, map[string]string{"source_type": "video_frame"}),
			}, Quoted: &QuotedMessage{MessageID: "m_quoted", Segments: []MessageSegment{image(quoted, nil)}}}
			current := MessageEvent{Kind: EventKindGroup, GroupID: "group-1", UserID: "user-2", MessageID: "m_now", Time: time.Now().Unix()}
			ctx := context.Background()
			if tc.text {
				ctx = withImageTextMode(ctx, r, current)
			}
			r.prioritizePromptHistoryImages(ctx, current, r.effectiveConfigForEvent(current), []MessageEvent{item}, nil)
			got := queuedImageHashes(r)
			if got != tc.want {
				t.Fatalf("queued %q, want %q", got, tc.want)
			}
			if len(item.Segments) != 3 || len(item.Quoted.Segments) != 1 {
				t.Fatal("filtering must not modify the history event")
			}
		})
	}
}

// queuedImageHashes 列出排进队列的识图任务，每张取哈希首字符，按字母排好。
func queuedImageHashes(r *Runtime) string {
	r.historyImageDescMu.Lock()
	defer r.historyImageDescMu.Unlock()
	var hashes []string
	for hash := range r.historyImageDescJobs {
		hashes = append(hashes, hash[:1])
	}
	slices.Sort(hashes)
	return strings.Join(hashes, "")
}
