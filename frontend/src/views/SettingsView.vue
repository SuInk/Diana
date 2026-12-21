<!-- Copyright (c) 2025-now SuInk.
     Licensed under the Limited Redistribution License in the repository root. -->

<template>
  <div>
    <header class="view-header">
      <div class="view-title">
        <p>控制台自身的配置。机器人怎么说话、回不回复，在「机器人」页里改。</p>
      </div>
    </header>

    <!-- 左侧分类菜单 + 右侧内容：和 anime-rss 的设置页同一套交互——分区收进
         侧栏分组，正文一次只显示选中的一项，长页不用来回滚。 -->
    <div class="settings-layout">
      <aside class="settings-side">
        <AppSelect
          class="settings-page-picker"
          aria-label="设置分类"
          :model-value="activePage"
          :options="settingsOptions"
          @update:model-value="(value) => { activePage = value as SettingsPageKey; }"
        />
        <nav class="settings-side-nav" aria-label="设置分类">
          <div v-for="group in settingsGroups" :key="group.label" class="settings-side-group" role="group" :aria-label="group.label">
            <span class="settings-side-group-label">{{ group.label }}</span>
            <button
              v-for="page in group.pages"
              :key="page.key"
              type="button"
              class="settings-side-link"
              :class="{ 'settings-side-link-active': activePage === page.key }"
              :aria-current="activePage === page.key ? 'page' : undefined"
              @click="activePage = page.key"
            >
              <component :is="page.icon" :size="15" aria-hidden="true" />
              {{ page.label }}
            </button>
          </div>
        </nav>
      </aside>

      <div class="settings-content">
        <!-- 标题左侧菜单的选中项已经说了一遍，这里只留说明。 -->
        <header class="settings-page-head">
          <p class="settings-page-desc">{{ activePageMeta.hint }}</p>
        </header>

      <TrustedLoginSettings v-if="activePage === 'app-login'" />
      <DesktopControlSettings v-if="activePage === 'desktop'" />
      <RuntimeConfigSettings v-if="activePage === 'runtime'" />
      <DataBackupSettings v-show="activePage === 'backup'" :active="activePage === 'backup'" :restarting="restarting" @restart="doRestart" />
      <NetworkProxySettings v-if="activePage === 'network'" />
      <div v-show="activePage === 'security'" class="settings-section-body">
        <section class="card">
          <div class="card-header">
            <SkeletonBlock v-if="authLoading" width="120px" height="21px" />
            <span v-else class="badge" :class="authRequired ? 'ok' : 'warn'">{{ authRequired ? "已开启密码保护" : "未设置密码" }}</span>
          </div>
          <div v-if="authLoading" class="card-body"><LoadingSkeleton kind="form" :count="3" label="正在加载访问安全设置" /></div>
          <div v-else class="card-body form-grid">
            <p v-if="!authRequired" class="muted field wide" style="margin: 0; font-size: 13px">
              当前控制台无需登录即可访问。部署在公网或局域网前，请务必设置管理密码。
            </p>
            <div class="field">
              <label for="sec-username">管理账号</label>
              <input id="sec-username" v-model="username" class="input" placeholder="留空则沿用当前账号" autocomplete="username" />
            </div>
            <div class="field">
              <label for="sec-new">{{ authRequired ? "新密码（至少 8 位）" : "设置管理密码（至少 8 位）" }}</label>
              <div class="password-field">
                <input
                  id="sec-new"
                  v-model="newPassword"
                  class="input"
                  :type="showNewPassword ? 'text' : 'password'"
                  autocomplete="new-password"
                />
                <button
                  class="password-toggle"
                  type="button"
                  :aria-label="showNewPassword ? '隐藏新密码' : '显示新密码'"
                  @click="showNewPassword = !showNewPassword"
                >
                  <EyeOff v-if="showNewPassword" :size="16" aria-hidden="true" />
                  <Eye v-else :size="16" aria-hidden="true" />
                </button>
              </div>
            </div>
            <div class="field wide cluster" style="gap: 8px">
              <button class="btn primary" type="button" :disabled="savingPassword || username.length === 0 || newPassword.length === 0" @click="saveCredentials">
                <KeyRound :size="15" aria-hidden="true" />
                {{ savingPassword ? "保存中…" : authRequired ? "更新账号与密码" : "开启密码保护" }}
              </button>
            </div>
          </div>
        </section>
      </div>

      <div v-show="activePage === 'sessions'" class="settings-section-body">
          <!-- 登录会话 -->
          <section v-if="authRequired || authLoading" class="card">
          <div class="card-body stack">
            <LoadingSkeleton v-if="sessionsLoading && sessions.length === 0" kind="sessions" :count="2" label="正在加载登录会话" />
            <p v-else-if="sessions.length === 0" class="muted" style="margin: 0; font-size: 13px">当前没有活跃会话。</p>
            <ul v-else class="session-list">
              <li v-for="session in sessions" :key="session.id" class="session-item">
                <div class="session-main">
                  <span class="session-name">
                    {{ session.device_name || "未知设备" }}
                    <span v-if="session.current" class="badge ok">当前设备</span>
                  </span>
                  <span class="session-meta">
                    {{ session.ip_address || "IP 未知" }} · 最后活跃 {{ formatTime(session.last_seen_at) }}
                  </span>
                  <span v-if="session.user_agent" class="session-agent">{{ session.user_agent }}</span>
                </div>
                <button
                  class="btn small danger"
                  type="button"
                  :disabled="revokingID !== ''"
                  @click="revokeSession(session)"
                >
                  <LogOut :size="14" aria-hidden="true" />
                  {{ revokingID === session.id ? "处理中…" : session.current ? "退出本机" : "踢下线" }}
                </button>
              </li>
            </ul>
            <div class="cluster" style="gap: 8px">
              <button class="btn" type="button" :disabled="sessionsLoading" @click="loadSessions">
                <RefreshCw :size="14" aria-hidden="true" />
                刷新
              </button>
              <button class="btn danger" type="button" :disabled="revokingID !== '' || otherSessionCount === 0" @click="revokeOthers">
                <LogOut :size="14" aria-hidden="true" />
                登出其他 {{ otherSessionCount }} 个设备
              </button>
            </div>
          </div>
        </section>

      </div>

      <div v-show="activePage === 'storage'" class="settings-section-body">
        <section class="card">
          <div class="card-header" style="justify-content: flex-end">
            <button class="btn small ghost" type="button" :disabled="storageLoading" title="重新统计存储占用" aria-label="重新统计存储占用" @click="loadStorageUsage">
              <RefreshCw :size="14" aria-hidden="true" />
            </button>
          </div>
          <div class="card-body">
            <p v-if="storageError" class="error" role="alert">{{ storageError }}</p>
            <!-- 首次统计还没出结果：照真实版面排环形图、图例和分类条。三项磁盘图例的名字
                 是固定的，照写；只有大小和占比在闪，结果到了不挪位置。 -->
            <div v-if="!storage || (storage.scanning && !storage.scanned_at && storage.diana_bytes === 0)" role="status" aria-label="正在统计存储占用" aria-busy="true">
              <div class="storage-overview" aria-hidden="true">
                <div class="storage-donut-skeleton"><span class="skeleton" /></div>
                <ul class="storage-legend">
                  <li v-for="label in ['Diana 数据目录', '其它程序与系统', '可用空间']" :key="label" class="storage-legend-row">
                    <span class="storage-legend-dot skeleton"></span>
                    <span class="storage-legend-label">{{ label }}</span>
                    <span class="storage-legend-size"><span class="skeleton skeleton-text">00.0 GB</span></span>
                    <span class="storage-legend-percent muted"><span class="skeleton skeleton-text">00.0%</span></span>
                  </li>
                </ul>
              </div>
              <div class="storage-breakdown" aria-hidden="true">
                <div class="storage-breakdown-head">
                  <h3>数据目录里是什么</h3>
                  <span class="muted"><span class="skeleton skeleton-text">000 MB · 0,000 个文件</span></span>
                </div>
                <div class="storage-bar"><span class="skeleton" style="flex: 1; border-radius: 0"></span></div>
                <ul class="storage-legend storage-legend-wide">
                  <li v-for="n in 6" :key="n" class="storage-legend-row">
                    <span class="storage-legend-dot skeleton"></span>
                    <span class="storage-legend-label"><span class="skeleton skeleton-text">分类名称</span></span>
                    <span class="storage-legend-size"><span class="skeleton skeleton-text">00 MB</span></span>
                    <span class="storage-legend-percent muted"><span class="skeleton skeleton-text">00%</span></span>
                  </li>
                </ul>
              </div>
            </div>
            <template v-else>
              <div class="storage-overview">
                <StorageDonut
                  :segments="diskSegments"
                  :total="diskTotal"
                  :center-value="diskCenterValue"
                  :center-label="diskCenterLabel"
                />
                <ul class="storage-legend">
                  <li v-for="segment in diskSegments" :key="segment.key" class="storage-legend-row">
                    <span class="storage-legend-dot" :style="{ background: segment.color }" aria-hidden="true"></span>
                    <span class="storage-legend-label">{{ segment.label }}</span>
                    <span class="storage-legend-size">{{ formatBytes(segment.bytes) }}</span>
                    <span class="storage-legend-percent muted">{{ storageShareLabel(segment.bytes, diskTotal) }}</span>
                  </li>
                </ul>
              </div>

              <!-- 上面那圈的分母是整块盘，Diana 常常连 1% 都不到；类型拆分换成以
                   数据目录自己为分母的一条，分类才看得见。 -->
              <div class="storage-breakdown">
                <div class="storage-breakdown-head">
                  <h3>数据目录里是什么</h3>
                  <span class="muted">{{ formatBytes(storage.diana_bytes) }} · <BigNumber :value="storage.diana_files" /> 个文件</span>
                </div>
                <div v-if="categorySegments.length > 0" class="storage-bar" role="img" :aria-label="categoryBarLabel">
                  <span
                    v-for="segment in categorySegments"
                    :key="segment.key"
                    class="storage-bar-part"
                    :style="{ background: segment.color, width: storageWidth(segment.bytes, storage.diana_bytes) }"
                    :title="`${segment.label} ${formatBytes(segment.bytes)}`"
                  ></span>
                </div>
                <ul class="storage-legend storage-legend-wide">
                  <li v-for="segment in categorySegments" :key="segment.key" class="storage-legend-row">
                    <span class="storage-legend-dot" :style="{ background: segment.color }" aria-hidden="true"></span>
                    <span class="storage-legend-label">{{ segment.label }}</span>
                    <span class="storage-legend-size">{{ formatBytes(segment.bytes) }}</span>
                    <span class="storage-legend-percent muted">{{ storageShareLabel(segment.bytes, storage.diana_bytes) }}</span>
                  </li>
                </ul>
                <EmptyState v-if="categorySegments.length === 0 && !storage.scanning" title="数据目录还是空的" hint="机器人收到媒体后这里会出现分类占用" />
              </div>

              <!-- 按类型看不出是哪块在涨：同样是图片，工作目录的下载会自动清，历史媒体
                   归保留策略管。按目录再拆一遍，旧后端没有这份数据时整块不显示。 -->
              <div v-if="directoryRows.length > 0" class="storage-breakdown">
                <div class="storage-breakdown-head">
                  <h3>按目录</h3>
                  <div class="cluster"><span class="muted">占比以数据目录为分母</span><button class="btn small ghost" type="button" @click="storageCleanup = 'cache'">清理下载缓存</button></div>
                </div>
                <div class="storage-dir-scroll">
                  <table class="table storage-dir-table">
                    <thead>
                      <tr>
                        <th scope="col">目录</th>
                        <th scope="col" class="storage-dir-num">大小</th>
                        <th scope="col" class="storage-dir-num">占比</th>
                        <th scope="col" class="storage-dir-num">文件数</th>
                        <th scope="col">操作</th>
                      </tr>
                    </thead>
                    <tbody>
                      <tr v-for="directory in directoryRows" :key="directory.key">
                        <td>
                          {{ directory.label }}
                          <code class="mono muted storage-dir-key">{{ directory.key }}</code>
                        </td>
                        <td class="storage-dir-num">{{ formatBytes(directory.bytes) }}</td>
                        <td class="storage-dir-num muted">{{ storageShareLabel(directory.bytes, storage.diana_bytes) }}</td>
                        <td class="storage-dir-num muted"><BigNumber :value="directory.files" /></td>
                        <td>
                          <button v-if="directory.key === 'history-media'" class="btn small ghost" type="button" @click="storageCleanup = 'history'">清理原件</button>
                          <button v-else-if="directory.key === 'download-cache'" class="btn small ghost" type="button" @click="storageCleanup = 'cache'">清理缓存</button>
                          <button v-else-if="directory.key === '.diana-updates'" class="btn small ghost danger" type="button" :disabled="storageBackupsBusy" @click="clearUpdateBackups">{{ storageBackupsBusy ? '清理中…' : '清理备份' }}</button>
                          <button v-else-if="directory.key === 'workspace/.trash'" class="btn small ghost danger" type="button" :disabled="storageTrashBusy" @click="clearStorageTrash">{{ storageTrashBusy ? '清理中…' : '清空回收站' }}</button>
                          <button v-else-if="directory.key.startsWith('workspace/')" class="btn small ghost" type="button" @click="navigate('workspace')">管理文件</button>
                          <span v-else class="muted">—</span>
                        </td>
                      </tr>
                    </tbody>
                  </table>
                </div>
              </div>

              <p v-if="storage.disk_unavailable" class="hint">
                读不到磁盘容量（{{ storage.disk_unavailable }}），上面那圈只按数据目录的分类画。
              </p>
              <p class="hint">
                数据目录 <code class="mono">{{ storage.path }}</code>。
                <template v-if="storageRefreshAfter">清理请求已完成，正在等待更新后的占用统计（最多约一分钟）。</template>
                <template v-else-if="storage.scanning">正在重新统计，稍后自动刷新。</template>
                <template v-else-if="storage.scanned_at">统计于 {{ formatTime(storage.scanned_at) }}。</template>
                可以在上表直接清理历史原件、下载缓存和回收站。工作目录可进入文件页按需删除；数据库、备份及浏览器登录数据不支持在这里整目录删除。
              </p>
            </template>
          </div>
        </section>
      </div>

      <div v-show="activePage === 'cache'" class="settings-section-body">
        <section class="download-cache-settings">
          <div class="card-header" style="justify-content: flex-end">
            <button class="btn small ghost" type="button" :disabled="cacheLoading || cacheSaving" title="刷新缓存设置" aria-label="刷新缓存设置" @click="loadCachePolicy">
              <RefreshCw :size="14" aria-hidden="true" />
            </button>
          </div>
          <form class="card-body" @submit.prevent="saveCachePolicy">
            <div v-if="cacheLoading && !cachePolicy" class="cache-policy-fields form-grid" role="status" aria-label="正在加载缓存设置">
              <div v-for="n in 2" :key="n" class="field"><SkeletonBlock width="90px" height="20px" /><SkeletonBlock height="37px" /></div>
              <div class="field wide"><SkeletonBlock width="150px" height="22px" /></div>
              <div class="field wide"><SkeletonBlock width="140px" height="38px" /></div>
            </div>
            <p v-if="cacheError" class="error" role="alert">{{ cacheError }}</p>
            <fieldset v-if="!cacheLoading || cachePolicy" class="cache-policy-fields form-grid" :disabled="cacheLoading || cacheSaving || !cachePolicy">
              <div class="field">
                <label for="cache-cleanup-mode">清理策略</label>
                <AppSelect id="cache-cleanup-mode" :model-value="cacheMode" :options="cacheModeOptions" :disabled="cacheLoading || cacheSaving || !cachePolicy" @update:model-value="(value) => { cacheMode = value as CacheMode; }" />
              </div>
              <div v-if="cacheMode === 'days'" class="field">
                <label for="cache-retention-days">闲置保留天数</label>
                <input id="cache-retention-days" v-model.number="cacheDays" class="input" type="number" min="1" max="36500" step="1" required />
              </div>
              <div v-if="cacheMode === 'days'" class="field wide">
                <label class="cache-capacity-toggle">
                  <input v-model="cacheLimitEnabled" type="checkbox" />
                  同时限制缓存容量
                </label>
              </div>
              <div v-if="cacheMode === 'capacity' || (cacheMode === 'days' && cacheLimitEnabled)" class="field">
                <label for="cache-max-mb">容量上限</label>
                <CapacityInput id="cache-max-mb" v-model="cacheMaxMB" :min="1" :disabled="cacheSaving" />
              </div>
              <div class="field wide">
                <button class="btn primary" type="submit" :disabled="!cacheDraftValid || !cacheDirty">
                  <Save :size="15" aria-hidden="true" />
                  {{ cacheSaving ? "保存中…" : "保存缓存设置" }}
                </button>
              </div>
            </fieldset>
          </form>
        </section>
      </div>

      <div v-show="activePage === 'media'" class="settings-section-body">
        <section class="download-cache-settings">
          <div class="card-header"><h2>历史媒体原件</h2><button class="btn small ghost" type="button" :disabled="historyMediaLoading || historyMediaSaving" @click="loadHistoryMediaPolicy"><RefreshCw :size="14" /></button></div>
          <form class="card-body form-grid" @submit.prevent="saveHistoryMedia">
            <p v-if="historyMediaError" class="error field wide">{{ historyMediaError }}</p>
            <div class="field"><label for="history-media-days">保留天数</label><input id="history-media-days" v-model.number="historyMediaDays" class="input" type="number" min="-1" max="36500" /><span class="hint">-1 表示不按时间删除。</span></div>
            <div class="field"><label for="history-media-max">容量上限</label><CapacityInput id="history-media-max" v-model="historyMediaMaxMB" :disabled="historyMediaSaving" /><span class="hint">0 表示不限制容量。</span></div>
            <p class="hint field wide">清理只删除图片、视频、音频、PDF 等历史原件；聊天文字、媒体类型和已有摘要保留。删除后历史记录会显示原件不可用。</p>
            <div class="field wide"><button class="btn primary" type="submit" :disabled="historyMediaLoading || historyMediaSaving || !historyMediaValid"><Save :size="15" />{{ historyMediaSaving ? "清理中…" : "保存并立即清理" }}</button></div>
          </form>
        </section>
      </div>

      <div v-show="activePage === 'update'" class="settings-section-body">
        <!-- 系统更新：标题和说明在正文页头已经有一份，卡片头只留状态徽标和刷新。 -->
        <section class="card">
          <div class="card-header" style="justify-content: space-between">
            <SkeletonBlock v-if="loading && !systemVersion" width="90px" height="21px" />
            <span v-else class="badge">{{ deploymentMode === "git" ? "源码更新" : deploymentMode === "docker" ? "Docker 镜像更新" : "Release 自更新" }}</span>
            <button class="btn small ghost" type="button" :disabled="loading" title="刷新更新状态" @click="loadUpdates">
              <RefreshCw :size="14" aria-hidden="true" />
            </button>
          </div>
          <div v-if="loading && !systemVersion" class="card-body stack" style="gap: 10px" role="status" aria-label="正在加载更新状态">
            <div class="info-row"><SkeletonBlock width="64px" height="20px" /><SkeletonBlock width="80px" height="20px" /></div>
            <SkeletonBlock width="85%" height="19px" />
            <SkeletonBlock height="38px" />
          </div>
          <div v-else class="card-body stack" style="gap: 10px; font-size: 13px">
            <div class="info-row">
              <span class="muted info-label">当前版本</span>
              <span class="info-value cluster" style="gap: 6px; justify-content: flex-end">
                <span v-if="sourceBuild" class="badge warn">源码构建</span>
                <span v-if="currentVersionLabel" class="mono">{{ currentVersionLabel }}</span>
              </span>
            </div>
            <!-- 检查结果要看得见：不然不管有没有新版本，按钮都是一句「下载最新」。 -->
            <div v-if="systemVersion?.update_supported && updateCheck" class="info-row">
              <span class="muted info-label">最新版本</span>
              <span class="info-value cluster" style="gap: 6px; justify-content: flex-end">
                <span class="badge" :class="updateCheck.update_available ? 'warn' : 'ok'">{{ updateCheck.update_available ? "有新版本" : "已是最新" }}</span>
                <span v-if="latestVersion" class="mono">{{ latestVersion }}</span>
              </span>
            </div>
            <p class="muted" style="font-size: 12.5px; margin: 0">
              {{ deploymentMode === "git" ? "发现新版本时仅显示黄色提示点，确认后才会同步最新稳定 Release。" : deploymentMode === "docker" ? updateCheck?.update_unsupported_reason || (systemVersion?.update_supported ? "更新助手可按当前镜像标签拉取并重建 Diana 容器。" : systemVersion?.update_unsupported_reason || "Docker 更新助手尚未启用。") : "Release 更新先下载并校验；安装并重启必须单独确认，默认不会自动执行。" }}
            </p>

            <template v-if="deploymentMode === 'git' && updateStatus">
              <div class="info-row">
                <span class="muted info-label">分支 / 提交</span>
                <span class="mono info-value">{{ updateStatus.branch || "—" }} · {{ shortCommit }}</span>
              </div>
              <div v-if="updateStatus.dirty" class="badge warn">工作区有未提交修改，更新可能被跳过</div>
            </template>
            <div class="cluster">
              <!-- 检查没成功就不提供下载：不知道最新版是什么的时候，先让它重新检一次。 -->
              <button
                v-if="systemVersion?.update_supported && !updateCheck && !downloadReadyForLatest"
                class="btn primary"
                type="button"
                :disabled="loading"
                @click="loadUpdates"
              >
                <RefreshCw :size="15" aria-hidden="true" />
                {{ loading ? "检查中…" : "检查更新" }}
              </button>
              <button
                v-else-if="systemVersion?.update_supported && updateCheck?.update_supported !== false"
                class="btn primary"
                type="button"
                :disabled="operationRunning || upToDate"
                :title="upToDate ? '已经是最新版本，没有可下载的更新' : undefined"
                @click="runUpdate"
              >
                <RefreshCw v-if="deploymentMode === 'release' && downloadReadyForLatest" :size="15" aria-hidden="true" />
                <Download v-else :size="15" aria-hidden="true" />
                {{ primaryUpdateLabel }}
              </button>
            </div>
            <p v-if="staleDownloadedVersion" class="muted" style="font-size: 12.5px; margin: 0">
              已下载 {{ updateStatus?.downloaded_version }}，但最新版本是 {{ latestVersion }}；下次下载会替换旧安装包。
            </p>
            <div v-if="operationRunning && deploymentMode === 'release'" class="update-progress" role="progressbar" aria-label="Release 下载进度" aria-valuemin="0" aria-valuemax="100" :aria-valuenow="updatePercent">
              <div class="update-progress-label">
                <span>{{ updatePhaseLabel }}</span>
                <strong class="mono">{{ updatePercent }}%</strong>
              </div>
              <div class="update-progress-track"><span :style="{ width: `${updatePercent}%` }"></span></div>
            </div>
            <pre v-if="updateOutput" class="mono update-output" :class="{ error: updateFailed }">{{ updateOutput }}</pre>
          </div>
        </section>

        <!-- Token 只影响查询版本时的 API 限额，装不装都能更新：独立一张卡片，不混进更新操作里。 -->
        <section class="card">
          <div class="card-header"><span class="card-sub">GitHub Token（可选）</span></div>
          <div class="card-body stack" style="gap: 10px; font-size: 13px">
            <label class="update-token-field">
              <input
                v-model="githubToken"
                class="input input-secret-masked"
                type="text"
                v-bind="SECRET_INPUT_ATTRS"
                :placeholder="githubTokenFromEnvironment ? '已由环境变量提供' : githubTokenConfigured ? '已配置，留空保持不变' : '提高版本查询的 API 限额'"
                :disabled="githubTokenFromEnvironment"
              />
            </label>
            <div class="cluster update-token-actions">
              <button class="btn small" type="button" :disabled="savingToken || !githubToken || githubTokenFromEnvironment" @click="persistGitHubToken(false)">保存 Token</button>
              <button v-if="githubTokenConfigured && !githubTokenFromEnvironment" class="btn ghost small" type="button" :disabled="savingToken" @click="persistGitHubToken(true)">清除</button>
            </div>
            <p class="muted" style="font-size: 12.5px; margin: 0">
              匿名查询 GitHub 版本有限额，用得频繁时容易被限流；填一个只读 Token 就够，不填也能正常更新。也可以改用环境变量
              <code>DIANA_GITHUB_TOKEN</code>。
            </p>
          </div>
        </section>

      </div>

      <div v-if="activePage === 'status'" class="stack">
        <!-- 运行状态：版本号只在「系统更新」显示一次，这里放进程的运行期信息和重启。
             重启放在同一张卡的底部动作区：看完跑了多久再决定要不要重启，重启过程
             也直接反映在卡头的状态上。 -->
        <section class="card">
          <div class="card-header" style="justify-content: space-between">
            <h2>服务进程</h2>
            <SkeletonBlock v-if="healthLoading" width="64px" height="21px" />
            <span v-else class="badge" :class="restarting ? 'warn' : health ? 'ok' : 'warn'">
              {{ restarting ? "重启中" : health ? "运行中" : "状态未知" }}
            </span>
          </div>
          <div class="card-body stack" style="gap: 8px; font-size: 13px">
            <div class="info-row">
              <span class="muted info-label">运行时长</span>
              <SkeletonBlock v-if="healthLoading" width="80px" height="18px" />
              <span v-else class="info-value">{{ health ? formatUptime(health.uptime_seconds) : "—" }}</span>
            </div>
            <div class="info-row">
              <span class="muted info-label">启动时间</span>
              <SkeletonBlock v-if="healthLoading" width="140px" height="18px" />
              <span v-else class="mono info-value">{{ health ? formatTime(health.started_at) : "—" }}</span>
            </div>
          </div>
          <div class="card-body restart-action">
            <div class="restart-copy">
              <strong>重启服务</strong>
              <span v-if="restarting" class="muted" role="status">正在等待新进程就绪，已等待 {{ restartElapsed }} 秒，恢复后页面会自动刷新。</span>
              <span v-else class="muted">原地重启当前进程，服务中断几秒，进行中的消息处理会被打断。系统更新下载完成后在这里重启生效。</span>
            </div>
            <button class="btn danger" type="button" :disabled="restarting" @click="doRestart">
              <RotateCw :size="15" :class="{ spin: restarting }" aria-hidden="true" />
              {{ restarting ? "重启中…" : "重启" }}
            </button>
          </div>
        </section>
        <AccessAddresses />
      </div>

      <div v-show="activePage === 'theme'" class="settings-section-body">
        <!-- 主题 -->
        <section class="card">
          <div class="card-body stack">
            <div class="field">
              <label class="switch">
                <input v-model="theme.showLoginLinks" type="checkbox" />
                <span class="track" aria-hidden="true"></span>
                <span>显示登录页项目链接</span>
              </label>
              <p class="hint">在登录页右上角显示文档、GitHub 和版本下载入口。关闭后隐藏，仅对当前浏览器生效。</p>
            </div>
            <div class="field">
              <label>主题模式</label>
              <div class="segmented" role="radiogroup" aria-label="主题模式">
                <button type="button" :class="{ active: theme.mode === 'auto' }" @click="theme.mode = 'auto'">跟随系统</button>
                <button type="button" :class="{ active: theme.mode === 'light' }" @click="theme.mode = 'light'">浅色</button>
                <button type="button" :class="{ active: theme.mode === 'dark' }" @click="theme.mode = 'dark'">深色</button>
              </div>
            </div>
            <div class="field">
              <label>主题色</label>
              <div class="accent-swatches">
                <button
                  v-for="option in accentOptions"
                  :key="option.id"
                  type="button"
                  class="accent-swatch"
                  :class="{ selected: theme.accent === option.id }"
                  @click="theme.accent = option.id"
                >
                  <span class="swatch-dot" :style="{ background: option.color }" aria-hidden="true"></span>
                  {{ option.label }}
                </button>
              </div>
            </div>
          </div>
        </section>
      </div>
      </div>
    </div>
  </div>
  <StorageCleanupDialog v-if="storageCleanup" :kind="storageCleanup" @close="storageCleanup = null" @cleaned="afterStorageCleanup" />
