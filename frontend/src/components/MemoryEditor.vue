<!-- Copyright (c) 2025-now SuInk.
     Licensed under the Limited Redistribution License in the repository root. -->
<template>
  <Modal :title="memory ? '编辑长期记忆' : '新增长期记忆'" initial-focus="#memory-topic" @close="close">
    <form id="memory-form" class="stack" @submit.prevent="submit">
      <div v-if="profile" class="muted">{{ profile.display_name || profile.user_id }} · {{ profile.user_id }}</div>
      <template v-else-if="managed">
        <div v-if="memory" class="muted">{{ managed.label }} · 保留原使用范围</div>
        <template v-else>
          <div class="field">
            <label for="managed-scope">使用范围</label>
            <AppSelect id="managed-scope" v-model="scope" :options="memoryScopes" aria-label="使用范围" />
            <p class="hint">{{ memoryScopes.find(s => s.value === scope)?.hint }}</p>
          </div>
          <div v-if="scope === 'session'" class="field">
            <label for="session-kind">会话类型</label>
            <AppSelect id="session-kind" v-model="sessionKind" aria-label="会话类型" :options="[{value:'group',label:'群聊'},{value:'private',label:'私聊'}]" />
          </div>
          <div v-if="scope !== 'global'" class="field">
            <label for="scope-target">{{ targetLabel }}</label>
            <input v-if="usesUser" v-model="keyword" class="input" type="search" placeholder="搜索昵称或账号" aria-label="搜索人员" />
            <AppSelect id="scope-target" v-model="target" :searchable="!usesUser" :options="options"
              :aria-label="targetLabel" :placeholder="options.length ? '请选择' + targetLabel : '暂无匹配的' + targetLabel" />
          </div>
        </template>
      </template>
      <div class="memory-fields">
        <div class="field">
          <label for="memory-topic">主题</label>
          <input id="memory-topic" v-model="topic" class="input" placeholder="例如，饮食偏好" required maxlength="80" />
        </div>
        <div class="field">
          <label for="memory-kind">类型</label>
          <AppSelect id="memory-kind" v-model="kind" :options="kinds" aria-label="记忆类型" />
        </div>
      </div>
      <div class="field">
        <label for="memory-content">内容</label>
        <textarea id="memory-content" v-model="content" class="textarea" rows="4" required maxlength="320" placeholder="写下需要记住的事" />
      </div>
      <div class="field">
        <label for="memory-period">有效期</label>
        <AppSelect id="memory-period" v-model="period" :options="periods" aria-label="有效期" />
        <template v-if="period === 'custom'">
          <label for="memory-until">到期时间（{{ timezone }}）</label>
          <input id="memory-until" v-model="until" class="input" type="datetime-local" step="1" required />
        </template>
        <p class="hint">到期后不再用于回复，也不再显示在长期记忆列表里。</p>
      </div>
      <div v-if="profile && !memory" class="field">
        <label for="memory-scope">使用范围</label>
        <AppSelect id="memory-scope" v-model="visibility" :options="scopes" aria-label="使用范围" />
        <p v-if="visibility === 'user'" class="hint">该账号最近发言的群聊也可能用到这条记忆。请勿填写隐私信息。</p>
      </div>
      <p v-else-if="profile && memory" class="hint">保留原使用范围 · {{ memory.visibility === "user" ? "跟随账号" : memory.source_group_id ? "群 " + memory.source_group_id : "本人私聊" }}</p>
      <p v-if="error" role="alert" class="err-text">{{ error }}</p>
    </form>
    <template #footer>
      <button class="btn ghost" :disabled="busy" @click="close">取消</button>
      <button class="btn primary" form="memory-form" type="submit" :disabled="busy || !topic.trim() || !content.trim() || (!!managed && !memory && scope !== 'global' && !target)">
        <Save :size="15" />{{ busy ? "保存中…" : "保存记忆" }}
      </button>
    </template>
  </Modal>
</template>

<script setup lang="ts">
import { computed, ref, watch } from "vue";
import { Save } from "@lucide/vue";
import { listAssistantUsers, listBotGroups, writeManagedMemory, type MemoryOption, saveAssistantUserMemory, type UserMemoryProfile, type UserStructuredMemory } from "../api";
import { localMemoryTime, memoryExpiry, memoryScopes } from "../lib/memory-edit";
import AppSelect from "./AppSelect.vue";
import Modal from "./Modal.vue";

