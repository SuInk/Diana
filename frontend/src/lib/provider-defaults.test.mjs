// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";
import vm from "node:vm";
import ts from "typescript";
import { parse } from "@vue/compiler-sfc";
import { computed, nextTick, ref, watch } from "vue";
import * as presets from "./llm-presets.ts";
import * as media from "./speech-params.ts";

// 用 Vue 的实际响应式更新顺序跑两个编辑器的表单逻辑，不挂载页面或调用网络。
function editor(view, names, extra = {}) {
  const script = parse(readFileSync(new URL("../views/" + view + ".vue", import.meta.url), "utf8")).descriptor.scriptSetup.content;
  const ast = ts.createSourceFile("view.ts", script, ts.ScriptTarget.Latest, true, ts.ScriptKind.TS);
  const statements = ast.statements.filter(node => {
    if (ts.isVariableStatement(node)) return names.includes(node.declarationList.declarations[0].name.getText(ast));
    if (ts.isFunctionDeclaration(node)) return names.includes(node.name.text);
    return ts.isExpressionStatement(node) && /fillDefaultUserAgent|applyServicePreset\("deepseek"\)/.test(node.getText(ast));
  });
  const code = statements.map(node => node.getText(ast)).join("\n");
  const context = vm.createContext({ computed, nextTick, ref, watch, ...presets, ...media, ...extra });
  vm.runInContext(ts.transpileModule(code, { compilerOptions: { target: ts.ScriptTarget.ES2022 } }).outputText, context);
  return vm.runInContext("({" + names.join(",") + "})", context);
}

const common = ["selectedService", "selectedPreset", "modelOptions", "invalidField", "applyServicePreset", "restoreBaseURL"];

test("setup keeps the initial preset on a fresh installation and reopens saved providers", () => {
  const wizard = editor("SetupWizard", [...common, "openAIAuth", "llmConfigured", "manualModelDraft", "llmForm", "loadProviderForm", "savedLLM", "providerUserAgent"]);
  wizard.loadProviderForm({ provider: "", model: "" });
  assert.equal(wizard.llmForm.value.provider, "openai_responses");
  assert.equal(wizard.llmForm.value.base_url, "https://api.deepseek.com");
  wizard.savedLLM.value = { provider: "openai_chat", user_agent: "example/1", base_url: "https://relay.example", model: "demo" };
  wizard.loadProviderForm(wizard.savedLLM.value);
  assert.equal(wizard.llmForm.value.base_url, "https://relay.example");
  assert.equal(wizard.providerUserAgent.value, "example/1");
  wizard.applyServicePreset("gemini-native");
  assert.equal(wizard.providerUserAgent.value, undefined);
});

test("media endpoints follow the service without overwriting custom URLs or late User-Agent edits", async () => {
  const view = editor("LLMView", [...common, "form", "emptyForm", "editorOpen", "startCreate", "editorMode",
    "editingID", "editingConfigured", "editingKeyPreview", "editingProfile", "modelMetadataEditing",
    "speechGroup", "voiceGroups", "videoGroup", "voiceOnly", "videoOnly", "mediaOnly", "videoService",
    "voiceService", "currentVoiceService", "defaultBaseURL", "baseURLInput", "applyVoiceService", "applyVideoService",
    "profileSet", "currentProviderKind", "supportsOpenAIOptions", "defaultUserAgent", "fillDefaultUserAgent"
  ], { resetHeaderRows() {} });
  view.startCreate("voice");
  await nextTick();
  assert.equal(view.baseURLInput.value, "https://api.openai.com/v1");
  view.profileSet.value = { default_user_agent: "diana (linux; amd64)" };
  await nextTick();
  assert.equal(view.form.value.user_agent, "diana (linux; amd64)");
  view.form.value.user_agent = "example/1";
  view.profileSet.value = { default_user_agent: "diana (linux; arm64)" };
  await nextTick();
  assert.equal(view.form.value.user_agent, "example/1");
  view.form.value.user_agent = " ";
  view.fillDefaultUserAgent();
  assert.equal(view.form.value.user_agent, "diana (linux; arm64)");
  view.applyVoiceService("minimax");
  assert.equal(view.baseURLInput.value, "https://api.minimax.io/v1");
  view.baseURLInput.value = "https://relay.example";
  view.applyVoiceService("gpt_sovits");
  assert.equal(view.baseURLInput.value, "https://relay.example");
  view.baseURLInput.value = "";
  view.restoreBaseURL();
  assert.equal(view.baseURLInput.value, "http://127.0.0.1:9880");
  assert.equal(view.form.value.base_url, undefined);
  view.startCreate("video");
  view.applyVideoService("kling");
  assert.equal(view.baseURLInput.value, "https://api-beijing.klingai.com");
  view.applyVideoService("custom");
  assert.equal(view.baseURLInput.value, "");
  view.startCreate("model");
  view.applyServicePreset("typesafe-systemone");
  assert.equal(view.modelOptions.value[0].id, "jev-latest");
});

test("setup offers ChatGPT OAuth only for official Responses and carries the selected model into chat", () => {
  const adminPlanModel = ref("");
  let page;
  const wizard = editor("SetupWizard", [...common, "openAIAuth", "llmConfigured", "manualModelDraft",
    "llmForm", "officialResponses", "usePlan", "startPlanChat"], {adminPlanModel, navigate: value => { page = value; }});
  assert.equal(wizard.usePlan.value, false);
  wizard.applyServicePreset("openai");
  assert.equal(wizard.usePlan.value, true);
  wizard.startPlanChat("example");
  assert.equal(page, "admin-chat");
  assert.equal(adminPlanModel.value, "example");
  wizard.openAIAuth.value = "key";
  assert.equal(wizard.usePlan.value, false);
  wizard.applyServicePreset("openai-responses-custom");
  assert.equal(wizard.officialResponses.value, false);
  wizard.llmForm.value.api_key = "draft";
  wizard.applyServicePreset("openai");
  assert.equal(wizard.usePlan.value, false);
  assert.equal(wizard.llmForm.value.api_key, "draft");
});
