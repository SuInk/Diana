<!-- Copyright (c) 2025-now SuInk.
     Licensed under the Limited Redistribution License in the repository root. -->

<template>
  <section class="simulation">
    <div class="bar destination">
      <AppSelect v-if="!event" :model-value="state.destination" :options="destinations" aria-label="模拟机器人或平台"
        :disabled="busy" searchable search-placeholder="搜索机器人或平台" @update:model-value="changeDestination" />
      <AppSelect v-model="state.room" :options="roomOptions" aria-label="模拟会话" :disabled="busy" />
      <button class="btn ghost" :disabled="busy" @click="clear">清空会话</button>
    </div>
    <div v-if="contextError" class="bar" role="alert">
      <span>{{ contextError }}</span><button class="btn small" @click="ready ? reload++ : prepare()">重试</button>
    </div>
    <div v-else-if="context" class="info">
      <strong>{{ platformName }} · {{ scope?.profile_id ? context.name : "平台默认配置" }}{{ context.group_applied ? " · 已应用群配置" : "" }}</strong>
      <span v-if="room.source" class="muted">沿用已保存的文字上下文。</span>
      <span v-else class="muted">使用{{ scope?.profile_id ? "当前" : "默认" }}人设。</span>
      <span class="muted">虚拟会话：群和成员都是本地假数据，不对应真实的群或账号。仅预览，消息不会发到平台，不执行工具、审核或读写真实记忆。</span>
    </div>
    <span v-else class="muted">正在读取机器人配置…</span>
    <div class="conversation" ref="history">
      <p v-if="!room.messages.length" class="muted">先用测试身份发一条消息，再输入 Diana 的回复或用模型起草。</p>
      <article v-for="m in room.messages" :key="m.id" :class="{ bot: m.bot }">
        <small>{{ m.sender }} · #{{ m.id }}</small>
        <div class="bubble">
          <div v-if="m.reply" class="quote">↪ #{{ m.reply }} {{ room.messages.find(item => String(item.id) === m.reply)?.text }}</div>
          {{ m.text }}
        </div>
        <small v-if="m.reactions.length">表情回应 {{ m.reactions.join(" · ") }}</small>
        <details v-if="m.inbound">
          <summary>{{ platform === 'onebot-v11' ? '查看上报事件' : '查看入站消息' }}</summary>
          <pre>{{ JSON.stringify(m.inbound, null, 2) }}</pre>
        </details>
        <div class="tools">
          <button v-if="canQuote" type="button" :disabled="busy" @click="room.reply = '&lt;quote id=&quot;' + m.id + '&quot;/&gt;' + room.reply">引用</button>
          <button v-if="canReact" type="button" :disabled="busy" @click="addReaction(m.id)">贴赞</button>
        </div>
      </article>
    </div>
    <form class="bar" @submit.prevent="addMessage">
      <AppSelect v-if="!isPrivate" v-model="state.user" :options="members" aria-label="发言身份" :disabled="busy" />
      <button v-if="!isPrivate" type="button" class="btn ghost icon-only" title="添加虚拟成员" aria-label="添加虚拟成员"
        :disabled="busy || state.members.length >= 20" @click="addMember"><UserPlus :size="15" aria-hidden="true" /></button>
      <button v-if="!isPrivate" type="button" class="btn ghost icon-only" :title="'移除 ' + speaker.name" :aria-label="'移除 ' + speaker.name"
        :disabled="busy || state.members.length <= 1" @click="removeMember"><UserMinus :size="15" aria-hidden="true" /></button>
      <input class="input" v-model="room.input" placeholder="输入测试消息" aria-label="测试消息" maxlength="10000" />
      <button class="btn" :disabled="busy || !room.input.trim()">发言</button>
    </form>
    <div class="bar">
      <strong>{{ context?.name || "Diana" }} 的回复</strong>
      <ReplayDraft :key="state.destination + state.room + ':' + room.messages.length" simulation :disabled="busy || !context || !room.messages.length"
        :request="draftRequest" :model="room.source?.model || context?.model" :profile-id="draftProfile"
        :hint="room.source ? '包含事件中保存的文字和后续模拟对话。调用前请检查上下文及提供商。' : '已载入当前人设和模拟对话。本次只生成文字回复。'"
        @use="useDraft" />
    </div>
    <textarea class="textarea" v-model="room.reply" rows="3" placeholder="输入原始回复，或用模型起草" aria-label="模拟回复" :disabled="busy" />
    <div class="bar">
      <AppSelect v-if="aliases.length && room.messages.length" v-model="room.alias" :options="aliasOptions" :disabled="busy" aria-label="消息别名" />
      <span v-else class="muted">本地模拟 · 不调用模型</span>
      <button class="btn primary" :disabled="busy || !context || !room.reply.trim()" @click="preview">{{ busy ? '解析中…' : '模拟发送' }}</button>
    </div>
    <p v-for="warning in room.warnings" :key="warning" role="status">{{ warning }}</p>
    <details v-if="room.actions.length">
      <summary>{{ platformName }} 动作 · {{ room.actions.length }} 条</summary>
      <details v-for="(action, index) in room.actions" :key="index">
        <summary>{{ index + 1 }} · {{ action.action }} · {{ action.result.status }}</summary>
        <pre>{{ JSON.stringify(action, null, 2) }}</pre>
      </details>
    </details>
  </section>
