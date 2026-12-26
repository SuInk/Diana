<!-- Copyright (c) 2025-now SuInk.
     Licensed under the Limited Redistribution License in the repository root. -->

<template>
  <div>
    <header class="view-header">
      <div class="view-title">
        <p>按时间、模型、群和用途统计 Token 与花费，花费按模型单价折算</p>
      </div>
      <div class="view-actions">
        <button v-if="dirty" class="btn" type="button" :disabled="saving" @click="resetDraft">放弃修改</button>
        <button v-if="dirty" class="btn primary" type="button" :disabled="saving" @click="save">
          <Save :size="15" aria-hidden="true" />
          {{ saving ? "保存中…" : "保存设置" }}
        </button>
        <button class="btn" type="button" :disabled="loading" @click="loadAll">
          <RefreshCw :size="15" :class="{ spin: loading }" aria-hidden="true" />
          刷新
        </button>
      </div>
    </header>

    <div class="stack">
      <div class="billing-toolbar">
        <div class="segmented" role="tablist" aria-label="用量页分区">
          <button v-for="item in tabs" :key="item.id" type="button" role="tab" :aria-selected="tab === item.id" :class="{ active: tab === item.id }" @click="tab = item.id">
            {{ item.label }}
          </button>
        </div>
        <!-- 常用四档平铺，长跨度与自定义收进下拉，和总览页同一个节奏。 -->
        <div v-if="tab === 'overview'" class="range-controls">
          <div class="segmented" role="radiogroup" aria-label="常用统计范围">
            <button v-for="option in billingQuickRanges" :key="option.value" type="button" role="radio" :aria-checked="rangeKey === option.value" :class="{ active: rangeKey === option.value }" @click="selectRange(option.value)">
              {{ option.label }}
            </button>
          </div>
          <AppSelect
            class="extra-range-select"
            :class="{ 'is-selected': Boolean(extraRangeValue) }"
            aria-label="更多统计范围"
            placeholder="更多范围"
            :model-value="extraRangeValue"
            :options="billingExtraRanges"
            @update:model-value="selectRange($event as BillingRangeKey)"
          />
          <DateRangePicker v-if="rangeKey === 'custom'" v-model:from="customFrom" v-model:to="customTo" :open-signal="datePickerSignal" @change="reloadOverview" />
        </div>
      </div>

      <p v-if="error" class="error" role="alert">{{ error }}</p>

      <!-- 总览 -->
      <template v-if="tab === 'overview'">
        <div class="stat-grid billing-stats">
          <StatCard :label="`${rangeLabel}花费`" :loading="!overview" :value="money(overview?.window.total_micros)" :foot="windowFoot">
            <template #icon><Receipt :size="14" aria-hidden="true" /></template>
          </StatCard>
          <StatCard :label="`${rangeLabel} Token`" :loading="!overview" :value="formatCompactNumber(usageTokens(overview?.window))" :foot="tokenFoot" :hint="tokenHint">
            <template #icon><Coins :size="14" aria-hidden="true" /></template>
          </StatCard>
          <StatCard v-if="rangeKey !== 'today'" label="今日" :loading="!overview" :value="money(overview?.today.total_micros)" :foot="todayFoot">
            <template #icon><CalendarDays :size="14" aria-hidden="true" /></template>
          </StatCard>
          <StatCard v-if="rangeKey !== 'this-month'" label="本月" :loading="!overview" :value="money(overview?.month.total_micros)" :foot="monthFoot">
            <template #icon><CalendarRange :size="14" aria-hidden="true" /></template>
          </StatCard>
        </div>

        <p v-if="overview?.window.unpriced_calls" class="unpriced-note">
          <CircleHelp :size="14" aria-hidden="true" />
          <span><BigNumber :value="overview.window.unpriced_calls" /> 次调用没有单价，未计入金额</span>
          <button type="button" class="link-button" @click="tab = 'prices'">补单价</button>
        </p>
        <p v-if="overview?.window.plan_calls" class="plan-note">
          <Package :size="14" aria-hidden="true" />
          <span>
            花费含 <BigNumber :value="overview.window.plan_calls" /> 次包月套餐调用，按开放平台同款模型的按量价折算 <strong>{{ money(overview.window.plan_reference_micros) }}</strong> 计入（套餐实际按月付费）<template v-if="overview.window.plan_unrated_calls">，其中 <BigNumber :value="overview.window.plan_unrated_calls" /> 次查不到按量价未折算</template>
          </span>
        </p>

        <section class="card">
          <div class="card-header chart-header">
            <h2>{{ chartTitle }}</h2>
            <div class="segmented" role="radiogroup" aria-label="图表口径">
              <button v-for="item in chartMetrics" :key="item.id" type="button" role="radio" :aria-checked="chartMetric === item.id" :class="{ active: chartMetric === item.id }" @click="chartMetric = item.id">
                {{ item.label }}
              </button>
            </div>
          </div>
          <div class="card-body">
            <div v-if="!overview" class="daily-chart" aria-hidden="true">
              <SkeletonBlock height="160px" />
              <div class="chart-axis"><SkeletonBlock width="40px" height="14px" /><SkeletonBlock width="40px" height="14px" /></div>
            </div>
            <EmptyState v-else-if="!overview.window.calls" title="这段时间没有记账的调用" :hint="hourly ? '近 24 小时按保留的调用日志统计。' : '计费上线前的调用只记了 token；可以在「价格」里用调用日志补齐历史。'" />
            <div v-else class="daily-chart" @mouseleave="hoverBar = -1">
              <div class="cache-legend">
                <span v-for="part in windowSegments" :key="part.id" class="segment" :class="part.id">{{ part.label }} {{ segmentValue(part.value) }}</span>
                <span>输入命中率 {{ cacheUtilization(overview.window.cached_input_tokens, overview.window.input_tokens) }}</span>
              </div>
              <svg :viewBox="`0 0 ${chart.width} ${chart.height}`" preserveAspectRatio="none" role="img" :aria-label="`${rangeLabel}${chartTitle}柱状图`">
                <line v-for="tick in chart.ticks" :key="tick.y" :x1="0" :x2="chart.width" :y1="tick.y" :y2="tick.y" class="grid-line" />
                <g v-for="(bar, index) in chart.bars" :key="bar.day" class="bar" :class="{ active: hoverBar === index, partial: bar.partial }">
                  <path v-for="part in bar.parts" :key="part.id" :d="part.path" :class="part.id" />
                  <rect :x="bar.slotX" y="0" :width="bar.slotWidth" :height="chart.height" fill="transparent" @mouseenter="hoverBar = index" @click="hoverBar = index" />
                </g>
              </svg>
              <div class="chart-axis">
                <span>{{ shortDay(buckets[0]?.day) }}</span>
                <span>峰值 {{ chartMetric === "cost" ? money(chart.max) : `${formatCompactNumber(chart.max)} Token` }}</span>
                <span>{{ shortDay(buckets[buckets.length - 1]?.end) }}</span>
              </div>
              <div v-if="selectedBucket" class="chart-tip" :style="{ '--position': `${((hoverBar + 0.5) / buckets.length) * 100}%` }">
                <strong>{{ selectedBucket.label }}</strong>
                <small v-if="selectedBucket.partial" class="warn-text">区间开头只覆盖 {{ selectedBucket.days }} 天，不是整周</small>
                <span>{{ money(selectedBucket.total_micros) }} · <BigNumber :value="usageTokens(selectedBucket)" /> Token · <BigNumber :value="selectedBucket.calls" /> 次调用</span>
                <small v-if="selectedBucket.plan_reference_micros">其中套餐折算 {{ money(selectedBucket.plan_reference_micros) }}</small>
                <small v-for="part in selectedSegments" :key="part.id" class="segment" :class="part.id">{{ part.label }} {{ segmentValue(part.value) }}</small>
                <small>输入 <BigNumber :value="selectedBucket.input_tokens" /> · 命中率 {{ cacheUtilization(selectedBucket.cached_input_tokens, selectedBucket.input_tokens) }}</small>
              </div>
            </div>
            <p v-if="windowSegments.some(part => part.id === 'unknown')" class="hourly-note">部分历史花费缺少分项记录，已计入总额并标为「未拆分」。</p>
            <p v-if="hourly && overview?.window.calls" class="hourly-note">近 24 小时按保留的调用日志统计，已清理的记录不计入。</p>
          </div>
        </section>

        <BillingBreakdown
          dimension="model" title="按模型" label="模型" hint="实际调用的模型，含判断、记忆、识图等后台调用"
          :rows="overview?.by_model" :money="money" :share="share" v-slot="{ row }"
        >
          <span class="mono">{{ row.key || "未知模型" }}</span>
          <small v-if="row.unpriced_calls" class="warn-text"><BigNumber :value="row.unpriced_calls" /> 次未定价</small>
          <small v-if="row.plan_calls">{{ planFoot(row) }}</small>
        </BillingBreakdown>

        <div class="billing-split">
          <BillingBreakdown
            dimension="provider" title="按供应商" label="供应商" hint="按实际答出调用的那一家算，降级到备用的归备用"
            :rows="overview?.by_provider" :money="money" :share="share" v-slot="{ row }"
          >
            <template v-if="row.key">{{ row.name || row.key }}<small v-if="row.plan_calls">{{ planFoot(row) }}</small></template>
            <template v-else>未记录供应商<small>直连调用，或计费上线前的记录</small></template>
          </BillingBreakdown>
          <BillingBreakdown
            dimension="group" title="按群" label="群聊" hint="私聊和后台调用不进群排行" empty="暂无群聊花费"
            :rows="overview?.by_group" :money="money" :share="share" v-slot="{ row }"
          >
            {{ groupName(row.group_id ?? "") }}<small>{{ row.group_id }}<template v-if="!botScope"> · {{ formatBotProfileLabel(row.profile_id) }}</template></small>
          </BillingBreakdown>
          <BillingBreakdown
            dimension="purpose" title="按用途" label="用途" hint="钱花在回复、判断还是后台任务上"
            :rows="overview?.by_purpose" :money="money" :share="share" v-slot="{ row }"
          >
            {{ usagePurposeLabel(row.key) }}<small v-if="row.plan_calls">{{ planFoot(row) }}</small>
          </BillingBreakdown>
        </div>

        <BillingBreakdown
          v-if="!botScope && (overview?.by_profile.length ?? 0) > 1" dimension="profile" title="按机器人" label="机器人"
          :rows="overview?.by_profile" :money="money" :share="share" v-slot="{ row }"
        >
          {{ formatBotProfileLabel(row.profile_id) }}
        </BillingBreakdown>
      </template>

      <!-- 价格 -->
      <template v-else-if="tab === 'prices' && draft">
        <section class="card">
          <div class="card-header"><h2>计价设置</h2></div>
          <div class="card-body form-grid">
            <div class="field">
              <label>显示币种</label>
              <div class="segmented" role="radiogroup" aria-label="显示币种">
                <button type="button" role="radio" :aria-checked="draft.currency === 'USD'" :class="{ active: draft.currency === 'USD' }" @click="draft.currency = 'USD'">美元 $</button>
                <button type="button" role="radio" :aria-checked="draft.currency === 'CNY'" :class="{ active: draft.currency === 'CNY' }" @click="draft.currency = 'CNY'">人民币 ¥</button>
              </div>
              <span class="hint">账本始终按美元记，币种只影响显示和输入</span>
            </div>
            <div v-if="draft.currency === 'CNY'" class="field">
              <label for="billing-rate">美元兑人民币汇率</label>
              <input id="billing-rate" v-model.number="draft.cny_per_usd" class="input" type="number" min="0.01" step="0.01" />
              <span class="hint">改汇率不改历史账，只改显示</span>
            </div>
            <div class="field">
              <label for="billing-multiplier">默认倍率</label>
              <input id="billing-multiplier" v-model.number="draft.multiplier" class="input" type="number" min="0" step="0.05" />
              <span class="hint">乘在 models.dev 原厂价上，表达中转站折扣，如 0.5 为五折；下面没单独设的提供商用它，手动覆盖价不受影响</span>
            </div>
            <div class="field">
              <label for="billing-backfill">用调用日志补齐历史</label>
              <div class="backfill-row">
                <AppSelect id="billing-backfill" v-model="backfillDays" :options="backfillOptions" />
                <button class="btn" type="button" :disabled="backfilling" @click="runBackfill">{{ backfilling ? "补齐中…" : "补齐" }}</button>
              </div>
              <span class="hint">从调用日志补账本里完全没有记录的日子，并按现在的单价和套餐识别重算整行未定价的记录；受调用日志保留期限制</span>
            </div>
            <div v-if="multiplierProviders.length" class="field wide">
              <label>按提供商倍率</label>
              <span class="hint">不同中转站折扣不同时分别填，调用按实际答出的提供商算；留空用默认倍率，填 0 表示免费</span>
              <div class="provider-multipliers">
                <div v-for="item in multiplierProviders" :key="item.id" class="provider-multiplier">
                  <label :for="`billing-provider-${item.id}`">
                    <span>{{ item.name }}</span>
                    <small v-if="item.detail" :class="{ 'warn-text': item.missing }">{{ item.detail }}</small>
                  </label>
                  <input
                    :id="`billing-provider-${item.id}`" class="input" type="number" min="0" step="0.05"
                    :value="draft.provider_multipliers?.[item.id] ?? ''" :placeholder="`默认 ${draft.multiplier || 1}`"
                    @input="setProviderMultiplier(item.id, ($event.target as HTMLInputElement).value)"
                  />
                </div>
              </div>
            </div>
          </div>
        </section>

        <section class="card">
          <div class="card-header">
            <h2>模型单价</h2>
            <span class="card-sub">{{ unitLabel }}。近 90 天用过的模型（经多个提供商调用的按提供商分行）和手动覆盖过的模型；优先用覆盖价，其次认包月套餐（按开放平台同款模型的按量价折算计入花费），最后用 models.dev 原厂价（名字带思考档位后缀的按原型号近似）</span>
          </div>
          <div class="card-body">
            <form class="add-override" @submit.prevent="startOverride(newModel)">
              <input v-model="newModel" class="input" placeholder="输入模型名，给它手动定价" aria-label="新覆盖价的模型名" />
              <button class="btn" type="submit" :disabled="!newModel.trim()"><Plus :size="15" aria-hidden="true" />添加覆盖价</button>
            </form>
            <div class="table-wrap">
              <table class="billing-table prices">
                <thead><tr><th>模型</th><th>近 90 天</th><th class="col-wide">来源</th><th class="col-wide">输入</th><th class="col-wide">输出</th><th class="col-wide">缓存读</th><th class="col-wide">按次</th><th /></tr></thead>
                <tbody>
                  <template v-for="row in priceRows" :key="`${row.model}\u0000${row.provider_id ?? ''}`">
                    <tr :class="{ unpriced: isUnpriced(row) }">
                      <td>
                        <span class="mono">{{ row.model }}</span><small v-if="rowProviderLabel(row)">{{ rowProviderLabel(row) }}</small><small v-if="draftOverride(row.model)?.note" class="col-wide">{{ draftOverride(row.model)?.note }}</small>
                        <small class="narrow-only" :class="{ 'warn-text': isUnpriced(row) }">{{ sourceText(row) }}</small>
                        <small class="narrow-only">{{ priceText(row) }}</small>
                        <button v-if="isUnpriced(row)" type="button" class="btn small set-price" @click="startOverride(row.model)">设置单价</button>
                      </td>
                      <td>
                        <template v-if="row.calls"><strong>{{ money(row.cost_micros + (row.plan_reference_micros ?? 0)) }}</strong><small><BigNumber :value="row.calls" /> 次</small></template>
                        <template v-else>—</template>
                      </td>
                      <td class="col-wide">
                        <span v-if="draftOverride(row.model)" class="badge accent">手动覆盖</span>
                        <span v-else-if="row.plan" class="badge" :title="`按供应商的 API 地址认出是 models.dev 的 ${row.plan.provider}，包月收费，按开放平台同款模型的按量价折算计入花费`">包月套餐 · {{ row.plan.provider }}</span>
                        <span v-else-if="row.catalog" class="badge" :title="catalogTitle(row)">models.dev · {{ row.catalog_provider }}<template v-if="row.catalog.approximated_by"> · 按 {{ row.catalog.approximated_by }} 近似</template><template v-if="rowMultiplier(row) !== 1"> ×{{ rowMultiplier(row) }}</template></span>
                        <span v-else class="badge warn">未定价</span>
                      </td>
                      <template v-if="row.plan && !draftOverride(row.model)">
                        <template v-if="row.reference">
                          <td class="muted col-wide" :title="referenceTitle(row)">参考 {{ unit(row.reference.input) }}</td>
                          <td class="muted col-wide" :title="referenceTitle(row)">{{ unit(row.reference.output) }}</td>
                          <td class="muted col-wide" :title="referenceTitle(row)">{{ unit(row.reference.cache_read) }}</td>
                          <td class="muted col-wide">—</td>
                        </template>
                        <td v-else colspan="4" class="muted col-wide">查不到对应的按量价，套餐调用不折算、不计入花费</td>
                      </template>
                      <template v-else-if="effectivePrice(row)">
                        <td class="col-wide">{{ unit(effectivePrice(row)!.input) }}</td>
                        <td class="col-wide">{{ unit(effectivePrice(row)!.output) }}</td>
                        <td class="col-wide">{{ unit(effectivePrice(row)!.cache_read) }}</td>
                        <td class="col-wide">{{ effectivePrice(row)!.per_call ? money(Math.round(effectivePrice(row)!.per_call! * 1_000_000)) : "—" }}</td>
                      </template>
                      <td v-else colspan="4" class="muted col-wide">没有单价，调用不计入金额</td>
                      <td>
                        <button v-if="!isUnpriced(row)" class="btn small" type="button" @click="startOverride(row.model)">{{ draftOverride(row.model) ? "编辑" : "覆盖" }}</button>
                      </td>
                    </tr>
                  </template>
                  <tr v-if="pricesLoaded && !priceRows.length"><td colspan="8" class="muted">还没有调用记录。可以先输入模型名添加覆盖价。</td></tr>
                </tbody>
              </table>
            </div>
          </div>
        </section>
      </template>
    </div>

    <Modal v-if="editing && draft" :title="`${draftOverride(editing.model) ? '编辑' : '添加'}覆盖价 · ${editing.model}`" :initial-focus="editMode === 'call' ? '#override-per-call' : editMode === 'tokens' ? '#override-input' : '#override-tokens'" @close="editing = null">
      <form id="billing-override-form" class="override-form" @submit.prevent="commitOverride">
        <div class="segmented wide-note" role="radiogroup" aria-label="计费方式">
          <button id="override-tokens" type="button" role="radio" :aria-checked="editMode === 'tokens'" :class="{ active: editMode === 'tokens' }" @click="editMode = 'tokens'">按 Token</button>
          <button type="button" role="radio" :aria-checked="editMode === 'call'" :class="{ active: editMode === 'call' }" @click="editMode = 'call'">按次</button>
        </div>
        <div v-if="editMode === 'call'" class="field wide-note">
          <label for="override-per-call">每次调用（{{ currencySymbol }} / 次）</label>
          <input id="override-per-call" v-model.number="editing.per_call" class="input" type="number" inputmode="decimal" min="0" step="any" required placeholder="填写每次调用的价格" />
        </div>
        <template v-else-if="editMode === 'tokens'">
          <div class="field"><label for="override-input">输入（{{ currencySymbol }} / 百万 token）</label><input id="override-input" v-model.number="editing.input" class="input" type="number" min="0" step="any" required /></div>
          <div class="field"><label for="override-output">输出（{{ currencySymbol }} / 百万 token）</label><input id="override-output" v-model.number="editing.output" class="input" type="number" min="0" step="any" required /></div>
          <div class="field"><label for="override-cache">缓存读（{{ currencySymbol }} / 百万 token）</label><input id="override-cache" v-model.number="editing.cache_read" class="input" type="number" min="0" step="any" placeholder="留空按输入价" /></div>
        </template>
        <p v-else class="hint warn-text">原设置同时包含两种单价。请选择要保留的计费方式，确定后会清除另一种单价。</p>
        <div class="field wide-note"><label for="override-note">备注</label><input id="override-note" v-model="editing.note" class="input" placeholder="例如：某中转站 0.3 倍" /></div>
        <p class="hint">确定后还需点右上角「保存设置」才生效</p>
      </form>
      <template #footer>
        <button v-if="draftOverride(editing.model)" class="btn danger override-remove" type="button" @click="removeOverride(editing.model)">移除覆盖价</button>
        <button v-if="editMode === 'tokens' && editingPreset" class="btn ghost" type="button" @click="fillPreset(editingPreset.price)">{{ editingPreset.label }}</button>
        <button class="btn ghost" type="button" @click="editing = null">取消</button>
        <button class="btn primary" type="submit" form="billing-override-form" :disabled="!editMode">确定</button>
      </template>
    </Modal>
  </div>
