<!-- Copyright (c) 2025-now SuInk.
     Licensed under the Limited Redistribution License in the repository root. -->

<template>
  <section class="repository-watch-manager">
    <div class="repository-watch-manager-head">
      <div>
        <h3>仓库管理</h3>
        <p>每个仓库单独配置通知对象和 Issue 管理人员、草稿人；点击仓库右侧编辑按钮即可管理。</p>
      </div>
      <button class="btn small primary" type="button" @click="startCreate">
        <Plus :size="14" aria-hidden="true" />
        添加仓库
      </button>
    </div>

    <Modal v-if="editing" :title="editingTask ? '编辑仓库订阅' : '添加仓库订阅'" wide initial-focus="#plugin-watch-repository" @close="stopEditing">
      <form id="repository-watch-editor-form" @submit.prevent="saveEditor">
        <div class="form-grid repository-watch-form">
          <div class="field wide">
            <label for="plugin-watch-repository">GitHub 仓库</label>
            <input id="plugin-watch-repository" v-model.trim="form.repository" class="input" type="text" placeholder="owner/repository 或 GitHub 链接" />
            <span class="hint">下方的通知与 Issue 配置只作用于这一个仓库；公开仓库高频检查也建议配置上方 Token。</span>
          </div>
          <div class="field">
            <label for="plugin-watch-branch">分支</label>
            <input id="plugin-watch-branch" v-model.trim="form.branch" class="input" type="text" placeholder="留空使用默认分支" />
          </div>
          <div class="field">
            <label for="plugin-watch-display-name">推送显示名</label>
            <input id="plugin-watch-display-name" v-model.trim="form.display_name" class="input" type="text" maxlength="40" placeholder="留空：私有仓库显示为「私有仓库」" />
            <span class="hint">推送和告警里用它代替 owner/repo。</span>
          </div>
          <div class="field">
            <label for="plugin-watch-mask">推送打码</label>
            <AppSelect id="plugin-watch-mask" v-model="form.mask" :options="maskOptions" />
            <span class="hint">打码时不写仓库路径和任何人的 GitHub 账号，也不带链接；机器人接话时同样不会说出来。</span>
          </div>
          <div class="field">
            <div class="repository-watch-interval-label">
              <label for="plugin-watch-interval">检查周期</label>
              <span class="badge" :class="props.tokenConfigured ? 'accent' : 'warn'">
                {{ props.tokenConfigured ? "Token 模式" : "匿名模式" }}
              </span>
            </div>
            <div class="input-group">
              <input id="plugin-watch-interval" v-model.number="form.interval_seconds" class="input" type="number" :min="minimumIntervalSeconds" :max="maximumIntervalSeconds" step="1" />
              <span class="repository-watch-unit">秒</span>
            </div>
            <span class="hint">当前模式默认 {{ formatInterval(defaultIntervalSeconds) }}；可设置 30 秒至 365 天。启用类型越多，每轮 GitHub API 请求越多。</span>
          </div>
          <div class="field">
            <label for="plugin-watch-credential">使用的凭据</label>
            <AppSelect id="plugin-watch-credential" v-model="selectedCredential" :options="credentialOptions" :disabled="!repositoryKey(form.repository ?? '')" />
            <span class="hint">这个仓库的更新检查和 Issue 操作都走选中的凭据；留空则使用公共 Token。凭据在「Token」标签页里管理。</span>
          </div>
          <div v-if="!form.notification_enabled" class="field wide">
            <label for="plugin-watch-profile">发送机器人</label>
            <AppSelect id="plugin-watch-profile" v-model="form.profile_id" :options="profileOptions" />
          </div>
          <div class="field wide repository-notification-settings">
            <div class="repository-section-title"><span id="watch-notify-title">仓库通知</span><label class="switch"><input v-model="form.notification_enabled" type="checkbox" aria-labelledby="watch-notify-title" /><span class="track" aria-hidden="true"></span></label></div>
            <span class="hint">开启后把选中类型的更新摘要发送到这里配置的私聊或群聊；关闭后仍保留仓库检查状态。</span>
            <div class="issue-role-block">
              <div class="issue-role-head">
                <span id="watch-scopes-title">监控内容</span>
                <span class="hint">选择要检查的更新类型；启用类型越多，每轮 GitHub API 请求越多。</span>
              </div>
              <div class="repository-watch-scopes" role="group" aria-labelledby="watch-scopes-title">
                <label class="check-item"><input v-model="form.watch_commits" type="checkbox" />Commit</label>
                <label class="check-item"><input v-model="form.watch_pull_requests" type="checkbox" />PR</label>
                <label class="check-item"><input v-model="form.watch_issues" type="checkbox" />Issue</label>
                <label class="check-item"><input v-model="form.watch_releases" type="checkbox" />Release</label>
                <label class="check-item"><input v-model="form.watch_stars" type="checkbox" />Star</label>
              </div>
              <div class="field repository-watch-star-field">
                <label for="watch-blocked-users">屏蔽用户的通知</label>
                <input id="watch-blocked-users" v-model="form.blocked_users_text" class="input" type="text" placeholder="GitHub 用户名或主页链接，多个用逗号分隔" @blur="form.blocked_users_text = githubUserLogins(form.blocked_users_text).join(', ')" />
                <GitHubUserNameHint :value="form.blocked_users_text" />
                <span class="hint">仅影响本条订阅。自动识别用户名、@用户名或主页链接，不区分大小写。按 Issue / PR 创建者、Commit 作者、Release 发布者和 Star 操作者屏蔽；无法识别 GitHub 账号的提交仍会通知。清空恢复接收，不补发已跳过的动态。</span>
              </div>
              <div v-if="form.watch_pull_requests" class="field repository-watch-star-field">
                <label id="watch-pull-events-title">PR 通知哪些动态</label>
                <div class="repository-watch-scopes" role="group" aria-labelledby="watch-pull-events-title">
                  <label v-for="kind in pullEventKinds" :key="kind.value" class="check-item">
                    <input :checked="form.pull_request_events.includes(kind.value)" type="checkbox" @change="toggleEvent(form.pull_request_events, kind.value)" />{{ kind.label }}
                  </label>
                </div>
                <span class="hint">不勾选则不接收 PR 动态；全部勾选表示全部接收。「更新」包含评论、改标题和新推的提交，量最大。</span>
              </div>
              <div v-if="form.watch_issues" class="field repository-watch-star-field">
                <label id="watch-issue-events-title">Issue 通知哪些动态</label>
                <div class="repository-watch-scopes" role="group" aria-labelledby="watch-issue-events-title">
                  <label v-for="kind in issueEventKinds" :key="kind.value" class="check-item">
                    <input :checked="form.issue_events.includes(kind.value)" type="checkbox" @change="toggleEvent(form.issue_events, kind.value)" />{{ kind.label }}
                  </label>
                </div>
                <span class="hint">不勾选则不接收 Issue 动态；全部勾选表示全部接收。「更新」包含评论和改标题，量最大。</span>
              </div>
              <div v-if="form.watch_releases" class="field repository-watch-star-field">
                <label id="watch-release-kinds-title">Release 通知哪些版本</label>
                <div class="repository-watch-scopes" role="group" aria-labelledby="watch-release-kinds-title">
                  <label v-for="kind in releaseKinds" :key="kind.value" class="check-item">
                    <input :checked="form.release_kinds.includes(kind.value)" type="checkbox" @change="toggleEvent(form.release_kinds, kind.value)" />{{ kind.label }}
                  </label>
                </div>
                <span class="hint">不勾选则不接收 Release 动态；全部勾选表示全部接收。认的是 GitHub 的预发布标记，不看标签里有没有写 rc、beta。草稿版本任何时候都不推送。</span>
              </div>
              <div v-if="form.watch_stars" class="field repository-watch-star-field">
                <label for="watch-star-mode">Star 通知模式</label>
                <AppSelect id="watch-star-mode" :model-value="form.star_notify_mode" :options="starModeOptions" @update:model-value="form.star_notify_mode = $event === 'milestone' ? 'milestone' : 'growth'" />
              </div>
              <div v-if="form.watch_stars && form.star_notify_mode === 'growth'" class="field repository-watch-star-field">
                <label for="watch-star-threshold">Star 增长通知阈值</label>
                <input id="watch-star-threshold" v-model.number="form.star_notify_threshold" class="input" type="number" min="1" max="1000000" step="1" />
                <span class="hint">累计新增达到该数量后再通知；默认 1。</span>
              </div>
              <div v-if="form.watch_stars && form.star_notify_mode === 'milestone'" class="field wide repository-watch-star-field">
                <label for="watch-star-milestones">Star 里程碑</label>
                <input id="watch-star-milestones" v-model.trim="form.star_milestones_text" class="input" type="text" placeholder="100, 500, 1000" />
                <span class="hint">跨过指定绝对 Star 数时通知；已越过的里程碑不会补发。</span>
              </div>
            </div>
            <SubscriptionTargetsEditor v-if="form.notification_enabled" v-model="form.notification_targets" :profiles="profiles" :default-profile="form.profile_id" :plugin-ids='["official.repository-watch", "official.repository-publish"]' />
          </div>
          <div class="field wide repository-notification-settings">
            <div class="repository-section-title"><span id="watch-issue-title">Issue 管理</span><label class="switch"><input v-model="form.issue_enabled" type="checkbox" aria-labelledby="watch-issue-title" /><span class="track" aria-hidden="true"></span></label></div>
            <span class="hint">开启后，此仓库允许通过机器人操作 Issue：管理人员可直接创建和管理，草稿人只能提交草稿、由管理人员确认写入。</span>
            <template v-if="form.issue_enabled">
              <!-- 群列表拉不到时下拉框只会变成空的，不说一声用户会以为自己没进群。 -->
              <p v-if="groupsLoading" class="hint">正在读取已加入的群聊…</p>
              <p v-else-if="groupsWarning" class="hint warn-text">{{ groupsWarning }}</p>
              <p v-if="multiPlatform" class="hint">不同平台的群 ID 不一样（比如 QQ 官方和 OneBot），同一个群要让几台机器人都认，就给每台机器人各加一条。</p>
              <div class="issue-role-block">
                <div class="issue-role-head"><span id="watch-managers-title">管理人员</span><span class="hint">管理人员可以读取该仓库的私有信息，群聊读取结果会展示在当前群。按用户管理授权在私聊和群聊均可读写；写入仍需确认码。按群授权仍遵守配置的群身份要求。</span></div>
                <div class="target-list" role="group" aria-labelledby="watch-managers-title">
                  <div v-for="(member, index) in form.issue_managers" :key="`manager-${index}`" class="target-row" :class="{ 'with-bot': profileOptions.length > 1 }">
                    <AppSelect v-if="profileOptions.length > 1" :model-value="memberProfile(member)" :options="profileOptions" aria-label="管理人员所在的机器人" @update:model-value="member.profile_id = String($event ?? ''); member.group_id = ''; member.user_id = ''" />
                    <AppSelect v-model="member.destination" :options="accessSubjectOptions" :aria-label="`管理人员授权对象`" />
                    <div v-if="member.destination === 'group'" class="target-group">
                      <AppSelect v-if="groupOptionsFor(member).length" :model-value="member.group_id ?? ''" :options="groupOptionsFor(member)" :aria-label="`管理人员群聊`" @update:model-value="member.group_id = String($event ?? '')" />
                      <input v-else v-model.trim="member.group_id" class="input" type="text" placeholder="群号或 Chat ID" aria-label="管理人员群号或 Chat ID" />
                      <AppSelect :model-value="member.role ?? defaultGroupRole" :options="groupRoleOptions" aria-label="管理人员生效的群身份" @update:model-value="member.role = String($event ?? defaultGroupRole)" />
                    </div>
                    <div v-else class="target-user">
                      <input v-model.trim="member.user_id" class="input" type="text" placeholder="用户 ID" aria-label="管理人员用户 ID" />
                      <AccountNameHint :user-id="member.user_id" :profile="memberProfile(member)" />
                    </div>
                    <button class="btn small ghost danger icon-only" type="button" title="移除管理人员" aria-label="移除管理人员" @click="form.issue_managers.splice(index, 1)"><Trash2 :size="14" aria-hidden="true" /></button>
                  </div>
                  <button class="btn small ghost" type="button" @click="form.issue_managers.push({ destination: 'private', user_id: '', role: 'group_admin' })"><Plus :size="14" aria-hidden="true" />添加管理人员</button>
                  <p v-if="!form.issue_managers.length" class="hint">至少添加一名管理人员，草稿才有人确认。</p>
                </div>
              </div>
              <div class="issue-role-block">
                <div class="issue-role-head"><span id="watch-drafters-title">草稿人</span><span class="hint">可以提出需求并生成 Issue 草稿，不能直接写入 GitHub。管理人员自动也是草稿人，不必在这里重复添加。</span></div>
                <div class="target-list" role="group" aria-labelledby="watch-drafters-title">
                  <div v-for="(member, index) in form.issue_drafters" :key="`drafter-${index}`" class="target-row" :class="{ 'with-bot': profileOptions.length > 1 }">
                    <AppSelect v-if="profileOptions.length > 1" :model-value="memberProfile(member)" :options="profileOptions" aria-label="草稿人所在的机器人" @update:model-value="member.profile_id = String($event ?? ''); member.group_id = ''; member.user_id = ''" />
                    <AppSelect v-model="member.destination" :options="accessSubjectOptions" :aria-label="`草稿人授权对象`" />
                    <div v-if="member.destination === 'group'" class="target-group">
                      <AppSelect v-if="groupOptionsFor(member).length" :model-value="member.group_id ?? ''" :options="groupOptionsFor(member)" :aria-label="`草稿人群聊`" @update:model-value="member.group_id = String($event ?? '')" />
                      <input v-else v-model.trim="member.group_id" class="input" type="text" placeholder="群号或 Chat ID" aria-label="草稿人群号或 Chat ID" />
                      <AppSelect :model-value="member.role ?? defaultGroupRole" :options="groupRoleOptions" aria-label="草稿人生效的群身份" @update:model-value="member.role = String($event ?? defaultGroupRole)" />
                    </div>
                    <div v-else class="target-user">
                      <input v-model.trim="member.user_id" class="input" type="text" placeholder="用户 ID" aria-label="草稿人用户 ID" />
                      <AccountNameHint :user-id="member.user_id" :profile="memberProfile(member)" />
                    </div>
                    <button class="btn small ghost danger icon-only" type="button" title="移除草稿人" aria-label="移除草稿人" @click="form.issue_drafters.splice(index, 1)"><Trash2 :size="14" aria-hidden="true" /></button>
                  </div>
                  <button class="btn small ghost" type="button" @click="form.issue_drafters.push({ destination: 'group', group_id: '', role: defaultGroupRole })"><Plus :size="14" aria-hidden="true" />添加草稿人</button>
                </div>
              </div>
            </template>
          </div>
        </div>
      </form>
      <template #footer>
          <button class="btn small" type="button" :disabled="saving" @click="stopEditing">取消</button>
          <button class="btn small primary" type="submit" form="repository-watch-editor-form" :disabled="saving">
            <LoaderCircle v-if="saving" :size="14" class="spin" aria-hidden="true" />
            {{ editingTask ? "保存订阅" : "创建订阅" }}
          </button>
      </template>
    </Modal>

    <div v-if="loading" class="repository-watch-manager-empty">
      <LoaderCircle :size="16" class="spin" aria-hidden="true" />
      正在加载订阅
    </div>
    <div v-else-if="watches.length" class="repository-watch-manager-list">
      <article v-for="task in watches" :key="task.id" class="repository-watch-manager-item">
        <div class="repository-watch-manager-main">
          <div class="cluster">
            <strong class="mono">{{ task.repository }}</strong>
            <span v-if="task.repository_display_name" class="hint">推送显示为「{{ task.repository_display_name }}」</span>
            <span class="badge" :class="statusTone(task.status)">{{ statusLabel(task.status) }}</span>
            <span v-if="task.repository_masked" class="badge" :title="task.repository_mask === 'always' ? '设置为总是打码' : task.repository_private === undefined ? '还没查到是否私有，先按私有打码' : '私有仓库，自动打码'">推送已打码</span>
          </div>
          <div class="task-facts">
            <span v-if="task.repository_branch">分支 <strong class="mono">{{ task.repository_branch }}</strong></span>
            <span>每 {{ formatInterval(task.interval_seconds || defaultIntervalSeconds) }}</span>
            <span>通知 <strong>{{ task.notification_enabled === false ? "已关闭" : (task.notification_targets?.length || (task.group_id || task.user_id ? 1 : 0)) + " 个对象" }}</strong></span>
            <SubscriptionDestination v-for="(target, index) in task.notification_targets || []" :key="index" :platform="target.platform || profiles.find(p => p.id === target.profile_id)?.platform" :profile-id="target.profile_id" :profile-name="profiles.find(p => p.id === target.profile_id)?.name" :group-id="target.group_id" :user-id="target.user_id" />
            <span>{{ watchScopeLabel(task) }}</span>
            <span class="repository-access-fact">{{ issueFactLabel(task) }}</span>
          </div>
          <p v-if="task.last_error" class="repository-watch-manager-error">{{ task.last_error }}</p>
        </div>
        <div class="repository-watch-manager-actions">
          <button v-if="task.status !== 'cancelled'" class="btn small icon-only" type="button" title="立即检查" aria-label="立即检查" :disabled="busyID === task.id" @click="runNow(task)"><Play :size="14" aria-hidden="true" /></button>
          <button v-if="task.status !== 'cancelled'" class="btn small icon-only" type="button" title="编辑仓库和授权" aria-label="编辑仓库和授权" @click="startEdit(task)"><Pencil :size="14" aria-hidden="true" /></button>
          <button v-if="task.status !== 'cancelled'" class="btn small icon-only" type="button" title="取消订阅" aria-label="取消订阅" :disabled="busyID === task.id" @click="cancel(task)"><CircleX :size="14" aria-hidden="true" /></button>
          <button class="btn small ghost danger icon-only" type="button" title="删除订阅" aria-label="删除订阅" :disabled="busyID === task.id" @click="remove(task)"><Trash2 :size="14" aria-hidden="true" /></button>
        </div>
      </article>
    </div>
    <div v-else class="repository-watch-manager-empty repository-watch-manager-empty-guide">
      <strong>还没有仓库配置</strong>
      <span>点击“添加仓库”，填写仓库后即可配置该仓库的通知对象与 Issue 管理人员、草稿人；不同仓库互不影响。</span>
      <button class="btn small ghost" type="button" @click="startCreate">
        <Plus :size="14" aria-hidden="true" />
        添加仓库并配置权限
      </button>
    </div>
  </section>
