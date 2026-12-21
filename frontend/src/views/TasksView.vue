<!-- Copyright (c) 2025-now SuInk.
     Licensed under the Limited Redistribution License in the repository root. -->

<template>
  <div>
    <header class="view-header">
      <div class="view-title">
        <p>查看一次性提醒、事件触发、周期查询和仓库更新订阅的执行状态</p>
      </div>
      <div class="view-actions">
        <button class="btn" type="button" :disabled="loading" @click="load()">
          <RefreshCw :size="15" :class="{ spin: loading }" aria-hidden="true" />
          刷新
        </button>
      </div>
    </header>

    <div class="stack">
      <div class="stat-grid task-stats">
        <StatCard label="全部任务" :loading="initialLoading" :value="formatCompactNumber(tasks.length)" :foot="`${reminderCount} 个提醒 / ${eventTriggerCount} 个事件触发 / ${scheduleCount} 个周期查询 / ${repositoryWatchCount} 个仓库订阅 / ${rssWatchCount} 个 RSS 订阅`">
          <template #icon><ListTodo :size="14" aria-hidden="true" /></template>
        </StatCard>
        <StatCard label="运行中" :loading="initialLoading" :value="formatCompactNumber(activeCount)" :foot="pausedCount ? `${retryingCount} 个正在重试 / ${pausedCount} 个已暂停` : `${retryingCount} 个正在重试`">
          <template #icon><Clock3 :size="14" aria-hidden="true" /></template>
        </StatCard>
        <StatCard label="占用额度" :loading="initialLoading" :value="formatCompactNumber(quotaCount)" foot="已完成或取消后释放">
          <template #icon><Gauge :size="14" aria-hidden="true" /></template>
        </StatCard>
        <StatCard label="已结束" :loading="initialLoading" :value="formatCompactNumber(finishedCount)" :foot="`${usedCount} 个已执行 / ${cancelledCount} 个已取消 / ${expiredCount} 个已到期`">
          <template #icon><CircleCheck :size="14" aria-hidden="true" /></template>
        </StatCard>
      </div>

      <GoalPanel :goals="goals" @changed="load({ silent: true })" />

      <!-- 后台子任务（生成图片、文档 OCR 等）跑完即消失，不在提醒/订阅这套持久任务
           里，此前 WebUI 完全看不到。跑完之后的记录见事件页对应消息的「触发的后台任务」。 -->
      <section v-if="subagentTasks.length" class="panel" aria-label="运行中的后台任务">
        <header class="panel-header">
          <h2>运行中的后台任务</h2>
          <p class="muted">生成图片、文档识别这类临时任务，完成后从这里消失</p>
        </header>
        <ul class="subagent-list">
          <li v-for="task in subagentTasks" :key="task.id">
            <span class="subagent-name">{{ task.name || task.kind }}</span>
            <span class="badge warn">{{ subagentPhaseLabel(task.phase) }}</span>
            <span v-if="subagentProgress(task)" class="muted">{{ subagentProgress(task) }}</span>
            <span class="muted">已运行 {{ subagentElapsed(task) }}</span>
            <span class="muted mono">{{ task.id }}</span>
          </li>
        </ul>
      </section>

      <section class="task-filter-band" aria-label="任务筛选">
        <div class="task-filter-group">
          <span class="task-filter-label">类型</span>
          <div class="segmented task-segments" role="radiogroup" aria-label="按任务类型筛选">
            <button v-for="option in kindOptions" :key="option.value" type="button" role="radio" :aria-checked="kind === option.value" :class="{ active: kind === option.value }" @click="kind = option.value">
              {{ option.label }}
            </button>
          </div>
        </div>
        <div class="task-filter-group">
          <span class="task-filter-label">状态</span>
          <div class="segmented task-segments" role="radiogroup" aria-label="按任务状态筛选">
            <button v-for="option in statusOptions" :key="option.value" type="button" role="radio" :aria-checked="status === option.value" :class="{ active: status === option.value }" @click="status = option.value">
              {{ option.label }}
            </button>
          </div>
        </div>
        <label class="task-search">
          <Search :size="15" aria-hidden="true" />
          <input v-model="query" type="search" placeholder="搜索内容、用户或群号" />
        </label>
      </section>

      <section class="card task-list-card">
        <div class="card-header">
          <div class="cluster">
            <h2>任务明细</h2>
            <SkeletonBlock v-if="initialLoading" width="40px" height="21px" />
            <span v-else class="badge">{{ filteredTasks.length }} 条</span>
          </div>
          <span v-if="lastLoadedAt" class="muted task-updated">更新于 {{ formatClock(lastLoadedAt) }}</span>
        </div>

        <div v-if="filteredTasks.length > 0" class="task-list">
          <article v-for="task in filteredTasks" :key="task.id" class="task-row">
            <span class="task-kind-icon" :class="task.kind">
              <GitBranch v-if="task.kind === 'repository_watch'" :size="17" aria-hidden="true" />
              <Rss v-if="task.kind === 'rss_watch'" :size="17" aria-hidden="true" />
              <Repeat2 v-if="task.kind === 'schedule'" :size="17" aria-hidden="true" />
              <Bell v-if="task.kind === 'reminder'" :size="17" aria-hidden="true" />
              <Zap v-if="task.kind === 'event_trigger'" :size="17" aria-hidden="true" />
            </span>

            <div class="task-main">
              <div class="task-meta">
                <span class="badge">{{ taskKindLabel(task.kind) }}</span>
                <span class="badge" :class="statusTone(task.status)">{{ statusLabel(task.status) }}</span>
                <span v-if="task.platform" class="badge">{{ platformLabel(task.platform) }}</span>
                <span v-if="task.run_query" class="badge">到点执行</span>
                <span v-if="task.consumes_quota" class="badge warn">占用额度</span>
                <span class="mono muted">{{ task.id }}</span>
              </div>

              <p class="task-message">{{ task.message || "[无任务内容]" }}</p>

              <div v-if="task.kind === 'repository_watch' && task.repository" class="task-facts">
                <span>
                  <GitBranch :size="13" aria-hidden="true" />
                  仓库 <strong class="mono">{{ task.repository }}</strong>
                </span>
                <span v-if="task.repository_branch">
                  分支 <strong class="mono">{{ task.repository_branch }}</strong>
                </span>
                <span>
                  监控 {{ [task.watch_commits ? "Commit" : "", task.watch_pull_requests ? "PR" : "", task.watch_issues ? "Issue" : "", task.watch_releases ? "Release" : "", task.watch_stars ? "Star" : ""].filter(Boolean).join(" + ") }}
                </span>
                <span v-if="task.last_commit_sha">
                  Commit <strong class="mono">{{ task.last_commit_sha.slice(0, 8) }}</strong>
                </span>
                <span v-if="task.last_release_tag && task.last_release_tag !== '__none__'">
                  Release <strong class="mono">{{ task.last_release_tag }}</strong>
                </span>
                <span v-if="task.watch_stars">
                  Star <strong class="mono"><BigNumber :value="task.last_star_count ?? 0" /></strong>
                  <template v-if="task.star_notify_mode === 'milestone'"> · 里程碑 <strong>{{ (task.star_notify_milestones ?? []).join(" / ") }}</strong></template>
                  <template v-else> · 增长阈值 <strong>{{ task.star_notify_threshold || 1 }}</strong></template>
                </span>
              </div>

              <div v-if="task.kind === 'rss_watch'" class="task-facts">
                <span v-for="source in rssSources(task)" :key="source.feed_url" style="overflow-wrap: anywhere; max-width: 100%"><Rss :size="13" aria-hidden="true" />来源 <strong>{{ rssSourceLabel(source) }}</strong></span>
                <span v-if="task.last_feed_item_id">游标 <strong class="mono">{{ task.last_feed_item_id.slice(0, 28) }}</strong></span>
                <a v-if="task.feed_url" :href="task.feed_url" target="_blank" rel="noreferrer">打开 Feed</a>
              </div>
              <p v-if="task.kind === 'rss_watch' && task.feed_judge_prompt" class="task-message">判断规则：{{ task.feed_judge_prompt }}</p>
              <p v-if="task.kind === 'schedule' && task.check_command" class="task-message">前置检查：<code class="task-check-command">{{ task.check_command }}</code></p>

              <div v-if="task.kind === 'event_trigger'" class="task-facts">
                <span style="overflow-wrap: anywhere; max-width: 100%"><Zap :size="13" aria-hidden="true" />条件 <strong>{{ task.trigger || "—" }}</strong></span>
                <span>动作 <strong>{{ task.trigger_action === "agent" ? "按指令执行" : "发送提醒" }}</strong></span>
                <span>已触发 <strong>{{ task.trigger_fire_count ?? 0 }}</strong> 次</span>
                <span v-if="validTimestamp(task.trigger_expires_at)"><CalendarClock :size="13" aria-hidden="true" />{{ task.status === "expired" ? "到期于" : "有效至" }} {{ formatTime(task.trigger_expires_at) }}</span>
              </div>

              <div class="task-facts">
                <span v-if="task.kind !== 'repository_watch' && task.kind !== 'rss_watch'">
                  <UserRound :size="13" aria-hidden="true" />
                  {{ task.kind === "event_trigger" ? "设置者" : "用户" }} <strong class="mono">{{ task.owner_id || task.user_id || "—" }}</strong>
                </span>
                <template v-else-if="task.kind === 'rss_watch'"><SubscriptionDestination v-for="(target, index) in task.notification_targets?.length ? task.notification_targets : [{ platform: task.platform, profile_id: task.profile_id, group_id: task.group_id, user_id: task.user_id }]" :key="index" :platform="target.platform" :profile-id="target.profile_id" :group-id="target.group_id" :user-id="target.user_id" /></template>
                <span v-else-if="task.user_id && !task.group_id">
                  <UserRound :size="13" aria-hidden="true" />
                  私聊对象 <strong class="mono">{{ task.user_id }}</strong>
                </span>
                <span v-if="task.group_id && task.kind !== 'rss_watch'">
                  <UsersRound :size="13" aria-hidden="true" />
                  群 <strong class="mono">{{ task.group_id }}</strong>
                </span>
                <span v-if="task.kind !== 'reminder' && task.kind !== 'event_trigger' && task.interval_seconds">
                  <Repeat2 :size="13" aria-hidden="true" />
                  {{ task.schedule_rule || `每 ${formatInterval(task.interval_seconds, task.interval_months)}` }}
                </span>
                <span v-if="nextRunLabel(task)">
                  <CalendarClock :size="13" aria-hidden="true" />
                  {{ nextRunLabel(task) }}
                </span>
                <span v-if="validTimestamp(task.last_run_at)">
                  <History :size="13" aria-hidden="true" />
                  {{ task.kind === "event_trigger" ? "最近触发" : "最近执行" }} {{ formatTime(task.last_run_at) }}
                </span>
                <span v-if="validTimestamp(task.cancelled_at)">
                  <CircleX :size="13" aria-hidden="true" />
                  取消于 {{ formatTime(task.cancelled_at) }}
                </span>
                <span>
                  <Plus :size="13" aria-hidden="true" />
                  创建于 {{ formatTime(task.created_at) }}
                </span>
              </div>

              <div v-if="task.status === 'paused'" class="task-notice warn">
                <CirclePause :size="14" aria-hidden="true" />
                <span class="task-notice-message">已暂停{{ task.pause_reason ? `：${task.pause_reason}` : "" }}<template v-if="validTimestamp(task.paused_at)">（{{ formatTime(task.paused_at) }}）</template></span>
              </div>
              <div v-if="task.pending_delivery" class="task-notice warn">
                <LoaderCircle :size="14" class="spin" aria-hidden="true" />
                已生成结果，正在等待投递<span v-if="validTimestamp(task.pending_since)">，始于 {{ formatTime(task.pending_since) }}</span>
              </div>
              <div v-if="task.last_error" class="task-notice err">
                <TriangleAlert :size="14" aria-hidden="true" />
                <span class="task-notice-message">{{ task.last_error }}</span>
                <span v-if="task.consecutive_failures">连续失败 {{ task.consecutive_failures }} 次</span>
                <button
                  v-if="showRepositorySettingsGuide(task)"
                  class="btn small task-notice-action"
                  type="button"
                  @click="openRepositoryWatchSettings"
                >
                  <SlidersHorizontal :size="14" aria-hidden="true" />
                  配置 Token
                </button>
              </div>
              <!-- 周期查询在聊天里创建；这里能改前置检查命令，也能恢复因凭证失效自动暂停的任务。 -->
              <div v-if="task.kind === 'schedule' && task.status !== 'cancelled'" class="cluster">
                <button v-if="task.status === 'paused'" class="btn small primary" type="button" :disabled="busyID === task.id" @click="resumeTask(task)">
                  <Play :size="14" aria-hidden="true" />
                  恢复
                </button>
                <button class="btn small" type="button" :disabled="busyID === task.id" @click="openCheckEditor(task)">
                  <SquareTerminal :size="14" aria-hidden="true" />
                  {{ task.check_command ? "改前置检查" : "加前置检查" }}
                </button>
              </div>
              <!-- 事件触发只能在聊天里创建，条件要从对话里理解出来；这里负责看和收。 -->
              <div v-if="task.kind === 'event_trigger'" class="cluster">
                <button v-if="task.status === 'active' || task.status === 'retrying'" class="btn small" type="button" :disabled="busyID === task.id" @click="cancelTrigger(task)">
                  <CircleX :size="14" aria-hidden="true" />
                  停止
                </button>
                <button class="btn small danger" type="button" :disabled="busyID === task.id" @click="removeTrigger(task)">
                  <Trash2 :size="14" aria-hidden="true" />
                  删除
                </button>
              </div>
            </div>
          </article>
        </div>

        <LoadingSkeleton v-else-if="initialLoading || loading" kind="tasks" :count="4" label="正在加载任务" />
        <EmptyState v-else :title="tasks.length === 0 ? '还没有提醒或订阅' : '没有匹配的任务'" :hint="tasks.length === 0 ? '仓库订阅可在插件设置中创建，聊天中的提醒、事件触发和周期查询也会显示在这里' : '调整类型、状态或搜索条件'">
          <template #icon><CalendarClock :size="20" aria-hidden="true" /></template>
        </EmptyState>
      </section>

    </div>

    <Modal v-if="checkEditing" :title="`前置检查 · ${checkEditing.id}`" wide initial-focus="textarea" @close="closeCheckEditor">
      <form class="stack" @submit.prevent="saveCheckCommand">
        <p class="hint">每次到点先在这个会话的工作区容器里跑这条 bash 命令，不调模型：退出码 0 才叫模型执行任务，命令输出会附给模型；退出码 1 表示这轮没事可做，静默跳过、不算失败；其他退出码或超过 30 秒算失败，照常重试和告警。接口或鉴权出错请用 1 以外的退出码退出（curl 加 -f）。</p>
        <label class="field">
          命令
          <textarea v-model="checkDraft" class="textarea task-check-input" rows="5" spellcheck="false" :disabled="checkSaving" placeholder="curl -sf https://example.com/api/state | jq -e '.turn == &quot;b&quot;'"></textarea>
          <span class="hint">留空保存即清除。保存后失败计数清零，因凭证失效暂停的任务一并恢复。需要机器人开着工作区容器且这台机器能用 Docker。</span>
        </label>
      </form>
      <template #footer>
        <button class="btn" type="button" :disabled="checkSaving" @click="closeCheckEditor">取消</button>
        <button class="btn primary" type="button" :disabled="checkSaving" @click="saveCheckCommand">
          <Save :size="15" aria-hidden="true" />
          {{ checkSaving ? "保存中…" : "保存" }}
        </button>
      </template>
    </Modal>
  </div>
