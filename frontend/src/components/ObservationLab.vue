<!-- Copyright (c) 2025-now SuInk.
     Licensed under the Limited Redistribution License in the repository root. -->

<template>
  <Modal v-if="event" :title="taskId ? '子任务观测' : '事件观测'" wide initial-focus=".modal-header button" @close="emit('close')">
    <section class="observation">
      <slot />
      <p v-if="loading" class="muted" role="status">正在读取调用记录…</p>
      <div v-else-if="error" role="alert" class="line failed">
        {{ error }}<button class="btn small" @click="emit('retry')">重新加载</button>
      </div>
      <div v-if="!taskId && (memories.length || temporary.length)" class="recall">
        <button class="step" type="button" :aria-expanded="memoryOpen" @click="memoryOpen = !memoryOpen">
          <ChevronDown :size="15" aria-hidden="true" />
          <span class="title">
            <strong>记忆召回</strong>
            <small v-if="memories.length">长期 {{ memories.length }}</small>
            <small v-if="temporary.length">临时 {{ temporary.length }}</small>
          </span>
          <small v-if="!memoryOpen" class="peek muted">{{ memoryPeek(memories) }}</small>
        </button>
        <div v-if="memoryOpen" class="detail">
          <EventMemoryList :memories="memories" :temporary="temporary" />
        </div>
      </div>
      <p v-if="!loading && !error && !rows.length" class="muted">{{ reason || '这条消息没有调用记录。' }}</p>
      <ol v-if="rows.length" aria-label="调用时间线">
        <li v-for="row in rows" :key="row.step.id" :class="{failed: row.failed}" :data-step="row.step.id">
          <button class="step" type="button" :aria-expanded="expanded === row.step.id"
            @click="toggle(row.step.id)">
            <ChevronDown :size="15" aria-hidden="true" />
            <span class="title">
              <strong>{{ stepName(row) }}</strong>
              <span v-if="row.failed && !row.title.includes('失败')" class="failed">失败</span>
              <small v-if="row.model && row.kind === '模型'">{{ row.model }}</small>
              <small v-if="row.tools.length">可用工具 {{ row.tools.length }} 个</small>
              <small v-if="row.tokens"><BigNumber :value="row.tokens" /> tokens</small>
            </span>
            <span class="track" aria-hidden="true"><i v-if="row.width" :style="{width: row.width + '%'}" /></span>
            <span class="time">{{ row.duration ? duration(row.duration) : formatClock(row.step.created_at) }}</span>
          </button>
          <div v-if="expanded === row.step.id" class="detail">
            <div class="line muted">
              <span>{{ formatTime(row.step.created_at) }}</span>
              <span v-if="row.meta.ttft_ms">首字 {{ duration(Number(row.meta.ttft_ms)) }}</span>
            </div>
            <p v-if="summary" class="muted">{{ summary }}</p>
            <div v-if="row.kind === '投递' && stages.length" class="stages">
              <small class="muted">从收到消息起</small>
              <div v-for="stage in stages" :key="stage.name" class="line">
                <span>{{ stage.name }}</span><span>{{ duration(stage.ms) }}</span>
              </div>
            </div>
            <div v-if="row.kind === '模型' && (row.replayable || row.output)" class="line">
              <ReplayDraft v-if="row.replayable" :request="row.request" :model="row.model"
                :provider="String(row.meta.provider ?? '')" :original="row.output || format(row.meta.response ?? row.meta.error)"
                @use="sendToSimulation" />
              <button v-if="row.output" class="btn small" @click="sendToSimulation(row.output, savedRequest(row))">放入模拟</button>
            </div>
            <div v-if="row.meta.error" class="failed">错误<pre>{{ format(row.meta.error) }}</pre></div>
            <div v-if="row.meta.notice">
              {{ row.meta.notice_sent ? "发进聊天的提示" : "未发出的提示" }}
              <pre>{{ row.meta.notice }}</pre>
            </div>
            <div v-if="row.tools.length">
              可用工具
              <pre>{{ row.tools.join("、") }}</pre>
            </div>
            <div v-if="row.meta.tool_input && Object.keys(row.meta.tool_input).length">工具参数<pre>{{ format(row.meta.tool_input) }}</pre></div>
            <div v-if="searchAPIs">搜索 API<pre>{{ searchAPIs }}</pre></div>
            <div v-if="row.meta.tool_output">工具结果<pre>{{ format(row.meta.tool_output) }}</pre></div>
            <details v-if="row.meta.selected_messages && Object.keys(row.meta.selected_messages).length">
              <summary>补入历史的消息</summary><pre>{{ format(row.meta.selected_messages) }}</pre>
            </details>
            <details v-if="row.meta.request && Object.keys(row.meta.request).length">
              <summary>模型请求上下文</summary><pre>{{ format(row.meta.request) }}</pre>
            </details>
            <p v-else-if="omitted(row.step)" class="muted" role="status">
              {{ stepErrors[row.step.id] || "正在加载模型请求上下文…" }}
              <button v-if="stepErrors[row.step.id]" class="btn small" @click="loadRequest(row.step.id)">重新加载</button>
            </p>
            <div v-if="row.meta.response">模型响应<pre>{{ format(row.meta.response) }}</pre></div>
            <details><summary>完整记录</summary><pre>{{ format(row.step) }}</pre></details>
          </div>
        </li>
      </ol>
    </section>
    <template v-if="!taskId" #footer>
      <button class="btn small" :disabled="loading" @click="showSimulation">{{ state.trace.messages.length ? '继续模拟' : event.reply ? '用这条回复模拟' : '模拟对话' }}</button>
    </template>
    <template v-else-if="lastTaskModel" #footer>
      <button class="btn small" :disabled="loading" @click="replayLastRound">重放最后一轮</button>
    </template>
  </Modal>
  <Modal v-if="!event || simulating" title="模拟" wide initial-focus=".modal-header button"
    @close="event ? simulating = false : emit('close')">
    <ChatSimulation :state="state" :event="event" />
  </Modal>
