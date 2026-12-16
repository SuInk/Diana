<!-- Copyright (c) 2025-now SuInk.
     Licensed under the Limited Redistribution License in the repository root. -->

<template>
  <div class="debug-trace-panel">
    <section v-if="memories?.length" class="event-memories" aria-label="本轮调用的长期记忆">
      <button
        class="event-memory-toggle"
        type="button"
        :aria-expanded="memoriesOpen ? 'true' : 'false'"
        @click="memoriesOpen = !memoriesOpen"
      >
        <ChevronDown :size="13" :class="{ 'trace-chevron-open': memoriesOpen }" aria-hidden="true" />
        本轮调用的长期记忆（{{ memories.length }}）
        <span v-if="!memoriesOpen" class="event-memory-peek muted">{{ memoryPeek(memories) }}</span>
      </button>
      <div v-if="memoriesOpen" class="event-memory-list">
        <EventMemoryList :memories="memories" />
      </div>
    </section>

    <section v-if="temporary?.length" class="event-memories temporary" aria-label="本轮调用的临时记忆">
      <button
        class="event-memory-toggle"
        type="button"
        :aria-expanded="temporaryOpen ? 'true' : 'false'"
        @click="temporaryOpen = !temporaryOpen"
      >
        <ChevronDown :size="13" :class="{ 'trace-chevron-open': temporaryOpen }" aria-hidden="true" />
        本轮调用的临时记忆（{{ temporary.length }}）
      </button>
      <div v-if="temporaryOpen" class="event-memory-list">
        <EventMemoryList :temporary="temporary" />
      </div>
    </section>
    <div v-if="loading" class="debug-trace-empty muted" role="status">正在读取调试记录</div>
    <div v-else-if="error" class="debug-trace-empty" role="alert">
      {{ error }} <button class="btn small" type="button" @click="$emit('retry')">重新加载</button>
    </div>
    <div v-else-if="!rows.length" class="debug-trace-empty muted">{{ reason || "这条事件没有调试记录。" }}</div>
    <ol v-else class="debug-trace-list">
      <li v-for="({ step, title, tools, summary, search }, index) in rows" :key="step.id" class="debug-trace-step">
        <div class="debug-step-header">
          <span class="debug-step-index mono">{{ index + 1 }}</span>
          <strong>{{ title }}</strong>
          <span class="muted mono">{{ formatClock(step.created_at) }}</span>
          <span v-if="Number(step.metadata?.duration_ms) > 0" class="muted">{{ observationDuration(Number(step.metadata?.duration_ms)) }}</span>
        </div>
        <p v-if="summary" class="debug-step-summary">{{ summary }}</p>
        <div v-if="step.action === 'cross_group_context' && traceJSON(step, 'selected_messages')" class="debug-payload">
          <span>补入历史的消息</span>
          <pre>{{ traceJSON(step, "selected_messages") }}</pre>
        </div>
        <div v-if="traceJSON(step, 'request')" class="debug-payload">
          <span>模型请求上下文</span>
          <pre>{{ traceJSON(step, "request") }}</pre>
        </div>
        <div v-else-if="omittedBytes(step)" class="debug-payload">
          <span>模型请求上下文</span>
          <p class="debug-step-summary">
            <button class="btn small" type="button" :disabled="stepLoading[step.id]" @click="loadRequest(step.id)">
              {{ stepLoading[step.id] ? "正在加载" : `加载（${formatBytes(omittedBytes(step))}）` }}
            </button>
            <span v-if="stepErrors[step.id]" class="debug-step-error">{{ stepErrors[step.id] }}</span>
          </p>
        </div>
        <div v-if="traceJSON(step, 'response')" class="debug-payload">
          <span>模型响应</span>
          <pre>{{ traceJSON(step, "response") }}</pre>
        </div>
        <details v-if="tools.length" class="debug-payload debug-tools">
          <summary>可用工具 {{ tools.length }} 个</summary>
          <p class="mono">{{ tools.join("、") }}</p>
        </details>
        <div v-if="traceText(step, 'notice')" class="debug-payload">
          <span>{{ step.metadata?.notice_sent ? "发进聊天的提示" : "未发出的提示" }}</span>
          <pre>{{ traceText(step, "notice") }}</pre>
        </div>
        <div v-if="search" class="debug-payload">
          <span>搜索 API</span>
          <pre>{{ search }}</pre>
        </div>
        <div v-if="traceJSON(step, 'tool_input')" class="debug-payload">
          <span>工具参数</span>
          <pre>{{ traceJSON(step, "tool_input") }}</pre>
        </div>
        <div v-if="traceText(step, 'tool_output')" class="debug-payload">
          <span>工具结果</span>
          <pre>{{ traceText(step, "tool_output") }}</pre>
        </div>
        <div v-if="traceText(step, 'error')" class="debug-payload err">
          <span>错误</span>
          <pre>{{ traceText(step, "error") }}</pre>
        </div>
      </li>
    </ol>
  </div>
</template>

