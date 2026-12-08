import assert from "node:assert/strict";
import { test } from "node:test";
import { applyModelMetadataDraft, createCatalogModelDraft, createModelMetadataDraft, effectiveModelInfo, mergeModelMetadata, imageModelSupportsAnimation, modelCapabilitySummary, syncModelMetadata } from "./model-metadata.ts";

test("editing a synced model overrides capabilities without changing the directory or the original", () => {
  const models = [{ id: "upstream", context_window_tokens: 1000000, input_modalities: ["text", "image"], output_modalities: ["text"] }];
  const original = JSON.stringify(models);
  const draft = createModelMetadataDraft(models[0]);
  assert.equal(draft.smart, true);
  draft.smart = false;
  draft.input = ["text"];
  draft.context = "32000";
  const result = applyModelMetadataDraft(draft, models, "upstream");
  assert.equal(JSON.stringify(models), original);
  assert.equal(result[0].custom, undefined);
  assert.equal(result[0].context_window_tokens, 1000000);
  assert.equal(result[0].context_window_override, 32000);
  assert.deepEqual(effectiveModelInfo(result[0]).input_modalities, ["text"]);
});

test("sync updates directory information but retains edited existing models and custom IDs", () => {
  const overrides = { input_modalities: ["text"], output_modalities: ["text"] };
  const stored = [
    { id: "upstream", capabilities_override: overrides, context_window_override: 8192 },
    { id: "old-cache" },
    { id: "my-alias", custom: true },
    { id: "edited-removed", context_window_override: 24000 }
  ];
  const synced = [{ id: "upstream", input_modalities: ["text", "image"], output_modalities: ["text"], context_window_tokens: 200000 }, { id: "new" }];
  const result = syncModelMetadata(synced, stored);
  assert.deepEqual(result.map(model => model.id), ["upstream", "new", "my-alias", "edited-removed"]);
  assert.equal(result[0].context_window_tokens, 200000);
  assert.equal(result[0].context_window_override, 8192);
  assert.deepEqual(effectiveModelInfo(result[0]).input_modalities, ["text"]);
  assert.deepEqual(effectiveModelInfo(mergeModelMetadata(synced[0], stored[0])).input_modalities, ["text"]);
});

test("clearing an existing model's overrides restores its synced capabilities", () => {
  const models = [{ id: "upstream", input_modalities: ["text", "image"], output_modalities: ["text"], context_window_override: 32000, capabilities_override: { input_modalities: ["text"], output_modalities: ["image"] } }];
  const draft = createModelMetadataDraft(models[0]);
  assert.equal(draft.smart, false);
  draft.smart = true;
  const result = applyModelMetadataDraft(draft, models, "upstream");
  assert.equal(result[0].context_window_override, undefined);
  assert.equal(result[0].capabilities_override, undefined);
  assert.deepEqual(effectiveModelInfo(result[0]).input_modalities, ["text", "image"]);
  assert.deepEqual(effectiveModelInfo(result[0]).output_modalities, ["text"]);
});

test("custom metadata accepts explicit capabilities and rejects invalid or duplicate IDs and budgets", () => {
  const draft = createModelMetadataDraft();
  draft.id = "custom-vl";
  draft.context = "64000";
  draft.input.push("image");
  const result = applyModelMetadataDraft(draft, []);
  assert.equal(result[0].custom, true);
  assert.deepEqual(result[0].capabilities_override, { input_modalities: ["text", "image"], output_modalities: ["text"] });
  for (const context of ["-1", "0", "1.5", "1e5", "NaN", "9007199254740992"]) {
    assert.throws(() => applyModelMetadataDraft({ ...draft, context }, []), /正整数/);
  }
  assert.throws(() => applyModelMetadataDraft(draft, result), /已在列表/);
  assert.throws(() => applyModelMetadataDraft({ ...draft, id: "invalid id" }, []), /完整模型/);
  assert.throws(() => applyModelMetadataDraft({ ...draft, output: [] }, []), /输出类型/);
});

