// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

import type { LLMUsageBreakdown } from "../api";
import { formatCompactNumber } from "./format.ts";

export type UsageDimension = "purpose" | "model" | "provider";

const purposeLabels: Record<string, string> = {
  reply: "聊天回复",
  reply_tone: "回复口吻整理",
  subagent: "后台子任务",
  subtask: "子任务",
  expert: "专家推理",
  proactive_reply_router: "主动回复判断",
  reply_intent_router: "回复意图判断",
  reply_rule_router: "回复规则判断",
  proactive_reply_quality: "回复质量审核",
  reply_send_audit: "发送前审核",
  research_detail_review: "联网细节复核",
  reply_fatigue_gate: "回复疲劳判断",
  reply_account_safety: "账号安全审核",
  outbound_image_safety: "图片发送前审核",
  bot_reply_loop_detection: "机器人循环检测",
  marked_bot_private: "机器人私聊触发判断",
  marked_bot_mention: "机器人群聊提及判断",
  reply_semantic_dedup: "回复语义去重",
  reply_compression: "回复压缩",
  memory_extract: "记忆抽取",
  memory_summary: "记忆归纳",
  memory_dream: "做梦记忆巩固",
  context_summary_compaction: "上下文摘要",
  media_parse: "媒体解析",
  image_description: "图片描述",
  image_describe: "图片描述",
  image_description_cache: "图片描述缓存",
  emoji_description: "表情包描述",
  emoji_description_cache: "表情包描述缓存",
  sticker_description: "表情包描述",
  sticker_select: "表情包看图选图",
  sticker_persona_fit: "表情包人设判断",
  sticker_search: "表情包搜索向量化",
  ocr: "文字识别（OCR）",
  image_ocr: "文字识别（OCR）",
  image_question: "看图问答",
  image_generate: "图片生成",
  image_edit: "图片编辑",
  semantic_index: "语义索引向量化",
  semantic_search: "语义搜索向量化",
  cross_group_semantic: "跨群语义检索向量化",
  semantic_reference: "语义指代解析",
  semantic_text_reference: "文本指代解析",
  inbound_media_reference: "媒体指代解析",
  forward_content_safety: "转发内容审核",
  rss_watch_judge: "RSS 更新判断",
  qq_join_review: "入群申请审批",
  call_invite: "来电识别",
  host_command_review: "宿主命令审核",
  direct_reply_topic: "回复话题判断",
  welcome_generator: "入群欢迎",
  proactive_message: "主动开口",
  scheduled_query: "周期查询",
  poke_reply: "戳一戳回复",
  qq_feedback_reply: "赞踩反馈回复",
  romance_greeting: "主动问候",
  reply_suppression_notice: "回复拦截提示",
  upstream_rejection_notice: "上游拒绝提示",
  account_safety_notice: "账号安全提示",
  error_notice: "错误提示",
  provider_test: "模型测试",
  persona_generate: "AI 生成人设",
  webui_replay: "控制台单步回放",
  webui_provider_test: "控制台提供商测试",
  webui_llm_test: "控制台模型测试",
  webui_image_test: "控制台生图测试",
  webui_persona_generate: "AI 生成人设",
  webui_rss_assist: "RSS AI 帮写",
  webui_persona_lint: "人设检查",
  model_switch_probe: "模型切换探测",
  llm_capability_probe: "模型能力探测",
  repository_watch_follow_up: "仓库订阅跟评",
  plugin_follow_up: "插件跟评",
  unlabeled: "未标注用途"
};

export function usagePurposeLabel(purpose: string): string {
  const key = purpose.trim() || "unlabeled";
  const label = purposeLabels[key];
  return typeof label === "string" ? label : key;
}

export function usageModelKey(entry: Pick<LLMUsageBreakdown, "provider" | "model">): string {
  return JSON.stringify([entry.provider.trim(), entry.model.trim() || "unknown"]);
}

const providerLabels: Record<string, string> = {
  openai_responses: "OpenAI Responses",
  openai_chat: "OpenAI Completions",
  openai_compatible: "OpenAI 兼容",
  anthropic: "Anthropic",
  gemini: "Google Gemini"
};

export function usageProviderLabel(provider: string): string {
  const key = provider.trim();
  if (!key) return "未知提供商";
  const label = providerLabels[key];
  return typeof label === "string" ? label : key;
}

