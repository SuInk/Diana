// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package webui

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SuInk/diana/model/assistant"
	"github.com/SuInk/diana/model/storage"

	"github.com/gin-gonic/gin"
)

func TestAssistantEventsEndpointReturnsDurableDecisionReasons(t *testing.T) {
	store, err := storage.NewSQLiteStore(filepath.Join(t.TempDir(), "assistant-events.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()

	ctx := context.Background()
	event := assistant.MessageEvent{
		Kind:       assistant.EventKindGroup,
		GroupID:    "10001",
		UserID:     "20002",
		MessageID:  "30003",
		SenderName: "测试成员",
		Time:       time.Now().Add(-time.Minute).Unix(),
		RawMessage: "为什么不回复",
	}
	if _, inserted, err := store.EnqueueInboundEvent(ctx, "group:10001", event); err != nil || !inserted {
		t.Fatalf("enqueue inserted=%v err=%v", inserted, err)
	}
	item, ok, err := store.ClaimNextInboundEvent(ctx, "events-test", time.Now().Add(time.Minute))
	if err != nil || !ok {
		t.Fatalf("claim ok=%v err=%v", ok, err)
	}
	if err := store.CompleteInboundEvent(ctx, item.ID, "events-test", "ignored_member_level"); err != nil {
		t.Fatal(err)
	}
	if err := store.RecordInboundEventAudit(ctx, assistant.EventRecord{
		Kind:      event.Kind,
		GroupID:   event.GroupID,
		UserID:    event.UserID,
		MessageID: event.MessageID,
		Decision:  "not_replied",
		Reason:    "发送者群等级为 2，低于本群最低回复等级 5",
		Duration:  87,
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.AppendLog(ctx, storage.AppLogEntry{
		Action:    "llm_usage",
		Target:    event.MessageID,
		CreatedAt: time.Now().UTC(),
		Metadata:  map[string]any{"input_tokens": 60, "output_tokens": 15},
	}); err != nil {
		t.Fatal(err)
	}

	gin.SetMode(gin.TestMode)
	router := gin.New()
	handler := &BotHandler{sqlite: store}
	router.GET("/api/assistant/events", handler.listEvents)
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/api/assistant/events?range=24h&result=not_replied&page=1&limit=20", nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	var response assistantEventsResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.Result != "not_replied" || response.Total != 1 || response.FilteredTotal != 1 || response.NotReplied != 1 || response.HasMore || len(response.Events) != 1 {
		t.Fatalf("response=%+v", response)
	}
	if response.LLMCalls != 1 || response.InputTokens != 60 || response.OutputTokens != 15 || response.TotalTokens != 75 {
		t.Fatalf("response token totals=%+v", response)
	}
	detail := response.Events[0]
	if detail.Decision != "not_replied" || detail.Handled || detail.Reason != "发送者群等级为 2，低于本群最低回复等级 5" || detail.DurationMS != 87 {
		t.Fatalf("detail=%+v", detail)
	}
	if detail.SenderName != "测试成员" || detail.Text != "为什么不回复" {
		t.Fatalf("message detail=%+v", detail)
	}
	if detail.LLMCalls != 1 || detail.TotalTokens != 75 {
		t.Fatalf("message token usage=%+v", detail)
	}
}

func TestAssistantEventsEndpointReturnsTelegramSenderAvatarProxy(t *testing.T) {
	store, err := storage.NewSQLiteStore(filepath.Join(t.TempDir(), "assistant-events-telegram-avatar.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()

	event := assistant.MessageEvent{
		Platform:   assistant.PlatformTelegram,
		ProfileID:  "tg",
		Kind:       assistant.EventKindGroup,
		GroupID:    "-1001",
		UserID:     "12345",
		MessageID:  "telegram-avatar-event",
		SenderName: "Telegram 用户",
		Time:       time.Now().Unix(),
		RawMessage: "头像测试",
	}
	if _, inserted, err := store.EnqueueInboundEvent(context.Background(), "group:-1001", event); err != nil || !inserted {
		t.Fatalf("enqueue inserted=%v err=%v", inserted, err)
	}
	private := event
	private.Kind = assistant.EventKindPrivate
	private.GroupID = ""
	private.UserID = "67890"
	private.MessageID = "telegram-avatar-private"
	if _, inserted, err := store.EnqueueInboundEvent(context.Background(), "private:67890", private); err != nil || !inserted {
		t.Fatalf("enqueue private inserted=%v err=%v", inserted, err)
	}

	pngBody := []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a, 1, 2, 3, 4}
	runtime := &memberAvatarStubRuntime{avatar: assistant.GroupAvatar{Data: pngBody, ContentType: "image/png"}, found: true}
	telegram := assistant.DefaultBotConfig()
	telegram.ID = "tg"
	telegram.Platform = assistant.PlatformTelegram
	handler := &BotHandler{sqlite: store, runtime: runtime, profiles: NewMemoryBotProfileStore(telegram)}

	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.GET("/api/assistant/events", handler.listEvents)
	handler.registerAvatarRoutes(router)

	listRecorder := httptest.NewRecorder()
	router.ServeHTTP(listRecorder, httptest.NewRequest(http.MethodGet, "/api/assistant/events?range=24h", nil))
	if listRecorder.Code != http.StatusOK {
		t.Fatalf("list status=%d body=%s", listRecorder.Code, listRecorder.Body.String())
	}
	var response assistantEventsResponse
	if err := json.Unmarshal(listRecorder.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if len(response.Events) != 2 {
		t.Fatalf("events=%+v", response.Events)
	}
	// 会话筛选器里的私聊也要带头像，按私聊所属的机器人拼地址。
	if len(response.PrivateChats) != 1 || response.PrivateChats[0].AvatarURL != "/api/assistant/avatars/member/67890?bot_profile_id=tg" {
		t.Fatalf("private chats=%+v", response.PrivateChats)
	}
	var avatarURL string
	for _, item := range response.Events {
		if item.UserID == "12345" {
			avatarURL = item.SenderAvatarURL
		}
	}
	if avatarURL != "/api/assistant/avatars/member/12345?bot_profile_id=tg" {
		t.Fatalf("sender avatar URL=%q", avatarURL)
	}
	if strings.Contains(avatarURL, "api.telegram.org") || strings.Contains(avatarURL, "bot-token") {
		t.Fatalf("sender avatar URL leaked Telegram credentials: %q", avatarURL)
	}

	avatarRecorder := httptest.NewRecorder()
	router.ServeHTTP(avatarRecorder, httptest.NewRequest(http.MethodGet, avatarURL, nil))
	if avatarRecorder.Code != http.StatusOK || avatarRecorder.Header().Get("Content-Type") != "image/png" {
		t.Fatalf("avatar status=%d type=%q body=%q", avatarRecorder.Code, avatarRecorder.Header().Get("Content-Type"), avatarRecorder.Body.String())
	}
	if !bytes.Equal(avatarRecorder.Body.Bytes(), pngBody) {
		t.Fatal("avatar body differs from Telegram channel response")
	}
	if runtime.gotProfile != "tg" || runtime.gotUser != "12345" {
		t.Fatalf("profile=%q user=%q", runtime.gotProfile, runtime.gotUser)
	}
}

func TestAssistantEventImageEndpointServesCachedImageWithoutLeakingSource(t *testing.T) {
	store, err := storage.NewSQLiteStore(filepath.Join(t.TempDir(), "assistant-event-image.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()

	imagePath := filepath.Join(t.TempDir(), "cached.png")
	file, err := os.Create(imagePath)
	if err != nil {
		t.Fatal(err)
	}
	picture := image.NewRGBA(image.Rect(0, 0, 2, 2))
	picture.Set(0, 0, color.RGBA{R: 220, G: 40, B: 80, A: 255})
	if err := png.Encode(file, picture); err != nil {
		_ = file.Close()
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}

	event := assistant.MessageEvent{
		Platform: assistant.PlatformOneBotV11, Kind: assistant.EventKindGroup,
		GroupID: "group-1", UserID: "user-1", MessageID: "image-message", Time: time.Now().Unix(),
		RawMessage: "[CQ:image,summary=&#91;测试图片&#93;,url=https://expired.example/image.png]",
		Segments: []assistant.MessageSegment{{Type: "image", Data: map[string]string{
			"summary": "[测试图片]", "cached_file": imagePath, "url": "https://expired.example/image.png",
		}}},
	}
	eventID, inserted, err := store.EnqueueInboundEvent(context.Background(), "group:group-1", event)
	if err != nil || !inserted {
		t.Fatalf("enqueue inserted=%v err=%v", inserted, err)
	}

	gin.SetMode(gin.TestMode)
	router := gin.New()
	handler := &BotHandler{sqlite: store}
	router.GET("/api/assistant/events", handler.listEvents)
	router.GET("/api/assistant/events/:id/images/:index", handler.eventImage)

	listRecorder := httptest.NewRecorder()
	router.ServeHTTP(listRecorder, httptest.NewRequest(http.MethodGet, "/api/assistant/events?range=24h", nil))
	if listRecorder.Code != http.StatusOK {
		t.Fatalf("list status=%d body=%s", listRecorder.Code, listRecorder.Body.String())
	}
	if strings.Contains(listRecorder.Body.String(), imagePath) || strings.Contains(listRecorder.Body.String(), "expired.example") || strings.Contains(listRecorder.Body.String(), "CQ:image") {
		t.Fatalf("event list leaked raw image source: %s", listRecorder.Body.String())
	}
	var response assistantEventsResponse
	if err := json.Unmarshal(listRecorder.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if len(response.Events) != 1 || response.Events[0].Text != "" || len(response.Events[0].Images) != 1 {
		t.Fatalf("response=%+v", response)
	}

	imageRecorder := httptest.NewRecorder()
	imageURL := "/api/assistant/events/" + eventID + "/images/1"
	router.ServeHTTP(imageRecorder, httptest.NewRequest(http.MethodGet, imageURL, nil))
	if imageRecorder.Code != http.StatusOK || imageRecorder.Header().Get("Content-Type") != "image/png" {
		t.Fatalf("image status=%d type=%q body=%q", imageRecorder.Code, imageRecorder.Header().Get("Content-Type"), imageRecorder.Body.String())
	}
	if imageRecorder.Header().Get("X-Content-Type-Options") != "nosniff" || !strings.Contains(imageRecorder.Header().Get("Cache-Control"), "private") {
		t.Fatalf("image headers=%v", imageRecorder.Header())
	}
	want, err := os.ReadFile(imagePath)
	if err != nil {
		t.Fatal(err)
	}
	if string(imageRecorder.Body.Bytes()) != string(want) {
		t.Fatal("event image body differs from cached file")
	}

	thumbnailRecorder := httptest.NewRecorder()
	router.ServeHTTP(thumbnailRecorder, httptest.NewRequest(http.MethodGet, imageURL+"?thumbnail=1", nil))
	if thumbnailRecorder.Code != http.StatusOK || thumbnailRecorder.Header().Get("Content-Type") != "image/png" {
		t.Fatalf("thumbnail status=%d type=%q body=%q", thumbnailRecorder.Code, thumbnailRecorder.Header().Get("Content-Type"), thumbnailRecorder.Body.String())
	}
	thumbnail, _, err := image.Decode(bytes.NewReader(thumbnailRecorder.Body.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	if got := thumbnail.Bounds().Size(); got.X != 2 || got.Y != 2 {
		t.Fatalf("thumbnail size=%v", got)
	}

	missingRecorder := httptest.NewRecorder()
	router.ServeHTTP(missingRecorder, httptest.NewRequest(http.MethodGet, "/api/assistant/events/"+eventID+"/images/2", nil))
	if missingRecorder.Code != http.StatusNotFound {
		t.Fatalf("missing image status=%d body=%s", missingRecorder.Code, missingRecorder.Body.String())
	}
}

// 机器人这一轮发的图（比如表情包）要能在事件记录里点开看；列表里只给序号和标签，
// 不下发服务器上的本地路径。
func TestAssistantEventOutboundImageEndpoint(t *testing.T) {
	store, err := storage.NewSQLiteStore(filepath.Join(t.TempDir(), "assistant-outbound-image.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()

	stickerPath := filepath.Join(t.TempDir(), "sticker.png")
	file, err := os.Create(stickerPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := png.Encode(file, image.NewRGBA(image.Rect(0, 0, 3, 3))); err != nil {
		_ = file.Close()
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}

	// 发给协议端的分享地址用的是协议端视角的主机名（生产上是 host.docker.internal），
	// WebUI 进程自己解析不了，得认出本机分享、直接读文件。
	mediaStore := assistant.NewLocalMediaStore("http://onebot-side.invalid:18080/media/resolver")
	sharedURL, shared := mediaStore.Share(stickerPath, time.Hour)
	if !shared {
		t.Fatal("share sticker failed")
	}

	ctx := context.Background()
	event := assistant.MessageEvent{
		Platform: assistant.PlatformOneBotV11, Kind: assistant.EventKindGroup,
		GroupID: "group-1", UserID: "user-1", MessageID: "sticker-request", Time: time.Now().Unix(), RawMessage: "来个表情",
	}
	eventID, inserted, err := store.EnqueueInboundEvent(ctx, "group:group-1", event)
	if err != nil || !inserted {
		t.Fatalf("enqueue inserted=%v err=%v", inserted, err)
	}
	if err := store.RecordInboundEventAudit(ctx, assistant.EventRecord{
		Kind: assistant.EventKindGroup, GroupID: "group-1", UserID: "user-1", MessageID: "sticker-request",
		Decision: "replied", Handled: true,
		Delivery: assistant.OutboundDelivery{Messages: 1, Images: 3, Media: []assistant.OutboundMedia{
			{Kind: "image", Label: "表情包：无语", Source: stickerPath},
			{Kind: "image", Label: "生成的图", Inline: true},
			{Kind: "image", Label: "[动画表情]", Source: sharedURL},
		}},
	}); err != nil {
		t.Fatal(err)
	}

	gin.SetMode(gin.TestMode)
	router := gin.New()
	handler := &BotHandler{sqlite: store, localMedia: mediaStore}
	router.GET("/api/assistant/events", handler.listEvents)
	router.GET("/api/assistant/events/:id/outbound-images/:index", handler.eventOutboundImage)

	listRecorder := httptest.NewRecorder()
	router.ServeHTTP(listRecorder, httptest.NewRequest(http.MethodGet, "/api/assistant/events?range=24h", nil))
	if listRecorder.Code != http.StatusOK || strings.Contains(listRecorder.Body.String(), stickerPath) {
		t.Fatalf("list status=%d leaked path: %s", listRecorder.Code, listRecorder.Body.String())
	}
	var response assistantEventsResponse
	if err := json.Unmarshal(listRecorder.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if len(response.Events) != 1 || len(response.Events[0].Delivery.Media) != 3 || response.Events[0].Delivery.Media[0].Label != "表情包：无语" {
		t.Fatalf("events = %+v", response.Events)
	}

	want, _ := os.ReadFile(stickerPath)
	for _, index := range []string{"1", "3"} {
		imageRecorder := httptest.NewRecorder()
		router.ServeHTTP(imageRecorder, httptest.NewRequest(http.MethodGet, "/api/assistant/events/"+eventID+"/outbound-images/"+index, nil))
		if imageRecorder.Code != http.StatusOK || imageRecorder.Header().Get("Content-Type") != "image/png" || !bytes.Equal(imageRecorder.Body.Bytes(), want) {
			t.Fatalf("image %s status=%d type=%q", index, imageRecorder.Code, imageRecorder.Header().Get("Content-Type"))
		}
	}
	for _, index := range []string{"2", "4"} {
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/api/assistant/events/"+eventID+"/outbound-images/"+index, nil))
		if recorder.Code != http.StatusNotFound {
			t.Fatalf("index %s status=%d", index, recorder.Code)
		}
	}
}

func TestEventRasterImageContentTypeRejectsSVG(t *testing.T) {
	for _, contentType := range []string{"image/png", "image/gif", "image/webp", "image/avif; charset=binary"} {
		if got, ok := eventRasterImageContentType(contentType); !ok || !strings.HasPrefix(contentType, got) {
			t.Fatalf("eventRasterImageContentType(%q) = %q, %v", contentType, got, ok)
		}
	}
	for _, contentType := range []string{"image/svg+xml", "text/html", "application/octet-stream", ""} {
		if got, ok := eventRasterImageContentType(contentType); ok || got != "" {
			t.Fatalf("eventRasterImageContentType(%q) = %q, %v", contentType, got, ok)
		}
	}
}

func TestEventImageThumbnailPreservesAspectRatioAndBounds(t *testing.T) {
	source := image.NewRGBA(image.Rect(0, 0, 640, 320))
	source.Set(0, 0, color.RGBA{R: 220, G: 40, B: 80, A: 255})
	var original bytes.Buffer
	if err := png.Encode(&original, source); err != nil {
		t.Fatal(err)
	}
	thumbnail, contentType, err := eventImageThumbnail(original.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	if contentType != "image/png" || len(thumbnail) >= original.Len() {
		t.Fatalf("contentType=%q thumbnail=%d original=%d", contentType, len(thumbnail), original.Len())
	}
	decoded, _, err := image.Decode(bytes.NewReader(thumbnail))
	if err != nil {
		t.Fatal(err)
	}
	if got := decoded.Bounds().Size(); got.X != 192 || got.Y != 96 {
		t.Fatalf("thumbnail size=%v, want 192x96", got)
	}
}

func TestAssistantEventsRangeValidation(t *testing.T) {
	now := time.Now()
	for _, rangeID := range []string{"1h", "24h", "7d", "30d", "all"} {
		since, ok := assistantEventsSince(rangeID, now)
		if !ok || (rangeID == "all") != since.IsZero() {
			t.Fatalf("range %q since=%v ok=%v", rangeID, since, ok)
		}
	}
	if _, ok := assistantEventsSince("90m", now); ok {
		t.Fatal("unsupported range accepted")
	}
}

func TestAssistantEventsRejectsUnsupportedResultFilter(t *testing.T) {
	store, err := storage.NewSQLiteStore(filepath.Join(t.TempDir(), "assistant-events-filter.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()

	gin.SetMode(gin.TestMode)
	router := gin.New()
	handler := &BotHandler{sqlite: store}
	router.GET("/api/assistant/events", handler.listEvents)
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/api/assistant/events?range=24h&result=failed", nil))
	if recorder.Code != http.StatusBadRequest || !strings.Contains(recorder.Body.String(), "result") {
		t.Fatalf("status=%d body=%s", recorder.Code, recorder.Body.String())
	}
}

func TestAssistantEventsErrorFilterClassifiesLegacyProcessingError(t *testing.T) {
	store, err := storage.NewSQLiteStore(filepath.Join(t.TempDir(), "assistant-events-legacy-error.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()

	ctx := context.Background()
	event := assistant.MessageEvent{
		Kind: assistant.EventKindGroup, GroupID: "group-1", UserID: "user-1",
		MessageID: "legacy-error", Time: time.Now().Unix(), RawMessage: "帮我看这张图",
	}
	if _, inserted, err := store.EnqueueInboundEvent(ctx, "group:group-1", event); err != nil || !inserted {
		t.Fatalf("enqueue inserted=%v err=%v", inserted, err)
	}
	item, ok, err := store.ClaimNextInboundEvent(ctx, "events-test", time.Now().Add(time.Minute))
	if err != nil || !ok {
		t.Fatalf("claim ok=%v err=%v", ok, err)
	}
	if err := store.CompleteInboundEvent(ctx, item.ID, "events-test", "ignored"); err != nil {
		t.Fatal(err)
	}
	if err := store.RecordInboundEventAudit(ctx, assistant.EventRecord{
		Kind: event.Kind, GroupID: event.GroupID, UserID: event.UserID,
		MessageID: event.MessageID, Error: "图片源不可读取",
	}); err != nil {
		t.Fatal(err)
	}

	gin.SetMode(gin.TestMode)
	router := gin.New()
	handler := &BotHandler{sqlite: store}
	router.GET("/api/assistant/events", handler.listEvents)
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/api/assistant/events?range=24h&result=error", nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	var response assistantEventsResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.FilteredTotal != 1 || len(response.Events) != 1 || response.Events[0].Decision != "error" || !strings.Contains(response.Events[0].Reason, "图片源不可读取") {
		t.Fatalf("response=%+v", response)
	}
}

func TestAssistantEventsDoesNotReportUnconfirmedLegacyErrorReplyAsReplied(t *testing.T) {
	store, err := storage.NewSQLiteStore(filepath.Join(t.TempDir(), "assistant-events-unconfirmed-error.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	ctx := context.Background()
	event := assistant.MessageEvent{
		Kind: assistant.EventKindGroup, GroupID: "group-1", UserID: "user-1",
		MessageID: "legacy-error-reply", Time: time.Now().Unix(), RawMessage: "帮我看图",
	}
	if _, inserted, err := store.EnqueueInboundEvent(ctx, "group:group-1", event); err != nil || !inserted {
		t.Fatalf("enqueue inserted=%v err=%v", inserted, err)
	}
	item, ok, err := store.ClaimNextInboundEvent(ctx, "events-test", time.Now().Add(time.Minute))
	if err != nil || !ok {
		t.Fatalf("claim ok=%v err=%v", ok, err)
	}
	if err := store.CompleteInboundEvent(ctx, item.ID, "events-test", "error_replied"); err != nil {
		t.Fatal(err)
	}
	if err := store.RecordInboundEventAudit(ctx, assistant.EventRecord{
		Kind: event.Kind, GroupID: event.GroupID, UserID: event.UserID, MessageID: event.MessageID,
		Decision: "replied", Reason: "旧版直接记为已回复", Error: "图片读取失败",
	}); err != nil {
		t.Fatal(err)
	}

	gin.SetMode(gin.TestMode)
	router := gin.New()
	handler := &BotHandler{sqlite: store}
	router.GET("/api/assistant/events", handler.listEvents)
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/api/assistant/events?range=24h&result=error", nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	var response assistantEventsResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.Replied != 0 || response.Errors != 1 || len(response.Events) != 1 || response.Events[0].Handled || response.Events[0].Decision != "error" {
		t.Fatalf("response=%+v", response)
	}
	if !strings.Contains(response.Events[0].Reason, "没有可核验的 ACK") {
		t.Fatalf("reason=%q", response.Events[0].Reason)
	}
}

func TestAssistantEventTraceEndpointReturnsDebugSteps(t *testing.T) {
	store, err := storage.NewSQLiteStore(filepath.Join(t.TempDir(), "assistant-event-trace.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	ctx := context.Background()
	event := assistant.MessageEvent{
		Platform:  "onebot-v11",
		ProfileID: "onebot-main",
		Kind:      assistant.EventKindGroup,
		GroupID:   "group-1",
		UserID:    "user-1",
		MessageID: "message-1",
		Time:      time.Now().Unix(),
	}
	eventID, inserted, err := store.EnqueueInboundEvent(ctx, "group:group-1", event)
	if err != nil || !inserted {
		t.Fatalf("enqueue inserted=%v err=%v", inserted, err)
	}
	if err := store.AppendLog(ctx, storage.AppLogEntry{
		Kind: storage.LogKindDebug, Action: "debug_trace", Target: event.MessageID, Message: "模型请求完成",
		Metadata: map[string]any{
			"phase": "model_request", "platform": event.Platform, "profile_id": event.ProfileID,
			"kind": "group", "group_id": event.GroupID, "user_id": event.UserID, "message_id": event.MessageID,
		},
	}); err != nil {
		t.Fatal(err)
	}
	gin.SetMode(gin.TestMode)
	router := gin.New()
	handler := &BotHandler{sqlite: store}
	router.GET("/api/assistant/events/:id/trace", handler.eventTrace)
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/api/assistant/events/"+eventID+"/trace", nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	var response assistantEventTraceResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.EventID != eventID || response.MessageID != event.MessageID || len(response.Steps) != 1 {
		t.Fatalf("response=%+v", response)
	}
}

// 12-15 一轮回复 250 步、轨迹 16MB，列表接口过隧道 30 多秒。列表里大请求只留字节数，
// 点开那一步再按 ID 取完整记录；小请求照旧随列表下发。
func TestAssistantEventTraceOmitsLargeRequestsAndServesStep(t *testing.T) {
	store, err := storage.NewSQLiteStore(filepath.Join(t.TempDir(), "assistant-event-trace-compact.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	ctx := context.Background()
	event := assistant.MessageEvent{
		Platform: "onebot-v11", ProfileID: "onebot-main", Kind: assistant.EventKindGroup,
		GroupID: "100200301", UserID: "10001", MessageID: "message-1", Time: time.Now().Unix(),
	}
	eventID, inserted, err := store.EnqueueInboundEvent(ctx, "group:100200301", event)
	if err != nil || !inserted {
		t.Fatalf("enqueue inserted=%v err=%v", inserted, err)
	}
	big := map[string]any{"messages": []any{map[string]any{"role": "user", "content": strings.Repeat("上下文", 3000)}}}
	small := map[string]any{"prompt": "雨夜电车"}
	for index, request := range []map[string]any{big, small} {
		if err := store.AppendLog(ctx, storage.AppLogEntry{
			Kind: storage.LogKindDebug, Action: "debug_trace", Target: event.MessageID, Message: "模型请求完成",
			Metadata: map[string]any{
				"phase": "model_request", "platform": event.Platform, "profile_id": event.ProfileID,
				"kind": "group", "group_id": event.GroupID, "user_id": event.UserID, "message_id": event.MessageID,
				"sequence": index + 1, "request": request, "response": map[string]any{"text": "好"},
			},
		}); err != nil {
			t.Fatal(err)
		}
	}
	gin.SetMode(gin.TestMode)
	router := gin.New()
	handler := &BotHandler{sqlite: store}
	router.GET("/api/assistant/events/:id/trace", handler.eventTrace)
	router.GET("/api/assistant/events/:id/trace/steps/:step", handler.eventTraceStep)

	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/api/assistant/events/"+eventID+"/trace", nil))
	var response assistantEventTraceResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil || len(response.Steps) != 2 {
		t.Fatalf("status=%d err=%v body=%.300s", recorder.Code, err, recorder.Body.String())
	}
	var omitted storage.AppLogEntry
	for _, step := range response.Steps {
		_, hasRequest := step.Metadata["request"]
		_, marked := step.Metadata[traceRequestOmittedKey]
		switch {
		case step.Metadata["sequence"] == float64(1):
			if hasRequest || !marked || step.Metadata["response"] == nil {
				t.Fatalf("large request should be omitted but response kept: %+v", step.Metadata)
			}
			omitted = step
		case !hasRequest || marked:
			t.Fatalf("small request should stay inline: %+v", step.Metadata)
		}
	}
	if recorder.Body.Len() > 8<<10 {
		t.Fatalf("trace list still carries the big request: %d bytes", recorder.Body.Len())
	}

	recorder = httptest.NewRecorder()
	router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/api/assistant/events/"+eventID+"/trace/steps/"+omitted.ID, nil))
	var detail struct {
		Step storage.AppLogEntry `json:"step"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &detail); err != nil || recorder.Code != http.StatusOK {
		t.Fatalf("status=%d err=%v", recorder.Code, err)
	}
	if request, _ := detail.Step.Metadata["request"].(map[string]any); request == nil {
		t.Fatalf("step endpoint should return the full request: %+v", detail.Step.Metadata)
	}
	recorder = httptest.NewRecorder()
	router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/api/assistant/events/"+eventID+"/trace/steps/missing", nil))
	if recorder.Code != http.StatusNotFound {
		t.Fatalf("missing step status=%d", recorder.Code)
	}
}

// 事件页按群筛选：列表、计数和上下文预算都要跟着这个群走。
func TestListEventsFiltersByGroupAndReportsContextBudget(t *testing.T) {
	store, err := storage.NewSQLiteStore(filepath.Join(t.TempDir(), "events-group-filter.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()

	ctx := context.Background()
	for _, seed := range []struct{ groupID, messageID string }{
		{"111", "m-111-a"},
		{"111", "m-111-b"},
		{"222", "m-222-a"},
	} {
		event := assistant.MessageEvent{
			Kind: assistant.EventKindGroup, GroupID: seed.groupID, UserID: "20002",
			MessageID: seed.messageID, SenderName: "测试成员",
			Time: time.Now().Add(-time.Minute).Unix(), RawMessage: "在吗",
		}
		if _, inserted, err := store.EnqueueInboundEvent(ctx, "group:"+seed.groupID, event); err != nil || !inserted {
			t.Fatalf("enqueue inserted=%v err=%v", inserted, err)
		}
	}

	gin.SetMode(gin.TestMode)
	router := gin.New()
	handler := &BotHandler{sqlite: store, runtime: assistant.NewRuntime(
		assistant.BotConfig{MaxContextTokens: 128000}, fakeChannel{}, assistant.NewPluginManager(), nil, nil, nil, nil)}
	router.GET("/api/assistant/events", handler.listEvents)

	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/assistant/events?range=24h&group=111", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var payload assistantEventsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Group != "111" {
		t.Fatalf("group = %q", payload.Group)
	}
	for _, event := range payload.Events {
		if event.GroupID != "111" {
			t.Fatalf("leaked event from group %q", event.GroupID)
		}
	}
	if payload.ContextBudget == nil {
		t.Fatal("筛了群却没给上下文预算")
	}
	if payload.ContextBudget.GroupID != "111" || len(payload.ContextBudget.Layers) == 0 {
		t.Fatalf("context budget = %#v", payload.ContextBudget)
	}

	// 不筛群时没有「这个群的预算」可言，不该给一个看起来像的数字。
	plain := httptest.NewRecorder()
	router.ServeHTTP(plain, httptest.NewRequest(http.MethodGet, "/api/assistant/events?range=24h", nil))
	var all assistantEventsResponse
	if err := json.Unmarshal(plain.Body.Bytes(), &all); err != nil {
		t.Fatal(err)
	}
	if all.ContextBudget != nil {
		t.Fatalf("没筛群却给了预算：%#v", all.ContextBudget)
	}
	if all.Groups == nil {
		t.Fatal("筛选器缺少可选群列表")
	}
}

func TestAssistantEventsEndpointSupportsExtendedAndCustomRanges(t *testing.T) {
	store, err := storage.NewSQLiteStore(filepath.Join(t.TempDir(), "assistant-events-ranges.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()

	base := time.Date(2026, 8, 10, 12, 0, 0, 0, time.UTC)
	if _, inserted, err := store.EnqueueInboundEvent(context.Background(), "group:10001", assistant.MessageEvent{
		Kind:       assistant.EventKindGroup,
		GroupID:    "10001",
		UserID:     "20002",
		MessageID:  "custom-window-hit",
		Time:       base.Unix(),
		RawMessage: "窗口命中",
	}); err != nil || !inserted {
		t.Fatalf("enqueue inserted=%v err=%v", inserted, err)
	}

	gin.SetMode(gin.TestMode)
	router := gin.New()
	handler := &BotHandler{sqlite: store}
	router.GET("/api/assistant/events", handler.listEvents)

	for _, query := range []string{
		"?range=today",
		"?range=12h",
		"?range=90d",
		"?range=365d",
		"?range=custom&since=2026-08-10T00:00:00Z&until=2026-08-11T00:00:00Z",
	} {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/assistant/events"+query, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("query %s status=%d body=%s", query, rec.Code, rec.Body.String())
		}
	}

	custom := httptest.NewRecorder()
	router.ServeHTTP(custom, httptest.NewRequest(http.MethodGet, "/api/assistant/events?range=custom&since=2026-08-10T00:00:00Z&until=2026-08-11T00:00:00Z", nil))
	var resp assistantEventsResponse
	if err := json.Unmarshal(custom.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Total != 1 || len(resp.Events) != 1 || resp.Events[0].MessageID != "custom-window-hit" {
		t.Fatalf("unexpected custom events response: %+v", resp)
	}
}

type recentEventsStubRuntime struct {
	BotRuntime
	status assistant.RuntimeStatus
}

func (r recentEventsStubRuntime) Status() assistant.RuntimeStatus {
	return r.status
}

func (r recentEventsStubRuntime) CallOneBotAPI(context.Context, string, map[string]any) (map[string]any, error) {
	return map[string]any{"data": []any{}}, nil
}

func TestAssistantEventsPrefersNewestLiveReasonOverStalePlaceholder(t *testing.T) {
	store, err := storage.NewSQLiteStore(filepath.Join(t.TempDir(), "assistant-events-live-reason.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()

	ctx := context.Background()
	now := time.Now()
	event := assistant.MessageEvent{
		ProfileID:  "bot-qq",
		Platform:   assistant.PlatformQQOfficial,
		Kind:       assistant.EventKindGroup,
		GroupID:    "G-1",
		UserID:     "U-1",
		MessageID:  "ROBOT1.0_msg_parked",
		Time:       now.Unix(),
		RawMessage: "分享一条链接",
	}
	if _, inserted, err := store.EnqueueInboundEvent(ctx, "group:G-1", event); err != nil || !inserted {
		t.Fatalf("enqueue inserted=%v err=%v", inserted, err)
	}
	item, ok, err := store.ClaimNextInboundEvent(ctx, "events-test", now.Add(time.Minute))
	if err != nil || !ok {
		t.Fatalf("claim ok=%v err=%v", ok, err)
	}
	if err := store.CompleteInboundEvent(ctx, item.ID, "events-test", "merged_into_backlog_turn"); err != nil {
		t.Fatal(err)
	}
	finalReason := "在跟机器人说话：否，只是分享链接，没有点名、@或回复机器人"
	if err := store.RecordInboundEventAudit(ctx, assistant.EventRecord{
		ProfileID: event.ProfileID,
		Platform:  event.Platform,
		Kind:      event.Kind,
		GroupID:   event.GroupID,
		UserID:    event.UserID,
		MessageID: event.MessageID,
		Outcome:   "ignored",
		Decision:  "not_replied",
		Reason:    finalReason,
	}); err != nil {
		t.Fatal(err)
	}

	// RecentEvents 按最新在前排列：下标 0 是评分完成后的真实结论，下标 1 是入队时留下的等待判断占位。
	runtime := recentEventsStubRuntime{
		status: assistant.RuntimeStatus{
			RecentEvents: []assistant.EventRecord{
				{
					At:        now.Add(3 * time.Second),
					ProfileID: event.ProfileID,
					Platform:  event.Platform,
					Kind:      event.Kind,
					GroupID:   event.GroupID,
					UserID:    event.UserID,
					MessageID: event.MessageID,
					Outcome:   "ignored",
					Decision:  "not_replied",
					Reason:    finalReason,
				},
				{
					At:        now,
					ProfileID: event.ProfileID,
					Platform:  event.Platform,
					Kind:      event.Kind,
					GroupID:   event.GroupID,
					UserID:    event.UserID,
					MessageID: event.MessageID,
					Outcome:   "merged_into_backlog_turn",
					Decision:  "not_replied",
					Reason:    "排队等接话判断：等群里安静下来，和前后几条一起判断一次要不要接话。评完这里会换成结论",
				},
			},
		},
	}

	gin.SetMode(gin.TestMode)
	router := gin.New()
	handler := &BotHandler{sqlite: store, runtime: runtime}
	router.GET("/api/assistant/events", handler.listEvents)

	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/assistant/events?range=24h", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var resp assistantEventsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if len(resp.Events) != 1 || resp.Events[0].Reason != finalReason {
		t.Fatalf("event reason = %q, want newest verdict %q", resp.Events[0].Reason, finalReason)
	}
}
