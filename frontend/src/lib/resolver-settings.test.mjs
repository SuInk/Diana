import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";
import vm from "node:vm";
import ts from "typescript";
import { parse } from "@vue/compiler-sfc";
import { computed, ref, watch } from "vue";
import { createResolverCredentialChecks, groupResolverSettings, resolverCheckLabel, unconfiguredResolverLogin } from "./resolver-credentials.ts";
import { pluginSettingsForm, pluginSettingsPayload } from "./plugin-settings.ts";

const source = readFileSync(new URL("../views/PluginsView.vue", import.meta.url), "utf8");
const script = parse(source).descriptor.scriptSetup.content;
const ast = ts.createSourceFile("view.ts", script, ts.ScriptTarget.Latest, true, ts.ScriptKind.TS);
function runFunction(name, context, sourceAST = ast) {
  const declaration = sourceAST.statements.find((node) => ts.isFunctionDeclaration(node) && node.name?.text === name);
  assert.ok(declaration, `missing ${name}`);
  const text = declaration.getText(sourceAST).replace(/^export /, "");
  vm.runInContext(ts.transpileModule(text, { compilerOptions: { target: ts.ScriptTarget.ES2022 } }).outputText, context);
}
const key = "bili_sessdata";
function editor() {
  const plugin = { manifest: { id: "official.nonebot-plugin-resolver-go", name: "链接解析", settings: [{ key, type: "string", secret: true, default: "" }, { key: "enabled_platforms", type: "multi_select", default: ["bilibili"] }] }, settings: { [key]: "" }, secrets_configured: { [key]: true } };
  const checks = [];
  const saves = [];
  const notices = [];
  const target = ref(null), form = ref({}), clears = ref([]);
  const context = vm.createContext({
    resolverCheckLabel, unconfiguredResolverLogin, pluginSettingsForm, pluginSettingsPayload, Error, Element: class Element { constructor(selector) { this.selector = selector; } closest(selectors) { return selectors.split(", ").includes(this.selector); } },
    document: new EventTarget(), window: new EventTarget(), settingsPointerTarget: null,
    settingsTarget: target, settingsForm: form, clearSecrets: clears,
    editingResolverPlatform: ref(""), resolverCookieEditor: ref(null),
    settingsSpecs: computed(() => target.value?.manifest.settings ?? []),
    repositoryPublishSpecs: ref([]), repositoryPublishTarget: ref(null), repositoryPublishForm: ref({}),
    isGitHubSettings: ref(false), repositoryWatchRef: ref(null), rssWatchRef: ref(null), credentialEditor: ref(null),
    credentialTokenDrafts: ref({}), savingSettings: ref(false), savingSubscription: ref(false),
    openedSnapshot: ref(""), githubSettingsTab: ref(""), stickerSettingsTab: ref(""),
    plugins: ref([plugin]), repositoryPublishPluginID: "publish", repositoryWatchPluginID: "watch",
    botScope: ref("synthetic-bot"), viewQuery: () => new URLSearchParams(), navigate() {},
    askConfirm: async () => true, upsert() {},
    toastSuccess: (message) => notices.push(["success", message]), toastError: (message) => notices.push(["error", message]),
    updatePluginSettings: (id, settings, clearSecrets) => new Promise((resolve, reject) => saves.push({ id, settings, clearSecrets, resolve, reject })),
  });
  context.isResolverSettings = computed(() => target.value?.manifest.id === "official.nonebot-plugin-resolver-go");
  context.resolverGroups = computed(() => groupResolverSettings(context.settingsSpecs.value));
  context.activeSettingsForm = computed(() => form.value);
  context.settingsBusy = computed(() => context.savingSettings.value || context.savingSubscription.value);
  for (const name of ["secretConfigured", "resolverInput", "toggleResolverPlatform", "resolverRowStatus"]) runFunction(name, context);
  context.resolverChecks = createResolverCredentialChecks({ input: context.resolverInput, request: (key, signal) => new Promise((resolve, reject) => checks.push({ key, signal, resolve, reject })) });
  for (const name of ["settingsSnapshot", "settingsDirty", "openSettings", "toggleClearSecret", "discardSettings", "closeSettings", "resetSettings", "buildSettingsPayload", "persistSettings", "saveSettings", "clearSettingsPointerTarget", "onSettingsPointerDown", "onResolverBlur"]) runFunction(name, context);
  context.openSettings(plugin);
  return { context, checks, saves, notices, plugin };
}
const tick = () => Promise.resolve();
const result = { key, state: "valid", configured: true, label: "B站", message: "synthetic success" };

