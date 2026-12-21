<!-- Copyright (c) 2025-now SuInk.
     Licensed under the Limited Redistribution License in the repository root. -->

<!-- 一个 /goal 目标：任务页（进行中的）和记录页的「目标」一档（全部历史）共用。 -->
<template>
  <article class="goal-card" :class="`tone-${tone}`">
    <header class="goal-card-head">
      <span class="goal-state">
        <LoaderCircle v-if="tone === 'running'" :size="13" class="spin" aria-hidden="true" />
        <CircleCheck v-else-if="tone === 'ok'" :size="13" aria-hidden="true" />
        <MessageCircleQuestion v-else-if="tone === 'ask'" :size="13" aria-hidden="true" />
        <TriangleAlert v-else-if="tone === 'warn'" :size="13" aria-hidden="true" />
        <CircleSlash v-else :size="13" aria-hidden="true" />
        {{ goal.phase_label }}
      </span>
      <h3 v-if="!editing" class="goal-title" :title="goal.id">{{ goal.goal }}</h3>
      <div v-if="!goal.finished && editable && !editing" class="goal-card-actions">
        <button class="icon-btn" type="button" title="改目标，保留进度" aria-label="改目标" :disabled="busy" @click="startEdit">
          <Pencil :size="14" aria-hidden="true" />
        </button>
        <button class="icon-btn danger" type="button" title="结束目标" aria-label="结束目标" :disabled="busy" @click="clear">
          <Square :size="14" aria-hidden="true" />
        </button>
      </div>
    </header>

    <div v-if="editing" class="goal-edit">
      <textarea v-model="draft" class="input" rows="3" aria-label="新目标" />
      <div class="goal-edit-actions">
        <button class="btn" type="button" @click="editing = false">取消</button>
        <button class="btn primary" type="button" :disabled="busy || !draft.trim()" @click="saveEdit">保存，保留进度</button>
      </div>
    </div>

    <dl class="goal-facts">
      <div><dt>来源</dt><dd>{{ where }}</dd></div>
      <div><dt>轮次</dt><dd>第 {{ goal.round || 0 }} 轮</dd></div>
      <div><dt>{{ goal.finished ? "用时" : "已运行" }}</dt><dd>{{ elapsed }}</dd></div>
      <div><dt>开始</dt><dd>{{ formatTime(goal.started_at) }}</dd></div>
      <div v-if="goal.token_budget || goal.tokens_used" class="goal-tokens" :title="tokensTitle">
        <dt>Token</dt>
        <dd>
          {{ formatCompactNumber(goal.tokens_used || 0) }}<template v-if="goal.token_budget"> / {{ formatCompactNumber(goal.token_budget) }}</template>
          <span v-if="goal.token_budget" class="goal-meter" aria-hidden="true"><i :style="{ width: `${budgetPercent}%` }" /></span>
        </dd>
      </div>
    </dl>

    <p v-if="goal.pending_question" class="goal-callout ask"><strong>在等回答</strong>{{ goal.pending_question }}</p>
    <div v-if="goal.result" class="goal-callout result">
      <strong>结果</strong>
      <MarkdownText :source="goal.result" />
    </div>

    <section v-if="timeline.length" class="goal-timeline" :class="{ collapsed: !expanded }" aria-label="每轮记录">
      <ol>
        <li v-for="item in visibleTimeline" :key="item.key" :class="item.kind">
          <span class="goal-dot" aria-hidden="true" />
          <span class="goal-step-label">{{ item.label }}</span>
          <MarkdownText class="goal-step-text" :source="item.text" />
        </li>
      </ol>
      <button v-if="timeline.length > 1 || !expanded" class="link-btn" type="button" @click="expanded = !expanded">
        {{ expanded ? "收起记录" : `展开 ${timeline.length} 条记录` }}
      </button>
    </section>
  </article>
</template>

