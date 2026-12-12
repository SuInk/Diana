import assert from "node:assert/strict";
import test from "node:test";

import { setModelRefreshConfirm, shouldConfirmModelRefresh } from "./model-refresh-confirm.ts";

function memoryStorage() {
  const values = new Map();
  return {
    getItem: (key) => values.get(key) ?? null,
    setItem: (key, value) => values.set(key, String(value)),
    removeItem: (key) => values.delete(key),
  };
}

test("model refresh asks first until the user opts out, and can be restored", () => {
  const storage = memoryStorage();
  assert.equal(shouldConfirmModelRefresh(storage), true);
  setModelRefreshConfirm(false, storage);
  assert.equal(shouldConfirmModelRefresh(storage), false);
  setModelRefreshConfirm(true, storage);
  assert.equal(shouldConfirmModelRefresh(storage), true);
});

test("model refresh keeps asking when storage is unavailable", () => {
  assert.equal(shouldConfirmModelRefresh(null), true);
  const broken = { getItem() { throw new Error("denied"); }, setItem() { throw new Error("denied"); }, removeItem() {} };
  setModelRefreshConfirm(false, broken);
  assert.equal(shouldConfirmModelRefresh(broken), true);
});