test("bulk detection includes YouTube and reuses an automatic native check already in flight", async () => {
  const { context: c, checks, saves } = editor();
  runFunction("testAllResolverCredentials", c);
  let youtubeChecks = 0;
  c.resolverCookieEditor.value = { testLogin: async () => { youtubeChecks++; }, hasUnsavedChanges: () => false };
  const pending = c.testAllResolverCredentials();
  await tick();
  assert.equal(checks.length, 1);
  assert.equal(youtubeChecks, 1);
  checks[0].resolve(result);
  await pending;
  const again = c.testAllResolverCredentials();
  await tick();
  assert.equal(checks.length, 2);
  checks[1].resolve(result);
  await again;
  assert.equal(saves.length, 0);
  assert.equal(c.settingsDirty(), false);
  c.resolverChecks.dispose();
});

test("YouTube detection skips empty content and overlapping requests", async () => {
  const component = parse(readFileSync(new URL("../components/ResolverCookieEditor.vue", import.meta.url), "utf8")).descriptor.scriptSetup.content;
  const componentAST = ts.createSourceFile("cookie.ts", component, ts.ScriptTarget.Latest, true, ts.ScriptKind.TS);
  let requests = 0, finish;
  const c = vm.createContext({ disposed: false, busy: ref(false), loaded: ref(true), hasYouTube: ref(false), props: {}, content: ref("synthetic"), loginState: ref(""), account: ref(""), message: ref(""),
    testResolverCookieLogin: () => { requests++; return new Promise(resolve => { finish = resolve; }); } });
  runFunction("testLogin", c, componentAST);
  await c.testLogin();
  assert.equal(requests, 0);
  c.hasYouTube.value = true;
  const pending = c.testLogin();
  await c.testLogin();
  assert.equal(requests, 1);
  assert.equal(c.loginState.value, "checking");
  finish({ state: "valid", account: "@channel", message: "synthetic" });
  await pending;
  assert.equal(c.loginState.value, "valid");
  assert.equal(c.account.value, "@channel");
  assert.equal(c.busy.value, false);
});

test("each real opening checks configured cookies once, even with platforms disabled, but skips empty credentials and files", async () => {
  const { context: c, checks, plugin: initial } = editor();
  c.discardSettings();
  const plugin = {
    ...initial,
    manifest: { ...initial.manifest, settings: [
      ...initial.manifest.settings,
      { key: "douyin_cookie", type: "string", secret: true, default: "" },
      { key: "xhs_cookie", type: "string", secret: true, default: "" },
      { key: "ytdlp_cookies_path", type: "string", default: "" },
    ] },
    settings: { ...initial.settings, enabled_platforms: [], ytdlp_cookies_path: "synthetic-cookies.txt" },
    secrets_configured: { ...initial.secrets_configured, douyin_cookie: true },
  };
  c.openSettings(plugin);
  const first = c.resolverChecks.test(key);
  await tick();
  assert.deepEqual(checks.map((check) => check.key), [key, "douyin_cookie"]);
  assert.equal(c.settingsForm.value[key], "");
  assert.equal(c.settingsDirty(), false);
  checks[0].resolve(result);
  checks[1].resolve({ ...result, key: "douyin_cookie" });
  await first;
  c.onResolverBlur(key, { relatedTarget: null });
  await tick();
  assert.equal(checks.length, 2);
  c.discardSettings();
  c.openSettings(plugin);
  await tick();
  assert.deepEqual(checks.map((check) => check.key), [key, "douyin_cookie", key, "douyin_cookie"]);
  c.discardSettings();
  assert.equal(checks[2].signal.aborted, true);
  assert.equal(checks[3].signal.aborted, true);
  c.openSettings({ ...plugin, secrets_configured: {} });
  await tick();
  assert.equal(checks.length, 4);
  c.openSettings({ ...plugin, manifest: { ...plugin.manifest, id: "other-plugin" } });
  await tick();
  assert.equal(checks.length, 4);
  c.resolverChecks.dispose();
});

