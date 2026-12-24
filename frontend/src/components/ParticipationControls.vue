<script setup lang="ts">
import { computed, useId } from "vue";
import { CornerDownRight } from "@lucide/vue";
import AppNumberInput from "./AppNumberInput.vue";
import AppSelect from "./AppSelect.vue";
import AppSwitch from "./AppSwitch.vue";
import { shownFallbackText, storedFallbackText, usingFallbackText } from "../lib/fallback-text";
import { changeMergeMode, mergeModes, participationMergeMode, quickFollowupSettings, maxQuickFollowupWindowSeconds, mentionFollowupSettings, maxMentionFollowupMinutes, maxMentionFollowupMessages, displayedTriggerMode, triggerModeOptions, defaultMergeMessages, defaultMergeWindowSeconds, defaultRuleTriggerChance, defaultParticipationCooldownSeconds, maxMergeWindowSeconds, maxMergeMessages, participationLevelLabel, participationLevelNote, participationPreset, participationPresetName, proactiveCriteriaMaxLength, type ParticipationPreferences } from "../lib/participation";

// criteriaOptional：机器人页已经能直接改内置判据，补充判据只在留有旧值时露出来，
// 让人看得见、清得掉——藏起来的旧值照样拼进评分提示词。
const props = defineProps<{ modelValue?: ParticipationPreferences; level?: string; inheritable?: boolean; inheritedValue?: ParticipationPreferences; criteria?: string; criteriaOptional?: boolean; inheritedCriteria?: string }>();
const emit = defineEmits<{ "update:modelValue": [value: ParticipationPreferences | undefined]; "update:criteria": [value: string] }>();
const id = useId();
const value = computed(() => props.modelValue ?? (props.level ? participationPreset(props.level) : props.inheritedValue ?? participationPreset("low")));
const inherited = computed(() => props.inheritable && !props.modelValue && !props.level);
const cooldownSeconds = computed(() => value.value.cooldown_seconds ?? defaultParticipationCooldownSeconds);
const triggerMode = computed(() => displayedTriggerMode(value.value.trigger_mode));
const semantic = computed(() => triggerMode.value === "semantic");
function setTriggerMode(mode: string) {
  if (mode === triggerMode.value) return;
  const selected = triggerModeOptions.find(item => item.value === mode);
  if (selected) emit("update:modelValue", { ...value.value, trigger_mode: selected.value });
}
function setAutoChance(enabled: boolean) {
  emit("update:modelValue", { ...value.value, trigger_mode: enabled ? "rules" : "random" });
}
const preset = computed(() => participationPresetName(value.value));

type RatingKey = "chat_level";
type LevelOption = { value: string; label: string; hint: string };
// 档位名后面统一带上后端的分数门槛，数字只在 participation.ts 里维护。
function levelOptions(options: LevelOption[]): LevelOption[] {
  return options.map(option => ({ ...option, label: participationLevelLabel(option.value, { label: option.label }) }));
}

const settings = [
  {
    key: "chat_level" as const,
    label: "主动闲聊",
    description: "档位越高，机器人越容易加入闲聊。直接找它说话、在等它回应时，闲聊档位不影响回复。",
    options: levelOptions([
      { value: "off", label: "从不闲聊", hint: "不主动插话，只回 @、引用、点名，以及紧接着问它的话。" },
      { value: "minimal", label: "很少插话", hint: "非常适合参与时才开口。" },
      { value: "low", label: "偶尔接话", hint: "比较适合参与时才接一句。" },
      { value: "medium", label: "适度参与", hint: "有合适的话就自然加入。" },
      { value: "high", label: "积极参与", hint: "更容易参与分享和闲聊。" },
      { value: "always", label: "完全不限制", hint: "不限制主动闲聊，机器人仍可选择保持沉默。" },
    ]),
  },
];

