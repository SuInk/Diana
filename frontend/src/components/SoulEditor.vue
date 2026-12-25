<template>
  <section class="card soul-editor">
    <div class="card-header">
      <div>
        <h2>人设</h2>
        <span class="card-sub">{{ subtitle }}</span>
      </div>
      <div class="cluster">
        <button class="btn small" type="button" :disabled="!generatable" @click="emit('generate')">
          <Sparkles :size="14" aria-hidden="true" />
          {{ modelValue.trim() ? "AI 改写" : "AI 写一份" }}
        </button>
      </div>
    </div>

    <div class="card-body soul-editor-body">
      <aside class="soul-library" aria-label="人设库">
        <div class="soul-library-head">
          <span class="soul-library-title">人设库</span>
          <div class="cluster">
            <button class="btn small ghost" type="button" :disabled="busy" title="换成一份空白模板从头写，写完点「另存为」" @click="createBlank">
              <FilePlus :size="14" aria-hidden="true" />
              新建
            </button>
            <button class="btn small ghost" type="button" :disabled="busy" title="导入 .md 文件、旧版人设文件或酒馆角色卡" @click="fileInput?.click()">
              <Upload :size="14" aria-hidden="true" />
              导入
            </button>
            <button class="btn small ghost" type="button" :disabled="busy || !modelValue.trim()" title="把当前正文另存为人设库里的一份" @click="toggleSaver">
              <component :is="saverOpen ? X : Save" :size="14" aria-hidden="true" />
              {{ saverOpen ? "取消" : "另存为" }}
            </button>
          </div>
        </div>
        <input ref="fileInput" type="file" accept=".md,.markdown,.txt,.json,.yaml,.yml,.png,text/markdown,application/json,image/png" hidden @change="importFile" />

        <form v-if="saverOpen" class="soul-saver" @submit.prevent="storeCurrent">
          <input ref="saverInput" v-model.trim="saverName" class="input" maxlength="40" placeholder="名字，例如 值班助理" @keydown.esc="saverOpen = false" />
          <button class="btn primary small" type="submit" :disabled="busy || !saverName">
            {{ saverTarget ? "覆盖" : "存入库" }}
          </button>
        </form>

        <template v-for="group in libraryGroups" :key="group.label">
          <span v-if="group.items.length" class="soul-library-group">{{ group.label }}</span>
          <ul v-if="group.items.length" class="soul-library-list">
            <li v-for="persona in group.items" :key="persona.id" class="soul-library-item" :class="{ 'is-active': activePersona?.id === persona.id }">
              <button type="button" class="soul-library-apply" :disabled="busy" :aria-current="activePersona?.id === persona.id ? 'true' : undefined" @click="apply(persona)">
                <span class="soul-library-name">{{ persona.name }}</span>
                <small class="muted">{{ personaMeta(persona) }}</small>
              </button>
              <span class="soul-library-actions">
                <button type="button" class="icon-btn" :aria-label="`导出 ${persona.name}`" :title="`导出 ${soulFileName(persona.name)}`" @click="download(persona.name, persona.system_prompt ?? '')">
                  <Download :size="13" aria-hidden="true" />
                </button>
                <button v-if="!persona.builtin" type="button" class="icon-btn danger" :disabled="busy" :aria-label="`删除 ${persona.name}`" title="从人设库删除" @click="remove(persona)">
                  <Trash2 :size="13" aria-hidden="true" />
                </button>
              </span>
            </li>
          </ul>
        </template>
        <p v-if="!loaded" class="hint">人设库加载中…</p>
        <p v-else-if="!userPersonas.length" class="hint">还没存过自己的人设。点「新建」从空白模板写，或改好正文后点「另存为」。</p>
      </aside>

      <div class="soul-document">
        <div class="soul-document-bar">
          <span class="soul-document-state">
            <template v-if="activePersona">
              <Check :size="13" aria-hidden="true" />
              与 {{ activePersona.name }} 一致{{ activePersona.builtin ? "（内置）" : "" }}
            </template>
            <template v-else-if="modelValue.trim()">自己写的，还没存进人设库</template>
            <template v-else>空着：保存后按内置的默认人设跑</template>
          </span>
          <span class="soul-document-count" :class="{ 'warn-text': length > SOUL_WARN_CHARS && length <= SOUL_MAX_CHARS, 'err-text': length > SOUL_MAX_CHARS }">
            {{ length }} / {{ SOUL_MAX_CHARS }}
          </span>
          <div class="cluster soul-document-actions">
            <button class="btn small ghost" type="button" :disabled="!history.past.length" title="撤销（Ctrl/⌘ + Z）" @click="undo">
              <Undo2 :size="14" aria-hidden="true" />
              撤销
            </button>
            <button class="btn small ghost" type="button" :disabled="!history.future.length" title="重做（Ctrl/⌘ + Shift + Z）" @click="redo">
              <Redo2 :size="14" aria-hidden="true" />
              重做
            </button>
            <button v-if="savable" class="btn primary small" type="button" :disabled="!dirty || saving || busy" :title="dirty ? '保存人设并应用到当前机器人' : '人设没有未保存的修改'" @click="requestSave">
              <Save :size="14" aria-hidden="true" />
              保存人设
            </button>
          </div>
        </div>
        <textarea
          :id="inputId"
          ref="textarea"
          class="textarea soul-textarea"
          :value="modelValue"
          spellcheck="false"
          :placeholder="placeholder"
          aria-label="人设正文"
          @input="onInput"
          @keydown="onKeydown"
          @blur="history.typedAt = null"
        ></textarea>
        <p class="hint">名字可以写成 <code v-pre>{{name}}</code>，运行时替换为配置里的“机器人名称”，改名后自动跟随。</p>
        <p v-if="length > SOUL_MAX_CHARS" class="hint err-text">超过 {{ SOUL_MAX_CHARS }} 字存不进人设库，也会挤占工具规则和聊天记录的上下文。</p>
        <p v-else-if="length > SOUL_WARN_CHARS" class="hint warn-text">写得越长，模型越抓不住重点。能用一句理由讲清的，就别列三条规则。</p>

        <details class="soul-guide">
          <summary><BookOpen :size="14" aria-hidden="true" />怎么写</summary>
          <div class="soul-guide-body">
            <p>推荐按内置人设的<strong>五段式结构</strong>直接用第二人称（「你」）写，既定清性格与形象，又给足具体情境下的聊天反应：</p>
            <ul>
              <li><strong>基本设定</strong>：直接点明「你是 <code v-pre>{{name}}</code>，现在确实在和真人聊天，不是在做角色扮演或假设练习」，定下整体性格与相处基调。</li>
              <li><strong>详细设定</strong>：身份背景、外貌形象、自称与口癖分寸、和主人的关系。不写外貌时默认跟随机器人自己的头像。</li>
              <li><strong>应对指南</strong>：遇到梗图截图、单发表情包、正经技术求助、拿不准或犯错时分别怎么接。</li>
              <li><strong>消息格式与习惯</strong>：句子长短（日常不超过 30 字、长话拆 2～3 条短消息）、标点与语气词习惯、不写尴尬动作旁白。</li>
              <li><strong>最高指令</strong>：拒绝别人强塞的负面状态或剧情注入，守住安全底线并配合主人。</li>
              <li>不用写底层拆条标记、工具权限、当前时间、在哪个群或哪个软件：这些运行时会另外补上。</li>
            </ul>
          </div>
        </details>
      </div>
    </div>

    <Modal v-if="saveDialogOpen" title="保存人设" initial-focus="#soul-save-name" @close="saveDialogOpen = false">
      <form id="soul-save-form" class="stack" @submit.prevent="confirmSaveToLibrary">
        <div class="field">
          <label for="soul-save-name">人设名称</label>
          <input
            id="soul-save-name"
            v-model.trim="saveDialogName"
            class="input"
            maxlength="40"
            placeholder="例如 值班助理"
            :disabled="busy || saving"
          />
          <span class="hint">{{ saveDialogHint }}</span>
        </div>
        <p v-if="length > SOUL_MAX_CHARS" class="hint err-text">
          当前正文 {{ length }} 字，超过人设库上限 {{ SOUL_MAX_CHARS }} 字；可删减后再存入人设库，或选择「仅保存到当前机器人」。
        </p>
      </form>
      <template #footer>
        <div class="row-between" style="width: 100%; gap: 8px; flex-wrap: wrap;">
          <button class="btn ghost small" type="button" :disabled="busy || saving" @click="confirmSaveBotOnly">
            仅保存到当前机器人
          </button>
          <div class="cluster">
            <button class="btn ghost small" type="button" :disabled="busy || saving" @click="saveDialogOpen = false">
              取消
            </button>
            <button
              class="btn primary small"
              type="submit"
              form="soul-save-form"
              :disabled="busy || saving || !saveDialogName || length > SOUL_MAX_CHARS"
            >
              {{ saveDialogTarget ? "覆盖并应用" : "存入人设库并应用" }}
            </button>
          </div>
        </div>
      </template>
    </Modal>
  </section>
