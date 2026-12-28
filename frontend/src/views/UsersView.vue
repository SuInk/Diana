<!-- Copyright (c) 2025-now SuInk.
     Licensed under the Limited Redistribution License in the repository root. -->

<template>
  <div>
    <header class="view-header">
      <div class="view-title">
        <p>机器人记住的人员画像与长期记忆</p>
      </div>
      <div class="view-actions">
        <button class="btn" type="button" :disabled="loading" @click="reload">
          <RefreshCw :size="15" aria-hidden="true" />
          刷新
        </button>
      </div>
    </header>

    <section class="card">
      <div class="card-body" style="padding-top: 8px">
        <div class="cluster" style="padding: 8px 0 12px">
          <div class="input-group" style="flex: 1; max-width: 360px">
            <input v-model="query" class="input" placeholder="按账号 / 昵称搜索…" @keydown.enter="search" />
          </div>
          <button class="btn ghost small" type="button" :disabled="loading" @click="search">搜索</button>
          <SkeletonBlock v-if="loading && !users.length" width="64px" height="18px" />
          <span v-else class="muted" style="font-size: 12.5px">共 <BigNumber :value="total" /> 人</span>

          <div class="cluster user-sort">
            <div class="segmented" role="radiogroup" aria-label="人员列表排序">
              <button
                v-for="option in SORT_OPTIONS"
                :key="option.value"
                type="button"
                role="radio"
                :aria-checked="sortBy === option.value"
                :class="{ active: sortBy === option.value }"
                :disabled="loading"
                @click="selectSort(option.value)"
              >
                {{ option.label }}
              </button>
            </div>
            <button
              class="btn ghost small"
              type="button"
              :disabled="loading"
              :aria-label="order === 'desc' ? '当前从大到小，点击改为从小到大' : '当前从小到大，点击改为从大到小'"
              @click="toggleOrder"
            >
              <component :is="order === 'desc' ? ChevronDown : ChevronUp" :size="14" aria-hidden="true" />
              {{ order === "desc" ? "降序" : "升序" }}
            </button>
          </div>
        </div>

        <div v-if="users.length > 0">
          <article
            v-for="user in users"
            :key="`${user.bot_profile_id}:${user.user_id}`"
            class="log-row user-row"
            role="button"
            tabindex="0"
            :aria-label="`查看 ${user.display_name || user.user_id} 的画像与长期记忆`"
            @click="openDetail(user)"
            @keydown.enter="openDetail(user)"
          >
            <div class="log-main">
              <div class="cluster" style="gap: 6px; margin-bottom: 2px">
                <strong>{{ user.display_name || "（未记录昵称）" }}</strong>
                <span class="muted mono" style="font-size: 11.5px" :title="user.external_user_id ? `${user.external_user_id} · ${user.user_id}` : user.user_id">{{ user.external_user_id || user.user_id }}</span>
                <span v-if="!botScope" class="badge">{{ formatBotProfileLabel(user.bot_profile_id) }}</span>
                <span v-if="user.ai?.likely" class="badge" title="不作为学说话的参照">机器人</span>
              </div>
              <p class="log-detail">
                画像 {{ user.portrait_count ?? 0 }} 项 · 长期记忆 {{ user.structured_memory_count ?? 0 }} 条 · 消息 <BigNumber :value="user.message_count" /> 条
                <template v-if="user.last_seen_at"> · 最近活跃 {{ formatRelative(user.last_seen_at) }}</template>
              </p>
            </div>
            <ChevronRight :size="16" class="muted" aria-hidden="true" />
          </article>

          <div v-if="hasMore" class="cluster" style="justify-content: center; padding-top: 12px">
            <button class="btn ghost small" type="button" :disabled="loading" @click="loadMore">加载更多</button>
          </div>
        </div>
        <EmptyState
          v-else-if="!loading"
          :title="query ? '没有匹配的人员' : '暂无人员画像'"
          :description="query ? '换个关键词试试。' : '机器人开始和大家聊天后，会在这里沉淀每个人的长期记忆。'"
        />
        <LoadingSkeleton v-else kind="users" :count="6" label="正在加载人员" />
      </div>
    </section>

    <Modal v-if="selected" :title="detailTitle" wide @close="closeDetail">
      <div v-if="detailLoading" class="stack" role="status" aria-label="正在加载人员详情">
        <div class="cluster"><SkeletonBlock v-for="n in 3" :key="n" width="80px" height="22px" /></div>
        <SkeletonBlock width="140px" height="20px" />
        <LoadingSkeleton kind="users" :count="3" />
        <SkeletonBlock width="140px" height="20px" />
        <LoadingSkeleton kind="notebook" :count="2" />
      </div>
      <div v-else-if="detail" class="stack" style="gap: 16px">
        <fieldset v-if="draft" class="stack user-editor" :disabled="saving">
          <div class="field">
            <label for="user-name">昵称</label>
            <input id="user-name" v-model="draft.display_name" class="input" maxlength="200" />
          </div>
          <div class="field">
            <label for="user-note">一句话印象</label>
            <textarea id="user-note" v-model="noteDraft" class="textarea" rows="2" maxlength="200" placeholder="做梦时根据长期记忆自动写；回复时只带给这个人自己" />
          </div>
          <h3 class="detail-section-title">最近发言（排查缓冲）</h3>
          <div v-for="(memory, index) in draft.memories" :key="index" class="edit-row">
            <textarea v-model="memory.text" class="textarea" :aria-label="`最近发言 ${index + 1}`" rows="2" maxlength="1000" />
            <button class="btn ghost small" aria-label="删除最近发言" title="删除最近发言" @click="draft.memories?.splice(index, 1)"><Trash2 :size="15" /></button>
          </div>
        </fieldset>
        <template v-else>
        <div class="cluster" style="gap: 8px">
          <span class="badge">
            消息 <BigNumber :value="detail.profile.message_count" /> 条<template v-if="detail.linked_summary">（合并 <BigNumber :value="detail.linked_summary.message_count" /> 条）</template>
          </span>
          <span v-if="detail.profile.last_seen_at" class="muted" style="font-size: 12.5px">
            最近活跃 {{ formatTime(detail.profile.last_seen_at) }}
          </span>
        </div>

        <section v-if="detail.profile.portrait?.length || detail.linked_summary?.portrait_count">
          <h3 class="detail-section-title">
            <span>人员画像（本账号 {{ detail.profile.portrait?.length ?? 0 }} 项）</span>
            <span v-if="detail.linked_summary" class="muted">
              {{ detail.linked_summary.account_count }} 个账号合并后 {{ detail.linked_summary.portrait_count }} 项
            </span>
          </h3>
          <div v-if="detail.profile.portrait?.length" class="memory-item stack" style="gap: 6px">
            <p v-for="(trait, index) in detail.profile.portrait" :key="trait.field + index" class="memory-text">
              <span class="badge">{{ trait.label || trait.field }}</span>
              {{ trait.value }}
              <span v-if="trait.source === 'inferred'" class="muted">（推断）</span>
            </p>
          </div>
        </section>

        <section>
          <h3 class="detail-section-title">跨平台关联账号</h3>
          <p class="muted" style="font-size: 12.5px; margin: 0 0 8px">
            关联后，账号之间共享画像与个人记忆。关联到主人的账号也会获得主人权限。本人在一台机器人私聊发「/bind」取验证码，再到另一台机器人私聊发「/bind 验证码」即可关联。
          </p>
          <div v-if="linkedAccounts.length > 0" class="linked-accounts">
            <div v-for="account in linkedAccounts" :key="`${account.profile_id}:${account.platform}:${account.user_id}`" class="linked-account">
              <span class="badge">{{ subscriptionPlatformLabel(account.platform) }}</span>
              <span>{{ account.display_name || account.user_id }}</span>
              <span class="muted" style="font-size: 12.5px">
                {{ account.username ? `@${account.username} · ` : "" }}{{ account.user_id }} · {{ formatBotProfileLabel(account.profile_id) }}
              </span>
              <span v-if="isCurrentAccount(account)" class="badge">当前</span>
              <button class="btn ghost" type="button" :disabled="unlinking !== ''" @click="confirmUnlink = account">
                <Unlink :size="14" />解除
              </button>
            </div>
          </div>
          <p v-else class="muted" style="font-size: 12.5px; margin: 0">{{ linksLoading ? "正在加载…" : "还没有关联别的账号" }}</p>
        </section>

        <section>
          <h3 class="detail-section-title">真人还是机器人</h3>
          <p class="muted" style="font-size: 12.5px; margin: 0 0 8px">
            长期记忆生成时顺带判断，攒够 3 次、AI 率到 80% 才算机器人。算作机器人的人不作为学说话的参照，不影响回不回复。
          </p>
          <div class="cluster" style="gap: 8px; align-items: center">
            <AppSelect :model-value="aiOverride" :options="aiOverrideOptions" :disabled="savingAI" aria-label="真人还是机器人" @update:model-value="(value) => { aiOverride = value as UserAIOverride; void saveAIOverride(); }" />
            <span class="badge">{{ detail.profile.ai?.likely ? "当前算作机器人" : "当前算作真人" }}</span>
            <span v-if="detail.profile.ai?.observations" class="muted" style="font-size: 12.5px">
              AI 率 {{ Math.round((detail.profile.ai.likelihood ?? 0) * 100) }}% · 判断 {{ detail.profile.ai.observations }} 次
            </span>
            <span v-else class="muted" style="font-size: 12.5px">还没判断过</span>
          </div>
          <p v-if="detail.profile.ai?.reason" class="muted" style="font-size: 12.5px; margin: 6px 0 0">最近理由：{{ detail.profile.ai.reason }}</p>
        </section>

        <section>
          <h3 class="detail-section-title">
            <span>长期记忆（{{ structuredMemories.length }} 条）</span>
            <button class="btn ghost small memory-add" :disabled="!detail.profile.bot_profile_id" @click="memoryEditor = {}">
              <Plus :size="14" />新增
            </button>
            <button
              v-if="structuredMemories.length > 0"
              class="btn ghost memory-clear-all"
              type="button"
              :disabled="clearingMemory"
              @click="confirmClearMemories = true"
            >
              <Trash2 :size="13" />清空
            </button>
          </h3>
          <div v-if="structuredMemories.length > 0" class="stack" style="gap: 8px">
            <article v-for="memory in visibleStructuredMemories" :key="memory.id" class="memory-item">
              <div class="cluster" style="gap: 6px">
                <span class="badge">{{ memoryKindLabel(memory.kind) }}</span>
                <strong style="font-size: 13px">{{ memory.topic || memory.entity || "未命名记忆" }}</strong>
                <span v-if="memory.sensitive" class="badge warn">敏感</span>
                <span v-if="memory.source_type === 'inferred'" class="badge" title="机器人根据聊天推断，不是本人明说">推断</span>
                <span v-if="memory.source_message_id?.startsWith('manual:')" class="badge">手动</span>
                <button
                  class="btn ghost memory-source-toggle"
                  type="button"
                  title="查看这条记忆是从哪句话记下来的"
                  :aria-expanded="sourceOpen[memory.id] ? 'true' : 'false'"
                  @click="toggleMemorySource(memory)"
                >
                  <MessageSquareQuote :size="13" />来源
                </button>
                <button
                  v-if="memory.kind !== 'summary'"
                  class="btn ghost small memory-edit"
                  type="button"
                  :disabled="!detail.profile.bot_profile_id"
                  :aria-label="`编辑记忆 ${memory.topic}`"
                  @click="memoryEditor = { memory }"
                ><Pencil :size="13" />编辑</button>
                <button
                  class="btn ghost memory-forget"
                  type="button"
                  title="删除这一条长期记忆"
                  :disabled="clearingMemory"
                  @click="confirmForget = memory"
                >
                  <Trash2 :size="13" />
                </button>
              </div>
              <p class="memory-text" style="margin-top: 4px">{{ memory.content }}</p>
              <p class="log-detail">
                置信 {{ formatScore(memory.confidence) }} · 重要度 {{ formatScore(memory.importance) }}
                <template v-if="memory.source_group_id"> · 群 {{ memory.source_group_id }}</template>
                <template v-if="memory.source_event_time"> · {{ formatTime(memory.source_event_time) }}</template>
                <template v-if="memory.expires_at"> · {{ formatTime(memory.expires_at) }} 到期</template>
                <template v-else> · 不限期</template>
              </p>
              <div v-if="sourceOpen[memory.id]" class="memory-source">
                <p v-if="sourceLoading[memory.id]" class="muted memory-source-note">正在读取来源…</p>
                <template v-else-if="memorySources[memory.id]">
                  <p v-if="memorySources[memory.id].evidence" class="memory-source-evidence">
                    <span class="muted">门控引用的证据：</span>「{{ memorySources[memory.id].evidence }}」
                  </p>
                  <p v-if="memorySources[memory.id].note" class="muted memory-source-note">{{ memorySources[memory.id].note }}</p>
                  <ol v-if="memorySources[memory.id].messages.length > 0" class="memory-source-messages">
                    <li
                      v-for="(message, index) in memorySources[memory.id].messages"
                      :key="message.message_id || index"
                      :class="{ 'memory-source-hit': message.source, 'memory-source-bot': message.outbound }"
                    >
                      <span class="memory-source-meta">
                        {{ message.sender_name || message.user_id || "未知" }}
                        <template v-if="message.time"> · {{ formatTime(message.time) }}</template>
                        <span v-if="message.source" class="badge">原消息</span>
                      </span>
                      <span class="memory-source-text">{{ message.text || "（无文字内容）" }}</span>
                    </li>
                  </ol>
                  <p v-else-if="!memorySources[memory.id].evidence" class="muted memory-source-note">没有找到可以展示的来源。</p>
                </template>
              </div>
            </article>
            <div v-if="structuredMemories.length > DEFAULT_MEMORY_PREVIEW" class="cluster" style="justify-content: center; padding-top: 4px">
              <button class="btn ghost small" type="button" @click="memoryShowAll = !memoryShowAll">
                {{ memoryShowAll ? "收起较早的长期记忆" : `展开其余 ${structuredMemories.length - DEFAULT_MEMORY_PREVIEW} 条长期记忆` }}
              </button>
            </div>
          </div>
          <EmptyState
            v-else
            title="还没有长期记忆"
            description="你可以手动新增记忆，机器人也会从聊天里提取值得记住的事。"
          />
        </section>

        <section v-if="detail.profile.memories && detail.profile.memories.length > 0">
          <h3 class="detail-section-title">
            <button
              class="recent-toggle"
              type="button"
              :aria-expanded="recentOpen ? 'true' : 'false'"
              @click="recentOpen = !recentOpen"
            >
              <ChevronDown :size="13" :class="{ 'recent-chevron-open': recentOpen }" aria-hidden="true" />
              最近发言（{{ detail.profile.memories.length }} 条）
            </button>
          </h3>
          <template v-if="recentOpen">
            <p class="muted" style="font-size: 12px; margin: 0 0 8px">
              这个人最近说过的话，只留最近 20 条，@ 和引用已还原成昵称；不进模型上下文，只用于排查。
            </p>
            <div class="stack" style="gap: 8px">
              <article v-for="(memory, index) in detail.profile.memories" :key="index" class="memory-item">
                <p class="memory-text">{{ memory.text }}</p>
                <p class="log-detail">
                  <template v-if="memory.at">{{ formatTime(memory.at) }}</template>
                  <template v-if="memory.group_id"> · 群 {{ memory.group_id }}</template>
                  <template v-if="memory.source"> · {{ memorySourceLabel(memory.source) }}</template>
                </p>
              </article>
            </div>
          </template>
        </section>
        </template>
      </div>
      <template #footer>
        <template v-if="detail && !detailLoading">
          <button class="btn ghost" :disabled="saving" @click="confirmDelete = true"><Trash2 :size="15" />删除人员</button>
          <button v-if="!draft" class="btn primary" @click="startEdit()"><Pencil :size="15" />修改</button>
          <template v-else>
            <button class="btn ghost" :disabled="saving" @click="draft = null">取消修改</button>
            <button class="btn primary" :disabled="saving" @click="saveUser()"><Save :size="15" />{{ saving ? "保存中…" : "保存" }}</button>
          </template>
        </template>
      </template>
    </Modal>
    <MemoryEditor
      v-if="memoryEditor && detail"
      :profile="detail.profile"
      :memory="memoryEditor.memory"
      @close="memoryEditor = null"
      @saved="memorySaved"
    />
    <Modal v-if="confirmClearMemories && detail" title="清空长期记忆" @close="!clearingMemory && (confirmClearMemories = false)">
      <p>
        清空 {{ detail.profile.display_name || detail.profile.user_id }} 在此机器人下的 {{ structuredMemories.length }} 条长期记忆？
        画像和聊天记录都保留。清空之后再聊到同样的事，机器人可能重新记住。
      </p>
      <template #footer>
        <button class="btn ghost" :disabled="clearingMemory" @click="confirmClearMemories = false">取消</button>
        <button class="btn" :disabled="clearingMemory" @click="clearMemories()">
          <Trash2 :size="15" />{{ clearingMemory ? "清空中…" : "清空" }}
        </button>
      </template>
    </Modal>
    <Modal v-if="confirmForget" title="删除这条长期记忆" @close="!clearingMemory && (confirmForget = null)">
      <p>删除「{{ confirmForget.content }}」？</p>
      <template #footer>
        <button class="btn ghost" :disabled="clearingMemory" @click="confirmForget = null">取消</button>
        <button class="btn" :disabled="clearingMemory" @click="clearMemories(confirmForget.id)">
          <Trash2 :size="15" />{{ clearingMemory ? "删除中…" : "删除" }}
        </button>
      </template>
    </Modal>
    <Modal v-if="confirmUnlink" title="解除账号关联" @close="unlinking === '' && (confirmUnlink = null)">
      <p>
        把 {{ subscriptionPlatformLabel(confirmUnlink.platform) }} 账号 {{ confirmUnlink.display_name || confirmUnlink.user_id }}（{{ confirmUnlink.user_id }}）从这组关联里移出？
        解除后，这个账号不再与其他账号共享画像和记忆。通过关联获得的主人权限也会一并解除。各账号自己的记录都保留。
      </p>
      <template #footer>
        <button class="btn ghost" :disabled="unlinking !== ''" @click="confirmUnlink = null">取消</button>
        <button class="btn" :disabled="unlinking !== ''" @click="unlinkAccount(confirmUnlink)">
          <Unlink :size="15" />{{ unlinking !== "" ? "解除中…" : "解除" }}
        </button>
      </template>
    </Modal>
    <Modal v-if="confirmDelete && detail" title="删除人员记录" @close="!saving && (confirmDelete = false)">
      <p>删除 {{ detail.profile.display_name || detail.profile.user_id }} 在此机器人下的画像、最近发言缓冲和结构化长期记忆？聊天记录会保留，不会踢出群聊。后续互动可能重新建立人员记录，机器人也会重新记住新说的事。</p>
      <template #footer>
        <button class="btn ghost" :disabled="saving" @click="confirmDelete = false">取消</button>
        <button class="btn" :disabled="saving" @click="saveUser(true)"><Trash2 :size="15" />{{ saving ? "删除中…" : "删除人员" }}</button>
      </template>
    </Modal>
  </div>
