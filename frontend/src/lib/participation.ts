export interface ParticipationPreferences {
  trigger_mode?: "semantic" | "rules" | "random" | "mention";
  rule_chance?: number;
	 chat_level?: string;
  desire: number;
  social: number;
  followup: number;
  restraint: number;
  information: number;
  cooldown_seconds?: number;
  merge_disabled?: boolean;
  merge_count_only?: boolean;
  merge_time_only?: boolean;
  merge_window_seconds?: number;
  merge_max_messages?: number;
  quick_followup_disabled?: boolean;
  quick_followup_window_seconds?: number;
  quick_followup_wait_seconds?: number;
  mention_followup_enabled?: boolean;
  mention_followup_minutes?: number;
  mention_followup_messages?: number;
  relevance_threshold?: number;
  substance_threshold?: number;
}

export const triggerModeOptions = [
  { value: "semantic", label: "语义判断" },
  { value: "rules", label: "概率触发" },
  { value: "mention", label: "仅 @ 和提及" },
] satisfies Array<{ value: ParticipationPreferences["trigger_mode"]; label: string }>;

export function displayedTriggerMode(mode: ParticipationPreferences["trigger_mode"]) {
  if (mode === "random" || mode === "rules") return "rules";
  return mode === "mention" ? "mention" : "semantic";
}

export const mergeModes = [
  { value: "either", label: "时间或条数（默认）" },
  { value: "time", label: "仅按时间" },
  { value: "count", label: "仅按条数" },
  { value: "single", label: "逐条判断" },
] satisfies Array<{ value: "single" | "time" | "count" | "either"; label: string }>;

export function participationMergeMode(p: ParticipationPreferences) {
  if (p.merge_disabled) return "single";
  if (p.merge_count_only) return "count";
  return p.merge_time_only ? "time" : "either";
}

export function changeMergeMode(p: ParticipationPreferences, mode: typeof mergeModes[number]["value"]): ParticipationPreferences {
  return { ...p, merge_disabled: mode === "single", merge_count_only: mode === "count", merge_time_only: mode === "time" };
}

export const defaultParticipationCooldownSeconds = 30;
export const defaultRuleTriggerChance = 30;
// 对应 proactive_route_debounce.go 的 defaultProactiveRouteDebounce 和 maxProactiveRouteMergeWindowSeconds。
export const defaultMergeWindowSeconds = 15;
export const defaultMergeMessages = 6;
export const maxMergeWindowSeconds = 120;
export const maxMergeMessages = 20;

export const maxQuickFollowupWindowSeconds = 300;

// 与后端 mentionFollowupWindow 一致：两项都没填时按 30 分钟、3 条。
export const defaultMentionFollowupMinutes = 30;
export const defaultMentionFollowupMessages = 3;
export const maxMentionFollowupMinutes = 1440;
export const maxMentionFollowupMessages = 50;

export function mentionFollowupSettings(p: ParticipationPreferences) {
  const unset = !p.mention_followup_minutes && !p.mention_followup_messages;
  const minutes = unset ? defaultMentionFollowupMinutes : p.mention_followup_minutes ?? 0;
  const messages = unset ? defaultMentionFollowupMessages : p.mention_followup_messages ?? 0;
  const parts = [minutes > 0 ? `${minutes} 分钟内` : "", messages > 0 ? `之后头 ${messages} 条消息里` : ""].filter(Boolean);
  return { enabled: !!p.mention_followup_enabled, minutes, messages, hint: `机器人说话后 ${parts.join("或")}，没点名的消息也会调用模型判断是不是在跟它说话，不主动闲聊。填 0 表示该项不算。` };
}

// 与后端 quickFollowupTimings 一致。等待值过长时仍可在原处调短。
export function quickFollowupSettings(p: ParticipationPreferences) {
  const mode = participationMergeMode(p);
  const available = displayedTriggerMode(p.trigger_mode) === "semantic" && (mode === "time" || mode === "either");
  const enabled = !p.quick_followup_disabled;
  const windowSeconds = p.quick_followup_window_seconds || 45;
  const waitSeconds = p.quick_followup_wait_seconds || 3;
  const mergeSeconds = p.merge_window_seconds || defaultMergeWindowSeconds;
  const limit = p.merge_max_messages || defaultMergeMessages;
  let hint = `机器人回复后 ${windowSeconds} 秒内，同一人继续发言且中间无人插话，最多等 ${waitSeconds} 秒就判断是否接话。`;
  if (mode === "either" && limit === 1) {
    hint = "每条消息都会立即判断，追问也不用等。";
  } else if (!enabled) {
    hint = mode === "time"
      ? `追问和普通消息一起处理，从第一条消息起等 ${mergeSeconds} 秒。`
      : `追问和普通消息一起处理，满 ${mergeSeconds} 秒或 ${limit} 条就判断是否接话。`;
  } else if (waitSeconds >= mergeSeconds) {
    hint = mergeSeconds === 1
      ? "普通消息最多只等 1 秒，追问也一样。"
      : `「最多等待」需短于 ${mergeSeconds} 秒，才能提前判断追问。`;
  }
  return { available, enabled, windowSeconds, waitSeconds, hint };
}
export const defaultParticipationScoreThreshold = 60;

// proactiveCriteriaMaxLength 镜像 model/assistant/router_criteria.go 的
// ProactiveReplyExtraCriteriaMaxRunes：超出后端直接拒绝保存，输入框先卡住。
export const proactiveCriteriaMaxLength = 1000;

