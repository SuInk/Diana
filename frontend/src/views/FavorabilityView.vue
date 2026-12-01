<!-- Copyright (c) 2025-now SuInk.
     Licensed under the Limited Redistribution License in the repository root. -->

<!--
  后台好感度与画像评估的时间线。人员详情里只有某一个人「分数真的变了」的几条；
  这里是所有人的每一次评估。「全部」里也有没加分的那些（判了 0、把握不够、评估
  失败、排满跳过），标签上写着原因，用来回答「这句话为什么没加分」。
-->
<template>
  <div>
    <Teleport v-if="actionsHost" :to="actionsHost">
      <button class="btn" type="button" :disabled="loading" @click="reload">
        <RefreshCw :size="15" aria-hidden="true" />
        刷新
      </button>
    </Teleport>

    <header class="view-header">
      <div class="view-title">
        <p>后台每一次好感度与画像评估的结果</p>
      </div>
    </header>

    <section class="card">
      <div class="card-body" style="padding-top: 8px">
        <div class="cluster" style="padding: 8px 0 12px">
          <div class="segmented" role="tablist" aria-label="评估类型">
            <button
              v-for="option in KIND_OPTIONS"
              :key="option.value"
              type="button"
              role="tab"
              :aria-selected="kindFilter === option.value"
              :class="{ active: kindFilter === option.value }"
              @click="kindFilter = option.value"
            >
              {{ option.label }}
            </button>
          </div>
          <div class="evaluation-search">
            <Search :size="14" class="evaluation-search-icon" aria-hidden="true" />
            <input
              v-model="searchFilter"
              type="search"
              class="input evaluation-search-input"
              placeholder="搜索人、群、原话、画像…"
              aria-label="搜索评估记录"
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
        <div v-if="userFilter" class="cluster" style="padding: 0 0 4px">
          <span class="badge">只看 {{ userFilter }}</span>
          <button class="btn ghost small" type="button" @click="clearUserFilter">看全部人</button>
        </div>

        <div v-if="evaluations.length > 0">
          <article v-for="item in evaluations" :key="item.id" class="log-row">
            <span class="log-time">{{ formatTime(item.created_at) }}</span>
            <div class="log-main">
              <div class="cluster" style="gap: 8px; margin-bottom: 2px">
                <button type="button" class="link-button" :title="`查看 ${item.user_id} 的人员详情`" @click="openUser(item)">
                  {{ personLabel(item) }}
                </button>
                <span class="badge" :class="statusClass(item)">{{ statusLabel(item) }}</span>
                <span v-if="showScores(item)" class="muted mono" style="font-size: 11.5px">
                  {{ item.before_score }} → {{ item.after_score }}
                </span>
                <span v-if="item.group_id" class="muted" style="font-size: 11.5px">群 {{ item.group_id }}</span>
              </div>
              <p v-if="item.message_text" class="log-message">「{{ displayMessageText(item.message_text) }}」</p>
              <p v-if="item.portrait?.length" class="log-detail">
                记下画像：<template v-for="(trait, index) in item.portrait" :key="trait.field + index"><template v-if="index > 0">；</template>{{ trait.label }} {{ trait.value }}<span v-if="trait.source === 'inferred'" class="muted">（推断）</span></template>
              </p>
              <p v-if="item.reason" class="log-detail">{{ item.reason }}</p>
              <p v-if="item.error" class="log-detail">{{ item.error }}</p>
              <p v-if="metaLine(item)" class="log-detail">{{ metaLine(item) }}</p>
            </div>
          </article>
          <div v-if="nextBeforeID" class="cluster" style="justify-content: center; padding-top: 12px">
            <button class="btn" type="button" :disabled="loadingMore" @click="loadMore">
              {{ loadingMore ? "加载中…" : "加载更早的记录" }}
            </button>
          </div>
        </div>
        <EmptyState
          v-else-if="!loading"
          :title="filtersActive ? '没有符合筛选条件的评估' : '还没有好感度或画像评估'"
          :hint="filtersActive ? '换个关键词，或者在高级筛选里放宽条件。' : '机器人回复之后才会在后台评估一次。'"
        />
        <LoadingSkeleton v-else kind="logs" :count="6" label="正在加载好感与画像" />
      </div>
    </section>

    <!-- 高级筛选是精确条件：搜索框什么都搜，要限定「就是这个人、就是这个群、就这几天」时
         才用得上。弹窗里改的是草稿，点「应用」才生效，取消不动当前的筛选。 -->
    <Modal v-if="advancedOpen" title="高级筛选" wide @close="advancedOpen = false">
      <form class="evaluation-advanced" @submit.prevent="applyAdvanced">
        <div class="field">
          <label for="evaluation-person">人</label>
          <input id="evaluation-person" v-model="draft.person" class="input" placeholder="QQ 号或昵称" />
        </div>
        <div class="field">
          <label for="evaluation-group">群号</label>
          <input id="evaluation-group" v-model="draft.group" class="input" inputmode="numeric" placeholder="完整群号" />
        </div>
        <div class="field">
          <label>聊天</label>
          <div class="segmented" role="radiogroup" aria-label="聊天类型">
            <button v-for="option in CHAT_OPTIONS" :key="option.value" type="button" role="radio" :aria-checked="draft.chat === option.value" :class="{ active: draft.chat === option.value }" @click="draft.chat = option.value">{{ option.label }}</button>
          </div>
        </div>
        <div class="field">
          <label>时间</label>
          <div class="segmented" role="radiogroup" aria-label="时间范围">
            <button v-for="option in RANGE_OPTIONS" :key="option.value" type="button" role="radio" :aria-checked="draft.range === option.value" :class="{ active: draft.range === option.value }" @click="draft.range = option.value">{{ option.label }}</button>
          </div>
        </div>
        <div class="field wide">
          <label>好感度</label>
          <div class="segmented" role="radiogroup" aria-label="好感度变化方向">
            <button v-for="option in DIRECTION_OPTIONS" :key="option.value" type="button" role="radio" :aria-checked="draft.direction === option.value" :class="{ active: draft.direction === option.value }" @click="draft.direction = option.value">{{ option.label }}</button>
          </div>
        </div>
        <div class="field wide">
          <label>
            结果 <span class="field-note">默认全选，取消的就不看</span>
            <button type="button" class="chip-bulk" @click="draft.excludedStatuses = draft.excludedStatuses.length ? [] : STATUS_OPTIONS.map((option) => option.value)">
              {{ draft.excludedStatuses.length ? "全选" : "全不选" }}
            </button>
          </label>
          <div class="filter-chips">
            <button v-for="option in STATUS_OPTIONS" :key="option.value" type="button" class="filter-chip" :aria-pressed="!draft.excludedStatuses.includes(option.value)" :class="{ active: !draft.excludedStatuses.includes(option.value) }" @click="toggle(draft.excludedStatuses, option.value)">{{ option.label }}</button>
          </div>
        </div>
        <div class="field wide">
          <label>
            画像栏目 <span class="field-note">默认全选，取消的栏目不看；没记画像的记录不受影响</span>
            <button type="button" class="chip-bulk" @click="draft.excludedPortraitFields = draft.excludedPortraitFields.length ? [] : portraitFields.map((field) => field.field)">
              {{ draft.excludedPortraitFields.length ? "全选" : "全不选" }}
            </button>
          </label>
          <div class="filter-chips">
            <button v-for="field in portraitFields" :key="field.field" type="button" class="filter-chip" :aria-pressed="!draft.excludedPortraitFields.includes(field.field)" :class="{ active: !draft.excludedPortraitFields.includes(field.field) }" @click="toggle(draft.excludedPortraitFields, field.field)">{{ field.label }}</button>
          </div>
        </div>
        <div class="field">
          <label>画像来源</label>
          <div class="segmented" role="radiogroup" aria-label="画像来源">
            <button v-for="option in SOURCE_OPTIONS" :key="option.value" type="button" role="radio" :aria-checked="draft.portraitSource === option.value" :class="{ active: draft.portraitSource === option.value }" @click="draft.portraitSource = option.value">{{ option.label }}</button>
          </div>
        </div>
        <div class="field">
          <label>最低置信度</label>
          <div class="segmented" role="radiogroup" aria-label="最低置信度">
            <button v-for="option in CONFIDENCE_OPTIONS" :key="option.value" type="button" role="radio" :aria-checked="draft.minConfidence === option.value" :class="{ active: draft.minConfidence === option.value }" @click="draft.minConfidence = option.value">{{ option.label }}</button>
          </div>
        </div>
        <div class="field">
          <label for="evaluation-model">模型</label>
          <input id="evaluation-model" v-model="draft.model" class="input" placeholder="模型名，模糊匹配" />
        </div>
        <!-- 回车直接应用：表单里没有这个按钮，浏览器不会把回车当提交。 -->
        <button type="submit" hidden aria-hidden="true" tabindex="-1"></button>
      </form>
      <template #footer>
        <button class="btn ghost evaluation-reset" type="button" :disabled="countActive(draft) === 0" @click="Object.assign(draft, emptyAdvanced())">重置</button>
        <button class="btn ghost" type="button" @click="advancedOpen = false">取消</button>
        <button class="btn primary" type="button" @click="applyAdvanced">应用</button>
      </template>
    </Modal>
  </div>
