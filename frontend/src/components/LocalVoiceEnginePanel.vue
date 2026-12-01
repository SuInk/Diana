<!-- Copyright (c) 2025-now SuInk.
     Licensed under the Limited Redistribution License in the repository root. -->

<template>
  <section class="card provider-list-card">
    <div class="card-header">
      <div>
        <h2>本机引擎</h2>
        <span class="card-sub">托管于 voice-engines/，闲置自动休眠释放显存。</span>
      </div>
      <div v-if="snapshot" class="cluster" style="gap: 6px">
        <button class="btn small ghost" type="button" @click="settingsOpen = true">
          <SlidersHorizontal :size="13" aria-hidden="true" />
          设置
        </button>
      </div>
    </div>

    <div class="card-body stack" style="gap: 14px">
      <p v-if="loading && !snapshot" class="muted" style="margin: 0; font-size: 13px">正在读取本机引擎状态…</p>
      <p v-else-if="loadError && !snapshot" class="muted" style="margin: 0; font-size: 13px">
        {{ loadError }}
        <button class="btn small ghost" type="button" style="margin-left: 8px" @click="refresh()">重试</button>
      </p>

      <template v-if="snapshot">
        <div class="row-list">
          <div v-for="engine in snapshot.engines" :key="engine.id" class="row-item">
            <div class="row-main">
              <div class="row-title engine-row-title">
                <span class="engine-row-name">{{ shortEngineName(engine.id) }}</span>
                <span class="badge engine-row-badge" :class="stateBadgeClass(engine.state)">{{ stateLabel(engine) }}</span>
              </div>
              <div class="row-sub">{{ engineSummaryLine(engine) }}</div>
              <div v-if="engine.state === 'installing'" class="compact-progress" aria-live="polite">
                <div class="compact-progress-track">
                  <div class="compact-progress-fill" :style="{ width: `${Math.max(5, engine.percent ?? 10)}%` }" />
                </div>
                <span class="compact-progress-text mono">
                  {{ engine.stage || "准备中…" }}
                  <template v-if="engine.total_bytes && engine.total_bytes > 0">
                    · {{ formatBytes(engine.downloaded_bytes ?? 0) }} / {{ formatBytes(engine.total_bytes) }}
                  </template>
                </span>
              </div>
              <div v-if="engine.error" class="row-sub compact-error">{{ engine.error }}</div>
            </div>

            <div class="row-actions">
              <template v-if="engine.state === 'installing'">
                <button class="btn small ghost danger" type="button" :disabled="busyEngine === engine.id" @click="doAction(engine.id, 'cancel')">
                  取消
                </button>
              </template>
              <template v-else-if="!engine.installed">
                <button class="btn small" type="button" :disabled="busyEngine === engine.id" @click="doAction(engine.id, 'install', engine.selected_tier)">
                  <Download :size="13" aria-hidden="true" />
                  安装
                </button>
              </template>
              <template v-else>
                <button
                  v-if="engine.id === 'whisper'"
                  class="btn small ghost"
                  type="button"
                  title="切换或下载 Whisper 模型档位"
                  @click="whisperModalOpen = true"
                >
                  {{ tierShortName(engine.selected_tier || "small") }}
                </button>
                <button
                  v-if="engine.daemon_managed && engine.state === 'sleeping'"
                  class="btn small ghost icon-only"
                  type="button"
                  :disabled="busyEngine === engine.id"
                  title="唤醒预热"
                  aria-label="唤醒预热"
                  @click="doAction(engine.id, 'wakeup')"
                >
                  <Zap :size="13" aria-hidden="true" />
                </button>
                <button
                  v-if="engine.daemon_managed && engine.state === 'running'"
                  class="btn small ghost icon-only"
                  type="button"
                  :disabled="busyEngine === engine.id || (engine.active_requests ?? 0) > 0"
                  title="立即休眠释放显存"
                  aria-label="立即休眠释放显存"
                  @click="doAction(engine.id, 'sleep')"
                >
                  <Moon :size="13" aria-hidden="true" />
                </button>
                <button
                  class="btn small ghost icon-only"
                  type="button"
                  :disabled="busyEngine === engine.id"
                  :title="`测试 ${shortEngineName(engine.id)}`"
                  :aria-label="`测试 ${shortEngineName(engine.id)}`"
                  @click="openTestModal(engine.id)"
                >
                  <Play :size="13" aria-hidden="true" />
                </button>
                <button
                  class="btn small ghost danger icon-only"
                  type="button"
                  :disabled="busyEngine === engine.id"
                  :title="`卸载 ${shortEngineName(engine.id)}`"
                  :aria-label="`卸载 ${shortEngineName(engine.id)}`"
                  @click="confirmUninstall(engine)"
                >
                  <Trash2 :size="13" aria-hidden="true" />
                </button>
              </template>
            </div>
          </div>

          <!-- 角色参考音：一行摘要，点「管理」弹窗上传/切换 -->
          <div class="row-item">
            <div class="row-main">
              <div class="row-title">
                角色参考音
                <span v-if="activeVoice" class="badge accent">{{ activeVoice.name }}</span>
                <span v-else class="badge">未上传</span>
              </div>
              <div class="row-sub">
                <template v-if="activeVoice">
                  {{ activeVoice.duration_seconds ? `${activeVoice.duration_seconds.toFixed(1)} 秒 · ` : "" }}CosyVoice 2 与 Seed-VC 共用 · 共 {{ snapshot.voices.length }} 个声线
                </template>
                <template v-else>
                  上传一段 3～15 秒干音，本地说话与翻唱自动共用同一声线
                </template>
              </div>
            </div>
            <div class="row-actions">
              <button
                v-if="activeVoice"
                class="btn small ghost icon-only"
                type="button"
                :title="playingVoiceID === activeVoice.id ? '停止试听' : '试听当前声线'"
                :aria-label="playingVoiceID === activeVoice.id ? '停止试听' : '试听当前声线'"
                @click="togglePreview(activeVoice.id)"
              >
                <Square v-if="playingVoiceID === activeVoice.id" :size="13" aria-hidden="true" />
                <Volume2 v-else :size="13" aria-hidden="true" />
              </button>
              <button class="btn small ghost" type="button" @click="voicesModalOpen = true">
                {{ activeVoice ? "管理" : "上传" }}
              </button>
            </div>
          </div>
        </div>
      </template>
    </div>

    <!-- 引擎设置弹窗（下载源与闲置休眠） -->
    <Modal v-if="settingsOpen && snapshot" title="本机引擎设置" @close="settingsOpen = false">
      <div class="stack" style="gap: 14px">
        <div class="field">
          <label for="voice-engine-mirror">下载源</label>
          <AppSelect
            id="voice-engine-mirror"
            :model-value="snapshot.settings.mirror_mode"
            :options="mirrorOptions"
            :disabled="savingSettings"
            @update:model-value="onMirrorChange"
          />
          <span class="hint">自动模式在直连受限时自动切换到 ModelScope、HF-Mirror 与清华 PyPI。</span>
        </div>
        <div class="field">
          <label for="voice-engine-idle">闲置休眠释放显存</label>
          <AppSelect
            id="voice-engine-idle"
            :model-value="String(snapshot.settings.idle_timeout_minutes)"
            :options="idleTimeoutOptions"
            :disabled="savingSettings"
            @update:model-value="onIdleTimeoutChange"
          />
          <span class="hint">CosyVoice 2 与 Seed-VC 在设定时间内无语音或翻唱请求后自动退出释放显存，下次使用自动唤醒。</span>
        </div>
        <p class="muted mono" style="margin: 0; font-size: 12px">目录：{{ snapshot.root_dir }}（{{ snapshot.platform }}）</p>
      </div>
    </Modal>

    <!-- Whisper 档位切换弹窗 -->
    <Modal v-if="whisperModalOpen && whisperEngine" title="Whisper 识别档位" @close="whisperModalOpen = false">
      <div class="row-list">
        <div
          v-for="tier in whisperEngine.tiers ?? []"
          :key="tier.id"
          class="row-item"
          :class="{ selected: tier.active }"
        >
          <div class="row-main">
            <div class="row-title">
              {{ tierShortName(tier.id) }}
              <span v-if="tier.active && tier.installed" class="badge accent">使用中</span>
              <span v-else-if="tier.installed" class="badge">已下载</span>
            </div>
            <div class="row-sub">{{ formatBytes(tier.size_bytes || tier.approx_bytes) }} · {{ tier.description }}</div>
          </div>
          <div class="row-actions">
            <button
              v-if="tier.installed && whisperEngine.binary_ready"
              class="btn small"
              :class="{ ghost: tier.active }"
              type="button"
              :disabled="tier.active || savingSettings"
              @click="selectOrDownloadWhisperTier(whisperEngine, tier)"
            >
              {{ tier.active ? "当前" : "启用" }}
            </button>
            <button
              v-else
              class="btn small primary"
              type="button"
              :disabled="whisperEngine.state === 'installing' || busyEngine === 'whisper'"
              @click="selectOrDownloadWhisperTier(whisperEngine, tier)"
            >
              下载
            </button>
          </div>
        </div>
      </div>
    </Modal>

    <!-- 角色参考音频管理弹窗 -->
    <Modal v-if="voicesModalOpen && snapshot" title="角色参考音频" wide @close="voicesModalOpen = false">
      <div class="stack" style="gap: 14px">
        <div v-if="snapshot.voices.length > 0" class="row-list">
          <div
            v-for="pack in snapshot.voices"
            :key="pack.id"
            class="row-item"
            :class="{ selected: snapshot.settings.active_voice_id === pack.id }"
          >
            <div class="row-main">
              <div class="row-title">
                {{ pack.name }}
                <span v-if="snapshot.settings.active_voice_id === pack.id" class="badge accent">默认</span>
              </div>
              <div class="row-sub">
                {{ pack.duration_seconds ? `${pack.duration_seconds.toFixed(1)} 秒 · ` : "" }}{{ formatBytes(pack.size_bytes) }}
                <template v-if="pack.prompt_text"> · 「{{ pack.prompt_text }}」</template>
              </div>
            </div>
            <div class="row-actions">
              <button
                class="btn small ghost icon-only"
                type="button"
                :aria-label="playingVoiceID === pack.id ? `停止试听 ${pack.name}` : `试听 ${pack.name}`"
                @click="togglePreview(pack.id)"
              >
                <Square v-if="playingVoiceID === pack.id" :size="13" aria-hidden="true" />
                <Volume2 v-else :size="13" aria-hidden="true" />
              </button>
              <button
                v-if="snapshot.settings.active_voice_id !== pack.id"
                class="btn small ghost"
                type="button"
                :disabled="savingSettings"
                @click="setActiveVoice(pack.id)"
              >
                设为默认
              </button>
              <button
                class="btn small ghost danger icon-only"
                type="button"
                :aria-label="`删除参考音频 ${pack.name}`"
                @click="removeVoice(pack)"
              >
                <Trash2 :size="13" aria-hidden="true" />
              </button>
            </div>
          </div>
        </div>

        <form class="stack" style="gap: 10px" @submit.prevent="submitVoiceUpload">
          <div class="group-header">
            <span>上传新声线</span>
            <span class="muted" style="font-size: 12px">建议 3～15 秒无背景音乐的清晰干音</span>
          </div>
          <div class="form-grid">
            <div class="field">
              <label for="voice-pack-name">声线名称</label>
              <input id="voice-pack-name" v-model="voiceName" class="input" placeholder="如 猫娘音" :disabled="uploadingVoice" />
            </div>
            <div class="field">
              <label>音频文件</label>
              <input ref="audioInput" type="file" accept="audio/*,.wav,.mp3,.m4a,.ogg,.flac" style="display: none" @change="onAudioFilePicked" />
              <button class="btn" type="button" :disabled="uploadingVoice" @click="audioInput?.click()">
                <Upload :size="14" aria-hidden="true" />
                {{ pickedFile ? pickedFile.name : "选择音频文件" }}
              </button>
            </div>
            <div class="field wide">
              <label for="voice-pack-prompt">参考文本（选填）</label>
              <input
                id="voice-pack-prompt"
                v-model="voicePromptText"
                class="input"
                placeholder="音频里说的话；留空也能直接用于 CosyVoice 2 与 Seed-VC"
                :disabled="uploadingVoice"
              />
            </div>
          </div>
          <div class="cluster" style="justify-content: flex-end">
            <button class="btn primary" type="submit" :disabled="uploadingVoice || !pickedFile">
              {{ uploadingVoice ? "转换保存中…" : "上传并保存" }}
            </button>
          </div>
        </form>
      </div>
    </Modal>

    <!-- 本机引擎测试弹窗 -->
    <Modal v-if="testTarget" :title="`测试 · ${shortEngineName(testTarget)}`" @close="closeTestModal">
      <div class="stack" style="gap: 12px">
        <template v-if="testTarget === 'cosyvoice'">
          <div class="field">
            <label for="voice-test-text">测试文本</label>
            <textarea id="voice-test-text" v-model="testText" class="textarea" rows="2" placeholder="输入一句要合成试听的话…" :disabled="testing" />
          </div>
          <div class="field">
            <label for="voice-test-instruct">语气或风格（选填）</label>
            <input id="voice-test-instruct" v-model="testInstruct" class="input" placeholder="如 开心 / 温柔 / 唱歌" :disabled="testing" />
          </div>
        </template>
        <template v-else>
          <div class="field">
            <label>测试音频（可选）</label>
            <input ref="testFileInput" type="file" accept="audio/*,.wav,.mp3,.m4a,.ogg" style="display: none" @change="onTestFilePicked" />
            <div class="cluster" style="gap: 8px">
              <button class="btn" type="button" :disabled="testing" @click="testFileInput?.click()">
                <Upload :size="14" aria-hidden="true" />
                {{ testFile ? testFile.name : "选择自定义音频" }}
              </button>
              <button v-if="testFile" class="btn small ghost" type="button" :disabled="testing" @click="clearTestFile">改用内置样本</button>
            </div>
            <span class="hint">
              {{ testTarget === "whisper" ? "留空则自动使用当前角色参考音或内置样本测试转写。" : "留空则使用内置测试旋律验证 Seed-VC 翻唱链路。" }}
            </span>
          </div>
        </template>

        <div class="cluster" style="gap: 8px">
          <button class="btn primary" type="button" :disabled="testing || (testTarget === 'cosyvoice' && !testText.trim())" @click="runEngineTest">
            <Play :size="14" aria-hidden="true" />
            {{ testing ? "测试中…" : testTarget === "whisper" ? "开始识别测试" : "生成并试听" }}
          </button>
          <button
            v-if="(testTarget === 'whisper' || testTarget === 'cosyvoice') && !allBotsBoundTo(testTarget)"
            class="btn"
            type="button"
            :disabled="busyEngine === testTarget"
            @click="applyToBots(testTarget)"
          >
            设为所有机器人默认
          </button>
        </div>

        <div v-if="testResult" class="stack" style="gap: 8px">
          <div v-if="testResult.transcript" class="event-reply" style="margin: 0">{{ testResult.transcript }}</div>
          <audio v-if="testAudioSrc" :src="testAudioSrc" controls autoplay style="width: 100%" />
          <p class="muted" style="margin: 0; font-size: 12px">
            耗时 {{ testResult.duration_ms }} ms
            <template v-if="testResult.device"> · {{ testResult.device.toUpperCase() }}</template>
            <template v-if="testResult.detail"> · {{ testResult.detail }}</template>
          </p>
        </div>
        <pre v-if="testError" class="operation-error mono" style="margin: 0" aria-live="assertive">{{ testError }}</pre>
      </div>
    </Modal>
  </section>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from "vue";