test("disabled models remain disabled through sync and metadata edits", () => {
 const stored = [{id:"off",disabled:true},{id:"missing-off",disabled:true},{id:"on"}];
 const synced = syncModelMetadata([{id:"off",name:"renamed"},{id:"on"}], stored);
 assert.equal(synced.find(m=>m.id==="off").disabled,true);
 assert.equal(synced.find(m=>m.id==="missing-off").disabled,true);
 assert.equal(mergeModelMetadata({id:"off"},stored[0]).disabled,true);
 const edited = applyModelMetadataDraft(createModelMetadataDraft(stored[0]),stored,"off");
 assert.equal(edited[0].disabled,true);
});

test("animation output shows up in the capability summary", () => {
  const model = { id: "gpt-image-2.6-sunburst", capabilities_override: { input_modalities: ["text", "image"], output_modalities: ["image", "animation"] } };
  assert.equal(modelCapabilitySummary(model), "图片生成 / 编辑 · 动图");
});

test("animation support follows the backend rules", () => {
  assert.equal(imageModelSupportsAnimation("gpt-image-2.6-sunburst"), true);
  assert.equal(imageModelSupportsAnimation("openai/gpt-image-2.6-flare"), true);
  assert.equal(imageModelSupportsAnimation("gpt-image-2.5-sunburst"), false);
  assert.equal(imageModelSupportsAnimation("relay-gif", { id: "relay-gif", capabilities_override: { input_modalities: ["text"], output_modalities: ["image", "animation"] } }), true);
  assert.equal(imageModelSupportsAnimation("gpt-image-2.6-sunburst", { id: "gpt-image-2.6-sunburst", capabilities_override: { input_modalities: ["text"], output_modalities: ["image"] } }), false);
});

test("known animation models keep GIF when capabilities are edited by hand", () => {
  const model = { id: "gpt-image-2.6-sunburst", input_modalities: ["text", "image"], output_modalities: ["image"] };
  assert.equal(modelCapabilitySummary(model), "图片生成 / 编辑 · 动图");
  assert.deepEqual(createModelMetadataDraft(model).output, ["image", "animation"]);
  assert.deepEqual(createModelMetadataDraft({ id: "gpt-image-2.5-sunburst", output_modalities: ["image"] }).output, ["image"]);
  // 手动关掉过的不再自动勾回去。
  const off = { id: "gpt-image-2.6-sunburst", capabilities_override: { input_modalities: ["text"], output_modalities: ["image"] } };
  assert.deepEqual(createModelMetadataDraft(off).output, ["image"]);
  assert.equal(modelCapabilitySummary(off), "图片生成");
});

test("per-model token limits and thinking settings round-trip and survive sync", () => {
  const models = [{ id: "qwen3", reasoning_efforts: ["low", "medium", "high"] }];
  const draft = createModelMetadataDraft(models[0]);
  draft.smart = false;
  draft.context = "131072";
  draft.maxInput = "98304";
  draft.maxOutput = "32768";
  draft.efforts = ["high", "none"];
  draft.reasoningMode = "enable_thinking";
  draft.reasoningParams = { high: '{"thinking_budget": 8192}', low: '{"ignored": true}', none: "  " };
  const [edited] = applyModelMetadataDraft(draft, models, "qwen3");
  assert.equal(edited.max_input_tokens_override, 98304);
  assert.equal(edited.max_output_tokens_override, 32768);
  assert.deepEqual(edited.reasoning_efforts_override, ["none", "high"]);
  assert.deepEqual(edited.reasoning_efforts, ["none", "high"]);
  assert.equal(edited.reasoning_mode, "enable_thinking");
  // 没勾选的档位、空白内容都不保存。
  assert.deepEqual(edited.reasoning_params, { high: { thinking_budget: 8192 } });

  const reopened = createModelMetadataDraft(edited);
  assert.equal(reopened.maxOutput, "32768");
  assert.deepEqual(JSON.parse(reopened.reasoningParams.high), { thinking_budget: 8192 });

  const [synced] = syncModelMetadata([{ id: "qwen3", reasoning_efforts: ["low"] }], [edited]);
  assert.equal(synced.reasoning_mode, "enable_thinking");
  assert.equal(synced.max_output_tokens_override, 32768);
  assert.deepEqual(synced.reasoning_params, { high: { thinking_budget: 8192 } });
  // 只改了思考设置、ID 已下架的模型同步后仍保留。
  const kept = syncModelMetadata([], [{ id: "gone", reasoning_mode: "thinking_type" }]);
  assert.deepEqual(kept.map(model => model.id), ["gone"]);

  // 清空手动档位后，用途页不再沿用旧的手动档位。
  const cleared = createModelMetadataDraft(edited);
  cleared.efforts = [];
  assert.equal(applyModelMetadataDraft(cleared, [edited], "qwen3")[0].reasoning_efforts, undefined);
  assert.deepEqual(applyModelMetadataDraft(cleared, [{ ...edited, catalog_reasoning_efforts: ["low"] }], "qwen3")[0].reasoning_efforts, ["low"]);
});