</template>

<script setup lang="ts">
import { computed, inject, onBeforeUnmount, onMounted, reactive, ref, watch } from "vue";
import { RefreshCw, Search, SlidersHorizontal } from "@lucide/vue";
import {
  listRelationshipEvaluations,
  type RelationshipEvaluation,
  type RelationshipEvaluationStatus,
  type RelationshipEvaluationsQuery
} from "../api";
import { botScope } from "../lib/bot-scope";
import { formatTime } from "../lib/format";
import { displayMessageText } from "../lib/message-display";
import { navigate, viewQuery } from "../router";
import { recordsActionsHost } from "../lib/records-actions";
import { toastError } from "../lib/toast";
import EmptyState from "../components/EmptyState.vue";
import LoadingSkeleton from "../components/LoadingSkeleton.vue";
import Modal from "../components/Modal.vue";

const PAGE_SIZE = 50;

// 类型筛选。好感度变化只算分数真的动了的；到上限、把握不够这些没动的留在「全部」里，
// 标签上写着原因。
type KindFilter = "all" | "favorability" | "portrait" | "failed";
const KIND_OPTIONS: { value: KindFilter; label: string }[] = [
  { value: "all", label: "全部" },
  { value: "favorability", label: "好感度变化" },
  { value: "portrait", label: "画像生成" },
  { value: "failed", label: "评估失败" }
];
// 「评估失败」一档收的是没评成的两种：调用失败，和排满被跳过。
const FAILED_STATUSES: RelationshipEvaluationStatus[] = ["failed", "skipped"];