import { Download, Moon, Play, SlidersHorizontal, Square, Trash2, Upload, Volume2, Zap } from "@lucide/vue";
import AppSelect, { type AppSelectOption } from "./AppSelect.vue";
import Modal from "./Modal.vue";
import {
  applyVoiceEngineSlot,
  deleteVoiceEnginePack,
  getVoiceEngines,
  runVoiceEngineAction,
  saveVoiceEngineSettings,
  testVoiceEngine,
  uploadVoiceEnginePack,
  voiceEngineAudioURL,
  type VoiceEngineID,
  type VoiceEngineMirrorMode,
  type VoiceEngineSnapshot,
  type VoiceEngineState,
  type VoiceEngineStatus,
  type VoiceEngineTestResult,
  type VoicePackItem,
  type WhisperTierStatus
} from "../api";
import { askConfirm } from "../lib/confirm";
import { toastError, toastSuccess } from "../lib/toast";

const emit = defineEmits<{ (event: "changed"): void }>();

const snapshot = ref<VoiceEngineSnapshot | null>(null);
const loading = ref(false);
const loadError = ref("");
const savingSettings = ref(false);
const busyEngine = ref<VoiceEngineID | "">("");

const settingsOpen = ref(false);
const whisperModalOpen = ref(false);
const voicesModalOpen = ref(false);

