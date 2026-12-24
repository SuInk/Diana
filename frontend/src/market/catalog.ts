// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

import type { RepoPluginPreview, RepoPluginSource } from "../api";
import catalog from "./catalog.json" with { type: "json" };

export interface MarketEntry {
  id: string;
  name: string;
  version: string;
  author: string;
  category: string;
  description: string;
  example: string;
  permissions: string[];
  instructions?: string;
  repository?: string;
}

export const market: MarketEntry[] = catalog;

export function filterMarket(entries: MarketEntry[], query: string, category: string): MarketEntry[] {
  const words = query.trim().toLowerCase().split(/\s+/);
  return entries.filter(entry => {
    if (category && category !== entry.category) return false;
    const text = [entry.name, entry.id, entry.author, entry.description, entry.category, entry.example, ...entry.permissions].join(" ").toLowerCase();
    return words.every(word => text.includes(word));
  });
}

export function archiveName(entry: MarketEntry): string {
  return `${entry.id}-${entry.version}.zip`;
}

// 插件 ID 相同也可能来自别的仓库。保留手动安装来源的更新路径。
export function matchesMarketSource(entry: MarketEntry, source?: RepoPluginSource): boolean {
  if (!source || source.id !== entry.id) return false;
  if (!entry.repository) return source.archive === archiveName({ ...entry, version: source.version });
  const repository = "https://github.com/" + source.owner + "/" + source.repo + "/tree/";
  return !!source.ref && source.commit === source.ref && entry.repository.startsWith(repository);
}

// 文字插件只包含清单和说明，复用压缩包安装器的校验、摘要和覆盖确认。
export async function packageEntry(entry: MarketEntry): Promise<File> {
  if (!entry.instructions || entry.repository) throw new Error("市场条目缺少插件说明或来源冲突");
  const { strToU8, zipSync } = await import("fflate");
  const { id, name, version, description, permissions } = entry;
  const manifest = { id, name, version, description, permissions, entry: "SKILL.md" };
  const zip = zipSync({
    "diana.plugin.json": strToU8(JSON.stringify(manifest)),
    "SKILL.md": strToU8(`---\nname: ${id}\ndescription: ${JSON.stringify(description)}\n---\n\n${entry.instructions}\n`)
  }, { level: 0, mtime: new Date(2000, 0, 1) });
  return new File([new Uint8Array(zip)], archiveName(entry), { type: "application/zip" });
}

export function verifyListing(entry: MarketEntry, preview: RepoPluginPreview): void {
  const { manifest, commit } = preview;
  const permissions = (items: string[]) => JSON.stringify([...items].sort());
  if (entry.id !== manifest.id || entry.name !== manifest.name || entry.version !== manifest.version ||
      permissions(entry.permissions) !== permissions(manifest.permissions ?? []) ||
      (entry.repository && entry.repository.split("/").pop() !== commit)) {
    throw new Error("插件的版本、身份或权限与市场记录不符，已停止安装。");
  }
}