</template>

<script setup lang="ts">
import { computed, onMounted, ref, watch } from "vue";
import { CircleX, LoaderCircle, Pencil, Play, Plus, Trash2 } from "@lucide/vue";
import {
  cancelRepositoryWatch,
  createRepositoryWatch,
  deleteRepositoryWatch,
  getAssistantTasks,
  getBotProfileConfig,
  listBotGroups,
  runRepositoryWatch,
  updateRepositoryWatch,
  type AssistantTask,
  type AssistantTaskStatus,
  type BotProfileConfig,
  type BotGroupSummary,
  type RepositoryWatchIssueEvent,
  type RepositoryWatchPullEvent,
  type RepositoryWatchReleaseKind
} from "../api";
import { askConfirm } from "../lib/confirm";
import { toastError, toastSuccess } from "../lib/toast";
import SubscriptionDestination from "./SubscriptionDestination.vue";
import SubscriptionTargetsEditor from "./SubscriptionTargetsEditor.vue";
import AccountNameHint from "./AccountNameHint.vue";
import GitHubUserNameHint from "./GitHubUserNameHint.vue";
import { githubUserLogins } from "../lib/github-user-input";
import AppSelect from "./AppSelect.vue";
import Modal from "./Modal.vue";

const props = defineProps<{
  defaultProfileId?: string;
  prepareAccess?: () => Promise<void>;
  tokenConfigured?: boolean;
  issueEnabledRepositories?: string[];
  credentials?: Array<{ id: string; name: string; auth: string }>;
  repositoryCredentials?: Record<string, string>;
  userAccess?: string;
  groupAccess?: string;
  draftUserAccess?: string;
  draftGroupAccess?: string;
  managerUserAccess?: string;
  managerGroupAccess?: string;
}>();
const emit = defineEmits<{
  "update:issue-enabled-repositories": [string[]];
  "update:repository-credentials": [Record<string, string>];
  "update:user-access": [string];
  "update:group-access": [string];
  "update:draft-user-access": [string];
  "update:draft-group-access": [string];
  "update:manager-user-access": [string];
  "update:manager-group-access": [string];
}>();

