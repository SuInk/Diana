// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package webui

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/SuInk/diana/model/assistant"
	"github.com/SuInk/diana/model/llm"
	"github.com/gin-gonic/gin"
)

type replayRecorder struct{ calls []llm.GenerateRequest }

func (r *replayRecorder) Generate(_ context.Context, req llm.GenerateRequest) (*llm.GenerateResponse, error) {
	r.calls = append(r.calls, req)
	return &llm.GenerateResponse{Text: "模拟回复", ToolCalls: []llm.ToolCall{{Name: "send"}}}, nil
}

func TestObservationReplayTextOnly(t *testing.T) {
	store := NewMemoryLLMProfileStore(llm.ProviderConfig{Provider: llm.ProviderOpenAICompatible, Model: "chat", APIKey: "saved-key", Models: []llm.ModelInfo{{ID: "off", Disabled: true}, {ID: "pic", OutputModalities: []string{"image"}}}})
	rec := &replayRecorder{}
	router := testRouter(NewLLMConfigHandlerWithFactory(store, func(cfg llm.ProviderConfig) (llm.LLMClient, error) {
		if cfg.APIKey != "saved-key" || cfg.Model != "chat" {
			t.Fatalf("invalid config")
		}
		return rec, nil
	}))
	body := fmt.Sprintf(`{"profile_id":%q,"model":"chat","api_key":"foreign","temperature":0,"max_output_tokens":321,"tools":[{"name":"send"}],"messages":[{"role":"user","content":"hello","parts":[{"image_url":"file:///test"}],"tool_calls":[{"name":"send"}]}]}`, store.Profiles().Profiles[0].ID)
	for _, replace := range []string{"off", "pic", "unknown", "chat"} {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest("POST", "/api/llm/replay", strings.NewReader(strings.Replace(body, `"model":"chat"`, `"model":"`+replace+`"`, 1))))
		if replace != "chat" {
			if w.Code != 400 {
				t.Fatalf("accepted %s: %v", replace, w.Code)
			}
		} else if w.Code != 200 || strings.Contains(w.Body.String(), "send") || !strings.Contains(w.Body.String(), "模拟回复") {
			t.Fatalf("%d %s", w.Code, w.Body.String())
		}
	}
	if len(rec.calls) != 1 {
		t.Fatal(len(rec.calls))
	}
	req := rec.calls[0]
	if len(req.Tools) != 0 || len(req.Messages) != 1 || req.Messages[0].Content != "hello" || len(req.Messages[0].Parts)+len(req.Messages[0].ToolCalls) != 0 || req.Temperature == nil || *req.Temperature != 0 || req.MaxOutputTokens != 321 {
		t.Fatalf("%+v", req)
	}
}

func TestObservationSimulation(t *testing.T) {
	router := simulationRouter(t)
	run := func(kind, text string) assistant.SimulationResult {
		t.Helper()
		w := httptest.NewRecorder()
		body := fmt.Sprintf(`{"kind":%q,"user_id":"20001","alias":"m_demo1","message_ids":[10001],"text":%q}`, kind, text)
		router.ServeHTTP(w, httptest.NewRequest("POST", "/api/assistant/simulation", strings.NewReader(body)))
		var got assistant.SimulationResult
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &got) != nil {
			t.Fatalf("%d %s", w.Code, w.Body.String())
		}
		return got
	}
	got := run("group", `<react emoji="424" id="m_demo1"/><diana-quote id="m_demo1"/>收到测试消息了</quote>`)
	if len(got.Actions) != 2 || got.Actions[0].Action != "set_msg_emoji_like" || got.Actions[1].Action != "send_group_msg" {
		t.Fatalf("%+v", got)
	}
	msg := fmt.Sprint(got.Actions[1].Params["message"])
	if strings.Contains(msg, "quote") || !strings.Contains(msg, "id:10001") || !strings.Contains(msg, "收到测试消息了") {
		t.Fatal(msg)
	}
	got = run("private", `<react emoji="76"/><quote id="99999">你好</quote>`)
	if len(got.Warnings) != 2 || len(got.Actions) != 1 || got.Actions[0].Action != "send_private_msg" || strings.Contains(fmt.Sprint(got.Actions), "99999") {
		t.Fatalf("%+v", got)
	}
	if got = run("group", "<silent/>"); len(got.Actions) != 0 {
		t.Fatalf("%+v", got)
	}
	if got = run("group", "<message>第一条</message><message>第二条</message>"); len(got.Actions) != 2 {
		t.Fatalf("%+v", got)
	}
}

