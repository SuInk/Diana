import test from "node:test";
import assert from "node:assert/strict";
import { changeMergeMode, mergeModes, participationMergeMode, quickFollowupSettings, displayedTriggerMode, triggerModeOptions, defaultMergeMessages, defaultMergeWindowSeconds, maxMergeWindowSeconds, maxMergeMessages, participationFromConfig, participationPreset, participationPresetName, participationLevelOptions, changeParticipationLevel, changeParticipationThresholdLevel, participationThresholdLevel, participationThresholdOptions, participationLevelLabel } from "./participation.ts";

test("连续追问默认开启，旧设置和自定义值均可恢复", () => {
  const prefs = participationPreset("medium");
  const defaults = quickFollowupSettings(prefs);
  assert.equal(defaults.enabled, true);
  assert.match(defaults.hint, /45 秒内.*无人插话.*3 秒.*判断是否接话/);
  assert.deepEqual(quickFollowupSettings({ ...prefs, quick_followup_window_seconds: 0, quick_followup_wait_seconds: 0 }), defaults);
  const custom = { ...prefs, quick_followup_disabled: true, quick_followup_window_seconds: 90, quick_followup_wait_seconds: 2 };
  const saved = changeParticipationLevel(participationFromConfig({ participation: custom }), "high");
  assert.equal(quickFollowupSettings(saved).enabled, false);
  assert.match(quickFollowupSettings(saved).hint, /追问和普通消息一起处理.*15 秒或 6 条/);
  assert.match(quickFollowupSettings({ ...saved, quick_followup_disabled: false }).hint, /90 秒内.*2 秒/);
});

test("关闭追问加速后，说明跟随普通消息的合并方式和实际等待时间", () => {
  const p = { ...participationPreset("low"), quick_followup_disabled: true, merge_window_seconds: 20, merge_max_messages: 8 };
  assert.match(quickFollowupSettings(p).hint, /20 秒或 8 条/);
  const timed = quickFollowupSettings(changeMergeMode(p, "time"));
  assert.match(timed.hint, /从第一条消息起等 20 秒/);
  assert.doesNotMatch(timed.hint, /8 条/);
  assert.match(quickFollowupSettings({ ...p, merge_max_messages: 1 }).hint, /立即判断/);
});

test("仅带时间阈值的语义判断允许设置追问，等待过长时可直接调短", () => {
  const prefs = { ...participationPreset("medium"), merge_window_seconds: 3, merge_max_messages: 1 };
  assert.match(quickFollowupSettings(prefs).hint, /立即判断/);
  const timed = changeMergeMode(prefs, "time");
  assert.equal(quickFollowupSettings(timed).available, true);
  assert.match(quickFollowupSettings(timed).hint, /最多等待.*3 秒/);
  assert.match(quickFollowupSettings({ ...timed, merge_window_seconds: 1 }).hint, /最多只等 1 秒/);
  assert.match(quickFollowupSettings({ ...timed, quick_followup_wait_seconds: 1 }).hint, /最多等 1 秒/);
  for (const override of [
    { merge_disabled: true }, { merge_count_only: true },
    { trigger_mode: "mention" }, { trigger_mode: "rules" }, { trigger_mode: "random" },
  ]) assert.equal(quickFollowupSettings({ ...timed, ...override }).available, false);
});

test("reply desire offers only four named levels", () => {
  assert.deepEqual(participationLevelOptions.map(option => option.label), ["低", "中", "高", "极高"]);
  const legacy = { desire: 83, social: 67, followup: 22, restraint: 12, information: 35, cooldown_seconds: 45 };
  assert.deepEqual(participationFromConfig({ participation: legacy }), legacy);
});

test("legacy preferences map to named levels using desire only", () => {
  for (const name of ["off", "low", "medium", "high", "max"]) {
    assert.equal(participationPresetName(participationPreset(name)), name);
  }
  const custom = { ...participationPreset("max"), information: 17 };
  assert.equal(participationPresetName(custom), "max");
  assert.equal(participationPreset("max").information, 0);
});

