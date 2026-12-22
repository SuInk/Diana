<!-- Copyright (c) 2025-now SuInk. Licensed under the Limited Redistribution License. -->
<!--
  工作区是 Agent 读写文件、跑命令的目录，位置跟着数据库走（数据目录下的 workspace）。
  它藏在 Application Support 或 Docker 数据卷里，想看机器人写了什么、截了什么图，
  以前只能 SSH 上去翻。

  这一页以前拆成两处：这里只能逐层浏览，设置里的「工作目录」按分区列文件、能删。
  现在合在一起：左上角切换工作区容器和宿主机。容器页用下拉选会话，「全部会话」列出每个
  群和私聊的目录；宿主机页直接从根目录逐层浏览，进到分区里会写明多久自动清理。都能预览、
  下载，宿主机上的删除先进回收站。只有管理员进得来，所以什么都
  给看：凭据、运行时文件和指到工作区外面的链接照常能打开，只打标记；删凭据和运行时
  文件要多确认一次。
-->
<template>
  <section class="stack">
    <div class="workspace-head">
      <div v-if="boxScopes.length > 0" class="segmented workspace-tabs" role="tablist" aria-label="工作区位置">
        <button
          v-for="tab in placeTabs"
          :key="tab.id"
          type="button"
          role="tab"
          :aria-selected="place === tab.id"
          :class="{ active: place === tab.id }"
          @click="switchPlace(tab.id)"
        >
          <component :is="tab.icon" :size="15" aria-hidden="true" />
          {{ tab.label }}
        </button>
      </div>
      <button class="btn workspace-refresh" type="button" :disabled="loading" @click="refresh">
        <RefreshCw :size="15" aria-hidden="true" />
        刷新
      </button>
    </div>

    <p v-if="boxError" class="workspace-error" role="alert">{{ boxError }}</p>
    <!-- 等知道有没有容器再画，免得先闪一下宿主机再跳到容器。 -->
    <LoadingSkeleton v-if="!placeReady" kind="users" :count="2" label="正在读取工作区" />

    <div v-if="placeReady" class="card">
      <div class="card-body stack">
        <!--
          能起工作区容器的机器上，Agent 的文件都在容器的卷里、每个会话一个目录，宿主工作目录
          里看不到。这里按会话选。
        -->
        <template v-if="place === 'box'">
          <div class="workspace-box-filter">
            <AppSelect
              class="workspace-box-select"
              :model-value="currentBox"
              :options="boxOptions"
              searchable
              search-placeholder="搜索群聊或私聊"
              aria-label="按会话查看文件"
              @update:model-value="(value) => selectBox(String(value))"
            />
            <span class="muted">每个群或私聊一个目录；删除先进这个会话的回收站，清空回收站才会腾出空间</span>
          </div>
          <p v-if="box && !box.available" class="workspace-area-hint muted">容器现在不可用：{{ box.reason || "Docker 没有响应" }}</p>
        </template>
        <div v-else class="workspace-root">
          <template v-if="listing?.root">
            <code class="mono workspace-root-path">{{ listing.root }}</code>
            <button class="btn ghost small" type="button" @click="copyRoot">
              <Copy :size="13" aria-hidden="true" />
              复制
            </button>
          </template>
          <span class="muted">{{ hostHint }}</span>
        </div>

        <div v-if="place === 'box' && !currentBox" class="workspace-table-wrap">
          <table class="table workspace-table">
            <thead>
              <tr>
                <th>会话</th>
                <th class="workspace-kind">类型</th>
                <th class="workspace-size">大小</th>
                <th class="workspace-actions" aria-label="操作"></th>
              </tr>
            </thead>
            <tbody>
              <template v-for="(item, index) in boxItems" :key="item.scope">
                <!-- 左上角选定了机器人就只有它的会话，不用再写一遍。 -->
                <tr v-if="!botScope && item.bot !== boxItems[index - 1]?.bot" class="workspace-bot-row">
                  <th colspan="4" scope="colgroup">{{ item.bot }}</th>
                </tr>
                <tr>
                  <td>
                    <button type="button" class="workspace-entry" :class="{ disabled: !box?.available }" :disabled="!box?.available" @click="selectBox(item.scope)">
                      <Folder :size="15" aria-hidden="true" class="workspace-entry-icon" />
                      <span class="workspace-entry-name">{{ item.title }}</span>
                      <span v-if="item.id" class="muted workspace-session-id">{{ item.id }}</span>
                    </button>
                  </td>
                  <td class="workspace-kind muted">{{ item.kind }}</td>
                  <td class="workspace-size muted">{{ sizeText(boxSizes, item.scope) }}</td>
                  <td class="workspace-actions">
                    <button
                      class="btn ghost small icon-only danger"
                      type="button"
                      :disabled="busy !== '' || !box?.available"
                      :title="`清空 ${item.title} 的工作区`"
                      :aria-label="`清空 ${item.title} 的工作区`"
                      @click="resetBox(item)"
                    >
                      <Trash2 :size="14" aria-hidden="true" />
                    </button>
                  </td>
                </tr>
              </template>
            </tbody>
          </table>
        </div>

        <template v-else>
        <div class="workspace-toolbar">
          <nav class="workspace-crumbs" aria-label="当前位置">
            <button type="button" :disabled="!currentPath" @click="open('')">{{ currentBox ? currentBoxTitle : "宿主机" }}</button>
            <template v-for="crumb in crumbs" :key="crumb.path">
              <ChevronRight :size="13" aria-hidden="true" class="muted" />
              <button type="button" :disabled="crumb.path === currentPath" @click="open(crumb.path)">{{ crumb.name }}</button>
            </template>
          </nav>
          <div class="workspace-toolbar-actions">
            <button
              v-if="inTrash && listing && listing.entries.length > 0"
              class="btn small danger"
              type="button"
              :disabled="busy !== ''"
              @click="emptyTrash"
            >
              <Trash2 :size="13" aria-hidden="true" />
              {{ busy === TRASH_BUSY ? "清空中…" : "清空回收站" }}
            </button>
          </div>
        </div>

        <p v-if="listing?.area" class="workspace-area-hint">
          <strong>{{ areaHintTitle }}</strong>
          <span>{{ listing.area.retention }}</span>
          <span v-if="inTrash" class="muted">回收站里的东西不单条删除，到期自动清理或整个清空。</span>
        </p>

        <p v-if="listing?.external" class="workspace-area-hint muted">这里经符号链接到了工作区外面：可以看和下载，不能删除。</p>

        <p v-if="error" class="workspace-error" role="alert">{{ error }}</p>
        <EmptyState
          v-else-if="listing?.missing"
          title="这里还没有文件"
          hint="这个分区的目录还没建出来，Agent 第一次往这里写文件时才会创建。"
        >
          <template #icon><FolderOpen :size="20" aria-hidden="true" /></template>
        </EmptyState>
        <EmptyState
          v-else-if="listing && !listing.exists"
          title="工作区还没建出来"
          hint="Agent 第一次写文件、截图或让编码代理克隆仓库时才会创建这个目录。"
        >
          <template #icon><FolderOpen :size="20" aria-hidden="true" /></template>
        </EmptyState>
        <EmptyState v-else-if="listing && listing.entries.length === 0" title="这个目录是空的">
          <template #icon><FolderOpen :size="20" aria-hidden="true" /></template>
        </EmptyState>
        <div v-else-if="listing" class="workspace-table-wrap">
          <table class="table workspace-table">
            <thead>
              <tr>
                <th>名称</th>
                <th class="workspace-size">大小</th>
                <th class="workspace-time">修改时间</th>
                <th class="workspace-actions" aria-label="操作"></th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="entry in listing.entries" :key="entry.path">
                <td>
                  <button
                    type="button"
                    class="workspace-entry"
                    :class="{ disabled: entry.kind === 'link' }"
                    :disabled="entry.kind === 'link'"
                    :title="entryTitle(entry)"
                    @click="activate(entry)"
                  >
                    <component :is="entryIcon(entry)" :size="15" aria-hidden="true" class="workspace-entry-icon" />
                    <span class="workspace-entry-name">{{ entry.name }}</span>
                    <span v-if="workspaceProtectedLabel(entry)" class="badge warn">{{ workspaceProtectedLabel(entry) }}</span>
                    <span v-if="entry.kind === 'link'" class="badge err">失效</span>
                    <span v-else-if="entry.external" class="badge warn">外部链接</span>
                    <span v-else-if="entry.symlink" class="badge">链接</span>
                  </button>
                  <p v-if="entry.description || entry.saved_by" class="workspace-entry-desc">
                    <template v-if="entry.description">{{ entry.description }}</template>
                    <span v-if="entry.saved_by" class="muted">{{ entry.description ? " · " : "" }}{{ entry.saved_by }} 存的</span>
                  </p>
                </td>
                <td class="workspace-size muted">{{ entry.kind === "file" ? formatBytes(entry.size) : entry.kind === "dir" && !entry.symlink ? sizeText(dirSizes, entry.name) : "" }}</td>
                <td class="workspace-time muted" :title="formatTime(entry.modified)">{{ formatRelative(entry.modified) }}</td>
                <td class="workspace-actions">
                  <a
                    v-if="entry.kind === 'file'"
                    class="btn ghost small icon-only"
                    :href="workspaceFileURL(entry.path, true, currentBox)"
                    download
                    :title="`下载 ${entry.name}`"
                    :aria-label="`下载 ${entry.name}`"
                  >
                    <Download :size="14" aria-hidden="true" />
                  </a>
                  <button
                    v-if="canDelete(entry)"
                    class="btn ghost small icon-only danger"
                    type="button"
                    :disabled="busy !== ''"
                    :title="`删除 ${entry.name}（移到回收站）`"
                    :aria-label="`删除 ${entry.name}`"
                    @click="removeEntry(entry)"
                  >
                    <Trash2 :size="14" aria-hidden="true" />
                  </button>
                </td>
              </tr>
            </tbody>
          </table>
        </div>
        <p v-if="listing?.truncated" class="muted workspace-note">目录里的条目太多，只列出前 1000 项。</p>
        <p v-else-if="!listing && !error" class="muted workspace-note">读取中…</p>
        </template>
      </div>
    </div>

    <Modal v-if="preview" :title="preview.entry.name" wide @close="closePreview">
      <div class="workspace-preview">
        <p class="muted workspace-preview-meta">
          {{ formatBytes(preview.entry.size) }} · {{ formatTime(preview.entry.modified) }}
          <template v-if="preview.entry.saved_by"> · {{ preview.entry.saved_by }} 存的</template>
        </p>
        <p v-if="preview.entry.description" class="workspace-preview-desc">{{ preview.entry.description }}</p>
        <p v-if="workspaceProtectedLabel(preview.entry)" class="workspace-warning">
          这是 Diana 的{{ workspaceProtectedLabel(preview.entry) }}，里面可能有明文令牌或运行时开关，别截图外传；要改设置请到扩展页或编码代理设置。
        </p>
        <p v-else-if="preview.entry.external" class="workspace-warning">这个文件经链接指到了工作区外面。</p>
        <img v-if="preview.kind === 'image'" :src="workspaceFileURL(preview.entry.path, false, currentBox)" :alt="preview.entry.name" />
        <video v-else-if="preview.kind === 'video'" :src="workspaceFileURL(preview.entry.path, false, currentBox)" controls preload="metadata" />
        <audio v-else-if="preview.kind === 'audio'" :src="workspaceFileURL(preview.entry.path, false, currentBox)" controls preload="metadata" />
        <iframe v-else-if="preview.kind === 'pdf'" :src="workspaceFileURL(preview.entry.path, false, currentBox)" :title="preview.entry.name" />
        <template v-else-if="preview.kind === 'text'">
          <p v-if="preview.loading" class="muted">读取中…</p>
          <pre v-else class="workspace-preview-text">{{ preview.text }}</pre>
          <p v-if="preview.clipped" class="muted workspace-note">文件较大，只显示前 {{ formatBytes(TEXT_PREVIEW_LIMIT) }}，完整内容请下载。</p>
        </template>
        <p v-else class="muted">这种文件没法在页面里预览，可以下载后查看。</p>
      </div>
      <template #footer>
        <button
          v-if="canDelete(preview.entry)"
          class="btn ghost danger"
          type="button"
          :disabled="busy !== ''"
          @click="removeEntry(preview.entry)"
        >
          <Trash2 :size="14" aria-hidden="true" />
          移到回收站
        </button>
        <a class="btn primary" :href="workspaceFileURL(preview.entry.path, true, currentBox)" download>
          <Download :size="14" aria-hidden="true" />
          下载
        </a>
      </template>
    </Modal>
  </section>
