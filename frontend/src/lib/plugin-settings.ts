import type { PluginSettingSpec, PluginState } from "../api";

export function pluginForBot(state: PluginState, profile: string): PluginState {
  if (!profile) return state;
  return { ...state, enabled: state.profile_enabled?.[profile] ?? state.enabled };
}

// 按插件状态生成编辑草稿：存过的值优先，没存过的用清单默认值。
export function pluginSettingsForm(plugin: PluginState): Record<string, any> {
  const form: Record<string, any> = {};
  for (const spec of plugin.manifest.settings ?? []) {
    const value = plugin.settings?.[spec.key] ?? spec.default;
    // 数组值拷贝一份，避免勾选直接改到列表里的原对象。
    form[spec.key] = Array.isArray(value) ? [...value] : value;
  }
  return form;
}

// 只提交与默认值不同的键：等于默认值的键不落库，插件默认值升级后能自动跟随。
export function pluginSettingsPayload(specs: PluginSettingSpec[], form: Record<string, any>): Record<string, unknown> {
  const payload: Record<string, unknown> = {};
  for (const spec of specs) {
    const value = form[spec.key];
    if (spec.type === "number") {
      // 数字输入被清空时视为使用默认值。
      if (value === "" || value === null || Number.isNaN(Number(value))) {
        continue;
      }
      if (Number(value) !== Number(spec.default)) {
        payload[spec.key] = Number(value);
      }
      continue;
    }
    if (spec.type === "multi_select") {
      // 数组按内容比较，与默认勾选一致时不落库。
      const current = Array.isArray(value) ? [...value].sort() : [];
      const defaults = Array.isArray(spec.default) ? [...(spec.default as string[])].sort() : [];
      if (JSON.stringify(current) !== JSON.stringify(defaults)) {
        payload[spec.key] = value;
      }
      continue;
    }
    if (value !== spec.default) {
      payload[spec.key] = value;
    }
  }
  return payload;
}
