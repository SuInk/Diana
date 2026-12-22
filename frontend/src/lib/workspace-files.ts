// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

import type { WorkspaceBoxScope, WorkspaceEntry } from "../api";

/**
 * 跟左上角的机器人切换走：选了某台机器人只列它的范围；认不出会话的旧范围不知道属于谁，
 * 只在「全部机器人」下出现。profileID 为空串表示全部。
 */
export function workspaceBoxScopesFor(scopes: WorkspaceBoxScope[] | null | undefined, profileID: string): WorkspaceBoxScope[] {
  const list = scopes ?? [];
  return profileID ? list.filter((scope) => scope.bot_id === profileID) : list;
}

const BOX_KINDS = ["群聊", "私聊", "其他"] as const;
export type WorkspaceBoxKind = (typeof BOX_KINDS)[number];
const UNKNOWN_BOX_BOT = "未认出的会话";

/** 会话键形如 group:123、private:7，前面可能还带平台前缀。 */
export function workspaceBoxScopeKind(scope: WorkspaceBoxScope): WorkspaceBoxKind {
  const match = /(?:^|:)(group|private):/.exec(scope.session ?? "");
  if (!match) return "其他";
  return match[1] === "group" ? "群聊" : "私聊";
}

export interface WorkspaceBoxItem {
  scope: string;
  kind: WorkspaceBoxKind;
  /** 群名或昵称；查不到名字时是「群 123」，还没认出是哪个会话的只有哈希目录名 */
  title: string;
  /** 已经显示名字时的群号或账号 */
  id: string;
  /** 哪台机器人、哪个平台 */
  bot: string;
}

/** 会话下拉和「全部会话」列表共用的条目：按机器人分组，组内群聊在前、私聊其次；认不出会话的垫底。 */
export function workspaceBoxItems(scopes: WorkspaceBoxScope[]): WorkspaceBoxItem[] {
  const items = scopes.map((scope): WorkspaceBoxItem => {
    const kind = workspaceBoxScopeKind(scope);
    if (!scope.session) return { scope: scope.scope, kind, title: scope.scope, id: "", bot: UNKNOWN_BOX_BOT };
    const bot = scope.bot_name || scope.bot_id || "未知机器人";
    return {
      scope: scope.scope,
      kind,
      title: scope.session_name || scope.session_label || scope.session,
      id: scope.session_name ? scope.session_id ?? "" : "",
      bot: scope.platform ? `${bot} · ${scope.platform}` : bot
    };
  });
  const bots = [...new Set(items.map((item) => item.bot))].sort((a, b) => Number(a === UNKNOWN_BOX_BOT) - Number(b === UNKNOWN_BOX_BOT));
  return bots.flatMap((bot) => BOX_KINDS.flatMap((kind) => items.filter((item) => item.bot === bot && item.kind === kind)));
}

const TRASH_DIR = ".trash";

/** 当前目录在回收站里：这时不给单条删除，只给「清空回收站」。 */
export function workspaceInTrash(path: string): boolean {
  return path === TRASH_DIR || path.startsWith(`${TRASH_DIR}/`);
}

// 工作区根下有固定用途的目录：分区本身、运行时状态、编码仓库、Skills。整个挪进回收站
// 只会让 Agent 下次重建，还可能连带扩展开关或编码代理没推上去的改动，界面上不给这个
// 按钮；里面的东西照常能删。容器里的 .home、.output 是会话工作区的固定目录，同样处理。长期区每台机器人的目录同理。
const RESERVED_TOP_LEVEL = new Set([".home", ".output", "keep", "downloads", "outputs", "tmp", ".agent-browser", TRASH_DIR, ".diana", ".agents", "skills", "coding", "coding-runtime"]);

/**
 * 这一项能不能从页面上删（挪进回收站）。回收站里的东西再删就是真删了，只能整个清空。
 * 凭据和运行时文件能删，但要多确认一次（见 workspaceProtectedLabel）；删链接挪走的是
 * 链接本身，指向的东西不动。当前目录经链接到了工作区外面（insideExternal）时一律不删：
 * 后端删除经 os.Root 走不出工作区，按钮点了也只会报错。
 */
export function workspaceCanDelete(entry: Pick<WorkspaceEntry, "path" | "kind">, insideExternal = false): boolean {
  const path = entry.path.replace(/^\/+|\/+$/g, "");
  if (!path || insideExternal || workspaceInTrash(path)) return false;
  const parts = path.split("/");
  if (parts.length === 1 && RESERVED_TOP_LEVEL.has(path)) return false;
  if (parts.length === 2 && parts[0] === "keep" && entry.kind === "dir") return false;
  return true;
}

// 老版本放在工作区根下、还没搬进 .diana/ 的运行时状态文件。
const LEGACY_RUNTIME_FILES = new Set([".extension-overrides.json", ".extension-audience.json", ".extension-paths.json", ".mcp-presets-hidden.json"]);

/**
 * 受保护条目在页面上的标记：.diana/ 和老位置的扩展开关是「运行时文件」，其余（MCP 配置、
 * 编码代理登录目录、数据库这类）是「凭据」。不受保护的返回空串。
 */
export function workspaceProtectedLabel(entry: Pick<WorkspaceEntry, "path" | "protected">): "" | "凭据" | "运行时文件" {
  if (!entry.protected) return "";
  const path = entry.path.replace(/^\/+|\/+$/g, "");
  if (path === ".diana" || path.startsWith(".diana/") || LEGACY_RUNTIME_FILES.has(path)) return "运行时文件";
  return "凭据";
}

export type WorkspacePreviewKind = "image" | "video" | "audio" | "pdf" | "text";

// 和后端 workspaceMediaTypes 同一份名单：这些直接用对应的标签打开。其余的一律先当
// 文本读一段，后端按内容判断不是文本时再改成只给下载，所以文本扩展名不用列全。
const MEDIA_EXTENSIONS: Partial<Record<string, Exclude<WorkspacePreviewKind, "text">>> = {
  png: "image", jpg: "image", jpeg: "image", gif: "image", webp: "image", bmp: "image", avif: "image", ico: "image", svg: "image",
  mp4: "video", m4v: "video", webm: "video", mov: "video",
  mp3: "audio", wav: "audio", ogg: "audio", oga: "audio", opus: "audio", m4a: "audio", aac: "audio", flac: "audio",
  pdf: "pdf"
};

export function workspaceExtension(name: string): string {
  const dot = name.lastIndexOf(".");
  return dot > 0 ? name.slice(dot + 1).toLowerCase() : "";
}

/** 按扩展名决定预览方式，认不出的先当文本试读。 */
export function workspacePreviewKind(name: string): WorkspacePreviewKind {
  return MEDIA_EXTENSIONS[workspaceExtension(name)] ?? "text";
}
