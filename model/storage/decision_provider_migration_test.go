// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package storage

import (
	"database/sql"
	"encoding/json"
	"path/filepath"
	"reflect"
	"testing"
)

func TestSQLiteStoreMigratesRetiredDecisionProviders(t *testing.T) {
	path := filepath.Join(t.TempDir(), "app.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE app_state (key TEXT PRIMARY KEY, value TEXT NOT NULL, updated_at DATETIME DEFAULT CURRENT_TIMESTAMP)`); err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	fixtures := map[string]string{
		llmProfilesKey: `{"active_id":"oa","profiles":[
			{"id":"oa","name":"判断","config":{"provider":"openai_decisions","base_url":"https://api.openai.com/v1/decisions","api_key":"k1","model":"gpt-6-luna","max_rps":1.5}},
			{"id":"gd","config":{"provider":"gemini_decisions","base_url":"https://generativelanguage.googleapis.com/v1beta/decisions/","api_key":"k2","model":"gemini-decision-1","models":[{"id":"gemini-decision-1","created":1789406102}]}},
			{"id":"plain","config":{"provider":"openai_responses","base_url":"https://proxy.example/v1/decisions","model":"gpt-6-sol"}}
		]}`,
		llmRegistryKey: `{"version":1,"providers":[
			{"id":"oa","protocol":"openai-decisions","baseUrl":"https://api.openai.com/v1"},
			{"id":"gd","protocol":"gemini-decisions","baseUrl":"https://generativelanguage.googleapis.com/v1beta/decisions"},
			{"id":"plain","protocol":"openai-completions","baseUrl":"https://proxy.example/v1"}
		],"models":[]}`,
	}
	for key, value := range fixtures {
		if _, err := db.Exec(`INSERT INTO app_state (key, value) VALUES (?, ?)`, key, value); err != nil {
			_ = db.Close()
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	want := map[string]string{
		llmProfilesKey: `{"active_id":"oa","profiles":[
			{"id":"oa","name":"判断","config":{"provider":"openai_responses","base_url":"https://api.openai.com/v1","api_key":"k1","model":"gpt-6-luna","max_rps":1.5}},
			{"id":"gd","config":{"provider":"gemini","base_url":"https://generativelanguage.googleapis.com/v1beta","api_key":"k2","model":"gemini-decision-1","models":[{"id":"gemini-decision-1","created":1789406102}]}},
			{"id":"plain","config":{"provider":"openai_responses","base_url":"https://proxy.example/v1/decisions","model":"gpt-6-sol"}}
		]}`,
		llmRegistryKey: `{"version":1,"providers":[
			{"id":"oa","protocol":"openai-responses","baseUrl":"https://api.openai.com/v1"},
			{"id":"gd","protocol":"gemini","baseUrl":"https://generativelanguage.googleapis.com/v1beta"},
			{"id":"plain","protocol":"openai-completions","baseUrl":"https://proxy.example/v1"}
		],"models":[]}`,
	}
	// 第二次打开验证迁移可重复执行、不会再改动已迁移的数据。
	for attempt := 0; attempt < 2; attempt++ {
		store, err := NewSQLiteStore(path)
		if err != nil {
			t.Fatal(err)
		}
		for key, rawWant := range want {
			var rawGot string
			if err := store.db.QueryRow(`SELECT value FROM app_state WHERE key = ?`, key).Scan(&rawGot); err != nil {
				t.Fatal(err)
			}
			var gotValue, wantValue any
			if err := json.Unmarshal([]byte(rawGot), &gotValue); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal([]byte(rawWant), &wantValue); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(gotValue, wantValue) {
				t.Fatalf("attempt %d %s:\n got %s\nwant %s", attempt, key, rawGot, rawWant)
			}
		}
		if err := store.Close(); err != nil {
			t.Fatal(err)
		}
	}
}
