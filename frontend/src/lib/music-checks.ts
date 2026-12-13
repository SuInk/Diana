import { computed, ref, shallowReactive, watch } from "vue";
import type { MusicConnectionStatus, MusicProxyStatus, testMusicConnections } from "../api";
import type { ResolverLoginStatus } from "./resolver-credentials";

export const musicPlatforms = [
  { key: "netease", label: "网易云音乐" },
  { key: "qq", label: "QQ 音乐" },
] as const;

interface MusicCheck {
  pending?: boolean;
  result?: MusicConnectionStatus;
  error?: string;
}

export function musicStatus(check?: MusicCheck): ResolverLoginStatus {
  if (check?.pending) return { label: "检测中", color: "warn" };
  if (check?.error) return { label: "检测失败", color: "err" };
  const result = check?.result;
  if (!result) return { label: "待检测", color: "none" };
  const account = result.login?.state === "valid" ? result.login.account?.trim() : undefined;
  if (result.tier === "invalid") return { label: "Cookie 失效", color: "err" };
  if (!result.search_ok) return { account, label: "搜索失败", color: "err" };
  if (result.playable && !result.downloadable) return { account, label: "下载失败", color: "err" };
  if (result.tier === "expired") return { account, label: "会员已过期", color: "warn" };
  if (!result.playable) return { account, label: "无法播放", color: "warn" };
  switch (result.tier) {
    case "member": return { account, label: "会员有效", color: "ok" };
    case "not_member": return { account, label: "非会员", color: "ok" };
    case "unknown": return { account, label: "登录待确认", color: "warn" };
    case "guest": return { label: "游客", color: "none" };
    default: return { account, label: "可播放", color: "ok" };
  }
}

export function createMusicChecks(
  form: () => Record<string, unknown>,
  clears: () => string[],
  request: typeof testMusicConnections,
) {
  const checks = shallowReactive<Record<string, MusicCheck>>({});
  const proxy = ref<MusicProxyStatus | null>(null);
  const testing = computed(() => Object.values(checks).some(check => check.pending));
  for (const { key } of musicPlatforms) {
    const cookie = key + "_cookie";
    watch([
      () => form()[cookie], () => clears().includes(cookie), () => form()[key + "_api_base"],
      () => form().bitrate, () => form().timeout_seconds,
    ], () => { delete checks[key]; }, { flush: "sync" });
  }

  function reset() {
    for (const { key } of musicPlatforms) delete checks[key];
    proxy.value = null;
  }

  async function test(sources: string[]) {
    if (!sources.length) return;
    // 测试接口会把传入的键覆盖到已保存设置上。显式传入曲库和空 API，避免误测旧设置。
    const { bitrate, timeout_seconds } = form();
    const settings: Record<string, unknown> = { enabled_sources: sources, bitrate, timeout_seconds };
    const pending = { pending: true };
    for (const source of sources) {
      checks[source] = pending;
      for (const suffix of ["_cookie", "_api_base"]) {
        const key = source + suffix;
        settings[key] = form()[key] ?? "";
      }
    }
    try {
      const response = await request(settings, clears().filter(key => sources.some(source => key === source + "_cookie")));
      for (const source of sources) {
        // 草稿改动、关闭弹窗或重新检测后，旧请求不能覆盖新账号和结果。
        if (checks[source] !== pending) continue;
        proxy.value = response.proxy ?? null;
        const result = response.sources.find(item => item.source === source);
        checks[source] = result ? { result } : { error: "未收到曲库检测结果" };
      }
    } catch (error) {
      for (const source of sources) {
        if (checks[source] === pending) checks[source] = { error: error instanceof Error ? error.message : "检测失败，请重试" };
      }
    }
  }
  return { checks, testing, proxy, test, reset };
}
