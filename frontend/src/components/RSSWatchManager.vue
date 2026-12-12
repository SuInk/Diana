<!-- Copyright (c) 2025-now SuInk.
     Licensed under the Limited Redistribution License in the repository root. -->

<template>
  <section class="repository-watch-manager">
    <div class="repository-watch-manager-head">
      <div>
        <h3>订阅与判断</h3>
        <p>点选内置新闻源或粘贴链接，再选发到哪里就能订上。</p>
      </div>
      <button class="btn small primary" type="button" @click="startCreate"><Plus :size="14" aria-hidden="true" />添加订阅</button>
    </div>

    <Modal v-if="editing" :title="editingTask ? '编辑订阅' : '添加订阅'" wide @close="stopEditing">
      <form id="rss-watch-editor-form" @submit.prevent="saveEditor">
        <div class="form-grid repository-watch-form">
          <div class="field wide">
            <label>内置新闻源</label>
            <div class="segmented" role="tablist" aria-label="新闻主题">
              <button v-for="topic in rssPresetTopics" :key="topic.id" type="button" role="tab" :aria-selected="presetTopic === topic.id" :class="{ active: presetTopic === topic.id }" @click="presetTopic = topic.id">{{ topic.label }}</button>
            </div>
            <div class="rss-preset-list">
              <button v-for="preset in currentPresetSources" :key="preset.url" type="button" class="rss-preset-chip" :class="{ active: hasSource(preset.url) }" :aria-pressed="hasSource(preset.url)" :title="preset.url" @click="togglePreset(preset)"><Check v-if="hasSource(preset.url)" :size="13" aria-hidden="true" />{{ preset.name }}<span v-if="preset.english" class="rss-preset-lang">英文</span></button>
            </div>
            <span class="hint">点选就加进这条订阅，可以跨主题多选；选好后只要在下面选发到哪里。</span>
          </div>
          <div class="field wide">
            <label for="rss-watch-paste">粘贴链接添加</label>
            <div class="rss-source-row">
              <input id="rss-watch-paste" v-model.trim="pasteInput" class="input" type="text" placeholder="网站或 RSS 链接、X 主页或 @用户名、B 站空间 / 直播间 / 番剧链接" :disabled="resolving" @keydown.enter.prevent="addPasted" />
              <button class="btn small" type="button" :disabled="resolving || !pasteInput" @click="addPasted"><LoaderCircle v-if="resolving" :size="14" class="spin" aria-hidden="true" /><Plus v-else :size="14" aria-hidden="true" />{{ resolving ? "识别中" : "识别并添加" }}</button>
            </div>
            <span class="hint">贴网站首页也行，会自动找它的 RSS 地址。B 站空间动态容易被风控，建议在链接解析插件里配置 B 站 SESSDATA。</span>
          </div>
          <div class="field wide">
            <label>已选来源（{{ form.sources.length }}/{{ maximumSources }}）</label>
            <div v-if="form.sources.length" class="target-list">
              <div v-for="(source, index) in form.sources" :key="source.kind + source.value" class="rss-source-row">
                <div class="rss-source-picked">
                  <div class="cluster"><span class="badge">{{ sourceKindLabel(source.kind) }}</span><strong>{{ source.label }}</strong></div>
                  <span v-if="source.recent?.length" class="hint">最近：{{ source.recent.join(" / ") }}</span>
                  <span v-else-if="source.kind !== 'twitter' && source.label !== source.value" class="hint rss-source-value">{{ source.value }}</span>
                </div>
                <button class="btn small ghost danger icon-only" type="button" title="移除这个来源" aria-label="移除这个来源" @click="form.sources.splice(index, 1)"><Trash2 :size="14" aria-hidden="true" /></button>
              </div>
            </div>
            <span v-else class="hint">还没有来源：从上面的内置新闻源点选，或粘贴链接添加。</span>
          </div>
          <div class="field wide">
            <label>推送什么</label>
            <div class="rss-preset-list">
              <button v-for="template in ruleTemplates" :key="template.id" type="button" class="rss-preset-chip" :class="{ active: activeTemplate === template.id }" :aria-pressed="activeTemplate === template.id" @click="applyTemplate(template)"><Check v-if="activeTemplate === template.id" :size="13" aria-hidden="true" />{{ template.label }}</button>
            </div>
            <span class="hint">点一下填好推送方式和规则，下面还能接着改。</span>
          </div>
          <div class="field">
            <label for="rss-watch-mode">推送方式</label>
            <AppSelect id="rss-watch-mode" v-model="form.delivery_mode" :options="deliveryModeOptions" aria-label="推送方式" />
            <span v-if="form.delivery_mode === 'all'" class="hint">不筛选，发送全部新条目。</span>
          </div>
          <div v-if="form.delivery_mode === 'llm'" class="field">
            <label for="rss-watch-judge-model">判断模型</label>
            <AppSelect id="rss-watch-judge-model" v-model="form.judge_model_id" :options="judgeModelOptions" aria-label="判断模型" />
            <span class="hint">默认跟随通知机器人的对话模型。</span>
          </div>
          <div v-if="form.delivery_mode !== 'all'" class="field wide">
            <div class="rss-watch-field-label">
              <label for="rss-watch-judge">{{ form.delivery_mode === "regex" ? "正则表达式" : "判断与回复规则" }}</label>
              <button class="btn small ghost" type="button" @click="openAssist(form.delivery_mode === 'regex' ? 'regex' : 'judge')"><Sparkles :size="13" aria-hidden="true" />AI 帮写</button>
            </div>
            <textarea id="rss-watch-judge" v-model.trim="form.judge_prompt" class="input rss-watch-rule" rows="5" required :placeholder="form.delivery_mode === 'regex' ? '例如：(?i)release|更新|发布' : '例如：仅在正式版发布时通知。默认发送原文；需要处理时直接写“翻译成中文”或“总结三点”。'"></textarea>
            <span v-if="form.delivery_mode === 'regex'" class="hint">匹配标题和正文，命中后发送原文；筛选不调用模型。使用 Go 正则语法，支持 (?i) 忽略大小写；不支持前后查找和反向引用。</span>
            <span v-else class="hint">模型默认同时判断文字、图片、视频画面和音频。未明确要求加工时发送原文；明确要求翻译、总结或改写时才发送处理后的内容。分析工具不可用时退回文字判断，原文链接和媒体会自动保留。</span>
          </div>
          <div class="field">
            <label for="rss-watch-interval">检查周期</label>
            <AppSelect id="rss-watch-interval" v-model="intervalValue" :options="intervalOptions" aria-label="检查周期" />
            <span class="hint">多久看一次有没有新内容，默认 15 分钟。</span>
          </div>
          <div class="field wide"><label>通知目标</label><SubscriptionTargetsEditor v-model="form.notification_targets" :profiles="profiles" :default-profile="form.profile_id" :plugin-ids='["official.rss-watch"]' /></div>
          <div class="field wide">
            <label>送达方式</label>
            <div class="segmented repository-watch-destination" role="radiogroup" aria-label="送达方式">
              <button type="button" role="radio" :aria-checked="form.topic_delivery === 'push'" :class="{ active: form.topic_delivery === 'push' }" @click="form.topic_delivery = 'push'">直接推送</button>
              <button type="button" role="radio" :aria-checked="form.topic_delivery === 'pool'" :class="{ active: form.topic_delivery === 'pool' }" @click="form.topic_delivery = 'pool'">放进话题池</button>
            </div>
            <span class="hint">{{ form.topic_delivery === "pool" ? "命中的条目不发群，留在话题池里 48 小时，等群里冷场、机器人主动开口时拿最新的几条找话题；每个群提过一次就不再提。需要该群开着主动开口，以及其中的「群里冷场时联网找新鲜事聊」，私聊目标不使用话题池。" : "命中的条目立即发到通知目标。" }}</span>
          </div>
        </div>
      </form>
      <template #footer>
        <button class="btn small" type="button" :disabled="saving" @click="stopEditing">取消</button>
        <button class="btn small primary" type="submit" form="rss-watch-editor-form" :disabled="saving"><LoaderCircle v-if="saving" :size="14" class="spin" aria-hidden="true" />{{ editingTask ? "保存订阅" : "创建订阅" }}</button>
      </template>
    </Modal>

    <div v-if="loading" class="repository-watch-manager-empty"><LoaderCircle :size="16" class="spin" aria-hidden="true" />正在加载订阅</div>
    <div v-else-if="watches.length" class="repository-watch-manager-list">
      <article v-for="task in watches" :key="task.id" class="repository-watch-manager-item">
        <div class="repository-watch-manager-main">
          <div class="cluster"><strong>{{ watchTitle(task) }}</strong><span v-if="sourceCount(task) > 1" class="badge">{{ sourceCount(task) }} 个来源</span><span v-if="task.feed_delivery === 'pool'" class="badge">话题池 {{ task.feed_topic_pool_size ?? 0 }} 条</span><span class="badge" :class="statusTone(task.status)">{{ statusLabel(task.status) }}</span></div>
          <p class="rss-watch-rule-summary">{{ task.feed_rule_mode === "regex" ? "正则匹配 · " + task.feed_judge_prompt : task.feed_judge_prompt || "全部新条目 · 不筛选" }}</p>
          <div class="task-facts"><span>每 {{ formatInterval(task.interval_seconds || defaultIntervalSeconds) }}</span><SubscriptionDestination v-for="(target, index) in task.notification_targets?.length ? task.notification_targets : [{ profile_id: task.profile_id, platform: task.platform, group_id: task.group_id, user_id: task.user_id }]" :key="index" :platform="target.platform || profiles.find(p => p.id === target.profile_id)?.platform" :profile-id="target.profile_id" :profile-name="profiles.find(p => p.id === target.profile_id)?.name" :group-id="target.group_id" :user-id="target.user_id" /><a v-for="source in taskSources(task)" :key="source.feed_url" :href="sourceHref(source)" target="_blank" rel="noreferrer" style="overflow-wrap: anywhere; max-width: 100%">{{ sourceLabel(source) }}</a></div>
          <p v-if="task.last_error" class="repository-watch-manager-error">{{ task.last_error }}</p>
        </div>
        <div class="repository-watch-manager-actions">
          <button v-if="task.status !== 'cancelled'" class="btn small" type="button" :disabled="busyID === task.id" @click="startEdit(task)"><Pencil :size="14" aria-hidden="true" />编辑</button>
          <button v-if="task.status !== 'cancelled'" class="btn small" type="button" :disabled="busyID === task.id" @click="cancel(task)"><CircleX :size="14" aria-hidden="true" />取消</button>
          <button class="btn small ghost danger" type="button" :disabled="busyID === task.id" @click="remove(task)"><Trash2 :size="14" aria-hidden="true" />删除</button>
        </div>
      </article>
    </div>
    <p v-else class="repository-watch-manager-empty">还没有 RSS 或 Twitter 订阅</p>

    <Modal v-if="assistComposer" :title="assistTitle" initial-focus="#rss-assist-request" @close="closeAssist">
      <div class="stack" style="gap: 12px">
        <div class="field">
          <label for="rss-assist-request">{{ assistRequestLabel }}</label>
          <textarea id="rss-assist-request" v-model="assistComposer.request" class="textarea" rows="4" :placeholder="assistPlaceholder" @keydown.ctrl.enter.prevent="runAssist" @keydown.meta.enter.prevent="runAssist"></textarea>
          <span class="hint">写自然语言即可；生成结果会先在这里预览，不会自动保存订阅。</span>
        </div>
        <div class="field">
          <label>用哪个模型写</label>
          <div class="persona-composer-route">
            <AppSelect :model-value="assistChannelValue" :options="assistChannelOptions" placeholder="请选择提供商 / 分组" @update:model-value="setAssistChannel" />
            <AppSelect :model-value="assistModelValue" :options="assistModelOptions" :disabled="!assistRoute" :placeholder="assistRoute ? '请选择模型' : '跟随对话模型'" @update:model-value="setAssistModel" />
          </div>
          <span class="hint">默认跟随通知机器人的对话模型，也可以只为这次帮写指定其他模型。</span>
        </div>
        <div v-if="assistComposer.result" class="field">
          <label for="rss-assist-result">生成预览</label>
          <textarea id="rss-assist-result" :value="assistComposer.result" class="textarea rss-assist-preview" rows="5" readonly></textarea>
          <span class="hint">确认后点“应用到规则”；之后仍需保存订阅才会生效。</span>
        </div>
      </div>
      <template #footer>
        <button class="btn small" type="button" :disabled="assistBusy" @click="closeAssist">取消</button>
        <button class="btn small" type="button" :disabled="assistBusy || !assistComposer.request.trim()" @click="runAssist"><LoaderCircle v-if="assistBusy" :size="14" class="spin" aria-hidden="true" />{{ assistBusy ? "生成中…" : assistComposer.result ? "重新生成" : "生成草稿" }}</button>
        <button v-if="assistComposer.result" class="btn primary small" type="button" :disabled="assistBusy" @click="applyAssist">应用到规则</button>
      </template>
    </Modal>
  </section>
