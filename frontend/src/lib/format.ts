// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

/** 常用展示格式化工具。 */

export function formatTime(iso: string | undefined | null): string {
  if (!iso) {
    return "—";
  }
  const date = new Date(iso);
  if (Number.isNaN(date.getTime())) {
    return "—";
  }
  return date.toLocaleString("zh-CN", { hour12: false });
}

export function formatClock(iso: string | undefined | null): string {
  if (!iso) {
    return "—";
  }
  const date = new Date(iso);
  if (Number.isNaN(date.getTime())) {
    return "—";
  }
  return date.toLocaleTimeString("zh-CN", { hour12: false });
}

export function formatRelative(iso: string | undefined | null): string {
  if (!iso) {
    return "—";
  }
  const date = new Date(iso);
  if (Number.isNaN(date.getTime())) {
    return "—";
  }
  const diff = Date.now() - date.getTime();
  if (diff < 0) {
    return formatTime(iso);
  }
  const seconds = Math.floor(diff / 1000);
  if (seconds < 60) {
    return `${seconds} 秒前`;
  }
  const minutes = Math.floor(seconds / 60);
  if (minutes < 60) {
    return `${minutes} 分钟前`;
  }
  const hours = Math.floor(minutes / 60);
  if (hours < 24) {
    return `${hours} 小时前`;
  }
  const days = Math.floor(hours / 24);
  if (days < 30) {
    return `${days} 天前`;
  }
  return formatTime(iso);
}

export function formatUptime(totalSeconds: number): string {
  if (!Number.isFinite(totalSeconds) || totalSeconds < 0) {
    return "—";
  }
  const days = Math.floor(totalSeconds / 86400);
  const hours = Math.floor((totalSeconds % 86400) / 3600);
  const minutes = Math.floor((totalSeconds % 3600) / 60);
  if (days > 0) {
    return `${days} 天 ${hours} 小时`;
  }
  if (hours > 0) {
    return `${hours} 小时 ${minutes} 分`;
  }
  if (minutes > 0) {
    return `${minutes} 分钟`;
  }
  return `${Math.floor(totalSeconds)} 秒`;
}

export function formatNumber(value: number | undefined | null): string {
  if (value === undefined || value === null || Number.isNaN(value)) {
    return "0";
  }
  return value.toLocaleString("zh-CN");
}

/**
 * 大数字缩写用的语言：浏览器的语言列表里有中文就按万/亿（繁体萬/億），否则一律 K/M/B。
 * 看整个列表而不是只看首选：界面只有中文，首选英文、次选中文的人读的也是中文。
 */
export function compactLocale(languages: readonly string[] = typeof navigator === "undefined" ? [] : navigator.languages ?? []): string {
  if (!languages.length) return "zh-CN";
  return languages.find((language) => /^zh\b/i.test(language)) ?? "en-US";
}

// Token 这类数字动辄七八位，逐位数「这是一百三十八万还是一千三百八十万」是读不出来的。
// 收成三位有效数字，单位跟浏览器语言走；完整数字由调用处放进悬停提示或 hint。
// 中文不足一万时照原样给，写成 0.12 万反而难读。
export function formatCompactNumber(value: number | undefined | null, locale = compactLocale()): string {
  if (value === undefined || value === null || !Number.isFinite(value)) {
    return "0";
  }
  if (Math.abs(value) < (/^zh\b/i.test(locale) ? 10_000 : 1000)) {
    return formatNumber(value);
  }
  return new Intl.NumberFormat(locale, { notation: "compact", maximumSignificantDigits: 3 }).format(value);
}

export function formatBytes(value: number | undefined | null): string {
  if (value === undefined || value === null || !Number.isFinite(value) || value < 0) {
    return "—";
  }
  if (value === 0) {
    return "0 B";
  }
  const units = ["B", "KB", "MB", "GB", "TB", "PB"];
  const unitIndex = Math.min(Math.floor(Math.log(value) / Math.log(1024)), units.length - 1);
  const amount = value / 1024 ** unitIndex;
  const digits = amount >= 100 || unitIndex === 0 ? 0 : amount >= 10 ? 1 : 2;
  return `${amount.toFixed(digits)} ${units[unitIndex]}`;
}

export function formatHourLabel(hourUnix: number): string {
  const date = new Date(hourUnix * 1000);
  return `${String(date.getHours()).padStart(2, "0")}:00`;
}

// 耗时按量级换单位：一秒以内给毫秒（首 token 这类几百毫秒的数写成 0.3s 看不出差别），
// 一分钟以内给一位小数的秒，再长给「分 秒」。
export function formatDurationMS(value: number | undefined | null): string {
  if (value === undefined || value === null || !Number.isFinite(value) || value < 0) {
    return "—";
  }
  if (value < 1000) {
    return `${Math.round(value)}ms`;
  }
  if (value < 60_000) {
    return `${(value / 1000).toFixed(1)}s`;
  }
  const totalSeconds = Math.round(value / 1000);
  return `${Math.floor(totalSeconds / 60)}m ${totalSeconds % 60}s`;
}

export function truncate(text: string | undefined | null, max = 80): string {
  if (!text) {
    return "";
  }
  const chars = Array.from(text);
  if (chars.length <= max) {
    return text;
  }
  return chars.slice(0, max).join("") + "…";
}

/**
 * 坐标轴上限取整：每档按 1、2、2.5、5 × 10ⁿ 取，上限是 ticks 档。82 条的峰值给 100（刻度
 * 0 / 50 / 100），41 条给 50（0 / 25 / 50），而不是拿峰值本身当上限、标出 82 / 41 这种
 * 读不顺的数。档位取整到整数，条数没有小数。
 */
export function niceAxisMax(max: number, ticks = 2): number {
  if (!Number.isFinite(max) || max <= 0) return ticks;
  const raw = max / ticks;
  const magnitude = 10 ** Math.floor(Math.log10(raw));
  const step = [1, 2, 2.5, 5, 10].map((factor) => factor * magnitude).find((candidate) => candidate >= raw) ?? 10 * magnitude;
  return Math.max(ticks, Math.ceil(step) * ticks);
}
