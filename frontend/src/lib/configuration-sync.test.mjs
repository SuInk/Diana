import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "node:vm";
import ts from "typescript";
import { effectScope, nextTick } from "vue";
import { botContextLimits, botNumberSettings, maximumModelRequestTimeoutMS, maximumModelRequestTimeoutSeconds, modelRequestTimeoutMilliseconds, modelRequestTimeoutSeconds, configurationKindForMutation, notifyConfigurationChanged, useConfigurationRefresh } from "./configuration-sync.ts";
import { describeServerFailure } from "./gateway-error.ts";

test("bot context fields show and submit numeric defaults while preserving custom limits", () => {
  const defaults = { max_context_tokens: 256000, recent_message_limit: 80 };
  assert.deepEqual(botContextLimits({}), defaults);
  assert.deepEqual(botContextLimits({ max_context_tokens: 0, recent_message_limit: 0 }), defaults);
  assert.deepEqual(botContextLimits({ max_context_tokens: "", recent_message_limit: "" }), defaults);
  const custom = { max_context_tokens: 64000, recent_message_limit: 65 };
  assert.deepEqual(botContextLimits(custom), custom);
  assert.deepEqual(botContextLimits({ ...custom, max_context_tokens: "" }), { ...custom, max_context_tokens: 256000 });
  assert.equal(botContextLimits({ recent_message_limit: 1 }).recent_message_limit, 5);
  assert.equal(botContextLimits({ recent_message_limit: 300 }).recent_message_limit, 200);
});

test("bot integer settings restore defaults for blank inputs and preserve custom values", () => {
  const defaults = {
    max_reply_chars: 3500, send_chunk_interval_ms: 1200, typing_delay_per_char_ms: 100,
    reply_merge_confidence_percent: 75, welcome_llm_cooldown_seconds: 300,
    recall_reply_auto_delete_delay_seconds: 60, agent_box_disk_limit_mb: 5120,
    agent_command_timeout_ms: 10000, history_backfill_message_limit: 1, max_bot_concurrency: 8
  };
  assert.deepEqual(botNumberSettings({}), defaults);
  for (const key of Object.keys(defaults)) {
    for (const value of ["", "  ", 0]) assert.deepEqual(botNumberSettings({ [key]: value }), defaults);
    assert.equal(botNumberSettings({ [key]: "25" })[key], 25);
  }
  assert.throws(() => botNumberSettings({ max_bot_concurrency: 1.5 }), /整数/);
});

const flush = async () => { await nextTick(); await new Promise(resolve => setImmediate(resolve)); };

function apiHarness(fetch) {
  const changes = [];
  const source = readFileSync(new URL("../api.ts", import.meta.url), "utf8");
  const compiled = ts.transpileModule(source, { compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2022 } }).outputText;
  const context = vm.createContext({ exports: {}, fetch, console, AbortController, window: { dispatchEvent() {} }, require: name => {
    if (name === "./lib/scope-transition") return { trackScopeRequest: () => () => {} };
    if (name === "./lib/configuration-sync") return { configurationKindForMutation, notifyConfigurationChanged: kind => changes.push(kind) };
    if (name === "./lib/gateway-error") return { describeServerFailure };
    throw new Error(`unexpected import ${name}`);
  }});
  vm.runInContext(compiled, context);
  return { api: context.exports, changes };
}
const response = (value, status = 200) => new Response(JSON.stringify(value), { status });

test("saved bot and model mutations notify other pages; failed saves and model tests do not", async () => {
  const { api, changes } = apiHarness(async (url) => response({}, url.endsWith("/delete") ? 400 : 200));
  await api.saveBotProfileConfig({ enabled: true });
  await api.createBotProfileConfig({ enabled: true });
  await api.saveAgentBrowser("bot-a", "http://127.0.0.1:9222", 15000, { mode: "disabled" });
  await api.testAgentBrowser("bot-a", "http://127.0.0.1:9222");
  await api.saveConfig({ model: "new-model" });
  await api.importConfigProfiles({ profiles: [] });
  await api.testLLM("hello");
  await assert.rejects(api.deleteConfigProfile("provider"));
  assert.deepEqual(changes, ["bot", "bot", "bot", "llm", "llm"]);
});

test("a pre-save read cannot overwrite the post-save cache or be reused as a new read", async () => {
  let finishOld;
  let reads = 0;
  const { api } = apiHarness(async (_url, init) => {
    if (init.method === "POST") return response({ model: "new" });
    reads++;
    if (reads === 1) return new Promise(resolve => { finishOld = resolve; });
    return response({ model: "new" });
  });
  const oldRead = api.getConfig();
  await api.saveConfig({ model: "new" });
  const freshRead = await api.getConfig();
  assert.equal(freshRead.model, "new");
  finishOld(response({ model: "old" }));
  assert.equal((await oldRead).model, "new");
  assert.equal((await api.getConfig()).model, "new");
  assert.equal(reads, 2);
});

