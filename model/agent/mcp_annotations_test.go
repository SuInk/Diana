// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package agent

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// 只有服务明写 destructiveHint=true 且不是只读的工具才带破坏性标记。
func TestMCPToolDescriptionMarksDestructive(t *testing.T) {
	yes, no := true, false
	server := mcpsdk.NewServer(&mcpsdk.Implementation{Name: "notes", Version: "1.0.0"}, nil)
	for name, annotations := range map[string]*mcpsdk.ToolAnnotations{
		"remove":   {DestructiveHint: &yes},
		"append":   {DestructiveHint: &no},
		"unset":    {},
		"none":     nil,
		"readonly": {ReadOnlyHint: true, DestructiveHint: &yes},
	} {
		server.AddTool(&mcpsdk.Tool{Name: name, Annotations: annotations, InputSchema: json.RawMessage(`{"type":"object"}`)},
			func(context.Context, *mcpsdk.CallToolRequest) (*mcpsdk.CallToolResult, error) {
				return &mcpsdk.CallToolResult{}, nil
			})
	}
	httpServer := httptest.NewServer(mcpsdk.NewStreamableHTTPHandler(func(*http.Request) *mcpsdk.Server { return server }, nil))
	defer httpServer.Close()
	cfg := mcpServerConfig{URL: httpServer.URL}
	client, err := startMCPClient(context.Background(), "notes", cfg, t.TempDir(), 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	tools, err := discoverMCPRuntimeTools(context.Background(), "notes", cfg, client, map[string]bool{})
	if err != nil || len(tools) != 5 {
		t.Fatalf("tools=%d err=%v", len(tools), err)
	}
	for _, tool := range tools {
		name := tool.(*MCPTool).rawName
		if got := strings.Contains(tool.Description(), "[破坏性操作]"); got != (name == "remove") {
			t.Errorf("%s: %s", name, tool.Description())
		}
	}
}
