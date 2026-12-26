// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

import test from "node:test";
import assert from "node:assert/strict";
import { localMemoryTime, memoryExpiry } from "./memory-edit.ts";

const now = Date.parse("2026-01-01T00:00:00Z");

test("长期记忆有效期从保存时起计算，取消期限传 null", () => {
  for (const days of [1, 7, 30]) {
    assert.equal(Date.parse(memoryExpiry(String(days), "", now)), now + days * 86400000);
  }
  assert.equal(memoryExpiry("never", "2026-02-01T12:00", now), null);
});

test("编辑记忆保留本地时间及秒数，拦截无效或过去的期限", () => {
  const iso = "2026-06-15T03:25:41.000Z";
  const local = localMemoryTime(iso);
  assert.equal(memoryExpiry("custom", local, now), iso);
  assert.equal(memoryExpiry("custom", local, now, iso), iso);
  for (const value of ["", "invalid", localMemoryTime(new Date(now).toISOString())]) {
    assert.throws(() => memoryExpiry("custom", value, now));
  }
});