</template>

<script setup lang="ts">
import { computed, onActivated, onDeactivated, onMounted, reactive, ref, watch } from "vue";
import BigNumber from "../components/BigNumber.vue";
import AppSelect from "../components/AppSelect.vue";
import { botScope, formatBotProfileLabel } from "../lib/bot-scope";
import { currentView, viewQuery } from "../router";
import { ChevronDown, ChevronRight, ChevronUp, MessageSquareQuote, Pencil, Plus, RefreshCw, Save, Trash2, Unlink } from "@lucide/vue";
import {
  getAssistantUser,
  getAssistantUserMemorySource,
  listIdentityLinks,
  unlinkIdentityAccount,
  type IdentityAccount,
  listAssistantUsers,
  clearAssistantUserMemories,
  saveAssistantUser,
  setAssistantUserAI,
  type AssistantMemorySource,
  type AssistantUserDetailResponse,
  type AssistantUsersOrder,
  type AssistantUsersSort,
  type UserAIOverride,
  type UserMemoryProfile,
  type UserStructuredMemory
} from "../api";
import { formatRelative, formatTime } from "../lib/format";
import { subscriptionPlatformLabel } from "../lib/rss-display";
import { toastError, toastSuccess } from "../lib/toast";
import EmptyState from "../components/EmptyState.vue";
import LoadingSkeleton from "../components/LoadingSkeleton.vue";
import SkeletonBlock from "../components/SkeletonBlock.vue";
import MemoryEditor from "../components/MemoryEditor.vue";
import Modal from "../components/Modal.vue";

