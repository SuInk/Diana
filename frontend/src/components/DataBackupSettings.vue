<!-- Copyright (c) 2025-now SuInk.
     Licensed under the Limited Redistribution License in the repository root. -->

<template>
  <div class="stack backup">
    <section v-if="!preview && !pending" class="card">
      <div class="card-header">
        <h2>数据备份</h2>
        <span class="badge">.tar.gz</span>
      </div>
      <div class="card-body stack">
        <p>包含配置、聊天记录、记忆、插件、工作目录及本机保存的图片、语音、视频和附件。</p>
        <p class="muted">备份含密钥和私聊内容，未经加密，请妥善保管。启动配置和环境变量沿用本机设置。</p>
        <div class="cluster">
          <button class="btn primary" type="button" :disabled="disabled" @click="transfer()">
            <Download :size="15" aria-hidden="true" />导出备份
          </button>
          <button class="btn" type="button" :disabled="disabled" @click="picker?.click()">
            <Upload :size="15" aria-hidden="true" />导入备份
          </button>
          <input ref="picker" type="file" hidden accept=".tar.gz,.tgz,application/gzip" @change="selectFile" />
        </div>
        <p class="muted">{{ demo ? "演示模式下无法导入或导出备份。" : "仅导入可信备份。预览确认并重启后才会替换数据。" }}</p>
        <p v-if="download" role="status">
          已生成备份，含 <BigNumber :value="download.messages" /> 条消息、<BigNumber :value="download.media" /> 个媒体文件。
          <a :href="downloadURL(download)" download>重新下载</a>
        </p>
      </div>
    </section>
    <section v-if="summary" class="card">
      <div class="card-header">
        <h2>{{ pending ? "等待重启恢复" : "核对备份" }}</h2>
        <span class="badge" :class="pending ? 'warn' : 'ok'">{{ pending ? "已确认" : "校验通过" }}</span>
      </div>
      <div class="card-body stack">
        <dl>
          <div><dt>备份时间</dt><dd>{{ formatTime(summary.created_at) }}</dd></div>
          <div><dt>Diana 版本</dt><dd>{{ summary.version }}</dd></div>
          <div><dt>聊天消息</dt><dd><BigNumber :value="summary.messages" /> 条</dd></div>
          <div><dt>媒体文件</dt><dd><BigNumber :value="summary.media" /> 个</dd></div>
          <div><dt>解压后大小</dt><dd>{{ formatBytes(summary.bytes) }} · <BigNumber :value="summary.files" /> 个文件</dd></div>
        </dl>
        <p>{{ pending ? "下次启动时会恢复这份备份，重启前可以取消。" : "确认后，下次启动时将整套替换数据。备份之后收到的消息不会合并。" }} 恢复后请用备份中的管理账号和密码重新登录。</p>
        <p class="muted">原数据会保留在数据库旁的 .diana-backup 目录。备份中的插件和自动任务也会随服务启动。</p>
        <div class="cluster">
          <button v-if="pending" type="button" class="btn danger" :disabled="!!busy || restarting" @click="$emit('restart')">
            <RotateCw :size="15" aria-hidden="true" />{{ restarting ? "重启中…" : "重启并恢复" }}
          </button>
          <button v-else type="button" class="btn danger" :disabled="!!busy" @click="change('confirm')">确认恢复</button>
          <button type="button" class="btn" :disabled="!!busy || restarting" @click="change('cancel')">{{ pending ? "取消恢复" : "取消导入" }}</button>
        </div>
      </div>
    </section>
    <p v-if="busy" class="cluster muted" role="status"><LoaderCircle class="spin" :size="15" aria-hidden="true" />{{ busy }}</p>
    <p v-if="error" class="cluster error" role="alert">{{ error }} <button class="btn small" type="button" @click="refresh">刷新状态</button></p>
  </div>
</template>

<script setup lang="ts">
import { computed, ref, watch } from "vue";
import BigNumber from "./BigNumber.vue";
import { Download, LoaderCircle, RotateCw, Upload } from "@lucide/vue";
import { changeDataRestore, exportDataBackup, getDataBackupStatus, previewDataBackup, type DataBackup } from "../api";
import { askConfirm } from "../lib/confirm";
import { formatBytes, formatTime } from "../lib/format";

const props = defineProps<{ active: boolean; restarting: boolean }>();
defineEmits<{ restart: [] }>();
const demo = import.meta.env.VITE_DEMO_MODE === "true";
const picker = ref<HTMLInputElement>();
const busy = ref("");
const error = ref("");
const preview = ref<DataBackup | null>(null);
const pending = ref<DataBackup | null>(null);
const download = ref<DataBackup | null>(null);
const summary = computed(() => pending.value ?? preview.value);
const disabled = computed(() => demo || !!busy.value || props.restarting);

async function run(label: string, action: () => Promise<void>) {
  if (busy.value || demo) return;
  busy.value = label;
  error.value = "";
  try {
    await action();
  } catch (e) {
    error.value = e instanceof Error ? e.message : "备份操作失败";
  } finally {
    busy.value = "";
  }
}

function refresh() {
  return run("正在读取恢复状态…", async () => {
    pending.value = (await getDataBackupStatus()).pending;
    preview.value = null;
  });
}

watch(() => props.active, (active) => {
  if (active && !preview.value) void refresh();
}, { immediate: true });

function downloadURL(data: DataBackup) {
  return `/api/system/backup/download?id=${encodeURIComponent(data.id)}`;
}

function selectFile() {
  const input = picker.value;
  const file = input?.files?.[0];
  if (!input || !file) return;
  input.value = "";
  void transfer(file);
}

function transfer(file?: File) {
  if (disabled.value) return;
  download.value = null;
  return run(file ? "正在上传并校验备份，请保持页面打开…" : "正在打包数据库和媒体，请保持页面打开…", async () => {
    if (file) {
      preview.value = await previewDataBackup(file);
    } else {
      const data = await exportDataBackup();
      download.value = data;
      const link = document.createElement("a");
      link.href = downloadURL(data);
      link.download = "";
      link.click();
    }
  });
}

async function change(action: "confirm" | "cancel") {
  const data = summary.value;
  if (!data) return;
  if (action === "confirm" && !await askConfirm({
    title: "安排恢复备份",
    message: `下次启动将用 ${formatTime(data.created_at)} 的备份替换当前数据，包括聊天记录、密钥和管理账号。确认备份来源可信且知道原管理密码吗？`,
    confirmLabel: "安排恢复",
    danger: true
  })) return;
  await run("正在更新恢复状态…", async () => {
    pending.value = (await changeDataRestore(action, data.id)).pending;
    preview.value = null;
  });
}
</script>

<style scoped>
.backup { font-size: 13px; line-height: 1.65; }
.backup p, dl, dd { margin: 0; overflow-wrap: anywhere; }
dl div { display: flex; justify-content: space-between; gap: 16px; padding: 6px 0; border-bottom: 1px solid var(--border); }
dt { color: var(--muted); flex-shrink: 0; }
dd { text-align: right; font-variant-numeric: tabular-nums; }
</style>
