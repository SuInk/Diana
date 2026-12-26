import assert from "node:assert/strict";
import test from "node:test";
import { billingOverride, overrideMode, billingCacheSplit, billingPage, billingQuickRanges, billingSegments, billingTableSettings, bucketDailyCosts, displayToUSD, formatMoney, formatUnitPrice, projectPeriodSpend, resolveBillingRange, usageMetricValue, usageTokens, usdToDisplay } from "./billing.ts";

const usd = { currency: "USD", cny_per_usd: 7.2 };
const cny = { currency: "CNY", cny_per_usd: 7 };

test("金额按币种换算，小额多留几位", () => {
  assert.equal(formatMoney(12_345_678, usd), "$12.35");
  assert.equal(formatMoney(2_000_000, cny), "¥14.00");
  assert.equal(formatMoney(12_340, usd), "$0.012");
  assert.equal(formatMoney(1_234, usd), "$0.0012");
  assert.equal(formatMoney(0, usd), "$0.00");
  assert.equal(formatMoney(Number.NaN, usd), "$0.00");
});

test("覆盖价输入按显示币种来回换算，存的始终是美元", () => {
  assert.equal(usdToDisplay(10, cny), 70);
  assert.equal(displayToUSD(70, cny), 10);
  assert.equal(displayToUSD(5, usd), 5);
  assert.equal(displayToUSD(5, { currency: "CNY", cny_per_usd: 0 }), 0);
});

test("生图模型默认按次，识图模型默认按 Token，已设置的单价优先", () => {
  const profiles = [{ models: [
    { id: "draw", output_modalities: ["image"] },
    { id: "vision", input_modalities: ["image"], output_modalities: ["text"] }
  ] }];
  assert.equal(overrideMode("draw", undefined, profiles), "call");
  assert.equal(overrideMode("vision", undefined, profiles), "tokens");
  assert.equal(overrideMode("gpt-image-2.6-sunburst", undefined, []), "call");
  assert.equal(overrideMode("draw", { input: 1, output: 2 }, profiles), "tokens");
  assert.equal(overrideMode("vision", { per_call: 0.1 }, profiles), "call");
  assert.equal(overrideMode("draw", { per_call: 0.1, input: 1 }, profiles), null);
});

test("切换计费方式后只保存当前单价，隐藏字段不会叠加计费", () => {
  const edit = { model: "draw", input: 7, output: 21, cache_read: 0.7, per_call: 0.35, note: " 演示 " };
  assert.deepEqual(billingOverride(edit, "call", cny), { model: "draw", input: 0, output: 0, per_call: 0.05, note: "演示" });
  assert.deepEqual(billingOverride(edit, "tokens", cny), { model: "draw", input: 1, output: 3, cache_read: 0.1, note: "演示" });
});

test("单价显示", () => {
  assert.equal(formatUnitPrice(2.5, usd), "$2.5");
  assert.equal(formatUnitPrice(0, usd), "—");
  assert.equal(formatUnitPrice(1, cny), "¥7");
});

test("按已过时间外推本周期花费，周期刚开始不外推", () => {
  const now = new Date(2026, 11, 16, 0, 0, 0);
  // 12 月过了 15 天，花了 15 → 31 天约 31。
  assert.equal(projectPeriodSpend(15, "2026-12-01", "month", now), 31);
  assert.equal(projectPeriodSpend(15, "2026-12-01", "month", new Date(2026, 11, 1, 1)), 15);
  assert.equal(projectPeriodSpend(15, "bad", "month", now), 15);
});

test("范围档位换成两端都含的本地日期", () => {
  const now = new Date(2026, 2, 15, 10);
  assert.equal(billingQuickRanges[0].value, "24h");
  assert.deepEqual(resolveBillingRange("24h", now), { hours: "24" });
  assert.deepEqual(resolveBillingRange("today", now), { from: "2026-03-15", to: "2026-03-15" });
  assert.deepEqual(resolveBillingRange("7d", now), { from: "2026-03-09", to: "2026-03-15" });
  assert.deepEqual(resolveBillingRange("30d", now), { from: "2026-02-14", to: "2026-03-15" });
  assert.deepEqual(resolveBillingRange("this-month", now), { from: "2026-03-01", to: "2026-03-15" });
  // 上月是整月，2 月只有 28 天。
  assert.deepEqual(resolveBillingRange("last-month", now), { from: "2026-02-01", to: "2026-02-28" });
  assert.deepEqual(resolveBillingRange("last-month", new Date(2026, 0, 5)), { from: "2025-12-01", to: "2025-12-31" });
  assert.deepEqual(resolveBillingRange("365d", now).from, "2025-03-16");
  assert.deepEqual(resolveBillingRange("custom", now, { from: "2026-03-10", to: "2026-03-01" }), { from: "2026-03-01", to: "2026-03-10" });
  assert.deepEqual(resolveBillingRange("custom", now, { from: "", to: "2026-03-10" }), { from: "2026-03-04", to: "2026-03-10" });
});