test("clearing another credential preserves both pending checks and completed results", async () => {
  const { context: c, checks } = editor();
  const pending = c.resolverChecks.test(key);
  await tick();
  c.toggleClearSecret("xhs_cookie");
  assert.equal(checks[0].signal.aborted, false);
  assert.equal(c.resolverChecks.states[key].phase, "checking");
  assert.equal(c.resolverChecks.test(key), pending);
  checks[0].resolve(result);
  await pending;
  c.toggleClearSecret("xhs_cookie");
  assert.equal(c.resolverChecks.states[key].phase, "done");
  assert.equal(c.resolverChecks.states[key].check.state, "valid");
  c.settingsForm.value.enabled_platforms = [];
  assert.equal(c.resolverChecks.states[key].phase, "done");
  c.toggleClearSecret(key);
  assert.equal(c.resolverChecks.states[key].phase, "pending");
  c.resolverChecks.dispose();
});

test("controller resume after a cancelled close does not start another automatic round", async () => {
  const { context: c, checks } = editor();
  await tick();
  assert.equal(checks.length, 1);
  c.settingsForm.value.enabled_platforms = [];
  c.askConfirm = async () => false;
  await c.closeSettings();
  await tick();
  assert.equal(checks[0].signal.aborted, true);
  assert.equal(checks.length, 1);
  c.resolverChecks.dispose();
});

test("cancelled close and reset preserve completed checks and untouched draft blur eligibility", async () => {
  for (const action of ["closeSettings", "resetSettings"]) {
    const { context: c, checks } = editor();
    const completed = c.resolverChecks.test(key);
    await tick();
    checks[0].resolve(result);
    await completed;
    c.settingsForm.value.xhs_cookie = "synthetic-unchecked-draft";
    c.askConfirm = async () => false;
    await c[action]();
    assert.equal(c.resolverChecks.states[key].phase, "done");
    assert.equal(c.resolverChecks.states[key].check.state, "valid");
    assert.equal(c.settingsForm.value.xhs_cookie, "synthetic-unchecked-draft");
    c.onResolverBlur("xhs_cookie", { relatedTarget: null });
    const pending = c.resolverChecks.test("xhs_cookie");
    await tick();
    assert.deepEqual(checks.map(check => check.key), [key, "xhs_cookie"]);
    checks[1].resolve({ ...result, key: "xhs_cookie" });
    await pending;
    c.resolverChecks.dispose();
  }
});

test("cancelled confirmations abort in-flight probes and allow one resumed draft blur", async () => {
  for (const action of ["closeSettings", "resetSettings"]) {
    const { context: c, checks } = editor();
    c.settingsForm.value[key] = "synthetic-draft";
    const old = c.resolverChecks.test(key, "blur");
    await tick();
    let answer;
    c.askConfirm = () => new Promise(resolve => { answer = resolve; });
    const confirming = c[action]();
    assert.equal(checks[0].signal.aborted, true);
    await c.resolverChecks.test(key, "blur");
    assert.equal(checks.length, 1);
    answer(false);
    await confirming;
    const resumed = c.resolverChecks.test(key, "blur");
    await tick();
    assert.equal(checks.length, 2);
    checks[0].resolve({ ...result, state: "invalid" });
    await old;
    assert.equal(c.resolverChecks.states[key].phase, "checking");
    checks[1].resolve(result);
    await resumed;
    await c.resolverChecks.test(key, "blur");
    assert.equal(checks.length, 2);
    c.resolverChecks.dispose();
  }
});

test("actual settings handlers keep failed save draft and close/abort only after successful save", async () => {
  const { context: c, checks, saves, notices } = editor();
  c.settingsForm.value[key] = "synthetic-draft";
  const checking = c.resolverChecks.test(key);
  await tick();
  const failedSave = c.saveSettings();
  assert.equal(saves.length, 1);
  assert.equal(saves[0].settings[key], "synthetic-draft");
  saves[0].reject(new Error("synthetic save error"));
  await failedSave;
  assert.equal(c.savingSettings.value, false);
  assert.ok(c.settingsTarget.value);
  assert.equal(c.settingsForm.value[key], "synthetic-draft");
  assert.equal(notices[0][0], "error");
  const saved = c.saveSettings();
  saves[1].resolve({ ...c.settingsTarget.value, settings: {} });
  await saved;
  assert.equal(c.settingsTarget.value, null);
  assert.equal(checks[0].signal.aborted, true);
  checks[0].resolve(result);
  await checking;
  assert.equal(c.resolverChecks.states[key].check, undefined);
  c.resolverChecks.dispose();
});

