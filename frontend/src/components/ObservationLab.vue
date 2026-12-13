<!-- Copyright (c) 2025-now SuInk.
     Licensed under the Limited Redistribution License in the repository root. -->

<template>
  <Modal v-if="open" :title="event ? '事件观测' : '模拟'" wide fixed-height @close="close">
    <div class="lab">
      <template v-if="event">
        <div class="view-tabs">
          <nav class="segmented" aria-label="观测视图">
            <button type="button" :class="{active: view === 'timeline'}" @click="view = 'timeline'">时间线回放</button>
            <button type="button" :class="{active: view === 'simulation'}" @click="showSimulation">模拟</button>
          </nav>
        </div>
        <div v-show="view === 'timeline'" class="trace">
          <div class="summary">
            <strong>{{ event.sender_name || '收到消息' }}</strong>
            <span>{{ event.text || '无文字内容' }}</span>
          </div>
          <div v-if="stages.length" class="milestones" aria-label="从收到消息起的各阶段用时">
            <div v-for="stage in stages" :key="stage.name">
              <small>{{ stage.name }}</small><strong>{{ stage.ms ? duration(stage.ms) : "0 ms" }}</strong>
            </div>
          </div>
          <p v-if="loading" class="muted">正在读取调试记录…</p>
          <p v-else-if="!rows.length" class="muted">{{ reason || '这条事件没有保存调用详情。开启调试记录后可回放新事件。' }}</p>
          <div v-else-if="selected" class="split">
            <aside ref="timeline" aria-label="调用时间线">
              <div class="caption">{{ rows.length }} 步 · {{ duration(event.duration_ms) }}</div>
              <button v-for="(row, i) in rows" :key="row.step.id" type="button" class="step"
                :class="{current: row === selected, failed: row.step.level === 'error' || !!row.meta.error, tool: row.kind === '工具'}"
                :aria-pressed="row === selected" @click="selectedID = row.step.id">
                <div class="line"><small>{{ i + 1 }} · {{ row.meta.subtask_id ? '子任务' : '' }}{{ row.kind }}</small><small>{{ duration(row.duration) }}</small></div>
                <strong>{{ row.title }}</strong>
                <div class="track"><i :style="{left: Math.min(99, row.offset) + '%', width: row.width + '%'}" /></div>
              </button>
            </aside>
            <section :key="selected.step.id" class="detail">
              <div class="line">
                <strong>{{ selected.title }}</strong>
                <time>{{ new Date(selected.step.created_at).toLocaleTimeString() }}</time>
              </div>
              <div class="metrics">
                <span>{{ selected.step.message }}</span>
                <span v-if="selected.meta.purpose">{{ selected.meta.purpose }}</span>
                <span v-if="selected.meta.ttft_ms">首字 {{ duration(Number(selected.meta.ttft_ms)) }}</span>
                <span v-if="selected.tokens">{{ selected.tokens.toLocaleString() }} tokens</span>
              </div>
              <div v-if="selected.kind === '投递'">
                <div v-for="(stage, index) in stages" :key="stage.name" class="line">
                  <span>{{ stage.name }}</span><small>+{{ stage.ms - (stages[index - 1]?.ms ?? 0) }} ms</small>
                </div>
              </div>
              <div v-if="selected.meta.error" class="failure">{{ selected.meta.error }}</div>
              <template v-if="selected.output || selected.meta.tool_output || selected.meta.response">
                <strong>{{ selected.kind === '工具' ? '工具结果' : '原始结果' }}</strong>
                <pre>{{ selected.output || format(selected.meta.tool_output ?? selected.meta.response) }}</pre>
              </template>
              <div class="actions">
                <ReplayDraft v-if="selected.replayable" :request="selected.request" :model="selected.model"
                  :provider="String(selected.meta.provider ?? '')" :original="selected.output || format(selected.meta.response ?? selected.meta.error)"
                  @use="sendToSimulation" />
                <button v-if="selected.output" class="btn small" @click="sendToSimulation(selected.output, savedRequest(selected))">放入模拟</button>
              </div>
              <details v-if="selected.meta.request || selected.meta.tool_input">
                <summary>{{ selected.kind === '工具' ? '工具参数' : '原始请求' }}</summary>
                <pre>{{ format(selected.meta.request ?? selected.meta.tool_input) }}</pre>
              </details>
              <details>
                <summary>完整记录</summary>
                <pre>{{ format(selected.step) }}</pre>
              </details>
            </section>
          </div>
          <div class="delivery">
            <div class="line">
              <strong>{{ event.error ? '处理失败' : event.reply ? '实际回复' : '处理结果' }}</strong>
              <button v-if="event.reply" class="btn small" @click="sendToSimulation(event.reply, savedRequest(replyStep))">放入模拟</button>
            </div>
            <div>{{ event.error || event.reply || event.reason || event.decision || '暂无结果' }}</div>
          </div>
        </div>
      </template>
      <ChatSimulation v-if="view === 'simulation' || !event" :state="state" :event="event" />
    </div>
  </Modal>
</template>

<script setup lang="ts">
import { computed, ref, watch } from "vue";
import type { AppLogEntry, AssistantEventDetail, ReplayRequest } from "../api";
import { newSimulation, observationSteps, replyStages, simulationRoom, textMessages } from "../lib/observation";
import Modal from "./Modal.vue";
import ChatSimulation from "./ChatSimulation.vue";
import ReplayDraft from "./ReplayDraft.vue";