const testTarget = ref<VoiceEngineID | null>(null);
const testText = ref("你好呀，这是本机 CosyVoice 2 的测试语音喵。");
const testInstruct = ref("");
const testFileInput = ref<HTMLInputElement | null>(null);
const testFile = ref<File | null>(null);
const testing = ref(false);
const testResult = ref<VoiceEngineTestResult | null>(null);
const testError = ref("");
const testAudioSrc = computed(() =>
  testResult.value?.audio_base64 ? `data:${testResult.value.media_type || "audio/wav"};base64,${testResult.value.audio_base64}` : ""
);

const audioInput = ref<HTMLInputElement | null>(null);
const pickedFile = ref<File | null>(null);
const voiceName = ref("");
const voicePromptText = ref("");
const uploadingVoice = ref(false);

const playingVoiceID = ref("");
let previewAudio: HTMLAudioElement | null = null;
let previewObjectURL = "";
let pollTimer: ReturnType<typeof setInterval> | null = null;

const mirrorOptions: AppSelectOption[] = [
  { value: "auto", label: "自动切换（推荐）", hint: "连接异常自动回落 ModelScope / 国内镜像" },
  { value: "mirror", label: "国内镜像加速", hint: "优先走 ModelScope、HF-Mirror 与清华 PyPI" },
  { value: "huggingface", label: "HuggingFace 直连", hint: "适合海外服务器直连官方源" }
];

