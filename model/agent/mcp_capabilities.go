// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/SuInk/diana/model/llm"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	mcpSyntheticListResourcesRawName = "list_resources"
	mcpSyntheticReadResourceRawName  = "read_resource"
	mcpSyntheticListPromptsRawName   = "list_prompts"
	mcpSyntheticGetPromptRawName     = "get_prompt"
)

type mcpResourceInfo struct {
	URI         string `json:"uri"`
	Name        string `json:"name,omitempty"`
	Title       string `json:"title,omitempty"`
	Description string `json:"description,omitempty"`
	MIMEType    string `json:"mime_type,omitempty"`
	Size        int64  `json:"size,omitempty"`
}

type mcpResourceTemplateInfo struct {
	URITemplate string `json:"uri_template"`
	Name        string `json:"name,omitempty"`
	Title       string `json:"title,omitempty"`
	Description string `json:"description,omitempty"`
	MIMEType    string `json:"mime_type,omitempty"`
}

type mcpPromptArgumentInfo struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Required    bool   `json:"required,omitempty"`
}

type mcpPromptInfo struct {
	Name        string                  `json:"name"`
	Title       string                  `json:"title,omitempty"`
	Description string                  `json:"description,omitempty"`
	Arguments   []mcpPromptArgumentInfo `json:"arguments,omitempty"`
}

func (c *MCPClient) serverCapabilities(ctx context.Context) (*mcpsdk.ServerCapabilities, string, *mcpsdk.Implementation, error) {
	state, err := c.activeSession(ctx)
	if err != nil {
		return nil, "", nil, err
	}
	initRes := state.session.InitializeResult()
	if initRes == nil {
		return nil, "", nil, nil
	}
	return initRes.Capabilities, c.redactor.text(strings.TrimSpace(initRes.Instructions)), initRes.ServerInfo, nil
}

func (c *MCPClient) ListResources(ctx context.Context) ([]mcpResourceInfo, []mcpResourceTemplateInfo, error) {
	state, err := c.activeSession(ctx)
	if err != nil {
		return nil, nil, err
	}
	var resources []mcpResourceInfo
	var cursor string
	for {
		res, err := state.session.ListResources(ctx, &mcpsdk.ListResourcesParams{Cursor: cursor})
		if err != nil {
			if mcpTransportClosed(err) || !state.alive() {
				c.dropSession(state)
			}
			return nil, nil, c.redactor.error(withMCPStderr(err, state.stderr))
		}
		for _, item := range res.Resources {
			if item == nil || strings.TrimSpace(item.URI) == "" {
				continue
			}
			resources = append(resources, mcpResourceInfo{
				URI:         c.redactor.text(item.URI),
				Name:        c.redactor.text(item.Name),
				Title:       c.redactor.text(item.Title),
				Description: c.redactor.text(item.Description),
				MIMEType:    item.MIMEType,
				Size:        item.Size,
			})
		}
		if strings.TrimSpace(res.NextCursor) == "" {
			break
		}
		cursor = res.NextCursor
	}

	var templates []mcpResourceTemplateInfo
	cursor = ""
	for {
		res, err := state.session.ListResourceTemplates(ctx, &mcpsdk.ListResourceTemplatesParams{Cursor: cursor})
		if err != nil {
			// 部分服务只实现了 resources/list 而未实现 resources/templates/list，忽略方法不存在类错误。
			break
		}
		for _, item := range res.ResourceTemplates {
			if item == nil || strings.TrimSpace(item.URITemplate) == "" {
				continue
			}
			templates = append(templates, mcpResourceTemplateInfo{
				URITemplate: c.redactor.text(item.URITemplate),
				Name:        c.redactor.text(item.Name),
				Title:       c.redactor.text(item.Title),
				Description: c.redactor.text(item.Description),
				MIMEType:    item.MIMEType,
			})
		}
		if strings.TrimSpace(res.NextCursor) == "" {
			break
		}
		cursor = res.NextCursor
	}
	return resources, templates, nil
}

func (c *MCPClient) ReadResource(ctx context.Context, uri string) (string, error) {
	uri = strings.TrimSpace(uri)
	if uri == "" {
		return "", errors.New("uri is required")
	}
	timeout := c.toolTimeout
	if timeout <= 0 {
		timeout = time.Duration(DefaultMCPToolTimeoutMS) * time.Millisecond
	}
	callCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	state, err := c.activeSession(callCtx)
	if err != nil {
		return "", err
	}
	mark := state.stderr.written()
	media := c.mediaCollector(time.Now())
	res, err := state.session.ReadResource(callCtx, &mcpsdk.ReadResourceParams{URI: uri})
	if err != nil {
		if mcpTransportClosed(err) || !state.alive() {
			c.dropSession(state)
		}
		return "", c.redactor.error(withMCPStderrSince(fmt.Errorf("mcp server %q resources/read %q failed: %w", c.name, uri, err), state.stderr, mark))
	}
	if res == nil || len(res.Contents) == 0 {
		return "", nil
	}
	var parts []string
	for _, item := range res.Contents {
		parts = append(parts, formatMCPResourceContents(item, media)...)
	}
	output := c.redactor.text(strings.TrimSpace(strings.Join(parts, "\n")))
	return output, nil
}

