<!-- Copyright (c) 2025-now SuInk.
     Licensed under the Limited Redistribution License in the repository root. -->

<!--
  记忆账本：记录后台两阶段记忆流水线（短窗会话合批提取 + 空闲做梦深整）的每一次执行。
  既能查清某条长期记忆、群公共词条、画像、好感度或群风格是怎么来的，也能直观核对后台
  模型的调用频次、前缀缓存命中率与 Token 开销，并支持按会话手动触发一次「立即做梦」。
-->
<template>
  <div>
    <Teleport v-if="actionsHost" :to="actionsHost">
      <button class="btn primary" type="button" :disabled="dreamRunning" @click="openDreamModal">
        <Sparkles :size="15" aria-hidden="true" />
        {{ dreamRunning ? "做梦整理中…" : "立即做梦" }}
      </button>
      <button class="btn" type="button" :disabled="loading" @click="reload">
        <RefreshCw :size="15" aria-hidden="true" />
        刷新
      </button>
    </Teleport>

    <header class="view-header">
      <div class="view-title">
        <p>短窗会话合批提取与空闲「做梦」（离线记忆巩固）的变更流水及 Token 账本</p>
      </div>
    </header>

    <div class="stat-grid ledger-stats">
      <StatCard
        label="做梦深整"
        :value="`${formatNumber(summary.dream_runs)} 次`"
        :foot="`短窗合批 ${formatNumber(summary.window_runs)} 次 · 共 ${formatNumber(summary.total_runs)} 次`"
        :loading="loading && records.length === 0"
        clickable
        @activate="stageTab = stageTab === 'dream' ? 'all' : 'dream'"
      />
      <StatCard
        label="记忆与词条变更"
        :value="`${formatNumber(summary.memory_changes)} 条`"
        :foot="`群风格刷新 ${formatNumber(summary.style_updates)} 次 · 有效变更 ${formatNumber(summary.applied_runs)} 轮`"
        :loading="loading && records.length === 0"
        clickable
        @activate="stageTab = stageTab === 'changes' ? 'all' : 'changes'"
      />
      <StatCard
        label="画像与好感变动"
        :value="`${formatNumber(summary.portrait_changes + summary.favorability_changes)} 项`"
        :foot="`画像更新 ${formatNumber(summary.portrait_changes)} · 好感变动 ${formatNumber(summary.favorability_changes)}`"
        :loading="loading && records.length === 0"
      />
      <StatCard
        label="累计 Token 开销"
        :value="formatNumber(summary.total_tokens)"
        :foot="`输入 ${formatNumber(summary.input_tokens)}（缓存 ${cacheRateLabel}）· 输出 ${formatNumber(summary.output_tokens)}`"
        :loading="loading && records.length === 0"
      />
    </div>

    <section class="card">
      <div class="card-body" style="padding-top: 8px">
        <div class="cluster" style="padding: 8px 0 12px">
          <div class="segmented" role="tablist" aria-label="账本阶段">
            <button
              v-for="option in STAGE_TABS"
              :key="option.value"
              type="button"
              role="tab"
              :aria-selected="stageTab === option.value"
              :class="{ active: stageTab === option.value }"
              @click="stageTab = option.value"
            >
              {{ option.label }}
            </button>
          </div>
          <div class="ledger-search">
            <Search :size="14" class="ledger-search-icon" aria-hidden="true" />
            <input
              v-model="searchFilter"
              type="search"
              class="input ledger-search-input"
              placeholder="搜索群、发言人、记忆键值、模型…"
              aria-label="搜索记忆账本"
            />
          </div>
          <button
            class="btn advanced-toggle"
            :class="{ active: advancedCount > 0 }"
            type="button"
            aria-haspopup="dialog"
            @click="openAdvanced"
          >
            <SlidersHorizontal :size="15" aria-hidden="true" />
            高级筛选<template v-if="advancedCount > 0">（{{ advancedCount }}）</template>
          </button>
        </div>

        <div v-if="records.length > 0">
          <article v-for="item in records" :key="item.id" class="log-row ledger-row">
            <span class="log-time">{{ formatTime(item.created_at) }}</span>
            <div class="log-main">
              <div class="cluster" style="gap: 8px; margin-bottom: 4px">
                <span class="badge" :class="stageBadgeClass(item)">
                  {{ item.stage === "dream" ? "做梦深整" : "短窗合批" }}
                </span>
                <span v-if="item.manual" class="badge">手动触发</span>
                <span class="badge" :class="statusBadgeClass(item)">{{ statusLabel(item) }}</span>
                <span v-if="!botScope && item.bot_profile_id" class="badge">{{ formatBotProfileLabel(item.bot_profile_id) }}</span>
                <span class="ledger-scope">{{ sessionLabel(item) }}</span>
                <span v-if="item.message_count > 0" class="muted" style="font-size: 11.5px">
                  审阅 {{ item.message_count }} 条对话
                </span>
              </div>

              <p v-if="item.summary_note" class="log-message">{{ item.summary_note }}</p>

              <div v-if="item.participants?.length" class="ledger-participants">
                <span class="muted">涉及人员：</span>
                <template v-for="(person, idx) in item.participants" :key="person.user_id + idx">
                  <template v-if="idx > 0">、</template>
                  <button
                    type="button"
                    class="link-button"
                    :title="`查看 ${person.user_id} 的好感与画像记录`"
                    @click="openPerson(person.user_id)"
                  >
                    {{ person.sender_name || person.user_id }}
                  </button>
                </template>
              </div>

              <div v-if="item.memory_changes?.length" class="ledger-changes">
                <div
                  v-for="(change, idx) in visibleMemoryChanges(item)"
                  :key="change.key + idx"
                  class="ledger-change-item"
                >
                  <span class="ledger-op-tag" :class="`op-${change.action}`">{{ actionLabel(change.action) }}</span>
                  <span class="mono ledger-key">{{ change.key }}</span>
                  <span v-if="change.subject_name || change.subject_user_id" class="muted">
                    （{{ change.subject_name || change.subject_user_id }}）
                  </span>
                  <span v-else-if="change.action === 'public_wiki'" class="muted">（跨群可召回公共词条）</span>
                  <span v-if="change.content" class="ledger-change-text">{{ change.content }}</span>
                  <span v-if="change.previous_content" class="muted ledger-prev">
                    原记：{{ change.previous_content }}
                  </span>
                  <span v-if="change.reason" class="muted ledger-reason">原因：{{ change.reason }}</span>
                </div>
                <button
                  v-if="item.memory_changes.length > MAX_INLINE_CHANGES"
                  type="button"
                  class="chip-bulk"
                  style="margin-left: 0; margin-top: 2px"
                  @click="toggleExpanded(item.id)"
                >
                  {{ expandedIDs.has(item.id) ? "收起明细" : `展开其余 ${item.memory_changes.length - MAX_INLINE_CHANGES} 条记忆变更` }}
                </button>
              </div>

              <p v-if="item.portrait_changes?.length" class="log-detail">
                更新画像：
                <template v-for="(trait, index) in item.portrait_changes" :key="trait.user_id + trait.field + index">
                  <template v-if="index > 0">；</template>
                  <strong>{{ trait.sender_name || trait.user_id }}</strong> {{ trait.label }} {{ trait.value }}
                  <span v-if="trait.source === 'inferred'" class="muted">（推断）</span>
                </template>
              </p>

              <p v-if="item.favorability_changes?.length || item.mood_delta" class="log-detail">
                <template v-if="item.favorability_changes?.length">
                  关系变化：
                  <template v-for="(fav, index) in item.favorability_changes" :key="fav.user_id + index">
                    <template v-if="index > 0">；</template>
                    {{ fav.sender_name || fav.user_id }}
                    <span class="mono">{{ fav.before_score }} → {{ fav.after_score }}（{{ fav.delta > 0 ? `+${fav.delta}` : fav.delta }}）</span>
                    <span v-if="fav.reason" class="muted">「{{ fav.reason }}」</span>
                  </template>
                </template>
                <span v-if="item.mood_delta" class="muted" style="margin-left: 6px">
                  心情 {{ item.mood_delta > 0 ? `+${item.mood_delta}` : item.mood_delta }}
                </span>
              </p>

              <div v-if="item.style_updated && item.style_preview" class="ledger-style-box">
                <span class="badge ok">已刷新群说话风格</span>
                <span>{{ item.style_preview }}</span>
              </div>

              <p v-if="item.error" class="log-detail ledger-error">{{ item.error }}</p>
              <p class="log-detail">{{ metaLine(item) }}</p>
            </div>
          </article>

          <div v-if="nextBeforeID" class="cluster" style="justify-content: center; padding-top: 12px">
            <button class="btn" type="button" :disabled="loadingMore" @click="loadMore">
              {{ loadingMore ? "加载中…" : "加载更早的账本" }}
            </button>
          </div>
        </div>

        <EmptyState
          v-else-if="!loading"
          :title="filtersActive ? '没有符合筛选条件的账本记录' : '还没有后台记忆整理记录'"
          :hint="filtersActive ? '尝试清空搜索词或在高级筛选中放宽范围。' : '会话静默满 6 分钟（或攒满 25 条）会执行一次短窗合批；距上次做梦满 24 小时且会话空闲时，或点击右上角「立即做梦」，会执行深度记忆巩固：对照这段时间的合批记录整理记忆，需要时检索原话。'"
        />
        <LoadingSkeleton v-else kind="logs" :count="5" label="正在加载记忆账本" />
      </div>
    </section>

    <Modal v-if="dreamModalOpen" title="立即触发做梦（离线记忆巩固）" @close="dreamModalOpen = false">
      <form class="stack" style="gap: 14px" @submit.prevent="submitDreamNow">
        <p class="muted" style="margin: 0; font-size: 13px; line-height: 1.6">
          做梦会调用主对话模型通读所选会话的近期对话与现有记忆，一次性执行<strong>辟谣纠错、重复记忆合并、群公共词条提纯、人员画像晋升、阶段摘要与群说话风格刷新</strong>，并将完整明细写入账本。
        </p>

        <div v-if="dreamTargets.length > 0" class="field">
          <label for="dream-target-select">近期活跃会话</label>
          <select id="dream-target-select" v-model="selectedTargetKey" class="input" @change="syncDreamTargetSelection">
            <option value="">自动挑选最近最活跃的会话</option>
            <option v-for="target in dreamTargets" :key="targetOptionKey(target)" :value="targetOptionKey(target)">
              {{ targetOptionLabel(target) }}
            </option>
          </select>
        </div>

        <div class="field">
          <label for="dream-group-input">指定群号（可选，留空按上方选择执行）</label>
          <input
            id="dream-group-input"
            v-model="manualGroupID"
            class="input"
            placeholder="输入群号可对该群立即做梦"
          />
        </div>
        <button type="submit" hidden aria-hidden="true" tabindex="-1"></button>
      </form>
      <template #footer>
        <button class="btn ghost" type="button" :disabled="dreamRunning" @click="dreamModalOpen = false">取消</button>
        <button class="btn primary" type="button" :disabled="dreamRunning" @click="submitDreamNow">
          {{ dreamRunning ? "正在做梦整理…" : "开始做梦" }}
        </button>
      </template>
    </Modal>

    <Modal v-if="advancedOpen" title="高级筛选" wide @close="advancedOpen = false">
      <form class="ledger-advanced" @submit.prevent="applyAdvanced">
        <div class="field">
          <label for="ledger-person">发言人</label>
          <input id="ledger-person" v-model="draft.person" class="input" placeholder="账号或昵称" />
        </div>
        <div class="field">
          <label for="ledger-group">群号</label>
          <input id="ledger-group" v-model="draft.group" class="input" placeholder="完整群号" />
        </div>
        <div class="field">
          <label>会话类型</label>
          <div class="segmented" role="radiogroup" aria-label="会话类型">
            <button v-for="option in CHAT_OPTIONS" :key="option.value" type="button" role="radio" :aria-checked="draft.chat === option.value" :class="{ active: draft.chat === option.value }" @click="draft.chat = option.value">{{ option.label }}</button>
          </div>
        </div>
        <div class="field">
          <label>时间范围</label>
          <div class="segmented" role="radiogroup" aria-label="时间范围">
            <button v-for="option in RANGE_OPTIONS" :key="option.value" type="button" role="radio" :aria-checked="draft.range === option.value" :class="{ active: draft.range === option.value }" @click="draft.range = option.value">{{ option.label }}</button>
          </div>
        </div>
        <div class="field">
          <label>触发方式</label>
          <div class="segmented" role="radiogroup" aria-label="触发方式">
            <button type="button" role="radio" :aria-checked="!draft.manualOnly" :class="{ active: !draft.manualOnly }" @click="draft.manualOnly = false">全部</button>
            <button type="button" role="radio" :aria-checked="draft.manualOnly" :class="{ active: draft.manualOnly }" @click="draft.manualOnly = true">仅手动做梦</button>
          </div>
        </div>
        <div class="field">
          <label>群风格刷新</label>
          <div class="segmented" role="radiogroup" aria-label="群风格刷新">
            <button type="button" role="radio" :aria-checked="!draft.styleUpdatedOnly" :class="{ active: !draft.styleUpdatedOnly }" @click="draft.styleUpdatedOnly = false">全部</button>
            <button type="button" role="radio" :aria-checked="draft.styleUpdatedOnly" :class="{ active: draft.styleUpdatedOnly }" @click="draft.styleUpdatedOnly = true">仅已刷新风格</button>
          </div>
        </div>
        <div class="field wide">
          <label>
            执行结果 <span class="field-note">默认全选，取消的就不看</span>
          </label>
          <div class="filter-chips">
            <button
              v-for="option in STATUS_OPTIONS"
              :key="option.value"
              type="button"
              class="filter-chip"
              :aria-pressed="!draft.excludedStatuses.includes(option.value)"
              :class="{ active: !draft.excludedStatuses.includes(option.value) }"
              @click="toggleStatus(draft.excludedStatuses, option.value)"
            >
              {{ option.label }}
            </button>
          </div>
        </div>
        <div class="field wide">
          <label for="ledger-model">模型</label>
          <input id="ledger-model" v-model="draft.model" class="input" placeholder="模型名，模糊匹配" />
        </div>
        <button type="submit" hidden aria-hidden="true" tabindex="-1"></button>
      </form>
      <template #footer>
        <button class="btn ghost ledger-reset" type="button" :disabled="countActive(draft) === 0" @click="Object.assign(draft, emptyAdvanced())">重置</button>
        <button class="btn ghost" type="button" @click="advancedOpen = false">取消</button>
        <button class="btn primary" type="button" @click="applyAdvanced">应用</button>
      </template>
    </Modal>
  </div>
