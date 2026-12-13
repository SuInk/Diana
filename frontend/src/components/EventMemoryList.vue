<!-- Copyright (c) 2025-now SuInk.
     Licensed under the Limited Redistribution License in the repository root. -->

<template>
  <article v-for="memory in memories" :key="memory.id || `${memory.kind}:${memory.content}`" class="event-memory-item">
    <div class="event-memory-head">
      <span class="badge">{{ memoryKindLabel(memory.kind) }}</span>
      <strong>{{ memory.topic || memory.entity || "未命名记忆" }}</strong>
      <span v-if="memory.sensitive" class="badge warn">敏感</span>
    </div>
    <p>{{ memory.content }}</p>
    <div class="event-memory-meta muted mono">
      <span v-if="memory.source_type">来源 {{ memory.source_type }}</span>
      <span v-if="memory.visibility">可见性 {{ memory.visibility }}</span>
      <span v-if="memory.source_group_id" :title="memory.source_group_id">来源群 {{ compactID(memory.source_group_id) }}</span>
      <span v-if="memory.confidence != null">置信度 {{ formatMemoryScore(memory.confidence) }}</span>
      <span v-if="memory.retrieval_score != null">召回分 {{ memory.retrieval_score.toFixed(3) }}</span>
    </div>
  </article>
  <article v-for="memory in temporary" :key="'temp:' + (memory.id || `${memory.kind}:${memory.task_kind || memory.topic || ''}`)" class="event-memory-item temporary">
    <div class="event-memory-head">
      <span class="badge">{{ temporaryMemoryKindLabel(memory.kind) }}</span>
      <span v-if="memory.scope" class="badge">{{ memory.scope === "session" ? "会话共享" : "用户私有" }}</span>
      <strong>{{ memory.task_kind || memory.topic || "当前会话状态" }}</strong>
      <span v-if="memory.version" class="badge">v{{ memory.version }}</span>
    </div>
    <pre>{{ typeof memory.content === "string" ? memory.content : JSON.stringify(memory.content, null, 2) }}</pre>
    <div class="event-memory-meta muted mono">
      <span v-if="memory.expires_at">到期 {{ formatTime(memory.expires_at) }}</span>
      <span v-if="memory.source_message_id" :title="memory.source_message_id">来源消息 {{ compactID(memory.source_message_id) }}</span>
    </div>
  </article>
</template>

<script setup lang="ts">
import type { AssistantEventMemory, AssistantEventTemporaryMemory } from "../api";
import { formatTime } from "../lib/format";
import { compactID } from "../lib/message-display";

defineProps<{ memories?: AssistantEventMemory[]; temporary?: AssistantEventTemporaryMemory[] }>();

function memoryKindLabel(kind?: string): string {
  const labels: Record<string, string> = {
    fact: "事实", preference: "偏好", episode: "情景", instruction: "长期要求",
    summary: "摘要", thread: "会话状态"
  };
  return labels[kind ?? ""] ?? kind ?? "记忆";
}

function temporaryMemoryKindLabel(kind?: string): string {
  if (kind === "private_thread_state") return "私有任务状态";
  if (kind === "session_thread") return "会话线程便签";
  return kind || "临时记忆";
}

function formatMemoryScore(value: number): string {
  return `${Math.round(value * 100)}%`;
}
</script>

<style scoped>
.event-memory-item {
  padding: 7px 9px;
  border-left: 3px solid var(--accent);
  border-radius: 4px;
  background: var(--surface-1);
}

.event-memory-head,
.event-memory-meta {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px 10px;
}

.event-memory-head strong {
  font-size: 13px;
}

.event-memory-item p {
  margin: 5px 0 4px;
  line-height: 1.5;
  white-space: pre-wrap;
  overflow-wrap: anywhere;
}

.event-memory-item pre {
  margin: 7px 0 6px;
  max-height: 360px;
  padding: 8px;
  overflow: auto;
  border-radius: 4px;
  background: var(--surface-2);
  font: inherit;
  font-size: 12px;
  line-height: 1.55;
  white-space: pre-wrap;
  overflow-wrap: anywhere;
}

.event-memory-item.temporary {
  border-left-color: var(--warn);
}

.event-memory-meta {
  font-size: 11px;
}

</style>