type IssueMember = { profile_id?: string; destination: "private" | "group"; group_id?: string; user_id?: string; role?: string };
const authenticatedIntervalSeconds = 60;
const anonymousIntervalSeconds = 60 * 60;
const minimumIntervalSeconds = 30;
const maximumIntervalSeconds = 365 * 24 * 60 * 60;
const defaultIntervalSeconds = computed(() => props.tokenConfigured ? authenticatedIntervalSeconds : anonymousIntervalSeconds);
const pullEventKinds: { value: RepositoryWatchPullEvent; label: string }[] = [
  { value: "opened", label: "新建" }, { value: "updated", label: "更新" },
  { value: "merged", label: "已合并" }, { value: "closed", label: "已关闭" }
];
const issueEventKinds: { value: RepositoryWatchIssueEvent; label: string }[] = [
  { value: "opened", label: "新建" }, { value: "updated", label: "更新" },
  { value: "closed", label: "已关闭" }, { value: "reopened", label: "重新打开" }
];
const releaseKinds: { value: RepositoryWatchReleaseKind; label: string }[] = [
  { value: "stable", label: "正式版" }, { value: "prerelease", label: "预发布" }
];
const allPullEventKinds = () => pullEventKinds.map((kind) => kind.value);
const allIssueEventKinds = () => issueEventKinds.map((kind) => kind.value);
const allReleaseKinds = () => releaseKinds.map((kind) => kind.value);
const maskOptions = [
  { value: "auto", label: "自动", hint: "私有仓库打码" },
  { value: "always", label: "总是打码" },
  { value: "never", label: "不打码" }
];
const emptyForm = () => ({ blocked_users_text: "", repository: "", branch: "", display_name: "", mask: "auto" as "auto" | "always" | "never", interval_seconds: defaultIntervalSeconds.value, watch_commits: true, watch_pull_requests: true, watch_issues: true, watch_releases: true, watch_stars: true, pull_request_events: allPullEventKinds(), issue_events: allIssueEventKinds(), release_kinds: allReleaseKinds(), star_notify_mode: "growth" as "growth" | "milestone", star_notify_threshold: 1, star_milestones_text: "", issue_enabled: false, profile_id: "", notification_enabled: true, notification_targets: [] as IssueMember[], issue_managers: [] as IssueMember[], issue_drafters: [] as IssueMember[] });
const watches = ref<AssistantTask[]>([]);
const profiles = ref<BotProfileConfig[]>([]);
// 按机器人各取各的群：合并后的群列表会把别的平台、别的机器人的群也列进来。
const groupsByProfile = ref<Record<string, BotGroupSummary[]>>({});
const groupsLoading = ref(false);
const groupsWarning = ref("");
const loading = ref(false);
const saving = ref(false);
const busyID = ref("");
const editing = ref(false);
const editingTask = ref<AssistantTask | null>(null);
const editorSnapshot = ref("");
const form = ref(emptyForm());