</template>

<script setup lang="ts">
import { computed, inject, onBeforeUnmount, onMounted, reactive, ref, watch } from "vue";
import { RefreshCw, Search, SlidersHorizontal, Sparkles } from "@lucide/vue";
import {
  listDreamTargets,
  listMemoryLedger,
  runMemoryDream,
  type DreamTargetItem,
  type MemoryLedgerMemoryChange,
  type MemoryLedgerQuery,
  type MemoryLedgerRecord,
  type MemoryLedgerStatus,
  type MemoryLedgerSummary
} from "../api";
import { ALL_PROFILES, botScope, formatBotProfileLabel } from "../lib/bot-scope";
import { formatNumber, formatRelative, formatTime } from "../lib/format";
import { recordsActionsHost } from "../lib/records-actions";
import { toastError, toastSuccess } from "../lib/toast";
import { navigate } from "../router";
import EmptyState from "../components/EmptyState.vue";
import LoadingSkeleton from "../components/LoadingSkeleton.vue";
import Modal from "../components/Modal.vue";
import StatCard from "../components/StatCard.vue";

const PAGE_SIZE = 40;
const MAX_INLINE_CHANGES = 4;

type StageTab = "all" | "dream" | "window" | "changes" | "failed";
const STAGE_TABS: { value: StageTab; label: string }[] = [
  { value: "all", label: "全部" },
  { value: "dream", label: "做梦深整" },
  { value: "window", label: "短窗合批" },
  { value: "changes", label: "有记忆变更" },
  { value: "failed", label: "失败" }
];