function ratingLevel(key: RatingKey) {
  return value.value[key] ?? (preset.value === "off" ? "off" : preset.value === "max" ? "always" : preset.value);
}
// 「频繁参与」已去掉，后端把旧配置里的 extreme 按「积极参与」执行，这里也照这样显示。
function displayedLevel(key: RatingKey) {
  const level = ratingLevel(key);
  return level === "extreme" ? "high" : level;
}
function setRatingLevel(key: RatingKey, level: string) {
  emit("update:modelValue", { ...value.value, [key]: level });
}
function updateCooldown(event: Event) {
  const input = event.target as HTMLInputElement;
  if (input.value === "" || !Number.isFinite(input.valueAsNumber)) return;
  const next = Math.max(0, Math.min(3600, Math.round(input.valueAsNumber)));
  input.value = String(next);
  emit("update:modelValue", { ...value.value, cooldown_seconds: next });
}
const mergeWindow = computed(() => value.value.merge_window_seconds || defaultMergeWindowSeconds);
const messageLimit = computed(() => value.value.merge_max_messages || defaultMergeMessages);
const mergeMode = computed(() => participationMergeMode(value.value));
const followup = computed(() => quickFollowupSettings(value.value));
const inheritedFollowup = computed(() => inherited.value && props.inheritedValue && followup.value.available);
const mentionFollowup = computed(() => mentionFollowupSettings(value.value));
// 只改一项时把另一项的当前值一起写下，免得两项都为 0 时又被当成默认值。
function updateMentionFollowup(patch: Partial<ParticipationPreferences>) {
  emit("update:modelValue", { ...value.value, mention_followup_minutes: mentionFollowup.value.minutes, mention_followup_messages: mentionFollowup.value.messages, ...patch });
}
function updateFollowup(patch: Partial<ParticipationPreferences>) {
  emit("update:modelValue", { ...value.value, ...patch });
}
function setMergeMode(mode: string) {
  const selected = mergeModes.find(item => item.value === mode);
  if (selected && selected.value !== mergeMode.value) {
    emit("update:modelValue", changeMergeMode(value.value, selected.value));
  }
}
function updateMessageLimit(count: number) {
  if (count === messageLimit.value) return;
  emit("update:modelValue", { ...value.value, merge_max_messages: count });
}
function updateMergeWindow(seconds: number) {
  if (seconds === mergeWindow.value) return;
  emit("update:modelValue", { ...value.value, merge_window_seconds: seconds === defaultMergeWindowSeconds ? 0 : seconds });
}
function updateRuleChance(event: Event) {
  const input = event.target as HTMLInputElement;
  if (input.value === "" || !Number.isFinite(input.valueAsNumber)) return;
  const chance = Math.max(0, Math.min(100, Math.round(input.valueAsNumber)));
  input.value = String(chance);
  emit("update:modelValue", { ...value.value, rule_chance: chance });
}
function restoreCooldown(event: Event) {
  (event.target as HTMLInputElement).value = String(cooldownSeconds.value);
}
// 切回「跟随机器人」时把判据一起清掉。判据栏跟着整块收起来，留着的值在界面上
// 既看不见也改不掉，却照样覆盖机器人那份——群里唯一能察觉的症状是它接话口径不对。
function selectSource(source: string) {
  if (source === "inherit") {
    emit("update:criteria", "");
    emit("update:modelValue", undefined);
    return;
  }
  emit("update:modelValue", { ...value.value });
}
// 群里没单独写补充判据时用的是机器人那份，框里直接显示它；改回一样的内容仍算跟随。
const criteriaText = computed(() => shownFallbackText(props.criteria, props.inheritedCriteria));
const criteriaInherited = computed(() => usingFallbackText(props.criteria, props.inheritedCriteria));
function updateCriteria(event: Event) {
  emit("update:criteria", storedFallbackText((event.target as HTMLTextAreaElement).value, props.inheritedCriteria));
}
</script>

