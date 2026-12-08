// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.
import type { LLMModelInfo } from "../api";
import { isPlainObject, sortReasoningLevels } from "./model-reasoning.ts";

export function normalizeModelModalities(values?: string[]): string[] {
  return [...new Set((values ?? []).map(value => value.trim().toLowerCase()).filter(Boolean))];
}

export function effectiveModelInfo(model: LLMModelInfo): LLMModelInfo {
  return {
    ...model,
    input_modalities: normalizeModelModalities(model.capabilities_override?.input_modalities ?? model.input_modalities),
    output_modalities: normalizeModelModalities(model.capabilities_override?.output_modalities ?? model.output_modalities)
  };
}

/** 用户在「编辑模型」里填的字段：同步上游清单时原样保留，不被目录值覆盖。 */
const overrideKeys = ["context_window_override", "capabilities_override", "max_input_tokens_override", "max_output_tokens_override", "reasoning_efforts_override", "reasoning_mode", "reasoning_params"] as const;
type OverrideFields = Pick<LLMModelInfo, (typeof overrideKeys)[number]>;

function pickOverrides(model: LLMModelInfo | undefined, fallback?: LLMModelInfo): OverrideFields {
  const result: Record<string, unknown> = {};
  for (const key of overrideKeys) result[key] = model?.[key] ?? fallback?.[key];
  return result as OverrideFields;
}

export function hasModelOverrides(model: LLMModelInfo): boolean {
  return overrideKeys.some(key => {
    const value = model[key];
    return Array.isArray(value) ? value.length > 0 : value !== undefined && value !== null && value !== "" && value !== 0;
  });
}

/** 上游清单优先更新普通信息，本地覆盖值始终独立保留。 */
export function mergeModelMetadata(preferred: LLMModelInfo, fallback?: LLMModelInfo): LLMModelInfo {
  return effectiveModelInfo({
    ...fallback,
    ...preferred,
    disabled: fallback?.disabled ?? preferred.disabled,
    custom: preferred.custom || fallback?.custom || undefined,
    ...pickOverrides(preferred, fallback),
    input_modalities: normalizeModelModalities([...(preferred.input_modalities ?? []), ...(fallback?.input_modalities ?? [])]),
    output_modalities: normalizeModelModalities([...(preferred.output_modalities ?? []), ...(fallback?.output_modalities ?? [])])
  });
}

/** 同步淘汰旧目录项，但保留手动添加的 ID 和已编辑的模型。 */
export function syncModelMetadata(synced: LLMModelInfo[], stored: LLMModelInfo[]): LLMModelInfo[] {
  const previous = new Map(stored.map(model => [model.id, model]));
  const result = new Map<string, LLMModelInfo>();
  for (const model of synced) {
    const saved = previous.get(model.id);
    result.set(model.id, {
      ...model,
      custom: saved?.custom,
      disabled: saved?.disabled,
      ...pickOverrides(saved)
    });
  }
  for (const model of stored) {
    if (!result.has(model.id) && (model.disabled || model.custom || hasModelOverrides(model))) {
      result.set(model.id, { ...model });
    }
  }
  return [...result.values()];
}

export function modelCapabilitySummary(model: LLMModelInfo): string {
  const effective = effectiveModelInfo(model);
  const input = effective.input_modalities ?? [];
  const output = effective.output_modalities ?? [];
  const labels: string[] = [];
  if (output.includes("text")) labels.push(input.includes("image") ? "文字 / 视觉理解" : "文字");
  if (output.includes("image")) labels.push(input.includes("image") ? "图片生成 / 编辑" : "图片生成");
  if (output.includes("animation") || (output.includes("image") && imageModelSupportsAnimation(model.id, model))) labels.push("动图");
  if (output.includes("audio")) labels.push("音频输出");
  if (output.includes("video")) labels.push("视频输出");
  return labels.join(" · ") || "能力未标注";
}

// 和后端 ImageModelSupportsAnimation 同一套规则：模型目录都不标「动图」，已知能出
// GIF 的按名字认；手动设置过能力的以手动为准，勾掉就是不支持。
const animationImageModelPrefixes = ["gpt-image-2.6"];

export function imageModelSupportsAnimation(id: string, model?: LLMModelInfo): boolean {
  if (model?.capabilities_override) return normalizeModelModalities(model.capabilities_override.output_modalities).includes("animation");
  if (normalizeModelModalities(model?.output_modalities).includes("animation")) return true;
  const name = id.trim().toLowerCase().split("/").pop() ?? "";
  return animationImageModelPrefixes.some(prefix => name.startsWith(prefix));
}

export interface ModelMetadataDraft {
  id: string;
  context: string;
  /** 智能配置：所有字段跟随模型目录和同步信息，保存时清掉全部手动设置。 */
  smart: boolean;
  input: string[];
  output: string[];
  maxInput: string;
  maxOutput: string;
  /** 手动选的思考档位，空数组表示跟随目录。 */
  efforts: string[];
  reasoningMode: string;
  /** 每档自定义 JSON 的原文，空串表示不设。 */
  reasoningParams: Record<string, string>;
}