</template>

<script setup lang="ts">
import { computed, onMounted, ref } from "vue";
import { Check, CircleX, LoaderCircle, Pencil, Plus, Sparkles, Trash2 } from "@lucide/vue";
import { assistRSSRule, cancelRSSWatch, createRSSWatch, deleteRSSWatch, getAssistantTasks, getBotProfileConfig, getConfig, resolveRSSWatchSource, updateRSSWatch, type AssistantTask, type AssistantTaskStatus, type BotProfileConfig, type LLMConfig, type RSSDelivery, type RSSWatchSource } from "../api";
import { askConfirm } from "../lib/confirm";
import { toastError, toastSuccess } from "../lib/toast";
import AppSelect, { type AppSelectOption } from "./AppSelect.vue";
import Modal from "./Modal.vue";
import SubscriptionTargetsEditor from "./SubscriptionTargetsEditor.vue";
import SubscriptionDestination from "./SubscriptionDestination.vue";
import { rssSourceLabel } from "../lib/rss-display";
import { rssIntervalOptions, rssPresetByURL, rssPresetTopics, rssRuleTemplates, type RSSPresetSource, type RSSRuleTemplate } from "../lib/rss-presets";

const props = defineProps<{ prepareAccess?: () => Promise<void>; defaultProfileId?: string }>();
const minimumIntervalSeconds = 5 * 60;
const maximumIntervalSeconds = 365 * 24 * 60 * 60;
const defaultIntervalSeconds = 15 * 60;
// 和后端 maximumRSSWatchSources 保持一致：再多就该拆成两条订阅。
const maximumSources = 10;
const deliveryModeOptions = [{ value: "all", label: "全部推送" }, { value: "regex", label: "正则匹配" }, { value: "llm", label: "LLM 判断" }];
// 一条订阅里的一个来源。value 是交给创建接口的写法：推特是用户名，B 站和 RSS 是链接。
type PickedSource = { kind: SourceKind; value: string; label: string; english?: boolean; recent?: string[] };
const emptyForm = () => ({ notification_targets: [] as import("../api").RepositoryWatchTarget[], sources: [] as PickedSource[], delivery_mode: "llm", topic_delivery: "push" as RSSDelivery, judge_prompt: "", judge_model_id: "", interval_seconds: defaultIntervalSeconds, profile_id: "" });
const watches = ref<AssistantTask[]>([]);
const profiles = ref<BotProfileConfig[]>([]);
const llmChannels = ref<LLMConfig[]>([]);
const loading = ref(false), saving = ref(false), busyID = ref(""), editing = ref(false);
type AssistKind = "regex" | "judge";
type AssistRoute = { profile_id?: string; group?: string; model: string };
const assistComposer = ref<{ kind: AssistKind; request: string; result: string } | null>(null);
const assistRoute = ref<AssistRoute | undefined>(undefined);
const assistBusy = ref(false);
const assistLoaded = ref(false);
const followChatValue = "__follow_chat__";
const groupPrefix = "group:";
const editingTask = ref<AssistantTask | null>(null);
const editorSnapshot = ref("");
const form = ref(emptyForm());
const presetTopic = ref(rssPresetTopics[0].id);
const pasteInput = ref("");
const resolving = ref(false);
const currentPresetSources = computed(() => rssPresetTopics.find((topic) => topic.id === presetTopic.value)?.sources ?? []);
const ruleTemplates = computed(() => rssRuleTemplates(form.value.sources.some((source) => source.english)));
// 规则文字和某个快捷规则一字不差时把它点亮；改过就都不亮。
const activeTemplate = computed(() => ruleTemplates.value.find((template) => template.mode === form.value.delivery_mode && (template.mode === "all" || template.prompt === form.value.judge_prompt))?.id ?? "");
const intervalOptions = computed<AppSelectOption[]>(() => {
  const options = rssIntervalOptions.map((option) => ({ value: String(option.value), label: option.label }));
  const current = form.value.interval_seconds;
  if (!rssIntervalOptions.some((option) => option.value === current)) options.push({ value: String(current), label: `每 ${formatInterval(current)}` });
  return options;
});
const intervalValue = computed({ get: () => String(form.value.interval_seconds), set: (value: string) => { form.value.interval_seconds = Number(value); } });