</template>

<script setup lang="ts">
import { computed, nextTick, onMounted, ref, watch } from "vue";
import { getBotProfileConfig, getSimulationContext, previewChatReply, type AssistantEventDetail, type SimulationContext, type SimulationScope } from "../api";
import { botScope } from "../lib/bot-scope";
import AppSelect from "./AppSelect.vue";
import { UserMinus, UserPlus } from "@lucide/vue";
import { appendActions, inboundMessage, nextSimulationMember, simulationDraft, simulationRoom, simulationPlatform, simulationPlatforms, newSimulation } from "../lib/observation";
import ReplayDraft from "./ReplayDraft.vue";

const props = defineProps<{ state: ReturnType<typeof newSimulation>; event?: AssistantEventDetail }>();
const profileOptions = ref<{ value: string; label: string; platform: string; profile_id: string; group: string }[]>([]);
const destinations = computed(() => [
  ...profileOptions.value,
  ...Object.entries(simulationPlatforms).map(([platform, label]) => ({
    value: "platform:" + platform, label, platform, profile_id: "", group: "平台默认配置"
  }))
]);
const destination = computed(() => destinations.value.find(d => d.value === props.state.destination));
const platform = computed(() => simulationPlatform(props.event?.platform || destination.value?.platform || "onebot-v11"));
const platformName = computed(() => simulationPlatforms[platform.value] || platform.value);
const room = computed(() => props.state[props.state.room]);
const isPrivate = computed(() => props.state.room === "private" || (props.state.room === "trace" && props.state.tracePrivate));
const canReact = computed(() => platform.value === "telegram" || (platform.value === "onebot-v11" && !isPrivate.value));
const canQuote = computed(() => ["onebot-v11", "telegram", "local"].includes(platform.value));
function addReaction(id: number) {
  const emoji = platform.value === "telegram" ? "👍" : "76";
  room.value.reply = '<react emoji="' + emoji + '" id="' + id + '"/>' + room.value.reply;
}
const speaker = computed(() => {
  const list = props.state.members;
  return (isPrivate.value ? list[0] : list.find(m => m.id === props.state.user)) ?? list[0];
});
const user = computed(() => speaker.value.id);
const aliases = computed(() => [...new Set(room.value.reply.match(/\bm_[0-9a-z]{5,}\b/g))]);
const history = ref<HTMLElement>();
const busy = ref(false);
const members = computed(() => props.state.members.map(m => ({ value: m.id, label: m.name + "（虚拟）· " + m.id })));
function addMember() {
  const member = nextSimulationMember(props.state.members);
  props.state.members.push(member);
  props.state.user = member.id;
}
function removeMember() {
  const list = props.state.members;
  if (list.length <= 1) return;
  const index = list.findIndex(m => m.id === speaker.value.id);
  list.splice(index, 1);
  props.state.user = list[Math.min(index, list.length - 1)].id;
}
const roomOptions = computed(() => {
  const first = props.state.members[0];
  const list = [{ value: "private", label: "虚拟私聊 · " + first.name }];
  if (platform.value !== "weixin") list.unshift({ value: "group", label: "虚拟群 · " + (platform.value === "telegram" ? "-10020090001" : "90001") });
  if (props.state.trace.messages.length) list.push({ value: "trace", label: "事件副本 · " + (props.state.tracePrivate ? "私聊" : "群聊") });
  return list;
});
const aliasOptions = computed(() => [
  { value: "", label: "不映射别名" },
  ...aliases.value.map(value => ({ value, label: value + " → #" + room.value.messages[room.value.messages.length - 1]?.id }))
]);
const context = ref<SimulationContext>();
const scope = ref<SimulationScope>();
const contextError = ref("");
const reload = ref(0);
const draftRequest = computed(() => simulationDraft(room.value.messages, context.value?.prompt ?? "", room.value.source));
const draftProfile = computed(() => room.value.source?.profile_id ||
  (!room.value.source?.model || room.value.source.model === context.value?.model ? context.value?.provider_profile_id : undefined));

const ready = ref(false);
const sessions = new Map<string, ReturnType<typeof newSimulation>>();
function changeDestination(value: string) {
  if (value === props.state.destination) return;
  if (props.state.destination) sessions.set(props.state.destination, { ...props.state });
  Object.assign(props.state, sessions.get(value) ?? newSimulation(), { destination: value });
  if (platform.value === "weixin") props.state.room = "private";
}