</template>

<script setup lang="ts">
import { computed, onActivated, onBeforeUnmount, onDeactivated, onMounted, ref, watch } from "vue";
import BigNumber from "../components/BigNumber.vue";
import { botScope, matchesBotScope } from "../lib/bot-scope";
import {
  Bell,
  CalendarClock,
  CircleCheck,
  CirclePause,
  CircleX,
  Clock3,
  Gauge,
  GitBranch,
  History,
  ListTodo,
  LoaderCircle,
  Play,
  Plus,
  RefreshCw,
  Repeat2,
  Rss,
  Save,
  Search,
  SlidersHorizontal,
  SquareTerminal,
  Trash2,
  TriangleAlert,
  UserRound,
  UsersRound,
  Zap
} from "@lucide/vue";
import {
  cancelEventTrigger,
  deleteEventTrigger,
  getAssistantGoals,
  getAssistantTasks,
  getBotStatus,
  resumeSchedule,
  updateScheduleCheckCommand,
  type AssistantGoal,
  type AssistantTask,
  type AssistantTaskKind,
  type AssistantTaskStatus,
  type SubagentTask
} from "../api";
import { formatClock, formatCompactNumber, formatTime } from "../lib/format";
import { navigate } from "../router";
import { askConfirm } from "../lib/confirm";
import GoalPanel from "../components/GoalPanel.vue";
import { toastError, toastSuccess } from "../lib/toast";
import EmptyState from "../components/EmptyState.vue";
import Modal from "../components/Modal.vue";
import LoadingSkeleton from "../components/LoadingSkeleton.vue";
import SkeletonBlock from "../components/SkeletonBlock.vue";
import StatCard from "../components/StatCard.vue";
import SubscriptionDestination from "../components/SubscriptionDestination.vue";
import { rssSources, rssSourceLabel } from "../lib/rss-display";