</template>

<script setup lang="ts">
import { computed, onMounted, ref, watch } from "vue";
import BillingBreakdown from "../components/BillingBreakdown.vue";
import BigNumber from "../components/BigNumber.vue";
import { CalendarDays, CalendarRange, CircleHelp, Coins, Package, Plus, Receipt, RefreshCw, Save } from "@lucide/vue";
import AppSelect, { type AppSelectOption } from "../components/AppSelect.vue";
import DateRangePicker from "../components/DateRangePicker.vue";
import EmptyState from "../components/EmptyState.vue";
import Modal from "../components/Modal.vue";
import SkeletonBlock from "../components/SkeletonBlock.vue";
import StatCard from "../components/StatCard.vue";
import {
  backfillBilling, getBillingOverview, getBillingPrices, getConfig, listBotGroups, saveBillingSettings,
  type BillingAmount, type BillingCatalogPrice, type BillingOverview, type BillingPriceOverride, type BillingPriceRow, type BillingSettings, type BotGroupSummary, type LLMConfig
} from "../api";
import { botScope, formatBotProfileLabel } from "../lib/bot-scope";
import {
  billingExtraRanges, billingQuickRanges, billingSegments, bucketDailyCosts, billingOverride, overrideMode, formatLocalDay, formatMoney, formatUnitPrice,
  projectPeriodSpend, resolveBillingRange, usageMetricValue, usageTokens, usdToDisplay, type BillingRangeKey, type OverrideMode, type UsageMetric
} from "../lib/billing";
import { formatCompactNumber, formatNumber } from "../lib/format";
import { cacheUtilization, usagePurposeLabel } from "../lib/llm-usage";
import { toastError, toastSuccess } from "../lib/toast";