const PAGE_SIZE = 50;
// 排序交给后端做：列表是分页的，只排当前这一页等于排了个假的。
const SORT_OPTIONS: { value: AssistantUsersSort; label: string }[] = [
  { value: "updated", label: "最近更新" },
  { value: "last_seen", label: "最近活跃" },
  { value: "messages", label: "消息数" }
];

const users = ref<UserMemoryProfile[]>([]);
const total = ref(0);
const query = ref("");
const activeQuery = ref("");
const loading = ref(true);
const sortBy = ref<AssistantUsersSort>("updated");
const order = ref<AssistantUsersOrder>("desc");
const selected = ref<UserMemoryProfile | null>(null);
const detail = ref<AssistantUserDetailResponse | null>(null);
const detailLoading = ref(false);
const draft = ref<UserMemoryProfile | null>(null);
const saving = ref(false);
const confirmDelete = ref(false);
const confirmClearMemories = ref(false);
const confirmForget = ref<UserStructuredMemory | null>(null);
const clearingMemory = ref(false);
const memoryEditor = ref<{ memory?: UserStructuredMemory } | null>(null);
let listRequest = 0;

const noteDraft = ref("");

function startEdit(): void {
  const profile = detail.value?.profile;
  if (!profile) return;
  draft.value = JSON.parse(JSON.stringify(profile));
  noteDraft.value = profile.portrait?.find((trait) => trait.field === "note")?.value ?? "";
}

