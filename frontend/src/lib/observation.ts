// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

import type { AppLogEntry, AssistantEventMemory, LLMConfig, ReplayMessage, ReplayRequest, SimulationAction } from "../api";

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

export function memoryPeek(memories: AssistantEventMemory[]): string {
  const titles = memories
    .map((memory) => (memory.topic || memory.entity || "").trim())
    .filter((title) => title !== "");
  if (titles.length === 0) return "";
  const shown = titles.slice(0, 3).join("、");
  return titles.length > 3 ? `${shown} 等` : shown;
}

function traceToolCallKey(step: AppLogEntry): string {
  const metadata = step.metadata ?? {};
  return [metadata.trace_id ?? "", metadata.subtask_id ?? "", metadata.model_turn ?? "", metadata.tool_call ?? "", metadata.tool ?? ""].join("|");
}

function toolNamesOf(value: unknown): string[] {
  if (!Array.isArray(value)) return [];
  return value
    .map((item) => (typeof item === "string" ? item : String((item as Record<string, unknown> | null)?.name ?? "")))
    .filter((name) => name !== "");
}

export function observationDuration(ms: number) {
  return ms < 1000 ? ms + " ms" : (ms / 1000).toFixed(2) + " s";
}

export function traceSummary(step: AppLogEntry, includeNames = false): string {
  const metadata = step.metadata ?? {};
  if (step.action === "cross_group_context") {
    const parts = [String(metadata.search_range ?? "历史检索")];
    if (metadata.skip_reason) parts.push(String(metadata.skip_reason));
    parts.push(`文字候选 ${Number(metadata.keyword_candidates ?? 0)}`, `语义候选 ${Number(metadata.semantic_candidates ?? 0)}`, `补入历史 ${Number(metadata.selected ?? 0)}`);
    if (metadata.keyword_status) parts.push(`文字：${String(metadata.keyword_status)}`);
    if (metadata.semantic_status) parts.push(`语义：${String(metadata.semantic_status)}`);
    const dropped = metadata.dropped as Record<string, unknown> | undefined;
    const labels: Record<string, string> = { same_group: "同群或身份不完整", outbound: "机器人发言", platform: "平台不符", topic: "相关性不足", text: "无可用文本", membership: "成员校验未通过", limit: "条数限制", time: "时间无效" };
    if (dropped) for (const [key, label] of Object.entries(labels)) {
      if (Number(dropped[key]) > 0) parts.push(`${label} ${Number(dropped[key])}`);
    }
    return parts.join(" · ");
  }
  if (metadata.phase === "image_task_failed") {
    // 原因和建议原文在下面「发进聊天的提示」里，这里只放分类、出处和是否发出。
    const parts = [`分类：${String(metadata.category ?? "unknown")}`];
    if (metadata.provider_label) parts.push(String(metadata.provider_label));
    parts.push(metadata.notice_sent ? "已在聊天里说明" : "未发进聊天");
    return parts.join(" · ");
  }
  const parts: string[] = [];
  if (metadata.purpose) parts.push(`用途：${String(metadata.purpose)}`);
  if (metadata.provider) parts.push(`提供商：${String(metadata.provider)}`);
  if (metadata.model && (includeNames || metadata.phase !== "model_request")) parts.push(`模型：${String(metadata.model)}`);
  if (includeNames && metadata.tool) parts.push(`工具：${String(metadata.tool)}`);
  const searchAPIs = traceSearchProviders(step)
    .filter((item) => item.attempts > 0)
    .map((item) => item.name);
  if (searchAPIs.length) parts.push(`搜索 API：${searchAPIs.join("、")}`);
  if (metadata.finish_reason) parts.push(`结束原因：${String(metadata.finish_reason)}`);
  return parts.join(" · ");
}

interface TraceSearchProvider {
  name: string;
  type: string;
  status: string;
  outcome: string;
  reason: string;
  attempts: number;
}