<script setup lang="ts">
import { computed, ref } from "vue";
import { CircleCheck, CircleSlash, LoaderCircle, MessageCircleQuestion, Pencil, Square, TriangleAlert } from "@lucide/vue";
import MarkdownText from "./MarkdownText.vue";
import { clearAssistantGoal, editAssistantGoal, type AssistantGoal } from "../api";
import { askConfirm } from "../lib/confirm";
import { formatCompactNumber, formatNumber, formatTime } from "../lib/format";
import { toastError, toastSuccess } from "../lib/toast";

const props = withDefaults(defineProps<{ goal: AssistantGoal; editable?: boolean }>(), { editable: true });
const emit = defineEmits<{ changed: [] }>();

const busy = ref(false);
const editing = ref(false);
const expanded = ref(false);
const draft = ref("");

const tone = computed(() => {
  switch (props.goal.phase) {
    case "running":
    case "queued":
      return "running";
    case "completed":
      return "ok";
    case "need_input":
      return "ask";
    case "blocked":
    case "failed":
    case "exhausted":
    case "budget_limited":
      return "warn";
    default:
      return "muted";
  }
});

const where = computed(() => {
  const chat = props.goal.group_id ? `群 ${props.goal.group_id}` : "私聊";
  const who = props.goal.sender_name || props.goal.user_id;
  return who ? `${chat} · ${who}` : chat;
});

const elapsed = computed(() => {
  const start = Date.parse(props.goal.started_at);
  const end = props.goal.finished ? Date.parse(props.goal.updated_at) : Date.now();
  if (!Number.isFinite(start) || !Number.isFinite(end) || end < start) return "-";
  const minutes = Math.floor((end - start) / 60_000);
  if (minutes < 1) return "不到 1 分钟";
  if (minutes < 60) return `${minutes} 分钟`;
  return `${Math.floor(minutes / 60)} 小时 ${minutes % 60} 分钟`;
});

const budgetPercent = computed(() => {
  const budget = props.goal.token_budget || 0;
  if (!budget) return 0;
  return Math.min(100, Math.round(((props.goal.tokens_used || 0) / budget) * 100));
});

// 每轮记录和发起人的补充按出现顺序排成一条时间线；补充没有时间戳，排在最后。
const timeline = computed(() => {
  const notes = (props.goal.notes ?? []).map((text, index) => ({ key: `n${index}`, kind: "note", label: `记录 ${index + 1}`, text }));
  const messages = (props.goal.user_messages ?? []).map((text, index) => ({ key: `u${index}`, kind: "user", label: "发起人补充", text }));
  return [...notes, ...messages];
});

// 默认只露最近一条、压成一行：长任务一轮轮记下来能有几十条，列表里每张卡都该一眼扫完。
const visibleTimeline = computed(() => (expanded.value ? timeline.value : timeline.value.slice(-1)));

const tokensTitle = computed(() => {
  const used = formatNumber(props.goal.tokens_used || 0);
  return props.goal.token_budget ? `${used} / ${formatNumber(props.goal.token_budget)}` : used;
});

function startEdit(): void {
  draft.value = props.goal.goal;
  editing.value = true;
}

async function saveEdit(): Promise<void> {
  busy.value = true;
  try {
    await editAssistantGoal(props.goal.id, draft.value.trim());
    toastSuccess("目标已修改，下一轮按新目标做");
    editing.value = false;
    emit("changed");
  } catch (error) {
    toastError(error instanceof Error ? error.message : "修改失败");
  } finally {
    busy.value = false;
  }
}

async function clear(): Promise<void> {
  if (!(await askConfirm({ title: "结束目标", message: `结束「${props.goal.goal}」？已有进度会回流到会话。`, confirmLabel: "结束", danger: true }))) return;
  busy.value = true;
  try {
    await clearAssistantGoal(props.goal.id);
    toastSuccess("目标已结束");
    emit("changed");
  } catch (error) {
    toastError(error instanceof Error ? error.message : "结束失败");
  } finally {
    busy.value = false;
  }
}
</script>

