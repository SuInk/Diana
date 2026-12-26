// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

// 费用页的金额换算和展示。后端一律下发微美元整数，这里按设置里的币种换算：
// 汇率只影响显示，改了汇率历史金额跟着按新汇率显示，不改账本。

import type { BillingAmount, BillingPriceOverride, LLMConfig } from "../api";
import { effectiveModelInfo } from "./model-metadata.ts";

export const MICROS_PER_USD = 1_000_000;

export interface MoneySettings {
  currency: "USD" | "CNY";
  cny_per_usd: number;
}

/** 把微美元写成人看的金额。很小的金额多留几位，免得一排都是 $0.00。 */
export function formatMoney(micros: number, settings: MoneySettings): string {
  const usd = (Number.isFinite(micros) ? micros : 0) / MICROS_PER_USD;
  const cny = settings.currency === "CNY";
  const value = cny ? usd * (settings.cny_per_usd || 0) : usd;
  const symbol = cny ? "¥" : "$";
  const abs = Math.abs(value);
  const digits = abs === 0 || abs >= 1 ? 2 : abs >= 0.01 ? 3 : 4;
  return `${value < 0 ? "-" : ""}${symbol}${abs.toLocaleString("en-US", { minimumFractionDigits: digits, maximumFractionDigits: digits })}`;
}

/** 预算金额输入框按当前币种显示；存的时候换回美元。 */
export function usdToDisplay(usd: number, settings: MoneySettings): number {
  return settings.currency === "CNY" ? roundTo(usd * (settings.cny_per_usd || 0), 4) : usd;
}

export function displayToUSD(value: number, settings: MoneySettings): number {
  if (settings.currency !== "CNY") return value;
  const rate = settings.cny_per_usd || 0;
  return rate > 0 ? roundTo(value / rate, 6) : 0;
}

export type OverrideMode = "tokens" | "call";

/** 已有单价优先。旧版支持混合计费，编辑时让用户明确选一项。 */
export function overrideMode(model: string, existing: BillingPriceOverride | undefined, profiles: LLMConfig[]): OverrideMode | null {
  if (existing) {
    const tokenPrice = existing.input || existing.output || existing.cache_read;
    if (existing.per_call) return tokenPrice ? null : "call";
    if (tokenPrice) return "tokens";
  }
  const key = model.toLowerCase();
  const image = profiles.some(profile =>
    profile.image_model?.toLowerCase() === key ||
    profile.role_bindings?.some(binding => binding.role === "image" && binding.model.toLowerCase() === key) ||
    profile.models?.some(item => item.id.toLowerCase() === key && effectiveModelInfo(item).output_modalities?.includes("image"))
  );
  return image || /(^|\/)gpt-image-/i.test(model) ? "call" : "tokens";
}

/** 切换时保留弹窗里的草稿，提交时只换算选中的单价，避免两种费用叠加。 */
export function billingOverride(edit: BillingPriceOverride, mode: OverrideMode, settings: MoneySettings): BillingPriceOverride {
  const base = { model: edit.model, note: edit.note?.trim() || undefined };
  if (mode === "call") {
    return { ...base, input: 0, output: 0, per_call: displayToUSD(Number(edit.per_call), settings) };
  }
  return {
    ...base, input: displayToUSD(Number(edit.input), settings), output: displayToUSD(Number(edit.output), settings),
    cache_read: edit.cache_read ? displayToUSD(Number(edit.cache_read), settings) : undefined
  };
}

/** 单价（美元/百万 token）写成「$2.50」，0 或缺省写成「—」。 */
export function formatUnitPrice(usdPerMillion: number | undefined, settings: MoneySettings): string {
  if (!usdPerMillion) return "—";
  const value = settings.currency === "CNY" ? usdPerMillion * (settings.cny_per_usd || 0) : usdPerMillion;
  const symbol = settings.currency === "CNY" ? "¥" : "$";
  return `${symbol}${trimNumber(value)}`;
}

/** 按已过时间把本日、本月的花费线性推到周期末，给「照这个速度会花多少」一个参考。 */
export function projectPeriodSpend(spent: number, periodStart: string, period: "day" | "month", now = new Date()): number {
  const start = parseLocalDay(periodStart);
  if (!start) return spent;
  const end = period === "month" ? new Date(start.getFullYear(), start.getMonth() + 1, 1) : new Date(start.getFullYear(), start.getMonth(), start.getDate() + 1);
  const elapsed = now.getTime() - start.getTime();
  const total = end.getTime() - start.getTime();
  // 周期刚开始一小会儿时外推出来的数没有参考价值，直接给已花。
  if (elapsed <= total * 0.05) return spent;
  return Math.round(spent * Math.min(total / elapsed, 1 / 0.05));
}