test("per-model limits and custom JSON are validated", () => {
  const models = [{ id: "m" }];
  const cases = [
    [{ maxOutput: "abc" }, /最大输出/],
    [{ context: "8000", maxOutput: "8000" }, /小于上下文窗口/],
    [{ context: "8000", maxInput: "9000" }, /不能超过上下文窗口/],
    [{ reasoningParams: { high: "{oops" } }, /格式不对/],
    [{ reasoningParams: { high: "[1, 2]" } }, /必须是对象/]
  ];
  for (const [patch, message] of cases) {
    const draft = { ...createModelMetadataDraft(models[0]), smart: false, ...patch };
    assert.throws(() => applyModelMetadataDraft(draft, models, "m"), message);
  }
});

test("smart config clears every manual setting and shows catalog values", () => {
  const models = [{ id: "m", context_window_tokens: 200000, input_modalities: ["text"], output_modalities: ["text"], reasoning_efforts: ["low", "high"], context_window_override: 64000, max_output_tokens_override: 8000, reasoning_efforts_override: ["high"], reasoning_mode: "enable_thinking", reasoning_params: { high: { a: 1 } }, capabilities_override: { input_modalities: ["text", "image"], output_modalities: ["text"] } }];
  const catalog = createCatalogModelDraft(models[0]);
  assert.equal(catalog.smart, true);
  assert.equal(catalog.context, "");
  assert.deepEqual(catalog.efforts, []);
  assert.deepEqual(catalog.input, ["text"]);
  // 智能配置下即使草稿里还留着手填值，保存时也全部清掉。
  const [saved] = applyModelMetadataDraft({ ...createModelMetadataDraft(models[0]), smart: true }, models, "m");
  for (const key of ["context_window_override", "max_output_tokens_override", "reasoning_efforts_override", "reasoning_mode", "reasoning_params", "capabilities_override"]) assert.equal(saved[key], undefined, key);
});

test("manual mode only writes a capability override when the types change", () => {
  const models = [{ id: "m", input_modalities: ["text", "image"], output_modalities: ["text"] }];
  const draft = { ...createModelMetadataDraft(models[0]), smart: false, maxOutput: "4096" };
  const [unchanged] = applyModelMetadataDraft(draft, models, "m");
  assert.equal(unchanged.capabilities_override, undefined);
  assert.equal(unchanged.max_output_tokens_override, 4096);
  // 语音转文字这类只收音频的模型可以不勾文字。
  const [audioOnly] = applyModelMetadataDraft({ ...draft, input: ["audio"] }, models, "m");
  assert.deepEqual(audioOnly.capabilities_override, { input_modalities: ["audio"], output_modalities: ["text"] });
  // 原来就有的覆盖在手动模式下保留。
  const [kept] = applyModelMetadataDraft({ ...createModelMetadataDraft(audioOnly), maxOutput: "" }, [audioOnly], "m");
  assert.deepEqual(kept.capabilities_override, { input_modalities: ["audio"], output_modalities: ["text"] });
});