test("cancel aborts before confirmation, a rejected discard can retry, and reopening rejects old responses", async () => {
  const { context: c, checks, plugin } = editor();
  c.settingsForm.value[key] = "synthetic-draft";
  const old = c.resolverChecks.test(key);
  await tick();
  let answer;
  c.askConfirm = () => new Promise((resolve) => { answer = resolve; });
  const close = c.closeSettings();
  assert.equal(checks[0].signal.aborted, true);
  answer(false);
  await close;
  assert.ok(c.settingsTarget.value);
  assert.equal(c.settingsForm.value[key], "synthetic-draft");
  const retry = c.resolverChecks.test(key);
  await tick();
  checks[0].resolve(result);
  await old;
  assert.equal(c.resolverChecks.states[key].phase, "checking");
  c.discardSettings();
  c.openSettings(plugin);
  checks[1].resolve(result);
  await retry;
  assert.equal(c.resolverChecks.states[key].phase, "checking");
  assert.equal(c.resolverChecks.states[key].check, undefined);
  assert.equal(checks.length, 3);
  c.resolverChecks.dispose();
});

test("actual clear, undo and defaults retain blank-reuse and explicit-clear payload semantics", async () => {
  const { context: c, checks, saves } = editor();
  c.settingsForm.value[key] = "synthetic-draft";
  const pending = c.resolverChecks.test(key);
  await tick();
  c.toggleClearSecret(key);
  assert.equal(checks[0].signal.aborted, true);
  assert.equal(c.settingsForm.value[key], "");
  assert.ok(c.clearSecrets.value.includes(key));
  await c.resolverChecks.test(key);
  assert.equal(checks.length, 1);
  c.toggleClearSecret(key);
  assert.equal(c.clearSecrets.value.length, 0);
  assert.equal(c.buildSettingsPayload()[key], undefined);
  await c.resetSettings();
  assert.ok(c.clearSecrets.value.includes(key));
  const save = c.saveSettings();
  assert.equal(saves[0].settings[key], undefined);
  assert.ok(saves[0].clearSecrets.includes(key));
  saves[0].reject(new Error("synthetic failure"));
  await save;
  checks[0].resolve(result);
  await pending;
  assert.equal(c.resolverChecks.states[key].check, undefined);
  c.resolverChecks.dispose();
});

test("blur does not test before destructive or manual actions, but ordinary blur tests once", async () => {
  const { context: c, checks } = editor();
  c.settingsForm.value[key] = "synthetic-draft";
  for (const selector of ["[data-secret-clear]", "[data-settings-action]", ".modal-header button", `[data-resolver-test="${key}"]`]) {
    c.onResolverBlur(key, { relatedTarget: new c.Element(selector) });
  }
  await tick();
  assert.equal(checks.length, 0);
  c.onResolverBlur(key, { relatedTarget: null });
  const request = c.resolverChecks.test(key);
  await tick();
  assert.equal(checks.length, 1);
  checks[0].resolve(result);
  await request;
  c.resolverChecks.dispose();
});

test("pointer capture suppresses Safari null-target blur only until pointer release or cancellation", async () => {
  assert.match(source, /@pointerdown="onSettingsPointerDown"/);
  const modal = readFileSync(new URL("../components/Modal.vue", import.meta.url), "utf8");
  assert.match(modal, /@pointerdown\.capture="emit\('pointerdown', \$event\)"/);
  for (const end of ["pointerup", "pointercancel", "window-blur"]) {
    for (const selector of ["[data-secret-clear]", "[data-settings-action]", ".modal-header button", `[data-resolver-test="${key}"]`]) {
      const { context: c, checks } = editor();
      c.settingsForm.value[key] = "synthetic-draft";
      c.onSettingsPointerDown({ target: new c.Element(selector) });
      c.onResolverBlur(key, { relatedTarget: null });
      await tick();
      assert.equal(checks.length, 0, `${selector}: blur before click dispatched a request`);
      if (end === "window-blur") c.window.dispatchEvent(new Event("blur"));
      else c.document.dispatchEvent(new Event(end));
      assert.equal(c.settingsPointerTarget, null);
      c.onResolverBlur(key, { relatedTarget: null });
      const pending = c.resolverChecks.test(key);
      await tick();
      assert.equal(checks.length, 1, `${end}: stale target suppressed ordinary blur`);
      checks[0].resolve(result);
      await pending;
      c.resolverChecks.dispose();
    }
  }
});

