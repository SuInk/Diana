<!-- Copyright (c) 2025-now SuInk.
     Licensed under the Limited Redistribution License in the repository root. -->
<template>
  <div class="model-catalog-editor">
    <div class="model-catalog-tools" v-if="!draft">
      <div class="input-group">
        <input v-model="quickIDs" class="input" aria-label="快速添加模型 ID" placeholder="模型 ID，多个用逗号分隔" @keydown.enter.prevent="addIDs" />
        <button class="btn" type="button" :disabled="disabled || !quickIDs.trim()" @click="addIDs">添加 ID</button>
      </div>
      <button class="btn" type="button" :disabled="disabled" @click="start()"><Plus :size="14" aria-hidden="true" />自定义模型</button>
    </div>

    <Modal v-if="draft" wide :title="editingID ? '编辑模型' : '自定义模型'" :initial-focus="editingID ? '#model-metadata-context' : '#model-metadata-id'" @close="cancel">
      <p class="hint">设置应用到当前草稿，保存提供商配置后生效。</p>
      <div class="model-metadata-fields">
        <div class="field">
          <label for="model-metadata-id">模型 ID</label>
          <input id="model-metadata-id" ref="idInput" v-model="draft.id" class="input" :readonly="Boolean(editingID)" autocomplete="off" placeholder="例如 my-vision-model" />
        </div>
        <div class="field">
          <label for="model-metadata-context">上下文窗口 <span class="muted">Token</span></label>
          <input id="model-metadata-context" ref="contextInput" v-model="draft.context" class="input" inputmode="numeric" placeholder="留空使用提供商设置或兜底值" aria-describedby="model-context-hint" />
          <span id="model-context-hint" class="hint">{{ contextHint }}</span>
        </div>
        <div class="field">
          <label for="model-metadata-max-input">最大输入 <span class="muted">Token</span></label>
          <input id="model-metadata-max-input" v-model="draft.maxInput" class="input" inputmode="numeric" placeholder="留空只受上下文窗口限制" aria-describedby="model-max-input-hint" />
          <span id="model-max-input-hint" class="hint">单次请求里输入最多占多少，超出时先裁旧历史。{{ catalogHint(currentModel?.max_input_tokens) }}</span>
        </div>
        <div class="field">
          <label for="model-metadata-max-output">最大输出 <span class="muted">Token</span></label>
          <input id="model-metadata-max-output" v-model="draft.maxOutput" class="input" inputmode="numeric" :placeholder="maxOutputPlaceholder" aria-describedby="model-max-output-hint" />
          <span id="model-max-output-hint" class="hint">单次回复最多生成多少，含思考内容。{{ catalogHint(currentModel?.max_output_tokens) }}</span>
        </div>
      </div>
      <AppSwitch v-model="draft.overrideCapabilities">手动设置模型能力</AppSwitch>
      <p class="hint">{{ draft.overrideCapabilities ? '输入图片 + 输出文字用于视觉理解；输出图片用于图片生成，再勾动图才会接 GIF 请求（gpt-image-2.6 会自动勾上）。' : '跟随同步的能力信息；没有能力信息时保持待确认。' }}</p>
      <div v-if="draft.overrideCapabilities" class="model-capability-fields">
        <div class="field">
          <span class="model-capability-label">输入能力</span>
          <div class="model-capability-options" role="group" aria-label="输入能力">
            <button v-for="item in inputOptions" :key="item.value" type="button" class="model-capability-option" :aria-pressed="draft.input.includes(item.value)" @click="toggle('input', item.value)"><Check v-if="draft.input.includes(item.value)" :size="13" aria-hidden="true" />{{ item.label }}</button>
          </div>
        </div>
        <div class="field">
          <span class="model-capability-label">输出能力</span>
          <div class="model-capability-options" role="group" aria-label="输出能力">
            <button v-for="item in outputOptions" :key="item.value" type="button" class="model-capability-option" :aria-pressed="draft.output.includes(item.value)" @click="toggle('output', item.value)"><Check v-if="draft.output.includes(item.value)" :size="13" aria-hidden="true" />{{ item.label }}</button>
          </div>
        </div>
      </div>
      <section class="model-reasoning" aria-labelledby="model-reasoning-title">
        <h3 id="model-reasoning-title" class="model-section-title">思考</h3>
        <div class="field">
          <span class="model-capability-label">可选档位</span>
          <div class="model-capability-options" role="group" aria-label="可选思考档位">
            <button v-for="level in reasoningLevels" :key="level.value" type="button" class="model-capability-option" :aria-pressed="draft.efforts.includes(level.value)" @click="toggleEffort(level.value)"><Check v-if="draft.efforts.includes(level.value)" :size="13" aria-hidden="true" />{{ level.label }}</button>
          </div>
          <span class="hint">{{ effortsHint }}</span>
        </div>
        <div v-if="modeOptions.length" class="field model-reasoning-mode">
          <label for="model-reasoning-mode">发送方式</label>
          <AppSelect id="model-reasoning-mode" v-model="draft.reasoningMode" :options="modeOptions.map(option => ({ value: option.value, label: option.label }))" aria-label="思考发送方式" />
          <span class="hint">{{ modeHint }}</span>
        </div>
        <AppDisclosure id="model-reasoning-params" :title="customParamsTitle">
          <div class="model-param-body">
            <p class="hint">按档位把一个 JSON 对象逐层合并进请求体，对象里的值覆盖同名字段，写 null 删掉这个字段。例如通义千问加思考预算：<code>{"thinking_budget": 4096}</code></p>
            <div class="model-capability-options" role="tablist" aria-label="选择要编辑的档位">
              <button v-for="effort in paramEfforts" :key="effort" type="button" role="tab" class="model-capability-option" :aria-selected="paramEffort === effort" :aria-pressed="paramEffort === effort" @click="paramEffort = effort">{{ levelLabel(effort) }}<span v-if="draft.reasoningParams[effort]?.trim()" class="model-param-dot" aria-label="已设置"></span></button>
            </div>
            <textarea v-if="paramEffort" :key="paramEffort" v-model="draft.reasoningParams[paramEffort]" class="input model-param-json" rows="4" spellcheck="false" :aria-label="`${levelLabel(paramEffort)}档自定义 JSON`" placeholder="{}"></textarea>
            <div v-if="paramEffort" class="model-param-preview">
              <span class="model-capability-label">「{{ levelLabel(paramEffort) }}」档实际发送</span>
              <pre>{{ previewText }}</pre>
            </div>
          </div>
        </AppDisclosure>
      </section>
      <p v-if="error" class="model-metadata-error" role="alert">{{ error }}</p>
      <template #footer><button class="btn ghost" type="button" @click="cancel">取消编辑</button><button class="btn primary" type="button" @click="apply"><Check :size="14" aria-hidden="true" />应用模型设置</button></template>
    </Modal>

    <div v-if="modelValue.length" class="model-catalog-list" aria-label="模型列表">
      <div v-for="model in modelValue" :key="model.id" class="model-chip model-catalog-chip" :class="{ 'is-off': model.disabled }" @click="toggleChip($event, model)">
        <label class="model-catalog-label" :title="`${model.id} · ${summary(model)}`">
          <input type="checkbox" :checked="!model.disabled" :disabled="disabled || Boolean(draft)" :aria-label="`启用模型 ${model.id}`" @change="setEnabled(model, ($event.target as HTMLInputElement).checked)" />
          <span class="model-catalog-id">{{ model.name || model.id }}</span>
        </label>
        <span class="model-catalog-actions">
          <button class="model-chip-remove" type="button" :disabled="disabled || Boolean(draft)" :aria-label="`编辑模型 ${model.id}`" title="编辑模型" @click="start(model)"><Pencil :size="13" aria-hidden="true" /></button>
          <button class="model-chip-remove" type="button" :disabled="disabled || Boolean(draft)" :aria-label="`移除模型 ${model.id}`" title="删除模型" @click="remove(model.id)"><Trash2 :size="13" aria-hidden="true" /></button>
        </span>
      </div>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed, nextTick, ref, watch } from "vue";
