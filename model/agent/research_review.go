// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"github.com/SuInk/diana/model/llm"
)

// 联网收尾前的细节复核。
//
// research 类回放里失败几乎都是同一种：搜到的只覆盖一角（单个赛季公告、名字相近的
// 仓库），正文却把整份更新清单、出处归属写得像查证过。同样的要求已经写在调研策略、
// 检索观察和 send 说明里，gemini 照样凭印象补全；把这句话再加一遍没有效果，
// 让它在收尾信封里自报「哪些没原文」，它也会对自己的记忆填「无」。所以这里换一个
// 只看证据的调用：拿草稿和本轮工具读到的内容逐项对照，列出找不到原文的细节，
// 打回一次让主模型删掉或标成没查实。
//
// 只看工具输出、当前问题和本轮最近对话上文，不看跨群历史和长期记忆库：它只判断
// 「这条具体细节有没有出处」，不判断对错，也不判断该不该回。复核调用失败或输出
// 看不懂时放行，不拦正常回复。
const (
	researchReviewEvidenceBudget       = 28000
	researchReviewStepBudget           = 6000
	researchReviewCurrentContextBudget = 6000
	researchReviewHistoryContextBudget = 6000
	researchReviewMaxImages            = 4
	researchReviewReasoningFallback    = "minimal"
)

const researchReviewPrompt = `你在核对一条群聊机器人回复草稿的具体细节有没有出处。输入是近期上文、当前问题（含附带的图片/图片描述）与运行通知、本轮工具读到的内容（搜索候选、网页正文及其他工具结果）以及草稿。
找出草稿里在上文（含图片内容/摘要、最近群聊、运行时通知）和工具内容中都找不到原文支持、却写成确定事实的具体细节：版本号、日期、数字、价格、规格，更新或功能清单里的条目，出处、归属、谁基于谁。
不算问题的：
- 常识背景；对问题、近期群聊上文、附带原图或图片描述已有信息的复述与归纳；
- 草稿已经说明是印象、推测、没查实的部分，或“公开文档未提及/未查到”类否定事实；
- 工具内容里能找到的内容（意思一致即可，不要求逐字）；
- 发送控制标记与内部别名（如 <diana-quote .../>、<diana-at .../>、im_message_...、im_user_...）、人设口吻或动作描写（如“（翻完资料）”）、以及系统通知里已发消息的回指。
只输出 JSON：{"unsupported":["细节1","细节2"]}，没有就输出 {"unsupported":[]}。每条用草稿里的原词，最多 8 条。`

// researchedThisRun 报告这一轮有没有成功调用过联网检索或网页读取。
func researchedThisRun(steps []Step) bool {
	for _, step := range steps {
		if (step.Tool == webSearchToolName || step.Tool == browserRenderToolName) && !step.Skipped && step.Error == "" {
			return true
		}
	}
	return false
}

// ResearchDetailReviewPurpose 是联网细节复核调用的用途标签，与主回复 reply 区分开，
// 避免无工具的短提示词复核混进主回复缓存口径或污染主回复会话前缀路由键。
const ResearchDetailReviewPurpose = "research_detail_review"

// reviewUnsupportedDetails 返回草稿里没有上文或工具原文支持的细节，用顿号连接；没有或复核失败返回空串。
func (r *Runner) reviewUnsupportedDetails(ctx context.Context, history []llm.Message, draft string, steps []Step) string {
	draft = strings.TrimSpace(draft)
	evidence := researchReviewEvidence(steps)
	if draft == "" || evidence == "" {
		return ""
	}
	question, images := researchReviewQuestionAndImages(history)
	cleanDraft := prepareResearchReviewDraft(draft)
	if cleanDraft == "" {
		return ""
	}
	reviewCtx := llm.WithCallPurpose(llm.WithHiddenOutput(ctx), ResearchDetailReviewPurpose)
	userMessage := buildResearchReviewUserMessage(question, images, evidence, cleanDraft)
	resp, err := r.client.Generate(reviewCtx, llm.GenerateRequest{
		ReasoningEffortFallback: researchReviewReasoningFallback,
		Messages: []llm.Message{
			{Role: llm.RoleSystem, Content: researchReviewPrompt},
			userMessage,
		},
	})
	if (err != nil || resp == nil) && len(images) > 0 {
		// 若为复核用途单独路由了不支持视觉的纯文本模型，降级重跑一次纯文本复核。
		textOnlyMessage := buildResearchReviewUserMessage(question, nil, evidence, cleanDraft)
		resp, err = r.client.Generate(reviewCtx, llm.GenerateRequest{
			ReasoningEffortFallback: researchReviewReasoningFallback,
			Messages: []llm.Message{
				{Role: llm.RoleSystem, Content: researchReviewPrompt},
				textOnlyMessage,
			},
		})
	}
	if err != nil || resp == nil {
		return ""
	}
	return parseUnsupportedDetails(resp.Text)
}