</template>

<script setup lang="ts">
import { computed, onActivated, onBeforeUnmount, onMounted, ref, watch } from "vue";
import BigNumber from "../components/BigNumber.vue";
import AppSelect, { type AppSelectOption } from "../components/AppSelect.vue";
import TrustedLoginSettings from "../components/TrustedLoginSettings.vue";
import AccessAddresses from "../components/AccessAddresses.vue";
import RuntimeConfigSettings from "../components/RuntimeConfigSettings.vue";
import NetworkProxySettings from "../components/NetworkProxySettings.vue";
import DesktopControlSettings from "../components/DesktopControlSettings.vue";
import EmptyState from "../components/EmptyState.vue";
import LoadingSkeleton from "../components/LoadingSkeleton.vue";
import SkeletonBlock from "../components/SkeletonBlock.vue";
import CapacityInput from "../components/CapacityInput.vue";
import StorageCleanupDialog from "../components/StorageCleanupDialog.vue";
import { navigate, viewQuery } from "../router";
import DataBackupSettings from "../components/DataBackupSettings.vue";
import StorageDonut from "../components/StorageDonut.vue";
import { Activity, ArchiveRestore, Download, Eye, EyeOff, Globe, HardDriveDownload, Images, KeyRound, LogOut, MonitorCog, MonitorSmartphone, SlidersHorizontal, Palette, PieChart, RefreshCw, RotateCw, Save, ShieldCheck } from "@lucide/vue";
import {
  changeCredentials,
  getAuthStatus,
  listAuthSessions,
  revokeAuthSession,
  revokeOtherAuthSessions,
  getHealth,
  checkForUpdate,
  getSystemVersion,
  getUpdateGitHubToken,
  getUpdateStatus,
  saveUpdateGitHubToken,
	installDownloadedSystemUpdate,
	downloadSystemUpdate,
  pullFromGitHub,
  restartSystem,
  getMediaCachePolicy,
  saveMediaCachePolicy,
  getStorageUsage,
  cleanupUpdateBackups,
  emptyWorkspaceTrash,
  type StorageUsage,
  type MediaCachePolicy,
  getHistoryMediaPolicy,
  saveHistoryMediaPolicy,
  type HistoryMediaPolicy,
  type AuthSession,
  type HealthResponse,
  type SystemVersion,
  type UpdateCheckResponse,
  type UpdateStatus
} from "../api";
import { askConfirm } from "../lib/confirm";
import { accentOptions, theme } from "../lib/theme";
import { formatBytes, formatTime, formatUptime } from "../lib/format";
import { storageCategorySegments, storageDirectories, storageDiskSegments, storageDiskTotal, storageShareLabel, storageWidth } from "../lib/storage-usage";
import { toastError, toastSuccess } from "../lib/toast";
import { SECRET_INPUT_ATTRS } from "../lib/secret-input";

