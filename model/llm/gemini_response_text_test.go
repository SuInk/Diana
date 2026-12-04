// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package llm

import (
	"bytes"
	"log"
	"strings"
	"testing"

	"google.golang.org/genai"
)

func TestGeminiResponseTextSkipsThoughtAndFunctionCallWithoutWarning(t *testing.T) {
	var buf bytes.Buffer
	origOut := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(origOut) })

	resp := &genai.GenerateContentResponse{
		Candidates: []*genai.Candidate{
			{
				Content: &genai.Content{
					Parts: []*genai.Part{
						{Text: "internal reasoning", Thought: true},
						{Text: "hello "},
						{FunctionCall: &genai.FunctionCall{Name: "search", Args: map[string]any{"q": "diana"}}},
						{Text: "world"},
					},
				},
			},
		},
	}

	got := geminiResponseText(resp)
	if got != "hello world" {
		t.Fatalf("geminiResponseText() = %q, want %q", got, "hello world")
	}
	if strings.Contains(buf.String(), "non-text parts") {
		t.Fatalf("unexpected genai warning logged: %q", buf.String())
	}
}