const idleTimeoutOptions: AppSelectOption[] = [
  { value: "5", label: "5 分钟" },
  { value: "8", label: "8 分钟（默认）" },
  { value: "15", label: "15 分钟" },
  { value: "30", label: "30 分钟" }
];

const whisperEngine = computed(() => snapshot.value?.engines.find((item) => item.id === "whisper") ?? null);
const activeVoice = computed(() => {
  if (!snapshot.value?.voices.length) return null;
  return snapshot.value.voices.find((v) => v.id === snapshot.value?.settings.active_voice_id) ?? snapshot.value.voices[0];
});

const hasTransientActivity = computed(() =>
  Boolean(snapshot.value?.engines.some((engine) => engine.state === "installing" || engine.state === "starting"))
);

watch(hasTransientActivity, (active) => {
  if (active) startPolling();
  else stopPolling();
});

function startPolling(): void {
  if (pollTimer) return;
  pollTimer = setInterval(() => {
    getVoiceEngines()
      .then((next) => {
        const hadInstalling = snapshot.value?.engines.some((item) => item.state === "installing");
        const nowInstalling = next.engines.some((item) => item.state === "installing");
        snapshot.value = next;
        if (hadInstalling && !nowInstalling) emit("changed");
      })
      .catch(() => undefined);
  }, 1200);
}

