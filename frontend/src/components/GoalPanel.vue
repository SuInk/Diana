<!-- Copyright (c) 2025-now SuInk.
     Licensed under the Limited Redistribution License in the repository root. -->

<!-- 任务页上的进行中目标；做完的和更早的在记录页「目标」一档。 -->
<template>
  <section v-if="active.length" class="panel goal-panel" aria-label="进行中的目标">
    <header class="panel-header goal-panel-header">
      <div>
        <h2>进行中的目标</h2>
        <p class="muted">聊天里用 /goal 设的长任务，在后台一轮轮做到完成</p>
      </div>
      <button class="btn" type="button" @click="navigate('goals')">
        <History :size="15" aria-hidden="true" />全部目标记录
      </button>
    </header>
    <div class="goal-panel-list">
      <GoalCard v-for="goal in active" :key="goal.id" :goal="goal" @changed="emit('changed')" />
    </div>
  </section>
</template>

<script setup lang="ts">
import { computed } from "vue";
import { History } from "@lucide/vue";
import GoalCard from "./GoalCard.vue";
import { navigate } from "../router";
import type { AssistantGoal } from "../api";

const props = defineProps<{ goals: AssistantGoal[] }>();
const emit = defineEmits<{ changed: [] }>();
const active = computed(() => props.goals.filter((goal) => !goal.finished));
</script>

<style scoped>
.goal-panel-header { display: flex; align-items: flex-start; justify-content: space-between; gap: 12px; }
.goal-panel-header h2 { margin: 0; }
.goal-panel-list { display: grid; gap: 12px; }
</style>
