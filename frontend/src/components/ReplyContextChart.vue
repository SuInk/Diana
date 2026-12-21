<!-- Copyright (c) 2025-now SuInk.
     Licensed under the Limited Redistribution License in the repository root. -->

<template>
  <!-- 这台机器人各会话上一轮主回复第一步实际发给模型的请求，平均成一次。从上到下就是
       请求里的顺序，每块一个整宽方框，颜色分三类，由后端按消息身份判定。 -->
  <section class="rc">
    <header class="rc-head">
      <h3>请求构成</h3>
      <span class="rc-sub"><template v-if="demo">以下为演示数据。</template>取每个群聊和私聊最近一次主回复的首个请求，按发送顺序展示各部分的平均 token 数。</span>
    </header>
    <p v-if="loadError" role="alert" class="error-text">{{ loadError }}</p>
    <p v-else-if="loading && !breakdown" class="hint">正在读取…</p>
    <p v-else-if="!profile" class="hint">先保存这台机器人，再回来看。</p>
    <p v-else-if="!breakdown" class="hint">最近 24 小时还没有主回复请求。机器人在群里或私聊回复过一次之后，这里就能看到请求构成。</p>
    <template v-else>
      <dl class="rc-stats">
        <div><dt>平均一次</dt><dd class="mono"><BigNumber :value="breakdown.total_tokens" /><span> / 上限 <BigNumber :value="breakdown.context_window" />（{{ percentOf(breakdown.total_tokens, breakdown.context_window) }}）</span></dd></div>
        <div><dt>本轮新发</dt><dd class="mono"><BigNumber :value="breakdown.new_tokens" /><span><template v-if="rebuilt && continued">（仅统计 {{ continued }} 个续接会话）</template><template v-else>（{{ percentOf(breakdown.new_tokens, breakdown.total_tokens) }}）</template></span></dd></div>
        <div v-if="breakdown.input_tokens"><dt>供应商实计</dt><dd class="mono"><BigNumber :value="breakdown.input_tokens" /><span>，命中缓存 <BigNumber :value="breakdown.cached_tokens ?? 0" />（{{ percentOf(breakdown.cached_tokens ?? 0, breakdown.input_tokens) }}）</span></dd></div>
      </dl>
      <p v-if="rebuilt && !continued" class="hint">所有会话都是首次请求或从头重发，本轮全部算作新发。</p>
      <div class="rc-stack" role="list">
        <div v-for="segment in breakdown.segments" :key="segment.kind + segment.name" role="listitem" class="rc-block" :class="segment.kind"
          :style="{minHeight: `${blockHeight(segment)}px`}">
          <strong>{{ segment.name }}</strong>
          <span><BigNumber :value="segment.tokens" /> token · {{ percentOf(segment.tokens, breakdown.total_tokens) }} · 本轮新发 <BigNumber :value="segment.new_tokens" /></span>
        </div>
      </div>
      <ul class="rc-legend">
        <li><i class="rc-swatch prefix"></i>工具、系统提示和常驻资料</li>
        <li><i class="rc-swatch history"></i>最近消息</li>
        <li><i class="rc-swatch changing"></i>本轮内容</li>
      </ul>
      <p class="hint">
        <template v-if="hasTranscript">从「最近消息」到「最后消息」合在一条消息里发送，图中分开展示。</template>「本轮新发」从第一条有变化的消息开始计算，整条及之后的消息都算新发。缓存命中量以供应商实计为准。
      </p>
      <p class="hint">
        最近 24 小时共 {{ breakdown.sessions }} 个会话<template v-if="rebuilt && continued">，其中 {{ rebuilt }} 个首次请求或从头重发，未计入「本轮新发」</template><template v-if="breakdown.saved_at">。最近更新于 {{ formatTime(breakdown.saved_at) }}</template>。
      </p>
    </template>
  </section>
</template>

<script setup lang="ts">
import { computed, ref, watch } from "vue";
import BigNumber from "./BigNumber.vue";
import { getReplyContext, type ReplyContextBreakdown, type ReplyContextSegment } from "../api";

const props = defineProps<{ profile: string }>();

const demo = import.meta.env.VITE_DEMO_MODE === "true";
const breakdown = ref<ReplyContextBreakdown | null>(null);
const loading = ref(false);
const loadError = ref("");

const hasTranscript = computed(() => breakdown.value?.segments.some(segment => segment.name === "最近消息"));
const rebuilt = computed(() => breakdown.value?.rebuilt_sessions ?? 0);
const continued = computed(() => (breakdown.value?.sessions ?? 0) - rebuilt.value);

const stackHeight = 360;
const rowHeight = 52;
function blockHeight(segment: ReplyContextSegment): number {
  return Math.max(rowHeight, Math.round((stackHeight * segment.tokens) / (breakdown.value?.total_tokens || 1)));
}

function percentOf(value: number, total: number): string {
  if (!total) return "0%";
  const percent = (100 * value) / total;
  return `${percent < 10 ? percent.toFixed(1) : Math.round(percent)}%`;
}

function formatTime(value: string): string {
  const date = new Date(value);
  return Number.isNaN(date.getTime()) ? value : date.toLocaleString();
}

async function load(): Promise<void> {
  if (!props.profile) return;
  loading.value = true;
  loadError.value = "";
  try {
    breakdown.value = (await getReplyContext(props.profile)).breakdown ?? null;
  } catch (error) {
    loadError.value = error instanceof Error ? error.message : "读取失败";
  } finally {
    loading.value = false;
  }
}

watch(() => props.profile, () => {
  breakdown.value = null;
  void load();
}, { immediate: true });
</script>

<style scoped>
.rc{display:flex;flex-direction:column;gap:12px}
.rc .hint{color:var(--muted);font-size:12px;margin:0}
.rc-head h3{margin:0;font-size:15px}
.rc-sub{display:block;margin-top:4px;color:var(--muted);font-size:12.5px}
.rc-stats{display:flex;flex-wrap:wrap;gap:6px 20px;margin:0}
.rc-stats div{display:flex;align-items:baseline;gap:8px}.rc-stats dt{color:var(--muted);font-size:12px}.rc-stats dd{margin:0;font-size:13px;color:var(--text)}.rc-stats dd span{color:var(--muted)}
.rc-stack{display:flex;flex-direction:column;gap:8px}
.rc-block{box-sizing:border-box;display:flex;flex-direction:column;align-items:center;justify-content:center;gap:2px;padding:6px 12px;border:1px solid;border-radius:6px;text-align:center;overflow:hidden}
.rc-block strong{font-size:14px;font-weight:600}
.rc-block span{font-size:12.5px}
.prefix{background:var(--surface-2);border-color:var(--border-strong);color:var(--text)}
.history{background:var(--ok-soft);border-color:color-mix(in srgb,var(--ok) 45%,transparent);color:color-mix(in srgb,var(--ok) 75%,var(--text))}
.changing{background:var(--warn-soft);border-color:color-mix(in srgb,var(--warn) 40%,transparent);color:color-mix(in srgb,var(--warn) 70%,var(--text))}
.rc-block span{color:var(--text-secondary)}
.rc-legend{display:flex;flex-wrap:wrap;gap:6px 28px;margin:0;padding:0;list-style:none;font-size:12.5px;color:var(--text)}
.rc-legend li{display:flex;align-items:center;gap:8px}
.rc-swatch{display:inline-block;width:14px;height:14px;border-radius:3px;border-width:1px;border-style:solid}
.error-text{color:var(--danger)}
</style>