// 一句话印象存在画像的 note 栏里：手改后按 manual 来源写回，清空就去掉这一栏。
function withNoteDraft(profile: UserMemoryProfile): UserMemoryProfile {
  const others = (profile.portrait ?? []).filter((trait) => trait.field !== "note");
  const note = noteDraft.value.trim();
  const before = profile.portrait?.find((trait) => trait.field === "note");
  if (!note) return { ...profile, portrait: others };
  if (before && before.value === note) return profile;
  return { ...profile, portrait: [{ field: "note", label: "一句话印象", value: note, source: "manual" }, ...others] };
}

async function saveUser(remove = false): Promise<void> {
  const current = remove ? detail.value?.profile : draft.value;
  if (!current || saving.value) return;
  const profile = remove ? current : withNoteDraft(current);
  saving.value = true;
  try {
    await saveAssistantUser(profile, remove);
    saving.value = false;
    closeDetail();
    toastSuccess(remove ? "人员记录已删除" : "人员记录已保存");
    reload();
  } catch (error) {
    toastError(error instanceof Error ? error.message : "保存失败");
  } finally { saving.value = false; }
}
async function memorySaved(): Promise<void> {
  const current = detail.value;
  memoryEditor.value = null;
  if (!current) return;
  toastSuccess("长期记忆已保存");
  reload();
  try {
    const fresh = await getAssistantUser(current.profile.user_id, current.profile.bot_profile_id);
    if (detail.value === current) detail.value = fresh;
  } catch {
    toastError("记忆已保存，重新打开人员详情可查看更新");
  }
}