const judgeModelOptions = computed<AppSelectOption[]>(() => {
  const options: AppSelectOption[] = [{ value: "", label: "跟随对话" }];
  for (const channel of llmChannels.value) {
    if (!channel.id || ["image", "embedding", "tts", "stt", "video"].includes(channel.group || "")) continue;
    options.push({ value: channel.id, label: `${channel.name || channel.id} · ${channel.model || "默认模型"}` });
  }
  const selected = form.value.judge_model_id;
  if (selected && !options.some((option) => option.value === selected)) options.push({ value: selected, label: `配置已不可用：${selected}` });
  return options;
});

async function load(): Promise<void> {
  loading.value = true;
  try {
    const [tasks, config, models] = await Promise.all([getAssistantTasks(), getBotProfileConfig(), getConfig()]);
    llmChannels.value = models.profiles?.length ? models.profiles : [models];
    assistLoaded.value = true;
    watches.value = tasks.items.filter((task) => task.kind === "rss_watch"); profiles.value = (config.profiles?.length ? config.profiles : [config]);
    if (!form.value.profile_id) form.value.profile_id = props.defaultProfileId || profiles.value[0]?.id || "";
  } catch (error) { toastError(error instanceof Error ? error.message : "RSS 订阅加载失败"); } finally { loading.value = false; }
}
function startCreate(): void { pasteInput.value = ""; const profileID = props.defaultProfileId || form.value.profile_id || profiles.value[0]?.id || ""; form.value = { ...emptyForm(), profile_id: profileID }; editingTask.value = null; editing.value = true; markEditorClean(); }

