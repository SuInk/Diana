<!-- Copyright (c) 2025-now SuInk.
     Licensed under the Limited Redistribution License in the repository root. -->

<template>
  <Teleport to="body">
    <!-- 遮罩不再关闭弹窗：这些弹窗里几乎都是表单，误点一下外面就丢掉一屏输入。
         关闭仍然有右上角按钮和 Esc 两条明确的路径。 -->
    <div class="modal-backdrop">
      <div ref="modalRef" class="modal" :class="{ wide, 'fixed-height': fixedHeight }" role="dialog" aria-modal="true" :aria-label="title" @pointerdown.capture="emit('pointerdown', $event)">
        <header class="modal-header">
          <slot name="heading"><h2>{{ title }}</h2></slot>
          <button class="btn ghost icon-only small" type="button" aria-label="关闭" @click="emit('close')">
            <X :size="16" aria-hidden="true" />
          </button>
        </header>
        <div class="modal-body">
          <slot />
        </div>
        <footer v-if="$slots.footer" class="modal-footer">
          <slot name="footer" />
        </footer>
      </div>
    </div>
  </Teleport>
</template>

<script setup lang="ts">
import { nextTick, onBeforeUnmount, onMounted, ref } from "vue";
import { X } from "@lucide/vue";
import { lockBodyScroll, releaseBodyScroll } from "../lib/scrollLock";

const props = defineProps<{ title: string; wide?: boolean; fixedHeight?: boolean; initialFocus?: string }>();
const emit = defineEmits<{ close: []; pointerdown: [event: PointerEvent] }>();
const modalRef = ref<HTMLElement | null>(null);
let previousFocus: HTMLElement | null = null;

function onKeydown(event: KeyboardEvent): void {
  if (event.key === "Escape") {
    const dialogs = document.querySelectorAll('.modal[aria-modal="true"]');
    if (dialogs[dialogs.length - 1] !== modalRef.value) return;
    emit("close");
  }
}

onMounted(() => {
  document.addEventListener("keydown", onKeydown);
  lockBodyScroll();
  if (props.initialFocus) {
    previousFocus = document.activeElement instanceof HTMLElement ? document.activeElement : null;
    modalRef.value?.querySelector<HTMLElement>(props.initialFocus)?.focus({ preventScroll: true });
  }
});

onBeforeUnmount(() => {
  document.removeEventListener("keydown", onKeydown);
  releaseBodyScroll();
  if (previousFocus) void nextTick(() => { if (previousFocus?.isConnected) previousFocus.focus({ preventScroll: true }); });
});
</script>