type Tab = "overview" | "prices";
const tabs: { id: Tab; label: string }[] = [
  { id: "overview", label: "统计" },
  { id: "prices", label: "价格" }
];
const TAB_KEY = "diana:billing-tab";
const RANGE_KEY = "diana:billing-range";
const METRIC_KEY = "diana:billing-metric";
const chartMetrics: { id: UsageMetric; label: string }[] = [
  { id: "cost", label: "花费" },
  { id: "tokens", label: "Token" }
];
const chartMetric = ref<UsageMetric>(readStored(METRIC_KEY) === "cost" ? "cost" : "tokens");
const tab = ref<Tab>(readStored(TAB_KEY) === "prices" ? "prices" : "overview");
const allRanges = [...billingQuickRanges, ...billingExtraRanges];
const rangeKey = ref<BillingRangeKey>(allRanges.find((item) => item.value === readStored(RANGE_KEY) && item.value !== "custom")?.value ?? "24h");
const extraRangeValue = computed(() => (billingExtraRanges.some((item) => item.value === rangeKey.value) ? rangeKey.value : ""));
const customFrom = ref("");
const customTo = ref("");
const datePickerSignal = ref(0);
const loading = ref(false);
const saving = ref(false);
const backfilling = ref(false);
const error = ref("");
const overview = ref<BillingOverview | null>(null);
const saved = ref<BillingSettings | null>(null);
const draft = ref<BillingSettings | null>(null);
const prices = ref<BillingPriceRow[]>([]);
const pricesLoaded = ref(false);
const groups = ref<BotGroupSummary[]>([]);
const llmProfiles = ref<LLMConfig[]>([]);
const hoverBar = ref(-1);
const newModel = ref("");
const backfillDays = ref("90");
const backfillOptions: AppSelectOption[] = [
  { value: "30", label: "近 30 天" },
  { value: "90", label: "近 90 天" },
  { value: "366", label: "近一年" },
  { value: "731", label: "近两年" }
];