export function createModelMetadataDraft(model?: LLMModelInfo): ModelMetadataDraft {
  const effective = model ? effectiveModelInfo(model) : undefined;
  return {
    id: model?.id ?? "",
    context: model?.context_window_override ? String(model.context_window_override) : "",
    // 自定义模型没有目录可跟，默认手动；已有模型没改过任何项时默认智能配置。
    smart: model ? !hasModelOverrides(model) : false,
    // 创建时显式展示默认文字能力，用户可以改为视觉或生图。
    input: [...(effective?.input_modalities?.length ? effective.input_modalities : ["text"])],
    // 按名字认出来的动图模型（gpt-image-2.6）清单里不标 animation：打开手动设置时要
    // 先勾上，不然改别的能力一保存，动图就被悄悄关掉了。
    output: withKnownAnimation(model, [...(effective?.output_modalities?.length ? effective.output_modalities : ["text"])]),
    maxInput: model?.max_input_tokens_override ? String(model.max_input_tokens_override) : "",
    maxOutput: model?.max_output_tokens_override ? String(model.max_output_tokens_override) : "",
    efforts: [...(model?.reasoning_efforts_override ?? [])],
    reasoningMode: model?.reasoning_mode ?? "",
    reasoningParams: Object.fromEntries(Object.entries(model?.reasoning_params ?? {}).map(([effort, value]) => [effort, JSON.stringify(value, null, 2)]))
  };
}

/** 智能配置时展示的内容：去掉全部手动设置后的目录值。 */
export function createCatalogModelDraft(model: LLMModelInfo): ModelMetadataDraft {
  const stripped: Record<string, unknown> = { ...model };
  for (const key of overrideKeys) delete stripped[key];
  return { ...createModelMetadataDraft(stripped as unknown as LLMModelInfo), smart: true };
}

function sameModalities(a: string[], b: string[]): boolean {
  return a.length === b.length && a.every(value => b.includes(value));
}

function tokenField(raw: string, label: string): number {
  const text = raw.trim();
  const value = text ? Number(text) : 0;
  if (text && (!/^\d+$/.test(text) || !Number.isSafeInteger(value) || value <= 0)) throw new Error(`${label}请填写正整数 Token 数，留空表示不设置`);
  return value;
}

/** 解析每档自定义 JSON：必须是对象；只保留当前可选档位里的（没手动选档位时全保留）。 */
export function parseReasoningParams(draft: Pick<ModelMetadataDraft, "efforts" | "reasoningParams">): Record<string, Record<string, unknown>> | undefined {
  const result: Record<string, Record<string, unknown>> = {};
  for (const [effort, raw] of Object.entries(draft.reasoningParams)) {
    const text = raw.trim();
    if (!text || (draft.efforts.length && !draft.efforts.includes(effort))) continue;
    let parsed: unknown;
    try { parsed = JSON.parse(text); } catch { throw new Error(`「${effort}」档的自定义 JSON 格式不对`); }
    if (!isPlainObject(parsed)) throw new Error(`「${effort}」档的自定义 JSON 必须是对象，例如 {"thinking_budget": 4096}`);
    if (Object.keys(parsed).length) result[effort] = parsed;
  }
  return Object.keys(result).length ? result : undefined;
}

function withKnownAnimation(model: LLMModelInfo | undefined, output: string[]): string[] {
  if (!model || model.capabilities_override || !output.includes("image") || output.includes("animation")) return output;
  return imageModelSupportsAnimation(model.id, model) ? [...output, "animation"] : output;
}

export function applyModelMetadataDraft(input: ModelMetadataDraft, models: LLMModelInfo[], editingID?: string): LLMModelInfo[] {
  const draft = input.smart ? { ...input, context: "", maxInput: "", maxOutput: "", efforts: [], reasoningMode: "", reasoningParams: {} } : input;
  const id = (editingID ?? draft.id).trim();
  if (!id || /[,，\s]/.test(id)) throw new Error("请输入一个完整模型 ID，不要包含空格或逗号");
  if (!editingID && models.some(model => model.id === id)) throw new Error("这个模型已在列表中，请直接编辑它");
  const context = draft.context.trim();
  const window = context ? Number(context) : 0;
  if (context && (!/^\d+$/.test(context) || !Number.isSafeInteger(window) || window <= 0)) {
    throw new Error("上下文窗口请填写正整数 Token 数，留空表示取消覆盖");
  }
  const inputs = normalizeModelModalities(draft.input);
  const outputs = normalizeModelModalities(draft.output);
  if (!draft.smart && (!inputs.length || !outputs.length)) throw new Error("请至少选择一种输入类型和一种输出类型");
  const maxInput = tokenField(draft.maxInput, "最大输入");
  const maxOutput = tokenField(draft.maxOutput, "最大输出");
  if (window && maxInput > window) throw new Error("最大输入不能超过上下文窗口");
  if (window && maxOutput >= window) throw new Error("最大输出要小于上下文窗口");
  const efforts = sortReasoningLevels(draft.efforts);
  const reasoningParams = parseReasoningParams({ efforts, reasoningParams: draft.reasoningParams });
  const current = models.find(model => model.id === editingID);
  // 手动模式下能力没改动就不写覆盖，目录以后更新能力时还能跟上；原来就有覆盖的保留。
  const base = current && !current.capabilities_override ? createModelMetadataDraft(current) : undefined;
  const capabilitiesChanged = !base || !sameModalities(inputs, base.input) || !sameModalities(outputs, base.output);
  const next: LLMModelInfo = {
    ...current,
    id,
    custom: current?.custom || !editingID || undefined,
    context_window_override: window || undefined,
    capabilities_override: !draft.smart && capabilitiesChanged ? { input_modalities: inputs, output_modalities: outputs } : undefined,
    max_input_tokens_override: maxInput || undefined,
    max_output_tokens_override: maxOutput || undefined,
    reasoning_efforts_override: efforts.length ? efforts : undefined,
    reasoning_mode: draft.reasoningMode || undefined,
    reasoning_params: reasoningParams,
    // 保存前先按生效档位显示，免得用途页的档位不对；清掉手动档位就回到目录档位。
    reasoning_efforts: efforts.length ? efforts : current?.reasoning_efforts_override ? current.catalog_reasoning_efforts : current?.reasoning_efforts
  };
  return current ? models.map(model => model.id === editingID ? next : model) : [...models, next];
}