const CHAT_OPTIONS = [
  { value: "" as const, label: "不限" },
  { value: "group" as const, label: "群聊" },
  { value: "private" as const, label: "私聊" }
];

const RANGE_OPTIONS: { value: number; label: string }[] = [
  { value: 0, label: "不限" },
  { value: 86400, label: "24 小时" },
  { value: 7 * 86400, label: "7 天" },
  { value: 30 * 86400, label: "30 天" }
];

const STATUS_OPTIONS: { value: MemoryLedgerStatus; label: string }[] = [
  { value: "applied", label: "有更新" },
  { value: "noop", label: "无变更" },
  { value: "failed", label: "执行失败" }
];

interface AdvancedFilters {
  person: string;
  group: string;
  chat: "" | "group" | "private";
  range: number;
  manualOnly: boolean;
  styleUpdatedOnly: boolean;
  excludedStatuses: MemoryLedgerStatus[];
  model: string;
}

function emptyAdvanced(): AdvancedFilters {
  return {
    person: "",
    group: "",
    chat: "",
    range: 0,
    manualOnly: false,
    styleUpdatedOnly: false,
    excludedStatuses: [],
    model: ""
  };
}

const actionsHost = inject(recordsActionsHost, null);
const records = ref<MemoryLedgerRecord[]>([]);
const groupNames = ref<Record<string, string>>({});
const summary = ref<MemoryLedgerSummary>({
  total_runs: 0,
  window_runs: 0,
  dream_runs: 0,
  applied_runs: 0,
  failed_runs: 0,
  memory_changes: 0,
  portrait_changes: 0,
  favorability_changes: 0,
  style_updates: 0,
  input_tokens: 0,
  cached_input_tokens: 0,
  output_tokens: 0,
  total_tokens: 0
});
const nextBeforeID = ref<number | undefined>();
const loading = ref(false);
const loadingMore = ref(false);
const stageTab = ref<StageTab>("all");
const searchFilter = ref("");
const advancedOpen = ref(false);
const applied = reactive<AdvancedFilters>(emptyAdvanced());
const draft = reactive<AdvancedFilters>(emptyAdvanced());
const expandedIDs = reactive(new Set<number>());

