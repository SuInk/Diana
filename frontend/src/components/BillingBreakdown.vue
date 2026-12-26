<!-- Copyright (c) 2025-now SuInk.
     Licensed under the Limited Redistribution License in the repository root. -->

<template>
  <section ref="card" class="card breakdown">
    <div class="card-header">
      <h2>{{ title }}</h2>
      <span v-if="hint" class="card-sub">{{ hint }}</span>
      <button type="button" class="btn ghost small" :aria-label="`${title}显示设置`" @click="openSettings">
        <SlidersHorizontal :size="14" aria-hidden="true" />显示设置
      </button>
    </div>
    <div class="card-body">
      <table :aria-label="title">
        <thead>
          <tr>
            <th scope="col">{{ label }}</th>
            <th v-for="column in columns" :key="column.id" scope="col" :title="column.id === 'cacheRate' ? cacheHint : undefined">{{ column.label }}</th>
          </tr>
        </thead>
        <tbody>
          <tr v-for="row in page.rows" :key="row.key">
            <th scope="row"><slot :row="row" /></th>
            <td v-for="column in columns" :key="column.id">
              <span class="metric-label" aria-hidden="true">{{ column.label }}</span>
              <strong v-if="column.id === 'cost'">{{ money(row.total_micros) }}</strong>
              <template v-else-if="column.id === 'share'">{{ share(row.total_micros) }}</template>
              <BigNumber v-else-if="column.id === 'tokens'" :value="usageTokens(row)" />
              <span v-else-if="column.id === 'cacheRate'" :title="cacheHint">{{ cacheUtilization(row.cached_input_tokens, row.input_tokens) }}</span>
              <BigNumber v-else :value="row[column.id]" />
            </td>
          </tr>
          <tr v-if="rows && !rows.length"><td class="muted empty" :colspan="columns.length + 1">{{ empty ?? "暂无记录" }}</td></tr>
        </tbody>
      </table>
      <div v-if="page.pages > 1" class="pager">
        <span aria-live="polite">共 {{ rows?.length }} 条 · {{ page.current }} / {{ page.pages }} 页</span>
        <button type="button" class="btn small" :disabled="page.current === 1" @click="goTo(page.current - 1)">上一页</button>
        <button type="button" class="btn small" :disabled="page.current === page.pages" @click="goTo(page.current + 1)">下一页</button>
      </div>
    </div>

    <Modal v-if="draft" :title="`${title} · 显示设置`" initial-focus=".app-select-trigger" @close="draft = null">
      <div class="field">
        <label :for="`billing-page-size-${dimension}`">每页条数</label>
        <AppSelect :id="`billing-page-size-${dimension}`" :model-value="String(draft.pageSize)" :options="sizes" @update:model-value="draft.pageSize = Number($event)" />
      </div>
      <fieldset>
        <legend>显示指标</legend>
        <div class="column-options">
          <label v-for="column in billingColumns" :key="column.id" class="check-item">
            <input v-model="draft.columns" type="checkbox" :value="column.id" />
            {{ column.label }}
          </label>
        </div>
      </fieldset>
      <p class="hint">{{ draft.columns.length ? cacheHint : "请至少选择一项指标" }}</p>
      <template #footer>
        <button class="btn ghost reset" type="button" @click="draft = billingTableSettings(dimension)">恢复默认</button>
        <button class="btn ghost" type="button" @click="draft = null">取消</button>
        <button class="btn primary" type="button" :disabled="!draft.columns.length" @click="applySettings">确定</button>
      </template>
    </Modal>
  </section>
</template>

<script setup lang="ts">
import { computed, nextTick, ref, watch } from "vue";
import { SlidersHorizontal } from "@lucide/vue";
import type { BillingSlice } from "../api";
import { billingColumns, billingPage, billingPageSizes, billingTableSettings, usageTokens, type BillingDimension, type BillingTableSettings } from "../lib/billing";
import { cacheUtilization } from "../lib/llm-usage";
import AppSelect from "./AppSelect.vue";
import BigNumber from "./BigNumber.vue";
import Modal from "./Modal.vue";

const props = defineProps<{
  dimension: BillingDimension;
  title: string;
  label: string;
  hint?: string;
  empty?: string;
  rows?: BillingSlice[];
  money: (micros: number) => string;
  share: (micros: number) => string;
}>();