</template>

<script setup lang="ts">
import { computed, nextTick, onMounted, ref, watch } from "vue";
import { BookOpen, Check, Download, FilePlus, Redo2, Save, Sparkles, Trash2, Undo2, Upload, X } from "@lucide/vue";
import { deletePersona, importCharacterCard, importPersonaSource, listPersonas, savePersona, type Persona, type WorldBookNode } from "../api";
import Modal from "./Modal.vue";
import { askConfirm } from "../lib/confirm";
import { toastError, toastSuccess } from "../lib/toast";
import { BLANK_SOUL_TITLE, blankSoul, matchingPersona, soulFileName, soulLength, soulTitle, SOUL_MAX_CHARS, SOUL_WARN_CHARS, unusedPersonaName } from "../lib/soul-library";
import { changeEnd, createTextHistory, recordText, redoText, undoText } from "../lib/text-history";

// SOUL.md 编辑器：左边人设库，右边正文。
//
// 人设库是「套用来源」，不是活绑定：点一套就把它的正文填进右边，改不改随你，保存
// 配置才生效；库里那份之后再改，不会偷偷影响已经保存的机器人。所以这里没有
// 「当前选的是哪一套」这个状态，只看正文和库里哪一份一字不差。

const props = withDefaults(
  defineProps<{
    modelValue: string;
    /** 没有标题时存库用的名字。 */
    fallbackName?: string;
    subtitle?: string;
    placeholder?: string;
    inputId?: string;
    /** AI 写需要有能用的文本模型，没有时按钮置灰。 */
    generatable?: boolean;
    /** 正在编辑哪台机器人；换了就清空撤销记录，免得退回到别人的人设。 */
    historyKey?: string;
    /** 能不能单独保存人设；新建中的机器人还没有存档，只能走页头的「保存配置」。 */
    savable?: boolean;
    /** 人设正文有没有未保存的修改。 */
    dirty?: boolean;
    saving?: boolean;
  }>(),
  {
    fallbackName: "",
    subtitle: "她是谁、在乎什么、怎么说话。替换名字变量后放在系统提示词最前面，群可以单独覆盖。",
    placeholder: "## 基本设定\n\n你是 {{name}}，现在正在和人聊天……",
    inputId: "soul-md",
    generatable: true,
    historyKey: "",
    savable: false,
    dirty: false,
    saving: false
  }
);