</template>

<script setup lang="ts">
import { computed, onActivated, onMounted, ref, watch } from "vue";
import type { Component } from "vue";
import {
  ChevronRight,
  Container,
  Copy,
  Download,
  File,
  FileAudio,
  FileImage,
  FileText,
  FileType,
  FileVideo,
  Folder,
  FolderOpen,
  HardDrive,
  Link2Off,
  Lock,
  RefreshCw,
  Trash2
} from "@lucide/vue";
import AppSelect, { type AppSelectOption } from "../components/AppSelect.vue";
import EmptyState from "../components/EmptyState.vue";
import LoadingSkeleton from "../components/LoadingSkeleton.vue";
import Modal from "../components/Modal.vue";
import {
  deleteWorkspaceFile,
  emptyWorkspaceTrash,
  getWorkspaceBox,
  getWorkspaceBoxSizes,
  getWorkspaceDirSizes,
  getWorkspaceOverview,
  listWorkspace,
  resetWorkspaceBox,
  workspaceFileURL,
  type WorkspaceBoxOverview,
  type WorkspaceEntry,
  type WorkspaceListing
} from "../api";
import { botScope } from "../lib/bot-scope";
import { askConfirm } from "../lib/confirm";
import { formatBytes, formatCompactNumber, formatRelative, formatTime } from "../lib/format";
import { toastError, toastSuccess } from "../lib/toast";
import {
  workspaceBoxItems,
  workspaceBoxScopesFor,
  workspaceCanDelete,
  workspaceExtension,
  workspaceInTrash,
  workspacePreviewKind,
  workspaceProtectedLabel,
  type WorkspaceBoxItem,
  type WorkspacePreviewKind
} from "../lib/workspace-files";

