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

test("empty URLs follow the backend provider, independently of the new profile preset", () => {
  assert.equal(defaultPresetForProvider("openai_responses").id, "deepseek");
  assert.equal(detectLLMService(undefined, "openai_compatible", "responses"), "openai");
  assert.equal(detectLLMService("", "openai_chat"), "openai-chat");
  for (const [provider, service, url] of [
    ["gemini", "gemini-native", "https://generativelanguage.googleapis.com"],
    ["anthropic", "anthropic-native", "https://api.anthropic.com"],
    ["typesafe", "typesafe-systemone", "https://api.typesafe.ai"]
  ]) {
    assert.equal(detectLLMService(" ", provider), service);
    assert.equal(detectLLMService(url + "/", provider), service);
    assert.equal(detectLLMService("https://relay.example", provider), service + "-custom");
  }
});