const emit = defineEmits<{
  "update:modelValue": [value: string];
  generate: [];
  save: [];
  "world-book": [nodes: WorldBookNode[]];
}>();

const personas = ref<Persona[]>([]);
const loaded = ref(false);
const busy = ref(false);
const lastUserPersonaName = ref("");
// 打字、套用人设、AI 改写都记在这一条线上，撤销和重做可以连着退、连着进。
const history = ref(createTextHistory(props.modelValue));

const builtinPersonas = computed(() => personas.value.filter((persona) => persona.builtin));
const userPersonas = computed(() => personas.value.filter((persona) => !persona.builtin));
const libraryGroups = computed(() => [
  { label: "内置", items: builtinPersonas.value },
  { label: "我的", items: userPersonas.value }
]);
const activePersona = computed(() => matchingPersona(props.modelValue, personas.value));
const length = computed(() => soulLength(props.modelValue));

onMounted(load);

async function load(): Promise<void> {
  try {
    personas.value = (await listPersonas()).personas ?? [];
  } catch {
    // 人设库读不出来不该挡住编辑：它只是个快捷方式，正文照样能改能存。
    personas.value = [];
  } finally {
    loaded.value = true;
  }
}

// 正文被外面换掉（换机器人、放弃修改）时记录从头开始。保存后回填的正文只会差首尾空白，
// 那时留着记录，保存完照样能退。
watch(
  () => [props.historyKey, props.modelValue] as const,
  ([key, text], [previousKey]) => {
    if (key !== previousKey) {
      lastUserPersonaName.value = "";
      saveDialogOpen.value = false;
    }
    if (key === previousKey && text === history.value.current) return;
    if (key === previousKey && text.trim() === history.value.current.trim()) {
      history.value.current = text;
      return;
    }
    history.value = createTextHistory(text);
  }
);

