// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

import { reactive, readonly } from "vue";
import { scopeStatsSnapshot } from "../api";
import { notifyConfigurationChanged, type ConfigurationKind } from "./configuration-sync";
import type { BotStatus, StatsSnapshot } from "../api";
import { mergeLiveFeedEvent, type LiveEventRef, type LiveEventSource } from "./live-events";

export type BotEvent = NonNullable<BotStatus["recent_events"]>[number];

interface StreamState {
  connected: boolean;
  status: BotStatus | null;
  stats: StatsSnapshot | null;
  events: BotEvent[];
}

const MAX_LIVE_EVENTS = 60;

const state = reactive<StreamState>({
  connected: false,
  status: null,
  stats: null,
  events: []
});

// 事件页要逐条处理推送：只看「最新一条」的话，同一时刻到的几条会互相挤掉。
const liveEventListeners = new Set<(ref: LiveEventRef, source: LiveEventSource) => void>();

function notifyLiveEvent(ref: LiveEventRef, source: LiveEventSource): void {
  for (const listener of liveEventListeners) listener(ref, source);
}

/**
 * 订阅事件的结果（bot_event）和调用链进度（event_progress），返回取消函数。
 * 两种推送都只拿来定位事件，内容由页面按消息号重新拉。
 */
export function onLiveEvent(listener: (ref: LiveEventRef, source: LiveEventSource) => void): () => void {
  liveEventListeners.add(listener);
  return () => liveEventListeners.delete(listener);
}

let source: EventSource | null = null;
let started = false;

function handleStatus(raw: string): void {
  try {
    state.status = JSON.parse(raw) as BotStatus;
  } catch {
    /* 忽略坏帧，等待下一次快照 */
  }
}

function handleStats(raw: string): void {
  try {
    state.stats = JSON.parse(raw) as StatsSnapshot;
  } catch {
    /* 忽略坏帧 */
  }
}

function handleBotEvent(raw: string): void {
  try {
    const event = JSON.parse(raw) as BotEvent;
    state.events = mergeLiveFeedEvent(state.events, event, MAX_LIVE_EVENTS);
    notifyLiveEvent(event, "result");
  } catch {
    /* 忽略坏帧 */
  }
}

function handleEventProgress(raw: string): void {
  try {
    notifyLiveEvent(JSON.parse(raw) as LiveEventRef, "progress");
  } catch {
    /* 忽略坏帧 */
  }
}

// 配置不是只有这个页面能改：主人在聊天里让机器人换模型走的是同一份机器人配置。
// 后端改完播一条 config_changed，这里把它转成和本页写请求一样的刷新信号，页面
// 不用手动刷新也能对上。通知只说哪一块变了，配置内容各自重新拉。
function handleConfigChanged(raw: string): void {
  try {
    const kind = (JSON.parse(raw) as { kind?: string }).kind;
    if (kind === "bot" || kind === "llm") {
      notifyConfigurationChanged(kind as ConfigurationKind);
    }
  } catch {
    /* 忽略坏帧 */
  }
}

function connect(): void {
  if (source) {
    source.close();
  }
  source = new EventSource("/api/events");
  source.addEventListener("open", () => {
    state.connected = true;
  });
  source.addEventListener("error", () => {
    // EventSource 自带重连；标记断开让 UI 显示重连状态。
    state.connected = false;
  });
  source.addEventListener("status", (event) => handleStatus((event as MessageEvent<string>).data));
  source.addEventListener("stats", (event) => handleStats((event as MessageEvent<string>).data));
  source.addEventListener("bot_event", (event) => handleBotEvent((event as MessageEvent<string>).data));
  source.addEventListener("event_progress", (event) => handleEventProgress((event as MessageEvent<string>).data));
  source.addEventListener("config_changed", (event) => handleConfigChanged((event as MessageEvent<string>).data));
}

/** 启动全局 SSE 连接；重复调用是幂等的。 */
export function startEventStream(): void {
  if (started) {
    return;
  }
  started = true;
  if (import.meta.env.VITE_DEMO_MODE === "true") {
    void import("../demo/demo").then(({ demoEvents, demoStats, demoStatus }) => {
      state.connected = true;
      state.status = demoStatus;
      state.stats = demoStats;
      state.events = demoEvents;
    });
    return;
  }
  connect();
  document.addEventListener("visibilitychange", () => {
    // 后台标签页恢复后，若连接已断开则立即重建，避免等待浏览器重连间隔。
    if (document.visibilityState === "visible" && source && source.readyState === EventSource.CLOSED) {
      connect();
    }
  });
}

/** 只读的实时流状态，供各视图共享。 */
export const stream = readonly(state);

/** 手动把外部拉取的快照合并进流状态（如按钮触发的刷新）。 */
export function pushStatusSnapshot(status: BotStatus): void {
  state.status = status;
}

export function pushStatsSnapshot(stats: StatsSnapshot): void {
  state.stats = stats;
}

/**
 * scopedStats 返回收敛到某台机器人的统计快照，profileID 留空表示全部机器人。
 *
 * SSE 是一条广播通道，推给每个页签的是同一份带 by_profile 的数据；筛选放在读取
 * 这一侧，切换机器人时不用重连，也不会有页签互相覆盖。
 */
export function scopedStats(profileID: string): StatsSnapshot | null {
  return scopeStatsSnapshot(state.stats, profileID);
}
