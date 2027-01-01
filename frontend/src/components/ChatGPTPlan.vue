<template>
  <button class="btn ghost small plan-button" type="button" :disabled="busy" @click="showPlan = true"
    :title="model ? '正在使用 ChatGPT 方案 · ' + model : '连接 ChatGPT 方案'">
    {{ model ? 'ChatGPT · ' + model : 'ChatGPT' }}
  </button>
  <Modal v-if="showPlan" title="ChatGPT 方案" @close="showPlan = false">
    <ChatGPTPlanPanel v-model="model" />
  </Modal>
</template>

<script setup lang="ts">
import { onMounted, ref } from 'vue';
import { chatGPTPlan } from '../lib/admin-chat';
import ChatGPTPlanPanel from './ChatGPTPlanPanel.vue';
import Modal from './Modal.vue';

defineProps<{busy: boolean}>();
const model = defineModel<string>({required: true});
const showPlan = ref(false);
onMounted(() => {
  if (model.value) void chatGPTPlan('status').catch(() => { showPlan.value = true; });
});
</script>

<style scoped>
.plan-button { max-width: 35%; overflow: hidden; white-space: nowrap; text-overflow: ellipsis; display: block; }
</style>
