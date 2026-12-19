package assistant

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTelegramAlbumMixedSources(t *testing.T) {
	path := filepath.Join(t.TempDir(), "photo.jpg")
	if err := os.WriteFile(path, []byte("test-image-bytes"), 0600); err != nil {
		t.Fatal(err)
	}
	var media []map[string]string
	var upload, chat, topic, method string
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			t.Error(err)
			return
		}
		defer r.MultipartForm.RemoveAll()
		if err := json.Unmarshal([]byte(r.FormValue("media")), &media); err != nil {
			t.Error(err)
		}
		file, _, err := r.FormFile("photo0")
		if err != nil {
			t.Error(err)
			return
		}
		defer file.Close()
		body, _ := io.ReadAll(file)
		upload = string(body)
		chat, topic, method = r.FormValue("chat_id"), r.FormValue("message_thread_id"), filepath.Base(r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"result":[{"message_id":11},{"message_id":12},{"message_id":13}]}`))
	}))
	defer api.Close()
	channel := NewTelegramChannel(TelegramConfig{BotToken: "test", APIBaseURL: api.URL})
	msg := OutgoingMessage{Platform: PlatformTelegram, GroupID: "-100123", MessageThreadID: "77", ImageAlbum: true, ImageURLs: []string{path, "https://example.com/photo.jpg", "telegram-file-id"}}
	if telegramMessageNeedsSteps(msg) {
		t.Fatal("album would be split into single images")
	}
	result, err := channel.SendWithResult(context.Background(), msg)
	if err != nil {
		t.Fatal(err)
	}
	if method != "sendMediaGroup" || chat != "-100123" || topic != "77" || upload != "test-image-bytes" {
		t.Fatalf("wrong upload %s %s %s %s", method, chat, topic, upload)
	}
	if len(media) != 3 || media[0]["media"] != "attach://photo0" || media[1]["media"] != msg.ImageURLs[1] || media[2]["media"] != "telegram-file-id" {
		t.Fatalf("media=%+v", media)
	}
	if apiMessageID(result) != "11" {
		t.Fatalf("result=%+v", result)
	}
	if _, err := json.Marshal(result); err != nil {
		t.Fatal(err)
	}
}

func TestTelegramAlbumRejectsInvalidSize(t *testing.T) {
	channel := NewTelegramChannel(TelegramConfig{})
	for _, n := range []int{0, 1, 11} {
		if _, err := channel.SendWithResult(context.Background(), OutgoingMessage{GroupID: "1", ImageAlbum: true, ImageURLs: make([]string, n)}); err == nil {
			t.Fatalf("accepted %d images", n)
		}
	}
}

func TestTelegramImagesReusesKnownFileID(t *testing.T) {
	api := newFakeTelegramAPI(t, nil)
	r := NewRuntime(BotConfig{Platform: PlatformTelegram}, api.channel(), NewPluginManager(), nil, nil, nil, nil)
	event := MessageEvent{Platform: PlatformTelegram, Kind: EventKindGroup, GroupID: "-100123", UserID: "5", MessageID: "request", Quoted: &QuotedMessage{MessageID: "photo", GroupID: "-100123", Segments: []MessageSegment{{Type: "image", Data: map[string]string{"file_id": "known-file-id"}}}}}
	tool := &dianaTelegramImagesTool{runtime: r, event: event}
	if _, err := tool.Run(context.Background(), map[string]any{"message_ids": []any{"unknown"}}); err == nil {
		t.Fatal("unknown message accepted")
	}
	if _, err := tool.Run(context.Background(), map[string]any{"message_ids": []any{"photo"}}); err != nil {
		t.Fatal(err)
	}
	calls := api.callsOf("sendPhoto")
	if len(calls) != 1 || calls[0].Params["photo"] != "known-file-id" {
		t.Fatalf("calls=%+v", calls)
	}
	if len(api.callsOf("getFile")) != 0 {
		t.Fatal("reuse downloaded the image")
	}
}

func TestTelegramAlbumRuntimePreservesIndividualFileIDs(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if filepath.Base(r.URL.Path) != "sendMediaGroup" {
			t.Errorf("unexpected request: %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"result":[{"message_id":21,"photo":[{"file_id":"saved-one"}]},{"message_id":22,"photo":[{"file_id":"saved-two"}]}]}`))
	}))
	defer api.Close()
	r := NewRuntime(BotConfig{Platform: PlatformTelegram, BotAccount: "bot"}, NewTelegramChannel(TelegramConfig{BotToken: "test", APIBaseURL: api.URL}), NewPluginManager(), nil, nil, nil, nil)
	event := MessageEvent{Platform: PlatformTelegram, Kind: EventKindGroup, GroupID: "-123", UserID: "1", SelfID: "bot", MessageID: "request"}
	if err := r.sendOutgoing(context.Background(), event, OutgoingMessage{ImageAlbum: true, ImageURLs: []string{"existing-one", "existing-two"}}); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]string{"21": "saved-one", "22": "saved-two"} {
		source, found := r.findSemanticReferenceEvent(context.Background(), event, id)
		if !found || len(source.Segments) != 1 || source.Segments[0].Data["file_id"] != want {
			t.Fatalf("missing per-photo history: %s %+v", id, source)
		}
	}
}