test("cooldown defaults to 30 seconds independently of desire", () => {
  for (const level of ["off", "low", "medium", "high", "max"]) {
    assert.equal(participationPreset(level).cooldown_seconds,30);
    assert.equal(participationFromConfig({chat_in_level:level}).cooldown_seconds,30);
  }
  assert.equal(participationFromConfig({chat_in_level:"max",chat_in_cooldown_seconds:45}).cooldown_seconds,45);
  assert.equal(participationFromConfig({participation:{...participationPreset("max"),cooldown_seconds:undefined}}).cooldown_seconds,30);
  assert.equal(participationFromConfig({participation:{...participationPreset("max"),cooldown_seconds:0}}).cooldown_seconds,0);
});

test("switching desire retains cooldown and changing cooldown retains the preset name", () => {
  for (const seconds of [0, 30, 45, 600]) {
    for (const level of ["off", "low", "medium", "high", "max"]) {
      const next = participationPreset(level, seconds);
      assert.equal(next.cooldown_seconds,seconds);
      assert.equal(participationPresetName(next),level);
    }
  }
});

test("score thresholds have four levels and remain independent of desire and cooldown", () => {
  assert.deepEqual(participationThresholdOptions.map(option => [option.label, option.score]), [["低", 40], ["中", 60], ["高", 80], ["极高", 90]]);
  const initial = { ...participationPreset("low", 120), relevance_threshold: 80, substance_threshold: 90 };
  for (const level of ["low", "medium", "high", "max"]) {
    const desire = changeParticipationLevel(initial, level);
    assert.equal(desire.relevance_threshold, 80);
    assert.equal(desire.substance_threshold, 90);
    assert.equal(desire.cooldown_seconds, 120);
    const threshold = changeParticipationThresholdLevel(initial, "substance_threshold", level);
    assert.equal(participationThresholdLevel(threshold.substance_threshold), level);
    assert.equal(threshold.relevance_threshold, 80);
    assert.equal(threshold.desire, 25);
    assert.equal(threshold.cooldown_seconds, 120);
    assert.deepEqual(participationFromConfig({ participation: JSON.parse(JSON.stringify(threshold)) }), threshold);
  }
  assert.equal(participationThresholdLevel(), "medium");
  assert.equal(participationThresholdLevel(65), "custom");
  const legacy = { ...initial, substance_threshold: 65 };
  assert.equal(changeParticipationLevel(legacy, "high").substance_threshold, 65);
});

test("每个参与度档位都标出后端的评分门槛", () => {
  assert.deepEqual(["off", "minimal", "low", "medium", "high", "always"].map(level => participationLevelLabel(level)), [
    "关（不判断）",
    "极低（≥0.90，最严）",
    "低（≥0.70）",
    "中（≥0.50）",
    "高（≥0.18，最松）",
    "总是（不看分数）",
  ]);
  // 摘要里省掉最严/最松，只留门槛本身。
  assert.deepEqual(["off", "minimal", "medium", "high", "always"].map(level => participationLevelLabel(level, { compact: true })), ["关 不判断", "极低 ≥0.90", "中 ≥0.50", "高 ≥0.18", "总是 不看分数"]);
  // 选择器里用各自的文案，门槛照样跟着走。
  assert.equal(participationLevelLabel("medium", { label: "适中" }), "适中（≥0.50）");
  assert.equal(participationLevelLabel("always", { label: "完全不限制" }), "完全不限制（不看分数）");
});

// 门槛数字和后端 ratingPasses 的逐项对照在 model/assistant/frontend_parity_test.go：
// 那条断言要同时读 participation.ts 和 participation_single_score.go，而这套前端测试
// 还会在 Docker 的 frontend-next 构建阶段里跑（npm 的 prebuild），那一层只有
// frontend-next/ 一个目录，读不到 model/assistant 下的 .go。

