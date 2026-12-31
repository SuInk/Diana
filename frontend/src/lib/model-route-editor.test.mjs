import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "node:vm";
import ts from "typescript";
import { parse } from "@vue/compiler-sfc";
import { modelRequestTimeoutSeconds } from "./configuration-sync.ts";

const source = readFileSync(new URL("../views/AssistantView.vue", import.meta.url), "utf8");
// 各张卡片在哪个标签：模板里每个标签是一段 v-show 块，卡片标题落在哪两个块开头之间就属于哪个标签。
function tabOf(heading) {
  const at = source.indexOf(heading);
  assert.ok(at >= 0, heading);
  let owner = null;
  for (const match of source.matchAll(/v-show="editorTab === '(\w+)'"/g)) {
    if (match.index < at) owner = match[1];
  }
  return owner;
}

test("capability tab lists what the bot can do, web search first", () => {
  assert.match(source, /\{ key: "capability", label: "能力" \}/);
  const tabStart = source.indexOf("editorTab === 'capability'");
  const headings = [...source.slice(tabStart, source.indexOf("editorTab === 'advanced'")).matchAll(/<h2>([^<]+)<\/h2>/g)].map(match => match[1]);
  assert.deepEqual(headings, ["联网搜索", "内置 Agent", "记忆", "媒体预处理"]);
  assert.equal(tabOf("<AgentResidencyPanel"), "capability");
  assert.ok(source.indexOf("<AgentResidencyPanel") > source.indexOf("<h2>内置 Agent</h2>"));
  assert.ok(source.indexOf("<AgentResidencyPanel") < source.indexOf("<h2>记忆</h2>"));
  assert.equal(source.match(/<h2>联网搜索<\/h2>/g)?.length, 1);
});

test("old ?tab=context links open the capability tab", () => {
  assert.doesNotMatch(source, /key: "context"/);
  assert.match(source, /rawTab === "context" \? "capability" : rawTab/);
});