// 联网搜索的工具元数据里记着每个搜索 API 的状态和逐次尝试，见 web_search_observability.go。
function traceSearchProviders(step: AppLogEntry): TraceSearchProvider[] {
  const toolMetadata = step.metadata?.tool_metadata as Record<string, unknown> | undefined;
  const providers = toolMetadata?.providers;
  if (!Array.isArray(providers)) return [];
  return providers.map((raw) => {
    const item = (raw ?? {}) as Record<string, unknown>;
    return {
      name: String(item.provider ?? "未知"),
      type: String(item.type ?? ""),
      status: String(item.status ?? ""),
      outcome: String(item.outcome ?? ""),
      reason: String(item.reason ?? ""),
      attempts: Number(item.attempts ?? 0)
    };
  });
}

const searchStatusLabels: Record<string, string> = {
  attempted: "已调用",
  skipped: "跳过",
  not_executed: "未调用",
  ok: "成功",
  success: "成功",
  no_results: "无结果",
  insufficient_evidence: "证据不足",
  provider_error: "接口出错",
  timeout: "超时",
  budget_exhausted: "预算用完"
};

function searchStatusLabel(value: string): string {
  return searchStatusLabels[value] ?? value;
}

export function traceSearchAPIs(step: AppLogEntry): string {
  const providers = traceSearchProviders(step);
  if (!providers.length) return "";
  const toolMetadata = (step.metadata?.tool_metadata ?? {}) as Record<string, unknown>;
  const attempts = Array.isArray(toolMetadata.attempts) ? (toolMetadata.attempts as Record<string, unknown>[]) : [];
  const lines = providers.map((provider) => {
    const parts = [`${provider.name}${provider.type ? `（${provider.type}）` : ""}`, searchStatusLabel(provider.outcome || provider.status)];
    if (provider.attempts > 0) parts.push(`调用 ${provider.attempts} 次`);
    const own = attempts.filter((item) => String(item.provider ?? "") === provider.name);
    const results = own.reduce((sum, item) => sum + Number(item.result_count ?? 0), 0);
    if (own.length) parts.push(`结果 ${results} 条`);
    const durations = own.map((item) => Number(item.duration_ms ?? 0)).filter((value) => value > 0);
    if (durations.length) parts.push(`最长 ${observationDuration(Math.max(...durations))}`);
    const errors = [...new Set(own.map((item) => String(item.error_code ?? "")).filter(Boolean))];
    if (errors.length) parts.push(`错误：${errors.map(searchStatusLabel).join("、")}`);
    if (provider.reason) parts.push(provider.reason);
    return parts.filter(Boolean).join(" · ");
  });
  const summary = [toolMetadata.status, toolMetadata.stop_reason].filter(Boolean).map((value) => searchStatusLabel(String(value)));
  if (summary.length) lines.push(`整体：${summary.join(" · ")}`);
  return lines.join("\n");
}

// 后端多个阶段共用「Agent 调用链更新」这条日志文案，按 phase 区分。
const phaseNames: Record<string, string> = {
  agent_started: "Agent 启动", agent_model_completed: "模型调用完成", agent_protocol_repair: "Agent 协议修正",
  agent_tool_started: "工具调用", agent_tool_completed: "工具调用", agent_completed: "Agent 完成",
  agent_failed: "Agent 失败", image_task_failed: "图片任务失败", reply_timeline: "回复时间线"
};

// 同一次工具调用只展示完成记录，仍在执行的调用保留开始记录。
function traceSteps(steps: AppLogEntry[], taskID?: string) {
  const scoped = taskID ? steps.filter(step => step.metadata?.subtask_id === taskID) : steps;
  const completed = new Set(scoped.filter(step => step.metadata?.phase === "agent_tool_completed").map(traceToolCallKey));
  return scoped.filter(step => step.metadata?.phase !== "agent_tool_started" || !completed.has(traceToolCallKey(step)));
}