// 侧栏与窄屏下拉菜单共用分组，页面键也用于 ?page= 深链接。
const settingsGroups = [
  {
    label: "控制台",
    pages: [
      { key: "theme", label: "界面主题", hint: "只存在你当前这个浏览器里，不会同步到其它设备，也不影响别的登录用户。", icon: Palette },
      { key: "security", label: "访问安全", hint: "管理控制台登录账号和密码。", icon: ShieldCheck },
      { key: "sessions", label: "登录会话", hint: "机器人发来异常登录提醒时，在这里把对应设备踢下线。", icon: MonitorSmartphone }
    ]
  },
  {
    label: "应用权限",
    pages: [
      { key: "app-login", label: "第三方授权", hint: "管理通过 Diana 私聊确认身份的受信应用。", icon: KeyRound },
      { key: "desktop", label: "桌面控制", hint: "连接本机 macOS 桌面，管理操作权限与电脑任务。", icon: MonitorCog }
    ]
  },
  {
    label: "数据与存储",
    pages: [
      { key: "storage", label: "存储空间", hint: "这台机器的磁盘还剩多少，以及 Diana 的数据目录被哪类文件占掉了。", icon: PieChart },
      { key: "backup", label: "备份与恢复", hint: "导出整套数据，或从 Diana 备份恢复到这台设备。恢复会替换现有数据。", icon: ArchiveRestore },
      { key: "media", label: "媒体与文件", hint: "设置聊天图片、语音、视频和附件原件的保留天数与容量上限。", icon: Images },
      { key: "cache", label: "下载缓存", hint: "控制下载的媒体缓存按闲置天数或容量清理。", icon: HardDriveDownload }
    ]
  },
  {
    label: "系统与网络",
    pages: [
      { key: "status", label: "运行状态", hint: "查看服务运行时长、启动时间和访问地址，也可以在这里重启服务。", icon: Activity },
      { key: "runtime", label: "启动配置", hint: "修改监听地址、端口和存储路径，查看环境变量和启动参数。", icon: SlidersHorizontal },
      { key: "network", label: "网络代理", hint: "外网请求共用此代理，本机和局域网直连。留空关闭代理。", icon: Globe },
      { key: "update", label: "系统更新", hint: "检查、下载并安装新版本。", icon: Download }
    ]
  }
] as const;

