// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package storage

import (
	"context"
	"testing"
	"time"

	"github.com/SuInk/diana/model/assistant"
)

// 黑话全平台共享：QQ 那台记下的词条，Telegram 那台查的时候也认得；同一个词自己有
// 记法时以自己的为准；约定这类非词条、以及会话作用域里的条目不跨机器人。
func TestNotebookSharedTermsReadAcrossBots(t *testing.T) {
	ctx := context.Background()
	store := newNotebookStore(t)
	now := time.Unix(1700000000, 0)

	upsertNotebook(t, store, assistant.NotebookUpsertRequest{ScopeKey: "bot:qq", Term: "大肥鱼", Meaning: "DeepSeek 的昵称", Now: now})
	upsertNotebook(t, store, assistant.NotebookUpsertRequest{ScopeKey: "bot:qq", Term: "鸽", Meaning: "QQ 群里的说法", Now: now})
	upsertNotebook(t, store, assistant.NotebookUpsertRequest{ScopeKey: "bot:tg", Term: "鸽", Meaning: "放人鸽子", Now: now})
	upsertNotebook(t, store, assistant.NotebookUpsertRequest{ScopeKey: "bot:qq", Kind: assistant.NotebookKindFact, Term: "十点后不刷屏", Meaning: "QQ 群的约定", Now: now})
	upsertNotebook(t, store, assistant.NotebookUpsertRequest{ScopeKey: "qq:group:1", Term: "刷屏", Meaning: "QQ 群内部梗", Now: now})

	tgScopes := []string{"tg:group:9", "bot:tg", assistant.NotebookScopeGlobal}
	text := "能不能 cosplay 蓝色大肥鱼，别鸽，十点后不刷屏"

	own, err := store.LookupNotebookEntries(ctx, assistant.NotebookQuery{ScopeKeys: tgScopes, Text: text})
	if err != nil {
		t.Fatal(err)
	}
	if len(own) != 1 || own[0].ScopeKey != "bot:tg" {
		t.Fatalf("不开共享只该看到自己的词条: %+v", own)
	}

	shared, err := store.LookupNotebookEntries(ctx, assistant.NotebookQuery{ScopeKeys: tgScopes, Text: text, SharedTerms: true})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, entry := range shared {
		if _, dup := got[entry.Term]; dup {
			t.Fatalf("同一个词只该留一条: %+v", shared)
		}
		got[entry.Term] = entry.ScopeKey
	}
	if len(got) != 2 || got["大肥鱼"] != "bot:qq" || got["鸽"] != "bot:tg" {
		t.Fatalf("共享命中 = %v，want 大肥鱼 来自 bot:qq、鸽 用自己的", got)
	}

	listed, err := store.ListNotebookEntries(ctx, assistant.NotebookQuery{ScopeKeys: tgScopes, SharedTerms: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(listed) != 2 {
		t.Fatalf("共享列表 = %+v，want 自己的鸽 + QQ 的大肥鱼", listed)
	}
	count, err := store.CountNotebookEntries(ctx, assistant.NotebookQuery{ScopeKeys: tgScopes, SharedTerms: true, ByCreated: true})
	if err != nil || count != 3 {
		t.Fatalf("翻页计数不去重，count = %d err = %v，want 3", count, err)
	}
}

// 别的机器人已经认得的词，自动学习不再在这台重复记一条。
func TestNotebookCreateOnlyGuardsSharedTerms(t *testing.T) {
	ctx := context.Background()
	store := newNotebookStore(t)
	original := upsertNotebook(t, store, assistant.NotebookUpsertRequest{ScopeKey: "bot:qq", Term: "大肥鱼", Meaning: "DeepSeek 的昵称"})

	request := assistant.NotebookUpsertRequest{ScopeKey: "bot:tg", Term: "大肥鱼", Meaning: "自动释义", CreateOnly: true, GuardScopes: []string{"bot:tg"}}
	request.GuardSharedTerms = true
	entry, created, err := store.UpsertNotebookEntry(ctx, request)
	if err != nil || created || entry.ID != original.ID {
		t.Fatalf("entry=%+v created=%v err=%v", entry, created, err)
	}
	if _, found, err := store.NotebookEntryDetail(ctx, "bot:tg", "大肥鱼"); err != nil || found {
		t.Fatalf("不该在 bot:tg 新建遮蔽条目: found=%v err=%v", found, err)
	}
}
