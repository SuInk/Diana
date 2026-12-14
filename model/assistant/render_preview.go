// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"encoding/base64"
	"strconv"
	"strings"
	"sync"

	"github.com/SuInk/diana/model/agent"
	"github.com/SuInk/diana/model/llm"
)

// renderPreviewMaxRounds 是带检查的预览轮数上限。回放里检查每轮都
// 能再挑出点毛病，不设上限会一直改下去。
const renderPreviewMaxRounds = 2

// renderPreviewer 让 render 可以先把图给模型自己看：不看见自己画了什么，
// 就只能一次画完、画歪了也不知道（11-20 线上画「狗熊骑自行车」，写完 SVG 直接渲染发群，
// 脚没踩到踏板）。同一轮回复里所有格式共用一个，检查轮数合在一起算。
type renderPreviewer struct {
	mu     sync.Mutex
	parts  []llm.ContentPart // 附给下一轮模型看的预览图
	rounds int               // 已经带检查预览过几轮
}

// wantPreview 决定这次渲染是不是只给模型看：模型传了 preview=true 才预览，不传照常发出。
func wantPreview(input map[string]any) bool {
	requested, _ := input["preview"].(bool)
	return requested
}

// ToolResultParts 把预览图附给下一轮模型，取一次就清掉。
func (p *renderPreviewer) ToolResultParts(string) []llm.ContentPart {
	p.mu.Lock()
	defer p.mu.Unlock()
	parts := p.parts
	p.parts = nil
	return parts
}

// renderPreviewSchema 是各格式共用的预览参数。
func renderPreviewSchema() map[string]any {
	props := agent.TextDraftSchema(true)
	delete(props, "draft_id")
	props["edits"].(map[string]any)["description"] = "仅 source_type=draft_id 且 preview=true 时局部修改。原文须唯一且不重叠，保留空白"
	props["preview"] = toolBoolParam("true 时仅内部预览，不发到会话。不超过 512 KiB 的内联正文成功预览后返回 draft_id")
	props["expect"] = toolStringParam("按用户要求写明可从预览中核对的内容、关系和呈现效果")
	return props
}

// renderPreviewDescription 放在渲染工具说明的最前面：按需目录只带说明的前 120 字。
const renderPreviewDescription = `复杂成品用 preview=true 预览，改好再不带 preview 发出去。`

// renderPreviewReviewQuestion 是预览时请视觉模型挑毛病的问题。模型看自己画的图会直接
// 放行：11-20 回放画「狗熊骑自行车」，两次预览一张熊浮在车上只有一条腿、一张脚落在
// 车轮下面，模型看完都说可以发了。换一个只管挑问题的检查者，逐项点名才改得动。
func renderPreviewReviewQuestion(expect string) string {
	lead := "检查预览中影响使用或理解的问题："
	if expect = strings.TrimSpace(expect); expect != "" {
		lead = "成品应当是：" + expect + "\n对照要求检查预览，指出影响交付的问题："
	}
	return lead + "先核对关键内容、相互关系和整体效果，再检查错位、遮挡、截断及文字可读性。只报能从画面确认的偏差，按影响排序，写明位置、现状和预期。不臆测画面外的内容或功能。没有问题就只回答没有问题。"
}

// 预览建议不代替用户要求，检查预算耗尽也不能擅自发送未达标的版本。
func renderPreviewMessage(review string, round int) string {
	const prefix = "预览未发送。有 draft_id 时将编号填入 source，指定 source_type=draft_id，保留其他参数。"
	const deliver = "满足要求且用户要交付时，不带 preview 和 edits 再调用发送。"
	switch strings.TrimSpace(review) {
	case "":
		return prefix + "对照用户要求检查实际预览。" + deliver
	case "没有问题":
		return prefix + "检查未发现问题。" + deliver
	}
	if round >= renderPreviewMaxRounds {
		return prefix + "已检查 " + strconv.Itoa(round) + " 轮，不要再预览。核实剩余问题，照实说明限制。" + deliver
	}
	return prefix + "对照原始要求核实 review，修正实际偏差后再用 preview=true 和 expect 复查。" + deliver
}

// preview 存下预览图并请视觉模型挑毛病，返回检查结果和给模型的话。没写 expect 时只挑
// 画错的地方。
func (p *renderPreviewer) preview(ctx context.Context, runtime *Runtime, event MessageEvent, png []byte, expect string) (review, message string) {
	image := llm.ContentPart{Type: llm.ContentPartImageURL, ImageURL: "data:image/png;base64," + base64.StdEncoding.EncodeToString(png), Detail: "high"}
	p.mu.Lock()
	p.parts = []llm.ContentPart{image}
	if p.rounds >= renderPreviewMaxRounds {
		p.mu.Unlock()
		return "", "预览未发送。已用完自动检查次数，请自行核对预览，不要再预览。符合要求且需要交付时，有 draft_id 就将编号填入 source，指定 source_type=draft_id，保留其他参数，不带 preview 和 edits 发送。"
	}
	p.rounds++
	round := p.rounds
	p.mu.Unlock()
	answer, err := runtime.askImages(ctx, event, []llm.ContentPart{image}, renderPreviewReviewQuestion(expect))
	if err != nil {
		return "", renderPreviewMessage("", round)
	}
	return answer, renderPreviewMessage(answer, round)
}
