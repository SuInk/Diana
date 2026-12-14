<script setup lang="ts">
import { ref, computed, watch, onMounted, onBeforeUnmount } from "vue";
import { readResolverCookieFile, saveResolverCookieFile, checkResolverCookieFile, testResolverCookieLogin } from "../api";
import ResolverPlatformChip from "./ResolverPlatformChip.vue";
import ResolverLoginStatus from "./ResolverLoginStatus.vue";
import { Eye, EyeOff } from "@lucide/vue";
import Modal from "./Modal.vue";
import { unconfiguredResolverLogin } from "../lib/resolver-credentials";
import { cookieSites } from "../lib/cookie-sites";
const props = defineProps<{ path: string; disabled?: boolean; enabled: boolean }>();
const emit = defineEmits<{ saved: [path: string]; toggle: [event: Event] }>();
const editing = ref(false);
const revealed = ref(false);
watch(editing, () => { revealed.value = false; });
const busy = ref(false);
const content = ref("");
const message = ref("");
const account = ref("");
const original = ref("");
const loaded = ref(false);
const dirty = computed(() => content.value !== original.value);
const sites = computed(() => cookieSites(content.value));
const loginState = ref<"valid" | "invalid" | "unknown" | "error" | "checking" | "">("");
const youtubeStatus = computed(() => {
 if (loginState.value === "checking") return { label: "检测中…", color: "warn" };
 if (loginState.value === "valid") return { label: "已登录", color: "ok", account: account.value };
 if (loginState.value === "invalid") return { label: "登录失效", color: "err" };
 if (loginState.value === "error") return { label: "检测失败", color: "warn" };
 if (loginState.value === "unknown") return { label: "无法确认", color: "warn" };
 if (!hasYouTube.value) {
  if (!dirty.value && props.path && !props.path.endsWith("/resolver-cookies.txt")) return { label: "文件待检查", color: "" };
  return unconfiguredResolverLogin;
 }
 return { label: "待检测", color: "" };
});
watch(content, () => { loginState.value = ""; account.value = ""; message.value = ""; }, { flush: "sync" });
const hasYouTube = computed(() => sites.value.some((site) => site.youtube));
let disposed = false;
onBeforeUnmount(() => { disposed = true; content.value = ""; });
onMounted(async () => { await load(); if (!disposed) await testLogin(); });
async function load() {
 busy.value = true; message.value = "";
 try {
  const result = await readResolverCookieFile();
  if (disposed) return;
  content.value = result.content; original.value = result.content; loaded.value = true;
 } catch (error) { if (!disposed) message.value = error instanceof Error ? error.message : "读取失败"; }
 finally { if (!disposed) busy.value = false; }
}
async function edit() {
 if (!loaded.value && !busy.value) await load();
 editing.value = true;
 if (!loginState.value) void testLogin();
}
async function saveDraft(): Promise<boolean> {
 if (!dirty.value) return false;
 busy.value = true; message.value = "";
 try {
  const result = await saveResolverCookieFile(content.value);
  if (disposed) throw new Error("编辑器已关闭");
  emit("saved", result.path);
  original.value = content.value;
  message.value = "Cookie 已保存。";
  return true;
 } catch (error) { if (!disposed) message.value = error instanceof Error ? error.message : "保存失败"; throw error; }
 finally { if (!disposed) busy.value = false; }
}
async function check(format: boolean) {
 busy.value = true; message.value = "";
 try {
  const result = await checkResolverCookieFile(content.value, format);
  if (disposed) return;
  if (format && result.content !== undefined) content.value = result.content;
  message.value = `${format ? "已格式化草稿，尚未保存" : "格式检查通过"}：共 ${result.count} 条，已过期 ${result.expired_count} 条。这不代表账号登录有效。`;
 } catch (error) { if (!disposed) message.value = error instanceof Error ? error.message : "检查失败"; }
 finally { if (!disposed) busy.value = false; }
}
async function testLogin() {
 if (disposed || busy.value || !loaded.value || !hasYouTube.value || props.disabled) return;
 busy.value = true; account.value = ""; loginState.value = "checking"; message.value = "";
 try {
  const result = await testResolverCookieLogin(content.value);
  if (disposed) return;
  loginState.value = result.state;
  account.value = result.state === "valid" ? result.account?.trim() ?? "" : "";
  message.value = result.state === "valid" ? "" : result.message;
 } catch (error) { if (!disposed) { loginState.value = "error"; message.value = error instanceof Error ? error.message : "检测失败，无法确认登录状态"; } }
 finally { if (!disposed) busy.value = false; }
}
defineExpose({ saveDraft, testLogin, hasUnsavedChanges: () => dirty.value, isBusy: () => busy.value });
</script>