func (c *MCPClient) ListPrompts(ctx context.Context) ([]mcpPromptInfo, error) {
	state, err := c.activeSession(ctx)
	if err != nil {
		return nil, err
	}
	var prompts []mcpPromptInfo
	var cursor string
	for {
		res, err := state.session.ListPrompts(ctx, &mcpsdk.ListPromptsParams{Cursor: cursor})
		if err != nil {
			if mcpTransportClosed(err) || !state.alive() {
				c.dropSession(state)
			}
			return nil, c.redactor.error(withMCPStderr(err, state.stderr))
		}
		for _, item := range res.Prompts {
			if item == nil || strings.TrimSpace(item.Name) == "" {
				continue
			}
			var args []mcpPromptArgumentInfo
			for _, arg := range item.Arguments {
				if arg == nil || strings.TrimSpace(arg.Name) == "" {
					continue
				}
				args = append(args, mcpPromptArgumentInfo{
					Name:        arg.Name,
					Description: c.redactor.text(arg.Description),
					Required:    arg.Required,
				})
			}
			prompts = append(prompts, mcpPromptInfo{
				Name:        item.Name,
				Title:       c.redactor.text(item.Title),
				Description: c.redactor.text(item.Description),
				Arguments:   args,
			})
		}
		if strings.TrimSpace(res.NextCursor) == "" {
			return prompts, nil
		}
		cursor = res.NextCursor
	}
}

func (c *MCPClient) GetPrompt(ctx context.Context, name string, arguments map[string]string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", errors.New("name is required")
	}
	timeout := c.toolTimeout
	if timeout <= 0 {
		timeout = time.Duration(DefaultMCPToolTimeoutMS) * time.Millisecond
	}
	callCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	state, err := c.activeSession(callCtx)
	if err != nil {
		return "", err
	}
	mark := state.stderr.written()
	media := c.mediaCollector(time.Now())
	res, err := state.session.GetPrompt(callCtx, &mcpsdk.GetPromptParams{Name: name, Arguments: arguments})
	if err != nil {
		if mcpTransportClosed(err) || !state.alive() {
			c.dropSession(state)
		}
		return "", c.redactor.error(withMCPStderrSince(fmt.Errorf("mcp server %q prompts/get %q failed: %w", c.name, name, err), state.stderr, mark))
	}
	if res == nil {
		return "", nil
	}
	var parts []string
	if desc := strings.TrimSpace(res.Description); desc != "" {
		parts = append(parts, desc)
	}
	for _, msg := range res.Messages {
		if msg == nil || msg.Content == nil {
			continue
		}
		role := strings.TrimSpace(string(msg.Role))
		if role == "" {
			role = "user"
		}
		rendered := strings.Join(formatMCPContentPart(msg.Content, media), "\n")
		parts = append(parts, fmt.Sprintf("[%s]\n%s", role, rendered))
	}
	return c.redactor.text(strings.TrimSpace(strings.Join(parts, "\n\n"))), nil
}

func formatMCPResourceContents(res *mcpsdk.ResourceContents, media *mcpMediaCollector) []string {
	if res == nil {
		return nil
	}
	if len(res.Blob) > 0 {
		label := "资源"
		if strings.TrimSpace(res.URI) != "" {
			label = "资源 " + res.URI
		}
		return []string{media.binary(label, res.MIMEType, mcpResourceName(res.URI), res.Blob)}
	}
	if res.Text != "" {
		var out []string
		if uri := strings.TrimSpace(res.URI); uri != "" {
			out = append(out, fmt.Sprintf("[%s]\n%s", uri, res.Text))
		} else {
			out = append(out, res.Text)
		}
		out = append(out, media.textPaths(res.Text)...)
		return out
	}
	if body, err := json.Marshal(res); err == nil {
		return []string{string(body)}
	}
	return nil
}

func formatMCPContentPart(content mcpsdk.Content, media *mcpMediaCollector) []string {
	if content == nil {
		return nil
	}
	switch typed := content.(type) {
	case *mcpsdk.TextContent:
		out := []string{typed.Text}
		out = append(out, media.textPaths(typed.Text)...)
		return out
	case *mcpsdk.ImageContent:
		return []string{media.binary("图片", typed.MIMEType, "", typed.Data)}
	case *mcpsdk.AudioContent:
		return []string{media.binary("音频", typed.MIMEType, "", typed.Data)}
	case *mcpsdk.EmbeddedResource:
		if typed.Resource != nil {
			return formatMCPResourceContents(typed.Resource, media)
		}
	case *mcpsdk.ResourceLink:
		var out []string
		if body, err := content.MarshalJSON(); err == nil {
			out = append(out, string(body))
		}
		if line := media.resourceLink(typed); line != "" {
			out = append(out, line)
		}
		return out
	}
	if body, err := content.MarshalJSON(); err == nil {
		return []string{string(body)}
	}
	return nil
}