<script setup lang="ts">
import { computed, reactive, ref } from "vue";
import { ChevronDown } from "@lucide/vue";
import type { AppLogEntry, AssistantEventTraceResponse } from "../api";
import { formatClock } from "../lib/format";
import { debugSteps, memoryPeek, observationDuration } from "../lib/observation";
import EventMemoryList from "./EventMemoryList.vue";

const props = defineProps<{
  trace?: AssistantEventTraceResponse;
  taskId?: string;
  loading?: boolean;
  error?: string;
  reason?: string;
  /** 列表里超大的 request 没下发，点开时按步取回。 */
  loadStep?: (stepID: string) => Promise<void>;
}>();
defineEmits<{ retry: [] }>();
const rows = computed(() => debugSteps(props.trace?.steps ?? [], props.taskId));
const memories = computed(() => props.taskId ? [] : props.trace?.memories ?? []);
const temporary = computed(() => props.taskId ? [] : props.trace?.temporary_memories ?? []);
const memoriesOpen = ref(false);
const temporaryOpen = ref(false);
const stepLoading = reactive<Record<string, boolean>>({});
const stepErrors = reactive<Record<string, string>>({});

function omittedBytes(step: AppLogEntry): number {
  return Number(step.metadata?.request_omitted_bytes) || 0;
}

function formatBytes(bytes: number): string {
  return bytes >= 1 << 20 ? `${(bytes / (1 << 20)).toFixed(1)} MB` : `${Math.max(1, Math.round(bytes / 1024))} KB`;
}

async function loadRequest(stepID: string) {
  if (!props.loadStep || stepLoading[stepID]) return;
  stepLoading[stepID] = true;
  delete stepErrors[stepID];
  try {
    await props.loadStep(stepID);
  } catch (error) {
    stepErrors[stepID] = error instanceof Error ? error.message : "读取这一步失败";
  } finally {
    stepLoading[stepID] = false;
  }
}

function traceJSON(step: AppLogEntry, key: string): string {
  const value = step.metadata?.[key];
  if (value === undefined || value === null) return "";
  if (Array.isArray(value) && value.length === 0) return "";
  if (typeof value === "object" && !Array.isArray(value) && Object.keys(value as Record<string, unknown>).length === 0) return "";
  try {
    return JSON.stringify(value, null, 2);
  } catch {
    return String(value);
  }
}

function traceText(step: AppLogEntry, key: string): string {
  const value = step.metadata?.[key];
  return value === undefined || value === null ? "" : String(value);
}

</script>

<style scoped>
.trace-chevron-open {
  transform: rotate(180deg);
}

.debug-trace-panel {
  margin-top: 4px;
}

.debug-trace-empty {
  padding: 18px 0;
  font-size: 12px;
}

.debug-trace-list {
  margin: 0;
  padding: 0;
  list-style: none;
}

.debug-trace-step {
  padding: 16px 0;
  border-bottom: 1px solid var(--border);
}

.debug-trace-step:last-child {
  border-bottom: 0;
}

.debug-step-header {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px 12px;
  font-size: 12px;
}

.debug-step-index {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 24px;
  height: 24px;
  border: 1px solid var(--border-strong);
  border-radius: 4px;
  color: var(--muted);
}

.debug-step-summary {
  margin: 8px 0 0 36px;
  color: var(--muted);
  font-size: 12px;
}

.debug-payload {
  margin: 12px 0 0 36px;
}

.debug-payload > span {
  display: block;
  margin-bottom: 6px;
  color: var(--muted);
  font-size: 11px;
}

.debug-payload pre {
  max-height: 520px;
  margin: 0;
  padding: 12px;
  overflow: auto;
  border: 1px solid var(--border);
  border-radius: 4px;
  background: var(--surface-2);
  color: var(--text);
  font-family: var(--font-mono);
  font-size: 11px;
  line-height: 1.55;
  white-space: pre-wrap;
  overflow-wrap: anywhere;
}

.debug-tools > summary {
  cursor: pointer;
  color: var(--muted);
  font-size: 12px;
}

.debug-tools > p {
  margin: 6px 0 0;
  font-size: 12px;
  line-height: 1.7;
  word-break: break-all;
}

.debug-payload.err pre {
  border-color: color-mix(in srgb, var(--err) 36%, var(--border));
}

.debug-step-error {
  margin-left: 8px;
  color: var(--err);
}

.event-memories {
  margin-top: 12px;
  padding: 10px 12px;
  border: 1px solid var(--border);
  border-radius: 6px;
  background: color-mix(in srgb, var(--surface-2) 72%, transparent);
}

/* 收起时整块只占一行；展开后才让出空间给条目。 */
.event-memory-toggle {
  display: flex;
  align-items: center;
  gap: 6px;
  width: 100%;
  padding: 0;
  border: 0;
  background: none;
  color: var(--muted);
  font: inherit;
  font-size: 12px;
  text-align: left;
  cursor: pointer;
}

.event-memory-toggle:hover {
  color: var(--text);
}

.event-memory-peek {
  overflow: hidden;
  flex: 1;
  min-width: 0;
  font-size: 11px;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.event-memory-list {
  display: grid;
  margin-top: 8px;
  gap: 6px;
}

@media(max-width: 600px) {
  .debug-step-summary, .debug-payload { margin-left: 0; }
}
</style>