func TestTelegramAlbumAPIErrorIsNotSuccess(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":false,"error_code":400,"description":"invalid media"}`))
	}))
	defer api.Close()
	channel := NewTelegramChannel(TelegramConfig{BotToken: "test", APIBaseURL: api.URL})
	if _, err := channel.SendWithResult(context.Background(), OutgoingMessage{GroupID: "1", ImageAlbum: true, ImageURLs: []string{"one", "two"}}); err == nil {
		t.Fatal("send failure was reported as success")
	}
}

// 订阅推送这类「正文 + 多张图」的消息：正文放得进说明就和照片合成一个相册，
// 放不下的长正文单独在前面发。
func TestTelegramStepsSendMultiplePhotosAsAlbum(t *testing.T) {
	for name, tc := range map[string]struct {
		text    string
		methods []string
		caption string
	}{
		"caption":   {text: "推文正文", methods: []string{"sendMediaGroup"}, caption: "推文正文"},
		"long text": {text: strings.Repeat("长", telegramCaptionLimit+1), methods: []string{"sendMessage", "sendMediaGroup"}},
		"no text":   {methods: []string{"sendMediaGroup"}},
	} {
		t.Run(name, func(t *testing.T) {
			var methods []string
			var media []map[string]any
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				method := filepath.Base(r.URL.Path)
				methods = append(methods, method)
				w.Header().Set("Content-Type", "application/json")
				if method == "sendMediaGroup" {
					if err := r.ParseMultipartForm(1 << 20); err == nil {
						_ = json.Unmarshal([]byte(r.FormValue("media")), &media)
					}
					_, _ = w.Write([]byte(`{"ok":true,"result":[{"message_id":31},{"message_id":32}]}`))
					return
				}
				_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":30}}`))
			}))
			defer api.Close()
			r := NewRuntime(BotConfig{Platform: PlatformTelegram, BotAccount: "bot"}, NewTelegramChannel(TelegramConfig{BotToken: "test", APIBaseURL: api.URL}), NewPluginManager(), nil, nil, nil, nil)
			event := MessageEvent{Platform: PlatformTelegram, Kind: EventKindGroup, GroupID: "-100200", UserID: "1", SelfID: "bot", MessageID: "request"}
			msg := OutgoingMessage{Text: tc.text, ImageURLs: []string{"https://example.com/a.jpg", "https://example.com/b.jpg"}}
			if err := r.sendOutgoing(context.Background(), event, msg); err != nil {
				t.Fatal(err)
			}
			if strings.Join(methods, ",") != strings.Join(tc.methods, ",") {
				t.Fatalf("methods=%v", methods)
			}
			if len(media) != 2 {
				t.Fatalf("media=%+v", media)
			}
			caption, _ := media[0]["caption"].(string)
			if caption != tc.caption || media[1]["caption"] != nil {
				t.Fatalf("caption=%q media=%+v", caption, media)
			}
		})
	}
}

// 相册整组被拒（400）时什么都没发出去，退回正文加逐张发送。
func TestTelegramStepsFallBackToSinglePhotosWhenAlbumRejected(t *testing.T) {
	var methods []string
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := filepath.Base(r.URL.Path)
		methods = append(methods, method)
		w.Header().Set("Content-Type", "application/json")
		if method == "sendMediaGroup" {
			_, _ = w.Write([]byte(`{"ok":false,"error_code":400,"description":"Bad Request: wrong file identifier/HTTP URL specified"}`))
			return
		}
		_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":40}}`))
	}))
	defer api.Close()
	r := NewRuntime(BotConfig{Platform: PlatformTelegram, BotAccount: "bot"}, NewTelegramChannel(TelegramConfig{BotToken: "test", APIBaseURL: api.URL}), NewPluginManager(), nil, nil, nil, nil)
	event := MessageEvent{Platform: PlatformTelegram, Kind: EventKindGroup, GroupID: "-100200", UserID: "1", SelfID: "bot", MessageID: "request"}
	msg := OutgoingMessage{Text: "推文正文", ImageURLs: []string{"file-id-one", "file-id-two"}}
	if err := r.sendOutgoing(context.Background(), event, msg); err != nil {
		t.Fatal(err)
	}
	want := []string{"sendMediaGroup", "sendMessage", "sendPhoto", "sendPhoto"}
	if len(methods) != len(want) {
		t.Fatalf("methods=%v", methods)
	}
	for i := range want {
		if methods[i] != want[i] {
			t.Fatalf("methods=%v", methods)
		}
	}
}

func TestTelegramPhotoAlbumEligibility(t *testing.T) {
	gif := "https://example.com/a.gif"
	for name, msg := range map[string]OutgoingMessage{
		"single":   {ImageURLs: []string{"https://example.com/a.jpg"}},
		"stickers": {ImageURLs: []string{"a", "b"}, ImagesAsStickers: true},
		"gif":      {ImageURLs: []string{gif, "https://example.com/b.jpg"}},
		"sticker":  {ImageURLs: []string{"a", "b"}, StickerFileIDs: map[string]string{"a": "sticker-id"}},
		"too many": {ImageURLs: make([]string, 11)},
	} {
		if telegramPhotoAlbumEligible(msg) {
			t.Errorf("%s: should not become an album", name)
		}
	}
	if !telegramPhotoAlbumEligible(OutgoingMessage{ImageURLs: []string{"https://example.com/a.jpg", "file-id"}}) {
		t.Error("two photos should become an album")
	}
}
