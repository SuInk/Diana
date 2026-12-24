// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

// Demo 和未返回 reply_tone_default 的后端使用与 DefaultReplyTone 一致的文案。
export const FALLBACK_REPLY_TONE = [
  "说话像平时发消息。先接住对方最关心的事，闲聊一两句就够。遇到要解释的细节，把前因后果讲明白。",
  "用自己的话表达情绪，不跟着别人说脏话，不写括号里的笑声或动作旁白。",
  "简短闲聊末尾可以省去句号。问句、长段落和引用保留合适的标点。",
].join("\n");

export function normalizeReplyTone(value: string | undefined): string {
  return (value ?? "").replace(/\r\n?/g, "\n").trim();
}

export function effectiveReplyTone(custom: string | undefined, builtin: string | undefined): string {
  return normalizeReplyTone(custom) || normalizeReplyTone(builtin) || FALLBACK_REPLY_TONE;
}

// Saving the unchanged built-in as an empty override lets future releases
// update the default without freezing every existing robot on an old copy.
export function replyToneOverride(draft: string, builtin: string | undefined): string {
  const normalized = normalizeReplyTone(draft);
  const effectiveBuiltin = normalizeReplyTone(builtin) || FALLBACK_REPLY_TONE;
  return normalized === effectiveBuiltin ? "" : normalized;
}