// 覆盖价编辑行里的数是按显示币种填的，确定时再换回美元。
const editing = ref<BillingPriceOverride | null>(null);
const editMode = ref<OverrideMode | null>(null);
// 弹窗里预填和「填入…」按钮用的价：套餐模型取开放平台参考价，其余取目录原厂价；
// 用过的模型直接取价格表那一行，新模型现查。
interface PricePreset { price: BillingCatalogPrice; label: string }
const editingPreset = ref<PricePreset | null>(null);
function presetFor(row?: BillingPriceRow): PricePreset | null {
  if (row?.plan && row.reference) return { price: row.reference, label: "填入参考价" };
  if (row?.catalog) return { price: row.catalog, label: "填入原厂价" };
  return null;
}

function readStored(key: string): string {
  try { return window.localStorage.getItem(key) ?? ""; } catch { return ""; }
}
function store(key: string, value: string): void {
  try { window.localStorage.setItem(key, value); } catch { /* 存不下不影响使用 */ }
}
watch(tab, (value) => store(TAB_KEY, value));
watch(chartMetric, (value) => { hoverBar.value = -1; store(METRIC_KEY, value); });

const fallbackMoney = { currency: "CNY" as const, cny_per_usd: 7.2 };
const money = (micros?: number) => formatMoney(micros ?? 0, draft.value ?? saved.value ?? fallbackMoney);
const unit = (usd?: number) => formatUnitPrice(usd, draft.value ?? fallbackMoney);
const currencySymbol = computed(() => (draft.value?.currency === "CNY" ? "¥" : "$"));
const unitLabel = computed(() => `单价为每百万 token 的${draft.value?.currency === "CNY" ? "人民币" : "美元"}价`);
const todayFoot = computed(() => {
  const today = overview.value?.today;
  return today ? `${formatCompactNumber(today.calls)} 次调用 · ${formatCompactNumber(usageTokens(today))} Token` : "";
});
const tokenFoot = computed(() => {
  const window = overview.value?.window;
  if (!window) return "";
  return `输入 ${formatCompactNumber(window.input_tokens)} · 输出 ${formatCompactNumber(window.output_tokens)} · 缓存 ${cacheUtilization(window.cached_input_tokens, window.input_tokens)}`;
});
const tokenHint = computed(() => {
  const window = overview.value?.window;
  if (!window) return "";
  return `共 ${formatNumber(usageTokens(window))} Token；输入 ${formatNumber(window.input_tokens)}（其中缓存命中 ${formatNumber(window.cached_input_tokens)}），输出 ${formatNumber(window.output_tokens)}`;
});
const windowFoot = computed(() => {
  const window = overview.value?.window;
  if (!window) return "";
  const average = hourly.value
    ? `每小时平均 ${money(Math.round(window.total_micros / 24))}`
    : `日均 ${money(Math.round(window.total_micros / Math.max(1, overview.value!.daily.length)))}`;
  return window.plan_reference_micros ? `${average} · 含套餐折算 ${money(window.plan_reference_micros)}` : average;
});
const rangeLabel = computed(() => {
  if (rangeKey.value === "custom") return "所选范围";
  return allRanges.find((item) => item.value === rangeKey.value)?.label ?? "所选范围";
});
const monthFoot = computed(() => {
  const month = overview.value?.month;
  if (!month) return "";
  const now = new Date();
  const start = formatLocalDay(new Date(now.getFullYear(), now.getMonth(), 1));
  return `月底约 ${money(projectPeriodSpend(month.total_micros, start, "month"))} · ${formatCompactNumber(usageTokens(month))} Token`;
});
function share(micros: number): string {
  const total = overview.value?.window.total_micros ?? 0;
  return total > 0 ? `${((micros / total) * 100).toFixed(1)}%` : "—";
}
function shortDay(day?: string): string {
  if (!day) return "";
  if (hourly.value) return hourLabel(day);
  const multiYear = overview.value && overview.value.from.slice(0, 4) !== overview.value.to.slice(0, 4);
  return multiYear ? day : day.slice(5);
}
function groupName(id: string): string {
  return groups.value.find((group) => group.group_id === id)?.group_name || "群聊";
}