// 和仓库编辑器同样的处理：改动只在本地表单里，关掉之前必须问一次。
function markEditorClean(): void { editorSnapshot.value = JSON.stringify(form.value); }

function editorDirty(): boolean { return editing.value && JSON.stringify(form.value) !== editorSnapshot.value; }

// 外层弹窗的「保存」也要能把正在编辑的订阅一起提交，否则点了保存订阅却没落库。
defineExpose({ hasUnsavedChanges: editorDirty, saveEditor });
function taskSources(task: AssistantTask): RSSWatchSource[] {
  // 老任务没有 feed_sources，按单来源字段回落，编辑框不会一打开就空一格。
  if (task.feed_sources?.length) return task.feed_sources;
  return task.feed_url ? [{ feed_url: task.feed_url, source: task.feed_source, handle: task.feed_handle }] : [];
}
function sourceCount(task: AssistantTask): number { return taskSources(task).length; }
type SourceKind = "twitter" | "rss" | "bilibili";
function isBilibiliSource(source?: string): boolean { return (source ?? "").startsWith("bilibili_"); }
// 编辑框里显示用户填过的短写法，不显示接口地址；后端两种都认。
function bilibiliInputValue(source: RSSWatchSource): string {
  const handle = (source.handle ?? "").trim();
  if (source.source === "bilibili_dynamic") return `dynamic:${handle}`;
  if (source.source === "bilibili_bangumi") return `bangumi:${handle}`;
  if (handle.startsWith("UID ")) return `live:${handle.slice(4)}`;
  if (handle.startsWith("直播间 ")) return `https://live.bilibili.com/${handle.slice(4)}`;
  return source.feed_url;
}
function sourceHref(source: RSSWatchSource): string {
  const handle = (source.handle ?? "").trim();
  if (source.source === "bilibili_dynamic") return `https://space.bilibili.com/${handle}/dynamic`;
  if (source.source === "bilibili_bangumi") return `https://www.bilibili.com/bangumi/play/${handle}`;
  if (handle.startsWith("UID ")) return `https://space.bilibili.com/${handle.slice(4)}`;
  if (handle.startsWith("直播间 ")) return `https://live.bilibili.com/${handle.slice(4)}`;
  return source.feed_url;
}
// 还没抓到 Feed 标题的内置源用内置名字，免得列表里只剩一串地址。
function sourceLabel(source: RSSWatchSource): string { const preset = !source.name?.trim() && source.source !== "twitter" ? rssPresetByURL(source.feed_url) : undefined; return preset ? `RSS · ${preset.name}` : rssSourceLabel(source); }
function watchTitle(task: AssistantTask): string { const sources = taskSources(task); return sources.length > 1 ? sources.map(sourceLabel).join("、") : sources.length === 1 ? sourceLabel(sources[0]) : task.message; }
function sourceKindLabel(kind: SourceKind): string { return kind === "twitter" ? "X" : kind === "bilibili" ? "B 站" : "RSS"; }
function hasSource(value: string): boolean { return form.value.sources.some((source) => source.value === value); }
function addPicked(source: PickedSource): boolean {
  if (hasSource(source.value)) { toastError("这个来源已经在列表里了"); return false; }
  if (form.value.sources.length >= maximumSources) { toastError(`一条订阅最多 ${maximumSources} 个来源，再多请另建一条`); return false; }
  // 新订阅还没写规则时，加第一个来源顺手填上「只推重要的」，点选来源 + 选群就能保存。
  const wasTemplate = activeTemplate.value;
  form.value.sources.push(source);
  if (form.value.delivery_mode === "llm" && (!form.value.judge_prompt.trim() || wasTemplate)) {
    const template = ruleTemplates.value.find((item) => item.id === (wasTemplate || "important"));
    if (template) form.value.judge_prompt = template.prompt;
  }
  return true;
}
function togglePreset(preset: RSSPresetSource): void {
  const index = form.value.sources.findIndex((source) => source.value === preset.url);
  if (index >= 0) { form.value.sources.splice(index, 1); return; }
  addPicked({ kind: "rss", value: preset.url, label: preset.name, english: preset.english });
}
async function addPasted(): Promise<void> {
  const input = pasteInput.value.trim();
  if (!input || resolving.value) return;
  resolving.value = true;
  try {
    const resolved = await resolveRSSWatchSource(input, form.value.notification_targets[0]?.profile_id || form.value.profile_id);
    const preset = rssPresetByURL(resolved.value);
    const label = resolved.kind === "twitter" ? `@${resolved.handle || resolved.value}` : preset?.name || resolved.name || resolved.value;
    if (addPicked({ kind: resolved.kind, value: resolved.value, label, english: preset?.english, recent: resolved.recent })) pasteInput.value = "";
  } catch (error) { toastError(error instanceof Error ? error.message : "识别失败"); } finally { resolving.value = false; }
}
function applyTemplate(template: RSSRuleTemplate): void { form.value.delivery_mode = template.mode; form.value.judge_prompt = template.prompt; }