// 文本预览只取开头一段：日志、克隆下来的大文件整份塞进 <pre> 会把页面卡住。
const TEXT_PREVIEW_LIMIT = 256 * 1024;
// 同时只跑一个删除或清空：做完要重读目录，连点两条时第二条可能已经指向回收站里的路径。
const TRASH_BUSY = "\u0000trash";

interface Preview {
  entry: WorkspaceEntry;
  kind: WorkspacePreviewKind | "other";
  loading: boolean;
  text: string;
  clipped: boolean;
}

const listing = ref<WorkspaceListing | null>(null);
const currentPath = ref("");
const loading = ref(false);
const error = ref("");
const preview = ref<Preview | null>(null);
const busy = ref("");
const box = ref<WorkspaceBoxOverview | null>(null);
const boxError = ref("");
// 正在浏览的容器范围目录名；空串是宿主工作目录。
const currentBox = ref("");
const boxScopes = computed(() => workspaceBoxScopesFor(box.value?.scopes, botScope.value));

// 容器和宿主机是两处互不相通的目录，左上角切换，一次只看一处。没手动选过时，有会话目录且
// 容器可用就先看容器：Agent 的文件都在那里。没有会话目录时只剩宿主机，不显示切换。
type Place = "box" | "host";
const placeTabs = [
  { id: "box" as Place, label: "工作区容器", icon: Container },
  { id: "host" as Place, label: "宿主机", icon: HardDrive }
];
const pickedPlace = ref<Place | "">("");
const placeReady = computed(() => box.value !== null || boxError.value !== "");
const place = computed<Place>(() => {
  if (boxScopes.value.length === 0) return "host";
  return pickedPlace.value || (box.value?.available ? "box" : "host");
});