function stopPolling(): void {
  if (!pollTimer) return;
  clearInterval(pollTimer);
  pollTimer = null;
}

async function refresh(): Promise<void> {
  loading.value = true;
  loadError.value = "";
  try {
    snapshot.value = await getVoiceEngines();
  } catch (error) {
    loadError.value = error instanceof Error ? error.message : "读取本机引擎失败";
  } finally {
    loading.value = false;
  }
}

onMounted(() => {
  refresh().catch(() => undefined);
});

onBeforeUnmount(() => {
  stopPolling();
  stopAudioPreview();
});

function shortEngineName(id: VoiceEngineID): string {
  return { whisper: "Whisper", cosyvoice: "CosyVoice 2", seedvc: "Seed-VC" }[id];
}

function tierShortName(id: string): string {
  return { tiny: "Tiny", small: "Small", turbo: "Turbo" }[id] ?? id;
}

function stateBadgeClass(state: VoiceEngineState): string {
  if (state === "running" || state === "ready") return "accent";
  if (state === "failed") return "danger";
  return "";
}

function stateLabel(engine: VoiceEngineStatus): string {
  switch (engine.state) {
    case "installing":
      return engine.percent ? `安装中 ${engine.percent}%` : "准备中";
    case "starting":
      return "唤醒中";
    case "running":
      return "运行中";
    case "sleeping":
      return "休眠";
    case "ready":
      return "已就绪";
    case "failed":
      return "异常";
    default:
      return "未安装";
  }
}