const dreamModalOpen = ref(false);
const dreamRunning = ref(false);
const dreamTargets = ref<DreamTargetItem[]>([]);
const selectedTargetKey = ref("");
const manualGroupID = ref("");

const cacheRateLabel = computed(() => {
  if (summary.value.input_tokens <= 0) return "0%";
  const pct = Math.round((summary.value.cached_input_tokens / summary.value.input_tokens) * 100);
  return `${pct}%`;
});

function countActive(f: AdvancedFilters): number {
  return (
    (f.person.trim() ? 1 : 0) +
    (f.group.trim() ? 1 : 0) +
    (f.chat ? 1 : 0) +
    (f.range ? 1 : 0) +
    (f.manualOnly ? 1 : 0) +
    (f.styleUpdatedOnly ? 1 : 0) +
    (f.excludedStatuses.length ? 1 : 0) +
    (f.model.trim() ? 1 : 0)
  );
}

const advancedCount = computed(() => countActive(applied));
const filtersActive = computed(() => stageTab.value !== "all" || Boolean(searchFilter.value.trim()) || advancedCount.value > 0);

function currentProfileParam(): string | undefined {
  return botScope.value && botScope.value !== ALL_PROFILES ? botScope.value : undefined;
}

function buildQuery(beforeID?: number): MemoryLedgerQuery {
  const tab = stageTab.value;
  let statuses: MemoryLedgerStatus[] | undefined;
  if (tab === "failed") {
    statuses = ["failed"];
  } else if (applied.excludedStatuses.length > 0) {
    statuses = STATUS_OPTIONS.map((o) => o.value).filter((v) => !applied.excludedStatuses.includes(v));
  }
  return {
    profile: currentProfileParam(),
    stage: tab === "dream" ? "dream" : tab === "window" ? "window" : "",
    statuses,
    chat: applied.chat,
    groupID: applied.group.trim() || undefined,
    person: applied.person.trim() || undefined,
    search: searchFilter.value.trim() || undefined,
    model: applied.model.trim() || undefined,
    since: applied.range ? Math.floor(Date.now() / 1000) - applied.range : undefined,
    manualOnly: applied.manualOnly,
    memoryChangesOnly: tab === "changes",
    styleUpdatedOnly: applied.styleUpdatedOnly,
    beforeID,
    limit: PAGE_SIZE
  };
}

