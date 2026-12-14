<script setup lang="ts">
import { computed } from "vue";
import { toggleResolverChip, type ResolverLoginStatus as LoginStatus } from "../lib/resolver-credentials";
import { Check, Pencil, Plug } from "@lucide/vue";

const props = defineProps<{
  name: string;
  enabled: boolean;
  disabled?: boolean;
  music?: boolean;
  toggleDisabled?: boolean;
  status?: LoginStatus;
  canTest?: boolean;
}>();
defineEmits<{ toggle: [event: Event]; edit: []; test: [] }>();
const statusTitle = computed(() => props.music && props.status?.account
  ? `${props.status.account} · ${props.status.label}`
  : props.status?.unsaved ? `${props.status.label} · 未保存` : props.status?.label);
</script>

<template>
  <div class="model-chip model-catalog-chip resolver-chip" :class="{ 'is-off': !enabled }" @click="toggleResolverChip">
    <label class="model-catalog-label">
      <input class="model-catalog-toggle" type="checkbox" :checked="enabled" :disabled="disabled || toggleDisabled" :aria-label="music ? `启用 ${name}` : `启用 ${name} 解析`" @change="$emit('toggle', $event)" />
      <Check v-if="enabled" class="model-catalog-check" :size="13" :stroke-width="2.5" aria-hidden="true" />
      <span class="model-chip-id">{{ name }}</span>
    </label>
    <template v-if="status">
      <button v-if="music" type="button" class="resolver-state music-state" :disabled="disabled"
        :title="statusTitle" :aria-label="`查看 ${name} · ${statusTitle}`" aria-haspopup="dialog" @click="$emit('edit')">
        <span class="model-health-dot" :class="status.color"></span>
        <bdi v-if="status.account">{{ status.account }}</bdi>
        <span>{{ status.label }}</span>
      </button>
      <span v-else class="resolver-state" role="status" :title="statusTitle" :aria-label="statusTitle">
        <span class="model-health-dot" :class="status.color"></span>
        <span v-if="status.unsaved" class="resolver-unsaved">未保存</span>
        <span v-else class="resolver-state-text">{{ status.account ? "已登录" : status.label }}</span>
      </span>
      <button class="model-chip-remove model-catalog-edit" type="button" :disabled="disabled || !canTest" :aria-label="music ? `检测 ${name} 登录和播放` : `检测 ${name} 登录`" :title="music ? '检测登录和播放' : '检测登录'" @click="$emit('test')"><Plug aria-hidden="true" /></button>
      <button class="model-chip-remove model-catalog-edit" type="button" :disabled="disabled" :aria-label="`编辑 ${name} Cookie`" title="编辑 Cookie" aria-haspopup="dialog" @click="$emit('edit')"><Pencil aria-hidden="true" /></button>
    </template>
  </div>
</template>

<style scoped>
.resolver-chip { min-height: 32px; }
.resolver-state { display: inline-flex; align-items: center; gap: 4px; }
.resolver-state-text { display: none; }
.resolver-unsaved { color: var(--warn); font-size: 12px; white-space: nowrap; }
.music-state {
  min-width: 0; padding: 2px; border: none; background: transparent; color: var(--text-secondary);
  font: inherit; white-space: nowrap; text-align: left; cursor: pointer;
}
.music-state:hover bdi { text-decoration: underline; }
.music-state bdi { max-width: 8em; overflow: hidden; text-overflow: ellipsis; }
.music-state > span:last-child { color: var(--muted); }
.resolver-chip:has(.music-state) .model-catalog-label { flex-shrink: 0; min-width: fit-content; }
.resolver-chip:has(.model-catalog-toggle:disabled), .model-catalog-label:has(:disabled) { cursor: default; }
.resolver-chip:has(.model-catalog-label:last-child) { padding-right: 9px; }
@media (max-width: 640px), (pointer: coarse) {
  .resolver-chip { min-height: 44px; gap: 2px; font-size: 13px; }
  .model-catalog-label { min-height: 36px; padding-right: 4px; }
  .model-catalog-edit { width: 38px; height: 38px; }
  .model-catalog-edit > svg { width: 16px; height: 16px; }
}
@media (max-width: 640px) {
  .resolver-chip { width: 100%; min-height: 48px; padding: 0; border: 0; border-radius: 0; }
  .model-catalog-label { flex: 1; min-height: 46px; font-size: 14px; }
  .model-catalog-chip.is-off .model-catalog-label { padding-left: 17px; }
  .model-catalog-edit { width: 42px; height: 44px; }
  .resolver-state-text { display: inline; color: var(--muted); font-size: 12px; }
  .resolver-state { max-width: 42%; }
  .music-state { display: grid; grid-template-columns: auto minmax(0, 1fr); gap: 0 5px; font-size: 12px; }
  .music-state .model-health-dot { grid-row: 1; }
  .music-state > span:last-child { grid-column: 2; }
}
</style>