<template>
 <section class="cookie-manager" aria-label="YouTube Cookie">
  <ResolverPlatformChip name="YouTube" :enabled="enabled" :disabled="disabled" :status="{ ...youtubeStatus, unsaved: dirty }"
    :can-test="!busy && hasYouTube" @toggle="emit('toggle', $event)" @test="testLogin" @edit="edit" />
  <Modal v-if="editing" title="YouTube · Cookie 文件" initial-focus=".modal-header > button" @close="editing = false">
  <template #heading><ResolverLoginStatus name="YouTube" :status="youtubeStatus" /></template>
  <p v-if="message" class="hint" role="status">{{ message }}</p>
  <div class="cookie-editor">
   <div class="cookie-heading">
    <label for="resolver-cookie-content">Cookie 内容</label>
    <button type="button" class="btn icon-only" :aria-label="revealed ? '隐藏 Cookie 原文' : '查看 Cookie 原文'" :aria-pressed="revealed" @click="revealed = !revealed">
     <EyeOff v-if="revealed" :size="16" aria-hidden="true" /><Eye v-else :size="16" aria-hidden="true" />
    </button>
   </div>
   <p class="hint">粘贴 Netscape 格式 Cookie。完成后回到设置，点击底部「保存」统一生效。此文件由 yt-dlp 共用，可包含多个网站。</p>
   <textarea id="resolver-cookie-content" v-model="content" class="input plugin-setting-textarea" :class="{ 'input-secret-masked': !revealed }" rows="6" spellcheck="false" autocomplete="off" autocapitalize="off" :disabled="!loaded || busy || disabled" placeholder="# Netscape HTTP Cookie File"></textarea>
   <div class="actions">
    <button class="btn small" type="button" :disabled="busy || disabled || !content.trim()" @click="check(false)">检查格式</button>
    <button class="btn small" type="button" :disabled="busy || disabled || !content.trim()" @click="check(true)">格式化</button>
   </div>
   <div v-if="sites.length" aria-label="文件中的网站">
    <p v-for="site in sites" :key="site.domain" class="hint"><strong>{{ site.domain }}</strong> · {{ site.count }} 条<span v-if="site.expired"> · {{ site.expired }} 条已过期</span></p>
   </div>
   <p class="hint">检测会向 YouTube 发送相应 Cookie，使用已保存的代理。格式正确不代表登录有效。</p>
   <p v-if="props.path && !props.path.endsWith('/resolver-cookies.txt')" class="hint">当前使用外部文件；保存编辑内容后将改用托管文件。此编辑器不读取外部文件。</p>
  </div>
  <template #footer>
   <button class="btn" type="button" :disabled="busy || !hasYouTube" @click="testLogin">检测登录</button>
   <button class="btn primary" type="button" :disabled="busy" @click="editing = false">完成</button>
  </template>
  </Modal>

 </section>
</template>
<style scoped>
.cookie-manager { min-width:0; max-width:100%; }
.cookie-editor { display:grid; gap:12px; }
.cookie-heading { display:flex; align-items:center; justify-content:space-between; }
.cookie-editor p { margin:0; }
</style>
