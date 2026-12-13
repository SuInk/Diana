<!-- Copyright (c) 2025-now SuInk.
     Licensed under the Limited Redistribution License in the repository root. -->

<template>
  <section class="download-cache-settings">
    <form class="card-body form-grid" @submit.prevent="save">
      <p v-if="error" class="error field wide" role="alert">{{ error }}</p>
      <div class="field wide">
        <div class="proxy-heading">
          <label for="network-proxy-url">代理地址</label>
          <button class="btn small ghost" type="button" :disabled="loading || saving" title="刷新网络代理" aria-label="刷新网络代理" @click="load">
            <RefreshCw :size="14" aria-hidden="true" />
          </button>
        </div>
        <input
          id="network-proxy-url"
          v-model="draft"
          class="input mono"
          placeholder="例如 http://127.0.0.1:7890"
          autocomplete="off"
          spellcheck="false"
          :disabled="loading || saving"
        />
        <span class="hint">支持 HTTP、HTTPS、SOCKS5 和 SOCKS5H。保留 ****** 可沿用原密码。</span>
      </div>
      <div class="field wide">
        <div class="cluster">
          <button class="btn primary" type="submit" :disabled="loading || saving || !dirty">
            <Save :size="15" aria-hidden="true" />
            {{ saving ? "保存中…" : "保存" }}
          </button>
          <button class="btn" type="button" :disabled="loading || testing || !draft.trim()" @click="test">
            <Activity :size="15" aria-hidden="true" />
            {{ testing ? "测试中…" : "测试出口" }}
          </button>
        </div>
      </div>
      <p v-if="result" class="hint field wide" :class="result.ok ? '' : 'err-text'" role="status">
        <span v-if="result.ok">出口 IP <span class="mono">{{ result.ip || "未知" }}</span> · 地区 {{ result.location || "未知" }} · {{ result.latency_ms }} ms</span>
        <span v-else>测试失败：{{ result.error }}</span>
      </p>
      <AppDisclosure v-if="settings?.notice" id="proxy-migration" class="field wide" title="查看代理迁移详情">
        <span class="hint">{{ settings.notice }}</span>
      </AppDisclosure>
    </form>
  </section>
</template>

<script setup lang="ts">
import { computed, onMounted, ref } from "vue";
import { Activity, RefreshCw, Save } from "@lucide/vue";
import { getNetworkProxy, saveNetworkProxy, testNetworkProxy, type NetworkProxySettings, type NetworkProxyTestResult } from "../api";
import AppDisclosure from "./AppDisclosure.vue";
import { toastSuccess } from "../lib/toast";

const settings = ref<NetworkProxySettings | null>(null);
const draft = ref("");
const loading = ref(false);
const saving = ref(false);
const testing = ref(false);
const error = ref("");
const result = ref<NetworkProxyTestResult | null>(null);

const dirty = computed(() => settings.value !== null && draft.value.trim() !== settings.value.url);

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
    toastSuccess(draft.value ? "网络代理已保存" : "网络代理已关闭");
  } catch (err) {
    error.value = err instanceof Error ? err.message : String(err);
  } finally {
    saving.value = false;
  }
}

// 测的是输入框里的地址，没保存也能先试。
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

<style scoped>
.proxy-heading { display: flex; align-items: center; justify-content: space-between; }
.proxy-heading label { font-weight: 600; font-size: 12.5px; color: var(--text-secondary); }
.app-disclosure { align-items: flex-start; overflow-wrap: anywhere; }
</style>
