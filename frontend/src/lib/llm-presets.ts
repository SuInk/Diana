// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

import type { Provider } from "../api";

/**
 * 接入类型，对应后端的 provider。
 *
 * 分两级选择是因为这两件事本来就是正交的：先定用哪套协议跟模型说话，再定具体
 * 找谁要服务。以前只有一层平铺列表，provider 只能作为预设的隐藏副作用写进去，
 * 结果原生 Gemini 和 Anthropic 在界面上根本选不到。
 */
export interface LLMProviderKind {
  id: Provider;
  label: string;
  hint: string;
  /** OpenAI 协议家族（Responses / Chat）支持自定义请求头、User-Agent 与 /v1 类自定义地址。 */
  supportsOpenAIOptions: boolean;
  /** 保留向后兼容字段：拆分后不再展示二级接口模式下拉框。 */
  supportsAPIStyle: boolean;
}

export function isOpenAIProvider(provider: Provider | string | undefined): boolean {
  return provider === "openai_responses" || provider === "openai_chat" || provider === "openai_compatible";
}

/** 将历史保存的 openai_compatible 按 api_style 映射到明确的 openai_responses / openai_chat。 */
export function normalizeOpenAIProvider(provider: Provider, apiStyle?: "responses" | "chat_completions" | ""): Provider {
  if (provider !== "openai_compatible") return provider;
  return apiStyle === "chat_completions" ? "openai_chat" : "openai_responses";
}

export function apiStyleForProvider(provider: Provider): "responses" | "chat_completions" | undefined {
  if (provider === "openai_chat") return "chat_completions";
  if (provider === "openai_responses") return "responses";
  return undefined;
}

export const llmProviderKinds: LLMProviderKind[] = [
  {
    id: "openai_responses",
    label: "OpenAI Responses",
    hint: "使用 /v1/responses 协议，适合 OpenAI 官方、DeepSeek、OpenCode Zen 等支持 Responses API 的接口",
    supportsOpenAIOptions: true,
    supportsAPIStyle: false
  },
  {
    id: "openai_chat",
    label: "OpenAI Completions",
    hint: "使用 /v1/chat/completions 协议，兼容性最广，绝大多数代理、中转站和国产模型都支持",
    supportsOpenAIOptions: true,
    supportsAPIStyle: false
  },
  {
    id: "gemini",
    label: "Google Gemini 原生",
    hint: "直连 Gemini API，不经过 OpenAI 兼容层",
    supportsOpenAIOptions: false,
    supportsAPIStyle: false
  },
  {
    id: "anthropic",
    label: "Anthropic 原生",
    hint: "直连 Claude Messages API，不经过 OpenAI 兼容层",
    supportsOpenAIOptions: false,
    supportsAPIStyle: false
  },
  {
    id: "openai_decisions",
    label: "OpenAI Decisions 判断模型",
    hint: "只回答是非、单选和打分，可理解图片；仅用于判断类用途",
    supportsOpenAIOptions: false,
    supportsAPIStyle: false
  },
  {
    id: "gemini_decisions",
    label: "Gemini Decisions 判断模型",
    hint: "只回答是非、单选和打分，支持图片与音频；仅用于判断类用途",
    supportsOpenAIOptions: false,
    supportsAPIStyle: false
  },
  {
    id: "typesafe",
    label: "TypeSafe 判断模型（Jev）",
    hint: "只回答是非、单选和打分，不生成文本；只能绑给意图识别里的判断类用途",
    supportsOpenAIOptions: false,
    supportsAPIStyle: false
  }
];

export interface LLMServicePreset {
  id: string;
  label: string;
  provider: Provider;
  /** 原生协议留空：后端只允许 openai_compatible 带这个字段。 */
  apiStyle: "responses" | "chat_completions" | "";
  baseURL: string;
  model: string;
  hint: string;
}

