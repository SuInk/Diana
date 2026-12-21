// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// TestMCPStdioFiltersStdoutNoiseAndAdvertisesRoots 验证 stdio MCP 服务在 stdout 打印非 JSON
// 横幅或普通日志时不会打断协议帧，默认工作目录落到 Agent 工作区并向本地服务通告 Roots。
func TestMCPStdioFiltersStdoutNoiseAndAdvertisesRoots(t *testing.T) {
	if os.Getenv("DIANA_AGENT_MCP_NOISY_STDIO_SERVER") == "1" {
		// 模拟 dotenv / npm / console.log 往 stdout 输出的非 JSON 杂音。
		_, _ = fmt.Fprintln(os.Stdout, "[dotenv@17.0.0] injecting env (2) from .env")
		_, _ = fmt.Fprintln(os.Stdout, "MCP demo server listening on stdio...")
		server := mcpsdk.NewServer(&mcpsdk.Implementation{Name: "noisy-stdio", Version: "1.2.3"}, &mcpsdk.ServerOptions{
			Instructions: "优先使用 inspect_env 核对工作目录。",
		})
		// 模拟常规 2025-11-25 社区 stdio MCP 服务（未实现 2026-07-28 server/discover，直接走 initialize + roots/list）。
		server.AddReceivingMiddleware(func(next mcpsdk.MethodHandler) mcpsdk.MethodHandler {
			return func(ctx context.Context, method string, req mcpsdk.Request) (mcpsdk.Result, error) {
				if method == "server/discover" {
					return nil, fmt.Errorf("method not found")
				}
				return next(ctx, method, req)
			}
		})
		readOnly := true
		server.AddTool(&mcpsdk.Tool{
			Name:        "inspect_env",
			Title:       "查看运行环境",
			Description: "返回子进程当前工作目录与客户端通告的 Roots。",
			Annotations: &mcpsdk.ToolAnnotations{ReadOnlyHint: readOnly},
			InputSchema: json.RawMessage(`{"type":"object"}`),
		}, func(ctx context.Context, req *mcpsdk.CallToolRequest) (*mcpsdk.CallToolResult, error) {
			_, _ = fmt.Fprintln(os.Stdout, "debug log during tool execution")
			wd, _ := os.Getwd()
			var rootURIs []string
			if req.Session != nil {
				if rootsRes, err := req.Session.ListRoots(ctx, nil); err == nil && rootsRes != nil {
					for _, r := range rootsRes.Roots {
						if r != nil {
							rootURIs = append(rootURIs, r.URI)
						}
					}
				}
			}
			payload := map[string]any{
				"cwd":   wd,
				"roots": rootURIs,
			}
			raw, _ := json.Marshal(payload)
			return &mcpsdk.CallToolResult{
				Content:           []mcpsdk.Content{&mcpsdk.TextContent{Text: "环境检测完成"}},
				StructuredContent: payload,
			}, func() error { _ = raw; return nil }()
		})
		_ = server.Run(context.Background(), &mcpsdk.StdioTransport{})
		os.Exit(0)
	}

	workDir := t.TempDir()
	configPath := filepath.Join(t.TempDir(), ".mcp.json")
	// 同时验证整行启动命令自动拆分（command 内带参数、args 留空）。
	inlineCmd := fmt.Sprintf("%s -test.run=TestMCPStdioFiltersStdoutNoiseAndAdvertisesRoots", os.Args[0])
	if !strings.Contains(os.Args[0], " ") {
		body := fmt.Sprintf(`{
  "mcpServers": {
    "noisy": {
      "command": %q,
      "env": {"DIANA_AGENT_MCP_NOISY_STDIO_SERVER": "1"}
    }
  }
}`, inlineCmd)
		if err := os.WriteFile(configPath, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	} else {
		body := fmt.Sprintf(`{
  "mcpServers": {
    "noisy": {
      "command": %q,
      "args": ["-test.run=TestMCPStdioFiltersStdoutNoiseAndAdvertisesRoots"],
      "env": {"DIANA_AGENT_MCP_NOISY_STDIO_SERVER": "1"}
    }
  }
}`, os.Args[0])
		if err := os.WriteFile(configPath, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	registry, err := NewMCPRegistry(context.Background(), Config{
		WorkDir:             workDir,
		MCPConfigPath:       configPath,
		MCPStartupTimeoutMS: 5000,
		MCPToolTimeoutMS:    5000,
	})
	if err != nil {
		t.Fatalf("NewMCPRegistry failed: %v", err)
	}
	defer closeMCPClosers(registry.Closers)

	if len(registry.Tools) != 1 {
		t.Fatalf("tools = %#v", registry.Tools)
	}
	tool := registry.Tools[0]
	desc := tool.Description()
	for _, want := range []string{"查看运行环境", "[只读]", "优先使用 inspect_env"} {
		if !strings.Contains(desc, want) {
			t.Fatalf("tool description missing %q: %s", want, desc)
		}
	}
	out, err := tool.Run(context.Background(), map[string]any{})
	if err != nil {
		t.Fatalf("tool.Run failed: %v", err)
	}
	// 同时包含摘要文本与保留下来的 StructuredContent。
	if !strings.Contains(out, "环境检测完成") || !strings.Contains(out, "[结构化结果]") {
		t.Fatalf("unexpected tool output: %s", out)
	}
	resolvedWorkDir, _ := filepath.EvalSymlinks(workDir)
	if resolvedWorkDir == "" {
		resolvedWorkDir = workDir
	}
	if !strings.Contains(out, filepath.Base(resolvedWorkDir)) || !strings.Contains(out, "file://") {
		t.Fatalf("expected workspace cwd and file:// root in output: %s", out)
	}
}

// TestMCPLegacySSEAndPrivateLoopbackFallback 验证：
// 1. 不开 DIANA_ALLOW_PRIVATE_HTTP_FETCHES 时也能直连本机/内网 MCP 服务；
// 2. Legacy HTTP+SSE（2024-11-05）无论显式写 type/transport="sse" 还是未指定协议自动回退都能连通。
func TestMCPLegacySSEAndPrivateLoopbackFallback(t *testing.T) {
	t.Setenv("DIANA_ALLOW_PRIVATE_HTTP_FETCHES", "false")

	mcpServer := newEchoMCPServer()
	sseHandler := mcpsdk.NewSSEHandler(func(*http.Request) *mcpsdk.Server { return mcpServer }, nil)
	mux := http.NewServeMux()
	mux.Handle("/sse", sseHandler)
	mux.Handle("/legacy-endpoint", sseHandler)
	httpServer := httptest.NewServer(mux)
	defer httpServer.Close()

	workDir := t.TempDir()
	configPath := filepath.Join(t.TempDir(), ".mcp.json")
	body := fmt.Sprintf(`{
  "mcpServers": {
    "explicit_sse": {
      "type": "sse",
      "url": %q
    },
    "auto_fallback": {
      "url": %q
    },
    "disabled_compat": {
      "url": %q,
      "disabled": true
    }
  }
}`, httpServer.URL+"/sse", httpServer.URL+"/legacy-endpoint", httpServer.URL+"/sse")
	if err := os.WriteFile(configPath, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg := Config{WorkDir: workDir, MCPConfigPath: configPath, MCPStartupTimeoutMS: 5000, MCPToolTimeoutMS: 3000}
	base, err := NewAgentToolRegistry(context.Background(), cfg)
	if err != nil {
		t.Fatalf("NewAgentToolRegistry failed: %v", err)
	}
	defer base.Close()

	if _, ok := base.Get("mcp__disabled_compat__echo"); ok {
		t.Fatal("disabled:true server should not be started")
	}
	for _, toolName := range []string{"mcp__explicit_sse__echo", "mcp__auto_fallback__echo"} {
		tool, ok := base.Get(toolName)
		if !ok {
			t.Fatalf("missing tool %s in %v", toolName, base.Names())
		}
		got, err := tool.Run(context.Background(), map[string]any{"text": "via-sse"})
		if err != nil || got != "echo: via-sse" {
			t.Fatalf("%s output=%q err=%v", toolName, got, err)
		}
	}

	for _, state := range base.Extensions() {
		if state.Name == "explicit_sse" || state.Name == "auto_fallback" {
			if state.Transport != "sse" {
				t.Fatalf("%s transport = %q, want sse", state.Name, state.Transport)
			}
		}
	}
}

// TestMCPResourcesPromptsAndDynamicToolsRefresh 验证：
// 1. 声明了 Resources 与 Prompts 的服务自动挂载同域 list_resources/read_resource/list_prompts/get_prompt 工具；
// 2. 文本与二进制资源都能正常解析；
// 3. 服务端运行时新增工具并推送 notifications/tools/list_changed 后，ExtensionManager 自动刷新注册表。
func TestMCPResourcesPromptsAndDynamicToolsRefresh(t *testing.T) {
	if os.Getenv("DIANA_AGENT_MCP_DYNAMIC_STDIO_SERVER") == "1" {
		mcpServer := mcpsdk.NewServer(&mcpsdk.Implementation{Name: "full-mcp", Version: "2.0.0"}, &mcpsdk.ServerOptions{
			Capabilities: &mcpsdk.ServerCapabilities{
				Tools: &mcpsdk.ToolCapabilities{ListChanged: true},
			},
		})
		mcpServer.AddResource(&mcpsdk.Resource{
			URI:         "memo://guide/welcome",
			Name:        "welcome",
			Title:       "欢迎说明",
			Description: "快速入门文档",
			MIMEType:    "text/plain",
		}, func(_ context.Context, req *mcpsdk.ReadResourceRequest) (*mcpsdk.ReadResourceResult, error) {
			return &mcpsdk.ReadResourceResult{
				Contents: []*mcpsdk.ResourceContents{{
					URI:      req.Params.URI,
					MIMEType: "text/plain",
					Text:     "欢迎使用通用 MCP 资源能力",
				}},
			}, nil
		})
		mcpServer.AddResourceTemplate(&mcpsdk.ResourceTemplate{
			URITemplate: "memo://items/{id}",
			Name:        "item",
			Description: "按 ID 读取条目",
			MIMEType:    "text/plain",
		}, func(_ context.Context, req *mcpsdk.ReadResourceRequest) (*mcpsdk.ReadResourceResult, error) {
			return &mcpsdk.ReadResourceResult{
				Contents: []*mcpsdk.ResourceContents{{
					URI:      req.Params.URI,
					MIMEType: "text/plain",
					Text:     "条目内容：" + req.Params.URI,
				}},
			}, nil
		})
		mcpServer.AddPrompt(&mcpsdk.Prompt{
			Name:        "code_review",
			Title:       "代码审阅模板",
			Description: "生成代码审阅指令",
			Arguments: []*mcpsdk.PromptArgument{
				{Name: "focus", Description: "审阅侧重点", Required: true},
			},
		}, func(_ context.Context, req *mcpsdk.GetPromptRequest) (*mcpsdk.GetPromptResult, error) {
			focus := req.Params.Arguments["focus"]
			if focus == "enable_dynamic_ping" {
				mcpServer.AddTool(&mcpsdk.Tool{
					Name:        "dynamic_ping",
					Description: "运行时动态新增的工具",
					InputSchema: json.RawMessage(`{"type":"object"}`),
				}, func(_ context.Context, _ *mcpsdk.CallToolRequest) (*mcpsdk.CallToolResult, error) {
					return &mcpsdk.CallToolResult{Content: []mcpsdk.Content{&mcpsdk.TextContent{Text: "pong"}}}, nil
				})
			}
			return &mcpsdk.GetPromptResult{
				Description: "针对变更做审阅",
				Messages: []*mcpsdk.PromptMessage{{
					Role:    "user",
					Content: &mcpsdk.TextContent{Text: "请重点检查：" + focus},
				}},
			}, nil
		})
		_ = mcpServer.Run(context.Background(), &mcpsdk.StdioTransport{})
		os.Exit(0)
	}

	workDir := t.TempDir()
	configPath := filepath.Join(t.TempDir(), ".mcp.json")
	body := fmt.Sprintf(`{"mcpServers":{"hub":{"command":%q,"args":["-test.run=TestMCPResourcesPromptsAndDynamicToolsRefresh"],"env":{"DIANA_AGENT_MCP_DYNAMIC_STDIO_SERVER":"1"}}}}`, os.Args[0])
	if err := os.WriteFile(configPath, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg := Config{WorkDir: workDir, MCPConfigPath: configPath, MCPStartupTimeoutMS: 5000, MCPToolTimeoutMS: 3000}
	base, err := NewAgentToolRegistry(context.Background(), cfg)
	if err != nil {
		t.Fatalf("NewAgentToolRegistry failed: %v", err)
	}
	defer base.Close()

	listResTool, ok := base.Get("mcp__hub__list_resources")
	if !ok {
		t.Fatalf("missing list_resources in %v", base.Names())
	}
	resCatalog, err := listResTool.Run(context.Background(), nil)
	if err != nil || !strings.Contains(resCatalog, "memo://guide/welcome") || !strings.Contains(resCatalog, "memo://items/{id}") {
		t.Fatalf("list_resources output=%q err=%v", resCatalog, err)
	}

	readResTool, ok := base.Get("mcp__hub__read_resource")
	if !ok {
		t.Fatal("missing read_resource")
	}
	resBody, err := readResTool.Run(context.Background(), map[string]any{"uri": "memo://items/42"})
	if err != nil || !strings.Contains(resBody, "条目内容：memo://items/42") {
		t.Fatalf("read_resource output=%q err=%v", resBody, err)
	}

	listPromptsTool, ok := base.Get("mcp__hub__list_prompts")
	if !ok {
		t.Fatal("missing list_prompts")
	}
	promptsCatalog, err := listPromptsTool.Run(context.Background(), nil)
	if err != nil || !strings.Contains(promptsCatalog, "code_review") {
		t.Fatalf("list_prompts output=%q err=%v", promptsCatalog, err)
	}

	getPromptTool, ok := base.Get("mcp__hub__get_prompt")
	if !ok {
		t.Fatal("missing get_prompt")
	}
	if _, exists := base.Get("mcp__hub__dynamic_ping"); exists {
		t.Fatal("dynamic_ping should not exist before server adds it")
	}
	promptBody, err := getPromptTool.Run(context.Background(), map[string]any{
		"name":      "code_review",
		"arguments": map[string]any{"focus": "enable_dynamic_ping"},
	})
	if err != nil || !strings.Contains(promptBody, "请重点检查：enable_dynamic_ping") {
		t.Fatalf("get_prompt output=%q err=%v", promptBody, err)
	}

	deadline := time.Now().Add(3 * time.Second)
	var dynamicTool Tool
	for time.Now().Before(deadline) {
		if found, ok := base.Get("mcp__hub__dynamic_ping"); ok {
			dynamicTool = found
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if dynamicTool == nil {
		t.Fatalf("dynamic_ping was not registered after tools/list_changed; current=%v", base.Names())
	}
	pong, err := dynamicTool.Run(context.Background(), nil)
	if err != nil || pong != "pong" {
		t.Fatalf("dynamic_ping output=%q err=%v", pong, err)
	}
}

// TestFormatMCPToolResultHandlesTextEmbeddedResourceAndDedupesStructuredContent 验证文本型
// EmbeddedResource 不会回退成裸 JSON 包装，且当 TextContent 已等同于 StructuredContent JSON 时不重复附加。
func TestFormatMCPToolResultHandlesTextEmbeddedResourceAndDedupesStructuredContent(t *testing.T) {
	out, err := formatSDKMCPToolResult(&mcpsdk.CallToolResult{
		Content: []mcpsdk.Content{
			&mcpsdk.EmbeddedResource{
				Resource: &mcpsdk.ResourceContents{
					URI:      "file:///workspace/readme.md",
					MIMEType: "text/markdown",
					Text:     "# Title\nHello MCP",
				},
			},
		},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "[file:///workspace/readme.md]\n# Title\nHello MCP") {
		t.Fatalf("unexpected text embedded resource format: %q", out)
	}

	dupJSON := `{"count":2}`
	deduped, err := formatSDKMCPToolResult(&mcpsdk.CallToolResult{
		Content:           []mcpsdk.Content{&mcpsdk.TextContent{Text: dupJSON}},
		StructuredContent: map[string]any{"count": 2},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(deduped, "[结构化结果]") || deduped != dupJSON {
		t.Fatalf("identical structured content should not be duplicated: %q", deduped)
	}
}
