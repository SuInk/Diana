<!-- Copyright (c) 2025-now SuInk.
     Licensed under the Limited Redistribution License in the repository root. -->

<template>
  <Modal v-if="event" title="事件观测" wide initial-focus=".modal-header button" @close="emit('close')">
    <section class="observation">
      <slot />
      <p v-if="loading" class="muted" role="status">正在读取调用记录…</p>
      <div v-else-if="error" role="alert" class="line failed">
        {{ error }}<button class="btn small" @click="emit('retry')">重新加载</button>
      </div>
      <p v-else-if="!rows.length" class="muted">{{ reason || '这条消息没有调用记录。' }}</p>
      <ol v-else aria-label="调用时间线">
        <li v-for="row in rows" :key="row.step.id" :class="{failed: row.failed}">
          <button class="step" type="button" :aria-expanded="expanded === row.step.id"
            @click="expanded = expanded === row.step.id ? '' : row.step.id">
            <ChevronDown :size="15" aria-hidden="true" />
            <span class="title">
              <strong>{{ stepName(row) }}</strong>
              <span v-if="row.failed && !row.title.includes('失败')" class="failed">失败</span>
              <small v-if="row.model && row.kind === '模型'">{{ row.model }}</small>
              <small v-if="row.tokens">{{ row.tokens.toLocaleString() }} tokens</small>
            </span>
            <span class="track" aria-hidden="true"><i v-if="row.width" :style="{width: row.width + '%'}" /></span>
            <span class="time">{{ row.duration ? duration(row.duration) : formatClock(row.step.created_at) }}</span>
          </button>
          <div v-if="expanded === row.step.id" class="detail">
            <div class="line muted">
              <span>{{ formatTime(row.step.created_at) }}</span>
              <span v-if="row.meta.ttft_ms">首字 {{ duration(Number(row.meta.ttft_ms)) }}</span>
            </div>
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
            <pre v-if="row.meta.error" class="failed">{{ row.meta.error }}</pre>
            <pre v-if="row.output || row.meta.tool_output || row.meta.response">{{ row.output || format(row.meta.tool_output ?? row.meta.response) }}</pre>
            <details v-if="row.meta.request || row.meta.tool_input">
              <summary>{{ row.meta.tool_input ? '工具参数' : '原始请求' }}</summary>
              <pre>{{ format(row.meta.request ?? row.meta.tool_input) }}</pre>
            </details>
            <details><summary>完整记录</summary><pre>{{ format(row.step) }}</pre></details>
          </div>
        </li>
      </ol>
    </section>
    <template #footer>
      <button class="btn small" :disabled="loading" @click="showSimulation">{{ state.trace.messages.length ? '继续模拟' : event.reply ? '用这条回复模拟' : '模拟对话' }}</button>
    </template>
  </Modal>
  <Modal v-if="!event || simulating" title="模拟" wide initial-focus=".modal-header button"
    @close="event ? simulating = false : emit('close')">
    <ChatSimulation :state="state" :event="event" />
  </Modal>
</template>

<script setup lang="ts">
import { computed, ref } from "vue";
import { ChevronDown } from "@lucide/vue";
import { formatClock, formatTime } from "../lib/format";
import type { AppLogEntry, AssistantEventDetail, ReplayRequest } from "../api";
import { newSimulation, observationSteps, replyStages, simulationRoom, textMessages } from "../lib/observation";
import Modal from "./Modal.vue";
import ChatSimulation from "./ChatSimulation.vue";
import ReplayDraft from "./ReplayDraft.vue";

const props = defineProps<{ event?: AssistantEventDetail; steps: AppLogEntry[]; loading?: boolean; reason?: string; error?: string }>();
const emit = defineEmits<{ close: []; retry: [] }>();
const state = ref(newSimulation());
const simulating = ref(false);
const expanded = ref("");
const rows = computed(() => observationSteps(props.steps));
const stages = computed(() => replyStages(rows.value.find(row => row.meta.phase === "reply_timeline")?.meta.stages));
const replyStep = computed(() => [...rows.value].reverse().find(row => row.replayable && row.meta.purpose === "reply" && !row.meta.subtask_id));
function stepName(row: ReturnType<typeof observationSteps>[number]) {
  const prefix = row.meta.subtask_id ? "子任务 · " : "";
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

function showSimulation() {
  if (state.value.trace.messages.length) simulating.value = true;
  else sendToSimulation(props.event?.reply || "", savedRequest(replyStep.value));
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
function duration(value?: number) {
  return !value ? "0 ms" : value < 1000 ? value + " ms" : (value / 1000).toFixed(2) + " s";
}
function format(value: unknown) {
  return typeof value === "string" ? value : JSON.stringify(value, null, 2);
}
</script>

<style scoped>
.observation, .detail, .stages { display: grid; grid-template-columns: minmax(0, 1fr); gap: 12px; font-size: 13px; line-height: 1.55; overflow-wrap: anywhere; }
ol, p { list-style: none; margin: 0; padding: 0; }
li { border-top: 1px solid var(--border); }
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
pre { margin: 0; overflow: auto; white-space: pre-wrap; overflow-wrap: anywhere; background: var(--surface-2); padding: 12px; font-size: 11px; max-height: 360px; }
@media(max-width: 540px) {
  .step { gap: 6px; grid-template-columns: 16px minmax(0, 1fr) 64px; }
  .track { grid-row: 2; grid-column: 2; }
  .track:empty { display: none; }
  .time { grid-column: 3; }
  .detail { padding-left: 4px; }
}
</style>