import { Check, Pencil, Plus, Trash2 } from "@lucide/vue";
import type { LLMModelInfo } from "../api";
import { applyModelMetadataDraft, createModelMetadataDraft, hasModelOverrides, modelCapabilitySummary, type ModelMetadataDraft } from "../lib/model-metadata";
import { reasoningLevels, reasoningModeOptions, previewReasoningFields } from "../lib/model-reasoning";
import Modal from "./Modal.vue";
import AppSwitch from "./AppSwitch.vue";
import AppSelect from "./AppSelect.vue";
import AppDisclosure from "./AppDisclosure.vue";

const props = defineProps<{ modelValue: LLMModelInfo[]; disabled?: boolean; providerWindow?: number; provider?: string }>();
const emit = defineEmits<{ "update:modelValue": [LLMModelInfo[]]; "editing-change": [boolean] }>();
const quickIDs = ref("");
const draft = ref<ModelMetadataDraft | null>(null);
const editingID = ref<string>();
const error = ref("");
const idInput = ref<HTMLInputElement>();
const contextInput = ref<HTMLInputElement>();
const currentModel = computed(() => props.modelValue.find(model => model.id === editingID.value));
watch(() => props.modelValue, () => {
  if (draft.value && editingID.value && !currentModel.value) cancel();
});
const contextHint = computed(() => {
  const reference = currentModel.value?.context_window_tokens;
  const prefix = props.providerWindow ? `提供商统一覆盖为 ${props.providerWindow.toLocaleString("en-US")}，优先于模型窗口。` : "填写后用于这个模型的实际上下文预算。";
  return prefix + (reference ? `目录参考：${reference.toLocaleString("en-US")} Token。` : "");
});
const modalityOptions = [{ value: "text", label: "文字" }, { value: "image", label: "图片" }, { value: "audio", label: "音频" }, { value: "video", label: "视频" }];
// 动图只是输出能力：生图候选按它筛，GIF 请求不会落到只出静图的模型上。
const outputModalityOptions = [...modalityOptions, { value: "animation", label: "动图" }];
function options(base: typeof modalityOptions, values: string[]) { return [...base, ...values.filter(value => !base.some(item => item.value === value)).map(value => ({ value, label: value }))]; }
const inputOptions = computed(() => options(modalityOptions, draft.value?.input ?? []));
const outputOptions = computed(() => options(outputModalityOptions, draft.value?.output ?? []));

