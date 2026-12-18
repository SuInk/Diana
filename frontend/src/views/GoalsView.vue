<!-- Copyright (c) 2025-now SuInk.
     Licensed under the Limited Redistribution License in the repository root. -->

<!-- 记录页的「目标」一档：每个 /goal 目标的完整经过，做完的也在。/goal 是斜杠指令，
     不进入站事件，事件明细里看不到它，这里单独列。 -->
<template>
  <div class="goals-view">
    <Teleport v-if="actionsHost" :to="actionsHost">
      <button class="btn" type="button" :disabled="loading" @click="load()">
        <RefreshCw :size="15" :class="{ spin: loading }" aria-hidden="true" />刷新
      </button>
    </Teleport>

    <div class="goals-filter">
      <div class="segmented" role="radiogroup" aria-label="按状态筛选目标">
        <button v-for="option in filterOptions" :key="option.value" type="button" role="radio" :aria-checked="filter === option.value" :class="{ active: filter === option.value }" @click="filter = option.value">
          {{ option.label }}<span class="goals-count">{{ countFor(option.value) }}</span>
        </button>
      </div>
      <label class="goals-search">
        <Search :size="15" aria-hidden="true" />
        <input v-model="query" type="search" placeholder="搜索目标、结果或群号" />
      </label>
    </div>

    <LoadingSkeleton v-if="initialLoading" kind="logs" :count="3" label="正在加载目标" />
    <EmptyState v-else-if="!visible.length" :title="goals.length ? '没有符合条件的目标' : '还没有目标'" :hint="goals.length ? '换个筛选条件试试。' : '在聊天里发 /goal <目标>，机器人会在后台一轮轮做到完成，经过都记在这里。'" />
    <div v-else class="goals-list">
      <GoalCard v-for="goal in visible" :key="goal.id" :goal="goal" @changed="load({ silent: true })" />
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed, inject, onBeforeUnmount, onMounted, ref } from "vue";
import { RefreshCw, Search } from "@lucide/vue";
import GoalCard from "../components/GoalCard.vue";
import EmptyState from "../components/EmptyState.vue";
import LoadingSkeleton from "../components/LoadingSkeleton.vue";
import { getAssistantGoalHistory, type AssistantGoal } from "../api";
import { matchesBotScope } from "../lib/bot-scope";
import { recordsActionsHost } from "../lib/records-actions";
import { toastError } from "../lib/toast";

type Filter = "all" | "active" | "completed" | "stopped";

const actionsHost = inject(recordsActionsHost, ref<HTMLElement | null>(null));
const goals = ref<AssistantGoal[]>([]);
const loading = ref(false);
const initialLoading = ref(true);
const filter = ref<Filter>("all");
const query = ref("");
let timer: number | undefined;

const filterOptions: { value: Filter; label: string }[] = [
  { value: "all", label: "全部" },
  { value: "active", label: "进行中" },
  { value: "completed", label: "已完成" },
  { value: "stopped", label: "未完成就停了" }
];

function matches(goal: AssistantGoal, value: Filter): boolean {
  if (value === "active") return !goal.finished;
  if (value === "completed") return goal.phase === "completed";
  if (value === "stopped") return goal.finished && goal.phase !== "completed";
  return true;
}

function countFor(value: Filter): number {
  return goals.value.filter((goal) => matches(goal, value)).length;
}

const visible = computed(() => {
  const keyword = query.value.trim().toLowerCase();
  return goals.value.filter((goal) => matches(goal, filter.value) && (!keyword || [goal.goal, goal.result, goal.group_id, goal.sender_name, goal.id]
    .some((field) => field?.toLowerCase().includes(keyword))));
});

async function load(opts?: { silent?: boolean }): Promise<void> {
  if (loading.value) return;
  if (!opts?.silent) loading.value = true;
  try {
    const response = await getAssistantGoalHistory();
    goals.value = response.items.filter((goal) => matchesBotScope(goal.profile_id));
  } catch (error) {
    if (!opts?.silent) toastError(error instanceof Error ? error.message : "目标加载失败");
  } finally {
    loading.value = false;
    initialLoading.value = false;
  }
}

onMounted(() => {
  void load();
  // 有在跑的目标时它的轮次和记录一直在变，隔一会儿刷一次。
  timer = window.setInterval(() => {
    if (goals.value.some((goal) => !goal.finished)) void load({ silent: true });
  }, 15_000);
});
onBeforeUnmount(() => window.clearInterval(timer));
</script>

<style scoped>
.goals-view { display: grid; gap: 16px; }
.goals-filter { display: flex; flex-wrap: wrap; align-items: center; justify-content: space-between; gap: 12px; }
.goals-count { margin-left: 6px; color: var(--muted); font-size: 11.5px; }
.goals-search { display: inline-flex; align-items: center; gap: 8px; padding: 6px 10px; border: 1px solid var(--border); border-radius: 10px; color: var(--muted); }
.goals-search input { border: 0; outline: 0; background: transparent; color: var(--text); min-width: 200px; }
.goals-list { display: grid; gap: 12px; }
</style>
