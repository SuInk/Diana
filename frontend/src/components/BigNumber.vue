<!-- Copyright (c) 2025-now SuInk.
     Licensed under the Limited Redistribution License in the repository root. -->

<template>
  <span :title="compact === exact ? undefined : exact">{{ compact }}</span>
</template>

<script setup lang="ts">
import { computed } from "vue";
import { formatCompactNumber, formatNumber } from "../lib/format";

// 显示按浏览器语言收成万/亿或 K/M/B 的数字，悬停看完整数字。
const props = defineProps<{ value: number | undefined | null }>();
const compact = computed(() => formatCompactNumber(props.value));
const exact = computed(() => formatNumber(props.value));
</script>
