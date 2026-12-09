<!-- Copyright (c) 2025-now SuInk.
     Licensed under the Limited Redistribution License in the repository root. -->

<template>
  <section class="download-cache-settings">
    <div class="card-header" style="justify-content: flex-end">
      <button class="btn small ghost" type="button" :disabled="loading || saving" title="刷新网络代理" aria-label="刷新网络代理" @click="load">
        <RefreshCw :size="14" aria-hidden="true" />
      </button>
    </div>
    <form class="card-body form-grid" @submit.prevent="save">
      <p v-if="error" class="error field wide" role="alert">{{ error }}</p>
      <p v-if="settings?.notice" class="restart-banner field wide" role="status">{{ settings.notice }}</p>
      <div class="field wide">
        <label for="network-proxy-url">代理地址</label>
        <input
          id="network-proxy-url"
          v-model="draft"
          class="input mono"
          placeholder="留空直连，例如 http://127.0.0.1:7890 或 socks5://127.0.0.1:1080"
          autocomplete="off"
          spellcheck="false"
          :disabled="loading || saving"
        />
        <span v-if="envActive" class="hint">当前留空，正在使用环境变量 <code>{{ envName }}</code> 提供的 <code>{{ settings?.env_url }}</code>；在这里填写后以这里为准。</span>
        <span class="hint">支持 http、https、socks5、socks5h，可带账号密码；保存后密码以 ****** 显示，不改就原样保存。</span>
      </div>
      <p class="hint field wide">
        填了地址后，Diana 的所有对外请求都经它出站：模型接口、链接解析和 yt-dlp、音乐、Telegram、网页抓取、系统更新等。本机和局域网地址（127.0.0.1、192.168.x.x、Docker 服务名）始终直连。
        Diana 不做分流，哪些网站走代理、走哪个节点，请在代理软件（如 Clash）的规则里配置。
      </p>
      <div class="field wide">
        <div class="cluster">
          <button class="btn primary" type="submit" :disabled="loading || saving || !dirty">
            <Save :size="15" aria-hidden="true" />
            {{ saving ? "保存中…" : "保存" }}
          </button>
          <button class="btn" type="button" :disabled="loading || testing || (!draft.trim() && !envActive)" @click="test">
            <Activity :size="15" aria-hidden="true" />
            {{ testing ? "测试中…" : "测试出口" }}
          </button>
        </div>
      </div>
      <p v-if="result" class="hint field wide" :class="result.ok ? '' : 'err-text'" role="status">
        <span v-if="result.ok">出口 IP <span class="mono">{{ result.ip || "未知" }}</span> · 地区 {{ result.location || "未知" }} · {{ result.latency_ms }} ms</span>
        <span v-else>测试失败：{{ result.error }}</span>
      </p>
    </form>
  </section>
</template>

<script setup lang="ts">
import { computed, onMounted, ref } from "vue";
import { Activity, RefreshCw, Save } from "@lucide/vue";
import { getNetworkProxy, saveNetworkProxy, testNetworkProxy, type NetworkProxySettings, type NetworkProxyTestResult } from "../api";
import { toastSuccess } from "../lib/toast";

const settings = ref<NetworkProxySettings | null>(null);
const draft = ref("");
const loading = ref(false);
const saving = ref(false);
const testing = ref(false);
const error = ref("");
const result = ref<NetworkProxyTestResult | null>(null);

const dirty = computed(() => settings.value !== null && draft.value.trim() !== settings.value.url);
const envActive = computed(() => !draft.value.trim() && (settings.value?.source ?? "").startsWith("env:"));
const envName = computed(() => (settings.value?.source ?? "").replace(/^env:/, ""));

function apply(next: NetworkProxySettings) {
  settings.value = next;
  draft.value = next.url;
}

async function load() {
  loading.value = true;
  error.value = "";
  try {
    apply(await getNetworkProxy());
  } catch (err) {
    error.value = err instanceof Error ? err.message : String(err);
  } finally {
    loading.value = false;
  }
}

async function save() {
  saving.value = true;
  error.value = "";
  try {
    apply(await saveNetworkProxy(draft.value.trim()));
    result.value = null;
    toastSuccess(draft.value ? "网络代理已保存，之后的对外请求经它出站" : "已清空网络代理，对外请求直连");
  } catch (err) {
    error.value = err instanceof Error ? err.message : String(err);
  } finally {
    saving.value = false;
  }
}

// 测的是输入框里的地址，没保存也能先试；留空时测环境变量提供的那条。
async function test() {
  testing.value = true;
  result.value = null;
  try {
    result.value = await testNetworkProxy(draft.value.trim());
  } catch (err) {
    result.value = { ok: false, error: err instanceof Error ? err.message : String(err) };
  } finally {
    testing.value = false;
  }
}

onMounted(load);
</script>