const profileOptions = computed(() => profiles.value.map((profile) => ({ value: profile.id ?? "", label: profile.name || profile.platform || profile.id || "未命名机器人", hint: profile.platform })).filter((option) => option.value));
// 同一个群在 QQ 官方是 group_openid、在 OneBot 是群号，按群授权只认 ID，跨平台得各配一条。
const multiPlatform = computed(() => new Set(profiles.value.map((profile) => profile.platform).filter(Boolean)).size > 1);
// 授权规则只存群号和用户 ID，机器人只用来挑群、认昵称；没选过的按订阅机器人。
function memberProfile(member: IssueMember): string {
  return member.profile_id || form.value.profile_id;
}
function groupOptionsFor(member: IssueMember) {
  return (groupsByProfile.value[memberProfile(member)] ?? []).filter((group) => group.joined).map((group) => ({ value: group.group_id, label: group.group_name || `群 ${group.group_id}`, hint: group.group_name ? group.group_id : undefined }));
}
// 存下来的规则不带机器人，回显时找第一台加入了这个群的机器人，找不到就留空走默认。
function profileForGroup(groupID: string | undefined): string | undefined {
  if (!groupID) return undefined;
  return profiles.value.find((profile) => profile.id && groupsByProfile.value[profile.id]?.some((group) => group.joined && group.group_id === groupID))?.id;
}
async function loadGroups(): Promise<void> {
  groupsLoading.value = true;
  groupsWarning.value = "";
  const next: Record<string, BotGroupSummary[]> = {};
  const failures: string[] = [];
  await Promise.all(profiles.value.filter((profile) => profile.id).map(async (profile) => {
    try {
      next[profile.id as string] = (await listBotGroups(false, profile.id)).groups ?? [];
    } catch {
      failures.push(profile.name || profile.id || "");
    }
  }));
  groupsByProfile.value = next;
  if (failures.length) groupsWarning.value = `${failures.join("、")} 的群列表暂不可用，可手动填写群号`;
  groupsLoading.value = false;
}
// 这一栏区分授权对象：按用户的管理授权允许跨会话读写，写入仍需确认码。
// 按群授权另受群身份要求约束，存储值保持不变。
const accessSubjectOptions = [{ value: "private", label: "按用户" }, { value: "group", label: "按群" }];
// 按群授权要求发言人在群里是什么身份。说的是聊天平台给的身份（群主 / 群管理员 /
// 群成员），和上面那个「管理人员」是两回事：后者是这份名单本身。机器人主人不受此限。
const defaultGroupRole = "all_members";
const groupRoleOptions = [
  { value: "all_members", label: "所有成员" },
  { value: "group_admin", label: "群主 + 群管理员" },
  { value: "group_owner", label: "仅群主" }
];
const starModeOptions = [{ value: "growth", label: "累计增长" }, { value: "milestone", label: "自定义里程碑" }];
function toggleEvent<T extends string>(list: T[], value: T): void {
  const index = list.indexOf(value);
  if (index >= 0) list.splice(index, 1);
  else list.push(value);
}