function hourLabel(iso: string): string {
  const date = new Date(iso);
  return `${formatLocalDay(date).slice(5)} ${String(date.getHours()).padStart(2, "0")}:${String(date.getMinutes()).padStart(2, "0")}`;
}
const hourly = computed(() => rangeKey.value === "24h");
const chartTitle = computed(() => {
  const period = hourly.value ? "每小时" : (overview.value?.daily.length ?? 0) > 92 ? "每周" : "每日";
  return period + (chartMetric.value === "tokens" ? " Token" : "花费");
});
const buckets = computed(() => overview.value?.hourly?.map(hour => ({
  ...hour, day: hour.start, days: 0, partial: false, label: `${hourLabel(hour.start)} – ${hourLabel(hour.end)}`
})) ?? bucketDailyCosts(overview.value?.daily ?? []));
const selectedBucket = computed(() => buckets.value[hoverBar.value]);
const selectedSegments = computed(() => selectedBucket.value ? billingSegments(selectedBucket.value, chartMetric.value) : []);
const windowSegments = computed(() => overview.value ? billingSegments(overview.value.window, chartMetric.value) : []);
const segmentValue = (value: number) => chartMetric.value === "cost" ? money(value) : formatCompactNumber(value);

const chart = computed(() => {
  const width = 720;
  const height = 160;
  const values = buckets.value.map((item) => usageMetricValue(item, chartMetric.value));
  const max = Math.max(0, ...values);
  const slot = width / Math.max(1, buckets.value.length);
  // 柱与柱之间留 2px 以上的空隙，柱顶 4px 圆角、底部贴基线；只有一两根时别撑满整行。
  const barWidth = Math.max(2, Math.min(40, slot - 2));
  const bars = buckets.value.map((item, index) => {
    const h = values[index] > 0 ? Math.max(2, (values[index] / max) * (height - 8)) : 0;
    const x = index * slot + (slot - barWidth) / 2;
    // 先累计再换算坐标，避免每一段单独取整出现缝隙。只给最上面一段画圆角。
    const segments = billingSegments(item, chartMetric.value).filter(part => part.value > 0);
    let sum = 0;
    let bottom = height;
    const parts = segments.map((part, position) => {
      sum += part.value;
      const y = height - h * (sum / values[index]);
      const r = position === segments.length - 1 ? Math.min(4, barWidth / 2, bottom - y) : 0;
      const path = `M${x},${bottom} V${y + r} Q${x},${y} ${x + r},${y} H${x + barWidth - r} Q${x + barWidth},${y} ${x + barWidth},${y + r} V${bottom} Z`;
      bottom = y;
      return { id: part.id, path };
    });
    return { day: item.day, parts, partial: item.partial, slotX: index * slot, slotWidth: slot };
  });
  const ticks = [0.25, 0.5, 0.75].map((ratio) => ({ y: height - ratio * (height - 8) }));
  return { width, height, max, bars, ticks };
});