type SettingsPage = (typeof settingsGroups)[number]["pages"][number];
type SettingsPageKey = SettingsPage["key"];
const settingsPages = settingsGroups.flatMap<SettingsPage>((group) => group.pages);
const settingsOptions = settingsGroups.flatMap(({ label: group, pages }) =>
  pages.map(({ key, label }) => ({ group, value: key, label }))
);

// 别的页面可以用 ?page=network 这类地址直接打开某一项，例如插件里的「去设置网络代理」。
function requestedPage(): SettingsPageKey | null {
  const key = viewQuery().get("page");
  return settingsPages.some((page) => page.key === key) ? (key as SettingsPageKey) : null;
}
const activePage = ref<SettingsPageKey>(requestedPage() ?? "theme");
// 设置页留在缓存里时，再次带着 ?page= 进来也要切到那一项。
onActivated(() => {
  const page = requestedPage();
  if (page) activePage.value = page;
});
const activePageMeta = computed(() => settingsPages.find((item) => item.key === activePage.value) ?? settingsPages[0]);

// 存储卡片：后端遍历数据目录不便宜，所以只在真的打开这一页时才请求，
// 并且在它报告「还在扫」的时候自己轮询，不让用户对着空饼图点刷新。
const storage = ref<StorageUsage | null>(null);
const storageLoading = ref(false);
const storageCleanup = ref<'history' | 'cache' | null>(null);
const storageTrashBusy = ref(false);
const storageBackupsBusy = ref(false);
const storageRefreshAfter = ref(0);
async function afterStorageCleanup() {
  storageRefreshAfter.value = Date.now();
  await loadStorageUsage();
  void loadCachePolicy();
  void loadHistoryMediaPolicy();
}
async function clearUpdateBackups() {
  if (storageBackupsBusy.value) return;
  if (!await askConfirm({
    title: '清理自动更新备份',
    message: '删除自动升级前留下的旧版本数据库快照备份（不影响当前正在运行的数据库与配置）。确认当前版本运行正常后即可安全释放空间。',
    confirmLabel: '清理备份',
    danger: true
  })) return;
  storageBackupsBusy.value = true;
  try {
    const result = await cleanupUpdateBackups();
    toastSuccess(`已清理 ${result.deleted_backups} 份更新备份，释放 ${formatBytes(result.deleted_bytes)}`);
    await afterStorageCleanup();
  } catch (e) { toastError(e instanceof Error ? e.message : '清理失败'); }
  finally { storageBackupsBusy.value = false; }
}
async function clearStorageTrash() {
  if (storageTrashBusy.value) return;
  if (!await askConfirm({ title: '清空工作区回收站', message: '永久删除回收站中的所有文件，无法恢复。正在使用的工作区文件不受影响。', confirmLabel: '清空回收站', danger: true })) return;
  storageTrashBusy.value = true;
  try {
    const result = await emptyWorkspaceTrash();
    toastSuccess(`已清理 ${result.deleted_files} 个文件，释放 ${formatBytes(result.deleted_bytes)}`);
    await afterStorageCleanup();
  } catch (e) { toastError(e instanceof Error ? e.message : '清理失败'); }
  finally { storageTrashBusy.value = false; }
}
const storageError = ref("");
let storageRetryTimer: number | undefined;