test("三个月以内按天出柱，更长按周从末尾往前合并", () => {
  const day = (index) => ({ day: `d${index}`, total_micros: 1, plan_reference_micros: 1, calls: 2, input_tokens: 3, output_tokens: 4, cached_input_tokens: 2 });
  const daily = bucketDailyCosts(Array.from({ length: 92 }, (_, i) => day(i)));
  assert.equal(daily.length, 92);
  assert.equal(daily.some((item) => item.partial), false);
  const weekly = bucketDailyCosts(Array.from({ length: 100 }, (_, i) => day(i)));
  assert.equal(weekly.length, 15);
  // 100 = 2 + 14×7：凑不满一周的是最早那根，最近一周完整。
  assert.deepEqual([weekly[0].days, weekly[0].partial, weekly[0].total_micros, weekly[0].plan_reference_micros, weekly[0].label], [2, true, 2, 2, "d0 ~ d1"]);
  assert.deepEqual([weekly[14].days, weekly[14].partial, weekly[14].calls, weekly[14].label], [7, false, 14, "d93 ~ d99"]);
});

test("总 Token 是输入加输出，缓存命中不重复计；柱状图按口径取值", () => {
  const day = { day: "2026-03-01", total_micros: 9, plan_reference_micros: 0, calls: 1, input_tokens: 300, output_tokens: 20, cached_input_tokens: 250 };
  assert.equal(usageTokens(day), 320);
  assert.equal(usageTokens(undefined), 0);
  assert.equal(usageMetricValue(day, "tokens"), 320);
  assert.equal(usageMetricValue(day, "cost"), 9);
  // 按周合并后的柱子同样能按 Token 取值。
  const weekly = bucketDailyCosts(Array.from({ length: 100 }, () => day));
  assert.equal(usageMetricValue(weekly[14], "tokens"), 320 * 7);
});

test("缓存柱只拆分输入，按周先汇总命中量再计算未命中量", () => {
  const days = Array.from({ length: 93 }, (_, i) => ({
    day: `d${i}`, calls: 1, total_micros: 0, plan_reference_micros: 0,
    input_tokens: 100, output_tokens: 25, cached_input_tokens: i % 2 ? 100 : 10
  }));
  const weekly = bucketDailyCosts(days);
  assert.equal(usageMetricValue(weekly[0], "tokens"), 250);
  assert.deepEqual(billingCacheSplit(weekly[0]), { hit: 110, miss: 90 });
  assert.deepEqual(billingCacheSplit(weekly[1]), { hit: 340, miss: 360 });
  assert.deepEqual(billingCacheSplit({ input_tokens: 0, cached_input_tokens: 0 }), { hit: 0, miss: 0 });
  assert.deepEqual(billingCacheSplit({ input_tokens: 10, cached_input_tokens: 12 }), { hit: 10, miss: 0 });
  assert.deepEqual(billingCacheSplit({ input_tokens: 16, cached_input_tokens: 0 }), { hit: 0, miss: 16 });
});

test("按模型默认同时显示缓存数量和命中率，各表可独立选择指标和每页条数", () => {
  const model = billingTableSettings("model");
  assert.ok(model.columns.includes("cached_input_tokens"));
  assert.ok(model.columns.includes("cacheRate"));
  assert.deepEqual(billingTableSettings("group"), { pageSize: 20, columns: ["cost", "share", "calls", "tokens"] });
  const stored = JSON.stringify({ pageSize: 0, columns: ["cacheRate", "cost", "removed", "cost"] });
  assert.deepEqual(billingTableSettings("purpose", stored), { pageSize: 0, columns: ["cost", "cacheRate"] });
  for (const invalid of ["{", "null", '{"pageSize":-5,"columns":[]}', '{"pageSize":"20","columns":["removed"]}']) {
    assert.deepEqual(billingTableSettings("model", invalid), model);
  }
});

test("统计表翻页不截断第 20 条后的记录，数据减少后页码落在有效范围", () => {
  const rows = Array.from({ length: 43 }, (_, i) => i + 1);
  assert.deepEqual(billingPage(rows, 20, 2).rows, rows.slice(20, 40));
  assert.deepEqual(billingPage(rows, 20, 5), { current: 3, pages: 3, rows: [41, 42, 43] });
  assert.deepEqual(billingPage(rows, 0, 3), { current: 1, pages: 1, rows });
  assert.deepEqual(billingPage([], 5, 2), { current: 1, pages: 1, rows: [] });
});

test("花费与 Token 图分别按金额、数量拆分，按次和旧账不会混入缓存", () => {
  const day = { day: "2026-12-01", input_tokens: 100, cached_input_tokens: 80, output_tokens: 30, calls: 1,
    total_micros: 158, cached_micros: 8, uncached_micros: 40, output_micros: 90, per_call_micros: 20, plan_reference_micros: 0 };
  const split = (row, metric) => Object.fromEntries(billingSegments(row, metric).map(part => [part.id, part.value]));
  assert.deepEqual(split(day, "tokens"), { hit: 80, miss: 20, output: 30 });
  assert.deepEqual(split(day, "cost"), { hit: 8, miss: 40, output: 90, "per-call": 20 });
  assert.deepEqual(split({ total_micros: 20 }, "cost"), { unknown: 20 });
  const [week] = bucketDailyCosts(Array.from({ length: 93 }, (_, index) => index === 0 ? { ...day, total_micros: 178 } : day));
  assert.deepEqual(split(week, "cost"), { hit: 16, miss: 80, output: 180, "per-call": 40, unknown: 20 });
});