// 清空长期记忆：memoryID 为空是整个清空，给了就只删那一条。
// 接口要求显式传机器人作用域，这里取详情里那条记录自己的 bot_profile_id，
// 而不是列表当前的筛选值——筛选可能是「全部机器人」，清空不能靠猜。
async function clearMemories(memoryID = ""): Promise<void> {
  const profile = detail.value?.profile;
  if (!profile || clearingMemory.value) return;
  clearingMemory.value = true;
  try {
    const result = await clearAssistantUserMemories(profile.user_id, profile.bot_profile_id ?? "", memoryID);
    confirmClearMemories.value = false;
    confirmForget.value = null;
    toastSuccess(memoryID ? "已删除这条长期记忆" : `已清空 ${result.cleared} 条长期记忆`);
    detail.value = await getAssistantUser(profile.user_id, profile.bot_profile_id ?? "");
    reload();
  } catch (error) {
    toastError(error instanceof Error ? error.message : "清空失败");
  } finally {
    clearingMemory.value = false;
  }
}

// 记忆来源按需加载：一个人动辄几十条记忆，打开详情时不该把每条的上下文都查一遍。
const sourceOpen = ref<Record<string, boolean>>({});
const sourceLoading = ref<Record<string, boolean>>({});
const memorySources = ref<Record<string, AssistantMemorySource>>({});
const DEFAULT_MEMORY_PREVIEW = 60;
const memoryShowAll = ref(false);
watch(() => detail.value?.profile.user_id, () => {
  sourceOpen.value = {};
  memorySources.value = {};
  memoryShowAll.value = false;
});

