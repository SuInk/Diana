import assert from "node:assert/strict";
import test from "node:test";
import { changeEnd, createTextHistory, recordText, redoText, TYPING_MERGE_MS, undoText } from "./text-history.ts";

test("continuous typing merges into one step, a pause starts another", () => {
  const history = createTextHistory("a");
  recordText(history, "ab", 1000);
  recordText(history, "abc", 1100);
  recordText(history, "abcd", 1100 + TYPING_MERGE_MS);
  assert.equal(undoText(history), "abc");
  assert.equal(undoText(history), "a");
  assert.equal(undoText(history), null);
  assert.equal(redoText(history), "abc");
  assert.equal(redoText(history), "abcd");
  assert.equal(redoText(history), null);
});

test("whole-text replacement is its own step between typing", () => {
  const history = createTextHistory("a");
  recordText(history, "ab", 1000);
  recordText(history, "模板");
  recordText(history, "模板x", 1001);
  assert.equal(undoText(history), "模板");
  assert.equal(undoText(history), "ab");
  assert.equal(undoText(history), "a");
});

test("editing after undo drops redo and starts a new step", () => {
  const history = createTextHistory("a");
  recordText(history, "ab", 1000);
  undoText(history);
  recordText(history, "ac", 1001);
  assert.equal(redoText(history), null);
  assert.equal(undoText(history), "a");
});

test("unchanged text records nothing", () => {
  const history = createTextHistory("a");
  recordText(history, "a", 1000);
  assert.equal(undoText(history), null);
});

test("changeEnd points at the end of the edited region", () => {
  assert.equal(changeEnd("头中尾", "头新的尾"), 3);
  assert.equal(changeEnd("头新的尾", "头尾"), 1);
  assert.equal(changeEnd("aa", "aaa"), 3);
});