// 按机器人分组，组内群聊和私聊分段，跟事件页的会话筛选一样；认不出会话的旧目录垫底。
const boxItems = computed(() => workspaceBoxItems(boxScopes.value));
const boxOptions = computed<AppSelectOption[]>(() => [
  { value: "", label: "全部会话" },
  ...boxItems.value.map((item) => ({ value: item.scope, label: item.title, hint: item.id || undefined, group: botScope.value || item.kind === "其他" ? item.kind : `${item.bot} · ${item.kind}`, disabled: !box.value?.available }))
]);

const hostHint = computed(() =>
  box.value?.available
    ? "机器人的工作区容器关闭或不可用时，文件存在这里；Skills 和运行时文件也在这里"
    : "Agent 的文件存在这台机器上；Skills 和运行时文件也在这里"
);
const inTrash = computed(() => workspaceInTrash(currentPath.value));
const currentBoxTitle = computed(() => boxItems.value.find((item) => item.scope === currentBox.value)?.title ?? currentBox.value);
const crumbs = computed(() => {
  const parts = currentPath.value ? currentPath.value.split("/") : [];
  return parts.map((name, index) => ({ name, path: parts.slice(0, index + 1).join("/") }));
});
const areaHintTitle = computed(() => {
  const area = listing.value?.area;
  if (!area) return "";
  if (area.key !== "keep" || !area.bot_id) return area.label;
  return `${area.label} · ${area.bot_name || area.bot_id}`;
});
// 目录大小在列表之后单独取：null 是还在算，失败当作没有。
type Sizes = Record<string, number>;
const dirSizes = ref<Sizes | null>(null);
const boxSizes = ref<Sizes | null>(null);