test("media preprocessing lives only in capability settings", () => {
  assert.equal(source.match(/<h2>媒体预处理<\/h2>/g)?.length, 1);
  assert.equal(tabOf("<h2>媒体预处理</h2>"), "capability");
  assert.match(source, /的「媒体解析」里选/);
  // 图片提前描述的开关放在常用分区的视觉理解下，不再放在媒体预处理卡片里。
  const mediaStart = source.indexOf("<h2>媒体预处理</h2>");
  const media = source.slice(mediaStart, source.indexOf("</section>", mediaStart));
  assert.ok(!media.includes("form.auto_image_description"));
  assert.match(source, /role\.key === 'vision'" class="model-role-params">[\s\S]{0,300}form\.auto_image_description/);
});

test("advanced keeps only rarely touched technical settings", () => {
  for (const heading of ["每轮带什么", "隐私代理", "运行", "内置提示词"]) {
    assert.equal(source.match(new RegExp(`<h2>${heading}</h2>`, "g"))?.length, 1, heading);
    assert.equal(tabOf(`<h2>${heading}</h2>`), "advanced", heading);
  }
});

test("model scheduling keeps purpose help concise and points to shared recovery settings", () => {
  const disclosure = source.match(/<AppDisclosure :id="`model-description-\$\{role.key\}`"[\s\S]*?<\/AppDisclosure>/)?.[0];
  assert.ok(disclosure);
  for (const text of ["拖动模型即可调整调用顺序", "调用失败时会自动重试或切换", "冷却规则在页面底部统一设置"]) {
    assert.ok(disclosure.includes(text), text);
  }
  for (const detail of ["700 毫秒重试 1 次", "连续失败翻倍", "流式边界", "能力边界"]) {
    assert.ok(!disclosure.includes(detail), detail);
  }
  assert.ok(disclosure.includes('v-if="!isMediaRole(role.key) && role.key !== \'image\' && role.key !== \'embedding\'"'));
  assert.doesNotMatch(disclosure, /<AppSwitch/);
});

test("model route table exposes live cooling and degraded health states", () => {
  assert.match(source, /getModelHealth/);
  assert.match(source, /冷却中/);
  // 冷却结束就按配置顺序回到原位，不再提「已降权」；当前先用哪一档、最近切换单独写出来。
  assert.doesNotMatch(source, /已降权/);
  assert.match(source, /近期失败/);
  assert.match(source, /class="model-role-current"/);
  assert.match(source, /llm_failover/);
  assert.match(source, /10_000/);
  // 健康状态改成行首的点，只在冷却、失败时写字。
  assert.match(source, /class="model-health-dot" :class="modelRouteHealth\(role.key, item.route\).className"/);
  assert.match(source, /class="model-route-alert"/);
  // 上次调用每行都显示（不只失败时），和测试结果并成模型名下的一行。
  assert.match(source, /<span v-else class="model-route-last-call"/);
  assert.match(source, /class="model-route-test"/);
});

test("model recovery rules are editable and unhealthy routes can be restored immediately", () => {
  for (const text of ["自动恢复规则", "瞬时错误重试次数", "重试间隔（毫秒）", "瞬时错误首次冷却（秒）", "限流/鉴权首次冷却（秒）", "单次冷却上限（秒）", "连续失败几次后冷却", "优先采用上游 Retry-After", "恢复默认规则", "立即恢复：清除故障与冷却记录"]) {
    assert.ok(source.includes(text), text);
  }
  assert.match(source, /resetModelHealth\(profileIDs, route\.model\)/);
  assert.match(source, /model_recovery_policy/);
  assert.equal(source.match(/:show-controls="false"/g)?.length, 6);
  assert.ok(source.indexOf("<h2>自动恢复规则</h2>") > source.indexOf("<h2>聊天内模型管理</h2>"));
  assert.ok(source.indexOf("<h2>自动恢复规则</h2>") < source.indexOf("editorTab === 'behavior'"));
});

const ast = ts.createSourceFile("view.ts", parse(source).descriptor.scriptSetup.content, ts.ScriptTarget.Latest, true);
function editorContext(roles) {
  const context = vm.createContext({
    isMediaRole: role => ["tts", "stt", "video"].includes(role),
    isPurposeRole: role => ["reply_tone", "scheduled_query", "background"].includes(role),
    channelOptionsFor: () => [{ value: "__follow_chat__" }, { value: "p1" }, { value: "p2" }],
    UNSPECIFIED: "__unspecified__", DISABLED: "__disabled__", AUTO_EMBEDDING: "__auto_embedding__",
    defaultFollowChatRoles: ["vision", "intent", "image"],
    roleForm: { value: roles }, modelRouteEditor: { value: null }, modelRouteEditorError: { value: "" },
    modelRouteSearch: { value: "" }, modelRouteStatusFilter: { value: "all" },
    llmChannels: { value: [{ id: "p1", name: "主提供商" }, { id: "p2", name: "后备提供商" }] },
    builtinSpeechChannels: { tts: [], stt: [] },
    FOLLOW_CHAT: "__follow_chat__", FOLLOW_VISION: "__follow_vision__", GROUP_PREFIX: "group:", MODEL_PAIR_SEP: "::",
    selectedRoleProfiles: (_, route) => ["p1", "p2"].includes(route.profile_id) || route.group === "shared" ? [{}] : [],
    profileCanRouteRoleModel: (_, __, model) => model === "m1" || model === "m2",
    modelOptionsFor: (_, route) => [{ value: route.profile_id === "p2" ? "m2" : "m1" }]
  });
  for (const name of ["isPureFollowChat", "roleCanFollowChat", "roleDefaultsToFollowChat", "modelRouteEditorChannelOptions", "effectiveModelRoutingStrategy", "roleSnapshot", "modelRoleRoutes", "modelRouteIsStandby", "modelRouteProviderLabel", "filteredModelRoutes", "clearModelRouteFilters", "openModelRouteEditor", "setModelRouteEditorChannel", "setModelRouteEditorModel", "applyModelRouteEditor", "removeRoleRoute", "moveRoleRoute"]) {
    const fn = ast.statements.find(node => ts.isFunctionDeclaration(node) && node.name?.text === name);
    assert.ok(fn, name);
    vm.runInContext(ts.transpileModule(fn.getText(ast), { compilerOptions: { target: ts.ScriptTarget.ES2022 } }).outputText, context);
  }
  return context;
}

test("route editor cancellation keeps primary, fallbacks and follow mode unchanged", () => {
  const roles = { chat: { profile_id: "p1", model: "m1", routing_strategy: "weighted", fallbacks: [{ profile_id: "p2", model: "m2", standby: true }] }, vision: { model: "", follow_chat: true } };
  const context = editorContext(roles);
  const before = JSON.stringify(roles);
  context.openModelRouteEditor("chat", 0);
  assert.equal(context.modelRouteEditor.value.draft.fallbacks, undefined);
  context.setModelRouteEditorChannel("p2");
  context.modelRouteEditor.value.draft.disabled = true;
  context.modelRouteEditor.value = null;
  context.openModelRouteEditor("vision", 0);
  context.setModelRouteEditorModel("p2::m2");
  context.modelRouteEditor.value = null;
  assert.equal(JSON.stringify(roles), before);
});

test("editing a primary preserves its scheduling strategy and fallback metadata", () => {
  const roles = { chat: { profile_id: "p1", model: "m1", weight: 3, routing_strategy: "weighted", fallbacks: [{ profile_id: "p2", model: "m2", weight: 2, disabled: true, standby: true }] } };
  const context = editorContext(roles);
  context.openModelRouteEditor("chat", 0);
  context.setModelRouteEditorChannel("p2");
  context.modelRouteEditor.value.draft.weight = 2000;
  context.applyModelRouteEditor();
  assert.equal(roles.chat.model, "m2");
  assert.equal(roles.chat.weight, 1000);
  assert.equal(roles.chat.routing_strategy, "weighted");
  assert.equal(roles.chat.fallbacks[0].standby, true);
  assert.equal(roles.chat.fallbacks[0].disabled, true);
  assert.equal(context.modelRouteEditor.value, null);
});

test("adding and editing a fallback keeps its index and scheduling metadata", () => {
  const roles = { chat: { profile_id: "p1", model: "m1", routing_strategy: "weighted" } };
  const context = editorContext(roles);
  context.openModelRouteEditor("chat");
  context.setModelRouteEditorModel("p2::m2");
  context.modelRouteEditor.value.draft.standby = true;
  context.applyModelRouteEditor();
  assert.equal(roles.chat.fallbacks.length, 1);
  context.openModelRouteEditor("chat", 1);
  context.modelRouteEditor.value.draft.disabled = true;
  context.applyModelRouteEditor();
  assert.equal(roles.chat.fallbacks.length, 1);
  assert.equal(roles.chat.fallbacks[0].standby, true);
  assert.equal(roles.chat.fallbacks[0].disabled, true);
  assert.equal(roles.chat.profile_id, "p1");
});

test("adding a model to a follow-only list puts it first and keeps following chat as the next row", () => {
  const roles = { vision: { model: "", follow_chat: true } };
  const context = editorContext(roles);
  context.openModelRouteEditor("vision");
  context.applyModelRouteEditor();
  assert.equal(roles.vision.follow_chat, true);
  assert.ok(context.modelRouteEditorError.value);
  context.setModelRouteEditorModel("p1::m1");
  context.applyModelRouteEditor();
  assert.equal(roles.vision.follow_chat, undefined);
  assert.equal(roles.vision.model, "m1");
  assert.equal(roles.vision.fallbacks.length, 1);
  assert.equal(roles.vision.fallbacks[0].follow_chat, true);
  // 已经混排后再加的模型追加在末尾，跟随那一行留在原位。
  context.openModelRouteEditor("vision");
  context.setModelRouteEditorModel("p2::m2");
  context.applyModelRouteEditor();
  assert.deepEqual(Array.from(context.modelRoleRoutes("vision"), ({ route }) => route.follow_chat ? "follow" : route.model), ["m1", "follow", "m2"]);
});

test("an unset purpose that defaults to chat keeps the follow row when its first model is added", () => {
  const roles = {};
  const context = editorContext(roles);
  assert.ok(!context.modelRouteEditorChannelOptions("reply_tone").some(({ value }) => value === "__follow_chat__"));
  context.openModelRouteEditor("reply_tone");
  context.setModelRouteEditorModel("p1::m1");
  context.applyModelRouteEditor();
  assert.deepEqual(Array.from(context.modelRoleRoutes("reply_tone"), ({ route }) => route.follow_chat ? "follow" : route.model), ["m1", "follow"]);
});

test("a scheduled query uses only its selected model unless a fallback is added explicitly", () => {
  const roles = { chat: { profile_id: "p2", model: "m2" } };
  const context = editorContext(roles);
  context.openModelRouteEditor("scheduled_query");
  context.setModelRouteEditorModel("p1::m1");
  context.applyModelRouteEditor();
  assert.deepEqual(Array.from(context.modelRoleRoutes("scheduled_query"), ({ route }) => route.profile_id), ["p1"]);
  assert.equal(roles.chat.profile_id, "p2");
  context.openModelRouteEditor("scheduled_query");
  context.setModelRouteEditorChannel("__follow_chat__");
  context.applyModelRouteEditor();
  assert.equal(roles.scheduled_query.fallbacks[0].follow_chat, true);
});

test("follow chat is offered once per list, never for chat or media slots, and can be reordered", () => {
  const roles = { chat: { profile_id: "p1", model: "m1" }, intent: { profile_id: "p1", model: "m1", routing_strategy: "failover" }, tts: { profile_id: "p1", model: "m1" } };
  const context = editorContext(roles);
  context.modelRouteEditor.value = { role: "intent", index: 1, adding: true, draft: {} };
  assert.ok(context.modelRouteEditorChannelOptions("intent").some(({ value }) => value === "__follow_chat__"));
  assert.ok(!context.modelRouteEditorChannelOptions("chat").some(({ value }) => value === "__follow_chat__"));
  assert.ok(!context.modelRouteEditorChannelOptions("tts").some(({ value }) => value === "__follow_chat__"));
  context.openModelRouteEditor("intent");
  context.setModelRouteEditorChannel("__follow_chat__");
  context.modelRouteEditor.value.draft.standby = true;
  context.applyModelRouteEditor();
  assert.equal(roles.intent.fallbacks[0].follow_chat, true);
  assert.equal(roles.intent.fallbacks[0].standby, true);
  assert.equal(roles.intent.fallbacks[0].profile_id, undefined);
  context.modelRouteEditor.value = { role: "intent", index: 2, adding: true, draft: {} };
  assert.ok(!context.modelRouteEditorChannelOptions("intent").some(({ value }) => value === "__follow_chat__"));
  context.moveRoleRoute("intent", 1, 0);
  assert.equal(roles.intent.follow_chat, true);
  assert.equal(roles.intent.standby, undefined);
  assert.equal(roles.intent.routing_strategy, "failover");
  assert.equal(roles.intent.fallbacks[0].model, "m1");
  assert.equal(context.effectiveModelRoutingStrategy("intent"), "failover");
  context.removeRoleRoute("intent", 1);
  assert.equal(context.isPureFollowChat(roles.intent), true);
});

test("an incoming configuration update prevents a stale modal from overwriting it", () => {
  const roles = { chat: { profile_id: "p1", model: "m1" } };
  const context = editorContext(roles);
  context.openModelRouteEditor("chat", 0);
  roles.chat.model = "m2";
  context.applyModelRouteEditor();
  assert.equal(roles.chat.model, "m2");
  assert.match(context.modelRouteEditorError.value, /别处更新/);
  assert.ok(context.modelRouteEditor.value);
});

test("model filters retain original indices and distinguish disabled and standby routes", () => {
  const roles = { chat: { profile_id: "p1", model: "m1", routing_strategy: "weighted", fallbacks: [{ profile_id: "p2", model: "m2", disabled: true }, { group: "shared", model: "m1", standby: true }] } };
  const context = editorContext(roles);
  context.modelRouteSearch.value = "后备提供商";
  assert.equal(context.filteredModelRoutes("chat")[0].index, 1);
  context.modelRouteSearch.value = "";
  context.modelRouteStatusFilter.value = "standby";
  assert.equal(context.filteredModelRoutes("chat")[0].index, 2);
  context.modelRouteStatusFilter.value = "disabled";
  assert.equal(context.filteredModelRoutes("chat")[0].index, 1);
  roles.chat.routing_strategy = "failover";
  context.modelRouteStatusFilter.value = "standby";
  assert.equal(context.filteredModelRoutes("chat").length, 2);
});

test("the recent-failure filter lists routes that failed, not routes that are merely unconfigured", () => {
  const roles = { chat: { profile_id: "p1", model: "m1", fallbacks: [{ profile_id: "missing", model: "m1" }, { profile_id: "p2", model: "" }, { profile_id: "p2", model: "m2" }] } };
  const context = editorContext(roles);
  Object.assign(context, {
    modelHealth: { value: { checked_at: "", candidates: [{ profile_id: "p2", model: "m2", failure_count: 2, last_failure_at: "2026-01-01T00:00:00Z" }] } },
    modelHealthReceivedAt: { value: 0 },
    selectedRoleProfiles: (_, route) => ["p1", "p2"].includes(route.profile_id) ? [{ id: route.profile_id }] : []
  });
  for (const name of ["modelHealthNow", "modelRouteCandidateHealth", "modelRouteHealth"]) {
    const fn = ast.statements.find(node => ts.isFunctionDeclaration(node) && node.name?.text === name);
    assert.ok(fn, name);
    vm.runInContext(ts.transpileModule(fn.getText(ast), { compilerOptions: { target: ts.ScriptTarget.ES2022 } }).outputText, context);
  }
  assert.equal(context.modelRouteHealth("chat", roles.chat.fallbacks[0]).label, "未就绪");
  assert.equal(context.modelRouteHealth("chat", roles.chat.fallbacks[1]).label, "未就绪");
  context.modelRouteStatusFilter.value = "degraded";
  assert.deepEqual(Array.from(context.filteredModelRoutes("chat"), item => item.index), [3]);
  context.modelRouteStatusFilter.value = "cooling";
  assert.equal(context.filteredModelRoutes("chat").length, 0);
});

test("timeout refresh preserves edits and reads the currently edited bot only", () => {
  const context = editorContext({ chat: { model: "m1" } });
  Object.assign(context, {
    form: { value: { id: "bot-a", model_request_timeout_ms: 10000 } },
    modelRequestTimeoutDraft: { value: 10 }, savedModelRequestTimeoutMS: { value: 10000 },
    modelRequestTimeoutSeconds,
    savedRoleSnapshot: { value: context.roleSnapshot({ chat: { model: "m1" } }) }
  });
  const fn = ast.statements.find(node => ts.isFunctionDeclaration(node) && node.name?.text === "syncModelRequestTimeoutWhileEditing");
  vm.runInContext(ts.transpileModule(fn.getText(ast), { compilerOptions: { target: ts.ScriptTarget.ES2022 } }).outputText, context);
  const update = milliseconds => context.syncModelRequestTimeoutWhileEditing({ id: "bot-b", model_request_timeout_ms: 90000, profiles: [{ id: "bot-a", model_request_timeout_ms: milliseconds, model_roles: { chat: { model: "m1" } } }] });
  update(20000);
  assert.equal(context.modelRequestTimeoutDraft.value, 20);
  context.modelRequestTimeoutDraft.value = 35;
  update(25000);
  assert.equal(context.modelRequestTimeoutDraft.value, 35);
  assert.equal(context.savedModelRequestTimeoutMS.value, 25000);
  context.modelRequestTimeoutDraft.value = "";
  update(30000);
  assert.equal(context.modelRequestTimeoutDraft.value, "");
});

test("timeout stays in the bot draft across purpose changes and resets on cancel or bot switch", () => {
  assert.match(source, /<h2>模型调用<\/h2>[\s\S]*?id="bot-model-request-timeout" v-model.number="modelRequestTimeoutDraft"/);
  assert.match(source, /function setForm\(config[\s\S]*?modelRequestTimeoutDraft.value = modelRequestTimeoutSeconds\(config.model_request_timeout_ms\)/);
  assert.match(source, /function leaveEditor\([\s\S]*?setForm\(current\)/);
  assert.match(source, /function editProfile\([\s\S]*?setForm\(profile\)/);
  assert.match(source, /model_request_timeout_ms: modelRequestTimeoutMS/);
  assert.match(source, /latestTimeoutDraft !== submittedTimeoutDraft/);
  assert.match(source, /form.value !== current \|\| page.value !== "edit"/);
  const help = source.match(/<span id="bot-model-request-timeout-hint"[\s\S]*?<\/span>/)?.[0];
  for (const text of ["0 表示用默认的 5 分钟", "包含流式接收", "提供商自己配的更短超时", "直到候选全部试完", "已发送或提交", "图片生成"]) assert.ok(help.includes(text));
  assert.doesNotMatch(help, /整轮总|整轮预算|180 秒|不额外限制/);
});

function schedulingContext(roles) {
  const context = editorContext(roles);
  Object.assign(context, { GitBranch: null, RotateCcw: null, SlidersHorizontal: null,
    isMediaRole: role => ["tts", "stt", "video"].includes(role),
    orderedRoleKeys: Object.keys, savedRoleSnapshot: { value: "" }, modelRolesChangedElsewhere: { value: false } });
  const declaration = ast.statements.find(node => ts.isVariableStatement(node) && node.declarationList.declarations.some(item => item.name.getText(ast) === "modelRoutingStrategies"));
  vm.runInContext(ts.transpileModule(declaration.getText(ast), { compilerOptions: { target: ts.ScriptTarget.ES2022 } }).outputText, context);
  for (const name of ["modelRoutingStrategiesFor", "setRoleRoutingStrategy", "setRoleForm", "modelRoutingDescription"]) {
    const fn = ast.statements.find(node => ts.isFunctionDeclaration(node) && node.name?.text === name);
    vm.runInContext(ts.transpileModule(fn.getText(ast), { compilerOptions: { target: ts.ScriptTarget.ES2022 } }).outputText, context);
  }
  return context;
}

test("smart is the effective default and explicit failover round-trips", () => {
  const context = schedulingContext({ chat: { model: "m1" } });
  assert.deepEqual(Array.from(context.modelRoutingStrategiesFor("chat"), option => option.value), ["smart", "failover", "round_robin", "weighted"]);
  context.setRoleForm({ chat: { model: "m1" } });
  assert.equal(context.roleForm.value.chat.routing_strategy, undefined);
  assert.equal(context.effectiveModelRoutingStrategy("chat"), "smart");
  context.roleForm.value.chat.routing_strategy = "";
  assert.equal(context.effectiveModelRoutingStrategy("chat"), "smart");
  context.setRoleRoutingStrategy("chat", "smart");
  assert.equal(context.roleForm.value.chat.routing_strategy, "smart");
  context.setRoleForm(JSON.parse(JSON.stringify(context.roleForm.value)));
  assert.equal(context.roleForm.value.chat.routing_strategy, "smart");
  context.setRoleRoutingStrategy("chat", "failover");
  context.setRoleForm(JSON.parse(JSON.stringify(context.roleForm.value)));
  assert.equal(context.roleForm.value.chat.routing_strategy, "failover");
  assert.equal(context.effectiveModelRoutingStrategy("chat"), "failover");
  context.setRoleRoutingStrategy("vision", "smart");
  assert.equal(context.roleForm.value.vision.routing_strategy, undefined);
  assert.equal(context.roleForm.value.vision.follow_chat, true);
});

test("image and media offer smart routing by default and smart retains explicit standby", () => {
  const context = schedulingContext({ chat: { model: "m1", routing_strategy: "smart", fallbacks: [{ model: "m2" }, { model: "m2", standby: true }] }, image: { model: "m1" } });
  for (const role of ["image", "tts", "stt", "video"]) assert.equal(context.modelRoutingStrategiesFor(role).some(option => option.value === "smart"), true);
  context.setRoleRoutingStrategy("image", "smart");
  assert.equal(context.roleForm.value.image.routing_strategy, "smart");
  for (const role of ["image", "tts", "stt", "video"]) assert.equal(context.effectiveModelRoutingStrategy(role), "smart");
  assert.equal(context.modelRouteIsStandby("chat", 1), false);
  assert.equal(context.modelRouteIsStandby("chat", 2), true);
  assert.match(context.modelRoutingDescription("chat"), /按配置顺序/);
  assert.match(source, /v-if="roleForm\[role.key\]\?\.routing_strategy === 'weighted'"/);
  assert.doesNotMatch(source, /model-purpose-search|current\.web_search(?!_override)/);
  assert.match(source, /const payload[\s\S]*?\.\.\.current|const saved[\s\S]*?\.\.\.current|\.\.\.current,/);
});

test("model route touch dragging retains both handle binding and row hit targets", () => {
  assert.match(source, /<template v-for="item in groupedModelRoutes\(role.key\)"/);
  const row = source.match(/<tr\s+class="model-route-list-row"[\s\S]*?<\/tr>/)?.[0];
  assert.ok(row);
  assert.ok(row.includes(':data-route-slot="`${role.key}:${item.index}`"'));
  assert.match(row, /@pointerdown="\(event\) => onRouteHandlePointerDown\(role.key, item.index, event\)"/);
});

test("touch route dragging commits on release and cancels without changing order", () => {
  const context = editorContext({ chat: { model: "first", fallbacks: [{ model: "second" }] } });
  const listeners = new Map();
  const handle = {
    setPointerCapture() {},
    addEventListener: (type, listener) => listeners.set(type, listener),
    removeEventListener: type => listeners.delete(type)
  };
  Object.assign(context, {
    routeDrag: { value: null },
    document: { elementFromPoint: () => ({ closest: () => ({ dataset: { routeSlot: "chat:1" } }) }) }
  });
  for (const name of ["moveRoleRoute", "routeSlotAt", "onRouteHandlePointerDown"]) {
    const fn = ast.statements.find(node => ts.isFunctionDeclaration(node) && node.name?.text === name);
    vm.runInContext(ts.transpileModule(fn.getText(ast), { compilerOptions: { target: ts.ScriptTarget.ES2022 } }).outputText, context);
  }
  const down = () => context.onRouteHandlePointerDown("chat", 0, { pointerType: "touch", isPrimary: true, pointerId: 1, currentTarget: handle });
  down();
  listeners.get("pointermove")({ clientX: 10, clientY: 20 });
  listeners.get("pointerup")();
  assert.equal(context.roleForm.value.chat.model, "second");
  assert.equal(context.roleForm.value.chat.fallbacks[0].model, "first");
  assert.equal(listeners.size, 0);
  down();
  listeners.get("pointermove")({ clientX: 10, clientY: 20 });
  listeners.get("pointercancel")();
  assert.equal(context.roleForm.value.chat.model, "second");
  assert.equal(context.routeDrag.value, null);
  assert.equal(listeners.size, 0);
});


test("deleting the first route promotes its successor and preserves purpose settings", () => {
  const roles = { chat: { profile_id: "p1", model: "m1", weight: 9, routing_strategy: "weighted", reasoning_effort: "high", params: { temperature: 0.5 }, fallbacks: [{ group: "shared", model: "m2", standby: true, disabled: true, weight: 3, reasoning_effort: "low" }, { profile_id: "p3", model: "m3" }] } };
  const context = editorContext(roles);
  context.removeRoleRoute("chat", 0);
  assert.equal(roles.chat.model, "m2");
  assert.equal(roles.chat.group, "shared");
  assert.equal(roles.chat.profile_id, undefined);
  assert.equal(roles.chat.standby, undefined);
  assert.equal(roles.chat.disabled, true);
  assert.equal(roles.chat.weight, 3);
  assert.equal(roles.chat.routing_strategy, "weighted");
  assert.equal(roles.chat.reasoning_effort, "low");
  assert.equal(roles.chat.params.temperature, 0.5);
  assert.equal(roles.chat.fallbacks[0].model, "m3");
  context.removeRoleRoute("chat", 1);
  assert.equal(roles.chat.model, "m2");
  assert.equal(roles.chat.fallbacks.length, 0);
  context.removeRoleRoute("chat", 0);
  assert.equal(roles.chat, undefined);
  assert.equal(context.modelRoleRoutes("chat").length, 0);
  context.openModelRouteEditor("chat");
  context.setModelRouteEditorChannel("p1");
  context.applyModelRouteEditor();
  assert.ok(roles.chat.model);
});

test("route deletion ignores invalid indices and unset roles", () => {
  const roles = { chat: { model: "m1" }, vision: { model: "", follow_chat: true } };
  const context = editorContext(roles);
  const before = JSON.stringify(roles);
  context.removeRoleRoute("chat", -1);
  context.removeRoleRoute("chat", 1);
  context.removeRoleRoute("vision", 1);
  context.removeRoleRoute("image", 0);
  assert.equal(JSON.stringify(roles), before);
  // 「跟随对话」是表里普通的一行，删掉唯一这一行就回到未配置。
  context.removeRoleRoute("vision", 0);
  assert.equal(roles.vision, undefined);
});


test("reasoning effort follows each route through edits reordering and snapshot changes", () => {
  const roles = { chat: { profile_id: "p1", model: "m1", reasoning_effort: "high", fallbacks: [{ profile_id: "p2", model: "m2", reasoning_effort: "low" }] } };
  const context = editorContext(roles);
  const before = context.roleSnapshot(roles);
  context.openModelRouteEditor("chat", 1);
  context.modelRouteEditor.value.draft.reasoning_effort = "medium";
  context.applyModelRouteEditor();
  assert.notEqual(context.roleSnapshot(roles), before);
  assert.equal(roles.chat.reasoning_effort, "high");
  assert.equal(roles.chat.fallbacks[0].reasoning_effort, "medium");
  context.moveRoleRoute("chat", 1, 0);
  assert.equal(roles.chat.reasoning_effort, "medium");
  assert.equal(roles.chat.fallbacks[0].reasoning_effort, "high");
  context.openModelRouteEditor("chat", 0);
  context.modelRouteEditor.value.draft.reasoning_effort = "low";
  context.applyModelRouteEditor();
  assert.equal(roles.chat.reasoning_effort, "low");
});