export type BillingRangeKey = "24h" | "today" | "7d" | "30d" | "this-month" | "last-month" | "90d" | "365d" | "custom";

export const billingQuickRanges: { value: BillingRangeKey; label: string }[] = [
  { value: "24h", label: "近 24 小时" },
  { value: "7d", label: "近 7 天" },
  { value: "30d", label: "近 30 天" },
  { value: "this-month", label: "本月" }
];

export const billingExtraRanges: { value: BillingRangeKey; label: string }[] = [
  { value: "today", label: "今天" },
  { value: "last-month", label: "上月" },
  { value: "90d", label: "近 90 天" },
  { value: "365d", label: "近一年" },
  { value: "custom", label: "自定义日期" }
];

export function formatLocalDay(date: Date): string {
  return `${date.getFullYear()}-${String(date.getMonth() + 1).padStart(2, "0")}-${String(date.getDate()).padStart(2, "0")}`;
}

export type BillingRange = { from: string; to: string } | { hours: "24" };

/** 滚动区间由服务端按请求时间计算，其他档位传两端都含的本地日期。 */
export function resolveBillingRange(key: Exclude<BillingRangeKey, "24h">, now?: Date, custom?: { from: string; to: string }): { from: string; to: string };
export function resolveBillingRange(key: BillingRangeKey, now?: Date, custom?: { from: string; to: string }): BillingRange;
export function resolveBillingRange(key: BillingRangeKey, now = new Date(), custom?: { from: string; to: string }): BillingRange {
  if (key === "24h") return { hours: "24" };
  const today = new Date(now.getFullYear(), now.getMonth(), now.getDate());
  const back = (days: number) => formatLocalDay(new Date(today.getFullYear(), today.getMonth(), today.getDate() - days));
  switch (key) {
    case "today": return { from: back(0), to: back(0) };
    case "7d": return { from: back(6), to: back(0) };
    case "this-month": return { from: formatLocalDay(new Date(today.getFullYear(), today.getMonth(), 1)), to: back(0) };
    case "last-month": return {
      from: formatLocalDay(new Date(today.getFullYear(), today.getMonth() - 1, 1)),
      to: formatLocalDay(new Date(today.getFullYear(), today.getMonth(), 0))
    };
    case "90d": return { from: back(89), to: back(0) };
    case "365d": return { from: back(364), to: back(0) };
    case "custom": {
      const to = custom?.to || back(0);
      const from = custom?.from || formatLocalDay(new Date((parseLocalDay(to) ?? today).getTime() - 6 * 86_400_000));
      return from <= to ? { from, to } : { from: to, to: from };
    }
    default: return { from: back(29), to: back(0) };
  }
}

/** total_micros 是统一显示的花费（按量 + 套餐折算），plan_reference_micros 是其中的套餐折算部分。 */
type ChartAmount = Pick<BillingAmount, "total_micros" | "plan_reference_micros" | "calls" | "input_tokens" | "output_tokens" |
  "cached_input_tokens" | "cached_micros" | "uncached_micros" | "output_micros" | "per_call_micros">;
export interface DailyCost extends ChartAmount { day: string }
export interface CostBucket extends DailyCost { label: string; end: string; days: number; partial: boolean }

export type UsageMetric = "cost" | "tokens";

export function billingCacheSplit(item: Pick<DailyCost, "input_tokens" | "cached_input_tokens">) {
  const input = Math.max(0, item.input_tokens);
  const hit = Math.min(input, Math.max(0, item.cached_input_tokens));
  return { hit, miss: input - hit };
}

/** 总 Token = 输入 + 输出；缓存命中已包含在输入里，不再加一遍。 */
export function usageTokens(amount?: { input_tokens: number; output_tokens: number }): number {
  return amount ? amount.input_tokens + amount.output_tokens : 0;
}

export function usageMetricValue(item: ChartAmount, metric: UsageMetric): number {
  return metric === "tokens" ? usageTokens(item) : item.total_micros;
}

/** 两种口径共用分段顺序。没有记账单价的旧费用不能按 Token 比例推算。 */
export function billingSegments(item: ChartAmount, metric: UsageMetric) {
  const tokens = metric === "tokens";
  const { hit, miss } = billingCacheSplit(item);
  const segments = [
    { id: "hit", label: "缓存命中", value: tokens ? hit : item.cached_micros ?? 0 },
    { id: "miss", label: "未命中", value: tokens ? miss : item.uncached_micros ?? 0 },
    { id: "output", label: "输出", value: tokens ? item.output_tokens : item.output_micros ?? 0 }
  ];
  if (!tokens) {
    if (item.per_call_micros) segments.push({ id: "per-call", label: "按次", value: item.per_call_micros });
    const unknown = item.total_micros - segments.reduce((sum, segment) => sum + segment.value, 0);
    if (unknown > 0) {
      if (unknown === item.total_micros) segments.length = 0;
      segments.push({ id: "unknown", label: "未拆分", value: unknown });
    }
  }
  return segments;
}