const actionsHost = inject(recordsActionsHost, ref<HTMLElement | null>(null));

const evaluations = ref<RelationshipEvaluation[]>([]);
const nextBeforeID = ref(0);
const loading = ref(true);
const loadingMore = ref(false);
const kindFilter = ref<KindFilter>("all");
// 时间范围按天数算起点，0 表示不限。
type RangeFilter = 0 | 1 | 7 | 30;
const RANGE_OPTIONS: { value: RangeFilter; label: string }[] = [
  { value: 0, label: "全部时间" },
  { value: 1, label: "今天" },
  { value: 7, label: "近 7 天" },
  { value: 30, label: "近 30 天" }
];
const CHAT_OPTIONS: { value: "" | "group" | "private"; label: string }[] = [
  { value: "", label: "不限" },
  { value: "group", label: "群聊" },
  { value: "private", label: "私聊" }
];
// 好感度按实际生效的分数算：到上限、把握不够这些模型想动却没动的，算「没变」。
const DIRECTION_OPTIONS: { value: "" | "up" | "down" | "changed" | "none"; label: string }[] = [
  { value: "", label: "不限" },
  { value: "up", label: "加分" },
  { value: "down", label: "减分" },
  { value: "changed", label: "有变化" },
  { value: "none", label: "没变" }
];
const STATUS_OPTIONS: { value: RelationshipEvaluationStatus; label: string }[] = [
  { value: "changed", label: "已变化" },
  { value: "capped", label: "到上限" },
  { value: "unchanged", label: "不变" },
  { value: "low_confidence", label: "把握不够" },
  { value: "failed", label: "评估失败" },
  { value: "skipped", label: "排满跳过" }
];
const SOURCE_OPTIONS: { value: "" | "stated" | "inferred"; label: string }[] = [
  { value: "", label: "不限" },
  { value: "stated", label: "本人明说" },
  { value: "inferred", label: "推断" }
];
const CONFIDENCE_OPTIONS: { value: number; label: string }[] = [
  { value: 0, label: "不限" },
  { value: 0.5, label: "50%" },
  { value: 0.75, label: "75%" },
  { value: 0.9, label: "90%" }
];

interface AdvancedFilters {
  person: string;
  group: string;
  chat: "" | "group" | "private";
  range: RangeFilter;
  direction: "" | "up" | "down" | "changed" | "none";
  // 多选项记的是「取消了哪些」：默认全选，取消哪个就不看哪个，全取消就一条都不看。
  // 记取消的而不是选中的，栏目表晚一步从接口回来也不影响「默认全选」。
  excludedStatuses: RelationshipEvaluationStatus[];
  excludedPortraitFields: string[];
  portraitSource: "" | "stated" | "inferred";
  minConfidence: number;
  model: string;
}

function emptyAdvanced(): AdvancedFilters {
  return { person: "", group: "", chat: "", range: 0, direction: "", excludedStatuses: [], excludedPortraitFields: [], portraitSource: "", minConfidence: 0, model: "" };
}