const priceRows = computed(() => {
  const rows = [...prices.value];
  // 草稿里新加、还没保存的覆盖价也列出来。
  for (const item of draft.value?.overrides ?? []) {
    if (!rows.some((row) => row.model.toLowerCase() === item.model.toLowerCase())) {
      rows.push({ model: item.model, calls: 0, cost_micros: 0, unpriced_calls: 0, priced: true });
    }
  }
  return rows;
});
function apiHost(baseURL?: string): string {
  try { return baseURL ? new URL(baseURL).host : ""; } catch { return baseURL ?? ""; }
}
function profileName(id: string): string {
  return llmProfiles.value.find((profile) => profile.id === id)?.name ?? "";
}
// 倍率列表：模型配置里的每个提供商一行；已经删掉的配置如果还留着倍率也列出来，好清掉。
const multiplierProviders = computed(() => {
  const items = llmProfiles.value
    .filter((profile) => profile.id)
    .map((profile) => ({ id: profile.id!, name: profile.name || profile.id!, detail: apiHost(profile.base_url), missing: false }));
  for (const id of Object.keys(draft.value?.provider_multipliers ?? {})) {
    if (items.some((item) => item.id === id)) continue;
    const recorded = prices.value.find((row) => row.provider_id === id)?.provider_name;
    items.push({ id, name: recorded || id, detail: "配置已删除，清空即可移除", missing: true });
  }
  return items;
});
function setProviderMultiplier(id: string, raw: string): void {
  if (!draft.value) return;
  const next = { ...(draft.value.provider_multipliers ?? {}) };
  const value = raw.trim() === "" ? NaN : Number(raw);
  if (Number.isFinite(value)) next[id] = value;
  else delete next[id];
  draft.value.provider_multipliers = next;
}
/** 按草稿算某个提供商生效的倍率：单独设的优先，其余用默认倍率。 */
function multiplierFor(providerID?: string): number {
  const own = providerID ? draft.value?.provider_multipliers?.[providerID] : undefined;
  if (own !== undefined) return own;
  return draft.value?.multiplier || 1;
}
const rowMultiplier = (row: BillingPriceRow) => multiplierFor(row.provider_id);
function rowProviderLabel(row: BillingPriceRow): string {
  if (row.provider_id) return profileName(row.provider_id) || row.provider_name || row.provider_id;
  return row.calls ? "未记录提供商" : "";
}
function isUnpriced(row: BillingPriceRow): boolean {
  return !row.catalog && !row.plan && !draftOverride(row.model);
}

// 窄屏时来源和单价列收起，改在模型名下面用这两行概括。
function sourceText(row: BillingPriceRow): string {
  const override = draftOverride(row.model);
  if (override) return override.note ? `手动覆盖 · ${override.note}` : "手动覆盖";
  if (row.plan) return `包月套餐 · ${row.plan.provider}`;
  if (row.catalog) return `models.dev · ${row.catalog_provider}${rowMultiplier(row) !== 1 ? ` ×${rowMultiplier(row)}` : ""}`;
  return "未定价";
}
function priceText(row: BillingPriceRow): string {
  if (row.plan && !draftOverride(row.model)) {
    return row.reference ? `参考 输入 ${unit(row.reference.input)} · 输出 ${unit(row.reference.output)}` : "查不到按量价，不折算";
  }
  const price = effectivePrice(row);
  if (!price) return "没有单价，不计入金额";
  if (price.per_call && !price.input && !price.output && !price.cache_read) return `按次 ${unit(price.per_call)} / 次`;
  const perCall = price.per_call ? ` · 按次 ${money(Math.round(price.per_call * 1_000_000))}` : "";
  return `输入 ${unit(price.input)} · 输出 ${unit(price.output)}${perCall}`;
}

function planFoot(amount: BillingAmount): string {
  const reference = amount.plan_reference_micros ? ` · 折算 ${money(amount.plan_reference_micros)}` : " · 查不到按量价";
  return `含套餐 ${formatCompactNumber(amount.plan_calls)} 次${reference}`;
}

function catalogTitle(row: BillingPriceRow): string {
  const multiplier = rowMultiplier(row);
  const own = row.provider_id && draft.value?.provider_multipliers?.[row.provider_id] !== undefined;
  const scale = multiplier === 1 ? "" : `，乘${own ? "该提供商的" : "默认"}倍率 ${multiplier}`;
  const base = `models.dev 采信 ${row.catalog_provider} 的标价${scale}`;
  const approximated = row.catalog?.approximated_by;
  return approximated ? `目录里没有 ${row.model}，去掉思考档位后缀后按 ${approximated} 的价近似；${base}` : base;
}

function referenceTitle(row: BillingPriceRow): string {
  const canonical = row.plan?.canonical ? `${row.plan.canonical}，` : "";
  return `按量折算参考价：${canonical}取 ${row.reference_provider ?? "models.dev"} 的标价，套餐调用按它折算计入花费`;
}

function draftOverride(model: string): BillingPriceOverride | undefined {
  return draft.value?.overrides.find((item) => item.model.toLowerCase() === model.toLowerCase());
}

/** 按草稿算这一行生效的单价（美元），让改倍率、改覆盖价在保存前就能看到效果。 */
function effectivePrice(row: BillingPriceRow): { input: number; output: number; cache_read?: number; per_call?: number } | null {
  const override = draftOverride(row.model);
  if (override) return override;
  if (!row.catalog) return null;
  const multiplier = rowMultiplier(row);
  return { input: row.catalog.input * multiplier, output: row.catalog.output * multiplier, cache_read: (row.catalog.cache_read ?? 0) * multiplier };
}