function engineSummaryLine(engine: VoiceEngineStatus): string {
  if (!engine.installed) {
    return {
      whisper: "离线语音识别 · 可选 Tiny / Small / Turbo",
      cosyvoice: "零样本语音合成 · 按需唤醒，约 2～3 GB 显存",
      seedvc: "伴奏分离 + AI 翻唱 · 按需唤醒，约 4～6 GB 显存"
    }[engine.id];
  }
  const parts: string[] = [];
  if (engine.id === "whisper") {
    parts.push("语音识别", `${tierShortName(engine.selected_tier || "small")} 档`);
  } else if (engine.state === "running") {
    if (engine.device) parts.push(engine.device.toUpperCase());
    if (engine.idle_sleep_at) parts.push(`${formatClock(engine.idle_sleep_at)} 自动休眠`);
  } else if (engine.state === "sleeping") {
    parts.push(engine.id === "cosyvoice" ? "零样本说话" : "AI 翻唱", "0 显存占用");
  }
  if (engine.disk_bytes && engine.disk_bytes > 0) parts.push(formatBytes(engine.disk_bytes));
  const bots = boundBotsFor(engine.id);
  if (bots.length > 0) parts.push(`在用：${bots.join("、")}`);
  else if (engine.id === "seedvc") parts.push("已接入点歌翻唱");
  return parts.join(" · ");
}

async function onMirrorChange(mode: string): Promise<void> {
  if (!snapshot.value) return;
  savingSettings.value = true;
  try {
    snapshot.value = await saveVoiceEngineSettings({
      ...snapshot.value.settings,
      mirror_mode: mode as VoiceEngineMirrorMode
    });
    toastSuccess("已更新下载源");
  } catch (error) {
    toastError(error instanceof Error ? error.message : "保存失败");
  } finally {
    savingSettings.value = false;
  }
}

async function onIdleTimeoutChange(minutesText: string): Promise<void> {
  if (!snapshot.value) return;
  savingSettings.value = true;
  try {
    snapshot.value = await saveVoiceEngineSettings({
      ...snapshot.value.settings,
      idle_timeout_minutes: Number(minutesText) || 8
    });
    toastSuccess(`闲置休眠已设为 ${minutesText} 分钟`);
  } catch (error) {
    toastError(error instanceof Error ? error.message : "保存失败");
  } finally {
    savingSettings.value = false;
  }
}

async function selectOrDownloadWhisperTier(engine: VoiceEngineStatus, tier: WhisperTierStatus): Promise<void> {
  if (!snapshot.value) return;
  if (tier.installed && engine.binary_ready) {
    if (tier.active) return;
    savingSettings.value = true;
    try {
      snapshot.value = await saveVoiceEngineSettings({ ...snapshot.value.settings, whisper_tier: tier.id });
      toastSuccess(`已切换 Whisper 为 ${tierShortName(tier.id)}`);
    } catch (error) {
      toastError(error instanceof Error ? error.message : "切换失败");
    } finally {
      savingSettings.value = false;
    }
    return;
  }
  whisperModalOpen.value = false;
  await doAction("whisper", "install", tier.id);
}