const props = defineProps<{ event?: AssistantEventDetail; steps: AppLogEntry[]; loading?: boolean; reason?: string; open: boolean }>();
const emit = defineEmits<{ close: [] }>();
const state = ref(newSimulation());
const view = ref<"timeline" | "simulation">("timeline");
const timeline = ref<HTMLElement>();
const selectedID = ref("");
const rows = computed(() => observationSteps(props.steps));
const stages = computed(() => replyStages(rows.value.find(row => row.meta.phase === "reply_timeline")?.meta.stages));
const replyStep = computed(() => [...rows.value].reverse().find(row => row.replayable && row.meta.purpose === "reply" && !row.meta.subtask_id));
const selected = computed(() => rows.value.find(row => row.step.id === selectedID.value)
  ?? replyStep.value ?? rows.value.find(row => row.replayable) ?? rows.value[0]);

function savedRequest(row?: ReturnType<typeof observationSteps>[number]): Partial<ReplayRequest> | undefined {
  if (!row?.replayable) return;
  return {
    messages: textMessages(row.request), model: row.model,
    temperature: typeof row.request.temperature === "number" ? row.request.temperature : undefined,
    max_output_tokens: Number(row.request.max_output_tokens) || undefined
  };
}

watch([timeline, view], () => {
  if (view.value === "timeline") {
    timeline.value?.querySelector(".current")?.scrollIntoView({ block: "nearest", inline: "nearest" });
  }
}, { flush: "post" });

function close() {
  state.value.trace = simulationRoom();
  if (state.value.room === "trace") state.value.room = "group";
  selectedID.value = "";
  view.value = "timeline";
  emit("close");
}
function showSimulation() {
  if (state.value.trace.messages.length || !props.event?.text) {
    view.value = "simulation";
    return;
  }
  sendToSimulation("", savedRequest(replyStep.value));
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
  view.value = "simulation";
}
function duration(value?: number) {
  return !value ? "—" : value < 1000 ? value + " ms" : (value / 1000).toFixed(2) + " s";
}
function format(value: unknown) {
  return typeof value === "string" ? value : JSON.stringify(value, null, 2);
}
</script>

<style scoped>
.lab, .trace, .detail, .delivery { display: grid; gap: 14px; grid-template-columns: minmax(0, 1fr); align-content: start; }
.lab { font-size: 13px; line-height: 1.55; overflow-wrap: anywhere; }
.view-tabs { position: sticky; top: -18px; padding: 10px 0; margin: -10px 0; background: var(--surface); z-index: 2; }
nav { max-width: 100%; overflow-x: auto; }
.summary, .metrics, .actions, .line { display: flex; gap: 8px; align-items: center; flex-wrap: wrap; }
.milestones { display: flex; gap: 16px; overflow-x: auto; white-space: nowrap; }
.milestones > div { display: grid; gap: 2px; flex: 1; }
.milestones strong { font-variant-numeric: tabular-nums; }
.milestones > div:last-child strong { color: var(--accent-strong); }
.summary { padding-bottom: 12px; border-bottom: 1px solid var(--border); max-height: 110px; overflow: auto; }
.line { justify-content: space-between; }
.split { display: grid; grid-template-columns: minmax(175px, 31%) minmax(0, 1fr); gap: 18px; }
aside, .detail { max-height: min(43vh, 420px); overflow: auto; scrollbar-width: thin; padding-right: 4px; }
.step { display: grid; width: 100%; text-align: left; padding: 9px 11px; gap: 3px; border: 1px solid transparent; background: none; color: var(--text); cursor: pointer; border-radius: 9px; }
.step:hover { background: var(--surface-1); }
.step.current { background: var(--accent-soft); border-color: var(--accent); }
.step strong { font-weight: 550; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.track { position: relative; height: 4px; margin: 4px 0 1px; overflow: hidden; background: var(--border); border-radius: 3px; }
.track i { position: absolute; background: var(--accent); min-width: 3px; height: 100%; border-radius: 3px; }
.tool i { background: #7292d1; }
.failed i { background: var(--danger); }
.caption, .metrics, small, time { color: var(--text-secondary); font-size: 12px; font-variant-numeric: tabular-nums; }
.caption { padding: 0 10px 6px; position: sticky; top: 0; z-index: 1; background: var(--surface); }
.detail { gap: 10px; }
.detail > .line strong { font-size: 16px; }
.failure { color: var(--danger); }
pre { white-space: pre-wrap; overflow-wrap: anywhere; background: var(--bg); padding: 12px; border-radius: 8px; margin: 0; max-height: 230px; overflow: auto; font: inherit; user-select: text; }
summary { color: var(--text-secondary); cursor: pointer; }
.delivery { border-top: 1px solid var(--border); padding-top: 12px; gap: 5px; white-space: pre-wrap; }
@media(max-width: 640px) {
  .split { grid-template-columns: minmax(0,1fr); gap: 12px; }
  aside { display: flex; overflow-x: auto; }
  .caption { display: none; }
  .step { flex: 0 0 165px; }
  .detail { max-height: none; }
}
</style>
