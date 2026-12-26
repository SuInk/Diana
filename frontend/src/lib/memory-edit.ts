// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

export const memoryScopes = [
  { value: "global", label: "全局", hint: "用于所有群聊和私聊。双方开启跨平台记忆后，其他平台也可读取" },
  { value: "persona", label: "人设", hint: "仅使用这份人设时生效。双方开启跨平台记忆后，其他平台的相同人设也可读取" },
  { value: "group", label: "群聊", hint: "本群共用，开启新会话后仍然保留" },
  { value: "user", label: "用户", hint: "跟随账号，可在该用户最近发言的群聊中使用。请勿填写隐私信息" },
  { value: "session", label: "会话", hint: "仅限选中的这一段对话，使用 /new 后失效" }
];

export function localMemoryTime(iso?: string): string {
  if (!iso) return "";
  const date = new Date(iso);
  if (!Number.isFinite(date.getTime())) return "";
  return new Date(date.getTime() - date.getTimezoneOffset() * 60000).toISOString().slice(0, 19);
}

export function memoryExpiry(period: string, localTime: string, now = Date.now(), original?: string): string | null {
  if (period === "never") return null;
  if (period === "custom") {
    // 夏令时切换时，同一当地时间可能出现两次；未改时间时保留原来的时刻。
    const at = original && localTime === localMemoryTime(original) ? Date.parse(original) : Date.parse(localTime);
    if (!Number.isFinite(at) || at <= now) throw new Error("请选择晚于当前时间的到期时间");
    return new Date(at).toISOString();
  }
  if (!["1", "7", "30"].includes(period)) throw new Error("请选择有效期");
  return new Date(now + Number(period) * 86400000).toISOString();
}