func buildResearchReviewUserMessage(question string, images []llm.ContentPart, evidence, draft string) llm.Message {
	head := "【问题】\n" + question
	tail := "\n\n【工具内容】\n" + evidence + "\n\n【草稿】\n" + draft
	if len(images) == 0 {
		return llm.Message{Role: llm.RoleUser, Content: head + tail}
	}
	parts := make([]llm.ContentPart, 0, len(images)+2)
	parts = append(parts, llm.ContentPart{Type: llm.ContentPartText, Text: head + "\n【随问题与近期候选附带的原始图片】"})
	parts = append(parts, images...)
	parts = append(parts, llm.ContentPart{Type: llm.ContentPartText, Text: tail})
	return llm.Message{Role: llm.RoleUser, Parts: parts}
}

var researchReviewTagPattern = regexp.MustCompile(`<diana-(?:quote|at)\b[^>]*/>|<diana-(?:quote|at)\b[^>]*>`)
var researchReviewInternalIDPattern = regexp.MustCompile(`^(?:im_(?:message|user|group|bot)|pv_[a-z_]+|msg)_[A-Za-z0-9_-]+$`)

func prepareResearchReviewDraft(draft string) string {
	replaced := strings.NewReplacer("<diana-message/>", "\n", "<diana-br/>", "\n").Replace(draft)
	replaced = researchReviewTagPattern.ReplaceAllString(replaced, "")
	return strings.TrimSpace(replaced)
}

func researchReviewQuestionAndImages(history []llm.Message) (string, []llm.ContentPart) {
	if len(history) == 0 {
		return "", nil
	}
	type item struct {
		text    string
		images  []llm.ContentPart
		current bool
	}
	var all []item
	for _, msg := range history {
		text, images, ok := classifyResearchReviewMessage(msg)
		if !ok {
			continue
		}
		all = append(all, item{text: text, images: images})
	}
	if len(all) == 0 {
		return "", nil
	}

	// 只把最后一轮（最后一个【当前需要回复的消息】起，含它前面的候选图与后面的补充/运行通知）
	// 视为 current。续接模式下前缀里还留着前几轮的【当前需要回复的消息】，若全按 current 处理，
	// 旧轮次会把最新问题和运行刚送达的【你另一条回复刚发到了这里】挤出预算。
	lastAnchor := -1
	for i := len(all) - 1; i >= 0; i-- {
		if strings.Contains(all[i].text, "【当前需要回复的消息】") {
			lastAnchor = i
			break
		}
	}
	if lastAnchor < 0 {
		for i := len(all) - 1; i >= 0; i-- {
			if hasResearchReviewCurrentMarker(all[i].text) {
				lastAnchor = i
			} else if lastAnchor >= 0 {
				break
			}
		}
	}
	if lastAnchor < 0 {
		all[len(all)-1].current = true
	} else {
		for i := lastAnchor; i < len(all); i++ {
			all[i].current = true
		}
		for i := lastAnchor - 1; i >= 0 && i >= lastAnchor-3; i-- {
			if strings.Contains(all[i].text, "【当前需要回复的消息】") || strings.HasPrefix(all[i].text, "[历史机器人发言]") {
				break
			}
			if isResearchReviewCandidateImageMessage(all[i].text) {
				all[i].current = true
			}
		}
	}

	var currentTexts []string
	var collectedImages []llm.ContentPart
	seenImageURLs := map[string]bool{}
	currentUsed := 0
	for i := len(all) - 1; i >= 0; i-- {
		entry := all[i]
		if !entry.current {
			continue
		}
		for _, img := range entry.images {
			if len(collectedImages) < researchReviewMaxImages && !seenImageURLs[img.ImageURL] {
				seenImageURLs[img.ImageURL] = true
				collectedImages = append(collectedImages, img)
			}
		}
		if entry.text == "" || currentUsed >= researchReviewCurrentContextBudget {
			continue
		}
		text := entry.text
		runes := []rune(text)
		remain := researchReviewCurrentContextBudget - currentUsed
		if len(runes) > remain {
			if len(currentTexts) == 0 {
				text = "…" + string(runes[len(runes)-remain:])
			} else if remain > 120 {
				text = "…" + string(runes[len(runes)-remain:])
			} else {
				continue
			}
			runes = []rune(text)
		}
		currentTexts = append(currentTexts, text)
		currentUsed += len(runes)
	}
	for left, right := 0, len(currentTexts)-1; left < right; left, right = left+1, right-1 {
		currentTexts[left], currentTexts[right] = currentTexts[right], currentTexts[left]
	}

	var historyTexts []string
	historyUsed := 0
	for i := len(all) - 1; i >= 0; i-- {
		entry := all[i]
		if entry.current || entry.text == "" {
			continue
		}
		// 若最近历史消息带图片但不在 current，也补到剩余图片额度内。
		for _, img := range entry.images {
			if len(collectedImages) < researchReviewMaxImages && !seenImageURLs[img.ImageURL] {
				seenImageURLs[img.ImageURL] = true
				collectedImages = append(collectedImages, img)
			}
		}
		runes := []rune(entry.text)
		if historyUsed+len(runes) > researchReviewHistoryContextBudget {
			remain := researchReviewHistoryContextBudget - historyUsed
			if remain > 120 {
				historyTexts = append(historyTexts, "…"+string(runes[len(runes)-remain:]))
			}
			break
		}
		historyTexts = append(historyTexts, entry.text)
		historyUsed += len(runes)
	}
	for left, right := 0, len(historyTexts)-1; left < right; left, right = left+1, right-1 {
		historyTexts[left], historyTexts[right] = historyTexts[right], historyTexts[left]
	}

	combined := append(historyTexts, currentTexts...)
	return strings.Join(combined, "\n"), collectedImages
}

