import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import { NodeTypes } from "@vue/compiler-dom";
import { parse } from "@vue/compiler-sfc";
import { botPrivacyDefaults, botPrivacySummary, personalPrivacyFields } from "./bot-privacy.ts";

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

test("privacy defaults inherit legacy opt-out once and preserve individual choices", () => {
  const legacy = botPrivacyDefaults({ llm_secret_masking_enabled: false });
  assert.equal(legacy.llm_personal_info_masking_enabled, false);
  legacy.llm_secret_masking_enabled = true;
  assert.equal(botPrivacyDefaults(legacy).llm_personal_info_masking_enabled, false);
  const config = botPrivacyDefaults({ llm_secret_masking_enabled: false, llm_personal_info_masking_enabled: true, llm_phone_masking_enabled: false });
  assert.equal(botPrivacySummary(config).personalCount, 3);
  config.llm_personal_info_masking_enabled = false;
  assert.equal(botPrivacySummary(config).personalCount, 0);
  config.llm_personal_info_masking_enabled = true;
  assert.equal(botPrivacySummary(config).personalCount, 3);
});

test("privacy summary counts only active protections", () => {
  assert.equal(botPrivacySummary({}).label, "全部开启");
  assert.equal(botPrivacySummary({ llm_identity_body_account_mapping_enabled: false }).label, "部分开启");
  assert.deepEqual(personalPrivacyFields.map(field => field.label), ["身份证号", "银行卡号", "手机号", "邮箱"]);
  const allOff = botPrivacyDefaults({ llm_identity_masking_enabled: false, llm_secret_masking_enabled: false, llm_personal_info_masking_enabled: true });
  for (const { key } of personalPrivacyFields) {
    const summary = botPrivacySummary({ [key]: false });
    assert.equal(summary.label, "部分开启");
    assert.equal(summary.personalCount, 3);
    allOff[key] = false;
  }
  assert.equal(botPrivacySummary(allOff).label, "已关闭");
  allOff.llm_phone_masking_enabled = true;
  assert.equal(botPrivacySummary(allOff).label, "部分开启");
  assert.equal(botPrivacySummary({ ...allOff, llm_personal_info_masking_enabled: false }).label, "已关闭");
});

test("privacy choices collapse when their parent is off", () => {
  const source = readFileSync(new URL("../views/AssistantView.vue", import.meta.url), "utf8");
  const card = source.slice(source.indexOf("<h2>隐私代理</h2>"), source.indexOf("</section>", source.indexOf("<h2>隐私代理</h2>")));
  assert.match(card, /v-model="form.llm_personal_info_masking_enabled"/);
  assert.match(card, /v-for="field in personalPrivacyFields"/);
  assert.match(card, /v-if="form.llm_personal_info_masking_enabled"/);
  assert.match(card, /v-if="form.llm_identity_masking_enabled"/);
  assert.equal(card.match(/class="switch"/g).length, 3);
  assert.match(card, /role="status"/);
});