<style scoped>
.goal-card {
  --tone: var(--muted);
  --tone-soft: var(--surface-2);
  display: grid;
  gap: 8px;
  padding: 12px 14px;
  border: 1px solid var(--border);
  border-radius: 12px;
  background: var(--surface-1);
  box-shadow: inset 3px 0 0 var(--tone);
}
.tone-running { --tone: var(--accent); --tone-soft: var(--accent-soft); }
.tone-ok { --tone: var(--ok); --tone-soft: var(--ok-soft); }
.tone-ask, .tone-warn { --tone: var(--warn); --tone-soft: var(--warn-soft); }

.goal-card-head { display: flex; align-items: center; gap: 10px; min-width: 0; }
.goal-state {
  display: inline-flex; align-items: center; gap: 6px;
  flex: none; padding: 2px 8px; border-radius: 999px;
  background: var(--tone-soft); color: var(--tone);
  font-size: 12px; font-weight: 600;
}
.goal-card-actions { display: flex; gap: 2px; margin-left: auto; flex: none; }
.icon-btn {
  display: inline-grid; place-items: center; width: 26px; height: 26px;
  border: 1px solid transparent; border-radius: 8px; background: transparent; color: var(--muted); cursor: pointer;
}
.icon-btn:hover:not(:disabled) { background: var(--surface-2); color: var(--text); }
.icon-btn.danger:hover:not(:disabled) { background: var(--err-soft); color: var(--err); }

.goal-title { flex: 1; min-width: 0; margin: 0; font-size: 14px; font-weight: 600; line-height: 1.4; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }

.goal-facts { display: flex; flex-wrap: wrap; gap: 4px 18px; margin: 0; font-size: 12px; }
.goal-facts > div { display: flex; gap: 6px; align-items: baseline; }
.goal-facts dt { color: var(--muted); }
.goal-facts dd { margin: 0; color: var(--text-secondary); display: inline-flex; align-items: center; gap: 8px; }
.goal-meter { display: inline-block; width: 72px; height: 5px; border-radius: 999px; background: var(--surface-2); overflow: hidden; }
.goal-meter i { display: block; height: 100%; background: var(--tone); border-radius: inherit; }

.goal-callout { display: grid; gap: 4px; margin: 0; padding: 8px 10px; border-radius: 8px; font-size: 13px; overflow-wrap: anywhere; }
.goal-callout strong { font-size: 12px; }
.goal-callout.ask { background: var(--warn-soft); }
.goal-callout.ask strong { color: var(--warn); }
.goal-callout.result { background: var(--ok-soft); }
.goal-callout.result strong { color: var(--ok); }

.goal-timeline ol { list-style: none; margin: 0; padding: 0; display: grid; gap: 0; }
.goal-timeline li {
  position: relative; display: grid; grid-template-columns: 14px 1fr; column-gap: 10px;
  padding-bottom: 8px; font-size: 12.5px;
}
.goal-timeline li::before {
  content: ""; position: absolute; left: 6px; top: 14px; bottom: 0; width: 2px; background: var(--border);
}
.goal-timeline li:last-child { padding-bottom: 0; }
.goal-timeline li:last-child::before { display: none; }
.goal-dot { grid-row: span 2; margin-top: 4px; width: 10px; height: 10px; border-radius: 50%; border: 2px solid var(--tone); background: var(--surface-1); }
.goal-timeline li.user .goal-dot { border-color: var(--warn); }
.goal-step-label { color: var(--muted); font-size: 12px; }
.goal-step-text { color: var(--text-secondary); overflow-wrap: anywhere; }
.goal-timeline.collapsed .goal-step-text { display: -webkit-box; -webkit-line-clamp: 1; -webkit-box-orient: vertical; overflow: hidden; }
.goal-timeline.collapsed li { grid-template-columns: 14px auto 1fr; align-items: baseline; }
.goal-timeline.collapsed .goal-dot { grid-row: auto; }
.link-btn { margin-top: 4px; padding: 0; border: 0; background: none; color: var(--accent-strong); font-size: 12.5px; cursor: pointer; }

.goal-edit { display: grid; gap: 8px; }
.goal-edit textarea { width: 100%; box-sizing: border-box; resize: vertical; }
.goal-edit-actions { display: flex; justify-content: flex-end; gap: 8px; }

</style>
