import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";
import vm from "node:vm";
import ts from "typescript";

const source = readFileSync(new URL("../views/GroupsView.vue", import.meta.url), "utf8");

test("word cloud requests carry the group's own bot profile", async () => {
  const pick = (name) => source.match(new RegExp(`(?:async )?function ${name}\\([\\s\\S]*?\\n}`))[0];
  const code = ["openWordCloud", "loadWordCloud"].map(pick).join("\n");
  const calls = [];
  const ref = (value) => ({ value });
  const context = vm.createContext({
    botScope: ref(""),
    wordCloudGroupID: ref(""), wordCloudGroupName: ref(""), wordCloudProfileID: ref(""), wordCloudRange: ref("7d"),
    wordCloud: ref(null), wordCloudLoading: ref(false), toastError: (message) => { throw new Error(message); },
    getGroupWordCloud: async (...args) => { calls.push(["wordcloud", ...args]); return { cloud: {} }; }
  });
  vm.runInContext(ts.transpileModule(code, { compilerOptions: { target: ts.ScriptTarget.ES2022 } }).outputText, context);
  // 「全部机器人」视图下 botScope 为空，只能靠群自己的 bot_profile_id 认出它是 Telegram 群。
  context.openWordCloud({ group_id: "-10012345", bot_profile_id: "tg-bot" });
  await new Promise((resolve) => setImmediate(resolve));
  assert.deepEqual(calls, [["wordcloud", "-10012345", "7d", "tg-bot"]]);
  // 群没记机器人时退回当前选中的机器人。
  calls.length = 0;
  context.botScope.value = "qq-bot";
  context.openWordCloud({ group_id: "12345" });
  await new Promise((resolve) => setImmediate(resolve));
  assert.deepEqual(calls, [["wordcloud", "12345", "7d", "qq-bot"]]);
});
