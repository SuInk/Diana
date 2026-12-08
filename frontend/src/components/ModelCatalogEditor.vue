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

    <Modal v-if="draft" :title="editingID ? '编辑模型' : '自定义模型'" :initial-focus="editingID ? '#model-smart-config' : '#model-metadata-id'" @close="cancel">
      <div class="model-editor-body">
      <div class="model-smart">
        <AppSwitch id="model-smart-config" :model-value="draft.smart" @update:model-value="setSmart">智能配置</AppSwitch>
        <p class="hint">{{ draft.smart ? "上下文、输出上限、输入输出类型和思考设置都跟随模型目录与同步信息。" : "按下面填的值；数字留空的项仍跟随模型目录。" }}改动在保存提供商配置后生效。</p>
      </div>
      <div class="field">
        <label for="model-metadata-id">模型 ID</label>
        <input id="model-metadata-id" ref="idInput" v-model="draft.id" class="input model-id-input" :readonly="Boolean(editingID)" autocomplete="off" placeholder="例如 my-vision-model" />
      </div>
      <fieldset class="model-form" :disabled="draft.smart">
        <div class="field">
          <label for="model-metadata-context">上下文窗口 <span class="muted">Token</span></label>
          <input id="model-metadata-context" v-model="draft.context" class="input" inputmode="numeric" :placeholder="contextPlaceholder" aria-describedby="model-context-hint" />
          <span id="model-context-hint" class="hint">{{ contextHint }}</span>
        </div>
        <div class="field">
          <label for="model-metadata-max-output">最大输出 <span class="muted">Token</span></label>
          <input id="model-metadata-max-output" v-model="draft.maxOutput" class="input" inputmode="numeric" :placeholder="maxOutputPlaceholder" aria-describedby="model-max-output-hint" />
          <span id="model-max-output-hint" class="hint">单次回复最多生成多少，含思考内容。</span>
        </div>
      </fieldset>
      <AppDisclosure id="model-advanced" title="高级设置" :default-open="advancedOpen">
        <fieldset class="model-form model-advanced" :disabled="draft.smart">
          <div class="field">
            <label for="model-metadata-max-input">最大输入 <span class="muted">Token</span></label>
            <input id="model-metadata-max-input" v-model="draft.maxInput" class="input" inputmode="numeric" :placeholder="maxInputPlaceholder" aria-describedby="model-max-input-hint" />
            <span id="model-max-input-hint" class="hint">单次请求里输入最多占多少，超出时先裁旧历史。</span>
          </div>
          <div class="field">
            <span class="model-field-label">输入类型</span>
            <div class="model-capability-options" role="group" aria-label="输入类型">
              <button v-for="item in inputOptions" :key="item.value" type="button" class="model-check" :aria-pressed="draft.input.includes(item.value)" @click="toggle('input', item.value)"><span class="model-check-box" aria-hidden="true"><Check v-if="draft.input.includes(item.value)" :size="11" :stroke-width="3" /></span>{{ item.label }}</button>
            </div>
          </div>
          <div class="field">
            <span class="model-field-label">输出类型</span>
            <div class="model-capability-options" role="group" aria-label="输出类型">
              <button v-for="item in outputOptions" :key="item.value" type="button" class="model-check" :aria-pressed="draft.output.includes(item.value)" @click="toggle('output', item.value)"><span class="model-check-box" aria-hidden="true"><Check v-if="draft.output.includes(item.value)" :size="11" :stroke-width="3" /></span>{{ item.label }}</button>
            </div>
            <span class="hint">输入图片 + 输出文字用于视觉理解；输出图片用于图片生成，再勾动图才会接 GIF 请求。</span>
          </div>
          <div class="field">
            <span class="model-field-label">思考档位（从低到高）</span>
            <div class="model-capability-options" role="group" aria-label="思考档位">
              <span v-for="effort in shownEfforts" :key="effort" class="model-effort" :class="{ following: !draft.efforts.length }">{{ levelLabel(effort) }}<button type="button" class="model-effort-remove" :aria-label="`去掉${levelLabel(effort)}档`" @click="removeEffort(effort)"><X :size="12" aria-hidden="true" /></button></span>
              <button v-if="remainingEfforts.length" type="button" class="model-effort model-effort-add" :aria-expanded="addingEffort" aria-label="添加思考档位" @click="addingEffort = !addingEffort"><Plus :size="14" aria-hidden="true" /></button>
            </div>
            <div v-if="addingEffort && remainingEfforts.length" class="model-capability-options" role="group" aria-label="可添加的档位">
              <button v-for="effort in remainingEfforts" :key="effort" type="button" class="model-effort model-effort-option" @click="addEffort(effort)"><Plus :size="12" aria-hidden="true" />{{ levelLabel(effort) }}</button>
            </div>
            <span class="hint">{{ effortsHint }}</span>
          </div>
          <div class="field">
            <span class="model-field-label">思考参数映射</span>
            <AppSelect v-if="modeOptions.length" id="model-reasoning-mode" v-model="draft.reasoningMode" :disabled="draft.smart" :options="modeOptions.map(option => ({ value: option.value, label: option.label }))" aria-label="思考发送方式" />
            <span v-if="modeHint" class="hint">{{ modeHint }}</span>
            <div class="model-capability-options model-param-tabs" role="tablist" aria-label="选择要编辑的档位">
              <button v-for="effort in paramEfforts" :key="effort" type="button" role="tab" class="model-param-tab" :aria-selected="paramEffort === effort" @click="paramEffort = effort">{{ levelLabel(effort) }}<span v-if="draft.reasoningParams[effort]?.trim()" class="model-param-dot" aria-label="已设置"></span></button>
            </div>
            <textarea v-if="paramEffort" :key="paramEffort" v-model="draft.reasoningParams[paramEffort]" class="input model-param-json" rows="3" spellcheck="false" :aria-label="`${levelLabel(paramEffort)}档自定义 JSON`" placeholder='{}'></textarea>
            <span class="hint">按档位把 JSON 对象逐层合并进请求体，写 null 删掉字段。例如通义千问加思考预算：<code>{"thinking_budget": 4096}</code></span>
            <div v-if="paramEffort" class="model-param-preview">
              <span class="model-field-label">「{{ levelLabel(paramEffort) }}」档实际发送</span>
              <pre>{{ previewText }}</pre>
            </div>
          </div>
        </fieldset>
      </AppDisclosure>
      <p v-if="error" class="model-metadata-error" role="alert">{{ error }}</p>
      </div>
      <template #footer><button class="btn ghost model-reset" type="button" @click="reset">重置表单</button><span class="model-footer-gap"></span><button class="btn ghost" type="button" @click="cancel">取消</button><button class="btn primary" type="button" @click="apply"><Check :size="14" aria-hidden="true" />应用</button></template>
    </Modal>

    <div v-if="modelValue.length" class="model-chips model-catalog-list" aria-label="模型列表">
      <span v-for="model in modelValue" :key="model.id" class="model-chip model-catalog-chip" :class="{ 'is-off': model.disabled }" @click="toggleChip($event, model)">
        <label class="model-catalog-label" :title="`${model.id} · ${summary(model)}`">
          <input type="checkbox" class="model-catalog-toggle" :checked="!model.disabled" :disabled="disabled || Boolean(draft)" :aria-label="`启用模型 ${model.id}`" @change="setEnabled(model, ($event.target as HTMLInputElement).checked)" />
          <Check v-if="!model.disabled" class="model-catalog-check" :size="13" :stroke-width="2.5" aria-hidden="true" />
          <span class="model-chip-id">{{ model.name || model.id }}</span>
        </label>
        <button class="model-chip-remove model-catalog-edit" type="button" :disabled="disabled || Boolean(draft)" :aria-label="`测试模型 ${model.id}`" title="测试模型" @click="emit('test', model.id)"><Plug :size="12" :stroke-width="2" aria-hidden="true" /></button>
        <button class="model-chip-remove model-catalog-edit" type="button" :disabled="disabled || Boolean(draft)" :aria-label="`编辑模型 ${model.id}`" title="编辑模型" @click="start(model)"><Pencil :size="12" :stroke-width="2" aria-hidden="true" /></button>
        <button class="model-chip-remove" type="button" :disabled="disabled || Boolean(draft)" :aria-label="`移除模型 ${model.id}`" title="删除模型" @click="remove(model)"><X :size="14" :stroke-width="2.25" aria-hidden="true" /></button>
      </span>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed, nextTick, ref, watch } from "vue";