type KindFilter = "all" | AssistantTaskKind;
type StatusFilter = "all" | AssistantTaskStatus;

const kindOptions: Array<{ value: KindFilter; label: string }> = [
  { value: "all", label: "全部" },
  { value: "reminder", label: "一次性提醒" },
  { value: "event_trigger", label: "事件触发" },
  { value: "schedule", label: "周期查询" },
  { value: "repository_watch", label: "仓库订阅" },
  { value: "rss_watch", label: "RSS 订阅" }
];
const statusOptions: Array<{ value: StatusFilter; label: string }> = [
  { value: "all", label: "全部" },
  { value: "active", label: "运行中" },
  { value: "retrying", label: "重试中" },
  { value: "paused", label: "已暂停" },
  { value: "used", label: "已执行" },
  { value: "cancelled", label: "已取消" },
  { value: "expired", label: "已到期" }
];

const tasks = ref<AssistantTask[]>([]);

// 换了机器人重新拉一次，顺带把运行状态也刷新到最新。
watch(botScope, () => {
  void load();
});
const kind = ref<KindFilter>("all");
const status = ref<StatusFilter>("all");
const query = ref("");
const loading = ref(false);
const initialLoading = ref(true);
const lastLoadedAt = ref<string | null>(null);
let refreshTimer: number | undefined;

