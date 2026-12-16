// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"strings"
	"testing"
	"time"
)

// 2026-12-16 生产：这台自动学到「哈基米＝猫的昵称」，另一台有群友手写「哈基米＝Gemini」。
// 共享词条去重时只留自己那条，模型就看不到群里的真正用法；意思不同时要并进补充说法。
func TestDedupeNotebookKeepsOtherBotsMeaningAsSupplement(t *testing.T) {
	now := time.Now()
	entries := []NotebookEntry{
		{ScopeKey: "bot:self", Term: "哈基米", Meaning: "对猫或其他可爱的人和事物的昵称", AuthorName: "自动学习", Status: NotebookStatusActive, UpdatedAt: now},
		{ScopeKey: "bot:other", Term: "哈基米", Meaning: "群聊里有时用来代指 Gemini 模型", AuthorName: "阿树", Status: NotebookStatusActive, UpdatedAt: now},
		{ScopeKey: "bot:third", Term: "哈基米", Meaning: "对猫或其他可爱的人和事物的昵称", AuthorName: "自动学习", Status: NotebookStatusActive, UpdatedAt: now},
	}
	got := DedupeNotebookEntriesByTerm(entries)
	if len(got) != 1 || got[0].ScopeKey != "bot:self" {
		t.Fatalf("应只留自己那条：%+v", got)
	}
	meaning := got[0].Meaning
	if !strings.HasPrefix(meaning, "对猫或其他可爱的人和事物的昵称") || !strings.Contains(meaning, "Gemini") || !strings.Contains(meaning, "阿树") {
		t.Fatalf("别的机器人那条不同的意思要作为补充说法出现：%s", meaning)
	}
	if strings.Count(meaning, "对猫或其他可爱的人和事物的昵称") != 1 {
		t.Fatalf("相同的意思不重复并入：%s", meaning)
	}
}

// 词已经记过，群友又明确解释成别的意思：不覆盖原释义，新说法作为补充说法记下。
func TestNotebookLearningSupplementsExistingTerm(t *testing.T) {
	event, payload, candidate := notebookLearningFixture()
	store := newMemoryNotebookStore()
	runtime := NewRuntime(BotConfig{}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	runtime.SetNotebookStore(store)
	scope := notebookScopeKeys(event)[0]
	if _, _, err := store.UpsertNotebookEntry(context.Background(), NotebookUpsertRequest{
		ScopeKey: scope, Kind: NotebookKindTerm, Term: "uuu", Meaning: "表示惊叹的语气词",
		EditorUserID: SlangAutoEditorID, EditorName: slangAutoEditorName, Now: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	runtime.learnNotebookDefinitions(context.Background(), event, payload, notebookLearningJSON(t, candidate), nil)
	if len(store.entries) != 1 {
		t.Fatalf("不应另起一条：%+v", store.entries)
	}
	for _, entry := range store.entries {
		if !strings.HasPrefix(entry.Meaning, "表示惊叹的语气词") || !strings.Contains(entry.Meaning, "Ubuntu") {
			t.Fatalf("原释义保留、新说法补充：%s", entry.Meaning)
		}
		before := entry.Version
		runtime.learnNotebookDefinitions(context.Background(), event, payload, notebookLearningJSON(t, candidate), nil)
		for _, again := range store.entries {
			if again.Version != before {
				t.Fatalf("同样的说法再学一次不应改版本：%d -> %d", before, again.Version)
			}
		}
	}
}
