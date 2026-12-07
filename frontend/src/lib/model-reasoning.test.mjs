import assert from "node:assert/strict";
import { test } from "node:test";
import { previewReasoningFields, reasoningModeOptions, sortReasoningLevels } from "./model-reasoning.ts";

test("mode options follow the provider protocol", () => {
  assert.ok(reasoningModeOptions("openai_chat").some(option => option.value === "enable_thinking"));
  assert.equal(reasoningModeOptions("openai_responses").find(option => option.value === "reasoning_effort").label, "reasoning.effort");
  assert.ok(reasoningModeOptions("anthropic").some(option => option.value === "anthropic_budget"));
  assert.deepEqual(reasoningModeOptions("gemini").map(option => option.value), ["", "custom_only"]);
  assert.deepEqual(reasoningModeOptions("typesafe"), []);
});

test("preview mirrors the backend: built-in fields, deep merge, null deletes", () => {
  assert.equal(previewReasoningFields("openai_chat", "", "high"), undefined);
  assert.deepEqual(previewReasoningFields("openai_chat", "thinking_type", "none"), { thinking: { type: "disabled" } });
  assert.deepEqual(previewReasoningFields("openai_responses", "reasoning_effort", "high", { reasoning: { summary: "auto" } }), { reasoning: { effort: "high", summary: "auto" } });
  assert.deepEqual(previewReasoningFields("openai_chat", "enable_thinking", "low", { thinking_budget: 1024, enable_thinking: null }), { thinking_budget: 1024 });
  assert.deepEqual(previewReasoningFields("anthropic", "anthropic_budget", "medium"), { thinking: { type: "enabled", budget_tokens: 8192 } });
  assert.deepEqual(previewReasoningFields("anthropic", "anthropic_effort", "none"), { output_config: { effort: "low" } });
  assert.deepEqual(sortReasoningLevels(["max", "none", "bogus", "low"]), ["none", "low", "max"]);
});