test("actual scope watcher and KeepAlive/unmount hooks synchronously abort pending checks", async () => {
  for (const action of ["scope", "deactivate", "unmount"]) {
    const { context: c, checks } = editor();
    const callbacks = {};
    const stops = [];
    Object.assign(c, {
      watch: (...args) => { const stop = watch(...args); stops.push(stop); return stop; },
      onDeactivated: (callback) => { callbacks.deactivate = callback; },
      onBeforeUnmount: (callback) => { callbacks.unmount = callback; },
      permissionsTarget: ref(null), commandsTarget: ref(null), dependenciesTarget: ref(null), exceptionsTarget: ref(null), reload: async () => {},
    });
    for (const statement of ast.statements) {
      const text = statement.getText(ast);
      if (text.startsWith("watch(botScope,") || text.startsWith("onDeactivated(") || text.startsWith("onBeforeUnmount(")) {
        vm.runInContext(ts.transpileModule(text, { compilerOptions: { target: ts.ScriptTarget.ES2022 } }).outputText, c);
      }
    }
    c.settingsForm.value[key] = "synthetic-draft";
    const pending = c.resolverChecks.test(key);
    await tick();
    if (action === "scope") {
      c.botScope.value = "synthetic-other";
      assert.equal(c.settingsTarget.value, null);
    } else callbacks[action]();
    assert.equal(checks[0].signal.aborted, true);
    checks[0].resolve(result);
    await pending;
    assert.equal(c.resolverChecks.states[key].check, undefined);
    stops.forEach((stop) => stop());
    c.resolverChecks.dispose();
  }
});

test("resolver API preserves all-item compatibility, encodes selection and forwards AbortSignal", async () => {
  const api = readFileSync(new URL("../api.ts", import.meta.url), "utf8");
  const apiAST = ts.createSourceFile("api.ts", api, ts.ScriptTarget.Latest, true, ts.ScriptKind.TS);
  const calls = [];
  const context = vm.createContext({ requestJSON: async (url, init) => { calls.push({ url, init }); return { credentials: [] }; } });
  runFunction("testResolverCredentials", context, apiAST);
  await context.testResolverCredentials({}, []);
  assert.equal(calls[0].url, "/api/assistant/plugins/resolver/test?profile=");
  const controller = new AbortController();
  await context.testResolverCredentials({ [key]: "synthetic-draft" }, ["douyin_cookie"], "synthetic bot", { credentialKey: key, signal: controller.signal });
  assert.equal(calls[1].url, `/api/assistant/plugins/resolver/test?profile=synthetic%20bot&credential_key=${key}`);
  assert.equal(calls[1].init.signal, controller.signal);
  assert.deepEqual(JSON.parse(calls[1].init.body), { settings: { [key]: "synthetic-draft" }, clear_secrets: ["douyin_cookie"] });
});


test("cookie draft prevents silent close and failed cookie save keeps all settings open", async () => {
  const { context: c, saves, notices } = editor();
  c.resolverCookieEditor.value = { hasUnsavedChanges: () => true, saveDraft: async () => { throw new Error("invalid cookie format"); } };
  assert.equal(c.settingsDirty(), true);
  await c.saveSettings();
  assert.equal(saves.length, 0);
  assert.ok(c.settingsTarget.value);
  assert.match(notices.at(-1)[1], /invalid cookie format/);
  c.resolverChecks.dispose();
});

test("unified save includes managed path and reports partial settings failure accurately", async () => {
  const { context: c, saves, notices, plugin } = editor();
  plugin.manifest.settings.push({ key: "ytdlp_cookies_path", type: "string", default: "" });
  c.openSettings(plugin);
  c.resolverCookieEditor.value = { hasUnsavedChanges: () => true, saveDraft: async () => { c.settingsForm.value.ytdlp_cookies_path = "/preview/resolver-cookies.txt"; return true; } };
  const pending = c.saveSettings();
  await tick();
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(saves[0].settings.ytdlp_cookies_path, "/preview/resolver-cookies.txt");
  saves[0].reject(new Error("offline"));
  await pending;
  assert.match(notices.at(-1)[1], /Cookie 文件已保存，但其他设置未保存/);
  assert.ok(c.settingsTarget.value);
  c.resolverChecks.dispose();
});


