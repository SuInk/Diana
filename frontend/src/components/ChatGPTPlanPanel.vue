<template>
  <div class="stack">
    <div class="plan-body">
      <p>通过 OpenAI 官方 OAuth 登录，无需 API Key。选择 ChatGPT 后，对话历史与工具结果会发送给 OpenAI，使用你的方案额度或可用点数。</p>
      <p v-if="planError" role="alert">{{ planError }}</p>
      <p v-else-if="plan.pending">请在浏览器中完成授权。返回后即可选择模型。</p>
      <p v-else-if="plan.connected">已连接。{{ plan.bot_enabled ? "机器人授权已启用。" : "尚未授权机器人使用额度。" }}</p>
      <label v-if="(!wizard && !provider) || plan.models?.length" for="plan-model">{{ wizard || provider ? "默认模型" : "管理对话模型" }}</label>
      <AppSelect v-if="(!wizard && !provider) || plan.models?.length" id="plan-model" v-model="model" :disabled="planBusy || plan.pending" :options="options" />
      <a href="https://chatgpt.com/settings/usage" target="_blank" rel="noopener noreferrer">管理用量</a>
    </div>
    <div v-if="(wizard || provider) && (plan.models?.length || plan.bot_enabled) && !plan.pending" class="stack">
      <p class="hint">启用后，分配到此提供商的群聊、私聊、Agent 和定时任务可以在你离线时使用额度。群成员也可能触发调用。可随时在「提供商」停用。</p>
      <label class="cluster"><input type="checkbox" v-model="primary" />设为全局默认对话提供商（保留各机器人和群已指定的模型）</label>
      <div class="cluster">
        <button type="button" class="btn primary" :disabled="planBusy || !plan.models?.some(m => m.slug === model)" @click="configure(true)">
          {{ wizard ? "授权机器人并继续配置" : plan.bot_enabled ? "更新机器人模型" : "授权机器人使用方案" }}
        </button>
        <button type="button" v-if="plan.bot_enabled" class="btn" :disabled="planBusy" @click="configure(false)">停用机器人授权</button>
      </div>
      <p v-if="notice" role="status" class="hint">{{ notice }}</p>
    </div>
    <div class="cluster">
      <button type="button" v-if="plan.pending" class="btn ghost" :disabled="planBusy" @click="updatePlan('cancel')">取消登录</button>
      <template v-else>
        <button type="button" v-if="plan.connected" class="btn ghost" :disabled="planBusy" @click="updatePlan('logout')">退出 ChatGPT</button>
        <button type="button" v-if="plan.connected" class="btn ghost" :disabled="planBusy" @click="updatePlan('reload')">刷新模型</button>
        <button type="button" v-if="!plan.connected || planError" class="btn primary" :disabled="planBusy" @click="loginPlan">Continue with ChatGPT</button>
      </template>
      <button type="button" v-if="wizard && plan.models?.length" class="btn"
        :disabled="planBusy || plan.pending || !plan.models.some(m => m.slug === model)"
        @click="emit('start', model)">仅进入管理助手</button>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue';
import { chatGPTPlan, type ChatGPTPlanStatus } from '../lib/admin-chat';
import { configureChatGPTBots } from '../api';
import AppSelect from './AppSelect.vue';


const props = defineProps<{wizard?: boolean; provider?: boolean}>();
const emit = defineEmits<{start: [model: string]; configured: []}>();
const primary = ref(Boolean(props.wizard));
const notice = ref('');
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
  { value: '', label: (props.wizard || props.provider) ? '请选择模型' : '跟随机器人' },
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
    notice.value = '';
    const result = await chatGPTPlan(action);
    plan.value = action === 'logout' || action === 'cancel' ? await chatGPTPlan('status') : result;
    planError.value = plan.value.error || '';
    if ((props.wizard || props.provider) && !plan.value.models?.some(m => m.slug === model.value)) {
      model.value = plan.value.models?.[0]?.slug ?? '';
    }
    pollPlan();
  } catch (e) {
    plan.value = {pending: false, connected: false};
    planError.value = (e as Error).message;
  } finally { planBusy.value = false; }
}

async function configure(enable: boolean): Promise<void> {
  if (planBusy.value) return;
  planBusy.value = true;
  notice.value = planError.value = '';
  try {
    await configureChatGPTBots(enable, model.value, primary.value);
    plan.value.bot_enabled = enable;
    notice.value = enable ? '已保存。可在「机器人 → 模型分配」按用途选择 ChatGPT OAuth。' : '已停用。请为使用此提供商的任务重新选择模型。';
    if (enable) emit('configured');
  } catch (e) {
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