const modeOptions = computed(() => reasoningModeOptions(props.provider ?? ""));
const modeHint = computed(() => modeOptions.value.find(option => option.value === draft.value?.reasoningMode)?.hint);
const maxOutputPlaceholder = computed(() => props.provider === "anthropic" ? "留空按 32000 发（Anthropic 必填）" : "留空不发，由服务端按模型处理");
function catalogHint(value?: number): string { return value ? `目录参考：${value.toLocaleString("en-US")}。` : ""; }
function levelLabel(value: string): string { return reasoningLevels.find(level => level.value === value)?.label ?? value; }
const effortsHint = computed(() => {
  if (draft.value?.efforts.length) return "用途里的思考强度只能选这些档位，选了没勾的档位时按最近的更高档发。";
  const catalog = currentModel.value?.reasoning_efforts;
  return catalog?.length ? `不选表示跟随模型目录：${catalog.map(levelLabel).join(" / ")}。` : "不选表示不限制，用途里选什么档就发什么档。";
});
// 自定义 JSON 按当前可选档位编辑；没手动选档位时列出目录档位，再没有就列全部。
const paramEfforts = computed(() => {
  const selected = draft.value?.efforts.length ? draft.value.efforts : currentModel.value?.reasoning_efforts;
  const base = selected?.length ? selected : reasoningLevels.map(level => level.value);
  return reasoningLevels.map(level => level.value).filter(value => base.includes(value));
});
const paramEffort = ref("");
watch(paramEfforts, efforts => { if (!efforts.includes(paramEffort.value)) paramEffort.value = efforts.find(effort => effort === "high") ?? efforts[efforts.length - 1] ?? ""; }, { immediate: true });
const customParamsTitle = computed(() => {
  const count = Object.entries(draft.value?.reasoningParams ?? {}).filter(([effort, raw]) => raw.trim() && paramEfforts.value.includes(effort)).length;
  return count ? `每档自定义 JSON（已设 ${count} 档）` : "每档自定义 JSON（高级）";
});
const previewText = computed(() => {
  if (!draft.value || !paramEffort.value) return "";
  let custom: Record<string, unknown> | undefined;
  const raw = draft.value.reasoningParams[paramEffort.value]?.trim();
  if (raw) {
    try { custom = JSON.parse(raw); } catch { return "JSON 格式不对，保存时会提示。"; }
    if (typeof custom !== "object" || custom === null || Array.isArray(custom)) return "必须是 JSON 对象。";
  }
  const fields = previewReasoningFields(props.provider ?? "", draft.value.reasoningMode, paramEffort.value, custom);
  if (!draft.value.reasoningMode) return custom ? `按模型名自动折算的字段，再合并：\n${JSON.stringify(custom, null, 2)}` : "按协议和模型名自动折算。";
  return fields && Object.keys(fields).length ? JSON.stringify(fields, null, 2) : "不发任何思考字段。";
});