// 数的是生效了几项，按钮上显示「高级筛选（N）」。
function countActive(filters: AdvancedFilters): number {
  return [
    filters.person.trim() !== "",
    filters.group.trim() !== "",
    filters.chat !== "",
    filters.range !== 0,
    filters.direction !== "",
    filters.excludedStatuses.length > 0,
    filters.excludedPortraitFields.length > 0,
    filters.portraitSource !== "",
    filters.minConfidence > 0,
    filters.model.trim() !== ""
  ].filter(Boolean).length;
}

function toggle<T>(list: T[], value: T): void {
  const index = list.indexOf(value);
  if (index >= 0) list.splice(index, 1);
  else list.push(value);
}

const searchFilter = ref("");
const advancedOpen = ref(false);
// applied 是正在生效的条件；draft 是弹窗里正在改的那份，点「应用」才拷回去。
const applied = reactive<AdvancedFilters>(emptyAdvanced());
const draft = reactive<AdvancedFilters>(emptyAdvanced());
const portraitFields = ref<{ field: string; label: string }[]>([]);
const advancedCount = computed(() => countActive(applied));
const filtersActive = computed(() => kindFilter.value !== "all" || searchFilter.value.trim() !== "" || advancedCount.value > 0);

// 「今天」从本地零点算，其余按整天往前推。
function rangeSince(days: RangeFilter): number {
  if (days === 0) return 0;
  const start = new Date();
  start.setHours(0, 0, 0, 0);
  start.setDate(start.getDate() - (days - 1));
  return Math.floor(start.getTime() / 1000);
}
// 从人员详情跳过来时只看这一个人。
const userFilter = ref(typeof window === "undefined" ? "" : viewQuery().get("user_id") ?? "");

function query(beforeID = 0): RelationshipEvaluationsQuery {
  const kind = kindFilter.value;
  return {
    profile: botScope.value,
    userID: userFilter.value,
    search: searchFilter.value.trim(),
    person: applied.person.trim(),
    groupID: applied.group.trim(),
    chat: applied.chat,
    since: rangeSince(applied.range),
    // 顶上「好感度变化」一档就是「分数有变化」；弹窗里选了更具体的方向时以弹窗为准。
    direction: applied.direction || (kind === "favorability" ? "changed" : ""),
    statuses: selectedStatuses(kind),
    portraitOnly: kind === "portrait",
    portraitFields: applied.excludedPortraitFields.length > 0
      ? portraitFields.value.map((field) => field.field).filter((field) => !applied.excludedPortraitFields.includes(field))
      : undefined,
    portraitSource: applied.portraitSource,
    minConfidence: applied.minConfidence,
    model: applied.model.trim(),
    beforeID,
    limit: PAGE_SIZE
  };
}

// 结果条件由顶上一档和弹窗里的取消项叠加：没取消过、也不在「评估失败」档时不传（不限）；
// 否则传剩下还选着的，可能是空列表（一个都不要）。
function selectedStatuses(kind: KindFilter): RelationshipEvaluationStatus[] | undefined {
  if (kind !== "failed" && applied.excludedStatuses.length === 0) return undefined;
  return STATUS_OPTIONS.map((option) => option.value).filter(
    (value) => (kind !== "failed" || FAILED_STATUSES.includes(value)) && !applied.excludedStatuses.includes(value)
  );
}

function copyFilters(target: AdvancedFilters, source: AdvancedFilters): void {
  Object.assign(target, {
    ...source,
    excludedStatuses: [...source.excludedStatuses],
    excludedPortraitFields: [...source.excludedPortraitFields]
  });
}

function openAdvanced(): void {
  copyFilters(draft, applied);
  advancedOpen.value = true;
}

// 所有条件一次性生效，只查一次；没改就不查。
function applyAdvanced(): void {
  const changed = JSON.stringify(draft) !== JSON.stringify(applied);
  copyFilters(applied, draft);
  advancedOpen.value = false;
  if (changed) void reload();
}

let loadSeq = 0;

async function reload(): Promise<void> {
  const seq = ++loadSeq;
  loading.value = true;
  nextBeforeID.value = 0;
  try {
    const response = await listRelationshipEvaluations(query());
    if (seq !== loadSeq) return;
    evaluations.value = response.evaluations;
    nextBeforeID.value = response.next_before_id ?? 0;
    if (response.portrait_fields?.length) portraitFields.value = response.portrait_fields;
  } catch (error) {
    if (seq !== loadSeq) return;
    toastError(error instanceof Error ? error.message : "加载好感与画像失败");
  } finally {
    if (seq === loadSeq) loading.value = false;
  }
}

