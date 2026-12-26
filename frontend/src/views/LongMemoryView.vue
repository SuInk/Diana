<!-- Copyright (c) 2025-now SuInk.
     Licensed under the Limited Redistribution License in the repository root. -->
<template>
  <div>
    <header class="view-header">
      <div class="view-title">
        <p>{{ scopes.find(s => s.value === scope)?.hint }}</p>
      </div>
      <div class="view-actions">
        <button class="btn" :disabled="!profile || loading" @click="editor = {}"><Plus :size="15" />新增记忆</button>
        <button class="btn ghost" :disabled="loading" @click="load(offset)"><RefreshCw :size="15" />刷新</button>
      </div>
    </header>
    <section class="card">
      <div class="card-body">
        <form class="filters" @submit.prevent="search">
          <AppSelect v-if="!botScope" :model-value="profile" :options="data?.profiles ?? []" aria-label="机器人" @update:model-value="changeProfile" />
          <AppSelect :model-value="scope" :options="scopes.map(({value,label}) => ({value,label}))" aria-label="记忆范围" @update:model-value="changeScope" />
          <input class="input" v-model="query" type="search" placeholder="搜索主题、内容或账号" aria-label="搜索记忆" />
          <button class="btn ghost" type="submit"><Search :size="15" />搜索</button>
        </form>
        <p v-if="failure" class="err-text">{{ failure }}</p>
        <p v-else-if="loading" class="muted">正在加载记忆…</p>
        <template v-else-if="data?.items.length">
          <article class="log-row memory-row" v-for="item in data.items" :key="item.id">
            <div class="log-main">
              <div class="cluster">
                <span class="badge accent">{{ label(item.scope) }}</span>
                <strong>{{ item.topic }}</strong>
                <span class="muted">{{ destination(item) }}</span>
              </div>
              <p class="body-text">{{ item.content }}</p>
              <div class="log-detail">
                {{ kinds[item.kind] }} · {{ formatRelative(item.updated_at) }}更新 ·
                {{ item.expires_at ? formatTime(item.expires_at) + " 到期" : "不限期" }}
                <template v-if="item.legacy && item.scope === 'session'"> · 仅本人私聊，换会话保留</template>
                <template v-if="item.legacy && item.scope === 'user'"> · 仅本人发言时跟随</template>
              </div>
            </div>
            <div class="cluster actions">
              <button class="btn ghost small" @click="editor = { item }"><Pencil :size="14" />编辑</button>
              <button class="btn ghost small" :aria-label="'删除' + item.topic" title="删除" @click="remove = item"><Trash2 :size="14" /></button>
            </div>
          </article>
        </template>
        <EmptyState v-else title="没有匹配的长期记忆" description="可以切换范围、调整关键词，或新增记忆。" />
        <div v-if="offset || data?.more" class="cluster pager">
          <button class="btn ghost small" :disabled="loading || !offset" @click="load(offset - 50)">上一页</button>
          <span class="muted">第 {{ offset / 50 + 1 }} 页</span>
          <button class="btn ghost small" :disabled="loading || !data?.more" @click="load(offset + 50)">下一页</button>
        </div>
      </div>
    </section>
    <MemoryEditor v-if="editor && data" :memory="editor.item"
      :managed="{ profile, scope, personas: data.personas, label: editor.item ? label(editor.item.scope) + ' · ' + destination(editor.item) : '' }"
      @close="editor = null" @saved="saved" />
    <Modal v-if="remove" title="删除长期记忆" @close="!deleting && (remove = null)">
      <p>删除「{{ remove.topic }}」？原始聊天记录会保留。</p>
      <template #footer>
        <button class="btn ghost" :disabled="deleting" @click="remove = null">取消</button>
        <button class="btn" :disabled="deleting" @click="forget">删除</button>
      </template>
    </Modal>
  </div>
</template>