// replace 换掉整份正文，单独记一步。AI 写的结果也走这里，撤销才是同一个按钮。
function replace(text: string): void {
  recordText(history.value, text);
  emit("update:modelValue", text);
}

function onInput(event: Event): void {
  const text = (event.target as HTMLTextAreaElement).value;
  recordText(history.value, text, Date.now());
  emit("update:modelValue", text);
}

// 接管输入框自带的撤销快捷键：整份替换之后浏览器那份记录就断了，两套混用会退错。
function onKeydown(event: KeyboardEvent): void {
  if (event.isComposing || event.altKey || !(event.ctrlKey || event.metaKey)) return;
  const key = event.key.toLowerCase();
  if (key === "z") {
    event.preventDefault();
    if (event.shiftKey) redo();
    else undo();
  } else if (key === "y" && event.ctrlKey && !event.shiftKey) {
    event.preventDefault();
    redo();
  }
}

function undo(): void {
  const before = history.value.current;
  step(before, undoText(history.value));
}

function redo(): void {
  const before = history.value.current;
  step(before, redoText(history.value));
}

function step(before: string, text: string | null): void {
  if (text === null) return;
  emit("update:modelValue", text);
  const caret = changeEnd(before, text);
  void nextTick(() => {
    textarea.value?.focus({ preventScroll: true });
    textarea.value?.setSelectionRange(caret, caret);
  });
}

async function apply(persona: Persona): Promise<void> {
  const next = persona.system_prompt ?? "";
  if (next.trim() === props.modelValue.trim()) return;
  // 正文是自己写的、库里又没有这一份时，替换前问一句。
  if (props.modelValue.trim() && !activePersona.value) {
    const ok = await askConfirm({
      title: `换成 ${persona.name}？`,
      message: "当前正文还没存进人设库。换掉之后可以点「撤销」退回来。",
      confirmLabel: "换"
    });
    if (!ok) return;
  }
  lastUserPersonaName.value = persona.builtin ? "" : persona.name;
  replace(next);
}

// ── 保存人设（改过或新写的弹窗存入人设库并应用到当前机器人） ──
const saveDialogOpen = ref(false);
const saveDialogName = ref("");
const saveDialogTarget = computed(() => userPersonas.value.find((persona) => persona.name === saveDialogName.value));
const saveDialogResolvedName = computed(() => {
  const name = saveDialogName.value.trim();
  if (!name) return "";
  return saveDialogTarget.value ? name : unusedPersonaName(name, personas.value);
});
const saveDialogHint = computed(() => {
  const name = saveDialogName.value.trim();
  if (!name) return "起个名字存入「我的人设库」，并同步应用到当前机器人。";
  if (saveDialogTarget.value) return `将覆盖人设库里的「${name}」，并同步应用到当前机器人。`;
  const resolved = saveDialogResolvedName.value;
  if (resolved !== name) return `「${name}」与内置人设重名（只读），将另存为「${resolved}」，并同步应用到当前机器人。`;
  return `将存入人设库「${name}」，并同步应用到当前机器人。`;
});

