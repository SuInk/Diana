import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import { NodeTypes } from "@vue/compiler-dom";
import { parse } from "@vue/compiler-sfc";

test("slang learning defaults on alongside memory settings without overriding explicit off", () => {
  const source = readFileSync(new URL("../views/AssistantView.vue", import.meta.url), "utf8");
  const fallback = source.match(/slang_learning_enabled:\s*(config\.slang_learning_enabled\s*\?\?\s*true)/);
  assert.ok(fallback, "slang learning must default on with a nullish fallback");
  const resolve = new Function("config", `return ${fallback[1]}`);
  assert.equal(resolve({}), true);
  assert.equal(resolve({ slang_learning_enabled: false }), false);
  assert.equal(resolve({ slang_learning_enabled: true }), true);
  const memorySection = source.match(/<section[^>]*>(?:(?!<\/section>)[\s\S])*<h2>记忆<\/h2>[\s\S]*?<\/section>/)?.[0];
  assert.ok(memorySection?.includes('v-model="form.slang_learning_enabled"'));
  assert.ok(memorySection?.includes("群友明确解释或确认的叫法直接记入笔记本"));
  assert.ok(memorySection?.includes("不覆盖已有或已作废条目"));
  assert.ok(memorySection?.includes("共享范围遵循「笔记本跟随机器人」，默认群聊私聊共享"));
});

test("rich messages appear only in Telegram behavior reply settings", () => {
  const source = readFileSync(new URL("../views/AssistantView.vue", import.meta.url), "utf8");
  const { descriptor } = parse(source);
  const matches = [];
  const directive = (node, name) => node.props?.find(prop => prop.type === NodeTypes.DIRECTIVE && prop.name === name)?.exp?.content;
  function visit(node, parents = []) {
    if (node.type === NodeTypes.ELEMENT && directive(node, "model") === "form.telegram_rich_messages") matches.push(parents);
    for (const child of node.children ?? []) visit(child, [...parents, node]);
  }
  visit(descriptor.template.ast);
  assert.equal(matches.length, 1);
  const parents = matches[0];
  assert.ok(parents.some(node => directive(node, "if") === "currentPlatform === 'telegram'"));
  assert.ok(parents.some(node => directive(node, "show") === "editorTab === 'behavior'"));
  const card = parents.findLast(node => node.props?.some(prop => prop.name === "class" && prop.value?.content.split(/\s+/).includes("card")));
  assert.ok(card?.loc.source.includes("<h2>回复怎么发</h2>"));
  assert.ok(card.loc.source.indexOf("发送 Markdown") < card.loc.source.indexOf("form.telegram_rich_messages"));
});

test("Telegram bot suppression appears only in behavior trigger settings", () => {
  const source = readFileSync(new URL("../views/AssistantView.vue", import.meta.url), "utf8");
  const { descriptor } = parse(source);
  const matches = [];
  const directive = (node, name) => node.props?.find(prop => prop.type === NodeTypes.DIRECTIVE && prop.name === name)?.exp?.content;
  function visit(node, parents = []) {
    if (node.type === NodeTypes.ELEMENT && directive(node, "model") === "form.telegram_suppress_bot_messages") matches.push(parents);
    for (const child of node.children ?? []) visit(child, [...parents, node]);
  }
  visit(descriptor.template.ast);
  assert.equal(matches.length, 1);
  const parents = matches[0];
  assert.ok(parents.some(node => directive(node, "if") === "currentPlatform === 'telegram'"));
  assert.ok(parents.some(node => directive(node, "show") === "editorTab === 'behavior'"));
  const card = parents.findLast(node => node.props?.some(prop => prop.name === "class" && prop.value?.content.split(/\s+/).includes("card")));
  assert.ok(card?.loc.source.includes("<h2>触发</h2>"));
});

