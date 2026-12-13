// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

import type { AppLogEntry, LLMConfig, ReplayMessage, SandboxAction } from "../api";

function object(value: unknown): Record<string, unknown> {
  return value && typeof value === "object" ? value as Record<string, unknown> : {};
}

export function textMessages(request: unknown): ReplayMessage[] {
  const messages = object(request).messages;
  if (!Array.isArray(messages)) return [];
  const draft: ReplayMessage[] = [];
  for (const entry of messages) {
    const { role, content, parts, tool_calls } = object(entry);
    let text = typeof content === "string" ? content : "";
    if (Array.isArray(parts)) {
      const extra = parts.filter(p => p?.type === "text" && p.text).map(p => p.text).join("\n");
      if (extra && extra !== text) text = [text, extra].filter(Boolean).join("\n");
    }
    if (Array.isArray(tool_calls) && tool_calls.length) text += "\n[历史工具调用] " + JSON.stringify(tool_calls);
    if (!text.trim()) continue;
    if (role === "tool") draft.push({ role: "user", content: "[历史工具结果] " + text });
    else if (role === "assistant" || role === "user" || role === "system") draft.push({ role, content: text });
  }
  return draft;
}

export function replayOptions(profiles: LLMConfig[]) {
  return profiles.flatMap(profile => {
    if (!profile.id || ["image", "embedding", "speech", "tts", "stt", "video"].includes(profile.group ?? "")) return [];
    const models = new Map(profile.models?.map(item => [item.id, item]));
    if (profile.model && !models.has(profile.model)) models.set(profile.model, { id: profile.model });
    return [...models.values()].filter(item => {
      const outputs = item.capabilities_override?.output_modalities ?? item.output_modalities;
      return item.id && !item.disabled && (!outputs?.length || outputs.includes("text"));
    }).map(item => ({
      profile_id: profile.id!, provider: profile.provider, model: item.id, label: (profile.name || profile.id) + " · " + item.id
    }));
  });
}

const stages: Record<string, string> = {
  reply_decided_ms: "决定回复", turn_started_ms: "开始处理", plugins_done_ms: "插件完成",
  tools_ready_ms: "工具就绪", agent_started_ms: "Agent 启动", reply_request_started_ms: "请求模型",
  reply_first_token_ms: "收到首字", agent_done_ms: "生成完成", audit_started_ms: "开始审核",
  audit_done_ms: "审核完成", first_sent_ms: "首条发出"
};

export function replyStages(raw: unknown) {
  return Object.entries(object(raw))
    .filter(([key, ms]) => Object.hasOwnProperty.call(stages, key) && typeof ms === "number" && ms >= 0)
    .map(([key, ms]) => ({ name: stages[key], ms: Number(ms) }))
    .sort((a, b) => a.ms - b.ms);
}

export function observationSteps(steps: AppLogEntry[]) {
  const rows = steps.map(step => {
    const meta = step.metadata ?? {};
    const request = object(meta.request);
    const response = object(meta.response);
    const usage = object(meta.usage ?? response.usage);
    const duration = Math.max(0, Number(meta.duration_ms) || 0);
    const end = Date.parse(step.created_at) || 0;
    const model = String(meta.model || response.model || request.model || "");
    const kind = meta.phase === "reply_timeline" ? "投递" : meta.phase === "model_request" ? "模型" : meta.tool ? "工具" : "事件";
    // 完成事件的 duration_ms 覆盖整个 Agent 生命周期，时间点仍是结束时刻。
    const start = kind === "模型" || kind === "工具" ? end - duration : end;
    const output = typeof meta.response === "string" ? meta.response : String(response.text ?? "");
    return {
      step, meta, request, model, kind, output, duration, end, start,
      title: (kind === "模型" ? model : String(meta.tool ?? "")) || step.message,
      tokens: Number(usage.total_tokens) || (Number(usage.input_tokens) || 0) + (Number(usage.output_tokens) || 0),
      replayable: kind === "模型" && textMessages(request).length > 0
    };
  }).sort((a, b) => a.start - b.start);
  const start = rows[0]?.start ?? 0;
  const span = rows.reduce((max, row) => Math.max(max, row.end - start), 1);
  return rows.map(row => ({ ...row, offset: 100 * (row.start - start) / span, width: 100 * (row.end - row.start) / span }));
}

export interface SandboxMessage {
  id: number;
  sender: string;
  bot?: boolean;
  inbound?: ReturnType<typeof inboundMessage>;
  text: string;
  reply?: string;
  reactions: string[];
}

export function inboundMessage(id: number, user: string, sender: string, text: string, privateChat: boolean) {
  return {
    time: Math.floor(Date.now() / 1000), self_id: 30001, post_type: "message",
    message_type: privateChat ? "private" : "group", sub_type: privateChat ? "friend" : "normal",
    ...(privateChat ? {} : { group_id: 90001 }),
    user_id: Number(user), sender: { user_id: Number(user), nickname: sender },
    message_id: id, raw_message: text, message: [{ type: "text", data: { text } }]
  };
}

export function appendActions(messages: SandboxMessage[], actions: SandboxAction[]) {
  for (const { action, params, result } of actions) {
    if (action === "set_msg_emoji_like") {
      const target = messages.find(m => m.id === Number(params.message_id));
      if (target && params.emoji_id && !target.reactions.includes(params.emoji_id)) target.reactions.push(params.emoji_id);
    } else if (params.message && result.data.message_id) {
      const reply = params.message.find(s => s.type === "reply")?.data.id;
      const text = params.message.map(({ type, data }) => {
        if (type === "reply") return "";
        if (type === "at") return "@" + data.qq;
        return type === "text" ? data.text : "[" + type + "]";
      }).join("");
      messages.push({ id: result.data.message_id, sender: "Diana", bot: true, text, reply, reactions: [] });
    }
  }
}

export function sandboxRoom() {
  return {
    messages: [] as SandboxMessage[], actions: [] as SandboxAction[],
    input: "", reply: "", warnings: [] as string[], alias: ""
  };
}

export function newSandbox() {
  return {
    room: "group" as "group" | "private" | "trace",
    user: "20001",
    group: sandboxRoom(),
    private: sandboxRoom(),
    trace: sandboxRoom(),
    tracePrivate: false
  };
}