async function load(): Promise<void> {
  loading.value = true;
  try {
    const [tasks, config] = await Promise.all([getAssistantTasks(), getBotProfileConfig()]);
    watches.value = tasks.items.filter((task) => task.kind === "repository_watch");
    profiles.value = (config.profiles?.length ? config.profiles : [config]);
    void loadGroups();
    if (!form.value.profile_id) form.value.profile_id = props.defaultProfileId || profiles.value[0]?.id || "";
  } catch (error) {
    toastError(error instanceof Error ? error.message : "仓库订阅加载失败");
  } finally {
    loading.value = false;
  }
}

function startCreate(): void {
  const profileID = props.defaultProfileId || form.value.profile_id || profiles.value[0]?.id || "";
  form.value = { ...emptyForm(), profile_id: profileID };
  editingTask.value = null;
  editing.value = true;
  markEditorClean();
}

// 编辑器里的改动只存在于本地表单，关掉就没了；用打开时的快照判断有没有未保存内容。
function markEditorClean(): void {
  editorSnapshot.value = JSON.stringify(form.value);
}

function editorDirty(): boolean {
  return editing.value && JSON.stringify(form.value) !== editorSnapshot.value;
}

async function confirmDiscardEditor(): Promise<boolean> {
  if (!editorDirty()) return true;
  return askConfirm({
    title: "放弃未保存的仓库配置？",
    message: "这个仓库的通知对象和监控设置还没保存，关闭后会丢失。",
    confirmLabel: "放弃改动",
    danger: true,
  });
}