export interface UsageGroup {
  key: string;
  label: string;
  detail: string;
  raw_model?: string;
  raw_purpose?: string;
  recorded_calls: number;
  input_tokens: number;
  output_tokens: number;
  cached_input_tokens: number;
  total_tokens: number;
  missing_usage_calls: number;
  /** 失败的模型请求数，不算在 recorded_calls 里。 */
  failed_calls: number;
  recovered_calls: number;
  duration_ms: number;
  output_tokens_per_second: number;
  avg_ttft_ms: number;
  ttft_calls: number;
}

// 筛选的是另一维度：按用途查看时可选模型，按模型或提供商查看时可选用途。
// 提供商也在模型键里，同名模型不会把不同提供商的调用混到一行。
export function groupLLMUsage(entries: readonly LLMUsageBreakdown[], dimension: UsageDimension, filter = ""): UsageGroup[] {
  const groups = new Map<string, UsageGroup>();
  const ttftSums = new Map<string, number>();
  for (const entry of entries) {
    const purpose = entry.purpose.trim() || "unlabeled";
    const provider = entry.provider.trim();
    const model = entry.model.trim() || "unknown";
    const modelKey = usageModelKey(entry);
    if (filter && filter !== (dimension === "purpose" ? modelKey : purpose)) continue;
    const key = dimension === "purpose" ? purpose : dimension === "provider" ? (provider || "unknown") : modelKey;
    let group = groups.get(key);
    if (!group) {
      group = {
        key,
        label:
          dimension === "purpose"
            ? usagePurposeLabel(purpose)
            : dimension === "provider"
              ? usageProviderLabel(provider)
              : model === "unknown"
                ? "未知模型"
                : model,
        detail: dimension === "model" ? provider : dimension === "provider" ? provider : "",
        raw_model: dimension === "model" ? model : undefined,
        raw_purpose: dimension === "purpose" ? purpose : undefined,
        recorded_calls: 0,
        input_tokens: 0,
        output_tokens: 0,
        cached_input_tokens: 0,
        total_tokens: 0,
        missing_usage_calls: 0,
        failed_calls: 0,
        recovered_calls: 0,
        duration_ms: 0,
        output_tokens_per_second: 0,
        avg_ttft_ms: 0,
        ttft_calls: 0
      };
      groups.set(key, group);
    }
    group.recorded_calls += entry.recorded_calls;
    group.input_tokens += entry.input_tokens;
    group.output_tokens += entry.output_tokens;
    group.cached_input_tokens += entry.cached_input_tokens;
    group.total_tokens += entry.total_tokens;
    group.missing_usage_calls += entry.missing_usage_calls ?? 0;
    group.failed_calls += entry.failed_calls ?? 0;
    group.recovered_calls += entry.recovered_calls ?? 0;
    group.duration_ms += entry.duration_ms ?? 0;
    const ttftCalls = entry.ttft_calls ?? 0;
    if (ttftCalls > 0 && (entry.avg_ttft_ms ?? 0) > 0) {
      group.ttft_calls += ttftCalls;
      ttftSums.set(key, (ttftSums.get(key) ?? 0) + (entry.avg_ttft_ms ?? 0) * ttftCalls);
    }
    group.output_tokens_per_second =
      group.output_tokens > 0 && group.duration_ms > 0
        ? Math.round(((group.output_tokens * 1000) / group.duration_ms) * 10) / 10
        : 0;
    const sumTTFT = ttftSums.get(key) ?? 0;
    group.avg_ttft_ms = group.ttft_calls > 0 ? Math.round((sumTTFT / group.ttft_calls) * 10) / 10 : 0;
  }
  return [...groups.values()].sort((a, b) => b.total_tokens - a.total_tokens || b.recorded_calls - a.recorded_calls || b.failed_calls - a.failed_calls || a.key.localeCompare(b.key));
}

export function usageShare(tokens: number, total: number): string {
  if (total <= 0) return "—";
  if (tokens > 0 && tokens / total < 0.001) return "<0.1%";
  return `${((tokens / total) * 100).toFixed(1)}%`;
}

/** 缓存利用率 = 命中缓存的输入 Token / 全部输入 Token。缓存命中已包含在输入中。 */
export function cacheUtilization(cachedInputTokens: number, inputTokens: number): string {
  if (inputTokens <= 0) return "—";
  const ratio = cachedInputTokens / inputTokens;
  if (ratio > 0 && ratio < 0.001) return "<0.1%";
  return `${(ratio * 100).toFixed(1)}%`;
}