const diskSegments = computed(() => storageDiskSegments(storage.value));
const categorySegments = computed(() => storageCategorySegments(storage.value));
const diskTotal = computed(() => storageDiskTotal(storage.value));
const directoryRows = computed(() => storageDirectories(storage.value));
const diskCenterValue = computed(() => {
  const usage = storage.value;
  if (!usage) return "—";
  return formatBytes(usage.disk_total_bytes ? usage.disk_free_bytes ?? 0 : usage.diana_bytes);
});
const diskCenterLabel = computed(() => {
  const usage = storage.value;
  if (!usage) return "";
  return usage.disk_total_bytes ? `可用 / 共 ${formatBytes(usage.disk_total_bytes)}` : "数据目录";
});
const categoryBarLabel = computed(
  () => `数据目录占用：${categorySegments.value.map((segment) => `${segment.label} ${formatBytes(segment.bytes)}`).join("，")}`
);

async function loadStorageUsage() {
  storageLoading.value = true;
  storageError.value = "";
  try {
    const usage = await getStorageUsage();
    storage.value = usage;
    if (storageRetryTimer !== undefined) window.clearTimeout(storageRetryTimer);
    if (usage.scanned_at && Date.parse(usage.scanned_at) >= storageRefreshAfter.value) storageRefreshAfter.value = 0;
    if (storageRefreshAfter.value && Date.now() - storageRefreshAfter.value > 90000) {
      storageRefreshAfter.value = 0;
      storageError.value = '清理请求已完成，但占用统计尚未更新，请稍后刷新。';
    }
    if (usage.scanning || storageRefreshAfter.value) {
      storageRetryTimer = window.setTimeout(() => void loadStorageUsage(), 2000);
    }
  } catch (error) {
    storageError.value = error instanceof Error ? error.message : "读取存储占用失败";
  } finally {
    storageLoading.value = false;
  }
}

watch(
  activePage,
  (page) => {
    if (page === "storage" && !storage.value) void loadStorageUsage();
  },
  { immediate: true }
);

const cachePolicy = ref<MediaCachePolicy | null>(null);
const historyMediaDays = ref(-1);
const historyMediaMaxMB = ref(0);
const historyMediaLoading = ref(true);
const historyMediaSaving = ref(false);
const historyMediaError = ref("");
const historyMediaValid = computed(() => Number.isInteger(historyMediaDays.value) && historyMediaDays.value >= -1 && historyMediaDays.value <= 36500 && Number.isInteger(historyMediaMaxMB.value) && historyMediaMaxMB.value >= 0 && historyMediaMaxMB.value <= 1048576);
async function loadHistoryMediaPolicy() {
  historyMediaLoading.value = true; historyMediaError.value = "";
  try { const policy: HistoryMediaPolicy = await getHistoryMediaPolicy(); historyMediaDays.value = policy.retention_days; historyMediaMaxMB.value = policy.max_mb; }
  catch (error) { historyMediaError.value = error instanceof Error ? error.message : "历史媒体设置加载失败"; }
  finally { historyMediaLoading.value = false; }
}
async function saveHistoryMedia() {
  if (!historyMediaValid.value || historyMediaSaving.value) return;
  if (!(await askConfirm({
    title: "保存历史媒体策略",
    message: "保存后会立即删除超过保留天数或容量上限的历史原件。聊天文字和摘要会保留，但已删除原件无法恢复。",
    confirmLabel: "保存并清理",
    danger: true
  }))) return;
  historyMediaSaving.value = true; historyMediaError.value = "";
  try { await saveHistoryMediaPolicy({ retention_days: historyMediaDays.value, max_mb: historyMediaMaxMB.value }); toastSuccess("历史媒体策略已保存并完成清理"); }
  catch (error) { historyMediaError.value = error instanceof Error ? error.message : "历史媒体设置保存失败"; toastError(historyMediaError.value); }
  finally { historyMediaSaving.value = false; }
}
type CacheMode = "days" | "capacity" | "never";
const cacheMode = ref<CacheMode>("days");
const cacheModeOptions: AppSelectOption[] = [
  { value: "days", label: "按闲置天数清理" },
  { value: "capacity", label: "仅按容量清理" },
  { value: "never", label: "永不自动清理" }
];
const cacheDays = ref(7);
const cacheMaxMB = ref(1024);
const cacheLimitEnabled = ref(false);
const cacheLoading = ref(true);
const cacheSaving = ref(false);
const cacheError = ref("");
const cacheDraft = computed<MediaCachePolicy>(() => ({
  retention_days: cacheMode.value === "days" ? Number(cacheDays.value) : -1,
  max_mb: cacheMode.value === "capacity" || (cacheMode.value === "days" && cacheLimitEnabled.value) ? Number(cacheMaxMB.value) : 0
}));
const cacheDraftValid = computed(() => {
  const { retention_days: days, max_mb: capacity } = cacheDraft.value;
  return (cacheMode.value !== "days" || (Number.isInteger(days) && days >= 1 && days <= 36500))
    && Number.isInteger(capacity) && capacity >= 0 && capacity <= 1048576
    && (!(cacheMode.value === "capacity" || (cacheMode.value === "days" && cacheLimitEnabled.value)) || capacity > 0);
});
const cacheDirty = computed(() => cachePolicy.value !== null && (
  cachePolicy.value.retention_days !== cacheDraft.value.retention_days || cachePolicy.value.max_mb !== cacheDraft.value.max_mb
));

