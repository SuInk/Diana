// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package agent

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

type scriptTestTool struct {
	name     string
	parallel bool
	fn       func(ctx context.Context, input map[string]any) (string, error)
}

func (s scriptTestTool) Name() string           { return s.name }
func (s scriptTestTool) Description() string    { return "script test tool" }
func (s scriptTestTool) CodeModeParallel() bool { return s.parallel }
func (s scriptTestTool) Run(ctx context.Context, input map[string]any) (string, error) {
	return s.fn(ctx, input)
}

func TestRunCodeModeScriptZeroLLMAndToolCalls(t *testing.T) {
	registry := NewToolRegistry(
		scriptTestTool{
			name:     "fetch_item",
			parallel: true,
			fn: func(_ context.Context, input map[string]any) (string, error) {
				raw, _ := json.Marshal(map[string]any{"id": input["id"], "ok": true})
				return string(raw), nil
			},
		},
	)

	res, err := RunCodeModeScript(context.Background(), Config{
		MidTurnSend: func(context.Context, MidTurnSendInput) (string, error) {
			t.Fatal("RunCodeModeScript must never enable MidTurnSend")
			return "", nil
		},
	}, registry, CodeModeScriptRequest{
		Code:     `const [a, b] = await Promise.all([tools.fetch_item({id: 1}), tools.fetch_item({id: 2})]); return {ids: [a.id, b.id]};`,
		MaxCalls: 8,
		Timeout:  10 * time.Second,
		TraceID:  "test-job",
	})
	if err != nil {
		t.Fatalf("RunCodeModeScript failed: %v", err)
	}
	if len(res.Steps) != 2 {
		t.Fatalf("steps = %d, want 2", len(res.Steps))
	}
	if !strings.Contains(res.Output, `"ids":[1,2]`) {
		t.Fatalf("output = %s", res.Output)
	}
}

func TestRunCodeModeScriptBlocksSendAndReportsRanToolsOnError(t *testing.T) {
	registry := NewToolRegistry(
		scriptTestTool{
			name: "step_one",
			fn: func(_ context.Context, _ map[string]any) (string, error) {
				return `{"done":true}`, nil
			},
		},
		scriptTestTool{
			name: "step_fail",
			fn: func(_ context.Context, _ map[string]any) (string, error) {
				return "", errors.New("boom")
			},
		},
	)

	// 即使调用方传了 MidTurnSend，RunCodeModeScript 也必须禁用 tools.send。
	_, err := RunCodeModeScript(context.Background(), Config{
		MidTurnSend: func(context.Context, MidTurnSendInput) (string, error) { return "sent", nil },
	}, registry, CodeModeScriptRequest{
		Code: `await tools.send({text: "hi"});`,
	})
	if err == nil {
		t.Fatal("expected tools.send inside RunCodeModeScript to fail")
	}

	res, err := RunCodeModeScript(context.Background(), Config{}, registry, CodeModeScriptRequest{
		Code: `await tools.step_one({}); await tools.step_fail({}); return "never";`,
	})
	if err == nil {
		t.Fatal("expected error from step_fail")
	}
	if !strings.Contains(err.Error(), "step_one") || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("expected ran-tools summary in error, got: %v", err)
	}
	if len(res.Steps) != 2 {
		t.Fatalf("steps = %d, want 2", len(res.Steps))
	}
}
