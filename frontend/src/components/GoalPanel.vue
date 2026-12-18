<!-- Copyright (c) 2025-now SuInk.
     Licensed under the Limited Redistribution License in the repository root. -->

<!-- /goal 设的目标：此前只能在聊天里 /goal 查，WebUI 看不到。这里列出各会话的目标、
     每轮记录和结果，能像 /goal edit、/goal clear 一样改目标和结束。 -->
<template>
  <section v-if="goals.length" class="panel" aria-label="目标">
    <header class="panel-header">
      <h2>目标</h2>
      <p class="muted">聊天里用 /goal 设的长任务，在后台一轮轮做到完成；做完的保留一小时</p>
    </header>
    <ul class="goal-list">
      <li v-for="goal in goals" :key="goal.id" class="goal-item">
        <div class="goal-head">
          <span class="badge" :class="phaseTone(goal)">{{ goal.phase_label }}</span>
          <strong class="goal-text">{{ goal.goal }}</strong>
        </div>
        <div class="goal-meta muted">
          <span>{{ where(goal) }}</span>
          <span>第 {{ goal.round }} 轮</span>
          <span>已运行 {{ elapsed(goal) }}</span>
          <span v-if="goal.token_budget">token {{ formatTokens(goal.tokens_used || 0) }} / {{ formatTokens(goal.token_budget) }}</span>
          <span v-else-if="goal.tokens_used">已用 {{ formatTokens(goal.tokens_used) }} token</span>
          <span class="mono">{{ goal.id }}</span>
        </div>
        <p v-if="goal.pending_question" class="goal-question">在等回答：{{ goal.pending_question }}</p>
        <p v-if="goal.result" class="goal-result">结果：{{ goal.result }}</p>
        <details v-if="goal.notes?.length || goal.user_messages?.length" class="goal-log">
          <summary>每轮记录（{{ goal.notes?.length || 0 }}）<template v-if="goal.user_messages?.length">· 发起人补充（{{ goal.user_messages.length }}）</template></summary>
          <ol v-if="goal.notes?.length">
            <li v-for="(note, index) in goal.notes" :key="index"><MarkdownText :source="note" /></li>
          </ol>
          <ul v-if="goal.user_messages?.length" class="goal-user-messages">
            <li v-for="(message, index) in goal.user_messages" :key="index">{{ message }}</li>
          </ul>
        </details>
        <div v-if="editingID === goal.id" class="goal-edit">
          <textarea v-model="draft" rows="3" aria-label="新目标" />
          <div class="goal-actions">
            <button class="btn primary" type="button" :disabled="busyID === goal.id || !draft.trim()" @click="saveEdit(goal)">保存，保留进度</button>
            <button class="btn" type="button" @click="editingID = ''">取消</button>
          </div>
        </div>
        <div v-else-if="!goal.finished" class="goal-actions">
          <button class="btn" type="button" :disabled="busyID === goal.id" @click="startEdit(goal)">
            <Pencil :size="14" aria-hidden="true" />改目标
          </button>
          <button class="btn danger" type="button" :disabled="busyID === goal.id" @click="clear(goal)">
            <Square :size="14" aria-hidden="true" />结束
          </button>
        </div>
      </li>
    </ul>
  </section>
</template>

<script setup lang="ts">
import { ref } from "vue";
import { Pencil, Square } from "@lucide/vue";
import MarkdownText from "./MarkdownText.vue";
import { clearAssistantGoal, editAssistantGoal, type AssistantGoal } from "../api";
import { askConfirm } from "../lib/confirm";
import { toastError, toastSuccess } from "../lib/toast";

defineProps<{ goals: AssistantGoal[] }>();
const emit = defineEmits<{ changed: [] }>();

const busyID = ref("");
const editingID = ref("");
const draft = ref("");

function phaseTone(goal: AssistantGoal): string {
  if (goal.phase === "completed") return "ok";
  if (goal.phase === "need_input" || goal.phase === "blocked") return "warn";
  if (goal.finished) return "";
  return "warn";
}

function where(goal: AssistantGoal): string {
  const who = goal.sender_name || goal.user_id || "";
  const chat = goal.group_id ? `群 ${goal.group_id}` : "私聊";
  return who ? `${chat} · ${who} 发起` : chat;
}

function elapsed(goal: AssistantGoal): string {
  const start = Date.parse(goal.started_at);
  const end = goal.finished ? Date.parse(goal.updated_at) : Date.now();
  if (!Number.isFinite(start) || !Number.isFinite(end) || end < start) return "-";
  const minutes = Math.floor((end - start) / 60_000);
  if (minutes < 1) return "不到 1 分钟";
  if (minutes < 60) return `${minutes} 分钟`;
  return `${Math.floor(minutes / 60)} 小时 ${minutes % 60} 分钟`;
}

function formatTokens(value: number): string {
  if (value >= 1_000_000) return `${(value / 1_000_000).toFixed(1)}M`;
  if (value >= 1000) return `${Math.round(value / 1000)}k`;
  return String(value);
}

function startEdit(goal: AssistantGoal): void {
  editingID.value = goal.id;
  draft.value = goal.goal;
}

async function saveEdit(goal: AssistantGoal): Promise<void> {
  busyID.value = goal.id;
  try {
    await editAssistantGoal(goal.id, draft.value.trim());
    toastSuccess("目标已修改，下一轮按新目标做");
    editingID.value = "";
    emit("changed");
  } catch (error) {
    toastError(error instanceof Error ? error.message : "修改失败");
  } finally {
    busyID.value = "";
  }
}

async function clear(goal: AssistantGoal): Promise<void> {
  if (!(await askConfirm({ title: "结束目标", message: `结束「${goal.goal}」？已有进度会回流到会话。`, confirmLabel: "结束", danger: true }))) return;
  busyID.value = goal.id;
  try {
    await clearAssistantGoal(goal.id);
    toastSuccess("目标已结束");
    emit("changed");
  } catch (error) {
    toastError(error instanceof Error ? error.message : "结束失败");
  } finally {
    busyID.value = "";
  }
}
</script>

<style scoped>
.goal-list { list-style: none; margin: 0; padding: 0; display: grid; gap: 12px; }
.goal-item { display: grid; gap: 6px; padding: 12px; border: 1px solid var(--border); border-radius: 10px; }
.goal-head { display: flex; align-items: flex-start; gap: 8px; }
.goal-text { overflow-wrap: anywhere; }
.goal-meta { display: flex; flex-wrap: wrap; gap: 4px 12px; font-size: 12px; }
.goal-question, .goal-result { margin: 0; overflow-wrap: anywhere; }
.goal-log summary { cursor: pointer; font-size: 13px; color: var(--muted); }
.goal-log ol { margin: 8px 0 0; padding-left: 20px; display: grid; gap: 6px; }
.goal-user-messages { margin: 8px 0 0; padding-left: 20px; color: var(--muted); }
.goal-edit textarea { width: 100%; box-sizing: border-box; }
.goal-actions { display: flex; gap: 8px; }
</style>