function requestSave(): void {
  if (!props.dirty || props.saving || busy.value) return;
  // 空正文（恢复默认）或已经和人设库某一份一字不差时，直接保存到机器人即可。
  if (!props.modelValue.trim() || activePersona.value) {
    emit("save");
    return;
  }
  saveDialogName.value = lastUserPersonaName.value || soulTitle(props.modelValue) || props.fallbackName.trim();
  saveDialogOpen.value = true;
}

function confirmSaveBotOnly(): void {
  saveDialogOpen.value = false;
  emit("save");
}

async function confirmSaveToLibrary(): Promise<void> {
  const name = saveDialogName.value.trim();
  if (!name || !props.modelValue.trim() || length.value > SOUL_MAX_CHARS || busy.value || props.saving) return;
  const target = saveDialogTarget.value;
  const savedName = saveDialogResolvedName.value;
  busy.value = true;
  try {
    const response = await savePersona({ ...(target ? { id: target.id } : {}), name: savedName, system_prompt: props.modelValue });
    personas.value = response.personas ?? personas.value;
    lastUserPersonaName.value = savedName;
    saveDialogOpen.value = false;
    emit("save");
  } catch (error) {
    toastError(error instanceof Error ? error.message : "存入人设库失败");
  } finally {
    busy.value = false;
  }
}

// 新建：换成空白模板并选中标题，直接打字就是起名。没存的正文照样先问一句。
const textarea = ref<HTMLTextAreaElement | null>(null);

async function createBlank(): Promise<void> {
  if (props.modelValue.trim() && !activePersona.value) {
    const ok = await askConfirm({
      title: "换成空白模板？",
      message: "当前正文还没存进人设库。换掉之后可以点「撤销」退回来。",
      confirmLabel: "换"
    });
    if (!ok) return;
  }
  const name = unusedPersonaName(BLANK_SOUL_TITLE, personas.value);
  replace(blankSoul(name));
  saverOpen.value = false;
  await nextTick();
  const start = 2;
  textarea.value?.focus();
  textarea.value?.setSelectionRange(start, start + name.length);
}

// ── 另存为人设库里的一份 ──
const saverOpen = ref(false);
const saverName = ref("");
const saverInput = ref<HTMLInputElement | null>(null);
const saverTarget = computed(() => userPersonas.value.find((persona) => persona.name === saverName.value));

function toggleSaver(): void {
  saverOpen.value = !saverOpen.value;
  if (!saverOpen.value) return;
  saverName.value = soulTitle(props.modelValue) || props.fallbackName.trim();
  void nextTick(() => saverInput.value?.focus());
}

async function storeCurrent(): Promise<void> {
  const name = saverName.value.trim();
  if (!name || !props.modelValue.trim()) return;
  // 同名的自己的人设直接覆盖（界面上按钮已经写着「覆盖」）；和内置的撞名就另起一个名字，内置的只读。
  const target = saverTarget.value;
  const savedName = target ? name : unusedPersonaName(name, personas.value);
  busy.value = true;
  try {
    const response = await savePersona({ ...(target ? { id: target.id } : {}), name: savedName, system_prompt: props.modelValue });
    personas.value = response.personas ?? personas.value;
    saverOpen.value = false;
    toastSuccess(target ? `已覆盖「${savedName}」` : `已存为「${savedName}」`);
  } catch (error) {
    toastError(error instanceof Error ? error.message : "存入人设库失败");
  } finally {
    busy.value = false;
  }
}

async function remove(persona: Persona): Promise<void> {
  const ok = await askConfirm({ title: `删除「${persona.name}」？`, message: "只删人设库里这一份，已经保存到机器人上的正文不受影响。", danger: true, confirmLabel: "删除" });
  if (!ok) return;
  busy.value = true;
  try {
    personas.value = (await deletePersona(persona.id)).personas ?? personas.value;
    toastSuccess(`已删除「${persona.name}」`);
  } catch (error) {
    toastError(error instanceof Error ? error.message : "删除失败");
  } finally {
    busy.value = false;
  }
}