// 外层设置弹窗关闭时要把这里的未保存状态算进去，否则从弹窗右上角关掉会静默丢掉编辑器内容；
// 外层「保存」也要能把正在编辑的仓库一起提交，否则点了保存订阅却没落库。
defineExpose({ hasUnsavedChanges: editorDirty, saveEditor });

// 凭据下拉：留空表示沿用公共 Token，与后端「未绑定就回落」的行为一致。
const credentialOptions = computed(() => [
  { value: "", label: "使用公共 Token" },
  ...(props.credentials ?? []).map((item) => ({
    value: item.id,
    label: item.auth === "gh" ? `${item.name || item.id}（gh CLI）` : item.name || item.id
  }))
]);

const selectedCredential = computed({
  get(): string {
    const target = repositoryKey(form.value.repository ?? "").toLowerCase();
    if (!target) return "";
    return props.repositoryCredentials?.[target] ?? "";
  },
  set(value: string) {
    const target = repositoryKey(form.value.repository ?? "").toLowerCase();
    if (!target) return;
    const next = { ...(props.repositoryCredentials ?? {}) };
    if (value) next[target] = value;
    else delete next[target];
    emit("update:repository-credentials", next);
  }
});

function repositoryKey(value: string): string {
  return splitAccessEntry(value).repository;
}