async function doAction(
  engine: VoiceEngineID,
  action: "install" | "cancel" | "uninstall" | "wakeup" | "sleep",
  tier?: string
): Promise<void> {
  busyEngine.value = engine;
  try {
    snapshot.value = await runVoiceEngineAction({ engine, action, tier });
    if (action === "install") toastSuccess("已开始后台下载与配置");
    else if (action === "wakeup") toastSuccess("已唤醒就绪");
    else if (action === "sleep") toastSuccess("已休眠并释放显存");
    else if (action === "uninstall") {
      toastSuccess("已卸载并清理磁盘");
      emit("changed");
    }
  } catch (error) {
    toastError(error instanceof Error ? error.message : "操作失败");
  } finally {
    busyEngine.value = "";
  }
}

async function confirmUninstall(engine: VoiceEngineStatus): Promise<void> {
  const confirmed = await askConfirm({
    title: `卸载「${shortEngineName(engine.id)}」`,
    message: `确定停止进程并删除本机权重与隔离环境吗？卸载后随时可重新一键安装。`,
    confirmLabel: "卸载",
    danger: true
  });
  if (!confirmed) return;
  await doAction(engine.id, "uninstall");
}

function targetBuiltinProfile(engine: VoiceEngineID): string {
  return engine === "whisper" ? "builtin:whisper-cli" : engine === "cosyvoice" ? "builtin:cosyvoice" : "";
}

function boundBotsFor(engine: VoiceEngineID): string[] {
  const target = targetBuiltinProfile(engine);
  if (!target || !snapshot.value) return [];
  return snapshot.value.slot_bindings
    .filter((item) => (engine === "whisper" ? item.stt_profile === target : item.tts_profile === target))
    .map((item) => item.bot_name || item.bot_id);
}

function allBotsBoundTo(engine: VoiceEngineID): boolean {
  const total = snapshot.value?.slot_bindings.length ?? 0;
  return total > 0 && boundBotsFor(engine).length === total;
}

async function applyToBots(engine: VoiceEngineID): Promise<void> {
  busyEngine.value = engine;
  try {
    snapshot.value = await applyVoiceEngineSlot({ engine, overwrite: true });
    toastSuccess(engine === "whisper" ? "已设为机器人默认语音识别" : "已设为机器人默认语音合成");
    emit("changed");
  } catch (error) {
    toastError(error instanceof Error ? error.message : "切换失败");
  } finally {
    busyEngine.value = "";
  }
}

function onAudioFilePicked(event: Event): void {
  const input = event.target as HTMLInputElement;
  const file = input.files?.[0] ?? null;
  pickedFile.value = file;
  if (file && !voiceName.value.trim()) voiceName.value = file.name.replace(/\.[^.]+$/, "");
}

async function submitVoiceUpload(): Promise<void> {
  if (!pickedFile.value) return;
  uploadingVoice.value = true;
  try {
    const fd = new FormData();
    fd.append("file", pickedFile.value);
    fd.append("name", voiceName.value.trim() || "角色参考音");
    fd.append("prompt_text", voicePromptText.value.trim());
    snapshot.value = await uploadVoiceEnginePack(fd);
    pickedFile.value = null;
    voiceName.value = "";
    voicePromptText.value = "";
    if (audioInput.value) audioInput.value.value = "";
    toastSuccess("已保存角色参考音");
  } catch (error) {
    toastError(error instanceof Error ? error.message : "上传失败");
  } finally {
    uploadingVoice.value = false;
  }
}

async function setActiveVoice(id: string): Promise<void> {
  if (!snapshot.value) return;
  savingSettings.value = true;
  try {
    snapshot.value = await saveVoiceEngineSettings({ ...snapshot.value.settings, active_voice_id: id });
    toastSuccess("已切换默认声线");
  } catch (error) {
    toastError(error instanceof Error ? error.message : "切换失败");
  } finally {
    savingSettings.value = false;
  }
}

