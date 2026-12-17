<script setup lang="ts">
import { onBeforeUnmount, onMounted, ref, watch } from "vue";
import { Eye, EyeOff } from "@lucide/vue";
import { SECRET_INPUT_ATTRS } from "../lib/secret-input";
import { revealResolverCookie } from "../api";
import type { ResolverCredentialKey } from "../lib/resolver-credentials";

const props = defineProps<{
  credentialKey: ResolverCredentialKey;
  label: string;
  description?: string;
  configured: boolean;
  clearing: boolean;
  placeholder?: string;
}>();
const emit = defineEmits<{ blur: [key: string, event: FocusEvent]; toggleClear: [key: string]; cancelClear: [key: string] }>();
const draft = defineModel<string>({ default: "" });
const revealed = ref(false);
const value = ref("");
const error = ref("");
const busy = ref(false);
let request: AbortController | undefined;

function hide() {
  request?.abort();
  request = undefined;
  busy.value = false;
  revealed.value = false;
  value.value = "";
  error.value = "";
}

async function toggle() {
  if (revealed.value) return hide();
  if (draft.value || !props.configured) {
    revealed.value = true;
    return;
  }
  const controller = new AbortController();
  request = controller;
  busy.value = true;
  error.value = "";
  try {
    const result = await revealResolverCookie(props.credentialKey, controller.signal);
    if (!controller.signal.aborted) {
      value.value = result.value;
      revealed.value = true;
    }
  } catch (cause) {
    if (!controller.signal.aborted) error.value = cause instanceof Error ? cause.message : "读取失败";
  } finally {
    if (request === controller) busy.value = false;
  }
}

// 仅用户输入才更新草稿，查看已存值不触发检测，也不把它带入保存请求。
function edit(event: Event) {
  value.value = "";
  const next = (event.target as HTMLInputElement).value;
  draft.value = next;
  // 清除后直接填新值就是覆盖，不再需要先删。
  if (props.clearing && next) emit("cancelClear", props.credentialKey);
}

watch(() => props.clearing, hide);
onMounted(() => document.addEventListener("visibilitychange", hide));
onBeforeUnmount(() => {
  document.removeEventListener("visibilitychange", hide);
  hide();
});
</script>

<template>
  <div class="field">
    <label :for="`setting-${credentialKey}`">{{ label }}</label>
    <div class="input-group">
      <div class="cookie-input">
        <input
          :id="`setting-${credentialKey}`" class="input" type="text" v-bind="SECRET_INPUT_ATTRS"
          :class="{ 'input-secret-masked': !revealed }" :value="value || draft"
          :readonly="busy" :placeholder="placeholder"
          @input="edit" @blur="emit('blur', credentialKey, $event)"
        />
        <button type="button" class="btn ghost icon-only" data-settings-action :disabled="busy || clearing"
          :aria-label="revealed ? '隐藏凭据原文' : '查看凭据原文'" :aria-pressed="revealed" @click="toggle">
          <EyeOff v-if="revealed" :size="16" aria-hidden="true" />
          <Eye v-else :size="16" aria-hidden="true" />
        </button>
      </div>
      <button v-if="configured" class="btn small" type="button" data-secret-clear :aria-pressed="clearing" @click="emit('toggleClear', credentialKey)">
        {{ clearing ? "取消清除" : "清除" }}
      </button>
    </div>
    <span v-if="error" role="alert">{{ error }}</span>
    <span v-if="description" class="hint">{{ description }}</span>
  </div>
</template>

<style scoped>
.cookie-input { position: relative; min-width: 0; flex: 1; }
.cookie-input input { width: 100%; padding-right: 42px; min-height: 42px; }
.cookie-input button { position: absolute; right: 1px; top: 50%; transform: translateY(-50%); width: 40px; height: 40px; }
[role="alert"] { color: var(--err); }
</style>