// 按群授权的仓库后面可以跟 #group_admin 这样的身份要求。比较仓库时要先摘掉它，
// 否则同一个仓库带不带后缀会被当成两条。
function splitAccessEntry(value: string): { repository: string; role: string } {
  const [rawRepository, rawRole = ""] = String(value ?? "").split("#");
  const repository = rawRepository.trim().replace(/^https?:\/\/(www\.)?github\.com\//i, "").replace(/\.git\/?$/i, "").replace(/\/$/, "");
  const role = rawRole.trim().toLowerCase();
  return { repository, role: groupRoleOptions.some((option) => option.value === role) ? role : defaultGroupRole };
}

function parseAccessRules(value: string | undefined): Array<{ id: string; repositories: string[] }> {
  return String(value ?? "").split(/[;；\n\r]/).map((line) => line.trim()).filter(Boolean).map((line) => {
    const separator = line.indexOf("=");
    return {
      id: (separator >= 0 ? line.slice(0, separator) : line).trim(),
      repositories: (separator >= 0 ? line.slice(separator + 1) : "").split(/[,，]/).map((item) => item.trim()).filter(Boolean)
    };
  }).filter((rule) => rule.id);
}

type AccessEntry = { id: string; role: string };

function accessEntriesFor(value: string | undefined, repository: string): AccessEntry[] {
  const target = repositoryKey(repository).toLowerCase();
  if (!target) return [];
  const entries = new Map<string, string>();
  for (const rule of parseAccessRules(value)) {
    for (const item of rule.repositories) {
      const parsed = splitAccessEntry(item);
      if (parsed.repository.toLowerCase() === target && !entries.has(rule.id)) entries.set(rule.id, parsed.role);
    }
  }
  return [...entries.entries()].map(([id, role]) => ({ id, role }));
}

function mergeRepositoryAccess(original: string | undefined, repository: string, entries: AccessEntry[]): string {
  const target = repositoryKey(repository);
  const targetLower = target.toLowerCase();
  const merged = new Map<string, string[]>();
  for (const rule of parseAccessRules(original)) {
    const kept = (merged.get(rule.id) ?? []).concat(rule.repositories.filter((item) => repositoryKey(item).toLowerCase() !== targetLower));
    merged.set(rule.id, [...new Set(kept)]);
  }
  for (const entry of entries) {
    const repositories = merged.get(entry.id) ?? [];
    // 「所有成员」是不写后缀的老写法，保持原样，免得给每条配置都加上噪音。
    if (!repositories.some((item) => repositoryKey(item).toLowerCase() === targetLower)) {
      repositories.push(entry.role && entry.role !== defaultGroupRole ? `${target}#${entry.role}` : target);
    }
    merged.set(entry.id, repositories);
  }
  return [...merged.entries()].filter(([, repositories]) => repositories.length).map(([id, repositories]) => `${id} = ${repositories.join(", ")}`).join("\n");
}

function issueMemberEntries(members: IssueMember[], destination: "private" | "group"): AccessEntry[] {
  const entries = new Map<string, string>();
  for (const member of members.filter((item) => item.destination === destination)) {
    const id = (destination === "group" ? member.group_id : member.user_id)?.trim() ?? "";
    // 按用户授权没有群身份可言，后缀一律不写。
    if (id && !entries.has(id)) entries.set(id, destination === "group" ? member.role || defaultGroupRole : defaultGroupRole);
  }
  return [...entries.entries()].map(([id, role]) => ({ id, role }));
}

function issueMembersFrom(userValue: string | undefined, groupValue: string | undefined, repository: string): IssueMember[] {
  return [
    ...accessEntriesFor(userValue, repository).map((entry) => ({ destination: "private" as const, user_id: entry.id })),
    ...accessEntriesFor(groupValue, repository).map((entry) => ({ destination: "group" as const, group_id: entry.id, role: entry.role, profile_id: profileForGroup(entry.id) }))
  ];
}

function repositoryIssueEnabled(repository: string | undefined): boolean {
  const target = repositoryKey(repository ?? "").toLowerCase();
  return Boolean(target) && props.issueEnabledRepositories?.some((item) => repositoryKey(item).toLowerCase() === target) === true;
}

function issueFactLabel(task: AssistantTask): string {
  const repository = task.repository ?? "";
  if (!repositoryIssueEnabled(repository)) return "Issue 关闭";
  const managers = issueMembersFrom(props.managerUserAccess || props.userAccess, props.managerGroupAccess, repository).length;
  const drafters = issueMembersFrom(props.draftUserAccess, props.draftGroupAccess || props.groupAccess, repository).length;
  return `Issue 管理 ${managers} · 草稿 ${drafters}`;
}

function startEdit(task: AssistantTask): void {
  editingTask.value = task;
  const repository = task.repository ?? "";
  const legacyTarget = task.group_id ? [{ profile_id: task.profile_id, destination: "group" as const, group_id: task.group_id }] : task.user_id ? [{ profile_id: task.profile_id, destination: "private" as const, user_id: task.user_id }] : [];
  form.value = { blocked_users_text: (task.blocked_users ?? []).join(", "), repository, branch: task.repository_branch ?? "", display_name: task.repository_display_name ?? "", mask: task.repository_mask || "auto", interval_seconds: task.interval_seconds || defaultIntervalSeconds.value, watch_commits: task.watch_commits === true, watch_pull_requests: task.watch_pull_requests === true, watch_issues: task.watch_issues === true, watch_releases: task.watch_releases === true, watch_stars: task.watch_stars === true, pull_request_events: [...(task.watch_pull_request_events ?? allPullEventKinds())], issue_events: [...(task.watch_issue_events ?? allIssueEventKinds())], release_kinds: [...(task.watch_release_kinds ?? allReleaseKinds())], star_notify_mode: task.star_notify_mode || "growth", star_notify_threshold: task.star_notify_threshold || 1, star_milestones_text: (task.star_notify_milestones ?? []).join(", "), issue_enabled: repositoryIssueEnabled(repository), profile_id: task.profile_id ?? "", notification_enabled: task.notification_enabled !== false, notification_targets: (task.notification_targets?.length ? task.notification_targets.map((target) => ({ profile_id: target.profile_id || task.profile_id, destination: target.destination, group_id: target.group_id, user_id: target.user_id })) : legacyTarget), issue_managers: issueMembersFrom(props.managerUserAccess || props.userAccess, props.managerGroupAccess, repository), issue_drafters: issueMembersFrom(props.draftUserAccess, props.draftGroupAccess || props.groupAccess, repository) };
  editing.value = true;
  markEditorClean();
}

async function stopEditing(): Promise<void> {
  if (saving.value) return;
  if (!(await confirmDiscardEditor())) return;
  editing.value = false;
  editingTask.value = null;
  editorSnapshot.value = "";
}

async function saveEditor(): Promise<boolean> {
	if (form.value.notification_enabled && form.value.notification_targets[0]?.profile_id) form.value.profile_id = form.value.notification_targets[0].profile_id;
  if (!form.value.repository) return rejectEditor("请填写 GitHub 仓库");
  if (form.value.interval_seconds < minimumIntervalSeconds) return rejectEditor("检查周期不能低于 30 秒");
  if (form.value.interval_seconds > maximumIntervalSeconds) return rejectEditor("检查周期不能超过 365 天");
  const starMilestones = parseStarMilestones(form.value.star_milestones_text);
  if (form.value.watch_stars && form.value.star_notify_mode === "milestone" && !starMilestones.length) return rejectEditor("里程碑模式至少填写一个有效 Star 数");
  if (!form.value.profile_id) return rejectEditor("请选择发送机器人");
  if (form.value.notification_enabled && (!form.value.notification_targets.length || form.value.notification_targets.some(target => !target.profile_id || !(target.destination === "group" ? target.group_id : target.user_id)))) return rejectEditor("请至少添加一个通知对象");
  const managerUserIDs = issueMemberEntries(form.value.issue_managers, "private");
  const managerGroupIDs = issueMemberEntries(form.value.issue_managers, "group");
  const drafterUserIDs = issueMemberEntries(form.value.issue_drafters, "private");
  const drafterGroupIDs = issueMemberEntries(form.value.issue_drafters, "group");
  if (form.value.issue_enabled && !managerUserIDs.length && !managerGroupIDs.length) return rejectEditor("开启 Issue 管理后，请至少添加一名管理人员");
  if (saving.value) return false;
  saving.value = true;
  try {
    const common = { blocked_users: githubUserLogins(form.value.blocked_users_text), repository: form.value.repository, branch: form.value.branch, repository_display_name: form.value.display_name, repository_mask: form.value.mask, interval_seconds: form.value.interval_seconds, watch_commits: form.value.watch_commits, watch_pull_requests: form.value.watch_pull_requests, watch_issues: form.value.watch_issues, watch_releases: form.value.watch_releases, watch_stars: form.value.watch_stars, watch_pull_request_events: [...form.value.pull_request_events], watch_issue_events: [...form.value.issue_events], watch_release_kinds: [...form.value.release_kinds], star_notify_mode: form.value.star_notify_mode, star_notify_threshold: form.value.star_notify_threshold, star_notify_milestones: starMilestones };
    const delivery = { profile_id: form.value.profile_id, notification_enabled: form.value.notification_enabled, notification_targets: form.value.notification_enabled ? form.value.notification_targets : [] };
    const repository = repositoryKey(form.value.repository);
    const enabledRepositories = [...(props.issueEnabledRepositories ?? [])].filter((item) => repositoryKey(item).toLowerCase() !== repository.toLowerCase());
    if (form.value.issue_enabled && repository) enabledRepositories.push(repository);
    // 所有授权字段先 emit 回父组件表单，再由 prepareAccess 一并落库。
    emit("update:issue-enabled-repositories", enabledRepositories);
    const scopedManagerUsers = form.value.issue_enabled ? managerUserIDs : [];
    const scopedManagerGroups = form.value.issue_enabled ? managerGroupIDs : [];
    const scopedDrafterUsers = form.value.issue_enabled ? drafterUserIDs : [];
    const scopedDrafterGroups = form.value.issue_enabled ? drafterGroupIDs : [];
    const managerUserAccess = mergeRepositoryAccess(props.managerUserAccess || props.userAccess, repository, scopedManagerUsers);
    const draftGroupAccess = mergeRepositoryAccess(props.draftGroupAccess || props.groupAccess, repository, scopedDrafterGroups);
    emit("update:manager-user-access", managerUserAccess);
    emit("update:manager-group-access", mergeRepositoryAccess(props.managerGroupAccess, repository, scopedManagerGroups));
    emit("update:draft-user-access", mergeRepositoryAccess(props.draftUserAccess, repository, scopedDrafterUsers));
    emit("update:draft-group-access", draftGroupAccess);
    // 旧字段与新字段保持同一份内容，后端在新字段为空时才回退旧字段。
    emit("update:user-access", managerUserAccess);
    emit("update:group-access", draftGroupAccess);
    await props.prepareAccess?.();
    if (editingTask.value) await updateRepositoryWatch(editingTask.value.id, { ...common, ...delivery });
    else await createRepositoryWatch({ ...common, ...delivery });
    toastSuccess(editingTask.value ? "仓库订阅已更新" : "仓库订阅已创建，当前状态已作为基线");
    editing.value = false;
    editingTask.value = null;
    await load();
    return true;
  } catch (error) {
    toastError(error instanceof Error ? error.message : "仓库订阅保存失败");
    return false;
  } finally {
    saving.value = false;
  }
}

function rejectEditor(message: string): false {
  toastError(message);
  return false;
}


async function runNow(task: AssistantTask): Promise<void> {
  busyID.value = task.id;
  try { await runRepositoryWatch(task.id); toastSuccess("已安排立即检查，几秒后刷新可见结果"); await load(); }
  catch (error) { toastError(error instanceof Error ? error.message : "立即检查失败"); }
  finally { busyID.value = ""; }
}

async function cancel(task: AssistantTask): Promise<void> {
  if (!await askConfirm({ title: "取消仓库订阅", message: `停止监控 ${task.repository || task.id}？`, confirmLabel: "取消订阅", danger: true })) return;
  busyID.value = task.id;
  try { await cancelRepositoryWatch(task.id); toastSuccess("仓库订阅已取消"); await load(); }
  catch (error) { toastError(error instanceof Error ? error.message : "取消失败"); }
  finally { busyID.value = ""; }
}

async function remove(task: AssistantTask): Promise<void> {
  if (!await askConfirm({ title: "删除仓库订阅", message: `永久删除 ${task.repository || task.id} 的订阅记录？`, confirmLabel: "删除", danger: true })) return;
  busyID.value = task.id;
  try { await deleteRepositoryWatch(task.id); toastSuccess("仓库订阅已删除"); await load(); }
  catch (error) { toastError(error instanceof Error ? error.message : "删除失败"); }
  finally { busyID.value = ""; }
}

function statusLabel(value: AssistantTaskStatus): string { return { active: "运行中", retrying: "重试中", paused: "已暂停", used: "已执行", cancelled: "已取消", expired: "已到期" }[value] ?? value; }
function statusTone(value: AssistantTaskStatus): string { return value === "active" ? "ok" : value === "retrying" ? "warn" : value === "cancelled" ? "err" : ""; }
function watchScopeLabel(task: AssistantTask): string { return [task.watch_commits ? "Commit" : "", task.watch_pull_requests ? "PR" : "", task.watch_issues ? "Issue" : "", task.watch_releases ? "Release" : "", task.watch_stars ? "Star" : ""].filter(Boolean).join(" + ") || "不推送动态"; }
function parseStarMilestones(value: string): number[] { return [...new Set(value.split(/[\s,，;；]+/).map(Number).filter((item) => Number.isInteger(item) && item >= 1 && item <= 1000000))].sort((a, b) => a - b); }
function formatInterval(seconds: number): string { return seconds % 86400 === 0 ? `${seconds / 86400} 天` : seconds % 3600 === 0 ? `${seconds / 3600} 小时` : seconds % 60 === 0 ? `${seconds / 60} 分钟` : `${seconds} 秒`; }

watch(() => props.tokenConfigured, (configured, previous) => {
  const previousDefault = previous ? authenticatedIntervalSeconds : anonymousIntervalSeconds;
  const nextDefault = configured ? authenticatedIntervalSeconds : anonymousIntervalSeconds;
  if (!editingTask.value && form.value.interval_seconds === previousDefault) {
    form.value.interval_seconds = nextDefault;
    return;
  }
});

onMounted(() => void load());
</script>