// 原地展开保留日志顺序。启动时的工具清单随同一任务的下一步展示，观测时间线仍单列启动步骤。
export function debugSteps(steps: AppLogEntry[], taskID?: string) {
  const pending = new Map<string, number>();
  const rows = traceSteps(steps, taskID).map(step => {
    const meta = step.metadata ?? {};
    const phase = String(meta.phase ?? "");
    const title = phase === "model_request" ? "模型请求" : phase === "agent_tool_started" ? "工具调用（未完成）"
      : Object.prototype.hasOwnProperty.call(phaseNames, phase) ? phaseNames[phase] : step.message;
    return { step, title, tools: toolNamesOf(meta.available_tools), summary: traceSummary(step, true), search: traceSearchAPIs(step) };
  });
  const merged = new Set<number>();
  rows.forEach((row, index) => {
    const meta = row.step.metadata ?? {};
    const key = JSON.stringify([meta.subtask_id, meta.trace_id]);
    if (meta.phase === "agent_started") {
      pending.set(key, index);
      return;
    }
    const start = pending.get(key);
    if (start === undefined) return;
    pending.delete(key);
    row.tools = [...new Set([...rows[start].tools, ...row.tools])];
    merged.add(start);
  });
  return rows.filter((_, index) => !merged.has(index));
}

export function observationSteps(steps: AppLogEntry[], taskID?: string) {
  const rows = traceSteps(steps, taskID).map(step => {
    const meta = step.metadata ?? {};
    const request = object(meta.request);
    const response = object(meta.response);
    const usage = object(meta.usage ?? response.usage);
    const duration = Math.max(0, Number(meta.duration_ms) || 0);
    const end = Date.parse(step.created_at) || 0;
    const model = String(meta.model || response.model || request.model || "");
    const phase = String(meta.phase ?? "");
    const tool = phase === "agent_tool_started" || phase === "agent_tool_completed" || !!meta.tool;
    const kind = phase === "reply_timeline" ? "投递" : phase === "model_request" ? "模型" : tool ? "工具" : "事件";
    const label = Object.prototype.hasOwnProperty.call(phaseNames, phase) ? phaseNames[phase] : step.message;
    // 完成事件的 duration_ms 覆盖整个 Agent 生命周期，时间点仍是结束时刻。
    const callMs = kind === "模型" || meta.phase === "agent_tool_completed" ? duration : 0;
    const start = end - callMs;
    const output = typeof meta.response === "string" ? meta.response : String(response.text ?? "");
    return {
      step, meta, request, model, kind, output, duration, callMs, start,
      tools: toolNamesOf(meta.available_tools), failed: step.level === "error" || !!meta.error || phase.endsWith("_failed"),
      title: (kind === "模型" ? model : String(meta.tool ?? "")) || label,
      tokens: Number(usage.total_tokens) || (Number(usage.input_tokens) || 0) + (Number(usage.output_tokens) || 0),
      replayable: kind === "模型" && textMessages(request).length > 0
    };
  }).sort((a, b) => a.start - b.start);
  const longest = rows.reduce((max, row) => Math.max(max, row.callMs), 0);
  return rows.map(row => ({ ...row, width: longest ? 100 * row.callMs / longest : 0 }));
}

export interface SimulationMessage {
  id: number;
  sender: string;
  bot?: boolean;
  inbound?: ReturnType<typeof inboundMessage>;
  text: string;
  reply?: string;
  reactions: string[];
}

export const simulationPlatforms: Record<string, string> = {
  "onebot-v11": "OneBot v11", telegram: "Telegram", "qq-official": "QQ 官方机器人",
  weixin: "微信", imessage: "iMessage", local: "内置机器人"
};

export function simulationPlatform(value: string) {
  return ["onebot", "lagrange", "go-cqhttp"].includes(value) ? "onebot-v11" : value;
}

