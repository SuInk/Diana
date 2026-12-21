// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

import test from "node:test";
import assert from "node:assert/strict";
import { compactLocale, formatCompactNumber, formatDurationMS, niceAxisMax } from "./format.ts";

test("中文按万/亿收，不足一万照原样给", () => {
  const zh = (value) => formatCompactNumber(value, "zh-CN");
  assert.equal(zh(0), "0");
  assert.equal(zh(999), "999");
  assert.equal(zh(9999), "9,999");
  assert.equal(zh(10_000), "1万");
  assert.equal(zh(412_000), "41.2万");
  assert.equal(zh(1_381_020), "138万");
  assert.equal(zh(99_999_999), "1亿");
  assert.equal(zh(123_316_043), "1.23亿");
  assert.equal(formatCompactNumber(123_316_043, "zh-TW"), "1.23億");
});

test("其他语言按 K/M/B 收，不足一千照原样给", () => {
  const en = (value) => formatCompactNumber(value, "en-US");
  assert.equal(en(999), "999");
  assert.equal(en(12_345), "12.3K");
  assert.equal(en(412_000), "412K");
  assert.equal(en(999_999), "1M");
  assert.equal(en(123_316_043), "123M");
  assert.equal(en(2_500_000_000), "2.5B");
});

test("语言列表里有中文就用中文单位，没有才用 K/M/B", () => {
  assert.equal(compactLocale(["zh-CN", "en"]), "zh-CN");
  assert.equal(compactLocale(["en-US", "zh-TW"]), "zh-TW");
  assert.equal(compactLocale(["es-ES", "en"]), "en-US");
  assert.equal(compactLocale([]), "zh-CN");
});

test("缺值和非数不该把卡片打成 NaN", () => {
  assert.equal(formatCompactNumber(undefined), "0");
  assert.equal(formatCompactNumber(null), "0");
  assert.equal(formatCompactNumber(Number.NaN), "0");
});

test("耗时按量级换单位", () => {
  assert.equal(formatDurationMS(0), "0ms");
  assert.equal(formatDurationMS(742), "742ms");
  assert.equal(formatDurationMS(1000), "1.0s");
  assert.equal(formatDurationMS(51_300), "51.3s");
  assert.equal(formatDurationMS(72_400), "1m 12s");
});

test("缺值和负数给破折号，不写成 0ms", () => {
  assert.equal(formatDurationMS(undefined), "—");
  assert.equal(formatDurationMS(null), "—");
  assert.equal(formatDurationMS(-1), "—");
});

test("坐标轴上限取到 1、2、2.5、5 档的整数，刻度是整数", () => {
  assert.equal(niceAxisMax(82), 100);
  assert.equal(niceAxisMax(41), 50);
  assert.equal(niceAxisMax(100), 100);
  assert.equal(niceAxisMax(7), 10);
  assert.equal(niceAxisMax(3), 4);
  assert.equal(niceAxisMax(1), 2);
  assert.equal(niceAxisMax(0), 2);
  assert.equal(niceAxisMax(5), 6);
  assert.equal(niceAxisMax(1234), 2000);
});