function sizeText(sizes: Sizes | null, name: string): string {
  if (!sizes) return "计算中…";
  return name in sizes ? formatBytes(sizes[name]) : "—";
}

async function loadBox(): Promise<void> {
  boxError.value = "";
  try {
    const result = await getWorkspaceBox();
    box.value = { ...result, scopes: result.scopes ?? [] };
    // 刷新时先留着上次的数字，算好再换。
    if (!result.available || !box.value.scopes.length) boxSizes.value = {};
    else void getWorkspaceBoxSizes().then((sizes) => (boxSizes.value = sizes), () => (boxSizes.value ??= {}));
  } catch (err) {
    // 刷新失败时留着上次的列表，不把正在看的容器收走。
    boxError.value = err instanceof Error ? err.message : "读取工作区容器失败";
  }
}

// scope 省略时留在当前所在的地方（宿主工作目录或某个容器范围）。
// 只认最后一次：切换位置时上一次请求可能还没回来，回来晚了不能把页面拽回去。
let openSeq = 0;
async function open(path: string, scope = currentBox.value): Promise<void> {
  const seq = ++openSeq;
  loading.value = true;
  error.value = "";
  try {
    const result = await listWorkspace(path, scope);
    if (seq !== openSeq) return;
    // 换了目录才清掉旧大小；原地刷新时留着上次的数字，算好再换。
    if (result.path !== currentPath.value || scope !== currentBox.value || !listing.value) dirSizes.value = null;
    listing.value = { ...result, entries: result.entries ?? [] };
    if (listing.value.entries.some((entry) => entry.kind === "dir" && !entry.symlink)) {
      void getWorkspaceDirSizes(result.path, scope).then(
        (sizes) => { if (seq === openSeq) dirSizes.value = sizes; },
        () => { if (seq === openSeq) dirSizes.value ??= {}; }
      );
    }
    currentPath.value = result.path;
    currentBox.value = scope;
  } catch (err) {
    if (seq === openSeq) error.value = err instanceof Error ? err.message : String(err);
  } finally {
    if (seq === openSeq) loading.value = false;
  }
}

// 离开容器目录（回到「全部会话」或宿主机），宿主机根目录顺手重读。先清掉旧列表：读取失败时不能把容器的文件当成宿主机的。
function leaveBox(): void {
  currentBox.value = "";
  currentPath.value = "";
  listing.value = null;
  void open("", "");
}

function switchPlace(next: Place): void {
  if (next === place.value) return;
  pickedPlace.value = next;
  error.value = "";
  if (next === "host") leaveBox();
}

// 左上角换了机器人，正在看的会话不在列表里了就退出来。
watch(botScope, () => {
  if (currentBox.value && !boxScopes.value.some((scope) => scope.scope === currentBox.value)) leaveBox();
});

// 选中立刻生效并清掉旧列表：读取失败时报的是这个会话的错，不会留着上一个会话的文件。
function selectBox(scope: string): void {
  if (scope === currentBox.value) return;
  if (!scope) {
    leaveBox();
    return;
  }
  pickedPlace.value = "box";
  currentBox.value = scope;
  currentPath.value = "";
  listing.value = null;
  void open("", scope);
}