const assistTitle = computed(() => assistComposer.value?.kind === "regex" ? "AI 帮写正则表达式" : "AI 帮写判断与回复规则");
const assistRequestLabel = computed(() => assistComposer.value?.kind === "regex" ? "想筛选什么内容" : "想在什么情况下通知，是否需要处理原文");
const assistPlaceholder = computed(() => assistComposer.value?.kind === "regex" ? "例如：只匹配正式版、稳定版和版本发布" : "例如：仅通知已正式发布的新版本；翻译成中文并总结三个要点");
const assistChannelOptions = computed<AppSelectOption[]>(() => {
  const options: AppSelectOption[] = [{ value: followChatValue, label: "跟随对话", hint: "使用通知机器人的对话模型" }];
  const groups = new Map<string, number>();
  for (const channel of llmChannels.value) { const group = channel.group?.trim() || "default"; groups.set(group, (groups.get(group) ?? 0) + 1); }
  for (const [group, count] of groups) if (count > 1) options.push({ value: groupPrefix + group, label: `${group === "default" ? "默认分组" : group}（提供商分组）`, hint: `${count} 个提供商按顺序降级` });
  for (const channel of llmChannels.value) if (channel.id) options.push({ value: channel.id, label: channel.name || channel.id, hint: `${channel.models?.filter(model => !model.disabled).length || (channel.model ? 1 : 0)} 个模型` });
  return options;
});
const assistChannelValue = computed(() => assistRoute.value ? (assistRoute.value.group ? groupPrefix + assistRoute.value.group : assistRoute.value.profile_id || "") : followChatValue);
const assistModelOptions = computed<AppSelectOption[]>(() => {
  if (!assistRoute.value) return [];
  const channels = assistRoute.value.group ? llmChannels.value.filter(channel => (channel.group?.trim() || "default") === assistRoute.value?.group) : llmChannels.value.filter(channel => channel.id === assistRoute.value?.profile_id);
  const models = new Map<string, string>();
  for (const channel of channels) {
    if (channel.model) models.set(channel.model, channel.model);
    for (const model of channel.models ?? []) if (!model.disabled && model.id) models.set(model.id, model.name && model.name !== model.id ? `${model.name} (${model.id})` : model.id);
  }
  return [...models].map(([value, label]) => ({ value, label }));
});
const assistModelValue = computed(() => assistRoute.value?.model ?? "");

