// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

import { onScopeDispose, reactive, watch } from "vue";

// Go time.Duration stores nanoseconds in an int64; the API uses whole milliseconds.
export const maximumModelRequestTimeoutMS = 9_223_372_036_854;
export const maximumModelRequestTimeoutSeconds = maximumModelRequestTimeoutMS / 1000;

export function modelRequestTimeoutSeconds(milliseconds?: number): number {
  return (milliseconds ?? 0) / 1000;
}

export function modelRequestTimeoutMilliseconds(seconds: number | string): number {
  const value = typeof seconds === "string" && seconds.trim() === "" ? 0 : Number(seconds);
  const milliseconds = Math.round(value * 1000);
  if (!Number.isFinite(value) || value < 0 || value > maximumModelRequestTimeoutSeconds ||
      !Number.isSafeInteger(milliseconds) || Math.abs(value * 1000 - milliseconds) > Number.EPSILON * Math.max(1, Math.abs(value * 1000)) * 2 ||
      milliseconds > maximumModelRequestTimeoutMS) {
    throw new Error(`单次模型请求超时请输入 0 到 ${maximumModelRequestTimeoutSeconds} 秒，最多三位小数`);
  }
  return milliseconds;
}

// 与 BotConfig.WithDefaults 一致。只用于机器人表单，群设置留空仍表示继承。
export function botContextLimits(config: { max_context_tokens?: number | string; recent_message_limit?: number | string }) {
  const tokens = Math.round(Number(config.max_context_tokens));
  const messages = Math.round(Number(config.recent_message_limit));
  return {
    max_context_tokens: Number.isSafeInteger(tokens) && tokens > 0 ? tokens : 256_000,
    recent_message_limit: messages > 0 ? Math.min(200, Math.max(5, messages)) : 80
  };
}

// 仅用于机器人级别、非正值按内置默认处理的整数项。0 表示关闭或不限的字段不能放进来。
export const botNumberDefaults = {
  max_reply_chars: 3500,
  send_chunk_interval_ms: 1200,
  typing_delay_per_char_ms: 100,
  reply_merge_confidence_percent: 75,
  welcome_llm_cooldown_seconds: 300,
  recall_reply_auto_delete_delay_seconds: 60,
  agent_box_disk_limit_mb: 5120,
  agent_command_timeout_ms: 10000,
  history_backfill_message_limit: 1,
  max_bot_concurrency: 8
};

type BotNumberKey = keyof typeof botNumberDefaults;
export function botNumberSettings(config: Partial<Record<BotNumberKey, number | string>>) {
  const values = { ...botNumberDefaults };
  for (const key of Object.keys(values) as BotNumberKey[]) {
    const value = Number(config[key] ?? 0);
    if (!Number.isSafeInteger(value)) throw new Error("请输入整数，或清空输入框恢复默认值");
    if (value > 0) values[key] = value;
  }
  return values;
}

export type ConfigurationKind = "bot" | "llm" | "search";
const revisions = reactive<Record<ConfigurationKind, number>>({ bot: 0, llm: 0, search: 0 });

export function configurationKindForMutation(path: string): ConfigurationKind | undefined {
  if (path === "/api/assistant/search-providers/test") return undefined;
  if (path === "/api/assistant/search-assignment" || path === "/api/assistant/search-providers" || path.startsWith("/api/assistant/search-providers/")) return "search";
  if (path === "/api/assistant/agent-browser" || path === "/api/assistant/config" || path.startsWith("/api/assistant/config/") || path === "/api/llm/voice-engines/apply-slot") return "bot";
  if (path === "/api/assistant/admin-chat/chatgpt/enable" || path === "/api/assistant/admin-chat/chatgpt/disable") return "llm";
  if (path === "/api/llm/config" || path.startsWith("/api/llm/config/")) return "llm";
  return undefined;
}

export function notifyConfigurationChanged(kind: ConfigurationKind): void {
  revisions[kind]++;
}

// Kept-alive views retain this subscription, so their reference lists are fresh
// when revisited. Callers refresh server data, not an open editor's draft.
// Serializing refreshes avoids overlapping responses overwriting newer state.
export function useConfigurationRefresh(kinds: ConfigurationKind[], refresh: () => Promise<unknown>): void {
  let running = false;
  let queued = false;
  let disposed = false;
  onScopeDispose(() => { disposed = true; });
  watch(() => kinds.map(kind => revisions[kind]), async () => {
    queued = true;
    if (running) return;
    running = true;
    try {
      while (queued && !disposed) {
        queued = false;
        try {
          await refresh();
        } catch (error) {
          console.warn("Configuration refresh failed", error);
        }
      }
    } finally {
      running = false;
    }
  }, { flush: "post" });
}
