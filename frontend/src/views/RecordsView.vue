<!-- Copyright (c) 2025-now SuInk.
     Licensed under the Limited Redistribution License in the repository root. -->

<!--
  事件和日志本来就是同一件事的两面：出了问题先看这条消息怎么处理的，再看那一刻
  运行时报了什么。分成两个侧边栏入口，等于让人在「查一次故障」的过程中来回换页，
  也把 11 个平级入口撑得更长。这里合成一页多档，每档保留自己的地址：#/events、
  #/logs、#/favorability 各自直达对应的一档，插件页「查看执行日志」这类深链不受影响。
-->
<template>
  <div class="records-view">
    <!-- 页级动作（刷新、回补）由当前这一档自己 teleport 进右边那个位置：它们不是
         筛选条件，挤在筛选行里既会被挤到第二行，也让人以为改的是筛选结果。 -->
    <div class="records-head">
    <div class="segmented records-tabs" role="tablist" aria-label="运行记录类型">
      <button
        v-for="tab in tabs"
        :key="tab.id"
        type="button"
        role="tab"
        :aria-selected="active === tab.id"
        :class="{ active: active === tab.id }"
        @click="select(tab.id)"
      >
        <component :is="tab.icon" :size="15" aria-hidden="true" />
        {{ tab.label }}
      </button>
    </div>
      <div ref="actionsHost" class="records-actions"></div>
    </div>

    <EventsView v-if="active === 'events'" />
    <LogsView v-else-if="active === 'logs'" />
    <FavorabilityView v-else-if="active === 'favorability'" />
    <LedgerView v-else />
  </div>
</template>

<script setup lang="ts">
import { computed, provide, ref } from "vue";
import { Activity, BookOpenCheck, FileClock, Heart } from "@lucide/vue";
import { currentView, navigate, type ViewID } from "../router";
import { recordsActionsHost } from "../lib/records-actions";
import EventsView from "./EventsView.vue";
import LogsView from "./LogsView.vue";
import FavorabilityView from "./FavorabilityView.vue";
import LedgerView from "./LedgerView.vue";

// 各档把自己的页级动作 teleport 到这里：动作属于哪一档只有那一档自己知道，
// 但位置该是固定的，不能一会儿在页头、一会儿在卡片里。
const actionsHost = ref<HTMLElement | null>(null);
provide(recordsActionsHost, actionsHost);

const tabs = [
  { id: "events" as ViewID, label: "事件明细", icon: Activity },
  { id: "logs" as ViewID, label: "运行日志", icon: FileClock },
  { id: "favorability" as ViewID, label: "好感与画像", icon: Heart },
  { id: "ledger" as ViewID, label: "记忆账本", icon: BookOpenCheck }
];

// 当前档位直接读路由，不另存一份状态：浏览器前进后退、深链和侧边栏跳转都只有
// 这一个来源，不会出现「地址是日志、显示的是事件」。
const active = computed<ViewID>(() =>
  currentView.value === "logs" || currentView.value === "favorability" || currentView.value === "ledger"
    ? currentView.value
    : "events"
);

function select(view: ViewID): void {
  if (active.value !== view) {
    navigate(view);
  }
}
</script>

<style scoped>
.records-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  flex-wrap: wrap;
  margin-bottom: 16px;
}

.records-actions {
  display: flex;
  align-items: center;
  gap: 8px;
  margin-left: auto;
}

.records-tabs button {
  display: inline-flex;
  align-items: center;
  gap: 6px;
}
</style>