// buildMCPCapabilityTools 为声明了 Resources 或 Prompts 能力的 MCP 服务生成同域桥接工具，
// 挂在该服务自己的 mcp__<server>__* 命名空间下，自动继承同一套机器人/群/成员权限与常驻档位。
func buildMCPCapabilityTools(
	client *MCPClient,
	serverName string,
	server mcpServerConfig,
	caps *mcpsdk.ServerCapabilities,
	rawToolNames map[string]bool,
	usedNames map[string]bool,
) []Tool {
	if caps == nil {
		return nil
	}
	var out []Tool
	add := func(rawName, desc string, schema map[string]any, run func(context.Context, map[string]any) (string, error), withMedia bool) {
		if rawToolNames[rawName] || !server.allowsTool(rawName) {
			return
		}
		modelName := uniqueMCPModelToolName(serverName, rawName, usedNames)
		out = append(out, &mcpSyntheticTool{
			serverName: serverName,
			rawName:    rawName,
			modelName:  modelName,
			desc:       desc,
			schema:     schema,
			run:        run,
			withMedia:  withMedia,
		})
	}

	if caps.Resources != nil {
		add(
			mcpSyntheticListResourcesRawName,
			"列出该 MCP 服务提供的静态资源（resources/list）与 URI 模板（resources/templates/list）。",
			toolObjectSchema(nil, map[string]any{}),
			func(ctx context.Context, _ map[string]any) (string, error) {
				timeout := client.toolTimeout
				if timeout <= 0 {
					timeout = time.Duration(DefaultMCPToolTimeoutMS) * time.Millisecond
				}
				callCtx, cancel := context.WithTimeout(ctx, timeout)
				defer cancel()
				resources, templates, err := client.ListResources(callCtx)
				if err != nil {
					return "", err
				}
				payload := map[string]any{
					"resources": resources,
				}
				if len(templates) > 0 {
					payload["resource_templates"] = templates
				}
				body, err := json.MarshalIndent(payload, "", "  ")
				return string(body), err
			},
			false,
		)
		add(
			mcpSyntheticReadResourceRawName,
			"读取该 MCP 服务的指定资源内容（resources/read），支持文本和二进制图片/音频/文件资源。",
			toolObjectSchema([]string{"uri"}, map[string]any{
				"uri": toolStringParam("要读取的资源 URI（取自 list_resources 或按 uri_template 展开）"),
			}),
			func(ctx context.Context, input map[string]any) (string, error) {
				return client.ReadResource(ctx, stringFromInput(input, "uri"))
			},
			true,
		)
	}

	if caps.Prompts != nil {
		add(
			mcpSyntheticListPromptsRawName,
			"列出该 MCP 服务提供的提示词模板及其参数定义（prompts/list）。",
			toolObjectSchema(nil, map[string]any{}),
			func(ctx context.Context, _ map[string]any) (string, error) {
				timeout := client.toolTimeout
				if timeout <= 0 {
					timeout = time.Duration(DefaultMCPToolTimeoutMS) * time.Millisecond
				}
				callCtx, cancel := context.WithTimeout(ctx, timeout)
				defer cancel()
				prompts, err := client.ListPrompts(callCtx)
				if err != nil {
					return "", err
				}
				body, err := json.MarshalIndent(map[string]any{"prompts": prompts}, "", "  ")
				return string(body), err
			},
			false,
		)
		add(
			mcpSyntheticGetPromptRawName,
			"获取并渲染该 MCP 服务的提示词模板内容（prompts/get）。",
			toolObjectSchema([]string{"name"}, map[string]any{
				"name":      toolStringParam("提示词模板名称（取自 list_prompts）"),
				"arguments": toolStringMapParam("模板参数键值对，可选"),
			}),
			func(ctx context.Context, input map[string]any) (string, error) {
				return client.GetPrompt(ctx, stringFromInput(input, "name"), stringMapFromInput(input, "arguments"))
			},
			true,
		)
	}

	return out
}

type mcpSyntheticTool struct {
	serverName string
	rawName    string
	modelName  string
	desc       string
	schema     map[string]any
	run        func(context.Context, map[string]any) (string, error)
	withMedia  bool
}

func (t *mcpSyntheticTool) Name() string { return t.modelName }

func (t *mcpSyntheticTool) Description() string {
	return fmt.Sprintf("MCP 服务 %s 的内置协议工具 %s。%s", t.serverName, t.rawName, t.desc)
}

func (t *mcpSyntheticTool) InputSchema() map[string]any { return t.schema }

func (t *mcpSyntheticTool) Run(ctx context.Context, input map[string]any) (string, error) {
	return t.run(ctx, input)
}

func (t *mcpSyntheticTool) ToolResultParts(output string) []llm.ContentPart {
	if !t.withMedia {
		return nil
	}
	return (&MCPTool{}).ToolResultParts(output)
}
