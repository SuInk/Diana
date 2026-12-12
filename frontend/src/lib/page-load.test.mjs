import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";
import vm from "node:vm";
import ts from "typescript";
import * as vue from "vue";
const { createRenderer, defineAsyncComponent, h, nextTick } = vue;
const compile = source => ts.transpileModule(source, { compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2022 } }).outputText;

test("stale resources reload once and share the backend cooldown; blocked storage prevents loops", () => {
  const storage = new Map(), listeners = {};
  let reloads = 0;
  const window = { sessionStorage: { getItem: k => storage.get(k), setItem: (k,v) => storage.set(k,v) },
    addEventListener: (name, fn) => { listeners[name] = fn; }, location: { reload: () => reloads++ } };
  const backend = vm.createContext({ exports: {}, window });
  vm.runInContext(compile(readFileSync(new URL("./backendState.ts", import.meta.url), "utf8")), backend);
  const recovery = vm.createContext({ exports: {}, window, require: () => backend.exports });
  vm.runInContext(compile(readFileSync(new URL("./page-load.ts", import.meta.url), "utf8")), recovery);
  recovery.exports.setupPageLoadRecovery();
  listeners["vite:preloadError"](); listeners["vite:preloadError"]();
  assert.equal(reloads, 1);
  assert.equal(backend.exports.autoReloadAllowed(), false);
  window.sessionStorage.getItem = () => { throw new Error("storage blocked"); };
  listeners["vite:preloadError"]();
  assert.equal(reloads, 1);
});
const node = text => ({ text, children: [], parent: null });
function remove(n) { if (n.parent) { n.parent.children.splice(n.parent.children.indexOf(n), 1); n.parent = null; } }
const renderer = createRenderer({
  createElement: node, createText: node, createComment: node,
  setText: (n, text) => { n.text = text; }, setElementText: (n, text) => { n.text = text; },
  parentNode: n => n.parent, nextSibling: () => null, patchProp() {}, remove,
  insert(n, parent) { remove(n); n.parent = parent; parent.children.push(n); }
});
const flush = async () => { await new Promise(resolve => setImmediate(resolve)); await nextTick(); };
test("page timeout and rejection replace skeleton; late success recovers", async t => {
  t.mock.timers.enable({ apis: ["setTimeout"] });
  const source = readFileSync(new URL("../App.vue", import.meta.url), "utf8");
  const lazy = source.match(/function lazyView\([\s\S]*?\n}/)[0];
  const context = vm.createContext({ exports: {}, defineAsyncComponent,
    ViewSkeleton: { render: () => h("div", "skeleton") }, ViewLoadError: { render: () => h("div", "error") } });
  vm.runInContext(compile(`${lazy}\nexport { lazyView };`), context);
  let resolve;
  const root = node("root");
  const app = renderer.createApp(context.exports.lazyView(() => new Promise(r => { resolve = r; })));
  app.config.errorHandler = () => {};
  app.mount(root); await flush();
  t.mock.timers.tick(120); await nextTick();
  assert.equal(root.children[0].text, "skeleton");
  t.mock.timers.tick(30_000); await nextTick();
  assert.equal(root.children[0].text, "error");
  resolve({ __esModule: true, default: { render: () => h("div", "records") } }); await flush(); await flush();
  assert.equal(root.children[0].text, "records");
  app.unmount();
  const failed = renderer.createApp(context.exports.lazyView(() => Promise.reject(new Error("missing chunk"))));
  failed.config.errorHandler = () => {};
  failed.mount(root); await flush();
  assert.equal(root.children[0].text, "error");
  failed.unmount();
});

test("记忆账本点人名，首次异步挂载和缓存恢复都按该条记录所属机器人打开详情", async t => {
  const currentView = vue.ref("ledger"), botScope = vue.ref("");
  const calls = [];
  let query, people;
  const router = {
    currentView,
    navigate(view, params) {
      currentView.value = view;
      query = new URLSearchParams(params);
    },
    viewQuery: () => query
  };
  const ledger = readFileSync(new URL("../views/LedgerView.vue", import.meta.url), "utf8");
  const { openPerson } = vm.runInNewContext(compile(ledger.match(/function openPerson\([\s\S]*?\n}/)[0]) + "\n({ openPerson })", { ...router, botScope });
  const users = readFileSync(new URL("../views/UsersView.vue", import.meta.url), "utf8");
  const setup = compile(users.match(/<script setup lang="ts">([\s\S]*?)<\/script>/)[1] + "\nexport { closeDetail, detail, selected };");
  const api = {
    listAssistantUsers: async () => ({ users: [], total: 0 }),
    listIdentityLinks: async () => ({ people: [] }),
    async getAssistantUser(user_id, bot_profile_id) {
      calls.push([user_id, bot_profile_id]);
      return { profile: { user_id, bot_profile_id } };
    }
  };
  const modules = { vue, "../router": router, "../lib/bot-scope": { botScope }, "../api": api };
  const UsersView = {
    setup() {
      people = {};
      vm.runInNewContext(setup, { exports: people, require: name => modules[name] ?? {} });
      return () => h("div", people.detail.value?.profile.user_id ?? "");
    }
  };
  // 和 App.vue 一样，KeepAlive 中的异步记忆页再挂人员页，不能手动调用激活回调代替首次挂载。
  const memory = defineAsyncComponent(async () => ({ render: () => h(UsersView) }));
  const ledgerView = { render: () => h("div", "ledger") };
  const app = renderer.createApp({ render: () => h(vue.KeepAlive, null, {
    default: () => h(currentView.value === "users" ? memory : ledgerView, { key: currentView.value })
  }) });
  const root = node("root");
  app.mount(root);
  t.after(() => app.unmount());

  openPerson("12345", "tg");
  await flush();
  assert.equal(root.children[0].text, "12345");
  people.closeDetail();
  router.navigate("ledger");
  await flush();
  botScope.value = "qq";
  openPerson("98765");
  await flush();
  assert.equal(root.children[0].text, "98765");
  router.navigate("ledger");
  await flush();
  assert.equal(people.selected.value, null);
  openPerson("98765", "tg");
  await flush();
  assert.equal(people.detail.value?.profile.bot_profile_id, "tg");
  assert.deepEqual(calls, [["12345", "tg"], ["98765", "qq"], ["98765", "tg"]]);
});