function refresh(): void {
  void open(currentPath.value);
  void loadBox();
}

function canDelete(entry: WorkspaceEntry): boolean {
  return workspaceCanDelete(entry, Boolean(listing.value?.external));
}

function entryIcon(entry: WorkspaceEntry): Component {
  if (entry.protected) return Lock;
  if (entry.kind === "link") return Link2Off;
  if (entry.kind === "dir") return Folder;
  const icons: Partial<Record<WorkspacePreviewKind, Component>> = { image: FileImage, video: FileVideo, audio: FileAudio, pdf: FileType };
  return icons[workspacePreviewKind(entry.name)] ?? (workspaceExtension(entry.name) ? FileText : File);
}

function entryTitle(entry: WorkspaceEntry): string {
  const label = workspaceProtectedLabel(entry);
  if (label) return `${entry.path}：Diana 的${label}，里面可能有明文令牌或运行时开关`;
  if (entry.kind === "link") return "链接的目标已经不在了";
  if (entry.external) return `${entry.path}：链接指到了工作区外面`;
  return entry.path;
}

function activate(entry: WorkspaceEntry): void {
  if (entry.kind === "link") return;
  if (entry.kind === "dir") {
    void open(entry.path);
    return;
  }
  const kind = workspacePreviewKind(entry.name);
  preview.value = { entry, kind, loading: kind === "text", text: "", clipped: false };
  if (kind === "text") void loadText(entry);
}

async function loadText(entry: WorkspaceEntry): Promise<void> {
  const current = preview.value;
  try {
    const response = await fetch(workspaceFileURL(entry.path, false, currentBox.value), {
      headers: entry.size > TEXT_PREVIEW_LIMIT ? { Range: `bytes=0-${TEXT_PREVIEW_LIMIT - 1}` } : undefined
    });
    if (!response.ok) {
      const body = await response.json().catch(() => ({}) as { error?: string });
      throw new Error(body.error || `读取失败（${response.status}）`);
    }
    const contentType = response.headers.get("Content-Type") ?? "";
    if (preview.value !== current || !current) return;
    // 后端按内容判断：不是文本（压缩包、Office 文档之类）就改成只给下载。
    if (!contentType.startsWith("text/")) {
      current.kind = "other";
      return;
    }
    current.text = await response.text();
    current.clipped = entry.size > TEXT_PREVIEW_LIMIT;
  } catch (err) {
    toastError(err instanceof Error ? err.message : String(err));
    if (preview.value === current) preview.value = null;
  } finally {
    if (current) current.loading = false;
  }
}

function closePreview(): void {
  preview.value = null;
}

async function removeEntry(entry: WorkspaceEntry): Promise<void> {
  if (busy.value) return;
  const what = entry.kind === "dir" ? "目录" : "文件";
  const linkNote = entry.symlink ? "挪走的是链接本身，指向的东西不动。" : "";
  const ok = await askConfirm({
    title: `删除${what}`,
    message: `「${entry.path}」${entry.kind === "dir" && !entry.symlink ? "连同里面的东西" : ""}会挪进${currentBox.value ? "这个会话" : "工作区"}的回收站，在回收站被清理之前还能找回。${linkNote}`,
    confirmLabel: "移到回收站",
    danger: true
  });
  if (!ok) return;
  // 凭据和运行时文件再确认一次：挪走之后对应的功能会失效，回收站里那份也不再在
  // Agent 的凭据名单里（名单按原路径认），命令和文件工具可能读得到。
  const label = workspaceProtectedLabel(entry);
  if (label) {
    const sure = await askConfirm({
      title: `这是 Diana 的${label}`,
      message: `「${entry.path}」是运行时自己在用的${label}：挪走之后，依赖它的扩展开关、MCP 连接、编码代理登录或长期区索引会失效；挪进回收站的那份不再受 Agent 凭据名单保护。确定仍要删除？`,
      confirmLabel: "仍然移到回收站",
      danger: true
    });
    if (!sure) return;
  }
  busy.value = entry.path;
  try {
    await deleteWorkspaceFile(entry.path, currentBox.value);
    toastSuccess("已移到回收站");
    if (preview.value?.entry.path === entry.path) preview.value = null;
    await open(currentPath.value);
  } catch (err) {
    toastError(err instanceof Error ? err.message : "删除失败");
  } finally {
    busy.value = "";
  }
}

