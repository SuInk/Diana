// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

// 提供商卡片上「刷新模型列表」点之前要不要先确认。用户在确认框里勾了「下次不再确认」
// 就记在本机浏览器里；编辑页可以恢复。只是界面偏好，不进后端配置。
const STORAGE_KEY = "diana:model-refresh-confirm";

type PreferenceStorage = Pick<Storage, "getItem" | "setItem" | "removeItem">;

function defaultStorage(): PreferenceStorage | null {
  try {
    return typeof window === "undefined" ? null : window.localStorage;
  } catch {
    return null;
  }
}

export function shouldConfirmModelRefresh(storage: PreferenceStorage | null = defaultStorage()): boolean {
  try {
    return storage?.getItem(STORAGE_KEY) !== "skip";
  } catch {
    return true;
  }
}

export function setModelRefreshConfirm(confirm: boolean, storage: PreferenceStorage | null = defaultStorage()): void {
  try {
    if (confirm) storage?.removeItem(STORAGE_KEY);
    else storage?.setItem(STORAGE_KEY, "skip");
  } catch {
    // 隐私模式等存不进去时，下次照常确认。
  }
}
