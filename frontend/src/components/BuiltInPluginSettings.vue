<!-- Copyright (c) 2025-now SuInk.
     Licensed under the Limited Redistribution License in the repository root. -->
<template>
  <!-- 文件解析、文件交付这类已内化的能力不再出现在插件页，可调参数挂在机器人页，
       随页面的「保存配置」一起提交。插件设置所有机器人共用一份。 -->
  <div class="stack builtin-plugin-settings">
    <p v-if="loadError" role="alert" class="error-text">{{ loadError }}</p>
    <p v-else-if="!state" class="hint">正在读取…</p>
    <template v-else>
      <PluginSettingField
        v-for="spec in primarySpecs"
        :key="spec.key"
        :spec="spec"
        :form="form"
        :field-id="`${pluginId}-${spec.key}`"
        :clearing="clearSecrets.includes(spec.key)"
        :secret-configured="secretConfigured(spec.key)"
        :secret-placeholder="secretPlaceholder(spec.key)"
        @toggle-clear="toggleClearSecret" @cancel-clear="cancelClearSecret"
      />
      <details v-if="advancedSpecs.length" class="builtin-plugin-advanced">
        <summary>{{ advancedLabel }}</summary>
        <div class="stack">
          <PluginSettingField
            v-for="spec in advancedSpecs"
            :key="spec.key"
            :spec="spec"
            :form="form"
            :field-id="`${pluginId}-${spec.key}`"
            :clearing="clearSecrets.includes(spec.key)"
            :secret-configured="secretConfigured(spec.key)"
            :secret-placeholder="secretPlaceholder(spec.key)"
            @toggle-clear="toggleClearSecret" @cancel-clear="cancelClearSecret"
          />
        </div>
      </details>
    </template>
  </div>
</template>

<script setup lang="ts">
import { computed, onMounted, ref } from "vue";
import PluginSettingField from "./PluginSettingField.vue";
import { listBuiltInPluginSettings, updatePluginSettings, type PluginSettingSpec, type PluginState } from "../api";
import { pluginSettingsForm, pluginSettingsPayload } from "../lib/plugin-settings";
import { secretPlaceholder as secretInputPlaceholder } from "../lib/secret-input";

const props = withDefaults(defineProps<{
  pluginId: string;
  // 默认露在外面的设置项，其余收进折叠区。
  primary: string[];
  advancedLabel?: string;
}>(), { advancedLabel: "更多参数" });

const state = ref<PluginState | null>(null);
const form = ref<Record<string, any>>({});
const clearSecrets = ref<string[]>([]);
const baseline = ref("");
const loadError = ref("");

function visible(spec: PluginSettingSpec): boolean {
  return !spec.show_when || spec.show_when.values.includes(String(form.value[spec.show_when.key] ?? ""));
}
const specs = computed(() => (state.value?.manifest.settings ?? []).filter(visible));
const primarySpecs = computed(() => specs.value.filter((spec) => props.primary.includes(spec.key)));
const advancedSpecs = computed(() => specs.value.filter((spec) => !props.primary.includes(spec.key)));

function reset(next: PluginState | null): void {
  state.value = next;
  form.value = next ? pluginSettingsForm(next) : {};
  clearSecrets.value = [];
  baseline.value = JSON.stringify(form.value);
}

async function load(): Promise<void> {
  loadError.value = "";
  reset(null);
  try {
    const states = await listBuiltInPluginSettings();
    const found = states.find((item) => item.manifest.id === props.pluginId) ?? null;
    if (!found) loadError.value = "没有找到这项内置能力的设置";
    reset(found);
  } catch (error) {
    loadError.value = error instanceof Error ? error.message : "设置读取失败";
  }
}
onMounted(() => void load());

function secretConfigured(key: string): boolean {
  return state.value?.secrets_configured?.[key] === true;
}
function secretPlaceholder(key: string): string {
  return secretInputPlaceholder({ configured: secretConfigured(key), preview: state.value?.secrets_preview?.[key], clearing: clearSecrets.value.includes(key) });
}
// 清除后又填了新值：新值直接覆盖，不再删除。
function cancelClearSecret(key: string): void {
  const index = clearSecrets.value.indexOf(key);
  if (index >= 0) clearSecrets.value.splice(index, 1);
}

function toggleClearSecret(key: string): void {
  const index = clearSecrets.value.indexOf(key);
  if (index >= 0) clearSecrets.value.splice(index, 1);
  else clearSecrets.value.push(key);
}

const dirty = computed(() => !!state.value && (JSON.stringify(form.value) !== baseline.value || clearSecrets.value.length > 0));

// 机器人配置存好之后由页面调用；没改动就不发请求。
async function applyPending(): Promise<void> {
  if (!state.value || !dirty.value) return;
  const saved = await updatePluginSettings(
    props.pluginId,
    pluginSettingsPayload(state.value.manifest.settings ?? [], form.value),
    [...clearSecrets.value]
  );
  reset(saved);
}

defineExpose({ dirty, applyPending, discard: () => reset(state.value) });
</script>

<style scoped>
.builtin-plugin-advanced > summary {
  cursor: pointer;
  color: var(--muted);
  font-size: 13px;
  padding: 4px 0;
}
.builtin-plugin-advanced[open] > summary {
  margin-bottom: 12px;
}
</style>
