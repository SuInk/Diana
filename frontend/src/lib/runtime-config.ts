// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

import type { RuntimeConfigItem } from "../api";

// 只在读取配置时展开空值和 0，输入过程中允许清空。未重启时按文件初始化，另列运行值。
export function runtimeValue(item: RuntimeConfigItem, value: string): string {
  if (item.secret) return value;
  if (!value || value === item.default) return item.resolved_default || item.default;
  return value;
}

export function runtimeDraft(item: RuntimeConfigItem): string {
  return runtimeValue(item, item.file_set ? item.file_value : item.default);
}

export function runtimeChanged(item: RuntimeConfigItem, draft: string): boolean {
  if (!item.editable || draft === runtimeDraft(item)) return false;
  // 清空已有配置表示删除该键。没有显式配置时清空或填回原始默认值都不必写入。
  if (!draft.trim()) return item.file_set && item.file_value !== "";
  return draft !== (item.file_set ? item.file_value : item.default);
}

const implicitDefaults: Record<string, string> = {
  "server.host": "所有地址（0.0.0.0 / ::）",
  "server.trusted_proxies": "不信任任何反向代理",
  "server.frontend_dist": "内嵌前端",
  "storage.log_path": "仅标准输出",
  "storage.local_media_base_url": "按反连地址自动推断",
  "update.work_dir": "数据目录下的 .diana-updates"
};

export function runtimePlaceholder(item: RuntimeConfigItem): string {
  const fallback = runtimeValue(item, item.default) || implicitDefaults[item.key];
  return fallback ? `默认：${fallback}` : item.kind === "list" ? "每行一项" : "未设置";
}
