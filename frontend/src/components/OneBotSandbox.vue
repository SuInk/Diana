<!-- Copyright (c) 2025-now SuInk.
     Licensed under the Limited Redistribution License in the repository root. -->

<template>
  <section class="sandbox">
    <div class="bar">
      <select class="select" v-model="state.room" aria-label="沙盒会话" :disabled="busy">
        <option value="group">模拟群 · 90001</option>
        <option value="private">模拟私聊 · 20001</option>
        <option v-if="state.trace.messages.length" value="trace">事件副本 · {{ state.tracePrivate ? "私聊" : "群聊" }}</option>
      </select>
      <button class="btn ghost small" :disabled="busy" @click="clear">清空会话</button>
    </div>
    <span class="muted">仅在当前页面保留。用默认规则预览文字、引用和表情回应，不连接 QQ，不加载媒体或执行工具。</span>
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
          <summary>查看上报事件</summary>
          <pre>{{ JSON.stringify(m.inbound, null, 2) }}</pre>
        </details>
        <div class="tools">
          <button type="button" :disabled="busy" @click="room.reply = '&lt;quote id=&quot;' + m.id + '&quot;/&gt;' + room.reply">引用</button>
          <button v-if="!isPrivate" type="button" :disabled="busy" @click="room.reply = '&lt;react emoji=&quot;76&quot; id=&quot;' + m.id + '&quot;/&gt;' + room.reply">贴赞</button>
        </div>
      </article>
    </div>
    <form class="bar" @submit.prevent="addMessage">
      <select class="select" v-if="!isPrivate" v-model="state.user" aria-label="发言身份" :disabled="busy">
        <option value="20001">青禾 · 20001</option><option value="20002">小鱼 · 20002</option>
      </select>
      <input class="input" v-model="room.input" placeholder="输入测试消息" aria-label="测试消息" maxlength="10000" />
      <button class="btn" :disabled="busy || !room.input.trim()">发言</button>
    </form>
    <div class="bar">
      <strong>Diana 的回复</strong>
      <button class="btn small" :disabled="busy || !room.messages.length" @click="draft = !draft">{{ draft ? '收起草稿' : '用模型起草' }}</button>
    </div>
    <ReplayDraft v-if="draft" :request="draftRequest" @use="useDraft" />
    <textarea class="textarea" v-model="room.reply" rows="3" placeholder="输入原始回复，可包含 <quote>、<react> 或 <message>" aria-label="模拟回复" :disabled="busy" />
    <div class="bar">
      <label v-if="aliases.length && room.messages.length">
        <select class="select" v-model="room.alias" :disabled="busy" aria-label="消息别名">
          <option value="">不映射别名</option>
          <option v-for="a in aliases" :key="a" :value="a">{{ a }} → #{{ room.messages[room.messages.length - 1]?.id }}</option>
        </select>
      </label>
      <span v-else class="muted">本地模拟 · 不调用模型</span>
      <button class="btn primary" :disabled="busy || !room.reply.trim()" @click="preview">{{ busy ? '解析中…' : '模拟发送' }}</button>
    </div>
    <p v-for="warning in room.warnings" :key="warning" role="status">{{ warning }}</p>
    <details v-if="room.actions.length">
      <summary>OneBot 动作 · {{ room.actions.length }} 条</summary>
      <details v-for="(action, index) in room.actions" :key="index">
        <summary>{{ index + 1 }} · {{ action.action }} · {{ action.result.status }}</summary>
        <pre>{{ JSON.stringify(action, null, 2) }}</pre>
      </details>
    </details>
  </section>
</template>

<script setup lang="ts">
import { computed, nextTick, ref, watch } from "vue";
import { previewOneBot } from "../api";
import { appendActions, inboundMessage, sandboxRoom, type newSandbox } from "../lib/observation";
import ReplayDraft from "./ReplayDraft.vue";

const props = defineProps<{ state: ReturnType<typeof newSandbox> }>();
const room = computed(() => props.state[props.state.room]);
const isPrivate = computed(() => props.state.room === "private" || (props.state.room === "trace" && props.state.tracePrivate));
const user = computed(() => isPrivate.value ? "20001" : props.state.user);
const aliases = computed(() => [...new Set(room.value.reply.match(/\bm_[0-9a-z]{5,}\b/g))]);
const history = ref<HTMLElement>();
const busy = ref(false);
const draft = ref(false);
const draftRequest = computed(() => ({
  messages: [
    { role: "system", content: "你是 Diana，正在参与模拟" + (isPrivate.value ? "私聊" : "群聊") + "。直接回复最后一条测试消息。需要引用时在开头写 <quote id=\"消息编号\"/>。" },
    ...room.value.messages.map(m => ({ role: m.bot ? "assistant" : "user", content: m.sender + " #" + m.id + " " + m.text }))
  ]
}));

watch(aliases, values => {
  if (!values.includes(room.value.alias)) room.value.alias = "";
});
watch(room, () => { draft.value = false; scroll(); });
function scroll() {
  void nextTick(() => { if (history.value) history.value.scrollTop = history.value.scrollHeight; });
}
function useDraft(text: string) {
  room.value.reply = text;
  draft.value = false;
}
function clear() {
  const state = props.state;
  state[state.room] = sandboxRoom();
  if (state.room === "trace") state.room = "group";
}
function addMessage() {
  const r = room.value;
  if (busy.value || !r.input.trim()) return;
  const id = (r.messages[r.messages.length - 1]?.id ?? 10000) + 1;
  const sender = user.value === "20001" ? "青禾" : "小鱼";
  const text = r.input.trim();
  const inbound = inboundMessage(id, user.value, sender, text, isPrivate.value);
  r.messages.push({ id, sender, text, inbound, reactions: [] });
  r.input = "";
  r.alias = "";
  r.warnings = [];
  draft.value = false;
  scroll();
}
async function preview() {
  if (busy.value) return;
  const r = room.value;
  busy.value = true;
  try {
    const result = await previewOneBot({
      kind: isPrivate.value ? "private" : "group", user_id: user.value, message_ids: r.messages.slice(-500).map(m => m.id), text: r.reply, alias: r.alias
    });
    appendActions(r.messages, result.actions);
    r.actions.push(...result.actions);
    r.warnings = result.warnings;
    if (result.actions.length) r.reply = "";
    draft.value = false;
    scroll();
  } catch (e) {
    r.warnings = [String(e)];
  } finally {
    busy.value = false;
  }
}
</script>

<style scoped>
.sandbox { display: grid; grid-template-columns: minmax(0,1fr); gap: 12px; }
.bar, .tools { display: flex; align-items: center; justify-content: space-between; gap: 8px; }
.bar select { width: auto; max-width: 100%; }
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
