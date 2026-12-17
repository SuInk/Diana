// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package agent

import (
	"slices"
	"strings"
)

// 只认验证中间页。普通文章可能讨论验证码，单凭正文里的关键词、超时或「请稍候」
// 不能让一次只读请求触发浏览器导航。
func browserVerificationPage(page RenderedPage) bool {
	title := strings.TrimSpace(page.Title)
	switch strings.ToLower(title) {
	case "安全验证", "百度安全验证", "人机验证", "security verification", "verify you are human", "attention required! | cloudflare":
		return true
	}
	if !isChallengeInterstitial(title) {
		return false
	}
	body := strings.ToLower(truncateText(page.Text, 2000))
	return strings.Contains(body, "cloudflare") || strings.Contains(body, "正在进行安全验证") ||
		strings.Contains(body, "verify you are human") || strings.Contains(body, "verifying you are human")
}

// 并行或批量读取结束后再串行切换，每批只打开一页，避免互相覆盖。只用 read 的
// 原始入参，不跟着网页输出的跳转地址导航。同一轮里已打开过（含失败）的不再自动打开。
func verificationURL(steps []Step, start int) string {
	for _, step := range steps[start:] {
		if step.Tool != browserRenderToolName || step.Skipped || step.Error != "" || !strings.Contains(step.Output, sourceStageVerification) {
			continue
		}
		urls := browserRenderURLs(step.Input)
		for i, page := range browserRenderPages(step.Output) {
			if page.SourceStage != sourceStageVerification || i >= len(urls) {
				continue
			}
			opened := slices.ContainsFunc(steps, func(prev Step) bool {
				return (prev.Tool == "browser_open" || prev.Tool == "sandbox_browser_open") && stringFromInput(prev.Input, "url") == urls[i]
			})
			if !opened {
				return urls[i]
			}
		}
	}
	return ""
}

// 仅在本轮裁剪过的工具里找。主人同时有两套浏览器时，公开网页仍优先留在
// 无登录态的沙箱；群友的沙箱直接叫 browser。打开失败不换用其他身份重试。
func (r *Runner) verificationOpen(steps []Step, start int) *parallelRead {
	url := verificationURL(steps, start)
	if url == "" {
		return nil
	}
	for _, family := range []string{"sandbox_browser", BrowserToolFamilyName} {
		name := family + "_open"
		tool, ok := r.registry.Get(name)
		if !ok {
			continue
		}
		input := map[string]any{"url": url}
		if explicitUserRequestKind(tool, input) != "" {
			return nil
		}
		return &parallelRead{tool: tool, action: llmAction{
			Action: "tool", Tool: name, Input: input, DisplayTool: family,
			DisplayInput: map[string]any{"action": "open", "url": url},
		}}
	}
	return nil
}
