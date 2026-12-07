// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

/** 单个模型的思考设置：可选档位、发送方式和预览，和后端 model/llm/model_overrides.go 对应。 */

export const reasoningLevels: ReadonlyArray<{ value: string; label: string }> = [
  { value: "none", label: "关闭" },
  { value: "minimal", label: "最低" },
  { value: "low", label: "低" },
  { value: "medium", label: "中" },
  { value: "high", label: "高" },
  { value: "xhigh", label: "更高" },
  { value: "max", label: "最高" },
  { value: "ultra", label: "极限" }
];

export function sortReasoningLevels(values: string[]): string[] {
  return reasoningLevels.map(level => level.value).filter(value => values.includes(value));
}

export interface ReasoningModeOption { value: string; label: string; hint: string }

const autoMode: ReasoningModeOption = { value: "", label: "自动", hint: "按协议和模型名折算（DeepSeek、Claude 各代、Gemini 各代有专门处理），其他模型发档位本身。" };
const customOnly: ReasoningModeOption = { value: "custom_only", label: "只发自定义 JSON", hint: "不发任何内置思考字段，请求体只合并下面每档填的 JSON。" };

export function reasoningModeOptions(provider: string): ReasoningModeOption[] {
  if (provider.startsWith("openai")) {
    const responses = provider === "openai_responses";
    return [
      autoMode,
      { value: "reasoning_effort", label: responses ? "reasoning.effort" : "reasoning_effort", hint: "直接发档位值，OpenAI 系模型和多数网关通用。" },
      { value: "thinking_type", label: "thinking.type", hint: "发 enabled / disabled 开关，智谱 GLM、Kimi 等用这种；「关闭」档发 disabled。" },
      { value: "enable_thinking", label: "enable_thinking", hint: "发 true / false 开关，通义千问、硅基流动等用这种；「关闭」档发 false。" },
      customOnly
    ];
  }
  if (provider === "anthropic") {
    return [
      autoMode,
      { value: "anthropic_adaptive", label: "adaptive + effort", hint: "thinking.type=adaptive 加 output_config.effort，当前一代 Claude。" },
      { value: "anthropic_budget", label: "budget_tokens", hint: "按档位折成 thinking.budget_tokens（最多占最大输出的一半），Claude 4.5 及更早。" },
      { value: "anthropic_effort", label: "只发 effort", hint: "只发 output_config.effort，用于思考关不掉的模型；「关闭」档退成 low。" },
      customOnly
    ];
  }
  if (provider === "gemini") return [autoMode, customOnly];
  return [];
}

/** 显式发送方式在某一档生成的字段（自定义 JSON 合并前）。自动方式返回 undefined。 */
function builtinReasoningFields(provider: string, mode: string, effort: string): Record<string, unknown> | undefined {
  const enabled = effort !== "none";
  switch (mode) {
    case "reasoning_effort": return provider === "openai_responses" ? { reasoning: { effort } } : { reasoning_effort: effort };
    case "thinking_type": return { thinking: { type: enabled ? "enabled" : "disabled" } };
    case "enable_thinking": return { enable_thinking: enabled };
    case "anthropic_adaptive": return enabled ? { thinking: { type: "adaptive" }, output_config: { effort: anthropicEffort(effort) } } : { thinking: { type: "disabled" } };
    case "anthropic_budget": return enabled ? { thinking: { type: "enabled", budget_tokens: anthropicBudget(effort) } } : { thinking: { type: "disabled" } };
    case "anthropic_effort": return { output_config: { effort: enabled ? anthropicEffort(effort) : "low" } };
    case "custom_only": return {};
  }
  return undefined;
}

function anthropicEffort(effort: string): string {
  if (effort === "minimal") return "low";
  if (effort === "ultra") return "max";
  return effort;
}

function anthropicBudget(effort: string): number {
  return ({ minimal: 1024, low: 2048, medium: 8192, high: 16384, xhigh: 24576, max: 32000, ultra: 32000 } as Record<string, number>)[effort] ?? 0;
}

function mergeObject(target: Record<string, unknown>, source: Record<string, unknown>): Record<string, unknown> {
  for (const [key, value] of Object.entries(source)) {
    const existing = target[key];
    if (isPlainObject(value) && isPlainObject(existing)) mergeObject(existing, value);
    else if (value === null) delete target[key];
    else target[key] = value;
  }
  return target;
}

export function isPlainObject(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

/**
 * 预览某一档会合并进请求体的思考字段。自动方式返回 undefined（由后端按模型名决定），
 * 预算式思考的上限按最大输出再收一次，这里给的是收之前的值。
 */
export function previewReasoningFields(provider: string, mode: string, effort: string, custom?: Record<string, unknown>): Record<string, unknown> | undefined {
  const builtin = builtinReasoningFields(provider, mode, effort);
  if (builtin === undefined && !custom) return undefined;
  return mergeObject(structuredClone(builtin ?? {}), custom ?? {});
}
