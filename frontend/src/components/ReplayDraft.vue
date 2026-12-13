<!-- Copyright (c) 2025-now SuInk.
     Licensed under the Limited Redistribution License in the repository root. -->

<template>
  <form class="draft" @submit.prevent="run">
    <fieldset :disabled="busy">
      <div class="settings">
        <label>提供商与模型
          <select class="select" v-model="choice" required>
            <option value="" disabled>{{ loading ? "正在读取配置…" : "请选择文本模型" }}</option>
            <option v-for="(item, index) in options" :key="index" :value="index">{{ item.label }}</option>
          </select>
        </label>
        <label>温度<input class="input" v-model.number="temperature" type="number" min="0" max="2" step="any" placeholder="默认" /></label>
        <label>输出上限<input class="input" v-model.number="limit" type="number" min="1" max="1048576" placeholder="默认" /></label>
      </div>
      <p class="muted">只复制已保存的文字，历史工具调用转为文本。图片和已省略的上下文无法还原。</p>
      <div v-for="(msg, i) in messages" :key="i" class="turn">
        <div class="row">
          <select class="select" v-model="msg.role" :aria-label="'消息角色 ' + (i + 1)">
            <option value="system">系统</option><option value="user">用户</option><option value="assistant">助手</option>
          </select>
          <button class="btn small ghost" type="button" @click="messages.splice(i, 1)">移除</button>
        </div>
        <textarea class="textarea" v-model="msg.content" required :aria-label="'消息内容 ' + (i + 1)" :rows="msg.content.length > 180 ? 6 : 2" />
      </div>
      <div class="row">
        <button type="button" class="btn small" @click="messages.push({ role: 'user', content: '' })">添加消息</button>
        <button type="button" class="btn ghost small" @click="reset">还原草稿</button>
      </div>
      <div class="row">
        <span class="muted">{{ demo ? '演示模式仅返回模拟回复。' : '将上面的文字发给所选模型，可能计费。' }}不执行工具，不发送到聊天平台。</span>
        <button class="btn primary" :disabled="choice === '' || !messages.length">{{ busy ? "调用中…" : "重新调用" }}</button>
      </div>
    </fieldset>
    <div ref="resultBox" aria-live="polite">
      <p v-if="error" class="error">{{ error }}</p>
      <template v-if="result">
        <div class="row">
          <strong>上次结果</strong>
          <span class="muted">{{ result.model }} · {{ result.duration_ms }} ms · {{ result.usage?.total_tokens ?? '—' }} tokens</span>
        </div>
        <pre>{{ result.text || "模型没有返回文字" }}</pre>
        <button v-if="result.text" type="button" class="btn" :disabled="busy" @click="emit('use', result.text)">送入沙盒</button>
      </template>
    </div>
  </form>
</template>

<script setup lang="ts">
import { nextTick, onMounted, ref } from "vue";
import { getConfig, replayModel, type ReplayResult } from "../api";
import { replayOptions, textMessages } from "../lib/observation";

const props = defineProps<{ request: Record<string, unknown>; model?: string; provider?: string }>();
const emit = defineEmits<{ use: [text: string] }>();
const demo = import.meta.env.VITE_DEMO_MODE === "true";
const messages = ref(textMessages(props.request));
const temperature = ref<number | "">("");
const limit = ref<number | "">("");
const options = ref<ReturnType<typeof replayOptions>>([]);
const choice = ref<number | "">("");
const busy = ref(false);
const loading = ref(true);
const error = ref("");
const result = ref<ReplayResult>();
const resultBox = ref<HTMLElement>();

function reset() {
  messages.value = textMessages(props.request);
  temperature.value = typeof props.request.temperature === "number" ? props.request.temperature : "";
  limit.value = Number(props.request.max_output_tokens) || "";
  matchModel();
}
function matchModel() {
  const matches = options.value.filter(o => o.model === props.model && (!props.provider || o.provider === props.provider));
  choice.value = matches.length === 1 ? options.value.indexOf(matches[0]) : "";
}
reset();

onMounted(async () => {
  try {
    options.value = replayOptions((await getConfig()).profiles ?? []);
    if (!options.value.length) error.value = "请先在模型设置中启用文本模型。";
    else matchModel();
  } catch (e) {
    error.value = String(e);
  } finally {
    loading.value = false;
  }
});

async function run() {
  if (busy.value || choice.value === "") return;
  busy.value = true;
  error.value = "";
  result.value = undefined;
  try {
    const { profile_id, model } = options.value[choice.value];
    result.value = await replayModel({
      profile_id, model, messages: messages.value,
      temperature: temperature.value === "" ? undefined : temperature.value,
      max_output_tokens: limit.value || undefined
    });
  } catch (e) {
    error.value = String(e);
  } finally {
    busy.value = false;
    await nextTick();
    resultBox.value?.scrollIntoView({ block: "nearest" });
  }
}
</script>

<style scoped>
.draft, fieldset, label, .turn { display: grid; gap: 10px; min-width: 0; }
fieldset { padding: 0; border: none; margin: 0; }
.settings { display: grid; gap: 10px; grid-template-columns: minmax(0, 1fr) 90px 104px; }
.row { display: flex; align-items: center; justify-content: space-between; gap: 8px; }
.row select { width: auto; }
select, input, textarea { width: 100%; min-width: 0; }
label { gap: 4px; }
.turn { gap: 5px; }
.textarea { min-height: 64px; }
p { margin: 0; }
pre { white-space: pre-wrap; overflow-wrap: anywhere; }
.error { color: var(--danger); }
@media(max-width: 600px) {
  .settings { grid-template-columns: 1fr 1fr; }
  .settings label:first-child { grid-column: 1/-1; }
  .row { flex-wrap: wrap; }
}
</style>