let loadSeq = 0;
async function reload(): Promise<void> {
  const seq = ++loadSeq;
  loading.value = true;
  try {
    const resp = await listMemoryLedger(buildQuery());
    if (seq !== loadSeq) return;
    records.value = resp.records ?? [];
    summary.value = resp.summary ?? summary.value;
    if (resp.group_names) {
      groupNames.value = { ...groupNames.value, ...resp.group_names };
    }
    nextBeforeID.value = resp.next_before_id;
  } catch (err) {
    if (seq === loadSeq) {
      toastError(err instanceof Error ? err.message : "加载记忆账本失败");
    }
  } finally {
    if (seq === loadSeq) {
      loading.value = false;
    }
  }
}

async function loadMore(): Promise<void> {
  if (!nextBeforeID.value || loadingMore.value) return;
  const seq = loadSeq;
  loadingMore.value = true;
  try {
    const resp = await listMemoryLedger(buildQuery(nextBeforeID.value));
    if (seq !== loadSeq) return;
    records.value.push(...(resp.records ?? []));
    if (resp.group_names) {
      groupNames.value = { ...groupNames.value, ...resp.group_names };
    }
    nextBeforeID.value = resp.next_before_id;
  } catch (err) {
    toastError(err instanceof Error ? err.message : "加载更多账本失败");
  } finally {
    loadingMore.value = false;
  }
}

