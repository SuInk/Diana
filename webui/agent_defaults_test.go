// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package webui

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/SuInk/diana/model/assistant"
)

func serveAgentDefaults(t *testing.T) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.GET("/api/assistant/agent-defaults", (&BotHandler{}).agentDefaults)
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/api/assistant/agent-defaults", nil))
	return recorder
}

// 设置页只靠这个接口拿安全模式规则表和容器状态；以前给「填入推荐默认值」用的
// 默认值字段已经随设置项删掉，不该再出现。
func TestAgentDefaultsServesSafeModeCatalogOnly(t *testing.T) {
	recorder := serveAgentDefaults(t)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d", recorder.Code)
	}
	var payload map[string]json.RawMessage
	if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	var catalog []assistant.AgentSafeModeCatalogCategory
	if err := json.Unmarshal(payload["agent_safe_mode"], &catalog); err != nil || len(catalog) == 0 {
		t.Fatalf("agent_safe_mode = %s, err = %v", payload["agent_safe_mode"], err)
	}
	if _, ok := payload["agent_box_status"]; !ok {
		t.Fatal("agent_box_status missing")
	}
	for _, removed := range []string{"agent_file_write_enabled", "agent_command_sandbox", "subtask_max_tasks", "subtask_max_concurrency"} {
		if _, ok := payload[removed]; ok {
			t.Fatalf("removed default %q still served", removed)
		}
	}
}