test("rule trigger mode and explicit zero probability survive form round trips", () => {
  for (const chance of [0, 15, 100]) {
    const p = { ...participationPreset("low"), trigger_mode: "rules", rule_chance: chance };
    assert.deepEqual(participationFromConfig({ participation: p }), p);
  }
  assert.notEqual(participationFromConfig({}).trigger_mode, "rules");
});

test("new rule trigger probability defaults to 0.3 without overwriting zero", () => {
  assert.equal(participationFromConfig({}).rule_chance, 30);
  const p = { ...participationPreset("low"), trigger_mode: "rules", rule_chance: 0 };
  assert.equal(participationFromConfig({ participation: p }).rule_chance, 0);
});

test("时间阈值默认 15 秒，切换档位和读取配置都保留自定义值", () => {
  assert.equal(defaultMergeWindowSeconds, 15);
  assert.equal(maxMergeWindowSeconds, 120);
  for (const seconds of [0, 1, 5, 6, 15, 120]) {
    const p = { ...participationPreset("low"), merge_window_seconds: seconds };
    assert.equal(participationFromConfig({ participation: p }).merge_window_seconds, seconds);
    assert.equal(changeParticipationLevel(p, "high").merge_window_seconds, seconds);
  }
});

test("three trigger options keep both probability strategies compatible", () => {
  assert.deepEqual(triggerModeOptions.map(option => option.value), ["semantic", "rules", "mention"]);
  assert.equal(displayedTriggerMode(undefined), "semantic");
  assert.equal(displayedTriggerMode("mention"), "mention");
  for (const trigger_mode of ["rules", "random"]) {
    const p = { ...participationPreset("low"), trigger_mode, rule_chance: 0 };
    assert.equal(displayedTriggerMode(trigger_mode), "rules");
    assert.deepEqual(participationFromConfig({ participation: p }), p);
  }
});

test("条数阈值默认 6 条，读取配置和切换档位保留旧值", () => {
  assert.equal(defaultMergeMessages, 6);
  assert.equal(maxMergeMessages, 20);
  for (const count of [0, 1, 6, 10, 20]) {
    const p = { ...participationPreset("low"), merge_max_messages: count };
    assert.equal(participationFromConfig({ participation: p }).merge_max_messages, count);
    assert.equal(changeParticipationLevel(p, "high").merge_max_messages, count);
  }
});

test("关闭合并或仅按条数时保留时间和条数设置", () => {
  for (const merge_disabled of [false, true]) {
    const p = { ...participationPreset("low"), merge_disabled, merge_count_only: true, merge_window_seconds: 12, merge_max_messages: 6 };
    const changed = changeParticipationLevel(participationFromConfig({ participation: p }), "high");
    for (const key of ["merge_disabled", "merge_count_only", "merge_window_seconds", "merge_max_messages"]) {
      assert.equal(changed[key], p[key]);
    }
  }
});

test("合并判断默认项排第一，逐条判断排最后", () => {
  assert.equal(mergeModes[0].value, participationMergeMode(participationFromConfig({})));
  assert.deepEqual(mergeModes.map(mode => mode.label), ["时间或条数（默认）", "仅按时间", "仅按条数", "逐条判断"]);
});

test("四种合并方式可直接互切，保留合并阈值和追问设置", () => {
  let p = { ...participationPreset("low"), merge_window_seconds: 9, merge_max_messages: 6, quick_followup_disabled: true, quick_followup_wait_seconds: 5 };
  assert.equal(participationMergeMode(p), "either");
  for (const mode of ["count", "time", "single", "either", "time", "count", "either"]) {
    p = changeMergeMode(p, mode);
    assert.equal(participationMergeMode(p), mode);
    assert.equal(p.merge_window_seconds, 9);
    assert.equal(p.merge_max_messages, 6);
    assert.equal(p.quick_followup_disabled, true);
    assert.equal(p.quick_followup_wait_seconds, 5);
    assert.equal(p.merge_time_only, mode === "time");
  }
});