function openAdvanced(): void {
  Object.assign(draft, {
    ...applied,
    excludedStatuses: [...applied.excludedStatuses]
  });
  advancedOpen.value = true;
}

function applyAdvanced(): void {
  Object.assign(applied, {
    ...draft,
    excludedStatuses: [...draft.excludedStatuses]
  });
  advancedOpen.value = false;
  void reload();
}

function toggleStatus(list: MemoryLedgerStatus[], value: MemoryLedgerStatus): void {
  const idx = list.indexOf(value);
  if (idx >= 0) list.splice(idx, 1);
  else list.push(value);
}

function toggleExpanded(id: number): void {
  if (expandedIDs.has(id)) expandedIDs.delete(id);
  else expandedIDs.add(id);
}

function visibleMemoryChanges(item: MemoryLedgerRecord): MemoryLedgerMemoryChange[] {
  const list = item.memory_changes ?? [];
  if (expandedIDs.has(item.id) || list.length <= MAX_INLINE_CHANGES) return list;
  return list.slice(0, MAX_INLINE_CHANGES);
}

function stageBadgeClass(item: MemoryLedgerRecord): string {
  return item.stage === "dream" ? "ledger-badge-dream" : "ledger-badge-window";
}

function statusBadgeClass(item: MemoryLedgerRecord): string {
  if (item.status === "failed") return "danger";
  if (item.status === "applied") return "ok";
  return "";
}

function statusLabel(item: MemoryLedgerRecord): string {
  if (item.status === "failed") return "失败";
  if (item.status === "applied") return "已更新";
  return "无变更";
}

function actionLabel(action: string): string {
  const map: Record<string, string> = {
    public_wiki: "群公共词条",
    merged: "合并去重",
    corrected: "辟谣纠错",
    forgotten: "清理遗忘",
    added: "新增记忆",
    updated: "更新记忆",
    summary: "阶段摘要",
    thread: "会话进展"
  };
  return map[action] || action;
}

function sessionLabel(item: MemoryLedgerRecord): string {
  if (item.group_id) {
    const name = groupNames.value[item.group_id];
    return name ? `群 ${name}（${item.group_id}）` : `群 ${item.group_id}`;
  }
  if (item.chat_kind === "private") {
    return "私聊会话";
  }
  return item.session || "未知会话";
}