const subagentTasks = ref<SubagentTask[]>([]);
const goals = ref<AssistantGoal[]>([]);

const reminderCount = computed(() => tasks.value.filter((task) => task.kind === "reminder").length);
const eventTriggerCount = computed(() => tasks.value.filter((task) => task.kind === "event_trigger").length);
const scheduleCount = computed(() => tasks.value.filter((task) => task.kind === "schedule").length);
const repositoryWatchCount = computed(() => tasks.value.filter((task) => task.kind === "repository_watch").length);
const rssWatchCount = computed(() => tasks.value.filter((task) => task.kind === "rss_watch").length);
const activeCount = computed(() => tasks.value.filter((task) => task.status === "active" || task.status === "retrying").length);
const retryingCount = computed(() => tasks.value.filter((task) => task.status === "retrying").length);
const pausedCount = computed(() => tasks.value.filter((task) => task.status === "paused").length);
const quotaCount = computed(() => tasks.value.filter((task) => task.consumes_quota).length);
const usedCount = computed(() => tasks.value.filter((task) => task.status === "used").length);
const cancelledCount = computed(() => tasks.value.filter((task) => task.status === "cancelled").length);
const expiredCount = computed(() => tasks.value.filter((task) => task.status === "expired").length);
const finishedCount = computed(() => usedCount.value + cancelledCount.value + expiredCount.value);
const busyID = ref("");
const checkEditing = ref<AssistantTask | null>(null);
const checkDraft = ref("");
const checkSaving = ref(false);