function summary(model: LLMModelInfo): string {
  const parts = [modelCapabilitySummary(model)];
  if (model.context_window_override) parts.push(`${model.context_window_override.toLocaleString("en-US")} Token`);
  if (model.max_output_tokens_override) parts.push(`输出 ${model.max_output_tokens_override.toLocaleString("en-US")}`);
  if (model.reasoning_mode) parts.push(`思考 ${reasoningModeOptions(props.provider ?? "").find(option => option.value === model.reasoning_mode)?.label ?? model.reasoning_mode}`);
  if (hasModelOverrides(model)) parts.push("手动设置");
  else if (model.custom) parts.push("自定义 ID");
  return parts.join(" · ");
}
async function start(model?: LLMModelInfo) {
  editingID.value = model?.id;
  draft.value = createModelMetadataDraft(model);
  error.value = "";
  emit("editing-change", true);
  await nextTick();
  (model ? contextInput.value : idInput.value)?.focus();
}
function cancel() { draft.value = null; editingID.value = undefined; error.value = ""; emit("editing-change", false); }
function toggleEffort(value: string) {
  if (!draft.value) return;
  const values = draft.value.efforts;
  draft.value.efforts = values.includes(value) ? values.filter(item => item !== value) : [...values, value];
  error.value = "";
}
function toggle(field: "input" | "output", value: string) {
  if (!draft.value) return;
  const values = draft.value[field];
  draft.value[field] = values.includes(value) ? values.filter(item => item !== value) : [...values, value];
  error.value = "";
}
function apply() {
  if (!draft.value) return;
  try { emit("update:modelValue", applyModelMetadataDraft(draft.value, props.modelValue, editingID.value)); cancel(); }
  catch (cause) { error.value = cause instanceof Error ? cause.message : "模型设置无效"; }
}
function addIDs() {
  const ids = [...new Set(quickIDs.value.split(/[,，\s]+/).filter(Boolean))];
  emit("update:modelValue", [...props.modelValue, ...ids.filter(id => !props.modelValue.some(model => model.id === id)).map(id => ({ id, custom: true }))]);
  quickIDs.value = "";
}
function setEnabled(model: LLMModelInfo, enabled: boolean) {
  if (props.disabled || draft.value) return;
  emit("update:modelValue", props.modelValue.map(item => item.id === model.id ? { ...item, disabled: !enabled || undefined } : item));
}
function toggleChip(event: MouseEvent, model: LLMModelInfo) {
  if (!(event.target instanceof Element) || event.target.closest("label, input, button")) return;
  setEnabled(model, Boolean(model.disabled));
}
function remove(id: string) { emit("update:modelValue", props.modelValue.filter(model => model.id !== id)); }
</script>