export function inboundMessage(id: number, user: string, sender: string, text: string, privateChat: boolean, platform = "onebot-v11") {
  if (platform !== "onebot-v11") {
    return {
      platform, kind: privateChat ? "private" : "group", message_id: String(id),
      ...(privateChat ? {} : { group_id: platform === "telegram" ? "-10020090001" : "90001" }),
      user_id: user, sender_name: sender, raw_message: text
    };
  }
  return {
    time: Math.floor(Date.now() / 1000), self_id: 30001, post_type: "message",
    message_type: privateChat ? "private" : "group", sub_type: privateChat ? "friend" : "normal",
    ...(privateChat ? {} : { group_id: 90001 }),
    user_id: Number(user), sender: { user_id: Number(user), nickname: sender },
    message_id: id, raw_message: text, message: [{ type: "text", data: { text } }]
  };
}

export function appendActions(messages: SimulationMessage[], actions: SimulationAction[], botName = "Diana") {
  for (const { action, params, result, display_text, reply_id, reaction } of actions) {
    if (action === "set_msg_emoji_like" || action === "setMessageReaction") {
      const target = messages.find(m => m.id === Number(params.message_id));
      const emoji = reaction || params.emoji_id;
      if (target && emoji && !target.reactions.includes(emoji)) target.reactions.push(emoji);
    } else if (display_text !== undefined && result.data.message_id) {
      messages.push({ id: result.data.message_id, sender: botName, bot: true, text: display_text, reply: reply_id, reactions: [] });
    } else if (Array.isArray(params.message) && result.data.message_id) {
      const reply = params.message.find(s => s.type === "reply")?.data.id;
      const text = params.message.map(({ type, data }) => {
        if (type === "reply") return "";
        if (type === "at") return "@" + data.qq;
        return type === "text" ? data.text : "[" + type + "]";
      }).join("");
      messages.push({ id: result.data.message_id, sender: botName, bot: true, text, reply, reactions: [] });
    }
  }
}

export function simulationDraft(messages: SimulationMessage[], prompt: string, source?: Partial<ReplayRequest>) {
  // 事件的原始请求已经包含触发消息，只追加之后在模拟会话里产生的消息。
  const saved = source?.messages?.length ? source.messages : undefined;
  const turns = messages.slice(saved ? 1 : 0).map((m): ReplayMessage => ({
    role: m.bot ? "assistant" : "user",
    content: m.bot ? m.text : m.sender + (m.inbound ? "（" + m.inbound.user_id + "）" : "") + " #" + m.id + " " + m.text
  }));
  return {
    temperature: source?.temperature, max_output_tokens: source?.max_output_tokens,
    messages: [...(saved ?? [{ role: "system", content: prompt }]), ...turns]
  };
}

export function simulationRoom() {
  return {
    source: undefined as Partial<ReplayRequest> | undefined,
    messages: [] as SimulationMessage[], actions: [] as SimulationAction[],
    input: "", reply: "", warnings: [] as string[], alias: ""
  };
}

export type SimulationMember = { id: string; name: string };

// 模拟会话里的成员都是虚拟的：号码从 20001 往上排，名字从下面依次取，用完了按号码起名。
const simulationMemberNames = ["青禾", "小鱼", "阿岚", "木木", "星野", "团子", "柚子", "南风"];

export function nextSimulationMember(members: SimulationMember[]): SimulationMember {
  const used = new Set(members.map(m => m.id));
  let n = 20001;
  while (used.has(String(n))) n++;
  const taken = new Set(members.map(m => m.name));
  const name = simulationMemberNames.find(item => !taken.has(item)) ?? "成员" + String(n).slice(-2);
  return { id: String(n), name };
}

export function newSimulation() {
  const first = nextSimulationMember([]);
  return {
    destination: "",
    room: "group" as "group" | "private" | "trace",
    user: first.id,
    members: [first, nextSimulationMember([first])] as SimulationMember[],
    group: simulationRoom(),
    private: simulationRoom(),
    trace: simulationRoom(),
    tracePrivate: false
  };
}
