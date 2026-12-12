// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

import test from "node:test";
import assert from "node:assert/strict";
import { llmProviderKinds, defaultPresetForProvider, detectLLMService, normalizeOpenAIProvider, apiStyleForProvider } from "./llm-presets.ts";

test("OpenAI Responses and OpenAI Completions are distinct top-level provider kinds", () => {
  const responsesKind = llmProviderKinds.find(kind => kind.id === "openai_responses");
  const chatKind = llmProviderKinds.find(kind => kind.id === "openai_chat");
  assert.ok(responsesKind);
  assert.ok(chatKind);
  assert.equal(responsesKind.supportsOpenAIOptions, true);
  assert.equal(chatKind.supportsOpenAIOptions, true);
  assert.equal(responsesKind.supportsAPIStyle, false);
  assert.equal(chatKind.supportsAPIStyle, false);
  assert.equal(apiStyleForProvider("openai_responses"), "responses");
  assert.equal(apiStyleForProvider("openai_chat"), "chat_completions");
  assert.equal(normalizeOpenAIProvider("openai_compatible", "chat_completions"), "openai_chat");
  assert.equal(normalizeOpenAIProvider("openai_compatible", "responses"), "openai_responses");
  assert.equal(normalizeOpenAIProvider("openai_compatible"), "openai_responses");
  assert.equal(detectLLMService("https://api.openai.com/v1", "openai_responses"), "openai");
  assert.equal(detectLLMService("https://api.openai.com/v1", "openai_chat"), "openai-chat");
  assert.equal(detectLLMService("https://relay.example/v1", "openai_responses"), "openai-responses-custom");
  assert.equal(detectLLMService("https://relay.example/v1", "openai_chat"), "openai-chat-custom");
});

test("Decisions has a dedicated protocol and preserves its preset on reload", () => {
  const preset = defaultPresetForProvider("openai_decisions");
  assert.equal(preset.model, "gpt-6-luna");
  assert.equal(preset.apiStyle, "");
  assert.equal(detectLLMService(preset.baseURL, preset.provider), preset.id);
  assert.equal(detectLLMService("https://gateway.example/v1", preset.provider), "openai-decisions-custom");
  assert.equal(llmProviderKinds.find(kind => kind.id === preset.provider).supportsAPIStyle, false);
  assert.equal(detectLLMService(preset.baseURL, "openai_compatible"), "openai");
});

test("Gemini Decisions has a dedicated protocol and preserves its preset on reload", () => {
  const preset = defaultPresetForProvider("gemini_decisions");
  assert.equal(preset.model, "gemini-decision-1");
  assert.equal(preset.apiStyle, "");
  assert.equal(detectLLMService(preset.baseURL, preset.provider), preset.id);
  assert.equal(detectLLMService("https://gateway.example/v1beta", preset.provider), "gemini-decisions-custom");
  assert.equal(llmProviderKinds.find(kind => kind.id === preset.provider).supportsAPIStyle, false);
});