function applyCachePolicy(policy: MediaCachePolicy) {
  cachePolicy.value = policy;
  cacheMode.value = policy.retention_days > 0 ? "days" : policy.max_mb > 0 ? "capacity" : "never";
  cacheDays.value = policy.retention_days > 0 ? policy.retention_days : 7;
  cacheLimitEnabled.value = policy.max_mb > 0;
  cacheMaxMB.value = policy.max_mb > 0 ? policy.max_mb : 1024;
}

async function loadCachePolicy() {
  cacheLoading.value = true;
  cacheError.value = "";
  try {
    applyCachePolicy(await getMediaCachePolicy());
  } catch (error) {
    cacheError.value = error instanceof Error ? error.message : "缓存设置加载失败";
  } finally {
    cacheLoading.value = false;
  }
}

async function saveCachePolicy() {
  if (!cacheDraftValid.value || !cacheDirty.value || cacheSaving.value || cacheLoading.value) return;
  cacheSaving.value = true;
  cacheError.value = "";
  try {
    applyCachePolicy(await saveMediaCachePolicy(cacheDraft.value));
    toastSuccess("缓存设置已保存并立即生效");
  } catch (error) {
    cacheError.value = error instanceof Error ? error.message : "缓存设置保存失败";
    toastError(cacheError.value);
  } finally {
    cacheSaving.value = false;
  }
}

const updateStatus = ref<UpdateStatus | null>(null);
const updateCheck = ref<UpdateCheckResponse | null>(null);
const systemVersion = ref<SystemVersion | null>(null);
const health = ref<HealthResponse | null>(null);
const loading = ref(true);
const authLoading = ref(true);
const healthLoading = ref(true);
const updating = ref(false);
const updateFailed = ref(false);
const restarting = ref(false);
const savingToken = ref(false);
const githubToken = ref("");
const githubTokenConfigured = ref(false);
const githubTokenFromEnvironment = ref(false);
const updateOutput = ref("");
const authRequired = ref(false);
const username = ref("");
const newPassword = ref("");
const showNewPassword = ref(false);
const savingPassword = ref(false);
const deploymentMode = ref<"git" | "release" | "docker">("release");
const sessions = ref<AuthSession[]>([]);
const sessionsLoading = ref(true);
const revokingID = ref("");
const otherSessionCount = computed(() => sessions.value.filter((item) => !item.current).length);
const dockerUpdatePending = ref(false);
const operationRunning = computed(() => updating.value || dockerUpdatePending.value || updateStatus.value?.updating === true);
// 版本号还没加载出来时留空，不显示占位符。
const currentVersionLabel = computed(() => systemVersion.value?.version_label || systemVersion.value?.build_version || "");
const backendVersionLabel = computed(() => currentVersionLabel.value || health.value?.version || "");
// 源码构建不参与自动更新，只能在版本弹窗里显式切换到正式 Release。
const sourceBuild = computed(() => deploymentMode.value === "release" && systemVersion.value?.build_type === "source");
const latestVersion = computed(() => updateCheck.value?.latest_version || "");
const downloadReadyForLatest = computed(() => updateStatus.value?.download_ready === true
  && Boolean(updateStatus.value.downloaded_version)
  && (!latestVersion.value || updateStatus.value.downloaded_version === latestVersion.value));
// 检查说没新版本、也没有已下载待安装的包，就没什么可执行的。
const upToDate = computed(() => updateCheck.value?.update_available === false && !downloadReadyForLatest.value);
const primaryUpdateLabel = computed(() => {
  if (operationRunning.value) return "处理中…";
  if (downloadReadyForLatest.value) return "安装并重启";
  if (upToDate.value) return "已是最新";
  return deploymentMode.value === "git" ? "安装并重启" : deploymentMode.value === "docker" ? "拉取镜像并重建" : "下载最新 Release";
});
const staleDownloadedVersion = computed(() => updateStatus.value?.download_ready === true
  && Boolean(updateStatus.value.downloaded_version)
  && Boolean(latestVersion.value)
  && updateStatus.value?.downloaded_version !== latestVersion.value);
let updateStatusPollTimer: number | undefined;
let dockerUpdatePollTimer: number | undefined;

function watchDockerUpdate(target: string): void {
  if (dockerUpdatePollTimer !== undefined) window.clearInterval(dockerUpdatePollTimer);
  dockerUpdatePending.value = true;
  const startedAt = Date.now();
  dockerUpdatePollTimer = window.setInterval(() => {
    void getUpdateStatus().then((status) => {
      if (status.last_update_status !== "failed" || status.last_update_version !== target) return;
      if (dockerUpdatePollTimer !== undefined) window.clearInterval(dockerUpdatePollTimer);
      dockerUpdatePollTimer = undefined;
      dockerUpdatePending.value = false;
      updateFailed.value = true;
      updateOutput.value = `Docker 镜像更新失败：${status.last_update_error || "请查看更新助手日志"}`;
    }).catch(() => undefined);
    void getSystemVersion(true).then((current) => {
      if (current.version_label !== target) return;
      if (dockerUpdatePollTimer !== undefined) window.clearInterval(dockerUpdatePollTimer);
      dockerUpdatePollTimer = undefined;
      dockerUpdatePending.value = false;
      systemVersion.value = current;
      toastSuccess(`${target} 镜像更新成功，正在重新载入界面…`);
      window.setTimeout(() => window.location.reload(), 1200);
    }).catch(() => undefined);
    if (Date.now() - startedAt > 10 * 60_000) {
      if (dockerUpdatePollTimer !== undefined) window.clearInterval(dockerUpdatePollTimer);
      dockerUpdatePollTimer = undefined;
      dockerUpdatePending.value = false;
      updateFailed.value = true;
      updateOutput.value = "等待容器启动超时，请查看 docker compose -f docker-compose.yml -f docker-compose.update.yml logs diana-updater。";
    }
  }, 2000);
}

async function loadAuthStatus(): Promise<void> {
  try {
    const status = await getAuthStatus();
    authRequired.value = status.auth_required;
    username.value = status.username || "";
  } catch {
    /* 状态读取失败保持默认展示 */
  } finally {
    authLoading.value = false;
  }
}

async function saveCredentials(): Promise<void> {
  savingPassword.value = true;
  try {
    const result = await changeCredentials(username.value, newPassword.value);
    username.value = result.username;
    // 改密会清空所有旧会话，列表要跟着刷新。
    void loadSessions();
    toastSuccess(authRequired.value ? "账号与密码已更新" : "密码保护已开启");
    authRequired.value = true;
    newPassword.value = "";
    showNewPassword.value = false;
  } catch (error) {
    toastError(error instanceof Error ? error.message : "保存密码失败");
  } finally {
    savingPassword.value = false;
  }
}

async function loadSessions(): Promise<void> {
  if (!authRequired.value) {
    sessions.value = [];
    sessionsLoading.value = false;
    return;
  }
  sessionsLoading.value = true;
  try {
    sessions.value = (await listAuthSessions()).sessions;
  } catch (err) {
    toastError(err instanceof Error ? err.message : "读取登录会话失败");
  } finally {
    sessionsLoading.value = false;
  }
}