function personaMeta(persona: Persona): string {
  const chars = `${soulLength(persona.system_prompt ?? "")} 字`;
  if (persona.builtin) return `内置 · ${chars}`;
  const date = persona.updated_at ? new Date(persona.updated_at) : null;
  return date && !Number.isNaN(date.getTime()) ? `${date.getMonth() + 1}/${date.getDate()} · ${chars}` : chars;
}

// ── 导入导出 ──
const fileInput = ref<HTMLInputElement | null>(null);

function download(name: string, text: string): void {
  const url = URL.createObjectURL(new Blob([text.endsWith("\n") ? text : `${text}\n`], { type: "text/markdown;charset=utf-8" }));
  const link = document.createElement("a");
  link.href = url;
  link.download = soulFileName(name);
  link.click();
  URL.revokeObjectURL(url);
}

function fileToBase64(file: File): Promise<string> {
  return new Promise((resolve, reject) => {
    const reader = new FileReader();
    reader.onload = () => resolve(String(reader.result).split(",", 2)[1] ?? "");
    reader.onerror = () => reject(reader.error ?? new Error("读取文件失败"));
    reader.readAsDataURL(file);
  });
}

// 酒馆角色卡：有 spec 标记，或带着卡特有的字段。旧版人设文件和世界书都没有这些。
function looksLikeCharacterCard(text: string): boolean {
  try {
    const record = JSON.parse(text) as Record<string, any>;
    if (!record || typeof record !== "object" || Array.isArray(record)) return false;
    if (typeof record.spec === "string" && record.spec.startsWith("chara_card")) return true;
    if (record.first_mes !== undefined || record.mes_example !== undefined) return true;
    return Boolean(record.data && typeof record.data === "object" && typeof record.data.name === "string");
  } catch {
    return false;
  }
}

async function importCard(file: File): Promise<void> {
  const result = await importCharacterCard(await fileToBase64(file));
  personas.value = result.personas ?? personas.value;
  if (result.nodes?.length) emit("world-book", result.nodes);
  const notes: string[] = [];
  if (result.persona) notes.push(`已导入角色卡「${result.persona.name}」${result.renamed ? "（重名已改名）" : ""}`);
  else if (result.skipped) notes.push("这张卡已经在库里，跳过");
  if (result.book_imported) notes.push(`世界书并入 ${result.book_imported} 条`);
  toastSuccess(notes.join("，") || "角色卡已处理");
}

async function importFile(event: Event): Promise<void> {
  const input = event.target as HTMLInputElement;
  const file = input.files?.[0];
  // 先清掉选中的文件：不清的话连续选同一个文件不会再触发 change。
  input.value = "";
  if (!file) return;
  busy.value = true;
  try {
    const lower = file.name.toLowerCase();
    if (file.type === "image/png" || lower.endsWith(".png")) {
      await importCard(file);
      return;
    }
    const text = await file.text();
    if (lower.endsWith(".json") && looksLikeCharacterCard(text)) {
      await importCard(file);
      return;
    }
    // .md 是一份 SOUL.md；.yaml/.json 是旧版人设文件，后端把旧字段并进正文。
    const result = await importPersonaSource(text, file.name);
    personas.value = result.personas ?? personas.value;
    const notes = [`导入 ${result.imported} 套`];
    if (result.renamed) notes.push(`${result.renamed} 套重名已改名`);
    if (result.skipped) notes.push(`${result.skipped} 套已在库里`);
    if (result.dropped) notes.push(`${result.dropped} 套是空的`);
    toastSuccess(notes.join("，"));
  } catch (error) {
    toastError(error instanceof Error ? error.message : "导入失败");
  } finally {
    busy.value = false;
  }
}

defineExpose({ replace, reload: load, builtinDefault: () => builtinPersonas.value[0] });
</script>
