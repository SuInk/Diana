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
)

type replayRecorder struct{ calls []llm.GenerateRequest }

func (r *replayRecorder) Generate(_ context.Context, req llm.GenerateRequest) (*llm.GenerateResponse, error) {
	r.calls = append(r.calls, req)
	return &llm.GenerateResponse{Text: "沙盒回复", ToolCalls: []llm.ToolCall{{Name: "send"}}}, nil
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
		} else if w.Code != 200 || strings.Contains(w.Body.String(), "send") || !strings.Contains(w.Body.String(), "沙盒回复") {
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

func TestObservationOneBotSandbox(t *testing.T) {
	router := testRouter(NewLLMConfigHandler(NewMemoryLLMProfileStore(llm.ProviderConfig{})))
	run := func(kind, text string) assistant.OneBotSandboxResult {
		t.Helper()
		w := httptest.NewRecorder()
		body := fmt.Sprintf(`{"kind":%q,"user_id":"20001","alias":"m_demo1","message_ids":[10001],"text":%q}`, kind, text)
		router.ServeHTTP(w, httptest.NewRequest("POST", "/api/assistant/onebot-sandbox", strings.NewReader(body)))
		var got assistant.OneBotSandboxResult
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