test("cached page subscriptions refresh after changes, serialize updates, and stop on disposal", async () => {
  const scope = effectScope();
  let calls = 0;
  let finish;
  scope.run(() => useConfigurationRefresh(["llm"], async () => {
    calls++;
    if (calls === 1) await new Promise(resolve => { finish = resolve; });
  }));
  notifyConfigurationChanged("bot");
  await flush();
  assert.equal(calls, 0);
  notifyConfigurationChanged("llm");
  await flush();
  assert.equal(calls, 1);
  notifyConfigurationChanged("llm");
  await flush();
  assert.equal(calls, 1);
  finish();
  await flush();
  assert.equal(calls, 2);
  scope.stop();
  notifyConfigurationChanged("llm");
  await flush();
  assert.equal(calls, 2);
});

test("search provider writes refresh search lists and encode custom IDs", async () => {
  const calls = [];
  const { api, changes } = apiHarness(async (url, init) => { calls.push([url, init.method]); return response({ providers: [], default_assignment: { provider_ids: [] } }); });
  await api.getSearchProviders();
  await api.saveSearchProvider({ id: '', name: 'Custom', type: 'search_mcp', url: 'https://example.org/mcp', tool: 'lookup' });
  await api.testSearchProvider({ id: '', name: 'Draft', type: 'http', url: 'https://example.org/search' }, 'Diana');
  await api.deleteSearchProvider('custom & test');
  assert.deepEqual(changes, ['search', 'search']);
  assert.equal(calls[0][0], '/api/assistant/search-providers');
  assert.equal(calls[2][0], '/api/assistant/search-providers/test');
  assert.equal(calls[3][0], '/api/assistant/search-providers/custom%20%26%20test');
});

test("global search uses bare assignment contract and only successful PUT notifies", async () => {
  const calls = [];
  const assignment = { provider_ids: ["browser"], disabled: true };
  const { api, changes } = apiHarness(async (url, init) => { calls.push([url, init.method, init.body]); return response(assignment, calls.length === 3 ? 400 : 200); });
  assert.equal(JSON.stringify(await api.getSearchAssignment()), JSON.stringify(assignment));
  assert.equal(JSON.stringify(await api.saveSearchAssignment(assignment)), JSON.stringify(assignment));
  await assert.rejects(api.saveSearchAssignment(assignment));
  assert.deepEqual(calls[1], ["/api/assistant/search-assignment", "PUT", JSON.stringify(assignment)]);
  assert.deepEqual(changes, ["search"]);
});

test("model attempt timeout uses seconds without changing the independent legacy timeout", async () => {
  assert.equal(modelRequestTimeoutSeconds(), 0);
  for (const milliseconds of [0, 1, 1001, 45000, maximumModelRequestTimeoutMS]) {
    assert.equal(modelRequestTimeoutMilliseconds(modelRequestTimeoutSeconds(milliseconds)), milliseconds);
  }
  assert.equal(modelRequestTimeoutMilliseconds(""), 0);
  assert.equal(modelRequestTimeoutMilliseconds("1.001"), 1001);
  for (const value of [-1, Infinity, NaN, "bad", 0.0001, 1.00001, maximumModelRequestTimeoutSeconds + 1]) {
    assert.throws(() => modelRequestTimeoutMilliseconds(value), /单次模型请求超时/);
  }
  const stored = new Map();
  const { api, changes } = apiHarness(async (_url, init) => {
    const payload = JSON.parse(init.body);
    stored.set(payload.id, payload);
    return response(payload);
  });
  for (const [id, seconds] of [["bot-a", 45], ["bot-b", 0]]) {
    const saved = await api.saveBotProfileConfig({ id, model_request_timeout_ms: modelRequestTimeoutMilliseconds(seconds), request_timeout_ms: 180000 });
    assert.equal(modelRequestTimeoutSeconds(saved.model_request_timeout_ms), seconds);
    assert.equal(saved.request_timeout_ms, 180000);
  }
  assert.equal(stored.get("bot-a").model_request_timeout_ms, 45000);
  assert.equal(stored.get("bot-b").model_request_timeout_ms, 0);
  assert.deepEqual(changes, ["bot", "bot"]);
});

test("bot save preserves legacy search fields without enforcing obsolete routing validation", async () => {
  let payload;
  const legacy = { provider_ids: [], max_results: 99, disabled: false };
  const { api } = apiHarness(async (_url, init) => { payload = JSON.parse(init.body); return response(payload); });
  const saved = await api.saveBotProfileConfig({ id: "bot-a", name: "changed", web_search: legacy });
  assert.deepEqual(payload.web_search, legacy);
  assert.equal(JSON.stringify(saved.web_search), JSON.stringify(legacy));
  const source = readFileSync(new URL("../views/AssistantView.vue", import.meta.url), "utf8");
  assert.doesNotMatch(source, /current\.web_search(?!_override)|form\.web_search(?!_override)|model-purpose-search/);
  assert.match(source, /<SearchRoutingPanel :model-value="form\.web_search_override"/);
  assert.match(source, /\.\.\.current,/);
});

test("bot consent updates model assignments without refreshing on login status", () => {
  const path = "/api/assistant/admin-chat/chatgpt/";
  assert.equal(configurationKindForMutation(path + "enable"), "llm");
  assert.equal(configurationKindForMutation(path + "disable"), "llm");
  assert.equal(configurationKindForMutation(path + "status"), undefined);
});
