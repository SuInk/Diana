<template>
  <div class="stack">
    <div class="plan-body">
      <p>通过 OpenAI 官方 OAuth 登录，无需 API Key。仅供本机管理助手使用，群聊和定时任务仍需单独配置提供商。选择 ChatGPT 模型后，本次对话历史与工具结果会发送给 OpenAI，并使用你的方案额度或可用点数。</p>
      <p v-if="planError" role="alert">{{ planError }}</p>
      <p v-else-if="plan.pending">请在浏览器中完成授权。返回后即可选择模型。</p>
      <p v-else-if="plan.connected">已连接。选择模型后，后续管理对话将使用 ChatGPT 方案。</p>
      <label v-if="!wizard || plan.models?.length" for="plan-model">管理对话模型</label>
      <AppSelect v-if="!wizard || plan.models?.length" id="plan-model" v-model="model" :disabled="planBusy || plan.pending" :options="options" />
      <a href="https://chatgpt.com/settings/usage" target="_blank" rel="noopener noreferrer">管理用量</a>
    </div>
    <div class="cluster">
      <button type="button" v-if="plan.pending" class="btn ghost" :disabled="planBusy" @click="updatePlan('cancel')">取消登录</button>
      <template v-else>
        <button type="button" v-if="plan.connected" class="btn ghost" :disabled="planBusy" @click="updatePlan('logout')">退出 ChatGPT</button>
        <button type="button" v-if="plan.connected" class="btn ghost" :disabled="planBusy" @click="updatePlan('reload')">刷新模型</button>
        <button type="button" v-if="!plan.connected || planError" class="btn primary" :disabled="planBusy" @click="loginPlan">Continue with ChatGPT</button>
      </template>
      <button type="button" v-if="wizard && plan.models?.length" class="btn primary"
        :disabled="planBusy || plan.pending || !plan.models.some(m => m.slug === model)"
        @click="emit('start', model)">使用此模型进入管理助手</button>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue';
import { chatGPTPlan, type ChatGPTPlanStatus } from '../lib/admin-chat';
import AppSelect from './AppSelect.vue';


const props = defineProps<{wizard?: boolean}>();
const emit = defineEmits<{start: [model: string]}>();
const model = defineModel<string>({required: true});
let mounted = false;
onMounted(() => {
  mounted = true;
  void updatePlan('status');
});
onBeforeUnmount(() => {
  mounted = false;
  clearTimeout(planTimer);
});

const planBusy = ref(false), planError = ref('');
const plan = ref<ChatGPTPlanStatus>({connected: false, pending: false});
const options = computed(() => [
  { value: '', label: props.wizard ? '请选择模型' : '跟随机器人' },
  ...(model.value && !plan.value.models?.some(m => m.slug === model.value)
    ? [{ value: model.value, label: model.value + '（未连接）' }] : []),
  ...(plan.value.models ?? []).map(m => ({value: m.slug, label: m.display_name || m.slug}))
]);
let planTimer: ReturnType<typeof setTimeout> | undefined;

function pollPlan(): void {
  if (mounted && plan.value.pending) planTimer = setTimeout(() => void updatePlan('status'), 1500);
}

async function updatePlan(action: 'status' | 'reload' | 'logout' | 'cancel'): Promise<void> {
  if (planBusy.value) return;
  clearTimeout(planTimer);
  planBusy.value = true;
  try {
    const result = await chatGPTPlan(action);
    plan.value = action === 'logout' || action === 'cancel' ? await chatGPTPlan('status') : result;
    planError.value = plan.value.error || '';
    if (props.wizard && !plan.value.models?.some(m => m.slug === model.value)) {
      model.value = plan.value.models?.[0]?.slug ?? '';
    }
    pollPlan();
  } catch (e) {
    plan.value = {pending: false, connected: false};
    planError.value = (e as Error).message;
  } finally { planBusy.value = false; }
}

async function loginPlan(): Promise<void> {
  const tab = window.open('about:blank', '_blank');
  if (!tab) { planError.value = '请允许此站点打开登录窗口'; return; }
  tab.opener = null;
  planBusy.value = true;
  try {
    const {url} = await chatGPTPlan('login');
    if (new URL(url).origin !== 'https://auth.openai.com') throw new Error('登录地址无效');
    tab.location.replace(url);
    planError.value = '';
    plan.value = {...plan.value, pending: true};
    pollPlan();
  } catch (e) {
    tab.close();
    planError.value = (e as Error).message;
  } finally { planBusy.value = false; }
}

</script>

<style scoped>
.plan-body { display: grid; gap: 12px; line-height: 1.6; }
.plan-body p { margin: 0; }
</style>