async function trashSummary(scope: string): Promise<string> {
  if (scope) return `里的全部文件（${formatBytes((await getWorkspaceDirSizes("", scope))[".trash"] ?? 0)}）`;
  const trash = (await getWorkspaceOverview()).areas.find((area) => area.key === "trash");
  return trash ? `里的 ${formatCompactNumber(trash.files)} 个文件（${formatBytes(trash.bytes)}）` : "里的全部文件";
}

async function resetBox(item: WorkspaceBoxItem): Promise<void> {
  if (busy.value) return;
  const size = boxSizes.value?.[item.scope];
  const ok = await askConfirm({
    title: "清空会话工作区",
    message: `「${item.title}」（${item.bot}）的工作区${size === undefined ? "" : `共 ${formatBytes(size)}，`}会被永久删除，无法恢复：包括长期保存的文件、回收站和装好的包，正在跑的命令也会停掉。别的会话不受影响。`,
    confirmLabel: "永久删除",
    danger: true
  });
  if (!ok) return;
  busy.value = item.scope;
  try {
    await resetWorkspaceBox(item.scope);
    toastSuccess(`已清空「${item.title}」的工作区`);
    await loadBox();
  } catch (err) {
    toastError(err instanceof Error ? err.message : "清空失败");
  } finally {
    busy.value = "";
  }
}

async function emptyTrash(): Promise<void> {
  if (busy.value) return;
  busy.value = TRASH_BUSY;
  // 永久删除前报一下数量；统计不出来也不拦着清空。
  const scope = currentBox.value;
  const size = await trashSummary(scope).catch(() => "里的全部文件");
  busy.value = "";
  const ok = await askConfirm({
    title: "清空回收站",
    message: `回收站${size}会被永久删除，无法恢复。`,
    confirmLabel: "永久删除",
    danger: true
  });
  if (!ok) return;
  busy.value = TRASH_BUSY;
  try {
    const result = await emptyWorkspaceTrash(scope);
    toastSuccess(`已清空回收站，释放 ${formatBytes(result.deleted_bytes)}`);
    // 在 .trash/<时间>/ 里面点的清空：那层目录已经没了，回到回收站根目录。
    await open(inTrash.value ? ".trash" : currentPath.value);
  } catch (err) {
    toastError(err instanceof Error ? err.message : "清空回收站失败");
  } finally {
    busy.value = "";
  }
}

async function copyRoot(): Promise<void> {
  const root = listing.value?.root;
  if (!root) return;
  try {
    await navigator.clipboard.writeText(root);
    toastSuccess("已复制工作区路径");
  } catch {
    toastError("复制失败，请手动选中路径");
  }
}

onMounted(() => {
  void open("", "");
  void loadBox();
});
// 切回这一页时 Agent 可能又写了文件，重新列一次当前目录和容器会话。
let mounted = false;
onActivated(() => {
  if (mounted) refresh();
  mounted = true;
});
</script>

<style scoped>
.workspace-head {
  display: flex;
  align-items: center;
  gap: 12px;
  flex-wrap: wrap;
}

.workspace-tabs button {
  display: inline-flex;
  align-items: center;
  gap: 6px;
}

.workspace-refresh {
  margin-left: auto;
}

.workspace-box-filter {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px 12px;
  font-size: 12.5px;
}

.workspace-box-select {
  min-width: 180px;
  max-width: 320px;
}

.workspace-kind {
  width: 1%;
  white-space: nowrap;
}

.workspace-root {
  display: flex;
  align-items: center;
  gap: 8px;
  flex-wrap: wrap;
  font-size: 13px;
}

.workspace-root-path {
  min-width: 0;
  overflow-wrap: anywhere;
  padding: 3px 8px;
  border-radius: var(--radius-sm);
  background: var(--surface-2);
  font-size: 12.5px;
}

.workspace-bot-row th {
  padding-top: 14px;
  color: var(--text-secondary);
  font-weight: 600;
  text-align: left;
}

