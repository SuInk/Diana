// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package webui

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/SuInk/diana/model/assistant"
	"github.com/SuInk/diana/model/llm"
	"github.com/SuInk/diana/model/storage"
)

type ledgerDreamStubProvider struct {
	reply string
}

func (p *ledgerDreamStubProvider) Generate(context.Context, llm.GenerateRequest) (*llm.GenerateResponse, error) {
	return &llm.GenerateResponse{
		Text:  p.reply,
		Model: "dream-test-model",
		Usage: llm.Usage{InputTokens: 1500, CachedInputTokens: 1024, OutputTokens: 180, TotalTokens: 1680},
	}, nil
}

func TestMemoryLedgerAndManualDreamEndpoints(t *testing.T) {
	store, err := storage.NewSQLiteStore(filepath.Join(t.TempDir(), "ledger.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	cfg := assistant.DefaultBotConfig()
	cfg.ID = "bot-a"
	cfg.BotAccount = "42"
	provider := &ledgerDreamStubProvider{
		reply: `{
			"memory_ops": [
				{
					"action": "public_wiki",
					"key": "wiki.group.schedule",
					"kind": "fact",
					"topic": "群周会",
					"entity": "周三分享会",
					"content": "本群每周三晚九点举行技术分享会",
					"evidence": "周三晚九点照例分享",
					"confidence": 0.96,
					"importance": 0.78,
					"visibility": "session",
					"sensitive": false,
					"reason": "提炼群内固定安排"
				}
			],
			"portraits": [],
			"summaries": [],
			"thread": "正在筹备周三晚九点分享会。",
			"summary_note": "提纯周三分享会群词条并更新会话线索"
		}`,
	}
	runtime := assistant.NewRuntime(cfg, fakeChannel{}, assistant.NewDefaultPluginManager(), nil, nil, nil, func() (assistant.LLMProvider, error) {
		return provider, nil
	})
	runtime.SetStructuredMemoryStore(store)
	runtime.SetMessageHistoryStore(store)
	runtime.SetUserMemoryStore(store)

	ctx := context.Background()
	if err := store.AppendMessageEvent(ctx, "bot-a:group:20001", assistant.MessageEvent{
		Kind:             assistant.EventKindGroup,
		ProfileID:        "bot-a",
		ContextNamespace: "bot-a",
		GroupID:          "20001",
		UserID:           "10001",
		SenderName:       "小明",
		MessageID:        "m1",
		Time:             time.Now().Unix(),
		RawMessage:       "周三晚九点照例分享架构优化",
		Segments:         []assistant.MessageSegment{{Type: "text", Data: map[string]string{"text": "周三晚九点照例分享架构优化"}}},
	}); err != nil {
		t.Fatal(err)
	}

	if _, err := store.RecordMemoryLedger(ctx, assistant.MemoryLedgerRecord{
		BotProfileID:      "bot-a",
		Session:           "bot-a:group:20001",
		ChatKind:          assistant.MemoryLedgerChatGroup,
		GroupID:           "20001",
		Stage:             assistant.MemoryLedgerStageWindow,
		Status:            assistant.MemoryLedgerStatusApplied,
		TriggerReason:     "会话静默合批",
		MessageCount:      4,
		Participants:      []assistant.MemoryLedgerParticipant{{UserID: "10001", SenderName: "小明"}},
		MemoryChanges:     []assistant.MemoryLedgerMemoryChange{{Action: "added", Key: "pref.tea", Content: "小明喜欢喝乌龙茶"}},
		MemoryChangeCount: 1,
		Model:             "fast-extract",
		InputTokens:       900,
		CachedInputTokens: 600,
		OutputTokens:      90,
		TotalTokens:       990,
		SummaryNote:       "新增 1 条长期记忆",
	}); err != nil {
		t.Fatal(err)
	}

	handler := NewBotHandlerWithFactory(ctx, runtime, func(assistant.BotConfig) assistant.Channel {
		return fakeChannel{}
	})
	handler.SetSQLiteStore(store)
	router := botTestRouter(handler)

	// 1. 手动触发做梦
	postBody, _ := json.Marshal(map[string]string{"profile_id": "bot-a", "group_id": "20001"})
	dreamRec := httptest.NewRecorder()
	dreamReq := httptest.NewRequest(http.MethodPost, "/api/assistant/ledger/dream", bytes.NewReader(postBody))
	dreamReq.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(dreamRec, dreamReq)
	if dreamRec.Code != http.StatusOK {
		t.Fatalf("POST /ledger/dream status=%d body=%s", dreamRec.Code, dreamRec.Body.String())
	}

	// 2. 查询全部账本与统计
	listRec := httptest.NewRecorder()
	router.ServeHTTP(listRec, httptest.NewRequest(http.MethodGet, "/api/assistant/ledger?profile=bot-a&limit=1", nil))
	if listRec.Code != http.StatusOK {
		t.Fatalf("GET /ledger status=%d body=%s", listRec.Code, listRec.Body.String())
	}
	var page1 memoryLedgerResponse
	if err := json.Unmarshal(listRec.Body.Bytes(), &page1); err != nil {
		t.Fatal(err)
	}
	if page1.Summary.TotalRuns != 2 || page1.Summary.WindowRuns != 1 || page1.Summary.DreamRuns != 1 {
		t.Fatalf("summary = %#v", page1.Summary)
	}
	if len(page1.Records) != 1 || page1.Records[0].Stage != assistant.MemoryLedgerStageDream || page1.NextBeforeID == 0 {
		t.Fatalf("page1 = %#v", page1)
	}

	// 3. 翻页与按阶段筛选
	page2Rec := httptest.NewRecorder()
	router.ServeHTTP(page2Rec, httptest.NewRequest(http.MethodGet, "/api/assistant/ledger?profile=bot-a&before_id="+strconv.FormatInt(page1.NextBeforeID, 10), nil))
	var page2 memoryLedgerResponse
	if err := json.Unmarshal(page2Rec.Body.Bytes(), &page2); err != nil {
		t.Fatal(err)
	}
	if len(page2.Records) != 1 || page2.Records[0].Stage != assistant.MemoryLedgerStageWindow {
		t.Fatalf("page2 = %#v", page2)
	}

	// 4. 查询做梦候选会话列表
	targetsRec := httptest.NewRecorder()
	router.ServeHTTP(targetsRec, httptest.NewRequest(http.MethodGet, "/api/assistant/ledger/dream-targets?profile=bot-a", nil))
	if targetsRec.Code != http.StatusOK {
		t.Fatalf("GET /ledger/dream-targets status=%d body=%s", targetsRec.Code, targetsRec.Body.String())
	}
}