<template>
  <div class="participation-controls">
    <div v-if="inheritable" class="configuration-source">
      <div class="setting-copy">
        <label :for="id + '-source'">配置来源</label>
        <p v-if="inheritedFollowup && mergeMode === 'time'" class="setting-help">跟随机器人，仅按时间合并，从第一条起等 {{ mergeWindow }} 秒。</p>
        <p v-else-if="inheritedFollowup" class="setting-help">跟随机器人，满 {{ mergeWindow }} 秒或 {{ messageLimit }} 条就判断，先到为准。</p>
        <p v-else-if="inherited" class="setting-help">使用所属机器人的接话设置。</p>
      </div>
      <AppSelect :id="id + '-source'" aria-label="配置来源" :model-value="inherited ? 'inherit' : 'custom'" :options="[{value:'inherit',label:'跟随机器人'},{value:'custom',label:'本群设置'}]" @update:model-value="selectSource" />
    </div>
    <p v-if="inheritedFollowup" class="followup-hint">
      <CornerDownRight :size="15" aria-hidden="true" />
      <span><strong>连续追问加速{{ followup.enabled ? "" : "已关闭" }}</strong>{{ followup.hint }}</span>
    </p>
    <template v-if="!inherited">
      <div class="participation-fields">
        <section class="participation-setting">
          <div class="setting-copy">
            <label :for="id + '-mode'">触发模式</label>
            <p v-if="semantic" class="setting-help">由模型结合上下文判断是否接话。</p>
            <p v-else-if="triggerMode === 'rules'" class="setting-help">按概率主动接话，跳过模型评分。生成回复仍可能调用模型。</p>
            <p v-else class="setting-help">只回应 @、引用回复和点名，不主动接话。</p>
          </div>
          <AppSelect :id="id + '-mode'" aria-label="触发模式" :model-value="triggerMode" :options="triggerModeOptions" @update:model-value="setTriggerMode" />
        </section>
        <section v-if="triggerMode === 'rules'" class="participation-setting">
          <div class="setting-copy">
            <label :for="id + '-chance'">随机接话概率（%）</label>
            <p class="setting-help">默认 30%。设为 0 时只回应 @、引用回复和点名。</p>
          </div>
          <input :id="id + '-chance'" class="input" type="number" min="0" max="100" step="1" aria-label="随机接话概率" :value="value.rule_chance ?? defaultRuleTriggerChance" @input="updateRuleChance" @blur="($event.target as HTMLInputElement).value = String(value.rule_chance ?? defaultRuleTriggerChance)" />
          <div class="field wide">
            <label class="switch">
              <input type="checkbox" :checked="value.trigger_mode === 'rules'" @change="setAutoChance(($event.target as HTMLInputElement).checked)" />
              <span class="track" aria-hidden="true"></span>
              <span class="switch-label">自动调整概率</span>
            </label>
            <span class="hint">开启后，遇到提问或追问会提高概率，群聊活跃时会降低概率。关闭后使用固定概率。</span>
          </div>
          <div class="field wide cooldown-setting">
            <label :for="id + '-rule-cooldown'">随机接话冷却时间（秒）</label>
            <input :id="id + '-rule-cooldown'" class="input" type="number" min="0" max="3600" step="1" :value="cooldownSeconds" @input="updateCooldown" @blur="restoreCooldown" />
            <span class="hint">只限制主动接话，@、引用回复和点名不受影响。</span>
          </div>
        </section>
        <section v-if="triggerMode === 'mention'" class="participation-setting">
          <div class="setting-copy">
            <AppSwitch class="followup-switch" :model-value="mentionFollowup.enabled" @update:model-value="updateFollowup({ mention_followup_enabled: $event })">回复后继续判断</AppSwitch>
            <p class="setting-help">{{ mentionFollowup.enabled ? mentionFollowup.hint : "开启后，机器人说话后的一段时间或几条消息里，没点名的追问也会调用模型判断。" }}</p>
          </div>
          <div v-if="mentionFollowup.enabled" class="wait-fields">
            <div class="followup-field">
              <label :for="id + '-mention-minutes'">时长</label>
              <div class="threshold-input">
                <AppNumberInput :id="id + '-mention-minutes'" label="回复后继续判断（分钟）" class="wait-input" :show-controls="false" :min="0" :max="maxMentionFollowupMinutes" :model-value="mentionFollowup.minutes" @update:model-value="updateMentionFollowup({ mention_followup_minutes: $event })" />
                <span aria-hidden="true">分钟</span>
              </div>
            </div>
            <div class="followup-field">
              <label :for="id + '-mention-messages'">条数</label>
              <div class="threshold-input">
                <AppNumberInput :id="id + '-mention-messages'" label="回复后继续判断（条）" class="wait-input" :show-controls="false" :min="0" :max="maxMentionFollowupMessages" :model-value="mentionFollowup.messages" @update:model-value="updateMentionFollowup({ mention_followup_messages: $event })" />
                <span aria-hidden="true">条</span>
              </div>
            </div>
          </div>
        </section>
        <section v-for="setting in semantic ? settings : []" :key="setting.key" class="participation-setting">
          <div class="setting-copy">
            <label :for="id + '-' + setting.key">{{ setting.label }}</label>
            <p class="setting-help">{{ setting.description }}</p>
          </div>
          <AppSelect :id="id + '-' + setting.key" :aria-label="setting.label" :model-value="displayedLevel(setting.key)" :options="setting.options" @update:model-value="setRatingLevel(setting.key, $event)" />
        </section>
        <section v-if="semantic" class="participation-setting" :aria-labelledby="id + '-merge-label'">
          <div class="setting-copy">
            <label :id="id + '-merge-label'" :for="id + '-merge'">合并判断</label>
            <p v-if="mergeMode === 'single'" class="setting-help">每条消息单独评分，模型调用次数更多。</p>
            <p v-else-if="mergeMode === 'time'" class="setting-help">从第一条起等 {{ mergeWindow }} 秒，连发不重置计时。每批最多评最近 {{ maxMergeMessages }} 条。</p>
            <p v-else-if="messageLimit === 1" class="setting-help">设为 1 条时，每条消息都会立即评分。</p>
            <p v-else-if="mergeMode === 'count'" class="setting-help">每攒够 {{ messageLimit }} 条判断一次，不设超时。</p>
            <p v-else class="setting-help">从第一条起计时，满 {{ mergeWindow }} 秒或 {{ messageLimit }} 条就判断，先到为准。</p>
          </div>
          <div class="merge-fields">
            <AppSelect :id="id + '-merge'" aria-label="合并判断" :model-value="mergeMode" :options="mergeModes" @update:model-value="setMergeMode" />
            <div v-if="mergeMode !== 'single'" class="wait-fields">
              <div v-if="mergeMode !== 'count'" class="threshold-input">
                <AppNumberInput :id="id + '-wait'" label="时间阈值（秒）" class="wait-input" :show-controls="false" :min="1" :max="maxMergeWindowSeconds" :model-value="mergeWindow" @update:model-value="updateMergeWindow" />
                <span aria-hidden="true">秒</span>
              </div>
              <div v-if="mergeMode !== 'time'" class="threshold-input">
                <AppNumberInput :id="id + '-limit'" label="条数阈值（条）" class="wait-input" :show-controls="false" :min="1" :max="maxMergeMessages" :model-value="messageLimit" @update:model-value="updateMessageLimit" />
                <span aria-hidden="true">条</span>
              </div>
            </div>
          </div>
          <template v-if="followup.available">
            <div class="setting-copy">
              <AppSwitch class="followup-switch" :model-value="followup.enabled" @update:model-value="updateFollowup({ quick_followup_disabled: !$event })">连续追问加速</AppSwitch>
              <p class="setting-help">{{ followup.hint }}</p>
            </div>
            <div v-if="followup.enabled" class="wait-fields">
              <div class="followup-field">
                <label :for="id + '-followup-window'">追问窗口</label>
                <div class="threshold-input">
                  <AppNumberInput :id="id + '-followup-window'" label="追问窗口（秒）" class="wait-input" :show-controls="false" :min="1" :max="maxQuickFollowupWindowSeconds" :model-value="followup.windowSeconds" @update:model-value="updateFollowup({ quick_followup_window_seconds: $event })" />
                  <span aria-hidden="true">秒</span>
                </div>
              </div>
              <div class="followup-field">
                <label :for="id + '-followup-wait'">最多等待</label>
                <div class="threshold-input">
                  <AppNumberInput :id="id + '-followup-wait'" label="追问最多等待（秒）" class="wait-input" :show-controls="false" :min="1" :max="maxMergeWindowSeconds" :model-value="followup.waitSeconds" @update:model-value="updateFollowup({ quick_followup_wait_seconds: $event })" />
                  <span aria-hidden="true">秒</span>
                </div>
              </div>
            </div>
          </template>
        </section>
        <section v-if="semantic && (!criteriaOptional || criteria?.trim())" class="participation-setting criteria-setting">
          <div class="setting-copy">
            <label :for="id + '-criteria'">补充判据</label>
            <p v-if="criteriaOptional" class="setting-help">旧版留下的补充判据，仍会拼进评分提示词。内置判据现在可以在下面的「接话评分提示词」里直接改，这里清空后不再显示。</p>
            <p v-else-if="inheritedCriteria?.trim()" class="setting-help">本群特有的称呼、黑话和禁区，帮它判断这句话该不该接。{{ criteriaInherited ? "框里是机器人的补充判据，本群正跟着用；改了只对本群生效。" : "已为本群单独改过；清空或改回机器人那份就恢复跟随。" }}</p>
            <p v-else class="setting-help">本群特有的称呼、黑话和禁区，帮它判断这句话该不该接。留空只用内置判据。</p>
          </div>
          <textarea :id="id + '-criteria'" class="textarea" rows="3" :maxlength="proactiveCriteriaMaxLength" :value="criteriaText" placeholder="例：群里叫「鸽子」是催更，不是骂人。不要接和考试答案有关的话题。" @input="updateCriteria"></textarea>
        </section>
      </div>
      <details v-if="semantic" class="participation-explanation">
        <summary>了解判断逻辑</summary>
        <div class="explanation-body">
          <p><strong>直接对话</strong>　有人 @ 机器人、引用它的回复或叫它的名字时，会直接触发回复。没有点名的追问，机器人会结合上下文判断；只是顺着它的话吐槽、附和的，按主动闲聊处理，连着接了几轮又没人问它，就会越来越少接。只想让它回应明确的点名和引用，可以选择「仅 @ 和提及」。</p>
          <p><strong>主动闲聊</strong>　群友互相聊天时，机器人会判断此时插话是否合适。档位旁的数字是主动接话所需的最低分，例如「很少插话」{{ participationLevelNote("minimal", true) }}，「积极参与」{{ participationLevelNote("high", true) }}。分数达标后，机器人仍可选择保持沉默。</p>
          <p>机器人刚发过言时，通常会少插话。语义判断没有固定的闲聊冷却时间。群友问彼此的安排、重复发相同的内容时，机器人也会尽量少打扰。</p>
          <p v-if="followup.available && followup.enabled"><strong>连续追问加速</strong>　「追问窗口」从机器人回复时算起，「最多等待」从收到追问时算起，不含排队和生成回复的时间。中间有群友插话，或追问时 @、引用了别人，就按普通消息处理。已识别的机器人发言不算插话。</p>
          <p v-if="!value.merge_disabled"><strong>单独点名</strong>　只发 @ 或只叫名字时，机器人最多等 3 秒，让对方补充问题。点名时带上问题、引用机器人回复或发私聊，都不用等这 3 秒。</p>
          <p><strong>搜索和工具</strong>　需要搜索或调用工具的问题也可以接话。对方要求停止，或对话陷入重复时，机器人会保持沉默。</p>
          <p><strong>补充判据</strong>　帮助机器人理解群里的称呼、黑话和约定，不改变闲聊档位、评分规则或冷却时间。本群填写后只用本群的内容，留空则跟随机器人。</p>
        </div>
      </details>
    </template>
  </div>