function subagentPhaseLabel(phase: string): string {
  switch (phase) {
    case "queued":
      return "排队中";
    case "running":
      return "进行中";
    default:
      return phase || "进行中";
  }
}

function subagentProgress(task: SubagentTask): string {
  if (!task.total || task.total <= 1) return "";
  return `${task.completed || 0}/${task.total}`;
}

function subagentElapsed(task: SubagentTask): string {
  const started = Date.parse(task.started_at);
  if (Number.isNaN(started)) return "—";
  const seconds = Math.max(0, Math.round((Date.now() - started) / 1000));
  if (seconds < 60) return `${seconds} 秒`;
  const minutes = Math.floor(seconds / 60);
  if (minutes < 60) return `${minutes} 分 ${seconds % 60} 秒`;
  return `${Math.floor(minutes / 60)} 小时 ${minutes % 60} 分`;
}

const filteredTasks = computed(() => {
  const keyword = query.value.trim().toLowerCase();
  return tasks.value.filter((task) => {
    if (kind.value !== "all" && task.kind !== kind.value) return false;
    if (status.value !== "all" && task.status !== status.value) return false;
    if (!keyword) return true;
    return [task.id, task.message, task.check_command, task.repository, task.repository_branch, task.feed_url, task.feed_handle, task.feed_judge_prompt, task.trigger, task.owner_id, task.user_id, task.group_id, task.platform, task.profile_id]
      .filter((value): value is string => Boolean(value))
      .some((value) => value.toLowerCase().includes(keyword));
  });
});

