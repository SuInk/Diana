<script setup lang="ts">
import { toggleResolverChip, type ResolverLoginStatus as LoginStatus } from "../lib/resolver-credentials";
import { Check, Pencil, Plug } from "@lucide/vue";

defineProps<{
  name: string;
  enabled: boolean;
  disabled?: boolean;
  status?: LoginStatus;
  canTest?: boolean;
}>();
defineEmits<{ toggle: [event: Event]; edit: []; test: [] }>();
</script>

<template>
  <div class="model-chip model-catalog-chip resolver-chip" :class="{ 'is-off': !enabled }" @click="toggleResolverChip">
    <label class="model-catalog-label">
      <input class="model-catalog-toggle" type="checkbox" :checked="enabled" :disabled="disabled" :aria-label="`启用 ${name} 解析`" @change="$emit('toggle', $event)" />
      <Check v-if="enabled" class="model-catalog-check" :size="13" :stroke-width="2.5" aria-hidden="true" />
      <span class="model-chip-id">{{ name }}</span>
    </label>
    <template v-if="status">
      <span class="resolver-state" role="status" :title="status.label" :aria-label="status.label">
        <span class="model-health-dot" :class="status.color"></span>
        <span class="resolver-state-text">{{ status.account ? "已登录" : status.label }}</span>
      </span>
      <button class="model-chip-remove model-catalog-edit" type="button" :disabled="disabled || !canTest" :aria-label="`检测 ${name} 登录`" title="检测登录" @click="$emit('test')"><Plug aria-hidden="true" /></button>
      <button class="model-chip-remove model-catalog-edit" type="button" :disabled="disabled" :aria-label="`编辑 ${name} Cookie`" title="编辑 Cookie" aria-haspopup="dialog" @click="$emit('edit')"><Pencil aria-hidden="true" /></button>
    </template>
  </div>
</template>

<style scoped>
.resolver-chip { min-height: 32px; }
.resolver-state { display: inline-flex; align-items: center; gap: 4px; }
.resolver-state-text { display: none; }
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
}
</style>