async function removeVoice(pack: VoicePackItem): Promise<void> {
  const confirmed = await askConfirm({
    title: "删除参考音频",
    message: `确定删除声线「${pack.name}」吗？`,
    confirmLabel: "删除",
    danger: true
  });
  if (!confirmed) return;
  if (playingVoiceID.value === pack.id) stopAudioPreview();
  try {
    snapshot.value = await deleteVoiceEnginePack(pack.id);
    toastSuccess("已删除");
  } catch (error) {
    toastError(error instanceof Error ? error.message : "删除失败");
  }
}

function stopAudioPreview(): void {
  if (previewAudio) {
    previewAudio.pause();
    previewAudio = null;
  }
  if (previewObjectURL) {
    URL.revokeObjectURL(previewObjectURL);
    previewObjectURL = "";
  }
  playingVoiceID.value = "";
}

async function togglePreview(id: string): Promise<void> {
  if (playingVoiceID.value === id) {
    stopAudioPreview();
    return;
  }
  stopAudioPreview();
  playingVoiceID.value = id;
  try {
    const resp = await fetch(voiceEngineAudioURL(id));
    if (!resp.ok) throw new Error("试听音频加载失败");
    const blob = await resp.blob();
    if (playingVoiceID.value !== id) return;
    previewObjectURL = URL.createObjectURL(blob);
    const audio = new Audio(previewObjectURL);
    previewAudio = audio;
    audio.addEventListener("ended", () => {
      if (playingVoiceID.value === id) stopAudioPreview();
    });
    await audio.play();
  } catch (error) {
    stopAudioPreview();
    toastError(error instanceof Error ? error.message : "浏览器无法播放该音频");
  }
}

function formatBytes(bytes: number): string {
  if (!bytes || bytes <= 0) return "0 B";
  const units = ["B", "KB", "MB", "GB"];
  let value = bytes;
  let unit = 0;
  while (value >= 1024 && unit < units.length - 1) {
    value /= 1024;
    unit++;
  }
  return `${value >= 100 || unit === 0 ? Math.round(value) : value.toFixed(1)} ${units[unit]}`;
}

function formatClock(iso: string): string {
  const date = new Date(iso);
  if (Number.isNaN(date.getTime())) return "";
  return date.toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" });
}

function openTestModal(engine: VoiceEngineID): void {
  testTarget.value = engine;
  testResult.value = null;
  testError.value = "";
  testFile.value = null;
  if (testFileInput.value) testFileInput.value.value = "";
}

function closeTestModal(): void {
  testTarget.value = null;
  testResult.value = null;
  testError.value = "";
  testFile.value = null;
}

function onTestFilePicked(event: Event): void {
  const input = event.target as HTMLInputElement;
  testFile.value = input.files?.[0] ?? null;
}

function clearTestFile(): void {
  testFile.value = null;
  if (testFileInput.value) testFileInput.value.value = "";
}

async function runEngineTest(): Promise<void> {
  if (!testTarget.value) return;
  testing.value = true;
  testResult.value = null;
  testError.value = "";
  try {
    testResult.value = await testVoiceEngine({
      engine: testTarget.value,
      text: testTarget.value === "cosyvoice" ? testText.value : undefined,
      instruct: testTarget.value === "cosyvoice" ? testInstruct.value : undefined,
      file: testTarget.value !== "cosyvoice" ? testFile.value : undefined
    });
    refresh().catch(() => undefined);
  } catch (error) {
    testError.value = error instanceof Error ? error.message : "测试失败";
  } finally {
    testing.value = false;
  }
}
</script>

<style scoped>
.engine-row-title {
  flex-wrap: nowrap;
  white-space: nowrap;
}

.engine-row-name {
  overflow: hidden;
  text-overflow: ellipsis;
}

.engine-row-badge {
  flex-shrink: 0;
  white-space: nowrap;
}

.compact-progress {
  display: flex;
  flex-direction: column;
  gap: 4px;
  margin-top: 6px;
}

.compact-progress-track {
  height: 4px;
  border-radius: 999px;
  background: var(--surface-2);
  overflow: hidden;
  max-width: 360px;
}

.compact-progress-fill {
  height: 100%;
  border-radius: 999px;
  background: var(--accent);
  transition: width 0.3s ease;
}

.compact-progress-text {
  font-size: 11.5px;
  color: var(--muted);
}

.compact-error {
  color: var(--err);
}
</style>