/**
 * 柱状图的柱子：三个月以内一天一根，更长按周合并，免得几百根柱子挤成一条。
 * 按周时从区间末尾往前切，最近一周总是完整的；凑不满 7 天的只会是最早那根，标成 partial，
 * 图上淡显，免得被看成那周花费骤降。
 */
export function bucketDailyCosts(daily: DailyCost[]): CostBucket[] {
  const size = daily.length > 92 ? 7 : 1;
  const out: CostBucket[] = [];
  for (let end = daily.length; end > 0; end -= size) {
    const chunk = daily.slice(Math.max(0, end - size), end);
    const first = chunk[0], last = chunk[chunk.length - 1];
    out.unshift({
      day: first.day, end: last.day, days: chunk.length, partial: chunk.length < size,
      label: chunk.length === 1 ? first.day : `${first.day} ~ ${last.day}`,
      cached_micros: chunk.reduce((sum, item) => sum + (item.cached_micros ?? 0), 0),
      uncached_micros: chunk.reduce((sum, item) => sum + (item.uncached_micros ?? 0), 0),
      output_micros: chunk.reduce((sum, item) => sum + (item.output_micros ?? 0), 0),
      per_call_micros: chunk.reduce((sum, item) => sum + (item.per_call_micros ?? 0), 0),
      total_micros: chunk.reduce((sum, item) => sum + item.total_micros, 0),
      plan_reference_micros: chunk.reduce((sum, item) => sum + item.plan_reference_micros, 0),
      calls: chunk.reduce((sum, item) => sum + item.calls, 0),
      cached_input_tokens: chunk.reduce((sum, item) => sum + item.cached_input_tokens, 0),
      input_tokens: chunk.reduce((sum, item) => sum + item.input_tokens, 0),
      output_tokens: chunk.reduce((sum, item) => sum + item.output_tokens, 0)
    });
  }
  return out;
}

function parseLocalDay(day: string): Date | null {
  const match = /^(\d{4})-(\d{2})-(\d{2})$/.exec(day);
  if (!match) return null;
  return new Date(Number(match[1]), Number(match[2]) - 1, Number(match[3]));
}

function roundTo(value: number, digits: number): number {
  const factor = 10 ** digits;
  return Math.round(value * factor) / factor;
}

function trimNumber(value: number): string {
  return String(roundTo(value, value >= 1 ? 3 : 4));
}

export const billingColumns = [
  { id: "cost", label: "花费" },
  { id: "share", label: "花费占比" },
  { id: "calls", label: "调用" },
  { id: "tokens", label: "总 Token" },
  { id: "input_tokens", label: "输入" },
  { id: "output_tokens", label: "输出" },
  { id: "cached_input_tokens", label: "缓存命中" },
  { id: "cacheRate", label: "缓存命中率" }
] as const;
export type BillingColumn = typeof billingColumns[number]["id"];
export type BillingDimension = "model" | "provider" | "group" | "purpose" | "profile";
export const billingPageSizes = [3, 5, 10, 20, 50, 100, 0];

export interface BillingTableSettings {
  pageSize: number;
  columns: BillingColumn[];
}

/** 各表独立记住显示偏好。忽略失效的指标，至少保留一列有效数据。 */
export function billingTableSettings(dimension: BillingDimension, stored = ""): BillingTableSettings {
  let settings: Partial<BillingTableSettings> | null = null;
  if (stored) {
    try { settings = JSON.parse(stored); } catch { /* 本地偏好损坏，回退到默认值 */ }
  }
  const selected = settings?.columns;
  const ids = billingColumns.map(column => column.id);
  const columns = Array.isArray(selected) ? ids.filter(id => selected.includes(id)) : [];
  return {
    pageSize: settings?.pageSize !== undefined && billingPageSizes.includes(settings.pageSize) ? settings.pageSize : 20,
    columns: columns.length ? columns : dimension === "model" ? ids : ["cost", "share", "calls", "tokens"]
  };
}

export function billingPage<T>(rows: T[], pageSize: number, page: number) {
  const pages = pageSize ? Math.max(1, Math.ceil(rows.length / pageSize)) : 1;
  const current = Math.max(1, Math.min(page, pages));
  const start = (current - 1) * pageSize;
  return { pages, current, rows: pageSize ? rows.slice(start, start + pageSize) : rows };
}