// participationLevelThresholds 镜像 model/assistant/participation_single_score.go 里 ratingPasses
// 的门槛表：模型给出的分数 >= 门槛才算这一项达标，off 不参与判断，always 跳过该项门槛。
// 注意档位和门槛是反的：参与度档位越高，分数门槛越低，所以「极低」最严（0.90）、「高」最松（0.18）。
// 以前还有「极高」（≥0.10），它把评分判为不该插嘴的消息也放行一半，已去掉；旧配置按「高」显示和执行。
// 这里的数字是后端判断口径的复述，改动必须和 ratingPasses 同步，否则界面会骗人。
export const participationLevelThresholds: Record<string, number | null> = {
  off: null,
  minimal: 0.9,
  low: 0.7,
  medium: 0.5,
  high: 0.18,
  always: null,
};

export const participationLevelNames: Record<string, string> = { off: "关", minimal: "极低", low: "低", medium: "中", high: "高", always: "总是" };

// participationLevelNote 给出档位对应的分数门槛说明，例如「≥0.50」。
// compact 用于一行摘要，省略最严/最松的补充。
export function participationLevelNote(level: string, compact = false): string {
  if (level === "off") return "不判断";
  if (level === "always") return "不看分数";
  const threshold = participationLevelThresholds[level];
  if (threshold == null) return "";
  const text = `≥${threshold.toFixed(2)}`;
  if (compact) return text;
  if (level === "minimal") return `${text}，最严`;
  if (level === "high") return `${text}，最松`;
  return text;
}

// participationLevelLabel 把档位渲染成带门槛的文案，例如「中（≥0.50）」「极低（≥0.90，最严）」。
// label 用于覆盖默认的档位名称，compact 输出摘要用的「中 ≥0.50」。
export function participationLevelLabel(level: string, options: { label?: string; compact?: boolean } = {}): string {
  const name = options.label ?? participationLevelNames[level] ?? level;
  const note = participationLevelNote(level, options.compact);
  if (!note) return name;
  return options.compact ? `${name} ${note}` : `${name}（${note}）`;
}

export const participationThresholdOptions = [
  { value: "low", label: "低", score: 40, hint: "较宽松，40 分起" },
  { value: "medium", label: "中", score: 60, hint: "默认，60 分起" },
  { value: "high", label: "高", score: 80, hint: "较严格，80 分起" },
  { value: "max", label: "极高", score: 90, hint: "很严格，90 分起" },
];

export function participationThresholdLevel(value = defaultParticipationScoreThreshold): string {
  return participationThresholdOptions.find(option => option.score === value)?.value ?? "custom";
}

export function changeParticipationThresholdLevel(current: ParticipationPreferences, key: "relevance_threshold" | "substance_threshold", level: string): ParticipationPreferences {
  const option = participationThresholdOptions.find(option => option.value === level);
  return option ? changeParticipationThreshold(current, key, option.score) : current;
}

export function changeParticipationLevel(current: ParticipationPreferences, level: string): ParticipationPreferences {
  return { ...current, ...participationPreset(level, current.cooldown_seconds ?? defaultParticipationCooldownSeconds) };
}

export function changeParticipationThreshold(current: ParticipationPreferences, key: "relevance_threshold" | "substance_threshold", value: number): ParticipationPreferences {
  if (!Number.isFinite(value)) return current;
  return { ...current, [key]: Math.max(0, Math.min(100, Math.round(value))) };
}

export const participationLevelOptions = [
  { value: "low", label: "低", hint: "偶尔补充有用信息，尽量不打扰。" },
  { value: "medium", label: "中", hint: "自然参与，适当接话，聊完收住。" },
  { value: "high", label: "高", hint: "更主动接话，参与闲聊和后续讨论。" },
  { value: "max", label: "极高", hint: "积极参与分享和玩梗，也更愿意继续聊。" },
];

export const participationPresets = [
  { value: "off", label: "关闭", score: 0 },
  { value: "low", label: "低", score: 25 },
  { value: "medium", label: "中", score: 50 },
  { value: "high", label: "高", score: 75 },
  { value: "max", label: "极高", score: 100 },
];

export function participationPreset(level: string, cooldownSeconds = defaultParticipationCooldownSeconds): ParticipationPreferences {
  const score = participationPresets.find(p => p.value === level)?.score ?? 25;
  return { rule_chance: defaultRuleTriggerChance, desire: score, social: score, followup: score, restraint: 100 - score, information: 100 - score, cooldown_seconds: cooldownSeconds };
}

export function participationPresetName(value: ParticipationPreferences): string {
  if (value.desire <= 0) return "off";
  if (value.desire <= 37) return "low";
  if (value.desire <= 62) return "medium";
  if (value.desire <= 87) return "high";
  return "max";
}

export function participationFromConfig(config: { participation?: ParticipationPreferences; chat_in_cooldown_seconds?: number; chat_in_level?: string; chat_in_enabled?: boolean; natural_interjection_enabled?: boolean; response_mode?: string }): ParticipationPreferences {
  if (config.participation) return { ...config.participation, cooldown_seconds: config.participation.cooldown_seconds ?? defaultParticipationCooldownSeconds };
  const cooldown = config.chat_in_cooldown_seconds && config.chat_in_cooldown_seconds > 0 ? config.chat_in_cooldown_seconds : defaultParticipationCooldownSeconds;
  if (config.chat_in_enabled === false || config.chat_in_level === "off") return participationPreset("off", cooldown);
  const legacy = ({ quiet: "off", assistant: "low", standard: "low", active: "high", super_active: "max" } as Record<string,string>)[config.response_mode ?? ""];
  return participationPreset(config.natural_interjection_enabled ? "max" : config.chat_in_level || legacy || "low", cooldown);
}