const cacheHint = "缓存命中率 = 本行缓存命中 Token ÷ 本行输入 Token";
const sizes = billingPageSizes.map(size => ({ value: String(size), label: size ? `${size} 条` : "全部" }));
const storageKey = `diana:billing-table:${props.dimension}`;
let stored = "";
try { stored = localStorage.getItem(storageKey) ?? ""; } catch { /* 禁用本地存储时仍能调整本次显示 */ }
const settings = ref(billingTableSettings(props.dimension, stored));
const draft = ref<BillingTableSettings | null>(null);
const columns = computed(() => billingColumns.filter(column => settings.value.columns.includes(column.id)));
const card = ref<HTMLElement | null>(null);
const current = ref(1);
const page = computed(() => billingPage(props.rows ?? [], settings.value.pageSize, current.value));
watch(() => props.rows, () => { current.value = 1; });

function openSettings(): void {
  draft.value = { pageSize: settings.value.pageSize, columns: [...settings.value.columns] };
}
function applySettings(): void {
  if (!draft.value?.columns.length) return;
  if (draft.value.pageSize !== settings.value.pageSize) current.value = 1;
  settings.value = draft.value;
  draft.value = null;
  try { localStorage.setItem(storageKey, JSON.stringify(settings.value)); } catch { /* 仅本次生效 */ }
}
async function goTo(number: number): Promise<void> {
  current.value = number;
  await nextTick();
  card.value?.scrollIntoView({ block: "start" });
}
</script>

<style scoped>
.breakdown {
  container-type: inline-size;
  min-width: 0;
  scroll-margin-top: calc(var(--topbar-height) + var(--view-header-height, 84px) + 12px);
}
.card-header { align-items: center; flex-wrap: nowrap; gap: 8px 12px; }
.card-header button { margin-left: auto; }
.card-body { padding-top: 12px; }
table { width: 100%; border-collapse: collapse; font-variant-numeric: tabular-nums; font-size: 13px; }
th, td { padding: 10px 8px; text-align: right; border-bottom: 1px solid var(--border); white-space: nowrap; }
thead th { font-weight: 600; color: var(--text-secondary); font-size: 12px; }
th:first-child, .empty { text-align: left; white-space: normal; overflow-wrap: anywhere; }
tbody th { font-weight: 400; }
tbody th :deep(small) { display: block; color: var(--muted); font-size: 11.5px; margin-top: 3px; }
.metric-label { display: none; }
.pager { display: flex; align-items: center; justify-content: flex-end; gap: 8px; flex-wrap: wrap; padding-top: 12px; font-size: 12px; color: var(--muted); }
.pager span { margin-right: auto; }
fieldset { border: 0; margin: 16px 0 0; padding: 0; }
legend { color: var(--text-secondary); font-size: 12.5px; font-weight: 600; }
.column-options { display: grid; grid-template-columns: repeat(2, 1fr); margin-top: 4px; }
.check-item { min-height: 40px; }
.reset { margin-right: auto; }

@container (max-width: 620px) {
  .card-header { flex-wrap: wrap; }
  .card-header .card-sub { order: 1; flex-basis: 100%; }
}
/* 侧栏和卡片分栏都会压缩表格，按卡片可用宽度切换，保留选中的每项指标。 */
@container (max-width: 820px) {
  table, tbody { display: block; }
  thead { position: absolute; width: 1px; height: 1px; overflow: hidden; clip-path: inset(50%); }
  tbody tr { display: grid; grid-template-columns: repeat(4, minmax(0, 1fr)); gap: 10px 8px; padding: 12px 0; }
  tbody tr + tr { border-top: 1px solid var(--border); }
  tbody th, td { padding: 0; border: 0; white-space: normal; overflow-wrap: anywhere; text-align: left; }
  tbody th, .empty { grid-column: 1 / -1; }
  tbody th { font-weight: 600; }
  tbody th :deep(small) { font-weight: 400; }
  .metric-label { display: block; color: var(--muted); font-size: 11.5px; margin-bottom: 2px; }
}
@container (max-width: 360px) {
  tbody tr { grid-template-columns: repeat(2, minmax(0, 1fr)); }
}
</style>