func classifyResearchReviewMessage(msg llm.Message) (text string, images []llm.ContentPart, keep bool) {
	switch msg.Role {
	case llm.RoleAssistant:
		if !llm.IsHistoryReplyMessage(msg) {
			return "", nil, false
		}
		reply := strings.TrimSpace(prepareResearchReviewDraft(llm.HistoryReplyText(msg)))
		if reply == "" {
			return "", nil, false
		}
		return "[历史机器人发言] " + reply, nil, true
	case llm.RoleUser:
	default:
		return "", nil, false
	}

	text, images = extractResearchReviewMessageParts(msg)
	if text == "" && len(images) == 0 {
		return "", nil, false
	}
	if isResearchReviewNoiseMessage(msg, text) {
		return "", nil, false
	}
	return text, images, true
}

func isResearchReviewCandidateImageMessage(text string) bool {
	return strings.Contains(text, "<sender_earlier_images>") || strings.Contains(text, "<recent_context_images>")
}

func extractResearchReviewMessageParts(msg llm.Message) (string, []llm.ContentPart) {
	if len(msg.Parts) == 0 {
		return strings.TrimSpace(msg.Content), nil
	}
	var texts []string
	if c := strings.TrimSpace(msg.Content); c != "" {
		texts = append(texts, c)
	}
	var images []llm.ContentPart
	for _, part := range msg.Parts {
		switch part.Type {
		case llm.ContentPartText:
			if t := strings.TrimSpace(part.Text); t != "" {
				texts = append(texts, t)
			}
		case llm.ContentPartImageURL:
			if u := strings.TrimSpace(part.ImageURL); u != "" {
				images = append(images, llm.ContentPart{Type: llm.ContentPartImageURL, ImageURL: u, Detail: part.Detail})
			}
		}
	}
	return strings.Join(texts, "\n"), images
}

func isResearchReviewNoiseMessage(msg llm.Message, text string) bool {
	if msg.Priority == llm.MessagePriorityMemory || msg.Priority == llm.MessagePrioritySystem {
		// 显式电流上下文或运行刚送达回复提示不受 Priority 过滤限制
		if !hasResearchReviewCurrentMarker(text) {
			return true
		}
	}
	for _, prefix := range []string{
		systemNoteHeader,
		"[跨群历史",
		"<long_term_memory>",
		"【你的零花钱】",
		"【可提及成员候选",
		"【写最终回复前】",
		"【本轮工具执行状态",
		"【输出前检查】",
		"【本轮提醒】",
		"【当前发言者工具",
		"【当前发言者适用的工具规则】",
		"<image_descriptions>",
	} {
		if strings.HasPrefix(text, prefix) {
			return true
		}
	}
	return false
}

