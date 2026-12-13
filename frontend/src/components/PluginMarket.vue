<!-- Copyright (c) 2025-now SuInk.
     Licensed under the Limited Redistribution License in the repository root. -->

<template>
  <section class="market" aria-label="插件市场">
    <header class="market-tools">
      <div class="plugin-search">
        <Search :size="15" aria-hidden="true" />
        <input v-model="query" class="input" type="search" aria-label="搜索市场" placeholder="搜索插件、作者或用途" />
      </div>
      <div class="segmented categories" role="group" aria-label="插件分类">
        <button v-for="item in categories" :key="item" type="button" :class="{active: category === item}"
          :aria-pressed="category === item" @click="category = item">{{ item || "全部" }}</button>
      </div>
      <button class="btn contribute" type="button" @click="contributing = true">
        <GitPullRequest :size="15" aria-hidden="true" />投稿插件
      </button>
    </header>
    <div v-if="error" class="market-error" role="alert">
      {{ error }} <button type="button" class="btn small" @click="emit('reload')">重新加载</button>
    </div>
    <div v-if="entries.length" class="market-grid">
      <article v-for="entry in entries" :key="entry.id" class="plugin-card">
        <header class="market-head">
          <span class="market-icon" :data-category="entry.category">
            <component :is="icons[entry.category] || Puzzle" :size="21" aria-hidden="true" />
          </span>
          <div>
            <h2>{{ entry.name }}</h2>
            <span class="hint">{{ entry.author }} · v{{ entry.version }}</span>
          </div>
          <span class="badge">{{ entry.category }}</span>
        </header>
        <p>{{ entry.description }}</p>
        <div class="example"><MessageSquare :size="14" aria-hidden="true" />{{ entry.example }}</div>
        <footer>
          <button class="plugin-perms-head" type="button" @click="details = entry">
            <Shield :size="14" aria-hidden="true" />查看权限 · {{ entry.permissions.length }}
          </button>
          <button v-if="isCurrent(entry)" type="button"
            class="btn small" @click="emit('manage',entry)">
            <Check :size="14" aria-hidden="true" />已安装 · 管理
          </button>
          <button v-else class="btn small primary" type="button" :disabled="loading || !!error" @click="emit('preview',entry)">
            <Download :size="14" aria-hidden="true" />{{ installed.has(entry.id) ? "比较版本" : "安装" }}
          </button>
        </footer>
      </article>
    </div>
    <EmptyState v-else title="没有匹配的市场插件">
      <button type="button" class="btn small" @click="query = ''; category = ''">清除筛选</button>
    </EmptyState>
    <Modal v-if="details" :title="details.name + ' · 权限与来源'" @close="details = null">
      <p>{{ details.author }} · {{ details.id }} · v{{ details.version }}</p>
      <p class="hint">权限由作者声明。插件可能引导模型使用其他已开放的工具，请先核对来源和内容。</p>
      <ul>
        <li v-for="id in details.permissions" :key="id">
          {{ permissionNames[id] || id }} <code v-if="permissionNames[id]">{{ id }}</code>
        </li>
      </ul>
      <a v-if="details.repository" :href="details.repository" target="_blank" rel="noreferrer">查看 GitHub 源码</a>
      <template v-else>
        <strong>随版本提供的插件全文</strong>
        <p class="instructions">{{ details.instructions }}</p>
      </template>
      <template #footer><button class="btn" type="button" @click="details = null">关闭</button></template>
    </Modal>
    <Modal v-if="contributing" title="投稿插件" @close="contributing = false">
      <p>在 Diana 仓库的市场目录里新增一项，通过 GitHub 提交 Pull Request。</p>
      <p>文字插件直接提供说明。带脚本或服务的插件请提供固定到提交的 GitHub 链接，列出所需权限和使用示例。</p>
      <p class="hint">投稿经审核合并后，随新版控制台一起上架。</p>
      <template #footer>
        <a class="btn primary" href="https://github.com/SuInk/Diana/blob/main/docs/plugin-market.md" target="_blank" rel="noreferrer">
          查看投稿指南 <ExternalLink :size="14" aria-hidden="true" />
        </a>
      </template>
    </Modal>
  </section>
</template>

<script setup lang="ts">
import { computed, ref, type Component } from "vue";
import { CalendarDays, Check, Download, ExternalLink, FileText, Gamepad2, GitPullRequest, Languages, MessageSquare, Puzzle, Search, Shield } from "@lucide/vue";
import type { PluginState } from "../api";
import { filterMarket, market, matchesMarketSource, type MarketEntry } from "../market/catalog";
import EmptyState from "./EmptyState.vue";
import Modal from "./Modal.vue";

const props = defineProps<{plugins: PluginState[]; loading: boolean; error: string}>();
const emit = defineEmits<{preview: [entry: MarketEntry]; manage: [entry: MarketEntry]; reload: []}>();
const query = ref("");
const category = ref("");
const contributing = ref(false);
const details = ref<MarketEntry | null>(null);
const categories = ["", ...new Set(market.map(entry => entry.category))];
const icons: Record<string, Component> = { 效率: FileText, 生活: CalendarDays, 语言: Languages, 娱乐: Gamepad2 };
const permissionNames: Record<string, string> = { "message:read": "读取消息内容与历史", "llm:generate": "调用模型生成内容" };
const entries = computed(() => filterMarket(market, query.value, category.value));
const installed = computed(() => new Map(props.plugins.filter(p => p.installed).map(p => [p.manifest.id, p])));

function isCurrent(entry: MarketEntry): boolean {
  const plugin = installed.value.get(entry.id);
  if (plugin?.manifest.version !== entry.version || !matchesMarketSource(entry, plugin.repo_source)) return false;
  return !entry.repository || entry.repository.split("/").pop() === plugin.repo_source?.commit;
}
</script>

<style scoped>
.market-tools, .market-head, .market-icon, .example, footer, .plugin-perms-head {
  display: flex;
  align-items: center;
  gap: 10px;
}
.market-tools { flex-wrap: wrap; margin-bottom: 18px; }
.contribute, .market-head .badge { margin-left: auto; }
.categories { max-width: 100%; overflow-x: auto; }
.categories button { white-space: nowrap; }
.market-grid { display: grid; grid-template-columns: repeat(auto-fit, minmax(min(100%, 330px), 1fr)); gap: 16px; }
.market-grid .plugin-card { padding: 20px; gap: 14px; }
.market-icon {
  width: 42px; height: 42px; flex: none; border-radius: 12px;
  justify-content: center; color: var(--accent); background: var(--accent-soft);
}
.market-icon[data-category="生活"] { color: #b97128; background: #df92241a; }
.market-icon[data-category="语言"] { color: #5081bb; background: #5081bb19; }
.market-icon[data-category="娱乐"] { color: #9966c0; background: #9966c019; }
.market-head h2 { font-size: 16px; margin: 0 0 3px; }
.market-grid p, .instructions { font-size: 13px; line-height: 1.7; margin: 0; overflow-wrap: anywhere; }
.instructions { margin-top: 10px; white-space: pre-wrap; }
.example { margin-top: auto; padding: 10px 12px; border-radius: 9px; background: var(--surface-2); color: var(--muted); font-size: 12px; }
.example svg { flex: none; }
footer { justify-content: space-between; flex-wrap: wrap; }
.plugin-perms-head { gap: 6px; font-size: 12px; }
.market-error { margin-bottom: 14px; }
@media (max-width: 720px) {
  .plugin-search { max-width: none; }
  .categories { order: 1; width: 100%; }
  .categories button { flex: 1; }
}
</style>
