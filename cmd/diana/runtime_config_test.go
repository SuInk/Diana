// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package main

import (
	"strings"
	"testing"
)

// 机器人和控制台同权：能在控制台改的，主人私聊里也都能让机器人改。
func TestRuntimeConfigFieldsBotMatchesAdmin(t *testing.T) {
	seen := map[string]bool{}
	for _, field := range runtimeConfigFields() {
		if seen[field.Key] {
			t.Fatalf("重复的配置项 %s", field.Key)
		}
		seen[field.Key] = true
		if field.BotEditable != field.Editable {
			t.Fatalf("%s: bot_editable=%v editable=%v", field.Key, field.BotEditable, field.Editable)
		}
		if strings.HasPrefix(field.Key, "admin.") && field.Editable {
			t.Fatalf("%s 只在首启使用，不该可改", field.Key)
		}
	}
	if _, err := newRuntimeConfigManager(appConfig{}, "", "18080"); err != nil {
		t.Fatal(err)
	}
}

func TestRuntimeConfigResolvedDefaults(t *testing.T) {
	want := map[string]string{
		"storage.debug_log_retention_days": "7", "storage.log_retention_days": "365",
		"storage.download_cache_retention_days": "7", "storage.history_media_retention_days": "-1",
		"storage.media_max_mb": "10", "storage.media_cache_mb": "512",
		"storage.media_dir": "data/media", "llm_runtime.output_token_max": "32000", "update.root": ".",
	}
	for _, field := range runtimeConfigFields() {
		if field.Key == "server.host" && (field.Default != "" || field.ResolvedDefault != "") {
			t.Fatal("an omitted host must retain wildcard binding")
		}
		if value, ok := want[field.Key]; ok {
			if field.ResolvedDefault != value || (field.Kind == "int" && field.Default != "0") {
				t.Errorf("%s: default %q resolves to %q, want %q", field.Key, field.Default, field.ResolvedDefault, value)
			}
			delete(want, field.Key)
		}
	}
	if len(want) != 0 {
		t.Fatalf("missing fields: %v", want)
	}
}