async function prepare() {
  contextError.value = "";
  try {
    if (!props.event) {
      const config = await getBotProfileConfig();
      const profiles = config.profiles ?? [config];
      profileOptions.value = profiles.filter(p => p.id).map(p => ({
        value: "bot:" + p.id, profile_id: p.id!, platform: p.platform || "onebot-v11", group: "机器人配置",
        label: (p.name || p.id) + " · " + (simulationPlatforms[p.platform || "onebot-v11"] || p.platform)
      }));
      const preferred = botScope.value || profiles.find(p => p.enabled)?.id;
      if (!destination.value) changeDestination(profileOptions.value.find(p => p.profile_id === preferred)?.value ||
        profileOptions.value[0]?.value || "platform:onebot-v11");
    }
    if (platform.value === "weixin" && props.state.room === "group") props.state.room = "private";
    ready.value = true;
  } catch (e) {
    contextError.value = String(e);
  }
}
onMounted(prepare);

watch([ready, isPrivate, destination, reload], async (_, __, onCleanup) => {
  if (!ready.value) return;
  let stale = false;
  onCleanup(() => { stale = true; });
  context.value = undefined;
  contextError.value = "";
  try {
    const target: SimulationScope = {
      platform: platform.value, profile_id: props.event?.profile_id || destination.value?.profile_id,
      kind: isPrivate.value ? "private" : "group",
      group_id: !isPrivate.value && props.event?.profile_id ? props.event.group_id : undefined
    };
    const settings = await getSimulationContext(target);
    if (stale) return;
    scope.value = target;
    context.value = settings;
  } catch (e) {
    if (!stale) contextError.value = String(e);
  }
});

watch(aliases, values => {
  if (!values.includes(room.value.alias)) room.value.alias = "";
});
watch(room, scroll);
function scroll() {
  void nextTick(() => { if (history.value) history.value.scrollTop = history.value.scrollHeight; });
}
function useDraft(text: string) {
  room.value.reply = text;
}
function clear() {
  const state = props.state;
  state[state.room] = simulationRoom();
  if (state.room === "trace") state.room = platform.value === "weixin" ? "private" : "group";
}
function addMessage() {
  const r = room.value;
  if (busy.value || !r.input.trim()) return;
  const id = (r.messages[r.messages.length - 1]?.id ?? 10000) + 1;
  const sender = speaker.value.name;
  const text = r.input.trim();
  const inbound = inboundMessage(id, user.value, sender, text, isPrivate.value, platform.value);
  r.messages.push({ id, sender, text, inbound, reactions: [] });
  r.input = "";
  r.alias = "";
  r.warnings = [];
  scroll();
}
async function preview() {
  if (busy.value || !context.value || !scope.value) return;
  const r = room.value;
  busy.value = true;
  try {
    const result = await previewChatReply({
      ...scope.value,
      user_id: [...r.messages].reverse().find(m => !m.bot)?.inbound?.user_id?.toString() ?? user.value,
      message_ids: r.messages.slice(-500).map(m => m.id), text: r.reply, alias: r.alias
    });
    appendActions(r.messages, result.actions, context.value.name);
    r.actions.push(...result.actions);
    r.warnings = result.warnings;
    if (result.actions.length) r.reply = "";
    scroll();
  } catch (e) {
    r.warnings = [String(e)];
  } finally {
    busy.value = false;
  }
}
</script>

<style scoped>
.simulation { display: grid; grid-template-columns: minmax(0,1fr); gap: 12px; font-size: 13px; overflow-wrap: anywhere; line-height: 1.55; }
.bar, .tools { display: flex; align-items: center; justify-content: space-between; gap: 8px; }
.bar .app-select { width: auto; min-width: 0; max-width: 100%; }
.info { display: grid; gap: 3px; font-size: 12px; }
.destination .app-select { flex: 1 1 150px; }
.bar input { flex: 1; min-width: 70px; }
.conversation { background: var(--bg); border: 1px solid var(--border); padding: 14px; border-radius: 12px; min-height: 135px; max-height: 260px; overflow: auto; }
article { display: flex; flex-direction: column; gap: 4px; align-items: flex-start; }
article + article { margin-top: 8px; }
.bot { align-items: flex-end; }
.bubble { max-width: 88%; background: var(--surface); padding: 9px 12px; border-radius: 4px 12px 12px; white-space: pre-wrap; overflow-wrap: anywhere; }
.bot .bubble { background: var(--accent-soft); border-radius: 12px 4px 12px 12px; }
.quote, small { font-size: 12px; color: var(--text-secondary); }
.quote { padding-left: 7px; border-left: 2px solid var(--accent); margin-bottom: 5px; }
.tools button { color: var(--accent-strong); background: none; border: 0; padding: 0; font-size: 12px; cursor: pointer; }
article details { font-size: 12px; margin: 0; max-width: 100%; color: var(--text-secondary); }
details { margin: 6px 0; }
summary { cursor: pointer; }
pre { white-space: pre-wrap; overflow-wrap: anywhere; }
p { margin: 0; }
@media(max-width: 540px) { .bar { flex-wrap: wrap; } }
</style>
