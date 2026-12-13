<!-- Copyright (c) 2025-now SuInk.
     Licensed under the Limited Redistribution License in the repository root. -->

<template>
  <section class="card">
    <div class="card-header">
      <div><h2>访问地址</h2><span class="card-sub">本机网卡上的地址和服务监听的端口。</span></div>
      <button class="btn small ghost" type="button" :disabled="networkLoading" aria-label="刷新访问地址" @click="loadNetwork(false)"><RefreshCw :size="14" /></button>
    </div>
    <div class="card-body stack">
      <LoadingSkeleton v-if="networkLoading && !network" kind="form" :count="3" label="正在探测本机地址" />
      <div v-else-if="networkError" class="operation-error" role="alert">{{ networkError }} <button class="btn small" @click="loadNetwork(false)">重试</button></div>
      <template v-else-if="network">
        <div class="info-row"><span class="muted info-label">监听</span><span class="mono info-value">{{ network.listen_host || "所有地址" }} : {{ network.port }}</span></div>
        <div class="info-row"><span class="muted info-label">主机名</span><span class="mono info-value">{{ network.hostname || "—" }}</span></div>
        <p v-if="network.container" class="hint">运行在 Docker 容器里：下面是容器内部的地址，从局域网访问要用宿主机地址和映射出来的端口。</p>
        <div v-for="group in addressGroups" :key="group.scope" class="address-group">
          <span class="address-group-label">{{ group.label }}</span>
          <div v-for="addr in group.items" :key="addr.interface + addr.ip" class="address-row">
            <span class="mono address-ip">{{ addr.ip }}</span>
            <span class="muted address-iface">{{ addr.interface }} · {{ addr.family }}</span>
            <span class="address-url">
              <a v-if="addr.url" :href="addr.url" target="_blank" rel="noopener" class="mono">{{ addr.url }}</a>
              <span v-else class="muted">{{ addr.scope === "link_local" ? "链路本地，不可直接访问" : "未监听此地址" }}</span>
            </span>
            <button v-if="addr.url" class="btn small ghost" type="button" :aria-label="`复制 ${addr.url}`" @click="copy(addr.url)"><Copy :size="13" /></button>
          </div>
        </div>
        <div class="address-group">
          <span class="address-group-label">公网出口</span>
          <div class="address-row" :class="{ 'public-prompt': !network.public?.ip }">
            <template v-if="network.public?.ip">
              <span class="mono address-ip">{{ network.public.ip }}</span>
              <span class="muted address-iface">{{ formatTime(network.public.checked_at) }}</span>
              <span class="address-url"><span class="mono">{{ network.public.url }}</span></span>
            </template>
            <span v-else-if="network.public?.error" class="operation-error address-url">{{ network.public.error }}</span>
            <span v-else class="muted address-url">探测会访问 ipify 等外部服务，默认不查。</span>
            <button class="btn small" type="button" :disabled="networkLoading" @click="loadNetwork(true)">{{ network.public ? "重新探测" : "探测公网地址" }}</button>
          </div>
          <p class="hint">公网出口地址只说明从外面看你是谁；能不能从外网连进来，还取决于路由器端口映射和防火墙。</p>
        </div>
      </template>
    </div>
  </section>
</template>

<script setup lang="ts">
import { computed, onMounted, ref } from "vue";
import { Copy, RefreshCw } from "@lucide/vue";
import LoadingSkeleton from "./LoadingSkeleton.vue";
import { getNetworkInfo, type NetworkSnapshot } from "../api";
import { formatTime } from "../lib/format";
import { toastError, toastSuccess } from "../lib/toast";

const network = ref<NetworkSnapshot | null>(null);
const networkLoading = ref(false);
const networkError = ref("");

const scopeLabels = { loopback: "本机", lan: "局域网", public: "网卡上的公网地址", link_local: "链路本地" } as const;
const addressGroups = computed(() =>
  (["loopback", "lan", "public", "link_local"] as const)
    .map((scope) => ({ scope, label: scopeLabels[scope], items: (network.value?.addresses ?? []).filter((addr) => addr.scope === scope) }))
    .filter((group) => group.items.length)
);

async function loadNetwork(withPublic: boolean) {
  networkLoading.value = true;
  networkError.value = "";
  try {
    // 已经探测过公网的，刷新时继续带上，不让结果凭空消失。
    const wantPublic = withPublic || !!network.value?.public;
    network.value = await getNetworkInfo({ public: wantPublic, force: withPublic });
  } catch (e) {
    networkError.value = e instanceof Error ? e.message : "探测失败";
  } finally {
    networkLoading.value = false;
  }
}

async function copy(text: string) {
  try {
    await navigator.clipboard.writeText(text);
    toastSuccess("已复制");
  } catch {
    toastError("复制失败");
  }
}

onMounted(() => loadNetwork(false));
</script>

<style scoped>
.address-group { display: flex; flex-direction: column; gap: 6px; }
.address-group-label { font-size: 12px; font-weight: 600; color: var(--text-muted, var(--muted)); }
.address-row { display: grid; grid-template-columns: minmax(110px, 0.9fr) minmax(90px, 0.7fr) minmax(0, 2fr) auto; align-items: center; gap: 10px; font-size: 13px; }
.address-ip { font-weight: 600; word-break: break-all; }
.address-iface { font-size: 12px; }
.address-url { min-width: 0; word-break: break-all; }
.public-prompt { grid-template-columns: minmax(0, 1fr) auto; }
@media (max-width: 720px) {
  .address-row { grid-template-columns: minmax(0, 1fr) auto; }
  .address-iface, .address-url { grid-column: 1 / -1; }
  .address-row .btn { grid-column: 2; grid-row: 1; }
  .public-prompt .address-url { grid-column: 1; }
}
</style>