.workspace-session-id {
  font-size: 12px;
}

.workspace-toolbar {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  flex-wrap: wrap;
}

.workspace-toolbar-actions {
  display: flex;
  align-items: center;
  gap: 6px;
  margin-left: auto;
}

.workspace-crumbs {
  display: flex;
  align-items: center;
  gap: 4px;
  flex-wrap: wrap;
  min-width: 0;
  font-size: 13.5px;
}

.workspace-crumbs button {
  padding: 2px 4px;
  border: none;
  border-radius: 6px;
  background: none;
  color: var(--accent);
  font: inherit;
  cursor: pointer;
  overflow-wrap: anywhere;
}

.workspace-crumbs button:hover:not(:disabled) {
  background: var(--accent-soft);
}

.workspace-crumbs button:disabled {
  color: var(--text);
  font-weight: 600;
  cursor: default;
}

.workspace-area-hint {
  display: flex;
  flex-wrap: wrap;
  gap: 4px 10px;
  margin: 0;
  padding: 8px 12px;
  border-radius: var(--radius-sm);
  background: var(--surface-2);
  font-size: 12.5px;
}

.workspace-error {
  margin: 0;
  color: var(--err);
  font-size: 13px;
}

.workspace-table-wrap {
  overflow-x: auto;
}

/* 行高按带操作按钮的行定：有的行能删、有的不能，高度不齐看着像错位。 */
.workspace-table tbody td {
  height: 44px;
  vertical-align: middle;
}

.workspace-size,
.workspace-time,
.workspace-actions {
  white-space: nowrap;
  width: 1%;
}

.workspace-actions {
  text-align: right;
}

.workspace-actions .btn {
  text-decoration: none;
}

.workspace-actions .btn + .btn {
  margin-left: 2px;
}

.workspace-entry {
  display: inline-flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 2px 8px;
  max-width: 100%;
  padding: 0;
  border: none;
  background: none;
  color: var(--text);
  font: inherit;
  text-align: left;
  cursor: pointer;
}

.workspace-entry:hover:not(:disabled) .workspace-entry-name {
  color: var(--accent);
  text-decoration: underline;
}

.workspace-entry.disabled {
  color: var(--muted);
  cursor: default;
}

.workspace-entry .badge {
  flex: none;
  white-space: nowrap;
}

.workspace-entry-icon {
  flex-shrink: 0;
  color: var(--muted);
}

.workspace-entry-name {
  overflow-wrap: anywhere;
}

.workspace-entry-desc {
  margin: 3px 0 0 23px;
  color: var(--text-secondary);
  font-size: 12px;
  overflow-wrap: anywhere;
}

.workspace-note {
  margin: 0;
  font-size: 12.5px;
}

.workspace-preview {
  display: grid;
  gap: 10px;
}

.workspace-preview-meta,
.workspace-preview-desc {
  margin: 0;
  font-size: 12.5px;
}

.workspace-preview-desc {
  color: var(--text-secondary);
}

.workspace-warning {
  margin: 0;
  padding: 8px 12px;
  border-radius: var(--radius-sm);
  background: var(--warn-soft);
  color: var(--warn);
  font-size: 13px;
}

.workspace-preview video,
.workspace-preview audio {
  display: block;
  width: 100%;
  max-height: 70vh;
  border-radius: var(--radius-sm);
}

.workspace-preview iframe {
  display: block;
  width: 100%;
  height: 70vh;
  border: none;
  border-radius: var(--radius-sm);
  background: var(--surface-2);
}

.workspace-preview img {
  display: block;
  max-width: 100%;
  max-height: 70vh;
  margin: 0 auto;
  border-radius: var(--radius-sm);
  background: var(--surface-2);
}

.workspace-preview-text {
  margin: 0;
  max-height: 65vh;
  overflow: auto;
  padding: 12px;
  border-radius: var(--radius-sm);
  background: var(--surface-2);
  font-family: var(--font-mono);
  font-size: 12.5px;
  line-height: 1.55;
  white-space: pre-wrap;
  overflow-wrap: anywhere;
}

@media (max-width: 640px) {
  .workspace-kind,
  .workspace-time {
    display: none;
  }
}
</style>
