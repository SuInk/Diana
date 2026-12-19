// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"crypto/sha256"
	"encoding/hex"
	"strconv"

	"github.com/SuInk/diana/model/llm"
)

// 图片的预算决定也要在同一轮里照搬。
//
// 换描述、降细节、丢图这三步以前每一步都从原图重新算：Agent 某一步超了，较早的
// 截图被换成文字描述；下一步装得下了，同一张图又按原图发出去；再下一步又超，再换。
// 线上 12/18 一个 /goal 第一轮里，还没撞文字预算，第 3 条历史就因此在两种写法之间
// 来回跳，从那里往后的前缀缓存每步都断。现在一张图在这一轮里被换掉过，之后每一步
// 都用同一份替换，和摘要、截短、丢历史一样。

// budgetImageKey 认出同一条消息里的同一张图。图片地址可能是很长的 data URL，
// 只存它的哈希；带上在本条消息里是第几张，同一张图出现在两处也各算各的。
func budgetImageKey(message llm.Message, number int, source string) string {
	sum := sha256.New()
	sum.Write([]byte(source))
	sum.Write([]byte{0})
	sum.Write([]byte(message.Role))
	sum.Write([]byte{0})
	sum.Write([]byte(message.Content))
	return hex.EncodeToString(sum.Sum(nil)[:12]) + "#" + strconv.Itoa(number)
}

// imageKeysByIndex 列出请求里每张图的位置和键。
func imageKeysByIndex(req llm.GenerateRequest) map[[2]int]string {
	keys := map[[2]int]string{}
	for mi, message := range req.Messages {
		number := 0
		for pi, part := range message.Parts {
			if part.Type == llm.ContentPartImageURL && part.ImageURL != "" {
				number++
				keys[[2]int{mi, pi}] = budgetImageKey(message, number, part.ImageURL)
			}
		}
	}
	return keys
}

// recordBudgetImageChanges 比较一步处理前后的请求，记下被改过的图。只用于不增删
// 消息、不挪动部件的步骤（换描述、降细节、丢图）。
func recordBudgetImageChanges(before, after llm.GenerateRequest, run *inputBudgetRun) {
	if run == nil || len(before.Messages) != len(after.Messages) {
		return
	}
	for at, key := range imageKeysByIndex(before) {
		parts := after.Messages[at[0]].Parts
		if at[1] >= len(parts) {
			continue
		}
		original := before.Messages[at[0]].Parts[at[1]]
		changed := parts[at[1]]
		if changed == original {
			continue
		}
		run.markImageReplaced(key, changed)
	}
}

// reapplyBudgetImages 把这一轮之前换过的图照原样再换一遍。
func reapplyBudgetImages(req llm.GenerateRequest, run *inputBudgetRun) llm.GenerateRequest {
	if run == nil || !run.anyImageReplaced() {
		return req
	}
	copied := map[int]bool{}
	for at, key := range imageKeysByIndex(req) {
		replacement, ok := run.imageReplacement(key)
		if !ok {
			continue
		}
		if len(copied) == 0 {
			req.Messages = append([]llm.Message(nil), req.Messages...)
		}
		if !copied[at[0]] {
			req.Messages[at[0]].Parts = append([]llm.ContentPart(nil), req.Messages[at[0]].Parts...)
			copied[at[0]] = true
		}
		req.Messages[at[0]].Parts[at[1]] = replacement
	}
	return req
}

func (r *inputBudgetRun) markImageReplaced(key string, part llm.ContentPart) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.images[key]; ok {
		return
	}
	r.images[key] = part
}

func (r *inputBudgetRun) imageReplacement(key string) (llm.ContentPart, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	part, ok := r.images[key]
	return part, ok
}

func (r *inputBudgetRun) anyImageReplaced() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.images) > 0
}

// reapplyBudgetDecisions 照搬这一轮里换过的摘要和图。摘要的键是消息文字，换图会
// 改文字（描述替掉原图），所以换完图再照搬一次摘要：换图之后才算出来的摘要也能
// 认出来。
func reapplyBudgetDecisions(req llm.GenerateRequest, run *inputBudgetRun) llm.GenerateRequest {
	req = reapplyBudgetSummaries(req, run)
	if run == nil || !run.anyImageReplaced() {
		return req
	}
	req = reapplyBudgetImages(req, run)
	return reapplyBudgetSummaries(req, run)
}