async function load(opts?: { silent?: boolean }): Promise<void> {
  const silent = Boolean(opts?.silent);
  if (loading.value) return;
  if (!silent) loading.value = true;
  try {
    // 两个数据源：持久任务来自 /api/assistant/tasks，运行中的后台子任务只存在于
    // 运行时状态里。后者拿不到不该拖垮整页。
    // 目标同样只在运行时里，拿不到也不拖垮整页。
    const [response, status, goalResponse] = await Promise.all([
      getAssistantTasks(),
      getBotStatus().catch(() => null),
      getAssistantGoals().catch(() => null)
    ]);
    // 任务接口一次返回全部，按当前机器人作用域在前端筛：没有分页，不会漏。
    tasks.value = response.items.filter((task) => (matchesBotScope(task.profile_id) || task.notification_targets?.some(target => matchesBotScope(target.profile_id))));
    subagentTasks.value = status?.subagent_tasks ?? [];
    goals.value = (goalResponse?.items ?? []).filter((goal) => matchesBotScope(goal.profile_id));
    lastLoadedAt.value = new Date().toISOString();
  } catch (error) {
    if (!silent) {
      toastError(error instanceof Error ? error.message : "任务加载失败");
    }
  } finally {
    initialLoading.value = false;
    if (!silent) loading.value = false;
  }
}

function startPolling(): void {
  stopPolling();
  refreshTimer = window.setInterval(() => void load({ silent: true }), 15_000);
}

function stopPolling(): void {
  if (refreshTimer !== undefined) {
    window.clearInterval(refreshTimer);
    refreshTimer = undefined;
  }
}

function statusLabel(value: AssistantTaskStatus): string {
  return { active: "运行中", retrying: "重试中", paused: "已暂停", used: "已执行", cancelled: "已取消", expired: "已到期" }[value] ?? value;
}

function taskKindLabel(value: AssistantTaskKind): string {
  if (value === "repository_watch") return "仓库更新订阅";
  if (value === "rss_watch") return "RSS 条件订阅";
  if (value === "schedule") return "周期查询";
  if (value === "event_trigger") return "事件触发";
  return "一次性提醒";
}

function statusTone(value: AssistantTaskStatus): string {
  if (value === "active") return "ok";
  if (value === "retrying" || value === "paused") return "warn";
  if (value === "cancelled") return "err";
  return "";
}

