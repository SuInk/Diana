<!-- Copyright (c) 2025-now SuInk.
     Licensed under the Limited Redistribution License in the repository root. -->

<template>
  <!-- 整页滚动（事件记录、日志这类长列表）翻下去一屏多以后才出现；管理对话这种自己内部滚动的页面窗口不动，按钮也就不出来。 -->
  <transition name="back-to-top">
    <button v-if="visible" class="back-to-top" type="button" title="回到顶部" aria-label="回到顶部" @click="scrollToTop">
      <ArrowUp :size="18" aria-hidden="true" />
    </button>
  </transition>
</template>

<script setup lang="ts">
import { onBeforeUnmount, onMounted, ref } from "vue";
import { ArrowUp } from "@lucide/vue";

const visible = ref(false);
let frame = 0;

function update(): void {
  frame = 0;
  visible.value = window.scrollY > window.innerHeight;
}

function onScroll(): void {
  if (!frame) frame = requestAnimationFrame(update);
}

function scrollToTop(): void {
  const reduce = window.matchMedia("(prefers-reduced-motion: reduce)").matches;
  window.scrollTo({ top: 0, behavior: reduce ? "auto" : "smooth" });
}

onMounted(() => {
  window.addEventListener("scroll", onScroll, { passive: true });
  window.addEventListener("resize", onScroll, { passive: true });
  update();
});

onBeforeUnmount(() => {
  window.removeEventListener("scroll", onScroll);
  window.removeEventListener("resize", onScroll);
  if (frame) cancelAnimationFrame(frame);
});
</script>