import { Check, Pencil, Plug, Plus, X } from "@lucide/vue";
import type { LLMModelInfo } from "../api";
import { applyModelMetadataDraft, createCatalogModelDraft, createModelMetadataDraft, hasModelOverrides, modelCapabilitySummary, type ModelMetadataDraft } from "../lib/model-metadata";
import { reasoningLevels, reasoningModeOptions, previewReasoningFields, sortReasoningLevels } from "../lib/model-reasoning";
import { askConfirm } from "../lib/confirm";
import Modal from "./Modal.vue";
import AppSwitch from "./AppSwitch.vue";
import AppSelect from "./AppSelect.vue";
import AppDisclosure from "./AppDisclosure.vue";

const props = defineProps<{ modelValue: LLMModelInfo[]; disabled?: boolean; providerWindow?: number; provider?: string }>();
const emit = defineEmits<{ "update:modelValue": [LLMModelInfo[]]; "editing-change": [boolean]; test: [string] }>();
const quickIDs = ref("");
const draft = ref<ModelMetadataDraft | null>(null);
const editingID = ref<string>();
const error = ref("");
const idInput = ref<HTMLInputElement>();
// 切回手动时恢复之前填的值；打开时的草稿留给「重置表单」。
let manualDraft: ModelMetadataDraft | null = null;
let openedDraft: ModelMetadataDraft | null = null;
const addingEffort = ref(false);
const currentModel = computed(() => props.modelValue.find(model => model.id === editingID.value));
watch(() => props.modelValue, () => {
  if (draft.value && editingID.value && !currentModel.value) cancel();
});
// 输入框直接显示目录值，留空就按它算。
const contextPlaceholder = computed(() => {
  const reference = currentModel.value?.context_window_tokens;
  return reference ? String(reference) : "留空使用提供商设置或兜底值";
});
const contextHint = computed(() => props.providerWindow ? `提供商统一覆盖为 ${props.providerWindow.toLocaleString("en-US")}，优先于这里。` : "这个模型实际用的上下文预算。");
const maxInputPlaceholder = computed(() => currentModel.value?.max_input_tokens ? String(currentModel.value.max_input_tokens) : "留空只受上下文窗口限制");
const modalityOptions = [{ value: "text", label: "文字" }, { value: "image", label: "图片" }, { value: "audio", label: "音频" }, { value: "video", label: "视频" }];
// 动图只是输出能力：生图候选按它筛，GIF 请求不会落到只出静图的模型上。
const outputModalityOptions = [...modalityOptions, { value: "animation", label: "动图" }];
function options(base: typeof modalityOptions, values: string[]) { return [...base, ...values.filter(value => !base.some(item => item.value === value)).map(value => ({ value, label: value }))]; }
const inputOptions = computed(() => options(modalityOptions, draft.value?.input ?? []));
const outputOptions = computed(() => options(outputModalityOptions, draft.value?.output ?? []));