const props = defineProps<{
  profile?: UserMemoryProfile;
  memory?: UserStructuredMemory;
  managed?: { profile: string; scope: string; personas: MemoryOption[]; label: string };
}>();
const scope = ref(props.managed?.scope || "user");
const sessionKind = ref("group");
const target = ref("");
const keyword = ref("");
const usesUser = computed(() => scope.value === "user" || (scope.value === "session" && sessionKind.value === "private"));
const targetLabel = computed(() => usesUser.value ? "人员" : scope.value === "persona" ? "人设" : "群聊");
const options = ref<MemoryOption[]>([]);
const emit = defineEmits<{ close: []; saved: [] }>();
const kinds = [
  { value: "fact", label: "事实" }, { value: "preference", label: "偏好" },
  { value: "episode", label: "情景" }, { value: "instruction", label: "长期要求" }
];
const periods = [
  { value: "never", label: "不限期" }, { value: "1", label: "1 天" },
  { value: "7", label: "7 天" }, { value: "30", label: "30 天" },
  { value: "custom", label: "指定到期时间" }
];
const scopes = [{ value: "session", label: "仅本人私聊" }, { value: "user", label: "跟随账号" }];
const timezone = Intl.DateTimeFormat().resolvedOptions().timeZone;
const topic = ref(props.memory?.topic ?? "");
const content = ref(props.memory?.content ?? "");
const kind = ref(props.memory?.kind ?? "fact");
const period = ref(props.memory?.expires_at ? "custom" : "never");
const until = ref(localMemoryTime(props.memory?.expires_at));
const visibility = ref(props.memory?.visibility ?? "session");
const busy = ref(false);
const error = ref("");

watch([scope, sessionKind, keyword], (_, __, onCleanup) => {
  if (!props.managed || props.memory) return;
  const profile = props.managed.profile;
  target.value = "";
  options.value = [];
  error.value = "";
  if (scope.value === "global") return;
  if (scope.value === "persona") { options.value = props.managed.personas; return; }
  let active = true;
  const timer = setTimeout(async () => {
    try {
      const choices = usesUser.value
        ? (await listAssistantUsers(keyword.value.trim(), 50, 0, profile)).users.map(u => ({
            value: u.user_id, label: u.display_name ? u.display_name + " · " + u.user_id : u.user_id
          }))
        : (await listBotGroups(false, profile)).groups.map(g => ({
            value: g.group_id, label: g.group_name ? g.group_name + " · " + g.group_id : g.group_id
          }));
      if (active) options.value = choices;
    } catch {
      if (active) error.value = "无法加载" + targetLabel.value + "列表";
    }
  }, usesUser.value && keyword.value ? 200 : 0);
  onCleanup(() => { active = false; clearTimeout(timer); });
}, { immediate: true });

function close() {
  if (!busy.value) emit("close");
}

async function submit() {
  if (busy.value) return;
  busy.value = true;
  error.value = "";
  try {
    const expires_at = memoryExpiry(period.value, until.value, Date.now(), props.memory?.expires_at);
    const data = { kind: kind.value, topic: topic.value.trim(), content: content.value.trim(), expires_at };
    if (props.managed) {
      await writeManagedMemory(props.managed.profile, props.memory?.id ?? "", {
        ...data, scope: props.memory?.scope || scope.value,
        target: props.memory?.target ?? (scope.value === "session" ? sessionKind.value + ":" + target.value : target.value)
      });
    } else if (props.profile) {
      await saveAssistantUserMemory(props.profile.user_id, props.profile.bot_profile_id ?? "", {
        ...data, visibility: visibility.value
      }, props.memory?.id);
    }
    emit("saved");
  } catch (err) {
    error.value = err instanceof Error ? err.message : "记忆保存失败";
  } finally {
    busy.value = false;
  }
}
</script>

<style scoped>
.memory-fields {
  display: grid;
  grid-template-columns: minmax(0, 1fr) minmax(120px, 32%);
  gap: 12px;
}
.field { min-width: 0; }
.hint, .err-text { margin: 0; font-size: 12.5px; }
@media (max-width: 460px) {
  .memory-fields { grid-template-columns: 1fr; }
}
</style>