async function toggleMemorySource(memory: UserStructuredMemory): Promise<void> {
  const profile = detail.value?.profile;
  if (!profile) return;
  const open = !sourceOpen.value[memory.id];
  sourceOpen.value = { ...sourceOpen.value, [memory.id]: open };
  if (!open || memorySources.value[memory.id] || sourceLoading.value[memory.id]) return;
  sourceLoading.value = { ...sourceLoading.value, [memory.id]: true };
  try {
    const source = await getAssistantUserMemorySource(profile.user_id, profile.bot_profile_id ?? "", memory.id);
    memorySources.value = { ...memorySources.value, [memory.id]: source };
  } catch (error) {
    sourceOpen.value = { ...sourceOpen.value, [memory.id]: false };
    toastError(error instanceof Error ? error.message : "读取来源失败");
  } finally {
    sourceLoading.value = { ...sourceLoading.value, [memory.id]: false };
  }
}

const aiOverride = ref<UserAIOverride>("");
const aiOverrideOptions = [{ value: "", label: "自动判断" }, { value: "human", label: "真人" }, { value: "bot", label: "机器人" }];
const savingAI = ref(false);
watch(() => detail.value?.profile.ai?.override ?? "", (value) => { aiOverride.value = value; }, { immediate: true });

async function saveAIOverride(): Promise<void> {
  const profile = detail.value?.profile;
  if (!profile || savingAI.value) return;
  savingAI.value = true;
  try {
    const result = await setAssistantUserAI(profile.user_id, profile.bot_profile_id ?? "", aiOverride.value);
    profile.ai = result.ai;
    toastSuccess(aiOverride.value === "" ? "已交回自动判断" : aiOverride.value === "bot" ? "已标为机器人" : "已标为真人");
    reload();
  } catch (error) {
    aiOverride.value = profile.ai?.override ?? "";
    toastError(error instanceof Error ? error.message : "保存失败");
  } finally {
    savingAI.value = false;
  }
}

// 最近发言默认收起：它是排查用的原始缓冲，展开后会把画像和长期记忆挤出屏幕。
const recentOpen = ref(false);