// 发送前审核和回复触发判断不算进总览的缓存命中率：它们每次只带一小段当前消息和
// 规则，请求短、前缀几乎不复用，调用次数却和主回复一个量级，混在一起会把真正要
// 看的主回复、记忆这些长请求的命中率拉低一截。各自的命中率仍在「按使用方式」明细里。
const replyJudgePurposes = [
  "proactive_reply_router",
  "reply_intent_router",
  "reply_rule_router",
  "reply_fatigue_gate",
  "marked_bot_private",
  "marked_bot_mention"
];
const sendAuditPurposes = ["reply_send_audit", "reply_account_safety", "proactive_reply_quality", "outbound_image_safety", "research_detail_review"];

export const cacheExcludedPurposes: ReadonlySet<string> = new Set([...replyJudgePurposes, ...sendAuditPurposes]);

/** 记录页把一条消息的调用归成这几类分别看命中率，顺序即显示顺序。 */
export type CachePurposeGroup = "reply" | "judge" | "audit" | "other";

export const cachePurposeGroupLabels: Record<CachePurposeGroup, string> = {
  reply: "主回复",
  judge: "回复判断",
  audit: "发送前审核",
  other: "其他"
};

export function cachePurposeGroup(purpose: string): CachePurposeGroup {
  const key = purpose.trim();
  if (key === "reply") return "reply";
  if (replyJudgePurposes.includes(key)) return "judge";
  if (sendAuditPurposes.includes(key)) return "audit";
  return "other";
}

export interface CachePurposeGroupUsage {
  group: CachePurposeGroup;
  label: string;
  calls: number;
  input_tokens: number;
  cached_input_tokens: number;
}

/** 按主回复、回复判断、发送前审核、其他四类汇总，只返回有输入的类。 */
export function groupCacheByPurpose(entries: readonly { purpose: string; calls: number; input_tokens: number; cached_input_tokens: number }[]): CachePurposeGroupUsage[] {
  const order: CachePurposeGroup[] = ["reply", "judge", "audit", "other"];
  const groups = new Map<CachePurposeGroup, CachePurposeGroupUsage>();
  for (const entry of entries) {
    const group = cachePurposeGroup(entry.purpose);
    const usage = groups.get(group) ?? { group, label: cachePurposeGroupLabels[group], calls: 0, input_tokens: 0, cached_input_tokens: 0 };
    usage.calls += entry.calls;
    usage.input_tokens += entry.input_tokens;
    usage.cached_input_tokens += entry.cached_input_tokens;
    groups.set(group, usage);
  }
  return order.map((group) => groups.get(group)).filter((usage): usage is CachePurposeGroupUsage => !!usage && usage.input_tokens > 0);
}

export interface PurposeTokenUsage {
  label: string;
  calls: number;
  total_tokens: number;
}

/** 一条消息的 token 按用途列出来，多的在前。没回复的消息也可能有后台识图之类的调用，
 * 不写明用途，看着像是判断回不回花的。同名的用途（图片描述有两个用途名）合成一项。 */
export function eventPurposeTokens(entries: readonly { purpose: string; calls: number; total_tokens?: number }[]): PurposeTokenUsage[] {
  const groups = new Map<string, PurposeTokenUsage>();
  for (const entry of entries) {
    const label = usagePurposeLabel(entry.purpose);
    const usage = groups.get(label) ?? { label, calls: 0, total_tokens: 0 };
    usage.calls += entry.calls;
    usage.total_tokens += entry.total_tokens ?? 0;
    groups.set(label, usage);
  }
  return [...groups.values()].sort((a, b) => b.total_tokens - a.total_tokens || b.calls - a.calls);
}

export interface CacheSplit {
  cached_input_tokens: number;
  input_tokens: number;
  excluded_cached_input_tokens: number;
  excluded_input_tokens: number;
}

/** 把缓存命中拆成「计入总览」和「审核与触发判断」两份。 */
export function splitCacheUsage(entries: readonly LLMUsageBreakdown[]): CacheSplit {
  const split: CacheSplit = { cached_input_tokens: 0, input_tokens: 0, excluded_cached_input_tokens: 0, excluded_input_tokens: 0 };
  for (const entry of entries) {
    if (cacheExcludedPurposes.has(entry.purpose.trim())) {
      split.excluded_cached_input_tokens += entry.cached_input_tokens;
      split.excluded_input_tokens += entry.input_tokens;
    } else {
      split.cached_input_tokens += entry.cached_input_tokens;
      split.input_tokens += entry.input_tokens;
    }
  }
  return split;
}

export function cacheUsageDisplay(cachedInputTokens: number, inputTokens: number, locale?: string): string {
  return `${formatCompactNumber(cachedInputTokens, locale)} Token（${cacheUtilization(cachedInputTokens, inputTokens)}）`;
}