const modeOptions = computed(() => reasoningModeOptions(props.provider ?? ""));
const modeHint = computed(() => modeOptions.value.find(option => option.value === draft.value?.reasoningMode)?.hint);
const maxOutputPlaceholder = computed(() => {
  if (currentModel.value?.max_output_tokens) return String(currentModel.value.max_output_tokens);
  return props.provider === "anthropic" ? "留空按 32000 发（Anthropic 必填）" : "留空不发，由服务端按模型处理";
});
const advancedOpen = computed(() => Boolean(draft.value && !draft.value.smart && (draft.value.maxInput || draft.value.efforts.length || draft.value.reasoningMode || Object.values(draft.value.reasoningParams).some(raw => raw.trim()) || currentModel.value?.capabilities_override)));
function levelLabel(value: string): string { return reasoningLevels.find(level => level.value === value)?.label ?? value; }
// 后端单独给出不看手动设置的目录档位（models.dev 优先），手动设过档位也能看到原值。
const catalogEfforts = computed(() => sortReasoningLevels(currentModel.value?.catalog_reasoning_efforts ?? []));
// 没手动改过档位时显示目录档位（虚线），增删任何一档就转成手动列表。
const shownEfforts = computed(() => draft.value?.efforts.length ? draft.value.efforts : catalogEfforts.value);
const remainingEfforts = computed(() => reasoningLevels.map(level => level.value).filter(value => !shownEfforts.value.includes(value)));
const effortsHint = computed(() => {
  if (draft.value?.efforts.length) {
    const catalog = catalogEfforts.value.length ? `目录档位：${catalogEfforts.value.map(levelLabel).join(" / ")}。` : "";
    return `用途里的思考强度只能选这些档位，选了没列的档位时按最近的更高档发。全部去掉就回到跟随模型目录。${catalog}`;
  }
  return catalogEfforts.value.length ? "虚线是模型目录的档位；增删任意一档就转为手动列表。" : "目录没标档位，不限制：用途里选什么档就发什么档。";
});
// 自定义 JSON 按当前可选档位编辑；没手动选档位时列出目录档位，再没有就列全部。
const paramEfforts = computed(() => {
  const selected = shownEfforts.value;
  const base = selected?.length ? selected : reasoningLevels.map(level => level.value);
  return reasoningLevels.map(level => level.value).filter(value => base.includes(value));
});
const paramEffort = ref("");
watch(paramEfforts, efforts => { if (!efforts.includes(paramEffort.value)) paramEffort.value = efforts.find(effort => effort === "high") ?? efforts[efforts.length - 1] ?? ""; }, { immediate: true });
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
  const created = createModelMetadataDraft(model);
  draft.value = created;
  openedDraft = cloneDraft(created);
  manualDraft = null;
  addingEffort.value = false;
  error.value = "";
  emit("editing-change", true);
  await nextTick();
  if (!model) idInput.value?.focus();
}
function cancel() { draft.value = null; editingID.value = undefined; error.value = ""; manualDraft = openedDraft = null; emit("editing-change", false); }
// 草稿是响应式代理，structuredClone 克隆不了，走 JSON。
function cloneDraft(value: ModelMetadataDraft): ModelMetadataDraft { return JSON.parse(JSON.stringify(value)); }
function setSmart(on: boolean) {
  if (!draft.value) return;
  error.value = "";
  addingEffort.value = false;
  if (on) {
    manualDraft = cloneDraft(draft.value);
    draft.value = currentModel.value ? createCatalogModelDraft(currentModel.value) : { ...draft.value, smart: true };
    draft.value.id = manualDraft.id;
    return;
  }
  draft.value = manualDraft ? { ...manualDraft, smart: false } : { ...draft.value, smart: false };
}
function reset() {
  if (!openedDraft) return;
  draft.value = cloneDraft(openedDraft);
  manualDraft = null;
  addingEffort.value = false;
  error.value = "";
}
function removeEffort(value: string) {
  if (!draft.value) return;
  draft.value.efforts = shownEfforts.value.filter(item => item !== value);
  error.value = "";
}
function addEffort(value: string) {
  if (!draft.value) return;
  draft.value.efforts = sortReasoningLevels([...shownEfforts.value, value]);
  if (!remainingEfforts.value.length) addingEffort.value = false;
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
async function remove(model: LLMModelInfo) {
  const name = model.name || model.id;
  const ok = await askConfirm({ title: "移除模型", message: `从列表里移除「${name}」？保存提供商配置后生效。`, confirmLabel: "移除", danger: true });
  if (ok) emit("update:modelValue", props.modelValue.filter(item => item.id !== model.id));
}
</script>

<style scoped>
.model-catalog-editor { display: grid; gap: 12px; min-width: 0; }
.model-catalog-tools { display: flex; gap: 10px; align-items: center; }
.model-catalog-tools > .input-group { flex: 1; min-width: 0; }
.model-catalog-tools > .btn { flex: none; }
/* 沿用设置向导里的 .model-chip 小标签：等宽小字、细边框，前面加启用勾选，后面编辑和移除。 */
.model-catalog-list { max-height: 264px; overflow: auto; scrollbar-width: thin; }
.model-catalog-chip { background: transparent; cursor: pointer; }
.model-catalog-label { position: relative; display: inline-flex; align-items: center; gap: 4px; min-width: 0; cursor: pointer; }
/* 勾选框不画方框：原生 checkbox 只留给读屏和键盘，启用时名字前显示主题色对勾，未启用时名字变灰。 */
.model-catalog-toggle { position: absolute; width: 1px; height: 1px; margin: 0; opacity: 0; pointer-events: none; }
.model-catalog-label:has(.model-catalog-toggle:focus-visible) { outline: 2px solid var(--accent); outline-offset: 2px; border-radius: 4px; }
.model-catalog-check { flex: none; color: var(--accent); }
.model-catalog-chip.is-off .model-chip-id { color: var(--muted); }
/* 测试和编辑按钮弱化：比移除的 × 小一号、灰色，悬停才用强调色。 */
.model-catalog-edit { color: var(--muted); }
.model-catalog-edit > svg { width: 12px; height: 12px; }
.model-catalog-edit:hover { background: var(--accent-soft); color: var(--accent); }
.model-catalog-chip button:disabled { opacity: .4; cursor: default; }
.model-editor-body { display: grid; gap: 18px; }
.model-editor-body .hint { margin: 0; font-size: 11.5px; color: var(--muted); }
.model-smart { display: grid; gap: 4px; }
.model-form { display: grid; gap: 16px; min-width: 0; margin: 0; padding: 0; border: 0; }
.model-form:disabled { opacity: .6; }
.model-form .muted { margin-left: 4px; font-size: 11px; font-weight: 400; }
.model-advanced { padding-top: 8px; }
.model-id-input { font-family: var(--font-mono, ui-monospace, SFMono-Regular, Menlo, monospace); }
.model-field-label { font-size: 13px; font-weight: 600; }
.model-capability-options { display: flex; flex-wrap: wrap; gap: 8px; }
.model-check { display: inline-flex; align-items: center; gap: 8px; min-height: 34px; padding: 5px 12px; border: 1px solid var(--border); border-radius: 8px; background: var(--surface); color: var(--text); font: inherit; font-size: 13px; cursor: pointer; }
.model-check[aria-pressed="true"] { background: var(--surface-2); border-color: var(--border-strong); }
.model-check-box { display: inline-flex; align-items: center; justify-content: center; width: 16px; height: 16px; border: 1px solid var(--border-strong); border-radius: 4px; background: var(--surface); }
.model-check[aria-pressed="true"] .model-check-box { border-color: var(--accent); background: var(--accent); color: #fff; }
.model-effort { display: inline-flex; align-items: center; gap: 6px; min-height: 34px; padding: 4px 6px 4px 12px; border: 1px solid var(--border-strong); border-radius: 8px; background: var(--surface); color: var(--text); font: inherit; font-size: 13px; }
.model-effort.following { border-style: dashed; color: var(--muted); }
.model-effort-remove { display: inline-flex; padding: 3px; border: 0; border-radius: 4px; background: transparent; color: var(--muted); cursor: pointer; }
.model-effort-remove:hover { background: var(--surface-2); color: var(--text); }
.model-effort-add { padding: 4px 10px; cursor: pointer; color: var(--muted); }
.model-effort-option { padding: 4px 12px; gap: 4px; border-style: dashed; color: var(--muted); cursor: pointer; }
.model-effort-add:hover, .model-effort-option:hover { color: var(--accent); border-color: var(--accent); }
.model-check:focus-visible, .model-effort:focus-visible, .model-effort-remove:focus-visible, .model-param-tab:focus-visible { outline: 2px solid var(--accent); outline-offset: 2px; }
.model-form:disabled button { cursor: default; }
.model-param-tabs { gap: 4px; }
.model-param-tab { display: inline-flex; align-items: center; gap: 4px; min-height: 28px; padding: 3px 10px; border: 1px solid transparent; border-radius: 6px; background: transparent; color: var(--muted); font: inherit; font-size: 12px; cursor: pointer; }
.model-param-tab[aria-selected="true"] { color: var(--accent); border-color: var(--accent); background: color-mix(in srgb, var(--accent) 9%, var(--surface)); }
.model-param-json { min-height: 72px; font-family: var(--font-mono, ui-monospace, SFMono-Regular, Menlo, monospace); font-size: 12px; resize: vertical; }
.model-param-dot { width: 6px; height: 6px; border-radius: 50%; background: var(--accent); }
.model-param-preview { display: grid; gap: 4px; }
.model-param-preview pre { margin: 0; padding: 8px 10px; border-radius: 8px; background: var(--surface-2); font-size: 12px; white-space: pre-wrap; overflow-wrap: anywhere; }
.model-metadata-error { color: var(--danger, #d2453b); margin: 0; font-size: 12px; }
.model-reset { padding-inline: 4px; color: var(--muted); text-decoration: underline; text-underline-offset: 3px; }
.model-footer-gap { flex: 1; }
@media (max-width: 640px) {
  .model-catalog-tools { flex-direction: column; align-items: stretch; }
  .model-catalog-list { max-height: 320px; }
  .model-check, .model-effort { min-height: 40px; }
}
</style>