async function openAssist(kind: AssistKind): Promise<void> {
  assistRoute.value = undefined;
  assistComposer.value = { kind, request: form.value.judge_prompt, result: "" };
  if (assistLoaded.value) return;
  assistLoaded.value = true;
  try { llmChannels.value = (await getConfig()).profiles ?? []; } catch { llmChannels.value = []; }
}
function closeAssist(): void { if (!assistBusy.value) assistComposer.value = null; }
function setAssistChannel(value: string): void {
  if (value === followChatValue) { assistRoute.value = undefined; return; }
  assistRoute.value = value.startsWith(groupPrefix) ? { group: value.slice(groupPrefix.length), model: "" } : { profile_id: value, model: "" };
  assistRoute.value.model = assistModelOptions.value[0]?.value ?? "";
}
function setAssistModel(value: string): void { if (assistRoute.value) assistRoute.value.model = value; }
async function runAssist(): Promise<void> {
  if (assistBusy.value || !assistComposer.value) return;
  const request = assistComposer.value.request.trim();
  if (!request) { toastError("请先写一句需求"); return; }
  const botID = form.value.notification_targets[0]?.profile_id || form.value.profile_id;
  const chatRoute = profiles.value.find(profile => profile.id === botID)?.model_roles?.chat;
  const route = assistRoute.value ?? { profile_id: chatRoute?.profile_id || chatRoute?.provider_id, group: chatRoute?.group, model: chatRoute?.model_id || chatRoute?.model || "" };
  const composer = assistComposer.value;
  assistBusy.value = true;
  try {
    const result = await assistRSSRule(composer.kind, request, { profile_id: route.profile_id, group: route.group, model: route.model });
    const text = result.text?.trim();
    if (!text) { toastError("模型没有返回可用内容"); return; }
    if (assistComposer.value === composer) composer.result = text;
  } catch (error) { toastError(error instanceof Error ? error.message : "AI 帮写失败"); } finally { assistBusy.value = false; }
}
function applyAssist(): void {
  const composer = assistComposer.value;
  if (!composer?.result) return;
  const expectedMode = composer.kind === "judge" ? "llm" : composer.kind;
  if (form.value.delivery_mode !== expectedMode) { toastError("推送方式已变化，未应用 AI 草稿"); return; }
  form.value.judge_prompt = composer.result;
  assistComposer.value = null;
  toastSuccess("AI 草稿已应用，保存订阅后生效");
}
function startEdit(task: AssistantTask): void {
  editingTask.value = task;
  const sources: PickedSource[] = taskSources(task).map((source) => {
    if (source.source === "twitter") return { kind: "twitter", value: source.handle ?? "", label: `@${source.handle ?? ""}` };
    if (isBilibiliSource(source.source)) return { kind: "bilibili", value: bilibiliInputValue(source), label: rssSourceLabel(source).replace(/^B 站 · /, "") };
    const preset = rssPresetByURL(source.feed_url);
    return { kind: "rss", value: source.feed_url, label: preset?.name || source.name?.trim() || source.feed_url, english: preset?.english };
  });
  form.value = { notification_targets: task.notification_targets?.length ? task.notification_targets.map(t => ({ ...t, profile_id: t.profile_id || task.profile_id })) : [{ profile_id: task.profile_id, destination: task.group_id ? "group" : "private", group_id: task.group_id, user_id: task.user_id }], sources, delivery_mode: task.feed_rule_mode || (task.feed_judge_prompt?.trim() ? "llm" : "all"), topic_delivery: task.feed_delivery === "pool" ? "pool" : "push", judge_prompt: task.feed_judge_prompt ?? "", judge_model_id: task.feed_judge_model_id ?? "", interval_seconds: task.interval_seconds || defaultIntervalSeconds, profile_id: task.profile_id ?? "" };
  editing.value = true;
  markEditorClean();
}
async function stopEditing(): Promise<void> {
  if (saving.value) return;
  if (editorDirty() && !(await askConfirm({ title: "放弃未保存的订阅配置？", message: "这条 RSS 订阅的改动还没保存，关闭后会丢失。", confirmLabel: "放弃改动", danger: true }))) return;
  editing.value = false;
  editingTask.value = null;
  editorSnapshot.value = "";
}
async function saveEditor(): Promise<boolean> {
  if (!form.value.sources.length) return rejectEditor("请至少选一个新闻源或粘贴一个链接");
  if (form.value.delivery_mode !== "all" && !form.value.judge_prompt.trim()) return rejectEditor("请填写筛选与回复规则，或选择全部推送");
  if (form.value.interval_seconds < minimumIntervalSeconds || form.value.interval_seconds > maximumIntervalSeconds) return rejectEditor("检查周期必须在 5 分钟到 365 天之间");

  if (!form.value.notification_targets.length || form.value.notification_targets.some(t => !t.profile_id || !(t.destination === "group" ? t.group_id : t.user_id))) return rejectEditor("请为每个通知目标选择机器人并填写会话 ID");
  if (saving.value) return false;
  saving.value = true;
  try {
    await props.prepareAccess?.();
    // 推特按用户名交，B 站和 RSS 都按链接交，后端再各自识别。
    const source = { twitter_handles: form.value.sources.filter((item) => item.kind === "twitter").map((item) => item.value), feed_urls: form.value.sources.filter((item) => item.kind !== "twitter").map((item) => item.value) };
    const common = { notification_targets: form.value.notification_targets, ...source, reply_mode: "decision", judge_model_id: form.value.delivery_mode === "llm" ? form.value.judge_model_id : "", media_mode: "video_audio", media_failure: "text", rule_mode: form.value.delivery_mode, judge_prompt: form.value.delivery_mode === "all" ? "" : form.value.judge_prompt, delivery: form.value.topic_delivery, interval_seconds: form.value.interval_seconds };
    if (editingTask.value) await updateRSSWatch(editingTask.value.id, common); else await createRSSWatch({ ...common, profile_id: form.value.notification_targets[0]?.profile_id });
    toastSuccess(editingTask.value ? "RSS 订阅已更新" : "RSS 订阅已创建，当前内容已作为基线"); editing.value = false; editingTask.value = null; await load();
    return true;
  } catch (error) { toastError(error instanceof Error ? error.message : "RSS 订阅保存失败"); return false; } finally { saving.value = false; }
}
function rejectEditor(message: string): false { toastError(message); return false; }
async function cancel(task: AssistantTask): Promise<void> { if (!await askConfirm({ title: "取消 RSS 订阅", message: `停止 ${watchTitle(task)} 的订阅？`, confirmLabel: "取消订阅", danger: true })) return; busyID.value = task.id; try { await cancelRSSWatch(task.id); toastSuccess("RSS 订阅已取消"); await load(); } catch (error) { toastError(error instanceof Error ? error.message : "取消失败"); } finally { busyID.value = ""; } }
async function remove(task: AssistantTask): Promise<void> { if (!await askConfirm({ title: "删除 RSS 订阅", message: `永久删除 ${watchTitle(task)} 的订阅记录？`, confirmLabel: "删除", danger: true })) return; busyID.value = task.id; try { await deleteRSSWatch(task.id); toastSuccess("RSS 订阅已删除"); await load(); } catch (error) { toastError(error instanceof Error ? error.message : "删除失败"); } finally { busyID.value = ""; } }
function statusLabel(value: AssistantTaskStatus): string { return { active: "运行中", retrying: "重试中", paused: "已暂停", used: "已执行", cancelled: "已取消", expired: "已到期" }[value] ?? value; }
function statusTone(value: AssistantTaskStatus): string { return value === "active" ? "ok" : value === "retrying" ? "warn" : value === "cancelled" ? "err" : ""; }
function formatInterval(seconds: number): string { return seconds % 86400 === 0 ? `${seconds / 86400} 天` : seconds % 3600 === 0 ? `${seconds / 3600} 小时` : seconds % 60 === 0 ? `${seconds / 60} 分钟` : `${seconds} 秒`; }
onMounted(() => void load());
</script>