</template>

<script setup lang="ts">
import { computed, nextTick, reactive, ref } from "vue";
import BigNumber from "./BigNumber.vue";
import { ChevronDown } from "@lucide/vue";
import { formatClock, formatTime } from "../lib/format";
import EventMemoryList from "./EventMemoryList.vue";
import type { AppLogEntry, AssistantEventTraceResponse, AssistantEventDetail, ReplayRequest } from "../api";
import { memoryPeek, newSimulation, observationDuration as duration, observationSteps, replyStages, simulationRoom, textMessages, traceSearchAPIs, traceSummary } from "../lib/observation";
import Modal from "./Modal.vue";
import ChatSimulation from "./ChatSimulation.vue";
import ReplayDraft from "./ReplayDraft.vue";

const props = defineProps<{
  event?: AssistantEventDetail; taskId?: string; trace?: AssistantEventTraceResponse; loading?: boolean; reason?: string; error?: string;
  /** 列表里超大的 request 没下发，展开那一步或模拟时按步取回。 */
  loadStep?: (stepID: string) => Promise<void>;
}>();
const emit = defineEmits<{ close: []; retry: [] }>();
const state = ref(newSimulation());
const simulating = ref(false);
const expanded = ref("");
const memoryOpen = ref(false);
const memories = computed(() => props.trace?.memories ?? props.event?.memories ?? []);
const temporary = computed(() => props.trace?.temporary_memories ?? props.event?.temporary_memories ?? []);
const rows = computed(() => observationSteps(props.trace?.steps ?? [], props.taskId));
const selected = computed(() => rows.value.find(row => row.step.id === expanded.value));
const summary = computed(() => selected.value && traceSummary(selected.value.step));
const searchAPIs = computed(() => selected.value && traceSearchAPIs(selected.value.step));
const stages = computed(() => replyStages(selected.value?.meta.stages));
const replyStep = computed(() => [...rows.value].reverse().find(row => row.replayable && row.meta.purpose === "reply" && !row.meta.subtask_id));
// 后台任务没有「这条回复」可模拟，模拟就是拿它最后一次模型请求重放。
const lastTaskModel = computed(() => props.taskId ? [...rows.value].reverse().find(row => row.kind === "模型") : undefined);
const stepErrors = reactive<Record<string, string>>({});
const stepLoading = new Set<string>();

function omitted(step: AppLogEntry) {
  return Number(step.metadata?.request_omitted_bytes) > 0 && !step.metadata?.request;
}

async function loadRequest(stepID: string) {
  if (!props.loadStep || stepLoading.has(stepID)) return;
  stepLoading.add(stepID);
  delete stepErrors[stepID];
  try {
    await props.loadStep(stepID);
  } catch (error) {
    stepErrors[stepID] = error instanceof Error ? error.message : "读取这一步失败";
  } finally {
    stepLoading.delete(stepID);
  }
}