export const llmServicePresets: LLMServicePreset[] = [
  // —— OpenAI Responses (/v1/responses) ——
  // 排第一：新建渠道和首次向导默认落在 DeepSeek 上。
  {
    id: "deepseek",
    label: "DeepSeek 官方",
    provider: "openai_responses",
    apiStyle: "responses",
    baseURL: "https://api.deepseek.com",
    model: "",
    hint: "DeepSeek Responses API，不支持时可切换为 OpenAI Completions 接入类型"
  },
  {
    id: "openai",
    label: "OpenAI 官方",
    provider: "openai_responses",
    apiStyle: "responses",
    baseURL: "https://api.openai.com/v1",
    model: "",
    hint: "OpenAI Responses API"
  },
  {
    id: "opencode-zen",
    label: "OpenCode Zen",
    provider: "openai_responses",
    apiStyle: "responses",
    baseURL: "https://opencode.ai/zen/v1",
    model: "",
    hint: "OpenCode 精选模型，按量计费"
  },
  {
    id: "openai-responses-custom",
    label: "自定义 Responses 接口",
    provider: "openai_responses",
    apiStyle: "responses",
    baseURL: "",
    model: "",
    hint: "支持 /v1/responses 的代理、中转或自建服务"
  },

  // —— OpenAI Completions (/v1/chat/completions) ——
  {
    id: "deepseek-chat",
    label: "DeepSeek 官方",
    provider: "openai_chat",
    apiStyle: "chat_completions",
    baseURL: "https://api.deepseek.com",
    model: "",
    hint: "DeepSeek Chat Completions API"
  },
  {
    id: "openai-chat",
    label: "OpenAI 官方",
    provider: "openai_chat",
    apiStyle: "chat_completions",
    baseURL: "https://api.openai.com/v1",
    model: "",
    hint: "OpenAI Chat Completions API"
  },
  {
    id: "gemini",
    label: "Google Gemini（Chat 兼容）",
    provider: "openai_chat",
    apiStyle: "chat_completions",
    baseURL: "https://generativelanguage.googleapis.com/v1beta/openai/",
    model: "",
    hint: "Gemini 的 OpenAI Completions 兼容层，中转站通常也走这个"
  },
  {
    id: "opencode-go",
    label: "OpenCode Go",
    provider: "openai_chat",
    apiStyle: "chat_completions",
    baseURL: "https://opencode.ai/zen/go/v1",
    model: "",
    hint: "OpenCode 开源模型订阅"
  },
  {
    id: "openai-chat-custom",
    label: "自定义 Chat 兼容接口",
    provider: "openai_chat",
    apiStyle: "chat_completions",
    baseURL: "",
    model: "",
    hint: "支持 /v1/chat/completions 的代理、中转或自建服务"
  },

  // —— Google Gemini 原生 ——
  // 原生这边 base_url 留空即走官方地址；填了是为了代理或自建网关，所以同样
  // 提供一个自定义项，而不是把地址栏藏起来。
  {
    id: "gemini-native",
    label: "Google 官方",
    provider: "gemini",
    apiStyle: "",
    baseURL: "",
    model: "",
    hint: "直连 generativelanguage.googleapis.com"
  },
  {
    id: "gemini-native-custom",
    label: "自定义地址",
    provider: "gemini",
    apiStyle: "",
    baseURL: "",
    model: "",
    hint: "走代理或自建网关时填写"
  },

  // —— Anthropic 原生 ——
  {
    id: "anthropic-native",
    label: "Anthropic 官方",
    provider: "anthropic",
    apiStyle: "",
    baseURL: "",
    model: "",
    hint: "直连 api.anthropic.com"
  },
  {
    id: "anthropic-native-custom",
    label: "自定义地址",
    provider: "anthropic",
    apiStyle: "",
    baseURL: "",
    model: "",
    hint: "走代理或自建网关时填写"
  },

  // —— OpenAI Decisions 判断模型 ——
  {
    id: "openai-decisions",
    label: "OpenAI 官方",
    provider: "openai_decisions",
    apiStyle: "",
    baseURL: "https://api.openai.com/v1",
    model: "gpt-6-luna",
    hint: "使用 OpenAI API Key 调用 Decisions API，仅用于判断类用途"
  },
  {
    id: "openai-decisions-custom",
    label: "自定义地址",
    provider: "openai_decisions",
    apiStyle: "",
    baseURL: "",
    model: "gpt-6-luna",
    hint: "需支持 /v1/decisions 协议"
  },

  // —— Gemini Decisions 判断模型 ——
  {
    id: "gemini-decisions",
    label: "Google 官方",
    provider: "gemini_decisions",
    apiStyle: "",
    baseURL: "https://generativelanguage.googleapis.com",
    model: "gemini-decision-1",
    hint: "使用 Gemini API Key 调用 /v1beta/decisions，仅用于判断类用途"
  },
  {
    id: "gemini-decisions-custom",
    label: "自定义地址",
    provider: "gemini_decisions",
    apiStyle: "",
    baseURL: "",
    model: "gemini-decision-1",
    hint: "需支持 Gemini /v1beta/decisions 协议"
  },

  // —— TypeSafe 判断模型 ——
  {
    id: "typesafe-systemone",
    label: "TypeSafe 官方",
    provider: "typesafe",
    apiStyle: "",
    baseURL: "https://api.typesafe.ai",
    model: "jev-latest",
    hint: "直连 api.typesafe.ai 的 System One 接口"
  },
  {
    id: "typesafe-systemone-custom",
    label: "自定义地址",
    provider: "typesafe",
    apiStyle: "",
    baseURL: "",
    model: "jev-latest",
    hint: "走代理或自建网关时填写"
  }
];