function startOverride(model: string): void {
  const name = model.trim();
  if (!name || !draft.value) return;
  const existing = draftOverride(name);
  editMode.value = overrideMode(name, existing, llmProfiles.value);
  const settings = draft.value;
  const show = (usd?: number) => (usd ? usdToDisplay(usd, settings) : undefined);
  editing.value = existing
    ? { model: existing.model, input: usdToDisplay(existing.input, settings), output: usdToDisplay(existing.output, settings), cache_read: show(existing.cache_read), per_call: show(existing.per_call), note: existing.note }
    : { model: name, input: 0, output: 0 };
  newModel.value = "";
  const row = prices.value.find((item) => item.model.toLowerCase() === name.toLowerCase());
  editingPreset.value = presetFor(row);
  if (editingPreset.value) {
    if (!existing) fillPreset(editingPreset.value.price);
  } else if (!row) void lookupCatalog(name, !existing);
}

async function lookupCatalog(model: string, fill: boolean): Promise<void> {
  try {
    const result = await getBillingPrices(model);
    const row = result.models.find((item) => item.model.toLowerCase() === model.toLowerCase());
    const preset = presetFor(row);
    if (!preset || editing.value?.model.toLowerCase() !== model.toLowerCase()) return;
    editingPreset.value = preset;
    if (fill && !editing.value.input && !editing.value.output) fillPreset(preset.price);
  } catch { /* 查不到参考价就手填 */ }
}

function fillPreset(price: BillingCatalogPrice): void {
  if (!editing.value || !draft.value) return;
  editing.value.input = usdToDisplay(price.input, draft.value);
  editing.value.output = usdToDisplay(price.output, draft.value);
  editing.value.cache_read = price.cache_read ? usdToDisplay(price.cache_read, draft.value) : undefined;
}

function commitOverride(): void {
  if (!editing.value || !draft.value || !editMode.value) return;
  const settings = draft.value;
  const edit = editing.value;
  const next = billingOverride(edit, editMode.value, settings);
  const index = settings.overrides.findIndex((item) => item.model.toLowerCase() === edit.model.toLowerCase());
  if (index >= 0) settings.overrides.splice(index, 1, next);
  else settings.overrides.push(next);
  editing.value = null;
}

function removeOverride(model: string): void {
  if (!draft.value) return;
  draft.value.overrides = draft.value.overrides.filter((item) => item.model.toLowerCase() !== model.toLowerCase());
  if (editing.value?.model.toLowerCase() === model.toLowerCase()) editing.value = null;
}

const dirty = computed(() => Boolean(draft.value && saved.value && JSON.stringify(draft.value) !== JSON.stringify(saved.value)));

function adopt(settings: BillingSettings): void {
  // 老版本后端不回这个字段；补成空表，免得草稿一补就显示有未保存的修改。
  settings.provider_multipliers ??= {};
  saved.value = settings;
  draft.value = JSON.parse(JSON.stringify(settings)) as BillingSettings;
}
function resetDraft(): void {
  if (saved.value) adopt(saved.value);
  editing.value = null;
}

function selectRange(value: BillingRangeKey): void {
  if (!value) return;
  rangeKey.value = value;
  if (value === "custom") {
    if (!customFrom.value && !customTo.value) {
      const preset = resolveBillingRange("7d");
      customFrom.value = preset.from;
      customTo.value = preset.to;
    }
    datePickerSignal.value++;
  } else {
    store(RANGE_KEY, value);
  }
  reloadOverview();
}

let generation = 0;
async function loadOverview(): Promise<void> {
  const request = ++generation;
  const range = resolveBillingRange(rangeKey.value, new Date(), { from: customFrom.value, to: customTo.value });
  const result = await getBillingOverview(range, botScope.value);
  if (request !== generation) return;
  if ("hours" in range && !result.hourly) throw new Error("当前服务端不支持近 24 小时统计，请切换日期范围或升级服务端");
  overview.value = result;
  if (!dirty.value) adopt(result.settings);
}
function reloadOverview(): void {
  overview.value = null;
  hoverBar.value = -1;
  error.value = "";
  void loadOverview().catch((cause) => { error.value = cause instanceof Error ? cause.message : "读取费用数据失败"; });
}
async function loadPrices(): Promise<void> {
  const result = await getBillingPrices();
  prices.value = result.models;
  pricesLoaded.value = true;
  if (!saved.value) adopt(result.settings);
}
async function loadAll(): Promise<void> {
  loading.value = true;
  error.value = "";
  try {
    await Promise.all([
      loadOverview(), loadPrices(),
      listBotGroups(false, "").then((response) => { groups.value = response.groups; }).catch(() => undefined),
      getConfig().then((config) => { llmProfiles.value = config.profiles ?? []; }).catch(() => undefined)
    ]);
  } catch (cause) {
    error.value = cause instanceof Error ? cause.message : "读取费用数据失败";
  } finally {
    loading.value = false;
  }
}

async function save(): Promise<void> {
  if (!draft.value) return;
  if (editing.value) return;
  saving.value = true;
  try {
    const result = await saveBillingSettings(draft.value);
    adopt(result);
    toastSuccess("计费设置已保存");
    await Promise.all([loadOverview(), loadPrices()]);
  } catch (cause) {
    toastError(cause instanceof Error ? cause.message : "保存失败");
  } finally {
    saving.value = false;
  }
}

async function runBackfill(): Promise<void> {
  backfilling.value = true;
  try {
    const result = await backfillBilling(Number(backfillDays.value));
    const parts = [
      result.filled_days ? `补齐 ${result.filled_days} 天的记录` : "",
      result.repriced_rows ? `重算 ${result.repriced_rows} 条未定价的记录` : ""
    ].filter(Boolean);
    toastSuccess(parts.length ? `已${parts.join("，")}` : "没有需要补齐或重算的记录");
    await Promise.all([loadOverview(), loadPrices()]);
  } catch (cause) {
    toastError(cause instanceof Error ? cause.message : "补齐失败");
  } finally {
    backfilling.value = false;
  }
}

watch(botScope, reloadOverview);
onMounted(() => { void loadAll(); });
</script>

