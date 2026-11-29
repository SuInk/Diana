import assert from "node:assert/strict";
import { readFile } from "node:fs/promises";
import test from "node:test";
import { cacheUsageDisplay, cacheUtilization, eventPurposeTokens, groupCacheByPurpose, groupLLMUsage, splitCacheUsage, usageModelKey, usagePurposeLabel, usageShare } from "./llm-usage.ts";

test("首页展示当前机器人的群排行，缓存率使用汇总输入而非总 Token", async () => {
  const dashboard = await readFile(new URL("../views/DashboardView.vue", import.meta.url), "utf8");
  const panel = await readFile(new URL("../components/GroupTokenUsage.vue", import.meta.url), "utf8");
  const modal = dashboard.match(/<Modal v-if="activeDetail"[\s\S]*?<\/Modal>/)?.[0];
  assert.ok(modal);
  assert.match(modal, /<TokenUsageBreakdown v-if="openDetail === 'usage'"[\s\S]*<template #groups>\s*<GroupTokenUsage :profile="botScope" :groups="tokenGroups" embedded/);
  const breakdown = await readFile(new URL("../components/TokenUsageBreakdown.vue", import.meta.url), "utf8");
  assert.match(breakdown, /@click="dimension = 'group'">按群聊/);
  assert.match(breakdown, /<slot v-if="dimension === 'group'" name="groups"/);
  assert.equal(dashboard.match(/<GroupTokenUsage\b/g)?.length, 1);
  assert.match(panel, /cacheUtilization\(report.usage.cached_input_tokens, report.usage.input_tokens\)/);
  assert.match(panel, /cacheUtilization\(row.usage.cached_input_tokens, row.usage.input_tokens\)/);
  assert.match(panel, /b.usage.total_tokens - a.usage.total_tokens/);
  assert.equal(cacheUtilization(50 + 900, 100 + 1000), "86.4%");
});

const entry = (purpose, provider, model, input, output, calls = 1, missing = 0) => ({
  purpose, provider, model, input_tokens: input, output_tokens: output,
  total_tokens: input + output, cached_input_tokens: Math.floor(input / 2),
  recorded_calls: calls, missing_usage_calls: missing
});
const entries = [
  entry("reply", "a", "shared-model", 100, 20, 2, 1),
  entry("memory_extract", "a", "shared-model", 10, 5),
  entry("reply", "b", "shared-model", 8, 2),
  entry("reply", "a", "other-model", 2, 1),
  entry("", "", "", 0, 0, 1, 1)
];

test("用途和模型分类都与原始计数相加一致，缓存不重复计入总量", () => {
  const fields = ["recorded_calls", "input_tokens", "output_tokens", "cached_input_tokens", "total_tokens", "missing_usage_calls"];
  for (const dimension of ["purpose", "model"]) {
    const groups = groupLLMUsage(entries, dimension);
    for (const field of fields) {
      assert.equal(groups.reduce((sum, group) => sum + group[field], 0), entries.reduce((sum, item) => sum + item[field], 0));
    }
  }
  const purposes = groupLLMUsage(entries, "purpose");
  assert.deepEqual(purposes.map((group) => [group.label, group.total_tokens]), [["聊天回复", 133], ["记忆抽取", 15], ["未标注用途", 0]]);
  assert.equal(purposes[0].recorded_calls, 4);
  assert.equal(purposes[0].missing_usage_calls, 1);
});

test("同名模型按提供商分开，可按用途或模型交叉筛选", () => {
  const models = groupLLMUsage(entries, "model");
  assert.equal(models.length, 4);
  assert.equal(models[0].label, "shared-model");
  assert.equal(models[0].detail, "a");
  assert.equal(models[0].total_tokens, 135);
  const replyModels = groupLLMUsage(entries, "model", "reply");
  assert.deepEqual(replyModels.map((group) => group.total_tokens), [120, 10, 3]);
  const modelPurposes = groupLLMUsage(entries, "purpose", usageModelKey(entries[0]));
  assert.deepEqual(modelPurposes.map((group) => group.total_tokens), [120, 15]);
  assert.deepEqual(groupLLMUsage(entries, "model", "nonexistent"), []);
});

test("未报用量和历史空字段照样计数，新增用途原样显示", () => {
  const groups = groupLLMUsage([entry(" ", " ", " ", 0, 0, 2, 2)], "model");
  assert.equal(groups[0].label, "未知模型");
  assert.equal(groups[0].recorded_calls, 2);
  assert.equal(groups[0].missing_usage_calls, 2);
  assert.equal(usagePurposeLabel(" future_purpose "), "future_purpose");
  assert.equal(usagePurposeLabel("constructor"), "constructor");
  assert.equal(usagePurposeLabel("webui_provider_test"), "控制台提供商测试");
  assert.equal(usagePurposeLabel("reply_fatigue_gate"), "回复疲劳判断");
  assert.equal(usagePurposeLabel("marked_bot_private"), "机器人私聊触发判断");
  assert.equal(usagePurposeLabel("marked_bot_mention"), "机器人群聊提及判断");
  assert.deepEqual(groupLLMUsage([], "purpose"), []);
});

test("占比使用筛选后的总量，零分母及小份额有明确显示", () => {
  assert.equal(usageShare(120, 135), "88.9%");
  assert.equal(usageShare(1, 100000), "<0.1%");
  assert.equal(usageShare(0, 100), "0.0%");
  assert.equal(usageShare(0, 0), "—");
});

test("缓存利用率用输入 Token 做分母，并可分别查看筛选结果", () => {
  assert.equal(cacheUtilization(50, 100), "50.0%");
  assert.equal(cacheUtilization(445308, 770760), "57.8%");
  assert.equal(cacheUtilization(1, 100000), "<0.1%");
  assert.equal(cacheUtilization(0, 100), "0.0%");
  assert.equal(cacheUtilization(0, 0), "—");
  assert.equal(cacheUsageDisplay(742180, 1284600), "742,180 Token（57.8%）");
  assert.equal(cacheUsageDisplay(0, 0), "0 Token（—）");
  // 总利用率按输入量加权，不把每个模型的百分比直接平均。
  const models = groupLLMUsage([entry("reply", "a", "large", 900, 0), {
    ...entry("reply", "a", "small", 100, 0), cached_input_tokens: 100
  }], "model");
  assert.equal(cacheUsageDisplay(
    models.reduce((sum, model) => sum + model.cached_input_tokens, 0),
    models.reduce((sum, model) => sum + model.input_tokens, 0)
  ), "550 Token（55.0%）");
});

test("总览的缓存命中率剔除发送前审核和回复触发判断，剔除部分单独累计", () => {
  const split = splitCacheUsage([
    entry("reply", "a", "m", 100, 1),
    entry("reply_send_audit", "a", "m", 40, 1),
    entry("research_detail_review", "a", "m", 20, 1),
    entry("proactive_reply_router", "a", "m", 20, 1),
    entry(" reply_fatigue_gate ", "a", "m", 10, 1),
    entry("marked_bot_mention", "a", "m", 10, 1),
    entry("marked_bot_private", "a", "m", 10, 1),
    entry("memory_extract", "a", "m", 30, 1)
  ]);
  assert.deepEqual(split, { cached_input_tokens: 65, input_tokens: 130, excluded_cached_input_tokens: 55, excluded_input_tokens: 110 });
  assert.equal(usagePurposeLabel("research_detail_review"), "联网细节复核");
});

test("记录页按主回复、回复判断、发送前审核、其他四类汇总命中率", () => {
  const groups = groupCacheByPurpose([
    { purpose: "reply_send_audit", calls: 1, input_tokens: 3000, cached_input_tokens: 0 },
    { purpose: "reply", calls: 3, input_tokens: 60000, cached_input_tokens: 57000 },
    { purpose: "reply_account_safety", calls: 1, input_tokens: 1000, cached_input_tokens: 500 },
    { purpose: "proactive_reply_router", calls: 2, input_tokens: 4000, cached_input_tokens: 1000 },
    { purpose: "memory_extract", calls: 1, input_tokens: 0, cached_input_tokens: 0 }
  ]);
  assert.deepEqual(groups.map((group) => [group.label, group.calls, group.input_tokens, group.cached_input_tokens]), [
    ["主回复", 3, 60000, 57000],
    ["回复判断", 2, 4000, 1000],
    ["发送前审核", 2, 4000, 500]
  ]);
});

test("记录页按用途列出 token，同名用途合并、多的在前", () => {
  const items = eventPurposeTokens([
    { purpose: "reply_rule_router", calls: 1, total_tokens: 300 },
    { purpose: "image_description_cache", calls: 1, total_tokens: 2333 },
    { purpose: "image_describe", calls: 1, total_tokens: 900 },
    { purpose: "image_description", calls: 1, total_tokens: 100 },
    { purpose: "memory_extract", calls: 2 }
  ]);
  assert.deepEqual(items.map((item) => [item.label, item.calls, item.total_tokens]), [
    ["图片描述缓存", 1, 2333],
    ["图片描述", 2, 1000],
    ["回复规则判断", 1, 300],
    ["记忆抽取", 2, 0]
  ]);
});

test("支持按提供商聚合，并汇总吞吐速率、首字时延与后备恢复计数", () => {
  const sample = [
    {
      purpose: "reply",
      provider: "openai_compatible",
      model: "gpt-6",
      recorded_calls: 2,
      input_tokens: 1000,
      output_tokens: 200,
      cached_input_tokens: 600,
      total_tokens: 1200,
      missing_usage_calls: 0,
      failed_calls: 1,
      recovered_calls: 1,
      duration_ms: 4000,
      avg_ttft_ms: 450,
      ttft_calls: 2
    },
    {
      purpose: "memory_extract",
      provider: "anthropic",
      model: "claude-sonnet-5",
      recorded_calls: 1,
      input_tokens: 500,
      output_tokens: 100,
      cached_input_tokens: 200,
      total_tokens: 600,
      missing_usage_calls: 0,
      failed_calls: 0,
      duration_ms: 2000,
      avg_ttft_ms: 600,
      ttft_calls: 1
    }
  ];
  const providers = groupLLMUsage(sample, "provider");
  assert.equal(providers.length, 2);
  assert.equal(providers[0].label, "OpenAI 兼容");
  assert.equal(providers[0].output_tokens_per_second, 50);
  assert.equal(providers[0].avg_ttft_ms, 450);
  assert.equal(providers[0].recovered_calls, 1);
  assert.equal(providers[1].label, "Anthropic");
});

test("后台做梦、群风格、周期查询与看图问答均有中文用途标签", () => {
  assert.equal(usagePurposeLabel("memory_dream"), "做梦记忆巩固");
  assert.equal(usagePurposeLabel("group_style"), "群风格学习");
  assert.equal(usagePurposeLabel("scheduled_query"), "周期查询");
  assert.equal(usagePurposeLabel("image_question"), "看图问答");
});