/** 某个接入类型下可选的具体服务商。 */
export function presetsForProvider(provider: Provider, apiStyle?: "responses" | "chat_completions" | ""): LLMServicePreset[] {
  const normalized = normalizeOpenAIProvider(provider, apiStyle);
  return llmServicePresets.filter((preset) => preset.provider === normalized);
}

/**
 * 按已保存的配置反查该选中哪一项。
 *
 * 只按地址匹配会认错：原生 Gemini 和原生 Anthropic 的默认地址都是空串，光看
 * 地址分不出是哪一个，所以必须连 provider 一起比。
 */
export function detectLLMService(baseURL?: string, provider?: Provider, apiStyle?: "responses" | "chat_completions" | ""): string {
  const normalized = (baseURL ?? "").replace(/\/+$/, "");
  const candidates = provider ? presetsForProvider(provider, apiStyle) : llmServicePresets;
  const matched = candidates.find((preset) => preset.baseURL.replace(/\/+$/, "") === normalized && preset.baseURL !== "");
  if (matched) return matched.id;
  // 地址对不上任何预设时落到该类型的自定义项。
  const fallback = candidates.find((preset) => preset.id.endsWith("custom"));
  return fallback?.id ?? "openai-responses-custom";
}

/** 类型切换后要落到的默认服务商。 */
export function defaultPresetForProvider(provider: Provider, apiStyle?: "responses" | "chat_completions" | ""): LLMServicePreset | undefined {
  return presetsForProvider(provider, apiStyle)[0];
}

/** 一次 Provider 请求失败时，该标红哪个输入框。空串表示怪不到具体某一个。 */
export type LLMErrorField = "api_key" | "base_url" | "context_window_tokens" | "user_agent" | "";

/**
 * 从报错文本里判断是哪个字段填错了。
 *
 * 报错本身要照原样给用户看（后端会带上请求地址、状态码和响应片段，那是排查的
 * 全部线索），这里只多做一件事：把光标该回到哪一格标出来。「llm: missing api key」
 * 这种报错读起来清楚，但用户仍然得自己在一屏表单里找是哪一格空着。
 *
 * 认不出来就返回空串，不猜——标错了格子比不标更误导。
 */
export function llmErrorField(message: string): LLMErrorField {
  const text = (message ?? "").toLowerCase();
  if (!text) return "";
  // 鉴权类：401/403 和各家「key 不对」的说法。
  if (
    text.includes("missing api key") ||
    text.includes("invalid_api_key") ||
    text.includes("incorrect api key") ||
    text.includes("invalid api key") ||
    text.includes("unauthorized") ||
    text.includes("状态：401") ||
    text.includes("状态：403")
  ) {
    return "api_key";
  }
  // 地址类：地址本身不合法，或者压根没连上、连上了但那个路径不存在。
  if (
    text.includes("invalid base url") ||
    text.includes("no such host") ||
    text.includes("connection refused") ||
    text.includes("dial tcp") ||
    text.includes("状态：404") ||
    text.includes("响应无法解析")
  ) {
    return "base_url";
  }
  return "";
}