test("bot settings checkboxes have a visible switch track", () => {
  const source = readFileSync(new URL("../views/AssistantView.vue", import.meta.url), "utf8");
  const { descriptor, errors } = parse(source);
  assert.deepEqual(errors, []);

  const hasClass = (node, name) => node.props?.some(prop =>
    prop.type === NodeTypes.ATTRIBUTE && prop.name === "class" && prop.value?.content.split(/\s+/).includes(name)
  );
  let checked = 0;
  const visit = node => {
    if (node.type === NodeTypes.ELEMENT && node.tag === "label" && hasClass(node, "switch")) {
      const elements = node.children.filter(child => child.type === NodeTypes.ELEMENT);
      const inputIndex = elements.findIndex(child => child.tag === "input" && child.props.some(prop =>
        prop.type === NodeTypes.ATTRIBUTE && prop.name === "type" && prop.value?.content === "checkbox"
      ));
      assert.notEqual(inputIndex, -1, `switch at line ${node.loc.start.line} is missing its checkbox`);
      const input = elements[inputIndex];
      const binding = input.props.find(prop => prop.type === NodeTypes.DIRECTIVE && prop.name === "model");
      const name = binding?.exp?.content ?? `switch at line ${node.loc.start.line}`;
      // Shared CSS hides the input and styles only its adjacent track.
      const track = elements[inputIndex + 1];
      assert.ok(track && hasClass(track, "track"), `${name} is missing its adjacent visible track`);
      assert.ok(track.props.some(prop =>
        prop.type === NodeTypes.ATTRIBUTE && prop.name === "aria-hidden" && prop.value?.content === "true"
      ), `${name} track should be decorative`);
      const hasVisibleLabel = elements.some(child => hasClass(child, "switch-label"));
      const hasAriaLabel = input.props.some(prop =>
        (prop.type === NodeTypes.ATTRIBUTE && prop.name === "aria-label" && Boolean(prop.value?.content)) ||
        (prop.type === NodeTypes.DIRECTIVE && prop.name === "bind" && prop.arg?.content === "aria-label")
      );
      assert.ok(hasVisibleLabel || hasAriaLabel, `${name} is missing its label`);
      checked++;
    }
    for (const child of node.children ?? []) visit(child);
  };
  visit(descriptor.template.ast);
  assert.ok(checked > 0, "no bot settings switches were checked");
});

test("privacy proxy switches inherit legacy off and nest four personal info sub-switches", () => {
  const source = readFileSync(new URL("../views/AssistantView.vue", import.meta.url), "utf8");
  const secretDefault = source.match(/const secretMaskingEnabled = (config\.llm_secret_masking_enabled \?\? true);/);
  const personalDefault = source.match(/const personalInfoMaskingEnabled = (config\.llm_personal_info_masking_enabled \?\? secretMaskingEnabled);/);
  assert.ok(secretDefault && personalDefault, "AssistantView.vue must derive legacy fallback for personal info masking");
  const resolveDefaults = new Function(
    "config",
    `const secretMaskingEnabled = ${secretDefault[1]};
     const personalInfoMaskingEnabled = ${personalDefault[1]};
     return {
       llm_secret_masking_enabled: secretMaskingEnabled,
       llm_personal_info_masking_enabled: personalInfoMaskingEnabled,
       llm_id_card_masking_enabled: config.llm_id_card_masking_enabled ?? true,
       llm_bank_card_masking_enabled: config.llm_bank_card_masking_enabled ?? true,
       llm_phone_masking_enabled: config.llm_phone_masking_enabled ?? true,
       llm_email_masking_enabled: config.llm_email_masking_enabled ?? true
     };`
  );
  assert.deepEqual(resolveDefaults({}), {
    llm_secret_masking_enabled: true,
    llm_personal_info_masking_enabled: true,
    llm_id_card_masking_enabled: true,
    llm_bank_card_masking_enabled: true,
    llm_phone_masking_enabled: true,
    llm_email_masking_enabled: true
  });
  assert.equal(resolveDefaults({ llm_secret_masking_enabled: false }).llm_personal_info_masking_enabled, false);
  assert.equal(resolveDefaults({ llm_secret_masking_enabled: false, llm_personal_info_masking_enabled: true }).llm_personal_info_masking_enabled, true);
  assert.equal(resolveDefaults({ llm_phone_masking_enabled: false }).llm_phone_masking_enabled, false);

  const { descriptor } = parse(source);
  const directive = (node, name) => node.props?.find(prop => prop.type === NodeTypes.DIRECTIVE && prop.name === name);
  const privacyModels = [
    "form.llm_secret_masking_enabled",
    "form.llm_personal_info_masking_enabled",
    "form.llm_id_card_masking_enabled",
    "form.llm_bank_card_masking_enabled",
    "form.llm_phone_masking_enabled",
    "form.llm_email_masking_enabled"
  ];
  const found = new Map();
  function visit(node, parents = []) {
    const model = directive(node, "model")?.exp?.content;
    if (node.type === NodeTypes.ELEMENT && model && privacyModels.includes(model)) {
      found.set(model, { node, parents });
    }
    for (const child of node.children ?? []) visit(child, [...parents, node]);
  }
  visit(descriptor.template.ast);
  assert.equal(found.size, privacyModels.length);
  for (const model of privacyModels) {
    const { node, parents } = found.get(model);
    const card = parents.findLast(parent => parent.props?.some(prop => prop.name === "class" && prop.value?.content.split(/\s+/).includes("card")));
    assert.ok(card?.loc.source.includes("<h2>隐私代理</h2>"), `${model} must stay inside the 隐私代理 card`);
    if (model !== "form.llm_secret_masking_enabled" && model !== "form.llm_personal_info_masking_enabled") {
      const disabled = directive(node, "bind");
      assert.equal(disabled?.arg?.content, "disabled", `${model} should bind :disabled`);
      assert.equal(disabled?.exp?.content, "!form.llm_personal_info_masking_enabled");
    }
  }
});
