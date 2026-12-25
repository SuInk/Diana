// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package storage

import (
	"context"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/SuInk/diana/model/assistant"
)

// 合并淘汰旧键必须以新记忆写成为前提：候选没通过校验时，旧记忆一条都不能少。
func TestApplyMemoryCandidatesRetiresObsoleteKeysOnlyAfterWrite(t *testing.T) {
	tests := []struct {
		name string
		edit func(*assistant.MemoryCandidate)
		want []string
	}{
		{"写成后淘汰旧键", func(*assistant.MemoryCandidate) {}, []string{"fact.merged"}},
		{"复用其中一个旧键", func(c *assistant.MemoryCandidate) { c.Key = "fact.old.a" }, []string{"fact.old.a"}},
		{"内容与现有记忆相同", func(c *assistant.MemoryCandidate) { c.Key, c.Content = "fact.old.a", "旧事实甲" }, []string{"fact.old.a"}},
		{"内容为空", func(c *assistant.MemoryCandidate) { c.Content = " " }, []string{"fact.old.a", "fact.old.b"}},
		{"类型不认识", func(c *assistant.MemoryCandidate) { c.Kind = "habit" }, []string{"fact.old.a", "fact.old.b"}},
		{"置信度越界", func(c *assistant.MemoryCandidate) { c.Confidence = 1.2 }, []string{"fact.old.a", "fact.old.b"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			store, err := NewSQLiteStore(filepath.Join(t.TempDir(), "memory.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = store.Close() }()
			now := time.Now()
			fact := func(key, content string) assistant.MemoryCandidate {
				return assistant.MemoryCandidate{
					Action: assistant.MemoryActionUpsert, Key: key, Kind: assistant.MemoryKindFact, Topic: "测试", Content: content,
					SourceType: assistant.MemorySourceInferred, Confidence: 0.95, Importance: 0.6, Visibility: assistant.MemoryVisibilitySession,
				}
			}
			request := assistant.MemoryWriteRequest{
				SubjectUserID: "u1", Session: "bot:group:9001", EventKind: assistant.EventKindGroup, GroupID: "9001",
				SourceMessageID: "m1", SourceEventTime: now,
				Candidates: []assistant.MemoryCandidate{fact("fact.old.a", "旧事实甲"), fact("fact.old.b", "旧事实乙")},
			}
			if _, err := store.ApplyMemoryCandidates(ctx, request); err != nil {
				t.Fatal(err)
			}
			merged := fact("fact.merged", "合并后的事实")
			merged.ObsoleteKeys = []string{"fact.old.a", " Fact.Old.B "}
			tt.edit(&merged)
			request.SourceMessageID, request.SourceEventTime = "dream:1", now.Add(time.Minute)
			request.Candidates = []assistant.MemoryCandidate{merged}
			// 同一次做梦重试也得是同样的结果。
			for range 2 {
				if _, err := store.ApplyMemoryCandidates(ctx, request); err != nil {
					t.Fatal(err)
				}
				items, err := store.ListStructuredMemories(ctx, assistant.StructuredMemoryQuery{SubjectUserID: "u1", Session: request.Session, Now: now, MaxCandidates: 20, CurrentSessionOnly: true})
				if err != nil {
					t.Fatal(err)
				}
				var keys []string
				for _, item := range items {
					keys = append(keys, item.Key)
				}
				slices.Sort(keys)
				if !slices.Equal(keys, tt.want) {
					t.Fatalf("keys = %v, want %v", keys, tt.want)
				}
			}
		})
	}
}