async function revokeSession(session: AuthSession): Promise<void> {
  const label = session.current ? "退出当前设备？" : `踢下线「${session.device_name || "未知设备"}」？`;
  if (!(await askConfirm({ title: "撤销登录会话", message: label, confirmLabel: "撤销", danger: true }))) return;
  revokingID.value = session.id;
  try {
    const result = await revokeAuthSession(session.id);
    if (result.current) {
      // 撤销的是自己，cookie 已被清掉，重载回登录页。
      window.location.reload();
      return;
    }
    toastSuccess("该设备已登出");
    await loadSessions();
  } catch (err) {
    toastError(err instanceof Error ? err.message : "撤销会话失败");
  } finally {
    revokingID.value = "";
  }
}

async function revokeOthers(): Promise<void> {
  if (!(await askConfirm({
    title: "登出其他设备",
    message: `除当前设备外的 ${otherSessionCount.value} 个会话都会立即失效。`,
    confirmLabel: "全部登出",
    danger: true
  }))) {
    return;
  }
  revokingID.value = "others";
  try {
    const result = await revokeOtherAuthSessions();
    toastSuccess(`已登出 ${result.revoked} 个设备`);
    await loadSessions();
  } catch (err) {
    toastError(err instanceof Error ? err.message : "登出其他设备失败");
  } finally {
    revokingID.value = "";
  }
}

const shortCommit = computed(() => {
  const commit = updateStatus.value?.head_commit;
  return commit ? commit.slice(0, 10) : "—";
});

async function loadGitHubTokenStatus(): Promise<void> {
  try {
    const status = await getUpdateGitHubToken();
    githubTokenConfigured.value = status.configured;
    githubTokenFromEnvironment.value = status.source === "environment";
  } catch {
    githubTokenConfigured.value = false;
    githubTokenFromEnvironment.value = false;
  }
}

async function persistGitHubToken(clear: boolean): Promise<void> {
  savingToken.value = true;
  try {
    const status = await saveUpdateGitHubToken(githubToken.value, clear);
    githubTokenConfigured.value = status.configured;
    githubTokenFromEnvironment.value = status.source === "environment";
    githubToken.value = "";
    toastSuccess(clear ? "GitHub Token 已清除" : "GitHub Token 已保存");
  } catch (error) {
    toastError(error instanceof Error ? error.message : "保存 GitHub Token 失败");
  } finally {
    savingToken.value = false;
  }
}

async function loadUpdates(): Promise<void> {
  loading.value = true;
  try {
    const versionResult = await getSystemVersion();
    systemVersion.value = versionResult;
    deploymentMode.value = versionResult.deployment_mode;
    const [statusResult, checkResult] = versionResult.update_supported
      ? await Promise.all([getUpdateStatus().catch(() => null), checkForUpdate().catch(() => null)])
      : [null, null];
    updateCheck.value = checkResult;
    updateStatus.value = versionResult.update_supported ? (checkResult?.status ?? statusResult) : null;
  } catch {
    updateStatus.value = null;
    updateCheck.value = null;
  } finally {
    loading.value = false;
  }
}

async function runUpdate(): Promise<void> {
	if (operationRunning.value) return;
	const installingRelease = deploymentMode.value === "release" && downloadReadyForLatest.value;
  const confirmed = await askConfirm({
		title: installingRelease ? "安装并重启已下载版本？" : deploymentMode.value === "release" ? "下载最新稳定版本？" : deploymentMode.value === "docker" ? "拉取镜像并重建容器？" : "安装并重启最新稳定版本？",
		message: deploymentMode.value === "release"
		  ? installingRelease
			? "将备份数据库和当前版本，安装后自动重启并执行健康检查；失败时自动恢复。"
			: "只下载、校验并暂存完整 Release 包，不会安装或重启服务。"
		  : deploymentMode.value === "docker" ? "更新助手会从当前 Docker 标签拉取镜像并重建 Diana 容器。" : "确认后才会同步到最新稳定 Release。更新完成前请勿关闭服务。",
		confirmLabel: installingRelease ? "安装并重启" : deploymentMode.value === "release" ? "下载更新" : deploymentMode.value === "docker" ? "拉取并重建" : "安装并重启"
  });
  if (!confirmed) return;
  updating.value = true;
  updateFailed.value = false;
  updateOutput.value = "";
  const progressTimer = deploymentMode.value === "release" && !installingRelease
    ? window.setInterval(() => {
        void getUpdateStatus().then((status) => { updateStatus.value = status; }).catch(() => undefined);
      }, 500)
    : undefined;
  try {
		const result = deploymentMode.value === "release"
		  ? installingRelease
			? await installDownloadedSystemUpdate()
			: await downloadSystemUpdate()
		  : await pullFromGitHub();
    updateStatus.value = result.status;
    updateOutput.value = result.output ?? "";
		if (deploymentMode.value === "docker" && result.updated && result.target_commit) {
			watchDockerUpdate(result.target_commit);
		}
		toastSuccess(deploymentMode.value === "docker" ? result.updated ? "已请求更新助手重建容器" : "已是最新，无需更新" : deploymentMode.value === "release"
		  ? installingRelease
			? "已开始安装并重启，完成后将执行健康检查"
			: result.downloaded ? "更新已下载并通过校验，等待安装并重启" : "已是最新，无需更新"
		  : result.updated ? "更新完成，到「运行状态」重启服务后生效" : "已是最新，无需更新");
  } catch (error) {
    const message = error instanceof Error ? error.message : "更新失败";
    updateFailed.value = true;
    updateOutput.value = message;
    toastError(message);
  } finally {
    if (progressTimer !== undefined) window.clearInterval(progressTimer);
    updating.value = false;
    if (deploymentMode.value === "release") {
      await getUpdateStatus().then((status) => { updateStatus.value = status; }).catch(() => undefined);
    }
  }
}

const updatePercent = computed(() => Math.max(0, Math.min(100, Math.round(updateStatus.value?.download_percent ?? 0))));
const updatePhaseLabel = computed(() => {
  switch (updateStatus.value?.update_phase) {
    case "checksum": return "准备 → 下载校验清单";
    case "downloading": return `准备 → 下载 ${updatePercent.value}%`;
    case "extracting": return "准备 → 下载 100% → 校验 → 解压";
    case "ready": return "准备 → 下载 100% → 校验 → 解压 → 完成";
    default: return "准备更新";
  }
});

const restartElapsed = ref(0);
async function doRestart(): Promise<void> {
  const ok = await askConfirm({
    title: "重启服务",
    message: "服务会中断几秒，进行中的消息处理会被打断。确定重启吗？",
    confirmLabel: "重启",
    danger: true
  });
  if (!ok) {
    return;
  }
  restarting.value = true;
  restartElapsed.value = 0;
  const restartStartedAt = Date.now();
  const elapsedTimer = window.setInterval(() => { restartElapsed.value = Math.round((Date.now() - restartStartedAt) / 1000); }, 1000);
  try {
    await waitForRestart();
  } finally {
    window.clearInterval(elapsedTimer);
  }
}

async function waitForRestart(): Promise<void> {
  const previousStart = health.value?.started_at ?? "";
  try {
    await restartSystem();
  } catch (error) {
    restarting.value = false;
    toastError(error instanceof Error ? error.message : "触发重启失败");
    return;
  }
  // 轮询健康检查，started_at 变化说明新进程已就绪；恢复后整页刷新。
  const deadline = Date.now() + 60_000;
  while (Date.now() < deadline) {
    await new Promise((resolve) => setTimeout(resolve, 1000));
    try {
      const current = await getHealth();
      if (current.started_at !== previousStart) {
        toastSuccess("服务已恢复");
        window.location.reload();
        return;
      }
    } catch {
      /* 服务重启期间健康检查失败属预期，继续等待 */
    }
  }
  restarting.value = false;
  toastError("等待服务恢复超时，请手动刷新页面确认状态");
}

onMounted(() => {
  void loadCachePolicy();
  void loadHistoryMediaPolicy();
  void loadUpdates();
  void loadGitHubTokenStatus();
  void loadAuthStatus().then(() => loadSessions());
  void getHealth()
    .then((result) => {
      health.value = result;
    })
    .catch(() => {
      health.value = null;
    })
    .finally(() => { healthLoading.value = false; });
	updateStatusPollTimer = window.setInterval(() => {
		if (!operationRunning.value || deploymentMode.value !== "release") return;
		void getUpdateStatus().then((status) => { updateStatus.value = status; }).catch(() => undefined);
	}, 1000);
});