<style scoped>
.billing-toolbar { display: flex; align-items: center; justify-content: space-between; gap: 12px; flex-wrap: wrap; }
.range-controls { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
.extra-range-select { width: 124px; min-width: 116px; }
.extra-range-select :deep(.app-select-trigger) { height: 32px; padding-inline: 10px; font-size: 12.5px; }
.extra-range-select.is-selected :deep(.app-select-trigger) { border-color: var(--accent); color: var(--accent-strong); background: var(--accent-soft); }
.error { color: var(--err); }
/* 窄屏统计卡排两列；选「今天」或「本月」时只有三张，区间花费占满一行，别空出半格。 */
@media (max-width: 520px) {
  .billing-stats > :first-child:nth-last-child(3) { grid-column: 1 / -1; }
  /* 触屏没有悬停提示，脚注放不下就换行，不截断。 */
  .billing-stats :deep(.stat-foot) { white-space: normal; }
}
.unpriced-note { display: flex; align-items: center; gap: 6px; margin: 0; font-size: 12.5px; color: var(--warn); }
.plan-note { display: flex; align-items: center; gap: 6px; margin: 0; font-size: 12.5px; color: var(--muted); }
.plan-note strong { color: var(--text); font-weight: 600; }
.link-button { border: 0; padding: 0; background: none; color: var(--accent-strong); font: inherit; cursor: pointer; text-decoration: underline; text-underline-offset: 2px; }
.warn-text { color: var(--warn) !important; }
.table-wrap { overflow-x: auto; container-type: inline-size; }
.billing-table td small.narrow-only { display: none; }
/* 价格表窄屏时把来源和单价移到模型名下方。 */
@container (max-width: 960px) {
  .billing-table .col-wide, .billing-table td small.col-wide { display: none; }
  .billing-table td small.narrow-only { display: block; }
  .billing-table td:first-child { white-space: normal; overflow-wrap: anywhere; }
}
.billing-table { width: 100%; border-collapse: collapse; white-space: nowrap; font-variant-numeric: tabular-nums; font-size: 13px; }
.billing-table th, .billing-table td { padding: 10px 12px; text-align: right; border-bottom: 1px solid var(--border); }
.billing-table th { font-weight: 600; color: var(--text-secondary); font-size: 12px; }
.billing-table th:first-child, .billing-table td:first-child { text-align: left; }
@container (max-width: 420px) {
  .billing-table th, .billing-table td { padding-inline: 6px; }
  .billing-table th:first-child, .billing-table td:first-child { padding-left: 0; }
  .billing-table th:last-child, .billing-table td:last-child { padding-right: 0; }
}
.billing-table td small { display: block; color: var(--muted); font-size: 11.5px; margin-top: 3px; }
.billing-table .set-price { display: flex; margin-top: 6px; }
.billing-table tr.unpriced td:first-child .mono { color: var(--warn); }
.billing-split { display: grid; grid-template-columns: repeat(auto-fit, minmax(min(100%, 320px), 1fr)); gap: 16px; }
.chart-header { justify-content: space-between; align-items: center; flex-wrap: wrap; }
.cache-legend { display: flex; flex-wrap: wrap; gap: 6px 16px; margin-bottom: 10px; color: var(--text-secondary); font-size: 12px; font-variant-numeric: tabular-nums; }
.segment::before { content: ""; display: inline-block; width: 9px; height: 9px; border-radius: 2px; background: var(--segment-color); margin-right: 6px; }
.hit { --segment-color: var(--accent); }
.miss { --segment-color: var(--warn); }
.output { --segment-color: var(--storage-image); }
.per-call { --segment-color: var(--storage-video); }
.unknown { --segment-color: var(--storage-other); }
.hourly-note { font-size: 11.5px; margin: 10px 0 0; color: var(--muted); }
@media (max-width: 520px) {
  .range-controls .segmented button, .chart-header .segmented button { padding-inline: 8px; }
  .chart-header { gap: 8px; }
  .chart-axis { flex-wrap: wrap; gap: 4px; }
  .chart-axis span:nth-child(2) { flex-basis: 100%; order: 1; text-align: center; }
}
.daily-chart { position: relative; }
.daily-chart svg { display: block; width: 100%; height: 160px; }
.grid-line { stroke: var(--border); stroke-width: 1; vector-effect: non-scaling-stroke; }
.bar { opacity: 0.85; }
.bar path { fill: var(--segment-color); }
.bar.active { opacity: 1; }
.bar.partial { opacity: 0.4; }
.bar.partial.active { opacity: 0.6; }
.chart-axis { display: flex; justify-content: space-between; font-size: 11.5px; color: var(--muted); margin-top: 6px; font-variant-numeric: tabular-nums; }
.chart-tip { position: absolute; top: 0; width: min(220px, 100%); left: clamp(min(110px, 50%), var(--position), max(50%, 100% - 110px)); transform: translateX(-50%); pointer-events: none; display: flex; flex-direction: column; gap: 2px; padding: 8px 10px; border: 1px solid var(--border); border-radius: 8px; background: var(--surface); box-shadow: var(--shadow-sm); font-size: 12px; color: var(--text); }
.chart-tip small { color: var(--muted); }
.provider-multipliers { display: grid; grid-template-columns: repeat(auto-fill, minmax(240px, 1fr)); gap: 8px 16px; margin-top: 4px; }
.provider-multiplier { display: flex; align-items: center; gap: 10px; min-width: 0; }
.provider-multiplier label { display: flex; flex-direction: column; flex: 1; min-width: 0; font-size: 13px; color: var(--text); }
.provider-multiplier label span, .provider-multiplier label small { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.provider-multiplier label small { font-size: 11.5px; color: var(--muted); }
.provider-multiplier .input { width: 96px; flex: none; }
.backfill-row { display: flex; gap: 8px; align-items: center; }
.backfill-row :deep(.app-select) { flex: 1; min-width: 0; }
.add-override { display: flex; gap: 8px; margin-bottom: 12px; flex-wrap: wrap; }
.add-override .input { flex: 1; min-width: 200px; max-width: 420px; }
.override-form { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 12px; align-items: end; }
.override-form .wide-note { grid-column: 1 / -1; }
@media (max-width: 520px) {
  .override-form { grid-template-columns: minmax(0, 1fr); }
}
.override-remove { margin-right: auto; }
.override-form .hint { grid-column: 1 / -1; margin: 0; font-size: 11.5px; color: var(--muted); }
</style>