<script setup lang="ts">
import { ref, watch } from "vue";
import { Pencil, Plus, RefreshCw, Search, Trash2 } from "@lucide/vue";
import AppSelect from "../components/AppSelect.vue";
import MemoryEditor from "../components/MemoryEditor.vue";
import EmptyState from "../components/EmptyState.vue";
import Modal from "../components/Modal.vue";
import { listManagedMemories, writeManagedMemory, type ManagedMemories, type UserStructuredMemory } from "../api";
import { botScope } from "../lib/bot-scope";
import { memoryScopes } from "../lib/memory-edit";
import { formatRelative, formatTime } from "../lib/format";
import { toastSuccess, toastError } from "../lib/toast";

const scopes = [{ value: "", label: "全部范围", hint: "这里管理当前机器人的记忆。双方开启跨平台记忆后，可共享全局和相同人设的记忆。" }, ...memoryScopes];
const kinds: Record<string, string> = { fact: "事实", preference: "偏好", episode: "情景", instruction: "长期要求" };
const profile = ref("");
const scope = ref("");
const data = ref<ManagedMemories>();
const loading = ref(false);
const failure = ref("");
const offset = ref(0);
const query = ref("");
const keyword = ref("");
const editor = ref<{item?: UserStructuredMemory} | null>(null);
const remove = ref<UserStructuredMemory | null>(null);
const deleting = ref(false);
let request = 0;

function label(value?: string) { return scopes.find(s => s.value === value)?.label ?? ""; }
function destination(item: UserStructuredMemory) {
  const target = item.target ?? "";
  if (item.scope === "persona") return data.value?.personas.find(p => p.value === target)?.label ?? "未在库中的人设";
  if (item.scope === "global") return data.value?.profiles.find(p => p.value === profile.value)?.label ?? profile.value;
  if (item.scope === "session") return target.replace(/^group:/, "群 ").replace(/^private:/, "私聊 ");
  if (item.scope === "group") return "群 " + target + (item.subject_name ? " · " + item.subject_name : "");
  return item.subject_name ? item.subject_name + " · " + target : target;
}
async function load(start = 0) {
  const seq = ++request;
  loading.value = true;
  failure.value = "";
  try {
    const result = await listManagedMemories(profile.value, scope.value, keyword.value, start);
    if (seq !== request) return;
    data.value = result;
    profile.value = result.profile;
    offset.value = start;
  } catch (error) {
    if (seq === request) failure.value = error instanceof Error ? error.message : "加载失败";
  } finally {
    if (seq === request) loading.value = false;
  }
}
function changeProfile(value: string) {
  profile.value = value;
  editor.value = remove.value = null;
  query.value = keyword.value = "";
  void load();
}
watch(botScope, changeProfile, { immediate: true });
function changeScope(value: string) { scope.value = value; search(); }
function search() { keyword.value = query.value.trim(); void load(); }
function saved() {
  editor.value = null;
  toastSuccess("长期记忆已保存");
  void load();
}
async function forget() {
  if (!remove.value || deleting.value) return;
  deleting.value = true;
  try {
    await writeManagedMemory(profile.value, remove.value.id);
    remove.value = null;
    toastSuccess("长期记忆已删除");
    await load(data.value?.items.length === 1 ? Math.max(0, offset.value - 50) : offset.value);
  } catch (error) {
    toastError(error instanceof Error ? error.message : "删除失败");
  } finally { deleting.value = false; }
}
</script>

<style scoped>
.filters { display: flex; flex-wrap: wrap; gap: 10px; padding-bottom: 12px; }
.filters > :deep(.app-select) { flex: 1 1 150px; max-width: 240px; }
.filters .input { flex: 2 1 180px; min-width: 0; }
.memory-row { align-items: center; flex-wrap: wrap; gap: 12px; cursor: default; }
.memory-row .log-main { flex: 1 1 240px; min-width: 0; overflow-wrap: anywhere; }
.memory-row .cluster { gap: 8px; }
.memory-row .muted { font-size: 13px; }
.body-text { margin: 7px 0; white-space: pre-wrap; line-height: 1.6; }
.actions { margin-left: auto; }
.pager { justify-content: center; margin-top: 16px; }
</style>