func simulationRouter(t *testing.T) *gin.Engine {
	t.Helper()
	cfg := assistant.DefaultBotConfig()
	cfg.ID = "test-bot"
	cfg.Name = "测试机器人"
	cfg.SystemPrompt = "机器人原始人设"
	cfg.OneBotAccessToken = "never-expose-this"
	cfg.ReplyFilterRules = []assistant.ReplyFilterRule{{Pattern: "测试词", Replace: "替换词"}}
	cfg.ModelRoles = map[string]assistant.ModelRole{"chat": {ProfileID: "provider-a", Model: "text-model"}}
	groups := NewMemoryBotGroupConfigStore()
	if _, err := groups.SaveGroupConfig(assistant.GroupConfig{
		BotProfileID: cfg.ID, GroupID: "12345", SystemPrompt: "群内人设 {{name}}",
		ChatModel: &assistant.GroupChatModel{ProfileID: "provider-b", Model: "group-model"},
	}, cfg); err != nil {
		t.Fatal(err)
	}
	h := &BotHandler{profiles: NewMemoryBotProfileStoreFromSet(assistant.ProfileSet{Profiles: []assistant.BotConfig{cfg}}), groupConfigs: groups}
	router := gin.New()
	h.Register(router)
	return router
}

func TestObservationSimulationScope(t *testing.T) {
	router := simulationRouter(t)
	post := func(path, body string, code int) string {
		t.Helper()
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest("POST", "/api/assistant/simulation"+path, strings.NewReader(body)))
		if w.Code != code || strings.Contains(w.Body.String(), "never-expose-this") {
			t.Fatalf("unexpected response status %d", w.Code)
		}
		return w.Body.String()
	}
	group := post("/context", `{"kind":"group","profile_id":"test-bot","group_id":"12345"}`, 200)
	if !strings.Contains(group, "群内人设 测试机器人") || !strings.Contains(group, "group-model") || !strings.Contains(group, "provider-b") {
		t.Fatal("group overrides missing")
	}
	private := post("/context", `{"kind":"private","profile_id":"test-bot","group_id":"12345"}`, 200)
	if !strings.Contains(private, "机器人原始人设") || !strings.Contains(private, "text-model") || strings.Contains(private, "群内人设") {
		t.Fatal("wrong private scope")
	}
	out := post("", `{"kind":"group","profile_id":"test-bot","group_id":"12345","user_id":"20001","text":"测试词"}`, 200)
	if !strings.Contains(out, "替换词") || !strings.Contains(out, "90001") || strings.Contains(out, "12345") {
		t.Fatal(out)
	}
	post("/context", `{"kind":"group","profile_id":"unknown"}`, 400)
}

func TestObservationPlatforms(t *testing.T) {
	router := simulationRouter(t)
	for _, tc := range []struct {
		platform, kind, text, action string
		code                         int
	}{
		{"telegram", "group", `<quote id="10001"/>**收到**`, "sendMessage", 200},
		{"telegram", "private", `<react emoji="👍"/>`, "setMessageReaction", 200},
		{"qq-official", "group", "收到", "/v2/groups/90001/messages", 200},
		{"weixin", "private", "收到", "ilink/bot/sendmessage", 200},
		{"weixin", "group", "收到", "", 400},
		{"imessage", "private", "收到", "/api/v1/message/text", 200},
		{"local", "group", "收到", "本地消息", 200},
		{"unknown", "group", "收到", "", 400},
	} {
		t.Run(tc.platform+tc.kind, func(t *testing.T) {
			w := httptest.NewRecorder()
			b := fmt.Sprintf(`{"platform":%q,"kind":%q,"text":%q,"user_id":"20001","message_ids":[10001]}`, tc.platform, tc.kind, tc.text)
			router.ServeHTTP(w, httptest.NewRequest("POST", "/api/assistant/simulation", strings.NewReader(b)))
			if w.Code != tc.code || !strings.Contains(w.Body.String(), tc.action) || strings.Contains(w.Body.String(), "send_group_msg") {
				t.Fatalf("%d %s", w.Code, w.Body.String())
			}
			if tc.action == "sendMessage" && (!strings.Contains(w.Body.String(), "reply_parameters") || !strings.Contains(w.Body.String(), "entities")) {
				t.Fatalf("missing Telegram entities or reply: %s", w.Body.String())
			}
		})
	}
}