func hasResearchReviewCurrentMarker(text string) bool {
	for _, marker := range []string{
		"【当前需要回复的消息】",
		"<interjections>",
		"【你另一条回复刚发到了这里",
		"<sender_earlier_images>",
		"<recent_context_images>",
		"【引用消息",
		"【当前消息引用的历史图片",
		"【群成员头像匹配】",
	} {
		if strings.Contains(text, marker) {
			return true
		}
	}
	return false
}

func parseUnsupportedDetails(text string) string {
	text = strings.TrimSpace(text)
	if start, end := strings.Index(text, "{"), strings.LastIndex(text, "}"); start >= 0 && end > start {
		text = text[start : end+1]
	}
	var verdict struct {
		Unsupported []string `json:"unsupported"`
	}
	if json.Unmarshal([]byte(text), &verdict) != nil {
		return ""
	}
	var items []string
	for _, item := range verdict.Unsupported {
		item = strings.TrimSpace(item)
		if item == "" || isIgnoredUnsupportedItem(item) {
			continue
		}
		items = append(items, item)
		if len(items) == 8 {
			break
		}
	}
	return strings.Join(items, "、")
}

func isIgnoredUnsupportedItem(item string) bool {
	if researchReviewInternalIDPattern.MatchString(item) {
		return true
	}
	return strings.HasPrefix(item, "<diana-") && strings.HasSuffix(item, ">")
}

// unsupportedDetailsRepair 是细节复核查出没有出处时退回给模型的话：哪些细节缺原文、
// 结论不超出来源覆盖的范围，以及还能用来查的工具。不再提「用口语说明只是印象」：那是
// 让没有出处的细节换个说法照样发出去的退路。
func unsupportedDetailsRepair(unsupported string, tools []string) string {
	repair := "这条没有发出：正文里这些细节在本轮读到的工具内容里找不到原文：" + unsupported +
		"。来源只覆盖一部分（例如单个版本公告、名字相近的另一个项目）时，结论不超出它覆盖的范围；查到的部分照常回答。"
	if len(tools) > 0 {
		repair += "能查原文的工具：" + strings.Join(tools, "、") + "。"
	}
	return repair
}

// researchToolNames 是这一轮能用来查原文的工具，按退回话术里的顺序。
func (r *Runner) researchToolNames() []string {
	var names []string
	for _, name := range []string{WebSearchToolName, "browser_render", subtaskToolName} {
		if _, ok := r.registry.Get(name); ok {
			names = append(names, name)
		}
	}
	return names
}

// researchReviewEvidence 把本轮检索、读页与查询输出压成可读文本。
//
// 优先级与预算分配：
//  1. 提取核心内容（剥除 chat_history / memory 等结果开头上千字固定说明模板）并按内容去重；
//  2. 非 codemode 的直接来源（web_search / browser_render / subtask / chat_history 等）优先于
//     codemode 聚合 JSON；同优先组内从最新步骤倒序分配总预算，保证后半程刚读完的关键网页
//     不会被前面步骤或无关页面挤出；
//  3. 最终按原始时间顺序输出。
func researchReviewEvidence(steps []Step) string {
	type evidenceChunk struct {
		text     string
		runes    int
		codemode bool
	}
	var rawChunks []evidenceChunk
	seen := map[string]bool{}
	for _, step := range steps {
		if step.Skipped || step.Error != "" {
			continue
		}
		var text string
		switch step.Tool {
		case webSearchToolName:
			text = webSearchEvidenceText(step.Output)
		case browserRenderToolName:
			text = browserRenderEvidenceText(step.Output)
		case finalizeToolName:
			continue
		default:
			text = structuredItemsEvidenceText(step.Output)
		}
		text = strings.TrimSpace(text)
		if text == "" {
			continue
		}
		if r := []rune(text); len(r) > researchReviewStepBudget {
			text = string(r[:researchReviewStepBudget]) + "…"
		}
		dedupeKey := step.Tool + "\x00" + text
		if seen[dedupeKey] {
			continue
		}
		seen[dedupeKey] = true
		body := "## " + step.Tool + "\n" + text
		rawChunks = append(rawChunks, evidenceChunk{
			text:     body,
			runes:    len([]rune(body)),
			codemode: step.Tool == codeModeToolName,
		})
	}
	if len(rawChunks) == 0 {
		return ""
	}

	selected := make([]bool, len(rawChunks))
	used := 0
	pick := func(wantCodeMode bool) {
		for i := len(rawChunks) - 1; i >= 0 && used < researchReviewEvidenceBudget; i-- {
			if selected[i] || rawChunks[i].codemode != wantCodeMode {
				continue
			}
			remain := researchReviewEvidenceBudget - used
			if rawChunks[i].runes <= remain {
				selected[i] = true
				used += rawChunks[i].runes + 2
				continue
			}
			if remain >= 200 {
				r := []rune(rawChunks[i].text)
				rawChunks[i].text = string(r[:remain-1]) + "…"
				rawChunks[i].runes = remain
				selected[i] = true
				used = researchReviewEvidenceBudget
			}
			break
		}
	}
	pick(false)
	pick(true)

	var b strings.Builder
	for i, chunk := range rawChunks {
		if !selected[i] {
			continue
		}
		if b.Len() > 0 {
			b.WriteString("\n\n")
		}
		b.WriteString(chunk.text)
	}
	return strings.TrimSpace(b.String())
}

