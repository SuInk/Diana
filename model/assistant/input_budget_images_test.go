// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"testing"

	"github.com/SuInk/diana/model/llm"
)

func TestReplacedBudgetImageStaysForLaterSteps(t *testing.T) {
	screenshot := llm.ContentPart{Type: llm.ContentPartImageURL, ImageURL: "https://example.test/shot.png"}
	step := func(extra string) llm.GenerateRequest {
		return llm.GenerateRequest{Messages: []llm.Message{
			{Role: llm.RoleSystem, Content: "system rules"},
			{Role: llm.RoleTool, Content: "browser_render", Parts: []llm.ContentPart{{Type: llm.ContentPartText, Text: "page"}, screenshot}},
			{Role: llm.RoleUser, Content: "current question" + extra},
		}}
	}
	run := newInputBudgetRun()
	before := step("")
	after := step("")
	after.Messages = append([]llm.Message(nil), after.Messages...)
	after.Messages[1].Parts = []llm.ContentPart{after.Messages[1].Parts[0], {Type: llm.ContentPartText, Text: "【图片1的文字描述】a chart"}}
	recordBudgetImageChanges(before, after, run)
	if run.empty() {
		t.Fatal("a replaced image must keep later steps on the budget path")
	}

	// 下一步装得下，原图却不能回来：前缀要和上一步一模一样。
	next := reapplyBudgetDecisions(step(" more"), run)
	if got := next.Messages[1].Parts[1]; got.Type != llm.ContentPartText || got.Text != "【图片1的文字描述】a chart" {
		t.Fatalf("image flipped back: %+v", got)
	}
	if next.Messages[2].Content != "current question more" {
		t.Fatal("current input changed")
	}
	// 原请求不能被就地改掉，别的图、别的轮不受影响。
	if fresh := step(""); fresh.Messages[1].Parts[1] != screenshot {
		t.Fatal("caller's request was mutated")
	}
	if got := reapplyBudgetDecisions(step(""), newInputBudgetRun()); got.Messages[1].Parts[1] != screenshot {
		t.Fatal("unrelated run rewrote the image")
	}
}

func TestUnchangedBudgetImagesAreNotRecorded(t *testing.T) {
	req := llm.GenerateRequest{Messages: []llm.Message{{Role: llm.RoleUser, Parts: []llm.ContentPart{{Type: llm.ContentPartImageURL, ImageURL: "https://example.test/a.png"}}}}}
	run := newInputBudgetRun()
	recordBudgetImageChanges(req, req, run)
	if !run.empty() {
		t.Fatal("recorded an image that was not changed")
	}
}