test("platform checkbox changes only parsing selection and preserves credential drafts", () => {
  const { context: c } = editor();
  c.settingsForm.value.bili_sessdata = "synthetic-draft";
  c.toggleResolverPlatform("bilibili", { target: { checked: false } });
  assert.deepEqual([...c.settingsForm.value.enabled_platforms], []);
  assert.equal(c.settingsForm.value.bili_sessdata, "synthetic-draft");
  c.toggleResolverPlatform("bilibili", { target: { checked: true } });
  c.toggleResolverPlatform("bilibili", { target: { checked: true } });
  assert.deepEqual([...c.settingsForm.value.enabled_platforms], ["bilibili"]);
  assert.equal(c.clearSecrets.value.length, 0);
  c.resolverChecks.dispose();
});


test("credential row colors reflect health and never keep success on an untested draft", () => {
  const { context: c } = editor();
  const state = c.resolverChecks.states[key];
  for (const [status, color] of [["valid", "ok"], ["invalid", "warn"], ["error", "warn"], ["unverified", "warn"]]) {
    state.phase = "done";
    state.check = { ...result, state: status };
    assert.equal(c.resolverRowStatus(key).color, color);
  }
  state.phase = "failed";
  assert.equal(c.resolverRowStatus(key).color, "warn");
  state.phase = "checking";
  assert.equal(c.resolverRowStatus(key).color, "warn");
  state.phase = "pending";
  assert.equal(c.resolverRowStatus(key).color, "");
  c.resolverChecks.dispose();
});

test("login details show the verified name only for the current draft", async () => {
  const { context: c, checks } = editor();
  await tick();
  checks[0].resolve({ ...result, account: "  测试账号  " });
  await c.resolverChecks.test(key);
  assert.equal(c.resolverRowStatus(key).account, "测试账号");
  c.settingsForm.value[key] = "replacement";
  assert.equal(c.resolverRowStatus(key).account, undefined);
  c.resolverChecks.dispose();
});

test("enabled Zhihu without a cookie stays gray and a verified draft is marked unsaved", async () => {
  const { context: c, checks, saves, plugin } = editor();
  const zhihu = "zhihu_cookie";
  plugin.manifest.settings.push({ key: zhihu, type: "string", secret: true, default: "" });
  plugin.settings.enabled_platforms = ["zhihu"];
  c.openSettings(plugin);
  await tick();
  assert.equal(checks.some(check => check.key === zhihu), false);
  assert.equal(c.resolverRowStatus(zhihu).label, "未配置");
  assert.equal(c.resolverRowStatus(zhihu).color, "");
  c.settingsForm.value[zhihu] = "synthetic-draft";
  const pending = c.resolverChecks.test(zhihu, "blur");
  await tick();
  checks.find(check => check.key === zhihu).resolve({ ...result, key: zhihu, label: "知乎" });
  await pending;
  assert.equal(c.resolverRowStatus(zhihu).color, "ok");
  assert.equal(c.resolverRowStatus(zhihu).unsaved, true);
  assert.equal(saves.length, 0);
  c.settingsForm.value[zhihu] = "";
  assert.equal(c.resolverRowStatus(zhihu).color, "");
  assert.equal(c.resolverRowStatus(zhihu).label, "未配置");
  c.resolverChecks.dispose();
});

test("Bilibili public access and required Zhihu credentials have distinct states", () => {
  const { context: c } = editor();
  const zhihu = "zhihu_cookie";
  c.settingsTarget.value.secrets_configured = {};
  for (const platform of [key, zhihu, "douyin_cookie", "xhs_cookie"]) {
    assert.equal(c.resolverRowStatus(platform).label, "未配置");
    assert.equal(c.resolverRowStatus(platform).color, "");
    c.settingsTarget.value.secrets_configured[platform] = true;
    const row = () => c.resolverRowStatus(platform);
    const finish = state => { c.resolverChecks.states[platform] = { phase: "done", check: { ...result, key: platform, state } }; };
    finish("unconfigured");
    assert.equal(row().color, "");
    assert.equal(row().label, "未配置");
    finish("invalid");
    assert.equal(row().color, platform === key ? "warn" : "err");
    assert.match(row().label, platform === key ? /公开视频/ : platform === zhihu ? /无法读取正文/ : /失效/);
    finish("error");
    assert.equal(row().color, "warn");
    assert.equal(row().label, "请求失败");
    finish("valid");
    assert.equal(row().color, "ok");
    c.resolverChecks.states[platform] = { phase: "idle" };
    assert.equal(row().color, "");
  }
  c.resolverChecks.dispose();
});