// structuredItemsEvidenceText 从带 items/results 的工具 JSON 里剥掉重复的 guidance、
// message 等固定引导模板，只保留真实命中条目的关键文本，避免条目被引导词挤出步长上限。
func structuredItemsEvidenceText(output string) string {
	trimmed := strings.TrimSpace(output)
	if !strings.HasPrefix(trimmed, "{") {
		return output
	}
	var payload map[string]any
	if json.Unmarshal([]byte(trimmed), &payload) != nil {
		return output
	}
	items, _ := payload["items"].([]any)
	if len(items) == 0 {
		return output
	}
	var b strings.Builder
	if q, _ := payload["query"].(string); strings.TrimSpace(q) != "" {
		b.WriteString("query: " + strings.TrimSpace(q) + "\n")
	}
	if w, _ := payload["page_window"].(string); strings.TrimSpace(w) != "" {
		b.WriteString("window: " + strings.TrimSpace(w) + "\n")
	}
	for _, raw := range items {
		m, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		var parts []string
		if ts, _ := m["local_time"].(string); ts != "" {
			parts = append(parts, ts)
		}
		if who, _ := m["sender"].(string); who != "" {
			parts = append(parts, who)
		} else if sub, _ := m["subject"].(string); sub != "" {
			parts = append(parts, sub)
		}
		if qWho, _ := m["quoted_sender"].(string); qWho != "" {
			qTxt, _ := m["quoted_text"].(string)
			parts = append(parts, fmt.Sprintf("[引用 %s: %s]", qWho, strings.TrimSpace(qTxt)))
		}
		if txt, _ := m["text"].(string); strings.TrimSpace(txt) != "" {
			parts = append(parts, strings.TrimSpace(txt))
		}
		if descs, ok := m["image_descriptions"].([]any); ok && len(descs) > 0 {
			for _, d := range descs {
				if ds, _ := d.(string); strings.TrimSpace(ds) != "" {
					parts = append(parts, "[图片] "+strings.TrimSpace(ds))
				}
			}
		}
		if len(parts) > 0 {
			b.WriteString("- " + strings.Join(parts, " ") + "\n")
		}
	}
	if b.Len() == 0 {
		return output
	}
	return strings.TrimSpace(b.String())
}

func webSearchEvidenceText(output string) string {
	var result webSearchResult
	if json.Unmarshal([]byte(output), &result) != nil {
		return output
	}
	var b strings.Builder
	if content := strings.TrimSpace(result.Content); content != "" {
		b.WriteString(content + "\n")
	}
	for _, hit := range result.Results {
		b.WriteString("- " + hit.Title + " " + hit.URL + "\n  " + strings.TrimSpace(hit.Snippet) + "\n")
	}
	return b.String()
}

func browserRenderEvidenceText(output string) string {
	pages := browserRenderPages(output)
	if len(pages) == 0 {
		return output
	}
	var b strings.Builder
	for _, page := range pages {
		b.WriteString(page.Title + " " + page.URL + "\n")
		for _, match := range page.FindMatches {
			b.WriteString(match + "\n")
		}
		b.WriteString(page.Text + "\n")
	}
	return b.String()
}
