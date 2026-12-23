// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package agent

import "strings"

// DownloadHeaderNames 是下载公网直链时模型能自己填的请求头。Cookie、Authorization 这类
// 凭据头不在内：值要经模型写出来，登录信息会跟着进上下文和日志。
var DownloadHeaderNames = []string{"Referer", "User-Agent", "Origin", "Accept", "Accept-Language"}

// DownloadHeadersParam 是 download 和 send(files) 共用的 headers 参数定义。
func DownloadHeadersParam() map[string]any {
	properties := map[string]any{}
	for _, name := range DownloadHeaderNames {
		properties[name] = map[string]any{"type": "string"}
	}
	return map[string]any{
		"type":                 "object",
		"additionalProperties": false,
		"description":          "仅与 url 同用，下载时附带的请求头。有防盗链的图床把 Referer 填成图片所在网页，挑客户端的站点填浏览器的 User-Agent",
		"properties":           properties,
	}
}

// DownloadHeadersFromInput 读出模型填的请求头，空值丢掉；名字合不合规由下载那一侧检查。
func DownloadHeadersFromInput(raw any) map[string]string {
	fields, _ := raw.(map[string]any)
	var headers map[string]string
	for name, value := range fields {
		text, _ := value.(string)
		name, text = strings.TrimSpace(name), strings.TrimSpace(text)
		if name == "" || text == "" {
			continue
		}
		if headers == nil {
			headers = map[string]string{}
		}
		headers[name] = text
	}
	return headers
}

func isHTTPLink(value string) bool {
	value = strings.ToLower(strings.TrimSpace(value))
	return strings.HasPrefix(value, "http://") || strings.HasPrefix(value, "https://")
}