const structuredMemories = computed<UserStructuredMemory[]>(() => detail.value?.structured_memories ?? []);
const visibleStructuredMemories = computed<UserStructuredMemory[]>(() =>
  memoryShowAll.value ? structuredMemories.value : structuredMemories.value.slice(0, DEFAULT_MEMORY_PREVIEW)
);

const hasMore = computed(() => users.value.length < total.value);

const detailTitle = computed(() => {
  if (!selected.value) return "";
  // 从别的页面按账号直接打开时，列表项里还没有名字，等详情回来再用档案里的。
  const name = selected.value.display_name || detail.value?.profile.display_name || selected.value.external_user_id || detail.value?.profile.external_user_id || selected.value.user_id;
  return `${name} 的画像与记忆`;
});

async function fetchUsers(offset: number): Promise<void> {
  const requestID = ++listRequest;
  loading.value = true;
  try {
    const response = await listAssistantUsers(activeQuery.value, PAGE_SIZE, offset, botScope.value, sortBy.value, order.value);
    if (requestID !== listRequest) return;
    users.value = offset === 0 ? response.users : [...users.value, ...response.users];
    total.value = response.total;
  } catch (error) {
    toastError(error instanceof Error ? error.message : "加载人员列表失败");
  } finally {
    if (requestID === listRequest) loading.value = false;
  }
}

function reload(): void {
  void fetchUsers(0);
}

function search(): void {
  activeQuery.value = query.value.trim();
  void fetchUsers(0);
}

function selectSort(value: AssistantUsersSort): void {
  if (sortBy.value === value) return;
  sortBy.value = value;
  void fetchUsers(0);
}

function toggleOrder(): void {
  order.value = order.value === "desc" ? "asc" : "desc";
  void fetchUsers(0);
}

function loadMore(): void {
  void fetchUsers(users.value.length);
}

// 跨平台关联按人存，详情页只取包含当前这个号的那一组。
const linkedAccounts = ref<IdentityAccount[]>([]);
const linksLoading = ref(false);
const confirmUnlink = ref<IdentityAccount | null>(null);
const unlinking = ref("");

function isCurrentAccount(account: IdentityAccount): boolean {
  const profile = selected.value;
  if (!profile || account.user_id !== profile.user_id) return false;
  return !profile.bot_profile_id || account.profile_id === profile.bot_profile_id;
}

async function loadLinkedAccounts(user: UserMemoryProfile): Promise<void> {
  linkedAccounts.value = [];
  linksLoading.value = true;
  try {
    const { people } = await listIdentityLinks();
    if (selected.value !== user) return;
    linkedAccounts.value = people.find((person) => person.accounts.some(isCurrentAccount))?.accounts ?? [];
  } catch {
    // 关联是附加信息，取不到不影响看详情。
  } finally {
    if (selected.value === user) linksLoading.value = false;
  }
}

async function unlinkAccount(account: IdentityAccount): Promise<void> {
  const user = selected.value;
  unlinking.value = `${account.profile_id}:${account.user_id}`;
  try {
    await unlinkIdentityAccount(account);
    toastSuccess("已解除关联");
    confirmUnlink.value = null;
    if (user) {
      await loadLinkedAccounts(user);
      const response = await getAssistantUser(user.user_id, user.bot_profile_id ?? "");
      if (selected.value === user) detail.value = response;
      reload();
    }
  } catch (error) {
    toastError(error instanceof Error ? error.message : "解除关联失败");
  } finally {
    unlinking.value = "";
  }
}

async function openDetail(user: UserMemoryProfile): Promise<void> {
  memoryEditor.value = null;
  draft.value = null;
  selected.value = user;
  detail.value = null;
  recentOpen.value = false;
  detailLoading.value = true;
  void loadLinkedAccounts(user);
  try {
    const response = await getAssistantUser(user.user_id, user.bot_profile_id ?? "");
    if (selected.value !== user) return;
    detail.value = response;
  } catch (error) {
    if (selected.value !== user) return;
    toastError(error instanceof Error ? error.message : "加载人员详情失败");
    selected.value = null;
  } finally {
    if (selected.value === user) detailLoading.value = false;
  }
}

function closeDetail(): void {
  if (saving.value || clearingMemory.value) return;
  draft.value = null;
  memoryEditor.value = null;
  confirmDelete.value = false;
  confirmClearMemories.value = false;
  confirmForget.value = null;
  confirmUnlink.value = null;
  linkedAccounts.value = [];
  selected.value = null;
  detail.value = null;
}

function memoryKindLabel(kind: string): string {
  const labels: Record<string, string> = {
    fact: "事实",
    preference: "偏好",
    episode: "情景",
    instruction: "长期要求",
    summary: "摘要",
    thread: "会话状态"
  };
  return labels[kind] ?? (kind || "记忆");
}