</template>

<style scoped>
.participation-controls { container-type: inline-size; display: grid; gap: 12px; min-width: 0; }
.participation-fields { display: grid; min-width: 0; }
/* 档位名后面要跟得下「（≥0.90，最严）」，220px 会把门槛截成省略号。 */
.participation-setting, .configuration-source { display: grid; grid-template-columns: minmax(0, 1fr) 260px; align-items: center; gap: 12px 24px; min-width: 0; }
.participation-setting { padding: 14px 0; border-bottom: 1px solid var(--border); }
.participation-setting:first-child { padding-top: 4px; }
.participation-setting:last-child { border-bottom: 0; }
.setting-copy { display: grid; gap: 4px; min-width: 0; }
.setting-copy > label { display: block; margin: 0; color: var(--text); font-size: 14px; font-weight: 600; line-height: 1.5; }
.participation-setting > .app-select, .configuration-source > .app-select { width: 260px; max-width: 100%; min-width: 0; }
.setting-help { margin: 0; color: var(--muted); font-size: 12px; line-height: 1.6; overflow-wrap: anywhere; }
.followup-hint { grid-column: 1 / -1; display: flex; align-items: flex-start; gap: 7px; margin: 0; font-size: 13px; line-height: 1.65; color: var(--text-secondary); }
.followup-hint svg { flex: none; margin-top: 3px; color: var(--accent-strong); }
.followup-hint strong { margin-right: 8px; font-weight: 600; color: var(--text); white-space: nowrap; }
.followup-switch { justify-self: start; font-size: 14px; font-weight: 600; }
.followup-field { display: grid; min-width: 0; gap: 6px; }
.followup-field > label { margin: 0; font-size: 12px; font-weight: 500; color: var(--text-secondary); }
.cooldown-setting { margin-top: 8px; }
.merge-fields { display: grid; gap: 8px; min-width: 0; }
.merge-fields > .app-select { width: 100%; min-width: 0; }
.wait-fields { display: grid; min-width: 0; grid-auto-flow: column; grid-auto-columns: minmax(0, 1fr); gap: 12px; }
.threshold-input { position: relative; min-width: 0; }
.threshold-input .wait-input { width: 100%; }
.threshold-input :deep(input) { text-align: left; padding: 0 36px 0 12px; }
.threshold-input span { position: absolute; right: 12px; top: 50%; transform: translateY(-50%); color: var(--muted); font-size: 13px; pointer-events: none; }
/* 判据是整段文字，挤在 260px 那一列里只剩十来个字的可视宽度。 */
.criteria-setting { grid-template-columns: minmax(0, 1fr); }
.criteria-setting > .textarea { width: 100%; min-width: 0; resize: vertical; }
.participation-explanation { border-top: 1px solid var(--border); padding-top: 12px; min-width: 0; }
.participation-explanation summary { width: fit-content; cursor: pointer; color: var(--muted); font-size: 13px; line-height: 1.6; }
.participation-explanation summary:hover { color: var(--text); }
.participation-explanation summary:focus-visible { outline: 2px solid var(--accent); outline-offset: 4px; }
.explanation-body { max-width: 900px; color: var(--muted); font-size: 12px; line-height: 1.7; }
.explanation-body p { margin: 10px 0 0; }
.explanation-body strong { color: var(--text-secondary); font-weight: 600; }
@container (max-width: 520px) {
  .participation-setting, .configuration-source { grid-template-columns: minmax(0, 1fr); gap: 8px; }
  .participation-setting > .app-select, .configuration-source > .app-select { width: 100%; }
}
</style>