function platformLabel(platform: string): string {
  if (platform === "telegram") return "Telegram";
  if (["onebot-v11", "onebot", "lagrange", "go-cqhttp"].includes(platform)) return "OneBot v11";
  return platform;
}

function validTimestamp(value?: string): boolean {
  if (!value) return false;
  const parsed = new Date(value);
  return !Number.isNaN(parsed.getTime()) && parsed.getFullYear() >= 2000;
}

function nextRunLabel(task: AssistantTask): string {
  if ((task.status !== "active" && task.status !== "retrying") || !validTimestamp(task.trigger_at)) return "";
  return `${task.status === "retrying" ? "下次重试" : "下次执行"} ${formatTime(task.trigger_at)}`;
}

function formatInterval(seconds: number, months?: number): string {
  if (months && months > 0) return months % 12 === 0 ? `${months / 12} 年` : `${months} 个月`;
  if (seconds % 604800 === 0) return `${seconds / 604800} 周`;
  if (seconds % 86400 === 0) return `${seconds / 86400} 天`;
  if (seconds % 3600 === 0) return `${seconds / 3600} 小时`;
  if (seconds % 60 === 0) return `${seconds / 60} 分钟`;
  return `${seconds} 秒`;
}

function openCheckEditor(task: AssistantTask): void {
  checkEditing.value = task;
  checkDraft.value = task.check_command ?? "";
}

function closeCheckEditor(): void {
  if (checkSaving.value) return;
  checkEditing.value = null;
}

async function saveCheckCommand(): Promise<void> {
  const task = checkEditing.value;
  if (!task || checkSaving.value) return;
  checkSaving.value = true;
  try {
    const command = checkDraft.value.trim();
    await updateScheduleCheckCommand(task.id, command);
    toastSuccess(command ? "前置检查已保存" : "前置检查已清除");
    checkEditing.value = null;
    await load();
  } catch (error) {
    toastError(error instanceof Error ? error.message : "保存失败");
  } finally {
    checkSaving.value = false;
  }
}

async function resumeTask(task: AssistantTask): Promise<void> {
  if (!(await askConfirm({ title: "恢复周期查询", message: `确认凭证已经修好，恢复「${task.message}」？失败计数会清零，按原周期继续执行。`, confirmLabel: "恢复" }))) return;
  busyID.value = task.id;
  try {
    await resumeSchedule(task.id);
    toastSuccess("周期查询已恢复");
    await load();
  } catch (error) {
    toastError(error instanceof Error ? error.message : "恢复失败");
  } finally {
    busyID.value = "";
  }
}

async function cancelTrigger(task: AssistantTask): Promise<void> {
  if (!(await askConfirm({ title: "停止触发任务", message: `停止「${task.message}」这个触发任务？记录会保留。`, confirmLabel: "停止", danger: true }))) return;
  busyID.value = task.id;
  try {
    await cancelEventTrigger(task.id);
    toastSuccess("触发任务已停止");
    await load();
  } catch (error) {
    toastError(error instanceof Error ? error.message : "停止失败");
  } finally {
    busyID.value = "";
  }
}

async function removeTrigger(task: AssistantTask): Promise<void> {
  if (!(await askConfirm({ title: "删除触发任务", message: `永久删除「${task.message}」这个触发任务的记录？`, confirmLabel: "删除", danger: true }))) return;
  busyID.value = task.id;
  try {
    await deleteEventTrigger(task.id);
    toastSuccess("触发任务已删除");
    await load();
  } catch (error) {
    toastError(error instanceof Error ? error.message : "删除失败");
  } finally {
    busyID.value = "";
  }
}

function showRepositorySettingsGuide(task: AssistantTask): boolean {
  return task.kind === "repository_watch" && /GitHub|Token|请求额度|限流/i.test(task.last_error ?? "");
}

function openRepositoryWatchSettings(): void {
  navigate("plugins", { settings: "official.repository-watch" });
}

onMounted(() => {
  void load();
  startPolling();
});

onActivated(() => {
  startPolling();
});

onDeactivated(() => {
  stopPolling();
});

onBeforeUnmount(() => {
  stopPolling();
});
</script>
