// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package storage

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SuInk/diana/model/assistant"
)

func writeMemoryContent(t *testing.T, store *SQLiteStore, key string, kind assistant.MemoryKind, topic, content string, importance float64, messageID string, at time.Time) {
	t.Helper()
	_, err := store.ApplyMemoryCandidates(context.Background(), assistant.MemoryWriteRequest{
		SubjectUserID:   "alice",
		SubjectName:     "Alice",
		Session:         "bot:group:123",
		EventKind:       assistant.EventKindGroup,
		GroupID:         "123",
		SourceMessageID: messageID,
		SourceEventTime: at,
		Candidates: []assistant.MemoryCandidate{{
			Action:     assistant.MemoryActionUpsert,
			Key:        key,
			Kind:       kind,
			Topic:      topic,
			Content:    content,
			Evidence:   key,
			SourceType: assistant.MemorySourceExplicit,
			Confidence: 0.95,
			Importance: importance,
			Visibility: assistant.MemoryVisibilitySession,
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
}

// 生产 2026-12：同一件事被换着说法记了 7 遍，占满名额后，按分淘汰挤掉的是这个人
// 主要在做的项目。满额时先把重复的合并成一条，再按分淘汰。
func TestMemoryCapacityDropsDuplicatesBeforeOtherMemories(t *testing.T) {
	store, err := NewSQLiteStore(filepath.Join(t.TempDir(), "memory.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()

	// 全部用同一时刻：写入跨秒时保留分会差一点，留下哪条说法随之变化。
	at := time.Now()
	writeMemoryContent(t, store, "fact.project", assistant.MemoryKindFact, "研究项目", "Alice 在训练一个 4B 的视频决策模型。", 0.6, "m00", at)
	variants := []string{
		"2026-10-26，Alice 称其拿到了学校教务系统的 root shell，并发现 SSH 服务对公网暴露。",
		"2026-10-26，Alice 称其拿到学校教务系统的 root shell，发现 SSH 服务对公网暴露。",
		"2026-10-26 Alice 称其已经拿到了学校教务系统的 root shell，并发现 SSH 服务对公网暴露。",
		"2026-10-26，Alice 声称拿到了学校教务系统的 root shell，并发现 SSH 服务直接对公网暴露。",
		"2026-10-26，Alice 称自己拿到了学校教务系统的 root shell，还发现 SSH 服务对公网暴露。",
		"2026-10-26，Alice 称其获得学校教务系统的 root shell，并发现 SSH 服务对公网暴露。",
	}
	for index, content := range variants {
		writeMemoryContent(t, store, fmt.Sprintf("episode.school.%d", index), assistant.MemoryKindEpisode, "教务系统访问事件", content, 0.75, fmt.Sprintf("d%02d", index), at)
	}
	for index := 0; index < maxActiveMemoriesPerSubject-1-len(variants); index++ {
		writeMemoryContent(t, store, fmt.Sprintf("fact.other.%02d", index), assistant.MemoryKindFact, fmt.Sprintf("话题%c", 'A'+index), fmt.Sprintf("Alice 的第 %d 件无关小事。", index), 0.75, fmt.Sprintf("o%02d", index), at)
	}
	if keys := activeMemoryKeys(t, store); len(keys) != maxActiveMemoriesPerSubject {
		t.Fatalf("上限之内不该淘汰，实际 %d 条", len(keys))
	}

	writeMemoryContent(t, store, "episode.wine", assistant.MemoryKindEpisode, "饮酒", "Alice 自述昨晚七点喝了一瓶葡萄酒然后睡大觉。", 0.5, "w00", at)
	keys := activeMemoryKeys(t, store)
	if !containsKey(keys, "fact.project") {
		t.Fatalf("重复的那件事占着名额，主要项目却被淘汰了：%v", keys)
	}
	if !containsKeyPrefix(keys, "episode.wine") {
		t.Fatal("刚写入的记忆当场被淘汰了")
	}
	school := 0
	for _, key := range keys {
		if strings.HasPrefix(key, "episode.school.") {
			school++
		}
	}
	if school != 1 {
		t.Fatalf("同一件事应当只留一条，实际留了 %d 条：%v", school, keys)
	}
}

func TestDuplicateMemoryKeepsDistinctFacts(t *testing.T) {
	item := func(kind assistant.MemoryKind, topic, content string) retainedMemory {
		return retainedMemory{kind: string(kind), topic: topic, content: content, subjectName: "Lemon"}
	}
	cases := []struct {
		name string
		a, b retainedMemory
		want bool
	}{
		{"同一件事换说法", item(assistant.MemoryKindFact, "浏览器", "Lemon 使用 Kiwi Browser 浏览器。"), item(assistant.MemoryKindFact, "浏览器", "Lemon 使用 Kiwi Browser 作为浏览器。"), true},
		{"人名重合不算", item(assistant.MemoryKindPreference, "饮食", "Lemon不吃芹菜"), item(assistant.MemoryKindPreference, "饮食", "Lemon喜欢吃豆豉鲮鱼罐头"), false},
		{"日期不同是两件事", item(assistant.MemoryKindEpisode, "情绪", "Lemon 于 2026-12-09 下午在群聊中再次发出好难"), item(assistant.MemoryKindEpisode, "情绪", "Lemon 于 2026-12-16 凌晨在群聊中再次发出好难"), false},
		{"主题不同不合并", item(assistant.MemoryKindFact, "浏览器", "Lemon 使用 Kiwi Browser 浏览器。"), item(assistant.MemoryKindFact, "手机", "Lemon 使用 Kiwi Browser 浏览器。"), false},
		{"指令不合并", item(assistant.MemoryKindInstruction, "表情", "在当前群聊中，Lemon 要求 Diana 以后用揉狐狸耳的素材表示摸摸。"), item(assistant.MemoryKindInstruction, "表情", "在当前群聊中，Lemon 要求 Diana 以后用揉狐狸耳的素材表示愤怒。"), false},
	}
	for _, tc := range cases {
		if got := duplicateMemory(tc.a, tc.b); got != tc.want {
			t.Errorf("%s：duplicateMemory = %v，应为 %v", tc.name, got, tc.want)
		}
	}
}

func containsKeyPrefix(keys []string, prefix string) bool {
	for _, key := range keys {
		if strings.HasPrefix(key, prefix) {
			return true
		}
	}
	return false
}