function metaLine(item: MemoryLedgerRecord): string {
  const parts: string[] = [];
  if (item.model) parts.push(`模型 ${item.model}`);
  if (item.total_tokens > 0 || item.input_tokens > 0) {
    let tokenText = `输入 ${formatNumber(item.input_tokens)}`;
    if (item.cached_input_tokens > 0 && item.input_tokens > 0) {
      const pct = Math.round((item.cached_input_tokens / item.input_tokens) * 100);
      tokenText += `（缓存 ${formatNumber(item.cached_input_tokens)}，${pct}%）`;
    }
    tokenText += ` · 输出 ${formatNumber(item.output_tokens)}`;
    parts.push(tokenText);
  }
  if (item.duration_ms > 0) {
    parts.push(item.duration_ms >= 1000 ? `耗时 ${(item.duration_ms / 1000).toFixed(1)}s` : `耗时 ${item.duration_ms}ms`);
  }
  if (item.trigger_reason) {
    parts.push(item.trigger_reason);
  }
  return parts.join(" · ");
}

function openPerson(userID: string): void {
  navigate("favorability", { user_id: userID });
}

function targetOptionKey(target: DreamTargetItem): string {
  return JSON.stringify({
    profile_id: target.profile_id || "",
    group_id: target.group_id || "",
    session: target.session || ""
  });
}

function targetOptionLabel(target: DreamTargetItem): string {
  const head = target.group_id
    ? target.group_name
      ? `群 ${target.group_name}（${target.group_id}）`
      : `群 ${target.group_id}`
    : target.session || "私聊会话";
  const tail: string[] = [];
  if (target.pending_count) tail.push(`近期 ${target.pending_count} 条消息`);
  if (target.last_dream_at) tail.push(`上次做梦 ${formatRelative(target.last_dream_at)}`);
  return tail.length ? `${head} · ${tail.join(" · ")}` : head;
}

function syncDreamTargetSelection(): void {
  if (!selectedTargetKey.value) return;
  manualGroupID.value = "";
}

async function openDreamModal(): Promise<void> {
  dreamModalOpen.value = true;
  manualGroupID.value = "";
  try {
    const resp = await listDreamTargets(currentProfileParam());
    dreamTargets.value = resp.targets ?? [];
    selectedTargetKey.value = dreamTargets.value.length > 0 ? targetOptionKey(dreamTargets.value[0]) : "";
  } catch {
    dreamTargets.value = [];
    selectedTargetKey.value = "";
  }
}

async function submitDreamNow(): Promise<void> {
  if (dreamRunning.value) return;
  dreamRunning.value = true;
  try {
    let payload: { profile_id?: string; group_id?: string; session?: string } = {
      profile_id: currentProfileParam()
    };
    if (manualGroupID.value.trim()) {
      payload.group_id = manualGroupID.value.trim();
    } else if (selectedTargetKey.value) {
      const parsed = JSON.parse(selectedTargetKey.value) as { profile_id?: string; group_id?: string; session?: string };
      payload = {
        profile_id: parsed.profile_id || currentProfileParam(),
        group_id: parsed.group_id || undefined,
        session: parsed.session || undefined
      };
    }
    const { record } = await runMemoryDream(payload);
    dreamModalOpen.value = false;
    toastSuccess(record.summary_note ? `做梦完成：${record.summary_note}` : "做梦巩固已完成并写入账本");
    await reload();
  } catch (err) {
    toastError(err instanceof Error ? err.message : "手动做梦执行失败");
  } finally {
    dreamRunning.value = false;
  }
}

let typingTimer = 0;
watch(searchFilter, () => {
  window.clearTimeout(typingTimer);
  typingTimer = window.setTimeout(() => void reload(), 300);
});
watch([stageTab, botScope], () => void reload());
onBeforeUnmount(() => window.clearTimeout(typingTimer));

onMounted(() => {
  void reload();
});
</script>

<style scoped>
.ledger-stats {
  margin-bottom: 14px;
}

.ledger-search {
  position: relative;
  flex: 1 1 200px;
  min-width: 0;
}

.ledger-search-icon {
  position: absolute;
  top: 50%;
  left: 10px;
  color: var(--muted);
  transform: translateY(-50%);
  pointer-events: none;
}

