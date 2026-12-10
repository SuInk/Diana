import assert from "node:assert/strict";
import { existsSync, readFileSync } from "node:fs";
import test from "node:test";
import vm from "node:vm";
import ts from "typescript";
import { parse } from "@vue/compiler-sfc";

const source = readFileSync(new URL("../views/AssistantView.vue", import.meta.url), "utf8");
const script = parse(source).descriptor.scriptSetup.content;
const ast = ts.createSourceFile("view.ts", script, ts.ScriptTarget.Latest, true, ts.ScriptKind.TS);
const functionText = name => {
  const fn = ast.statements.find(n => ts.isFunctionDeclaration(n) && n.name?.text === name);
  assert.ok(fn, name);
  return fn.getText(ast);
};
const custom = '[{"pattern":"custom","replace":""}]';
const serverDefault = '[{"pattern":"server-default","replace":""},{"pattern":"a","replace":"b"}]';
function setup(overrides = {}) {
  const context = vm.createContext({
    form: { value: { platform: "telegram", name: "unchanged" } },
    replyFilterRulesDraft: { value: [{ pattern: "custom", replace: "" }] },
    replyFilterResetBusy: { value: false },
    replyFilterTestResult: { value: { result: "old preview" } },
    askConfirm: async () => true,
    getNewBotProfileDefaults: async platform => {
      assert.equal(platform, "telegram");
      return { reply_filter_rules: ["server-default", { pattern: "a", replace: "b" }] };
    },
    toastSuccess() {}, toastError() {}, ...overrides
  });
  for (const name of ["replyFilterDraftFrom", "resetReplyFilterRules"]) {
    vm.runInContext(ts.transpileModule(functionText(name), { compilerOptions: { target: ts.ScriptTarget.ES2022 } }).outputText, context);
  }
  return context;
}
test("restore uses current server defaults, only changes draft and clears preview", async () => {
  const c = setup();
  await c.resetReplyFilterRules();
  assert.equal(JSON.stringify(c.replyFilterRulesDraft.value), serverDefault);
  assert.equal(c.form.value.name, "unchanged");
  assert.equal(c.replyFilterTestResult.value, null);
  assert.equal(c.replyFilterResetBusy.value, false);
});
test("cancel, missing defaults and failed request preserve custom rules", async () => {
  for (const overrides of [
    { askConfirm: async () => false },
    { getNewBotProfileDefaults: async () => ({}) },
    { getNewBotProfileDefaults: async () => { throw Error("offline"); } }
  ]) {
    const c = setup(overrides);
    await c.resetReplyFilterRules();
    assert.equal(JSON.stringify(c.replyFilterRulesDraft.value), custom);
    assert.equal(c.replyFilterResetBusy.value, false);
  }
});
test("late response cannot overwrite another profile or newer edits", async () => {
  for (const change of [c => { c.form.value = { platform: "telegram" }; }, c => { c.replyFilterRulesDraft.value = [{ pattern: "new edit", replace: "" }]; }]) {
    const c = setup();
    c.getNewBotProfileDefaults = async () => { change(c); return { reply_filter_rules: ["server-default"] }; };
    await c.resetReplyFilterRules();
    assert.notEqual(JSON.stringify(c.replyFilterRulesDraft.value), serverDefault);
  }
});
const goDefaultsURL = new URL("../../../model/assistant/reply_filter.go", import.meta.url);
test("demo defaults match Go defaults", { skip: !existsSync(goDefaultsURL) && "frontend-only Docker stage has no Go sources" }, () => {
  const go = readFileSync(goDefaultsURL, "utf8");
  const demo = readFileSync(new URL("../demo/demo.ts", import.meta.url), "utf8");
  const goBlock = go.match(/return \[\]ReplyFilterRule\{([\s\S]*?)\n\t\}/)[1];
  const demoBlock = demo.match(/"\/api\/assistant\/config\/defaults"[\s\S]*?reply_filter_rules: \[([\s\S]*?)\n    \]/)[1];
  const rules = (block) => [...block.matchAll(/`([^`]+)`/g)].map((match) => match[1]);
  assert.deepEqual(rules(demoBlock), rules(goBlock));
});
test("demo split rules match Go defaults", { skip: !existsSync(goDefaultsURL) && "frontend-only Docker stage has no Go sources" }, () => {
  const go = readFileSync(new URL("../../../model/assistant/reply_split_rules.go", import.meta.url), "utf8");
  const demo = readFileSync(new URL("../demo/demo.ts", import.meta.url), "utf8");
  const goBlock = go.match(/func defaultReplySplitRules\(\) \[\]string \{\n\treturn \[\]string\{([\s\S]*?)\n\t\}/)[1];
  const rules = (block) => [...block.matchAll(/`([^`]+)`/g)].map((match) => match[1]);
  const goRules = rules(goBlock);
  for (const line of demo.split("\n").filter((item) => item.includes("reply_split_rules:"))) {
    assert.deepEqual(rules(line), goRules);
  }
});
test("UI hint offers restoring defaults without legacy markup", () => {
  assert.ok(source.includes("点「恢复默认」可找回默认规则"));
  assert.ok(!source.includes("[DIANA_REPLY_SINGLE]"));
});
