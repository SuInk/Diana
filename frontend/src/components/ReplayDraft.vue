<!-- Copyright (c) 2025-now SuInk.
     Licensed under the Limited Redistribution License in the repository root. -->

<template>
  <button type="button" class="btn small" :class="{ primary: !simulation }" :disabled="disabled" @click="show">
    {{ simulation ? "用模型起草" : "重新调用" }}
  </button>
  <Modal v-if="open" :title="simulation ? '用模型起草' : '单步回放'" wide initial-focus=".app-select-trigger" @close="open = false">
    <form :id="formId" class="draft" @submit.prevent="run">
      <details v-if="original">
        <summary>原始结果 · {{ model }}</summary>
        <pre>{{ original }}</pre>
      </details>
      <fieldset :disabled="busy">
        <div class="settings">
          <div class="field">
            <label :for="formId + '-model'">提供商与模型</label>
            <AppSelect :id="formId + '-model'" v-model="choice" :options="options" searchable
              :disabled="busy" :placeholder="loading ? '正在读取配置…' : '请选择文本模型'" search-placeholder="搜索提供商或模型" />
          </div>
          <label>温度<input class="input" v-model.number="temperature" type="number" min="0" max="2" step="any" placeholder="默认" /></label>
          <label>输出上限<input class="input" v-model.number="limit" type="number" min="1" max="1048576" placeholder="默认" /></label>
        </div>
        <p class="muted">{{ hint || '只复制已保存的文字。历史工具调用转为文本，图片和已省略的上下文无法还原。' }}</p>
        <div v-for="(msg, i) in messages" :key="i" class="turn">
          <div class="row">
            <AppSelect v-model="msg.role" :options="roles" :disabled="busy" :aria-label="'消息角色 ' + (i + 1)" />
            <button class="btn small ghost" type="button" @click="messages.splice(i, 1)">移除</button>
          </div>
          <textarea class="textarea" v-model="msg.content" required :aria-label="'消息内容 ' + (i + 1)" :rows="msg.content.length > 180 ? 6 : 2" />
        </div>
        <div class="row">
          <button type="button" class="btn small" @click="messages.push({ role: 'user', content: '' })">添加消息</button>
          <button type="button" class="btn ghost small" @click="reset">还原草稿</button>
        </div>
      </fieldset>
      <div ref="resultBox" aria-live="polite">
        <p v-if="error" class="error">{{ error }}</p>
        <template v-if="result">
          <div class="row">
            <strong>上次结果</strong>
            <span class="muted">{{ result.model }} · {{ result.duration_ms }} ms · <BigNumber v-if="result.usage?.total_tokens != null" :value="result.usage.total_tokens" /><template v-else>—</template> tokens</span>
          </div>
          <pre>{{ result.text || "模型没有返回文字" }}</pre>
        </template>
      </div>
    </form>
    <template #footer>
      <div class="draft-footer">
        <span class="muted">{{ demo ? '演示模式使用模拟回复。' : '草稿文字将发给所选模型，可能计费。' }}不执行工具，不向聊天平台发送。</span>
        <div class="row">
          <button type="button" class="btn" @click="open = false">关闭</button>
          <button type="submit" :form="formId" class="btn" :class="{ primary: !result?.text }" :disabled="busy || !choice || !messages.length">
            {{ busy ? "调用中…" : simulation ? "生成回复" : "重新调用" }}
          </button>
          <button v-if="result?.text" type="button" class="btn primary" :disabled="busy" @click="useResult">
            {{ simulation ? "填入回复" : "放入模拟" }}
          </button>
        </div>
      </div>
    </template>
  </Modal>
</template>

<script setup lang="ts">
import { nextTick, ref, useId } from "vue";
import BigNumber from "./BigNumber.vue";
import { getConfig, replayModel, type ReplayRequest, type ReplayResult } from "../api";
import { replayOptions, textMessages } from "../lib/observation";
import AppSelect from "./AppSelect.vue";
import Modal from "./Modal.vue";

const props = defineProps<{
  request: Record<string, unknown>;
  model?: string;
  provider?: string;
  profileId?: string;
  original?: string;
  simulation?: boolean;
  disabled?: boolean;
  hint?: string;
}>();
const emit = defineEmits<{ use: [text: string, request: ReplayRequest] }>();
const demo = import.meta.env.VITE_DEMO_MODE === "true";
const formId = useId();
const roles = [{ value: "system", label: "系统" }, { value: "user", label: "用户" }, { value: "assistant", label: "助手" }];
const open = ref(false);
const messages = ref<ReplayRequest["messages"]>([]);
const temperature = ref<number | "">("");
const limit = ref<number | "">("");
const options = ref<Array<ReturnType<typeof replayOptions>[number] & { value: string }>>([]);
const choice = ref("");
const busy = ref(false);
const loading = ref(false);
const error = ref("");
const result = ref<ReplayResult>();
const resultBox = ref<HTMLElement>();
let lastRequest: ReplayRequest | undefined;

function reset() {
  messages.value = textMessages(props.request);
  temperature.value = typeof props.request.temperature === "number" ? props.request.temperature : "";
  limit.value = Number(props.request.max_output_tokens) || "";
  const matches = options.value.filter(o => o.model === props.model && (!props.provider || o.provider === props.provider)
    && (!props.profileId || o.profile_id === props.profileId));
  choice.value = matches.length === 1 ? matches[0].value : "";
}

async function show() {
  open.value = true;
  if (options.value.length || loading.value) return;
  loading.value = true;
  error.value = "";
  try {
    options.value = replayOptions((await getConfig()).profiles ?? []).map((option, i) => ({ ...option, value: String(i) }));
    if (!options.value.length) error.value = "请先在模型设置中启用文本模型。";
  } catch (e) {
    error.value = String(e);
  } finally {
    reset();
    loading.value = false;
  }
}

function useResult() {
  if (!result.value?.text || !lastRequest) return;
  open.value = false;
  emit("use", result.value.text, lastRequest);
}

async function run() {
  if (busy.value || !choice.value) return;
  busy.value = true;
  error.value = "";
  result.value = undefined;
  try {
    const { profile_id, model } = options.value[Number(choice.value)];
    lastRequest = {
      profile_id, model, messages: messages.value.map(m => ({ ...m })),
      temperature: temperature.value === "" ? undefined : temperature.value,
      max_output_tokens: limit.value || undefined
    };
    result.value = await replayModel(lastRequest);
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
.draft, fieldset, .settings > label, .turn { display: grid; gap: 10px; min-width: 0; font-size: 13px; }
fieldset { padding: 0; border: none; margin: 0; }
.settings { display: grid; gap: 10px; grid-template-columns: minmax(0, 1fr) 90px 104px; align-items: end; }
.settings > label, .field, .turn { gap: 5px; }
.row, .draft-footer { display: flex; align-items: center; justify-content: space-between; gap: 8px; }
.row .app-select { width: 100px; }
.draft-footer { width: 100%; flex-wrap: wrap; font-size: 12px; }
.draft-footer span { flex: 1 1 230px; }
.draft-footer .row { margin-left: auto; flex-wrap: wrap; }
.textarea { min-height: 64px; }
p { margin: 0; }
summary { cursor: pointer; }
pre { white-space: pre-wrap; overflow-wrap: anywhere; background: var(--bg); padding: 12px; border-radius: 8px; font: inherit; }
.error { color: var(--danger); }
@media(max-width: 600px) {
  .settings { grid-template-columns: 1fr 1fr; }
  .settings .field { grid-column: 1/-1; }
  .row { flex-wrap: wrap; }
}
</style>