function toggle(stepID: string) {
  expanded.value = expanded.value === stepID ? "" : stepID;
  const row = rows.value.find(item => item.step.id === stepID);
  if (expanded.value && row && omitted(row.step)) void loadRequest(stepID);
}
async function replayLastRound() {
  const row = lastTaskModel.value;
  if (!row) return;
  if (expanded.value !== row.step.id) toggle(row.step.id);
  await nextTick();
  document.querySelector(`[data-step="${CSS.escape(row.step.id)}"]`)?.scrollIntoView({ block: "start", behavior: "smooth" });
}
function stepName(row: ReturnType<typeof observationSteps>[number]) {
  const prefix = !props.taskId && row.meta.subtask_id ? "子任务 · " : "";
  if (row.kind === "模型") {
    if (row.meta.purpose === "reply") return prefix + "生成回复";
    if (row.meta.purpose === "intent") return prefix + "判断是否回复";
    return prefix + "模型请求";
  }
  if (row.kind === "工具") return prefix + row.title + (row.meta.phase === "agent_tool_started" ? "（未完成）" : "");
  return prefix + row.title;
}

function savedRequest(row?: ReturnType<typeof observationSteps>[number]): Partial<ReplayRequest> | undefined {
  if (!row?.replayable) return;
  return {
    messages: textMessages(row.request), model: row.model,
    temperature: typeof row.request.temperature === "number" ? row.request.temperature : undefined,
    max_output_tokens: Number(row.request.max_output_tokens) || undefined
  };
}

async function showSimulation() {
  if (state.value.trace.messages.length) {
    simulating.value = true;
    return;
  }
  const pending = [...rows.value].reverse().find(row => row.meta.purpose === "reply" && !row.meta.subtask_id);
  if (!replyStep.value && pending && omitted(pending.step)) await loadRequest(pending.step.id);
  sendToSimulation(props.event?.reply || "", savedRequest(replyStep.value));
}
function sendToSimulation(text: string, source?: Partial<ReplayRequest>) {
  const s = state.value;
  s.trace = simulationRoom();
  s.trace.source = source;
  s.tracePrivate = props.event?.kind === "private";
  s.room = "trace";
  s.trace.messages.push({ id: 10001, sender: props.event?.sender_name || "测试用户", text: props.event?.text || "测试消息", reactions: [] });
  s.trace.reply = text;
  const aliases = [...new Set(text.match(/\bm_[0-9a-z]{5,}\b/g))];
  if (aliases.length === 1) s.trace.alias = aliases[0];
  simulating.value = true;
}
function format(value: unknown) {
  return typeof value === "string" ? value : JSON.stringify(value, null, 2);
}
</script>

<style scoped>
.observation, .detail, .stages { display: grid; grid-template-columns: minmax(0, 1fr); gap: 12px; font-size: 13px; line-height: 1.55; overflow-wrap: anywhere; }
ol, p { list-style: none; margin: 0; padding: 0; }
.recall { margin-bottom: -12px; }
.recall .step { grid-template-columns: 16px auto minmax(0, 1fr); }
.peek { text-overflow: ellipsis; overflow: hidden; white-space: nowrap; }
li, .recall { border-top: 1px solid var(--border); }
.line, .title { display: flex; align-items: center; gap: 6px 12px; flex-wrap: wrap; }
.step { display: grid; align-items: center; gap: 10px; grid-template-columns: 16px minmax(0, 1fr) 20% 64px; width: 100%; background: none; text-align: left; border: none; color: inherit; font: inherit; cursor: pointer; padding: 13px 4px; }
.step:hover, .step[aria-expanded=true] { background: var(--surface-2); }
.step svg { color: var(--muted); transform: rotate(-90deg); }
.step[aria-expanded=true] svg { transform: none; }
.title small, .time, summary { color: var(--muted); font-size: 12px; }
.time { text-align: right; font-variant-numeric: tabular-nums; }
.track i { display: block; min-width: 2px; height: 5px; border-radius: 5px; background: var(--accent); }
.failed { color: var(--err); }
.failed .track i { background: var(--err); }
.detail { padding: 12px 4px 16px 30px; color: var(--text); }
.stages { gap: 4px; }
.stages .line { justify-content: space-between; }
summary { cursor: pointer; }
pre { margin: 5px 0 0; overflow: auto; white-space: pre-wrap; overflow-wrap: anywhere; background: var(--surface-2); padding: 12px; font-size: 11px; max-height: 360px; }
@media(max-width: 540px) {
  .peek { display: none; }
  .step { gap: 6px; grid-template-columns: 16px minmax(0, 1fr) 64px; }
  .track { grid-row: 2; grid-column: 2; }
  .track:empty { display: none; }
  .time { grid-column: 3; }
  .detail { padding-left: 4px; }
}
</style>