<style scoped>
.model-catalog-editor { display: grid; gap: 12px; min-width: 0; }
.model-catalog-tools { display: flex; gap: 10px; align-items: center; }
.model-catalog-tools > .input-group { flex: 1; min-width: 0; }
.model-catalog-tools > .btn { flex: none; }
.model-catalog-list { display:flex; flex-wrap:wrap; gap:6px; max-height:264px; overflow:auto; padding:2px; scrollbar-width:thin; }
/* 轻量标签：不描边、浅底小圆角。 */
.model-catalog-chip { gap:4px; padding:3px 2px 3px 8px; min-height:28px; font-size:13px; cursor:pointer; border:0; border-radius:6px; background:color-mix(in srgb, var(--text) 5%, transparent); transition:background .15s ease; }
.model-catalog-chip:hover, .model-catalog-chip:has(:focus-visible) { background:color-mix(in srgb, var(--text) 9%, transparent); }
.model-catalog-chip.is-off { color:var(--muted); }
.model-catalog-label { display:inline-flex; align-items:center; gap:6px; min-width:0; cursor:pointer; }
.model-catalog-label input { flex:0 0 14px; width:14px; height:14px; margin:0; accent-color:var(--accent); cursor:pointer; }
.model-catalog-id { overflow-wrap:anywhere; }
/* 编辑/删除占着位置但平时透明，悬停或键盘聚焦才显示：标签宽度不变，不会因为悬停换行跳动。 */
.model-catalog-actions { display:inline-flex; align-items:center; opacity:0; transition:opacity .15s ease; }
.model-catalog-chip:hover .model-catalog-actions, .model-catalog-chip:has(:focus-visible) .model-catalog-actions { opacity:1; }
.model-catalog-actions .model-chip-remove { width:22px; height:22px; color:var(--muted); }
.model-catalog-actions .model-chip-remove:hover { color:var(--err); }
.model-catalog-chip button:disabled { opacity:.4; cursor:default; }
@media (pointer: coarse) {
  /* 触屏没有悬停：操作按钮常显。 */
  .model-catalog-actions { opacity:1; }
  .model-catalog-actions .model-chip-remove { width:32px; height:32px; }
}
.model-metadata-panel { display: grid; gap: 10px; padding: 16px; border: 1px solid var(--border-strong); border-radius: 12px; background: var(--surface-2); }
.model-metadata-heading { display: flex; align-items: start; justify-content: space-between; gap: 12px; }
.model-metadata-heading strong { font-size: 14px; }
.model-metadata-heading p { margin: 5px 0 0; }
.model-metadata-fields, .model-capability-fields { display: grid; grid-template-columns: 1fr 1fr; gap: 14px; min-width: 0; }
.model-metadata-fields .field { min-width: 0; }
.model-metadata-fields .muted { margin-left: 4px; font-size: 11px; font-weight: 400; }
.model-metadata-panel > .hint { margin: 0; }
.model-capability-label { font-size: 12px; color: var(--muted); }
.model-capability-options { display: flex; flex-wrap: wrap; gap: 6px; }
.model-capability-option { display: inline-flex; align-items: center; justify-content: center; gap: 4px; min-height: 34px; min-width: 52px; padding: 5px 10px; border: 1px solid var(--border); border-radius: 8px; background: var(--surface); color: var(--muted); font: inherit; font-size: 12px; cursor: pointer; }
.model-capability-option[aria-pressed="true"] { color: var(--accent); border-color: var(--accent); background: color-mix(in srgb, var(--accent) 9%, var(--surface)); }
.model-capability-option:focus-visible { outline: 2px solid var(--accent); outline-offset: 2px; }
.model-reasoning { display: grid; gap: 12px; padding-top: 14px; border-top: 1px solid var(--border); }
.model-section-title { margin: 0; font-size: 14px; font-weight: 600; }
.model-reasoning-mode { max-width: 360px; }
.model-param-json { min-height: 96px; font-family: var(--font-mono, ui-monospace, SFMono-Regular, Menlo, monospace); font-size: 12px; resize: vertical; }
.model-param-dot { width: 6px; height: 6px; border-radius: 50%; background: var(--accent); }
.model-param-preview { display: grid; gap: 4px; }
.model-param-preview pre { margin: 0; padding: 8px 10px; border-radius: 8px; background: var(--surface-2); font-size: 12px; white-space: pre-wrap; overflow-wrap: anywhere; }
.model-param-body { display: grid; gap: 10px; padding-top: 6px; }
.model-param-body .hint { margin: 0; }
.model-metadata-error { color: var(--danger, #d2453b); margin: 0; font-size: 12px; }
.model-metadata-footer { display: flex; flex-wrap: wrap; justify-content: flex-end; gap: 8px; padding-top: 4px; }
@media (max-width: 640px) {
  .model-catalog-tools { flex-direction: column; align-items: stretch; }
  /* 窄屏上胶囊会长短不一地各占一行：改成整行宽的列表，名字过长省略，操作按钮靠右对齐。 */
  .model-catalog-list { display: grid; grid-template-columns: minmax(0, 1fr); gap: 6px; padding: 0; max-height: 320px; }
  .model-catalog-chip { display: flex; width: 100%; border-radius: 8px; padding: 4px 4px 4px 10px; }
  .model-catalog-label { flex: 1; }
  .model-catalog-actions { opacity: 1; }
  .model-catalog-id { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; overflow-wrap: normal; }
  .model-metadata-fields, .model-capability-fields { grid-template-columns: 1fr; }
  .model-reasoning-mode { max-width: none; }
  .model-metadata-panel { padding: 12px; }
  .model-capability-option { min-height: 40px; }
}
</style>
