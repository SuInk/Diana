<!-- Copyright (c) 2025-now SuInk.
     Licensed under the Limited Redistribution License in the repository root. -->

<!--
  自述：只读加删除。写入只有她自己能做，人代笔想加的内容属于 SOUL.md。
-->
<template>
  <div>
    <header class="view-header">
      <div class="view-title">
        <p>她自己记下的说话习惯、偏好和毛病，在启用插件的群聊和私聊中共享。你可以查看和删除。</p>
      </div>
      <div class="view-actions">
        <button class="btn" type="button" @click="navigate('plugins')">返回插件</button>
        <button class="btn" type="button" :disabled="busy || !botScope" @click="reload">
          <RefreshCw :size="15" aria-hidden="true" />
          刷新
        </button>
        <button class="btn ghost danger" type="button" :disabled="busy || !notes.length" @click="clearAll">
          <Trash2 :size="15" aria-hidden="true" />
          清空
        </button>
      </div>
    </header>

    <EmptyState v-if="!botScope" title="请在左侧选择具体机器人" hint="每台机器人的自述单独保存。" />
    <LoadingSkeleton v-else-if="busy && !loaded" kind="notebook" :count="3" label="正在加载自述" />
    <EmptyState v-else-if="!loaded" title="自述加载失败" hint="请点击刷新重试。" />
    <p v-else-if="!enabled" class="hint">这台机器人已停用自述。单独开启的群仍可使用，已有记录可以继续清理。</p>

    <EmptyState v-if="loaded && enabled && !notes.length" title="还没有写过自述" hint="她在相处中注意到关于自己的事时会自己记一条。">
      <template #icon><NotebookPen :size="20" aria-hidden="true" /></template>
    </EmptyState>

    <section v-if="notes.length" class="card">
      <div class="card-body">
        <ul class="self-note-rows">
          <li v-for="note in notes" :key="note.id">
            <div class="self-note-row-main">
              <span>{{ note.content }}</span>
              <span class="muted">{{ note.topic }} · {{ source(note) }}</span>
            </div>
            <button class="btn small ghost" type="button" :disabled="busy" aria-label="删除这条自述" @click="remove(note.id)">
              <X :size="14" aria-hidden="true" />
            </button>
          </li>
        </ul>
      </div>
    </section>
  </div>
</template>

<script setup lang="ts">
import { onActivated, ref } from "vue";
import { NotebookPen, RefreshCw, Trash2, X } from "@lucide/vue";
import { deleteSelfNote, listSelfNotes, purgeSelfNotes, type SelfNote } from "../api";
import { botScope } from "../lib/bot-scope";
import { formatClock } from "../lib/format";
import { navigate } from "../router";
import { toastError, toastSuccess } from "../lib/toast";
import EmptyState from "../components/EmptyState.vue";
import LoadingSkeleton from "../components/LoadingSkeleton.vue";

const notes = ref<SelfNote[]>([]);
const enabled = ref(false);
const busy = ref(false);
const loaded = ref(false);

async function run(action: () => Promise<{ notes?: SelfNote[]; enabled: boolean }>, success = ""): Promise<void> {
  if (!botScope.value || busy.value) return;
  busy.value = true;
  try {
    const result = await action();
    loaded.value = true;
    notes.value = result.notes ?? [];
    enabled.value = result.enabled;
    if (success) toastSuccess(success);
  } catch (error) {
    toastError(error instanceof Error ? error.message : "操作失败");
  } finally {
    busy.value = false;
  }
}

function reload(): Promise<void> {
  return run(() => listSelfNotes(botScope.value));
}

function remove(id: string): Promise<void> {
  return run(() => deleteSelfNote(botScope.value, id), "已删除这条自述");
}

async function clearAll(): Promise<void> {
  if (!window.confirm("清空她写下的全部自述？删掉之后她要重新观察才会再记。")) return;
  await run(() => purgeSelfNotes(botScope.value), "自述已清空");
}

// source 说明这条是在哪、谁在场时记下的。自述跨群生效，来源是主人事后判断
// 「这句话是谁哄着她写的」的唯一线索。
function source(note: SelfNote): string {
  const parts: string[] = [];
  if (note.source_group_id) parts.push(`群 ${note.source_group_id}`);
  else parts.push("私聊");
  if (note.source_user_name || note.source_user_id) parts.push(note.source_user_name || note.source_user_id || "");
  if (note.created_at) parts.push(formatClock(note.created_at));
  return parts.filter(Boolean).join(" · ");
}

// 页面按机器人缓存。每次从插件页回来都要重新读取开关和条目。
onActivated(() => void reload());
</script>

<style scoped>
/* 和钱包档的账目同一种行：正文在上，类别和来源一行小字在下，分隔线隔开。 */
.self-note-rows {
  list-style: none;
  margin: 0;
  padding: 0;
  display: grid;
}

.self-note-rows li {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  padding: 10px 0;
  border-top: 1px solid var(--border, rgba(0, 0, 0, 0.08));
}

.self-note-rows li:first-child,
.self-note-rows li:first-child {
  border-top: none;
}

.self-note-row-main {
  display: grid;
  gap: 2px;
  min-width: 0;
}

.self-note-row-main .muted {
  font-size: 12px;
}
</style>