async function loadMore(): Promise<void> {
  if (!nextBeforeID.value || loadingMore.value) return;
  const seq = loadSeq;
  loadingMore.value = true;
  try {
    const response = await listRelationshipEvaluations(query(nextBeforeID.value));
    if (seq !== loadSeq) return;
    evaluations.value = [...evaluations.value, ...response.evaluations];
    nextBeforeID.value = response.next_before_id ?? 0;
  } catch (error) {
    if (seq !== loadSeq) return;
    toastError(error instanceof Error ? error.message : "加载更早的记录失败");
  } finally {
    if (seq === loadSeq) loadingMore.value = false;
  }
}

function clearUserFilter(): void {
  userFilter.value = "";
  navigate("favorability");
  void reload();
}

function openUser(item: RelationshipEvaluation): void {
  navigate("users", { user: item.user_id, profile: item.bot_profile_id ?? "" });
}

function personLabel(item: RelationshipEvaluation): string {
  const name = (item.sender_name ?? "").trim();
  return name && name !== item.user_id ? `${name}（${item.user_id}）` : item.user_id;
}

function signed(value: number): string {
  return value > 0 ? `+${value}` : String(value);
}

function statusLabel(item: RelationshipEvaluation): string {
  switch (item.status) {
    case "changed":
      return signed(item.applied_delta);
    case "capped":
      return item.applied_delta === 0 ? "已到上限" : `${signed(item.applied_delta)}（到上限）`;
    case "unchanged":
      return item.portrait?.length ? "记下画像" : "不变";
    case "low_confidence":
      return "把握不够";
    case "failed":
      return "评估失败";
    case "skipped":
      return "排满跳过";
    default:
      return item.status;
  }
}

function statusClass(item: RelationshipEvaluation): string {
  switch (item.status) {
    case "changed":
      return item.applied_delta < 0 ? "err" : "ok";
    case "capped":
    case "low_confidence":
    case "skipped":
      return "warn";
    case "failed":
      return "err";
    case "unchanged":
      return item.portrait?.length ? "accent" : "";
    default:
      return "";
  }
}

// 排满跳过时根本没读档案，分数是空的，不显示。
function showScores(item: RelationshipEvaluation): boolean {
  return item.status !== "skipped";
}

// 置信度、模型原本给的幅度和用的模型放在最后一行，排查打分偏松偏紧时看。
function metaLine(item: RelationshipEvaluation): string {
  if (item.status === "skipped") return "";
  const parts: string[] = [];
  if (item.status !== "failed") {
    if (item.proposed_delta !== 0 && item.proposed_delta !== item.applied_delta) {
      parts.push(`模型给 ${signed(item.proposed_delta)}`);
    }
    parts.push(`置信度 ${Math.round(item.confidence * 100)}%`);
  }
  if (item.model) parts.push(item.model);
  return parts.join(" · ");
}

// 打字时不要每敲一个字就查一次：停手 300ms 再查。结果下拉和机器人切换立刻生效。
let typingTimer: number | undefined;
watch(searchFilter, () => {
  window.clearTimeout(typingTimer);
  typingTimer = window.setTimeout(() => void reload(), 300);
});
watch([kindFilter, botScope], () => void reload());
onBeforeUnmount(() => window.clearTimeout(typingTimer));

onMounted(() => {
  void reload();
});
</script>

<style scoped>
.evaluation-search {
  position: relative;
  flex: 1 1 200px;
  min-width: 0;
}

.evaluation-search-icon {
  position: absolute;
  top: 50%;
  left: 10px;
  color: var(--muted);
  transform: translateY(-50%);
  pointer-events: none;
}

.evaluation-search-input {
  width: 100%;
  padding-left: 30px;
}

/* 展开着或者有条件生效时高亮，收起后也看得出还有筛选挂着。 */
.advanced-toggle.active {
  border-color: var(--accent);
  color: var(--accent);
}

.evaluation-advanced {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 16px 18px;
}

@media (max-width: 640px) {
  .evaluation-advanced {
    grid-template-columns: 1fr;
  }
}

.evaluation-advanced .segmented button {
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
  color: var(--accent);
}

.chip-bulk {
  margin-left: 8px;
  padding: 0;
  border: none;
  background: none;
  color: var(--accent);
  font: inherit;
  font-size: 11.5px;
  font-weight: 400;
  cursor: pointer;
}

/* 重置靠左，和取消、应用分开：它清的是弹窗里的草稿，不是关掉弹窗。 */
.evaluation-reset {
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