.ledger-search-input {
  width: 100%;
  padding-left: 30px;
}

.ledger-badge-dream {
  background: var(--accent-soft);
  color: var(--accent);
  border-color: var(--accent);
  font-weight: 600;
}

.ledger-badge-window {
  background: var(--surface-muted, rgba(127, 127, 127, 0.1));
  color: var(--text-secondary);
}

.ledger-scope {
  font-size: 12.5px;
  font-weight: 600;
  color: var(--text);
}

.ledger-participants {
  font-size: 12.5px;
  margin: 2px 0 4px;
}

.ledger-changes {
  display: flex;
  flex-direction: column;
  gap: 5px;
  margin: 6px 0;
  padding: 8px 10px;
  border-radius: 8px;
  background: var(--surface-muted, rgba(127, 127, 127, 0.06));
  border: 1px solid var(--border);
}

.ledger-change-item {
  display: flex;
  flex-wrap: wrap;
  align-items: baseline;
  gap: 6px;
  font-size: 12.5px;
  line-height: 1.5;
}

.ledger-op-tag {
  display: inline-block;
  padding: 1px 7px;
  border-radius: 999px;
  font-size: 11px;
  font-weight: 600;
  border: 1px solid var(--border-strong);
  color: var(--text-secondary);
}

.ledger-op-tag.op-public_wiki,
.ledger-op-tag.op-merged {
  border-color: var(--accent);
  color: var(--accent);
  background: var(--accent-soft);
}

.ledger-op-tag.op-corrected,
.ledger-op-tag.op-forgotten {
  border-color: #d97706;
  color: #b45309;
  background: rgba(245, 158, 11, 0.12);
}

.ledger-op-tag.op-added,
.ledger-op-tag.op-updated {
  border-color: #16a34a;
  color: #15803d;
  background: rgba(22, 163, 74, 0.1);
}

.ledger-key {
  font-size: 11.5px;
  color: var(--text-secondary);
}

.ledger-change-text {
  color: var(--text);
}

.ledger-prev,
.ledger-reason {
  font-size: 11.5px;
}

.ledger-style-box {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 8px;
  margin: 6px 0 4px;
  padding: 7px 10px;
  border-radius: 8px;
  border: 1px dashed var(--border-strong);
  font-size: 12.5px;
  color: var(--text-secondary);
}

.ledger-error {
  color: var(--danger, #dc2626);
}

.advanced-toggle.active {
  border-color: var(--accent);
  color: var(--accent-strong);
}

:global(:root[data-theme="dark"]) .advanced-toggle.active {
  color: var(--accent);
}

.ledger-advanced {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 16px 18px;
}

@media (max-width: 640px) {
  .ledger-advanced {
    grid-template-columns: 1fr;
  }
}

.ledger-advanced .segmented button {
  white-space: nowrap;
}

.field-note {
  margin-left: 6px;
  color: var(--muted);
  font-weight: 400;
  font-size: 11.5px;
}

.filter-chips {
  display: flex;
  flex-wrap: wrap;
  gap: 6px;
}

.filter-chip {
  padding: 4px 11px;
  border: 1px solid var(--border-strong);
  border-radius: 999px;
  background: transparent;
  color: var(--text-secondary);
  font: inherit;
  font-size: 12.5px;
  cursor: pointer;
}

.filter-chip:hover {
  border-color: var(--accent);
}

.filter-chip.active {
  border-color: var(--accent);
  background: var(--accent-soft);
  color: var(--accent-strong);
}

:global(:root[data-theme="dark"]) .filter-chip.active {
  color: var(--accent);
}

.chip-bulk {
  padding: 0;
  border: none;
  background: none;
  color: var(--accent);
  font: inherit;
  font-size: 12px;
  cursor: pointer;
}

.ledger-reset {
  margin-right: auto;
}

.link-button {
  padding: 0;
  border: none;
  background: none;
  color: var(--text);
  font: inherit;
  font-weight: 600;
  cursor: pointer;
}

.link-button:hover {
  color: var(--accent);
  text-decoration: underline;
}
</style>