function formatScore(value: number): string {
  return `${Math.round((value ?? 0) * 100)}%`;
}

function memorySourceLabel(source: string): string {
  const labels: Record<string, string> = { group: "群聊", private: "私聊" };
  return labels[source] ?? source;
}

// 换了机器人，画像和记忆都是另一份，列表和详情一起重置。
watch(botScope, () => {
  memoryEditor.value = null;
  selected.value = null;
  draft.value = null;
  confirmDelete.value = false;
  detail.value = null;
  reload();
});

// 首次异步加载记忆页时，外层 KeepAlive 可能已激活，人员页只收到 mounted。
// 再从账本进入则靠 activated 读取新链接。两个钩子同时触发时只请求一次。
function openRequestedUser(): void {
  if (currentView.value !== "users") return;
  const params = viewQuery();
  const userID = params.get("user")?.trim();
  if (!userID) return;
  const profileID = params.get("profile") ?? botScope.value;
  if (selected.value?.user_id === userID && selected.value.bot_profile_id === profileID) return;
  // openDetail 用对象身份忽略过期响应，需要和 selected 里的响应式代理保持一致。
  void openDetail(reactive({ user_id: userID, bot_profile_id: profileID }) as UserMemoryProfile);
}

onMounted(() => {
  reload();
  openRequestedUser();
});
onActivated(openRequestedUser);
onDeactivated(closeDetail);
</script>

<style scoped>
.user-editor { border: 0; padding: 0; margin: 0; min-width: 0; }
.edit-row { display: flex; align-items: center; gap: 8px; }
.edit-row .input, .edit-row .textarea { flex: 1; min-width: 0; }
/* 排序控件靠右站在搜索框那一行；窄屏放不下就整块换行占满，标签始终保持单行，
   不能被挤成一列竖排的字。 */
.user-sort {
  margin-left: auto;
}

.user-sort .segmented {
  max-width: 100%;
  overflow-x: auto;
  scrollbar-width: none;
}

.user-sort .segmented::-webkit-scrollbar {
  display: none;
}

.user-sort .segmented button {
  white-space: nowrap;
}

@media (max-width: 720px) {
  .user-sort {
    margin-left: 0;
    width: 100%;
  }
}
.user-row {
  display: flex;
  align-items: center;
  gap: 8px;
  cursor: pointer;
}

.user-row .log-main {
  flex: 1;
}

.detail-section-title {
  font-size: 13px;
  margin: 0 0 8px;
  color: var(--text-secondary);
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
}

/* 清空和单条删除都放在不显眼的位置：日常看记忆的人远多于删记忆的人。 */
.memory-add { margin-left: auto; }

.memory-edit,
.memory-clear-all {
  font-size: 12px;
  padding: 2px 8px;
}

.memory-source-toggle {
  margin-left: auto;
  padding: 2px 6px;
  font-size: 12px;
  color: var(--text-secondary);
}

.memory-source {
  margin-top: 6px;
  padding-top: 6px;
  border-top: 1px dashed var(--border);
}

.memory-source-evidence,
.memory-source-note {
  margin: 0 0 6px;
  font-size: 12px;
}

.memory-source-messages {
  list-style: none;
  margin: 0;
  padding: 0;
  display: flex;
  flex-direction: column;
  gap: 4px;
}

.memory-source-messages li {
  display: flex;
  flex-direction: column;
  gap: 2px;
  padding: 4px 8px;
  border-radius: var(--radius-sm);
  font-size: 12px;
  min-width: 0;
}

.memory-source-hit {
  background: var(--accent-soft);
}

.memory-source-meta {
  color: var(--text-secondary);
  display: flex;
  align-items: center;
  gap: 6px;
}

.memory-source-bot .memory-source-meta {
  font-style: italic;
}

.memory-source-text {
  overflow-wrap: anywhere;
  white-space: pre-wrap;
}

.memory-forget {
  padding: 2px 6px;
  color: var(--text-secondary);
}

.memory-forget:hover:not(:disabled) {
  color: var(--danger, #d64545);
}

.linked-accounts {
  display: grid;
  gap: 6px;
}

.linked-account {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 8px;
}

.linked-account .btn {
  margin-left: auto;
}

.memory-item {
  border: 1px solid var(--border);
  border-radius: var(--radius-sm);
  padding: 8px 10px;
}

.memory-text {
  margin: 0;
  font-size: 13px;
  line-height: 1.5;
  overflow-wrap: anywhere;
}

.recent-toggle {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  padding: 0;
  border: 0;
  background: none;
  color: inherit;
  font: inherit;
  cursor: pointer;
}

.recent-chevron-open {
  transform: rotate(180deg);
}
</style>