onBeforeUnmount(() => {
	if (updateStatusPollTimer !== undefined) window.clearInterval(updateStatusPollTimer);
	if (dockerUpdatePollTimer !== undefined) window.clearInterval(dockerUpdatePollTimer);
	if (storageRetryTimer !== undefined) window.clearTimeout(storageRetryTimer);
});
</script>

<style scoped>
.storage-overview {
  display: flex;
  align-items: center;
  gap: 24px;
  flex-wrap: wrap;
}

/* 和 StorageDonut 同尺寸：160 见方、半径 62、线宽 16，挖空中间只留一圈在闪。 */
.storage-donut-skeleton {
  width: 160px;
  height: 160px;
  flex: none;
  padding: 10px;
}

.storage-donut-skeleton > .skeleton {
  display: block;
  width: 100%;
  height: 100%;
  border-radius: 50%;
  mask: radial-gradient(closest-side, transparent calc(100% - 16px), #000 calc(100% - 15.5px));
}

.storage-breakdown {
  margin-top: 20px;
  padding-top: 16px;
  border-top: 1px solid var(--border);
  display: grid;
  gap: 12px;
}

.storage-breakdown-head {
  display: flex;
  align-items: baseline;
  justify-content: space-between;
  gap: 12px;
  font-size: 13px;
}

.storage-breakdown-head h3 {
  margin: 0;
  font-size: 14px;
}

.storage-bar {
  display: flex;
  height: 12px;
  border-radius: 999px;
  overflow: hidden;
  background: var(--surface-2);
}

.storage-bar-part {
  min-width: 2px;
}

.storage-legend {
  list-style: none;
  margin: 0;
  padding: 0;
  flex: 1 1 260px;
  min-width: 240px;
  display: grid;
  gap: 8px;
  font-size: 13px;
}

.storage-legend-wide {
  flex: none;
  grid-template-columns: repeat(auto-fill, minmax(220px, 1fr));
  column-gap: 20px;
}

.storage-legend-row {
  display: grid;
  grid-template-columns: 10px 1fr auto auto;
  align-items: center;
  gap: 10px;
}

.storage-legend-dot {
  width: 10px;
  height: 10px;
  border-radius: 3px;
}

.storage-legend-label {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.storage-legend-size {
  font-variant-numeric: tabular-nums;
}

.storage-dir-scroll {
  overflow-x: auto;
}

.storage-dir-table td {
  vertical-align: middle;
}

.storage-dir-table .storage-dir-num {
  text-align: right;
  white-space: nowrap;
  font-variant-numeric: tabular-nums;
}

.storage-dir-key {
  margin-left: 6px;
  font-size: 11.5px;
}

/* 手机上四列已经很挤，目录键名只是给排查用的，让位给数字。 */
@media (max-width: 640px) {
  .storage-dir-key {
    display: none;
  }

  .storage-dir-table th,
  .storage-dir-table td {
    padding-left: 6px;
    padding-right: 6px;
  }
}

.storage-legend-percent {
  font-variant-numeric: tabular-nums;
  min-width: 42px;
  text-align: right;
}

.update-token-field {
  display: grid;
  gap: 4px;
}

.update-token-field input {
  width: 100%;
  max-width: 360px;
}

.update-token-actions {
  gap: 8px;
}

.download-cache-settings {
  grid-column: 1 / -1;
  min-width: 0;
  border-bottom: 1px solid var(--border);
}

.cache-policy-fields {
  border: 0;
  padding: 0;
  margin: 0;
  min-width: 0;
  max-width: 640px;
  grid-template-columns: repeat(2, minmax(0, 1fr));
}

.cache-policy-fields .cache-capacity-toggle {
  display: flex;
  flex-direction: row;
  align-items: center;
  justify-content: flex-start;
  gap: 8px;
}

.cache-capacity-toggle input {
  width: auto;
  flex: 0 0 auto;
}

.cache-policy-fields .btn {
  width: fit-content;
  max-width: 100%;
  align-self: flex-start;
}

@media (max-width: 520px) {
  .cache-policy-fields { grid-template-columns: minmax(0, 1fr); }
}

.cache-policy-fields .input {
  min-width: 0;
  max-width: 100%;
}

/* 窄屏改用同一份分组选项，避免多行菜单挤占正文。 */
.settings-layout {
  display: grid;
  grid-template-columns: 190px minmax(0, 1fr);
  gap: 20px;
  align-items: start;
}

.settings-side {
  position: sticky;
  /* 页头吸顶，菜单跟着停在其下方。 */
  top: calc(var(--topbar-height) + 84px);
  max-height: calc(100dvh - var(--topbar-height) - 100px);
  overflow-y: auto;
  scrollbar-width: thin;
}

.settings-page-picker { display: none; }

.settings-side-nav {
  display: grid;
  gap: 16px;
}

.settings-side-group {
  display: grid;
  gap: 2px;
}

.settings-side-group-label {
  padding: 0 10px 5px;
  font-size: 12px;
  font-weight: 600;
  color: var(--muted);
}

.settings-side-link {
  display: flex;
  align-items: center;
  gap: 8px;
  width: 100%;
  min-width: 0;
  padding: 7px 10px;
  border: 0;
  border-radius: var(--radius-md);
  background: transparent;
  color: var(--text-secondary);
  font-size: 13.5px;
  text-align: left;
  cursor: pointer;
  transition: background 0.15s ease, color 0.15s ease;
}

.settings-side-link:hover {
  background: var(--surface-2);
}

.settings-side-link-active,
.settings-side-link-active:hover {
  background: var(--accent-soft);
  color: var(--accent);
  font-weight: 600;
}

.settings-content {
  min-width: 0;
}

/* 「这一项管什么」由正文头部交代；分区名和选中项都在侧栏里。 */
.settings-page-head {
  margin: 0 0 14px;
}

.settings-page-desc {
  margin: 0;
  font-size: 12.5px;
  color: var(--muted);
}

@media (min-width: 641px) and (max-height: 840px) {
  .settings-side-nav { gap: 10px; }
  .settings-side-group { gap: 0; }
  .settings-side-link { padding-block: 5px; }
  .settings-side-group-label { padding-bottom: 2px; }
}

@media (max-width: 640px) {
  .settings-layout { grid-template-columns: minmax(0, 1fr); }
  .settings-side { position: static; max-height: none; overflow: visible; }
  .settings-side-nav { display: none; }
  .settings-page-picker { display: block; }
}

/* auto-fit 让只有一张卡的分区自己占满整行，右边不留空位；
   两张卡的分区并排，和原来的两列观感一致。 */
/* 重启是破坏性动作，和上面的只读信息用分隔线隔开，说明在左、按钮在右。 */
.restart-action {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 16px;
  border-top: 1px solid var(--border);
}
.restart-copy { display: flex; flex-direction: column; gap: 4px; font-size: 13px; min-width: 0; }
.restart-copy .muted { font-size: 12.5px; }
.restart-action .btn { flex-shrink: 0; }
@media (max-width: 520px) {
  .restart-action { flex-direction: column; align-items: stretch; }
}

.settings-section-body {
  display: grid;
  grid-template-columns: repeat(auto-fit, minmax(340px, 1fr));
  gap: 16px;
  align-items: start;
}

@media (max-width: 960px) {
  .settings-section-body { grid-template-columns: minmax(0, 1fr); }
}

.update-progress { display: grid; gap: 7px; }
.update-progress-label { display: flex; align-items: center; justify-content: space-between; gap: 12px; font-size: 12px; color: var(--muted); }
.update-progress-track { height: 7px; overflow: hidden; background: var(--surface-muted); border: 1px solid var(--border); border-radius: 4px; }
.update-progress-track span { display: block; height: 100%; min-width: 2px; background: var(--accent); transition: width 180ms ease; }
.update-output { margin: 0; padding: 10px; font-size: 11.5px; white-space: pre-wrap; color: var(--muted); border: 1px solid var(--border); background: var(--surface-muted); }
.update-output.error { color: var(--danger); border-color: color-mix(in srgb, var(--danger) 45%, var(--border)); }
</style>
