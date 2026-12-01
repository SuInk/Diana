<!-- Copyright (c) 2025-now SuInk.
     Licensed under the Limited Redistribution License in the repository root. -->

<template>
  <div ref="viewRoot" class="assistant-view">
    <header ref="viewHeader" class="view-header">
      <div class="view-title">
        <SkeletonBlock v-if="openingProfile" class="back-link" width="104px" height="29px" />
        <button v-else-if="page === 'edit'" class="btn ghost back-link" type="button" @click="backToList">
          <ArrowLeft :size="16" aria-hidden="true" />
          机器人列表
        </button>
        <div>
          <!-- 列表态的标题就是「机器人」，跟顶栏重复；编辑态是机器人名字，要留。 -->
          <template v-if="openingProfile">
            <h2><SkeletonBlock width="168px" height="26px" /></h2>
            <p><SkeletonBlock width="150px" height="20px" /></p>
          </template>
          <h2 v-else-if="page !== 'list'">{{ form?.name || "新机器人" }}</h2>
          <p v-if="!openingProfile">{{ page === "list" ? "多机器人配置、平台接入与运行管理" : `${platformName(form?.platform)} · 机器人配置` }}</p>
        </div>
      </div>
      <div v-if="openingProfile" class="view-actions" aria-hidden="true">
        <SkeletonBlock v-for="n in 2" :key="n" width="108px" height="39px" />
      </div>
      <div v-else-if="page === 'edit'" class="view-actions">
        <!-- 运行时的启停挪到页头：机器人连不上的时候，人正盯着的是这一页顶上的名字
             和状态，启停却埋在右侧卡片里，得先找一遍。回补消息搬去了运行记录——
             它要看的是「哪几条消息漏了」，那些内容在记录页，不在配置页。 -->
        <button
          v-if="status"
          class="btn"
          :class="status.running ? 'danger' : 'primary'"
          type="button"
          :disabled="busy"
          :title="status.running ? '停止运行时，所有机器人都会断开' : '启动运行时，已启用的机器人开始收消息'"
          @click="toggleRuntime(!status.running)"
        >
          <PowerOff v-if="status.running" :size="15" aria-hidden="true" />
          <Power v-else :size="15" aria-hidden="true" />
          {{ status.running ? "停止运行" : "启动运行" }}
        </button>
        <button class="btn primary" type="button" :disabled="busy || !form" @click="save">
          <Save :size="15" aria-hidden="true" />
          保存配置
        </button>
      </div>
      <!-- 批量启停作用于列表里的所有机器人，不属于某一台的配置，所以放在列表页
           页头；编辑页只保留该机器人自己的保存和回补动作。 -->
      <div v-else class="view-actions">
        <SkeletonBlock v-if="!form" width="108px" height="39px" />
        <button
          v-else-if="profiles.length > 0"
          class="btn"
          :class="allProfilesEnabled ? 'danger' : 'primary'"
          type="button"
          :disabled="busy"
          @click="toggleAllProfiles(!allProfilesEnabled)"
        >
          <Power v-if="!allProfilesEnabled" :size="15" aria-hidden="true" />
          <PowerOff v-else :size="15" aria-hidden="true" />
          {{ allProfilesEnabled ? "全部停止" : "全部启用" }}
        </button>
      </div>
    </header>

    <LoadingSkeleton v-if="openingProfile" kind="bot-editor" :count="4" label="正在加载机器人配置" />
    <LoadingSkeleton v-else-if="page === 'list' && !form && loading" kind="bots" :count="2" label="正在加载机器人" />
    <div v-if="page === 'list' && form" class="stack">
      <!-- 平台筛选：默认全选，点标签可以只看某个平台。 -->
      <div v-if="platformFilters.length > 1" class="platform-filters">
        <button
          type="button"
          class="platform-filter"
          :class="{ active: allPlatformsSelected }"
          @click="selectAllPlatforms"
        >
          全部
          <span class="platform-filter-count">{{ profiles.length }}</span>
        </button>
        <button
          v-for="filter in platformFilters"
          :key="filter.category"
          type="button"
          class="platform-filter"
          :class="{ active: !allPlatformsSelected && selectedPlatforms.includes(filter.category) }"
          @click="togglePlatform(filter.category)"
        >
          {{ filter.label }}
          <span class="platform-filter-count">{{ filter.count }}</span>
        </button>
      </div>

      <section class="settings-band" aria-label="消息互通设置">
        <span class="settings-band-icon"><Shuffle :size="17" aria-hidden="true" /></span>
        <div class="settings-band-copy">
          <strong>消息互通</strong>
          <span>{{ relaySummary }}</span>
        </div>
        <button class="btn small" type="button" :disabled="busy" @click="relayManagerOpen = true">
          <Settings2 :size="13" aria-hidden="true" />
          配置
        </button>
      </section>

      <div class="bot-profile-grid">
        <article
          v-for="profile in filteredProfiles"
          :key="profile.id ?? profile.name"
          class="bot-profile-tile"
        >
          <button class="bot-profile-select" type="button" :disabled="busy" @click="editProfile(profile)">
            <span class="bot-profile-head">
              <span class="bot-profile-icon">
                <Bot :size="20" aria-hidden="true" />
              </span>
              <span class="bot-profile-state" :class="profileState(profile).tone">
                {{ profileState(profile).label }}
              </span>
            </span>
            <span class="bot-profile-name">{{ profile.name || "未命名机器人" }}</span>
            <span class="bot-profile-meta">
              <span class="platform-chip">{{ platformName(profile.platform) }}</span>
              <span v-if="isRetiredPlatform(profile.platform)" class="badge warn">已暂时下线</span>
              <span class="bot-profile-account">{{ connectionAccount(profile) || accountPlaceholder(profile) }}</span>
              <span v-if="profile.connection_profile_id" class="platform-chip bot-profile-connection">复用 · {{ connectionSourceName(profile) }}</span>
              <span v-else-if="connectionUsers(profile).length" class="platform-chip bot-profile-connection">连接被 {{ connectionUsers(profile).length }} 台复用</span>
            </span>
          </button>
          <label class="switch bot-profile-enable" :title="profile.enabled ? '停用这台机器人' : '启用这台机器人'">
            <input
              type="checkbox"
              :checked="profile.enabled"
              :disabled="busy || profileEnabledToggling === profile.id"
              :aria-label="`启用或停用 ${profile.name || '未命名机器人'}`"
              @change="toggleProfileEnabled(profile, ($event.target as HTMLInputElement).checked)"
            />
            <span class="track" aria-hidden="true"></span>
          </label>
          <div class="bot-profile-actions">
            <button class="btn small" type="button" :disabled="busy" @click="editProfile(profile)">
              <Settings2 :size="14" aria-hidden="true" />
              配置
            </button>
            <button class="btn small" type="button" :disabled="busy" @click="beginCopyProfile(profile)">
              <Copy :size="14" aria-hidden="true" />
              复制配置
            </button>
            <button
              class="btn small danger"
              type="button"
              :disabled="busy || profiles.length <= 1"
              :title="profiles.length <= 1 ? '至少保留一个机器人' : '删除机器人'"
              @click="removeProfile(profile)"
            >
              <Trash2 :size="14" aria-hidden="true" />
              删除
            </button>
          </div>
        </article>

        <button class="bot-profile-add" type="button" :disabled="busy" @click="platformPickerOpen = true">
          <Plus :size="18" aria-hidden="true" />
          新增机器人
        </button>
      </div>

      <EmptyState
        v-if="form && filteredProfiles.length === 0"
        title="没有匹配的机器人"
        hint="当前筛选条件下没有机器人，点「全部」查看所有。"
      />
    </div>

    <div v-if="form && page === 'edit'" class="grid-main-side bot-editor">
      <div ref="editorContent" class="stack">
        <nav class="editor-tabs" role="tablist" aria-label="机器人配置分区">
          <button
            v-for="tab in editorTabs"
            :key="tab.key"
            class="editor-tab"
            :class="{ active: editorTab === tab.key }"
            type="button"
            role="tab"
            :aria-selected="editorTab === tab.key"
            @click="editorTab = tab.key"
          >
            {{ tab.label }}
          </button>
        </nav>

        <div v-if="outlineSections.length > 1" ref="mobileOutline" class="editor-outline-mobile">
          <label for="bot-section-jump">跳转到分区</label>
          <AppSelect id="bot-section-jump" :model-value="outlineActive" :options="outlineSections.map((section) => ({ value: section.id, label: section.title }))" @update:model-value="jumpToSection" />
        </div>

        <div v-show="editorTab === 'access'" class="stack">
          <!-- 接入 -->
          <section class="card">
            <div class="card-header">
              <h2>{{ platformName(form.platform) }} 接入</h2>
              <span class="card-sub">通过 {{ platformProtocol(form.platform) }} 连接</span>
            </div>
            <div class="card-body stack">
              <div v-if="creating && copiedFrom" class="stack" style="gap: 8px" role="status">
                <p class="hint">已从「{{ copiedFrom.name || '未命名机器人' }}」复制人设、模型和行为设置。保存后独立修改，不会跟随来源同步；接入方式在下方另选。</p>
                <button v-if="copiedConnectionSource && !form.connection_profile_id" class="btn small" type="button" @click="form.connection_profile_id = copiedConnectionSource">同时复用来源连接</button>
              </div>
              <!-- 名称放在最前：先确认这是哪个机器人，再选接入平台、填接入凭据。 -->
              <div class="field">
                <label for="bot-name">机器人名称</label>
                <input id="bot-name" v-model="form.name" class="input" placeholder="例如：主群助手、客服机器人" />
                <span class="hint">用于控制台区分多个机器人，不会自动修改账号昵称。</span>
              </div>
              <div class="field wide">
                <label>接入平台</label>
                <AppSelect
                  :model-value="form.platform ?? ''"
                  :options="platformOptions"
                  @update:model-value="changeFormPlatform"
                />
                <span v-if="!isRetiredPlatform(form.platform)" class="hint">{{ platformDescription(form.platform) }}<template v-if="platformDefinition(form.platform)?.untested">（未测试：适配器还没在真实账号上验证过收发）</template></span>
                <span v-else class="hint warn-text">该平台已暂时下线：这台机器人的其余配置仍保留，但当前版本无法连接。改选上面列出的平台并重新填写接入凭据即可继续使用。</span>
              </div>
              <!-- 按平台和传输方式展示连接地址与鉴权凭据。 -->
              <template v-if="isOneBotPlatform">
                <div class="field">
                  <label>连接来源</label>
                  <AppSelect :model-value="form.connection_profile_id || ''" :options="connectionOptions" @update:model-value="(value) => { if (form) form.connection_profile_id = value; }" />
                  <span class="hint">复用已有连接即可免填地址和 Token，来源连接的修改会自动同步。</span>
                </div>
                <!-- 只有共用连接（复用别人的，或被别人复用）时前缀才会生效，独立使用时不展示。 -->
                <div v-if="form.connection_profile_id || connectionUsers(form).length" class="field wide">
                  <label class="switch">
                    <input v-model="form.connection_reply_prefix" type="checkbox" />
                    <span class="track" aria-hidden="true"></span>
                    <span class="switch-label">共享连接时显示角色名前缀</span>
                  </label>
                  <span class="hint">多个角色共用一个 QQ 时，群聊消息前加上「【{{ form.name || '机器人名称' }}】」，方便区分是谁在说话。私聊不加。</span>
                </div>
                <div v-if="form.connection_profile_id" class="hint">
                  正在复用「{{ connectionSourceName(form) }}」的连接，使用同一个平台账号。
                  普通 @ 由连接来源接待；命中其他角色的名字或触发词时切换给该角色，引用回复则跟随原角色。每条消息只选择一个角色，默认角色在本群不可用时顺延。
                  停用来源机器人的回复不会断开复用连接；仍有机器人复用时不能删除来源。
                </div>
                <template v-else>
                <div class="field">
                  <label for="bot-onebot-transport">连接方式</label>
                  <AppSelect id="bot-onebot-transport" :model-value="form.onebot_transport || 'reverse_ws'" :options="oneBotTransportOptions" @update:model-value="(value) => { if (form) form.onebot_transport = value as BotProfileConfig['onebot_transport']; }" />
                </div>
                <div v-if="!form.onebot_transport || form.onebot_transport === 'reverse_ws'" class="field">
                  <label for="bot-onebot-endpoint">回连地址</label>
                  <div class="input-group">
                    <input
                      id="bot-onebot-endpoint"
                      v-model="form.onebot_reverse_ws_endpoint"
                      class="input mono"
                      placeholder="ws://127.0.0.1:18080/onebot/v11/ws"
                      autocomplete="off"
                    />
                    <button class="btn icon-only" type="button" aria-label="复制地址" @click="copyEndpoint">
                      <Copy :size="14" aria-hidden="true" />
                    </button>
                  </div>
                  <span class="hint">填写接入端实际可访问的地址；自定义路径需要反向代理转发到 /onebot/v11/ws。</span>
                </div>
                <div v-else-if="form.onebot_transport === 'forward_ws'" class="field">
                  <label for="bot-onebot-ws">OneBot WebSocket 服务地址</label>
                  <input id="bot-onebot-ws" v-model="form.onebot_ws_endpoint" class="input mono" placeholder="ws://127.0.0.1:6700" />
                  <span class="hint">填接入端的 WebSocket 地址，要用同时提供 API 和事件的通用地址（通常是 /）。Diana 会主动连过去，断线自动重连。接入端和 Diana 不在同一台机器时，记得填下方的「媒体回源基址」，否则发不出图片和文件。</span>
                </div>
                <template v-else-if="form.onebot_transport === 'http'">
                  <div class="field">
                    <label for="bot-onebot-http">OneBot HTTP API 地址</label>
                    <input id="bot-onebot-http" v-model="form.onebot_http_url" class="input mono" placeholder="http://127.0.0.1:5700" />
                    <span class="hint">填接入端的 HTTP 地址；接入端的事件上报地址填 Diana 的地址加 /onebot/v11/http。不在同一台机器时，记得填下方的「媒体回源基址」。</span>
                  </div>
                  <SecretField id="bot-onebot-http-secret" v-model="oneBotHTTPSecretDraft"
                    label="HTTP 事件签名密钥" placeholder="与接入端 HTTP POST 的 secret 一致"
                    hint="必填，和接入端里设置的上报密钥保持一致。"
                    :configured="form.onebot_http_secret_configured"
                    :revealed="tokenRevealed.onebot_http_secret" :busy="tokenRevealBusy === 'onebot_http_secret'"
                    @toggle-reveal="toggleTokenReveal('onebot_http_secret')" />
                </template>
                <div v-if="connectionConflict" class="stack" role="alert" style="gap: 8px">
                  <p class="hint warn-text">此 WebSocket 地址已由「{{ connectionConflict.name || '未命名机器人' }}」使用。请选择复用，或填写不同的地址，避免重复接收消息或连接被替换。</p>
                  <button class="btn small" type="button" :disabled="busy || connectionUsers(form).length > 0" @click="reuseConflictingConnection">改为复用「{{ connectionConflict.name || '未命名机器人' }}」</button>
                  <span v-if="connectionUsers(form).length" class="hint">当前连接仍被其他机器人复用，请先更换它们的连接来源。</span>
                  <span v-else class="hint">改为复用后，地址和 Token 跟随来源；人设及行为设置保留，保存后生效。</span>
                </div>
                <div class="field wide">
                  <label for="bot-token">OneBot Access Token</label>
                  <div class="input-group">
                    <input
                      id="bot-token"
                      v-model="tokenDraft"
                      class="input"
                      :class="{ 'input-secret-masked': !tokenRevealed.onebot_access_token }"
                      type="text"
                      v-bind="SECRET_INPUT_ATTRS"
                      :placeholder="form.onebot_access_token_configured ? (form.onebot_access_token_preview ? `已保存 ${form.onebot_access_token_preview}，留空沿用，填写则覆盖` : '已配置 — 留空沿用，填写则覆盖') : ((!form.onebot_transport || form.onebot_transport === 'reverse_ws') ? '反向 WebSocket 必填（启用时），至少 8 位' : '可选，至少 8 位')"
                    />
                    <button
                      class="btn icon-only"
                      type="button"
                      :disabled="tokenRevealBusy === 'onebot_access_token'"
                      :aria-label="tokenRevealed.onebot_access_token ? '隐藏 Token' : '查看 Token'"
                      @click="toggleTokenReveal('onebot_access_token')"
                    >
                      <EyeOff v-if="tokenRevealed.onebot_access_token" :size="14" aria-hidden="true" />
                      <Eye v-else :size="14" aria-hidden="true" />
                    </button>
                    <button
                      class="btn icon-only"
                      type="button"
                      aria-label="随机生成 Token"
                      title="随机生成"
                      @click="generateOneBotToken"
                    >
                      <Shuffle :size="14" aria-hidden="true" />
                    </button>
                  </div>
                </div>
                <p v-if="oneBotMediaOriginWarning" class="hint warn-text">{{ oneBotMediaOriginWarning }}</p>
                <div class="field wide">
                  <label for="bot-media-base-url">媒体回源基址</label>
                  <input id="bot-media-base-url" v-model="mediaBaseURLDraft" class="input mono" placeholder="留空自动推断，例如 http://192.168.1.10:18080/media/resolver" :disabled="mediaBaseURLLoading" />
                  <span class="hint">接入端从这个地址下载 Diana 要发的图片和文件，所有机器人共用。一般留空自动识别；接入端和 Diana 不在同一台机器、或走了反向代理时再填。当前：{{ mediaBaseURLSourceLabel }}。</span>
                  <p v-if="mediaBaseURLError" class="error" role="alert">{{ mediaBaseURLError }}</p>
                </div>
                </template>
                <div class="field wide">
                  <label class="switch">
                    <input v-model="form.qq_typing_enabled" type="checkbox" />
                    <span class="track" aria-hidden="true"></span>
                    <span class="switch-label">显示「对方正在输入」</span>
                  </label>
                  <span class="hint">默认开启。私聊回复前让对方看到「对方正在输入」，群聊不显示；接入端不支持时自动跳过。</span>
                </div>
              </template>
              <template v-else-if="currentPlatform === 'telegram'">
                <SecretField
                  id="bot-tg-token"
                  v-model="telegramTokenDraft"
                  label="Bot Token"
                  placeholder="从 @BotFather 获取"
                  hint="Telegram 用长轮询出站连接，不需要公网地址，也不用配置 webhook。"
                  :configured="form.telegram_bot_token_configured"
                  :revealed="tokenRevealed.telegram_bot_token"
                  :busy="tokenRevealBusy === 'telegram_bot_token'"
                  @toggle-reveal="toggleTokenReveal('telegram_bot_token')"
                />
                <div class="field">
                  <label for="bot-tg-proxy">代理地址（可选）</label>
                  <input
                    id="bot-tg-proxy"
                    v-model="form.telegram_proxy_url"
                    class="input mono"
                    placeholder="留空直连，例如 http://127.0.0.1:7890"
                    autocomplete="off"
                  />
                  <span class="hint">直连不通时再填；国内网络访问 api.telegram.org 通常需要代理，支持 http/https/socks5。</span>
                </div>
                <div class="field">
                  <label for="bot-tg-base">自建 Bot API 地址</label>
                  <input
                    id="bot-tg-base"
                    v-model="form.telegram_api_base_url"
                    class="input mono"
                    placeholder="留空使用官方 https://api.telegram.org"
                    autocomplete="off"
                  />
                  <span class="hint">自己部署了 Bot API 服务时填写，可以发超过 50MB 的文件。</span>
                </div>
              </template>

              <template v-else-if="currentPlatform === 'qq-official'">
                <div class="field">
                  <label for="bot-qq-appid">AppID</label>
                  <input id="bot-qq-appid" v-model="form.qq_app_id" class="input mono" placeholder="QQ 开放平台的机器人 AppID" autocomplete="off" />
                  <span class="hint">在 q.qq.com 的机器人管理后台「开发设置」里查看。</span>
                </div>
                <SecretField
                  id="bot-qq-secret"
                  v-model="qqSecretDraft"
                  label="AppSecret"
                  placeholder="开发设置里的机器人密钥"
                  hint="出站 WebSocket 网关接入，不需要公网地址；平台只会推送 @ 机器人的群消息。"
                  :configured="form.qq_app_secret_configured"
                  :revealed="tokenRevealed.qq_app_secret"
                  :busy="tokenRevealBusy === 'qq_app_secret'"
                  @toggle-reveal="toggleTokenReveal('qq_app_secret')"
                />
                <label class="check">
                  <input v-model="form.qq_sandbox" type="checkbox" />
                  <span>使用沙箱环境</span>
                </label>
                <span class="hint">机器人尚未发布上架时勾选，走沙箱接口联调。</span>
              </template>

              <template v-else-if="currentPlatform === 'weixin'">
                <WeixinLoginPanel
                  :profile-id="weixinLoginProfileID"
                  :bot-id="form.weixin_bot_id"
                  :user-id="form.weixin_user_id"
                  :logged-in="!!form.weixin_bot_token_configured"
                  @updated="onWeixinLoginUpdated"
                />
              </template>

              <div v-else-if="currentPlatform === 'local'" class="field wide">
                <span class="hint">内置机器人只在 Diana 里，不用填连接：保存后就在线，可以在「聊天」页和它私聊、打电话。它不会出现在 QQ、Telegram 等平台上，主动提醒和订阅推送也发不出去。</span>
              </div>
              <template v-else-if="currentPlatform === 'imessage'">
                <div class="field">
                  <label for="bot-imessage-url">BlueBubbles 服务器地址</label>
                  <input id="bot-imessage-url" v-model="form.imessage_server_url" class="input mono" placeholder="例如 http://192.168.1.10:1234" autocomplete="off" />
                  <span class="hint">一台常开、登录了 Apple ID 的 Mac 上运行 BlueBubbles Server，Diana 要能访问到它。</span>
                </div>
                <SecretField
                  id="bot-imessage-password"
                  v-model="iMessagePasswordDraft"
                  label="服务器密码"
                  placeholder="BlueBubbles Server 设置里的密码"
                  :configured="form.imessage_password_configured"
                  :revealed="tokenRevealed.imessage_password"
                  :busy="tokenRevealBusy === 'imessage_password'"
                  @toggle-reveal="toggleTokenReveal('imessage_password')"
                />
                <SecretField
                  id="bot-imessage-webhook"
                  v-model="iMessageWebhookDraft"
                  label="Webhook 密钥"
                  placeholder="留空保存时自动生成"
                  hint="填在 BlueBubbles 回调地址的 ?token= 后面，用来确认消息是从你的 Mac 发来的。不要填服务器密码。"
                  :configured="form.imessage_webhook_token_configured"
                  :revealed="tokenRevealed.imessage_webhook_token"
                  :busy="tokenRevealBusy === 'imessage_webhook_token'"
                  @toggle-reveal="toggleTokenReveal('imessage_webhook_token')"
                />
                <div class="field">
                  <label for="bot-imessage-poll">轮询兜底（秒）</label>
                  <input id="bot-imessage-poll" v-model.number="form.imessage_poll_seconds" class="input" type="number" min="0" max="3600" step="1" inputmode="numeric" placeholder="留空只用 webhook" />
                  <span class="hint">Mac 推不过来消息时，Diana 每隔这么多秒主动去取一次。留空表示只等 Mac 推送，最短 5 秒。</span>
                </div>
                <div class="field">
                  <button class="btn" type="button" :disabled="iMessageTesting" @click="probeIMessageServer">测试连接</button>
                  <span v-if="iMessageTestResult" class="hint" role="status">{{ iMessageTestSummary }}</span>
                </div>
              </template>

              <!-- 回调型平台（iMessage）只能靠平台回调收消息，地址要填到对方那边。 -->
              <div v-if="callbackURL" class="field">
                <label for="bot-callback-url">回调地址</label>
                <div class="input-group">
                  <input id="bot-callback-url" class="input mono" :value="callbackURL" readonly />
                  <button class="btn icon-only" type="button" aria-label="复制回调地址" @click="copyCallbackURL">
                    <Copy :size="14" aria-hidden="true" />
                  </button>
                </div>
                <span v-if="currentPlatform === 'imessage'" class="hint">
                  在 BlueBubbles Server 的 API &amp; Webhooks 里原样添加这个地址（已带上 Webhook 密钥，新机器人保存后才会生成），
                  事件至少勾选 New Messages。域名要换成那台 Mac 访问得到的 Diana 地址。别把服务器密码写进 webhook 地址。
                </span>
                <span v-else class="hint">
                  填到该平台后台的事件接收配置里。这里按你当前访问控制台的地址拼出，
                  必须换成平台服务器能访问到的公网 HTTPS 地址才收得到消息。
                </span>
              </div>
              <div class="form-grid">
                <!-- 内置机器人没有平台账号：在控制台里和它说话的就是主人，主人、管理员和快速登录都用不上。 -->
                <template v-if="currentPlatform !== 'local'">
                <div class="field">
                  <label for="bot-owner">{{ isOneBotPlatform || form.platform === 'telegram' ? "主人账号" : "主人用户 ID" }}</label>
                  <input
                    id="bot-owner"
                    v-model="form.owner_id"
                    class="input"
                    :inputmode="isOneBotPlatform ? 'numeric' : 'text'"
                    :placeholder="form.platform === 'telegram' ? '数字用户 ID 或 @用户名，例如 70001 / @owneruser' : isOneBotPlatform ? '例如 123456789，用于管理指令和私聊登录' : form.platform === 'qq-official' ? '绑定后自动填入 openid' : '平台用户 ID，用于管理指令'"
                  />
                  <AccountNameHint :user-id="form.owner_id" :profile="form.id" />
                  <OwnerBindPanel v-if="form.platform === 'qq-official'" v-model="form.owner_id" :profile="creating ? '' : form.id" />
                  <span v-if="form.platform === 'telegram'" class="hint">填数字 ID 或用户名（带不带 @ 都行），不是显示昵称。改了用户名要回来更新。</span>
                  <span class="hint">不需要聊天内管理或管理员快速登录时可以留空。</span>
                </div>
                <div class="field wide">
                  <label>管理员账号</label>
                  <BotMarkerList :key="`admins-${form.id}`" v-model="form.admin_ids" item-label="管理员" input-label="管理员账号 ID" :placeholder="form.platform === 'telegram' ? '数字用户 ID 或 @用户名，逗号分隔' : '账号 ID，逗号分隔'" />
                  <span class="hint">管理员能在聊天里管配置、插件和执行命令，但不能增减管理员，额度和好感度照普通用户算。主人也可以在聊天里说「把 12345 设为管理员」。</span>
                </div>
                <div class="field wide">
                  <label class="switch">
                    <input v-model="form.owner_login_enabled" type="checkbox" />
                    <span class="track" aria-hidden="true"></span>
                    <span class="switch-label">允许管理员快速登录控制台</span>
                  </label>
                  <span class="hint">开启后登录页可显示一次性验证码，主人私聊发给机器人即可登录；需当前机器人在线。</span>
                </div>
                </template>
                <div class="field wide">
                  <label class="switch">
                    <input v-model="form.enabled" type="checkbox" />
                    <span class="track" aria-hidden="true"></span>
                    <span class="switch-label">服务启动时自动运行机器人</span>
                  </label>
                </div>
              </div>
            </div>
          </section>

        </div>

        <div v-show="editorTab === 'model'" class="stack">
          <!-- 模型分配 -->
          <section class="card">
            <div class="card-header">
              <h2>模型</h2>
              <span class="card-sub">地址和凭据在「提供商」页</span>
            </div>
            <div class="card-body model-allocation-workspace">
              <p v-if="modelRolesChangedElsewhere" class="hint warn-text">
                模型分配刚在别处（如聊天里）改过，直接保存会覆盖那次改动。
                <button type="button" class="btn ghost small" @click="adoptIncomingModelRoles">载入最新</button>
              </p>
              <nav class="model-purpose-nav" aria-label="模型用途" role="tablist">
                <span class="model-purpose-caption">常用</span>
                <template v-for="item in modelNavItems" :key="item.kind === 'row' ? item.role.key : 'secondary-toggle'">
                  <span v-if="item.kind === 'group'" class="model-purpose-caption model-purpose-group-caption">细分用途<small v-if="secondaryModelRolesProblemCount" class="warn-text">{{ secondaryModelRolesProblemCount }} 异常</small></span>
                  <button
                    v-else
                    :id="`model-purpose-${item.role.key}`"
                    type="button"
                    role="tab"
                    class="model-purpose-tab"
                    :class="{ active: selectedModelRole === item.role.key, muted: !modelPurposeHealth(item.role.key) }"
                    :aria-selected="selectedModelRole === item.role.key"
                    :aria-controls="`model-purpose-panel-${item.role.key}`"
                    :tabindex="selectedModelRole === item.role.key ? 0 : -1"
                    :title="modelPurposeHealthTitle(item.role.key)"
                    @click="selectedModelRole = item.role.key"
                    @keydown="(event) => onModelPurposeKeydown(item.role.key, event)"
                  >
                    <span class="model-health-dot" :class="modelPurposeHealth(item.role.key) || 'none'" aria-hidden="true"></span>
                    <span class="model-purpose-name">{{ modelPurposeLabel(item.role.key) }}</span>
                    <small :class="{ 'warn-text': modelPurposeStatus(item.role.key).problem }">{{ modelPurposeStatus(item.role.key).text }}</small>
                  </button>
                </template>
              </nav>
              <div class="model-allocation-panels">
                <div
                  v-for="role in visibleModelRoleRows"
                  v-show="selectedModelRole === role.key"
                  :id="`model-purpose-panel-${role.key}`"
                  :key="role.key"
                  class="model-role-block"
                  role="tabpanel"
                  :aria-labelledby="`model-purpose-${role.key}`"
                >
                  <!-- 标题、调度方式、添加按钮压成一行；调度说明放进下拉框的悬停提示，不再单占一行。
                       只有一个模型时不显示调度方式。「跟随对话」是表里的一行，不另设来源下拉框。 -->
                  <div class="model-purpose-heading">
                    <div class="model-purpose-heading-main">
                      <h3>{{ modelPurposeLabel(role.key) }}</h3>
                      <AppSelect v-if="roleForm[role.key] && !modelRoleInherited(role.key) && modelRoleRoutes(role.key).length > 1" :id="`model-strategy-${role.key}`" class="model-heading-select" aria-label="调度方式" :title="modelRoutingDescription(role.key)" :model-value="effectiveModelRoutingStrategy(role.key)" :options="modelRoutingStrategiesFor(role.key)" @update:model-value="(value) => setRoleRoutingStrategy(role.key, value)" />
                    </div>
                    <span class="cluster" style="gap: 6px">
                      <button v-if="isMediaRole(role.key) && roleForm[role.key]" type="button" class="btn ghost small" @click="clearRole(role.key)">停用</button>
                      <button v-if="!roleSingleRoute(role.key) || !modelRoleRoutes(role.key).length" class="btn small primary" type="button" @click="openModelRouteEditor(role.key)">
                        <Plus :size="14" aria-hidden="true" />添加
                      </button>
                    </span>
                  </div>
                  <!-- 没单独配置的用途也画成表里的一行，写明默认跟着谁走；添加模型后这一行换成真正的候选。 -->
                  <!-- 向量嵌入可以像视频生成一样不启用：这一行的开关、编辑弹窗里的「不启用」都改这一档；语义检索开关不动，开着也只按关键词搜。 -->
                  <div v-if="modelRoleInherited(role.key) || (embeddingOff(role.key) && !roleForm[role.key]?.model)" class="model-route-table-wrap">
                    <table class="model-route-table" :aria-label="`${modelPurposeLabel(role.key)}模型列表`">
                      <colgroup><col class="model-route-order-col" /><col /><template v-if="role.key === 'embedding'"><col class="model-route-enable-col" /><col class="model-route-actions-col" /></template></colgroup>
                      <tbody>
                        <tr class="model-route-list-row model-route-default-row" :class="{ 'is-disabled': embeddingOff(role.key) }">
                          <td class="model-route-order-cell"><span class="model-route-order-number">1</span></td>
                          <td class="model-route-identity">
                            <span class="model-route-line">
                              <GitBranch :size="13" class="model-route-follow-icon" aria-hidden="true" />
                              <strong class="model-route-follow-name">{{ embeddingOff(role.key) ? "未启用" : modelInheritedText(role.key) }}</strong>
                              <span class="model-route-provider">{{ embeddingOff(role.key) ? "不调用向量模型，搜聊天记录只按关键词" : modelInheritedHint(role.key) }}</span>
                            </span>
                          </td>
                          <template v-if="role.key === 'embedding'">
                            <td class="model-route-enable-cell"><AppSwitch :model-value="!embeddingOff(role.key)" :aria-label="`${role.label}启用`" compact @update:model-value="(value) => setEmbeddingOff(!value)" /></td>
                            <td class="model-route-actions"><button class="btn icon-only small ghost" type="button" :aria-label="`选择${role.label}模型`" title="选择模型，或选自动 / 不启用" @click="openModelRouteEditor(role.key)"><Pencil :size="14" aria-hidden="true" /></button></td>
                          </template>
                        </tr>
                      </tbody>
                    </table>
                  </div>
                  <template v-else>
                    <div v-if="modelRoleRoutes(role.key).length > 6" class="model-list-toolbar">
                      <div class="model-list-search">
                        <Search :size="14" aria-hidden="true" />
                        <input v-model="modelRouteSearch" class="input" :aria-label="`搜索${modelPurposeLabel(role.key)}模型`" placeholder="搜索模型或提供商" />
                      </div>
                      <AppSelect :id="`model-status-filter-${role.key}`" v-model="modelRouteStatusFilter" :options="modelRouteStatusOptions" />
                      <button class="btn icon-only small ghost" type="button" title="刷新运行状态" aria-label="刷新模型运行状态" :disabled="modelHealthLoading" @click="loadModelHealth">
                        <RefreshCw :size="14" :class="{ spinning: modelHealthLoading }" aria-hidden="true" />
                      </button>
                    </div>
                    <div class="model-route-table-wrap">
                      <table class="model-route-table" :aria-label="`${modelPurposeLabel(role.key)}模型列表`">
                        <!-- 列宽写在 colgroup 上：只有一个模型时表头会藏起来，不能靠表头撑列宽。 -->
                        <colgroup><col class="model-route-order-col" /><col /><col v-if="roleForm[role.key]?.routing_strategy === 'weighted'" class="model-route-weight-col" /><col class="model-route-enable-col" /><col class="model-route-actions-col" /></colgroup>
                        <thead :class="{ 'visually-hidden': modelRoleRoutes(role.key).length < 2 && roleForm[role.key]?.routing_strategy !== 'weighted' }"><tr><th class="model-route-order-col" scope="col">顺序</th><th scope="col">模型</th><th v-if="roleForm[role.key]?.routing_strategy === 'weighted'" class="model-route-weight-col" scope="col">权重</th><th class="model-route-enable-col" scope="col">启用</th><th class="model-route-actions-col" scope="col">操作</th></tr></thead>
                        <tbody>
                          <template v-for="item in groupedModelRoutes(role.key)" :key="`${role.key}-${item.index}`">
                          <tr v-if="item.groupLabel" class="model-route-group-row"><td :colspan="roleForm[role.key]?.routing_strategy === 'weighted' ? 5 : 4"><strong>{{ item.groupLabel }}</strong><span>{{ item.groupHint }}</span></td></tr>
                          <tr
                            class="model-route-list-row"
                            :data-route-slot="`${role.key}:${item.index}`"
                            :class="{ ...routeDragClasses(role.key, item.index), 'is-disabled': item.route.disabled || embeddingOff(role.key) }"
                            @dragover="(event) => onRouteDragOver(role.key, item.index, event)"
                            @drop="(event) => onRouteDrop(role.key, item.index, event)"
                          >
                            <td class="model-route-order-cell">
                              <button v-if="routeReorderable(role.key)" class="model-route-handle" type="button" draggable="true" :data-route-handle="`${role.key}-${item.index}`" :title="modelRouteSearch || modelRouteStatusFilter !== 'all' ? '筛选时无法调整顺序，请先清除筛选' : '拖动或按上下方向键调整顺序'" :disabled="!!modelRouteSearch || modelRouteStatusFilter !== 'all'" :aria-label="`${role.label}：模型 ${item.index + 1}，按上下方向键调整顺序`" @dragstart="(event) => { if (modelRouteSearch || modelRouteStatusFilter !== 'all') event.preventDefault(); else onRouteDragStart(role.key, item.index, event); }" @dragend="onRouteDragEnd" @pointerdown="(event) => onRouteHandlePointerDown(role.key, item.index, event)" @keydown="(event) => onRouteHandleKeydown(role.key, item.index, event)"><GripVertical :size="14" aria-hidden="true" /><span>{{ item.index + 1 }}</span></button>
                              <span v-else class="model-route-order-number">{{ item.index + 1 }}</span>
                            </td>
                            <td class="model-route-identity">
                              <span class="model-route-line">
                                <GitBranch v-if="item.route.follow_chat" :size="13" class="model-route-follow-icon" aria-hidden="true" />
                                <span v-else class="model-health-dot" :class="modelRouteHealth(role.key, item.route).className" :title="modelRouteHealth(role.key, item.route).title" aria-hidden="true"></span>
                                <button v-if="item.route.follow_chat" class="model-route-model-name model-route-follow-name" type="button" title="查看对话的模型配置" @click="selectedModelRole = 'chat'">跟随对话</button>
                                <button v-else class="model-route-model-name mono" type="button" :title="item.route.model" @click="openModelRouteEditor(role.key, item.index)">{{ item.route.model || '请选择模型' }}</button>
                                <span class="model-route-provider"><Layers v-if="item.route.group" :size="12" aria-hidden="true" />{{ modelRouteProviderLabel(item.route) }}</span>
                                <span v-if="role.key === 'image' && imageRouteSupportsAnimation(item.route)" class="badge model-route-capability" title="要动图（GIF）时只会用标了「动图」的模型">动图</span>
                              </span>
                              <!-- 模型名下面统一一行小字：冷却、近期失败时写状态（带「立即恢复」），否则写上次调用；
                                   刚点过测试再接一段测试结果。每个有模型的行都有这一行，行高一致。 -->
                              <span v-if="!item.route.follow_chat && item.route.model" class="model-route-meta">
                                <span v-if="modelRouteHealth(role.key, item.route).className === 'warn' || modelRouteHealth(role.key, item.route).className === 'err'" class="model-route-alert" :class="modelRouteHealth(role.key, item.route).className">
                                  {{ shortHealthLabel(modelRouteHealth(role.key, item.route).label) }}
                                  <button v-if="modelRouteCanRecover(role.key, item.route)" class="model-route-recover" type="button" title="立即恢复：清除故障与冷却记录" :aria-label="`立即恢复${role.label}模型 ${item.index + 1}`" :disabled="modelHealthLoading" @click="recoverModelRoute(role.key, item.route)">立即恢复</button>
                                </span>
                                <span v-else class="model-route-last-call" :class="modelRouteLastCall(role.key, item.route).className" :title="modelRouteLastCall(role.key, item.route).title">{{ modelRouteLastCall(role.key, item.route).label }}</span>
                                <span v-if="modelRouteTestResult(role.key, item.route)" class="model-route-test" :class="modelRouteTestResult(role.key, item.route)?.className" :title="modelRouteTestResult(role.key, item.route)?.detail">{{ modelRouteTestResult(role.key, item.route)?.label }}</span>
                              </span>
                            </td>
                            <td v-if="roleForm[role.key]?.routing_strategy === 'weighted'" class="model-route-weight-cell">
                              <span v-if="modelRouteIsStandby(role.key, item.index)" class="muted">—</span>
                              <AppNumberInput v-else :model-value="item.route.weight || 1" :min="1" :max="1000" :label="`${role.label}模型 ${item.index + 1} 权重`" :disabled="item.route.disabled" compact @update:model-value="(value) => setRoleRouteWeight(role.key, item.index, value)" />
                            </td>
                            <td class="model-route-enable-cell"><AppSwitch :model-value="role.key === 'embedding' ? !embeddingOff(role.key) : !item.route.disabled" :aria-label="`${role.label}模型 ${item.index + 1} 启用`" compact @update:model-value="(value) => role.key === 'embedding' ? setEmbeddingOff(!value) : setRoleRouteDisabled(role.key, item.index, !value)" /></td>
                            <td class="model-route-actions"><button v-if="modelRouteTestable(role.key, item.route)" class="btn icon-only small ghost" type="button" :aria-label="`测试调用${role.label}模型 ${item.index + 1}`" :title="role.key === 'image' ? '测试生图：填写提示词并预览图片' : '测试调用：自定义消息并查看回复'" :disabled="modelRouteTestResult(role.key, item.route)?.running" @click="testModelRoute(role.key, item.route)"><Play :size="14" aria-hidden="true" /></button><button v-if="!item.route.follow_chat" class="btn icon-only small ghost" type="button" :aria-label="`编辑${role.label}模型 ${item.index + 1}`" title="编辑模型" @click="openModelRouteEditor(role.key, item.index)"><Pencil :size="14" aria-hidden="true" /></button><button class="btn icon-only small ghost" type="button" :aria-label="`删除${role.label}模型 ${item.index + 1}`" title="删除模型" @click="removeRoleRoute(role.key, item.index)"><Trash2 :size="14" aria-hidden="true" /></button></td>
                          </tr>
                          </template>
                          <tr v-if="!filteredModelRoutes(role.key).length"><td :colspan="roleForm[role.key]?.routing_strategy === 'weighted' ? 5 : 4" class="model-list-empty">{{ modelRoleRoutes(role.key).length ? '没有匹配的模型' : '还没有配置模型，点击「添加模型」开始。' }}<button v-if="modelRoleRoutes(role.key).length" class="btn ghost small" type="button" @click="clearModelRouteFilters">清除筛选</button></td></tr>
                        </tbody>
                      </table>
                    </div>
                  </template>
                <!-- 主备切换要一眼看得出：现在实际先用哪一个、为什么不是主模型、最近什么时候切过。 -->
                <div v-if="roleForm[role.key] && !modelRoleInherited(role.key) && modelRoleRoutes(role.key).length > 1" class="model-role-current" :class="modelRoleCurrent(role.key).className">
                  <p><strong>{{ modelRoleCurrent(role.key).title }}</strong><span v-if="modelRoleCurrent(role.key).detail">{{ modelRoleCurrent(role.key).detail }}</span></p>
                  <ul v-if="modelRoleSwitches(role.key).length" class="model-role-switches" aria-label="最近的主备切换">
                    <li v-for="entry in modelRoleSwitches(role.key)" :key="entry.id" :title="entry.detail || entry.message"><time :datetime="entry.created_at">{{ formatRelative(entry.created_at) }}</time>{{ entry.message }}</li>
                  </ul>
                </div>
                <p v-if="role.key === 'image' && roleForm[role.key] && !roleForm[role.key]?.follow_chat && modelRoleRoutes(role.key).length && !imageAnimationAvailable()" class="model-role-note">没有启用的模型能出动图，群友要 GIF 时会直接说做不了。要支持就加一个 gpt-image-2.6，或在「提供商」里给模型勾上「动图」。</p>
                <p v-if="(role.key === 'tts' || role.key === 'stt') && roleForm[role.key] && !builtinSpeechAPIs[roleForm[role.key]?.profile_id ?? '']" class="model-role-note" title="各后备提供商使用自己的参数；提供商没配语音参数时，已有插槽参数继续生效。">接口、音色在「提供商 → 语音」里配置。</p>
                <p v-if="role.key === 'video' && roleForm[role.key]" class="model-role-note" title="各后备提供商使用自己的设置；提供商没配视频参数时，已有插槽参数继续生效。">接口格式、分辨率和时长在「提供商 → 视频」里配置。</p>
                <div v-if="isMediaRole(role.key) && roleForm[role.key]" class="model-role-params">
                  <label v-for="field in mediaParamFieldsFor(role.key)" :key="field.key" class="field" :class="{ 'model-role-param-wide': field.multiline }">
                    <span>{{ field.label }}</span>
                    <AppSelect
                      v-if="field.options"
                      :model-value="mediaParamValue(role.key, field.key)"
                      :options="field.options"
                      :placeholder="field.placeholder"
                      @update:model-value="(value) => setMediaParam(role.key, field.key, value)"
                    />
                    <textarea
                      v-else-if="field.multiline"
                      class="input"
                      rows="3"
                      :value="mediaParamValue(role.key, field.key)"
                      :placeholder="field.placeholder"
                      @change="(event) => setMediaParam(role.key, field.key, (event.target as HTMLTextAreaElement).value)"
                    />
                    <input
                      v-else
                      class="input"
                      :value="mediaParamValue(role.key, field.key)"
                      :placeholder="field.placeholder"
                      @change="(event) => setMediaParam(role.key, field.key, (event.target as HTMLInputElement).value)"
                    />
                    <span v-if="field.hint" class="hint">{{ field.hint }}</span>
                  </label>
                </div>
                <!-- 超时和看图方式平时不用动，收成一行摘要；超时填错时自动展开。 -->
                <details v-if="role.key === 'chat'" class="model-role-extras" :open="chatExtrasOpen || modelRequestTimeoutInvalid" @toggle="chatExtrasOpen = ($event.target as HTMLDetailsElement).open">
                  <summary>超时 {{ modelRequestTimeoutSummary }} · 看图 {{ imageInputModeLabel }}<span>修改</span></summary>
                <div class="model-role-params model-request-timeout">
                  <div class="field">
                    <label for="bot-model-request-timeout">单次模型请求超时（秒）</label>
                    <input id="bot-model-request-timeout" v-model.number="modelRequestTimeoutDraft" class="input" type="number" min="0" :max="maximumModelRequestTimeoutSeconds" step="0.001" inputmode="decimal" aria-describedby="bot-model-request-timeout-hint" />
                    <span id="bot-model-request-timeout-hint" class="hint" title="每次模型请求的最长时间，包含流式接收；0 表示用默认的 5 分钟。每次重试、每个候选各自重新计时，超时就换下一个候选，直到候选全部试完，整条调用不另设总期限。提供商自己配的更短超时仍会先生效。已发送或提交的输出不会因超时重新生成或切换模型。此设置由当前机器人所有文本模型用途共享，不限制整段工具执行；图片生成按提供商的图片超时计时（未配置时同样是 5 分钟），语音和视频任务不受影响。">0 为默认 5 分钟；每次请求单独计时，超时换下一个模型。</span>
                  </div>
                </div>
                <!-- 图片交付方式：对话模型怎么看图，所以跟着对话这一档。 -->
                <div class="model-role-params">
                  <label class="field">
                    <span>看图方式</span>
                    <AppSelect
                      :model-value="form.image_input_mode ?? 'auto'"
                      :options="imageInputModeOptions"
                      @update:model-value="(value) => { if (form) form.image_input_mode = value as ImageInputMode; }"
                    />
                  </label>
                </div>
                </details>
                  <AppDisclosure :id="`model-description-${role.key}`" class="model-purpose-description" title="用途与调度说明">
                    <p>{{ role.description }}</p>
                    <p v-if="!roleSingleRoute(role.key)">拖动模型即可调整调用顺序，具体选择方式由调度模式决定。</p>
                    <p v-if="!isMediaRole(role.key) && role.key !== 'image' && role.key !== 'embedding'">调用失败时会自动重试或切换；冷却规则在页面底部统一设置。</p>
                  </AppDisclosure>
                </div>
              </div>
            </div>
          </section>

          <!-- 联网搜索：每台机器人自己的开关、来源顺序与参数。提供商本身在「提供商」页统一管理。 -->
          <section class="card">
            <div class="card-header">
              <h2>联网搜索</h2>
              <span class="badge" :class="form.web_search_override?.disabled ? '' : 'accent'">{{ searchSummary }}</span>
            </div>
            <div class="card-body stack">
              <SearchRoutingPanel :model-value="form.web_search_override" @update:model-value="(value) => { if (form) form.web_search_override = value; }" />
            </div>
          </section>

          <!-- 模型调用 -->
          <section class="card">
            <div class="card-header">
              <h2>模型调用</h2>
              <span class="badge" :class="form.llm_streaming_enabled ? 'accent' : ''">
                {{ form.llm_streaming_enabled ? "流式" : "非流式" }}
              </span>
            </div>
            <div class="card-body form-grid">
              <div class="field wide">
                <AppSwitch v-model="form.llm_streaming_enabled">流式调用模型（默认开启）</AppSwitch>
                <span class="hint">边生成边接收，Telegram 私聊能看到回复逐字出现；服务不支持时自动关掉。</span>
              </div>
              <div class="field">
                <label for="bot-model-disclosure">谁能问出所用模型</label>
                <AppSelect
                  id="bot-model-disclosure"
                  :model-value="form.model_disclosure ?? 'everyone'"
                  :options="disclosureOptions"
                  @update:model-value="(value) => { if (form) form.model_disclosure = value as 'owner' | 'everyone'; }"
                />
                <span class="hint">选「仅主人」后，其他人问起会含糊带过。</span>
              </div>
              <div class="field">
                <label for="bot-repository-disclosure">谁能问出项目地址</label>
                <AppSelect
                  id="bot-repository-disclosure"
                  :model-value="form.repository_disclosure ?? 'everyone'"
                  :options="disclosureOptions"
                  @update:model-value="(value) => { if (form) form.repository_disclosure = value as 'owner' | 'everyone'; }"
                />
                <span class="hint">选「仅主人」后，其他人问起不给链接。</span>
              </div>
            </div>
          </section>

          <!-- 聊天内模型管理：主人专用的开关，平时用不上，排在模型分配和调用参数之后。 -->
          <section class="card">
            <div class="card-header">
              <h2>聊天内模型管理</h2>
              <span class="badge" :class="form.owner_llm_config_enabled ? 'accent' : ''">
                {{ form.owner_llm_config_enabled ? "已启用" : "未启用" }}
              </span>
            </div>
            <div class="card-body form-grid">
              <div class="field wide">
                <AppSwitch v-model="form.owner_llm_config_enabled">允许主人在聊天中修改提供商和模型</AppSwitch>
                <span class="hint">保存前会校验模型是否可用。</span>
              </div>
            </div>
          </section>

          <!-- 自动恢复是机器人级通用规则，放在模型页最下面，避免每个用途重复展示。 -->
          <section class="card model-recovery-policy">
            <div class="card-header">
              <div>
                <h2>自动恢复规则</h2>
                <span class="card-sub">文本用途共用</span>
              </div>
              <span class="badge" :class="modelRecoveryIsCustom() ? 'accent' : ''">{{ modelRecoveryIsCustom() ? '自定义' : '默认' }}</span>
            </div>
            <div class="card-body">
              <div class="form-grid model-recovery-grid">
                <label class="field"><span>瞬时错误重试次数</span><AppNumberInput :model-value="modelRecoveryPolicy().transient_retries" :min="0" :max="3" :show-controls="false" label="瞬时错误重试次数" @update:model-value="(value) => setModelRecoveryPolicyField('transient_retries', value)" /><span class="hint">遇到限流、服务器出错或断连时，先在同一个模型上重试几次。</span></label>
                <label class="field"><span>重试间隔（毫秒）</span><AppNumberInput :model-value="modelRecoveryPolicy().retry_delay_milliseconds" :min="0" :max="10000" :show-controls="false" label="重试间隔" @update:model-value="(value) => setModelRecoveryPolicyField('retry_delay_milliseconds', value)" /></label>
                <label class="field"><span>连续失败几次后冷却</span><AppNumberInput :model-value="modelRecoveryPolicy().failures_before_cooldown ?? 3" :min="1" :max="10" :show-controls="false" label="连续失败几次后冷却" @update:model-value="(value) => setModelRecoveryPolicyField('failures_before_cooldown', value)" /><span class="hint">连续失败到这个次数，这个模型暂停一段时间不用。</span></label>
                <label class="field"><span>瞬时错误首次冷却（秒）</span><AppNumberInput :model-value="modelRecoveryPolicy().transient_cooldown_seconds" :min="0" :max="3600" :show-controls="false" label="瞬时错误首次冷却" @update:model-value="(value) => setModelRecoveryPolicyField('transient_cooldown_seconds', value)" /></label>
                <label class="field"><span>限流/鉴权首次冷却（秒）</span><AppNumberInput :model-value="modelRecoveryPolicy().status_cooldown_seconds" :min="0" :max="86400" :show-controls="false" label="限流鉴权首次冷却" @update:model-value="(value) => setModelRecoveryPolicyField('status_cooldown_seconds', value)" /></label>
                <label class="field"><span>单次冷却上限（秒）</span><AppNumberInput :model-value="modelRecoveryPolicy().max_cooldown_seconds" :min="1" :max="86400" :show-controls="false" label="单次冷却上限" @update:model-value="(value) => setModelRecoveryPolicyField('max_cooldown_seconds', value)" /></label>
              </div>
              <div class="model-recovery-actions">
                <AppSwitch :model-value="modelRecoveryPolicy().respect_retry_after" @update:model-value="(value) => setModelRecoveryPolicyField('respect_retry_after', value)">优先采用上游 Retry-After</AppSwitch>
                <button v-if="modelRecoveryIsCustom()" class="btn small ghost" type="button" @click="resetModelRecoveryPolicy">恢复默认规则</button>
              </div>
              <p class="hint">密钥失效或额度用完时立即暂停，恢复后又失败则暂停更久。</p>
            </div>
          </section>
        </div>

        <div v-show="editorTab === 'behavior'" class="stack">
          <!-- 触发：什么情况下算在叫它。 -->
          <section class="card">
            <div class="card-header">
              <div>
                <h2>触发</h2>
                <span class="card-sub">什么情况下算在叫它</span>
              </div>
            </div>
            <div class="card-body form-grid">
              <div class="field wide">
                <label for="bot-triggers">群聊触发词</label>
                <input id="bot-triggers" v-model="triggersDraft" class="input" placeholder="miku, Diana 嘉然 然然" />
                <span class="hint">支持空格、逗号、顿号、分号分隔；完整短语用双引号包住，例如 “Hey Diana”。</span>
                <span v-if="parseTriggerWords(triggersDraft).length" class="hint">已识别 {{ parseTriggerWords(triggersDraft).length }} 个触发词：{{ parseTriggerWords(triggersDraft).join(" · ") }}</span>
                <span class="hint">群聊中 @ 机器人或消息里出现触发词会触发；已准入的私聊会触发。</span>
              </div>
              <div class="field wide">
                <label for="bot-trigger-mode">触发词匹配</label>
                <AppSelect
                  id="bot-trigger-mode"
                  :model-value="form.group_trigger_mode ?? 'smart'"
                  :options="triggerModeOptions"
                  @update:model-value="(value) => { if (form) form.group_trigger_mode = value as AliasTriggerMode; }"
                />
                <span class="hint">
                  智能：出现触发词就回，但「「Diana」这名字挺好听」这类把触发词整个引起来的引述不算呼叫。
                  严格：还要求触发词出现在句首或句尾。宽松：出现即回，连引述也算。
                </span>
              </div>
              <div v-if="currentPlatform === 'telegram'" class="field wide">
                <label class="switch">
                  <input v-model="form.telegram_suppress_bot_messages" type="checkbox" />
                  <span class="track" aria-hidden="true"></span>
                  <span class="switch-label">自动抑制 Telegram Bot 消息</span>
                </label>
                <span class="hint">默认开启。其他机器人的消息只在话里提到它时才回，不要求 @；拿不准就不回。</span>
              </div>
            </div>
          </section>

          <!-- 接话：没人叫它的时候开不开口。它回答的是「在这个群里多主动」，跟她是谁无关。 -->
          <section class="card">
            <div class="card-header">
              <div>
                <h2>接话</h2>
                <span class="card-sub">没人叫它的时候开不开口</span>
              </div>
            </div>
            <div class="card-body form-grid">
              <div class="field wide">
                <ParticipationControls :key="form.id" :model-value="form.participation" :criteria="form.proactive_reply_extra_criteria" criteria-optional @update:model-value="setParticipation" @update:criteria="value => { if (form) form.proactive_reply_extra_criteria = value; }" />
              </div>
              <div v-if="form.participation?.trigger_mode !== 'rules' && form.participation?.trigger_mode !== 'random'" class="field wide participation-prompt">
                <label>接话评分提示词</label>
                <span class="hint">两个框连起来就是判断「要不要接话」用的提示词，改完可以在下面预览。</span>
                <div class="participation-prompt-part">
                  <span class="participation-prompt-title">回应提问</span>
                  <span class="hint">开头部分：怎么判断别人是不是在跟它说话。</span>
                  <PromptSectionsEditor name="回应提问提示词" title-prefix="接话评分 · " :keys="relevancePromptKeys" :model-value="form.prompt_overrides" @update:model-value="value => { if (form) form.prompt_overrides = value; }" />
                </div>
                <div class="participation-prompt-part">
                  <span class="participation-prompt-title">主动闲聊</span>
                  <span class="hint">结尾部分：闲聊时怎么打分、输出格式等。</span>
                  <PromptSectionsEditor name="主动闲聊提示词" title-prefix="接话评分 · " :keys="chatPromptKeys" :model-value="form.prompt_overrides" @update:model-value="value => { if (form) form.prompt_overrides = value; }" />
                </div>
                <ParticipationPromptPreview :config="form" />
              </div>
              <div class="field wide">
                <label>手动标记的机器人（本机所有群）</label>
                <BotMarkerList :key="form.id" v-model="form.marked_bot_ids" />
              </div>
            </div>
          </section>
          <section class="card">
            <div class="card-header"><div><h2>随机复读</h2><span class="card-sub">群友复读时偶尔跟一句</span></div></div>
            <div class="card-body"><RandomRepeatControls v-model="form.random_repeat" /></div>
          </section>


          <!-- 回复怎么发：长短、分条、换行、发送前过滤、打字节奏、合并转发、引用和 @。 -->
          <section class="card">
            <div class="card-header">
              <div>
                <h2>回复怎么发</h2>
                <span class="card-sub">发送细节按习惯调，默认值即推荐值</span>
              </div>
            </div>
            <div class="card-body form-grid">
              <div class="field">
                <label class="switch">
                  <input :checked="!form.markdown_to_plain" type="checkbox" @change="(event) => { if (form) form.markdown_to_plain = !(event.target as HTMLInputElement).checked; }" />
                  <span class="track" aria-hidden="true"></span>
                  <span class="switch-label">发送 Markdown</span>
                </label>
                <span class="hint">{{ richTextPlatform ? "当前平台能渲染 Markdown，默认开启；关闭后去掉标记，改发纯文本。" : "当前平台只发纯文本，默认关闭，标记会先转成纯文本再发。" }}<template v-if="!richTextPlatform && !form.markdown_to_plain">当前已开启，回复里的 ** 和 # 会原样发出。</template></span>
              </div>
              <div v-if="currentPlatform === 'telegram'" class="field wide">
                <label class="switch">
                  <input v-model="form.telegram_rich_messages" type="checkbox" />
                  <span class="track" aria-hidden="true"></span>
                  <span class="switch-label">Rich Messages 富消息</span>
                </label>
                <span class="hint">默认关闭。开启后只有带标题、列表或表格的回复才用 Telegram 原生富消息，普通聊天照常发。部分客户端会显示「不支持」，先确认自己的客户端能正常显示再开。</span>
              </div>
              <template v-if="currentPlatform === 'qq-official'">
                <div class="field">
                  <label class="switch">
                    <input v-model="form.qq_official_input_notify" type="checkbox" />
                    <span class="track" aria-hidden="true"></span>
                    <span class="switch-label">单聊显示「对方正在输入」</span>
                  </label>
                  <span class="hint">默认关闭。回复前显示「正在输入」，最长 60 秒。可能占用每条消息的回复次数，回复多的场景慎开。</span>
                </div>
                <div class="field">
                  <label for="bot-qq-keyboard-template">按钮模板 ID</label>
                  <input id="bot-qq-keyboard-template" v-model.trim="form.qq_official_keyboard_template" class="input mono" placeholder="留空不挂" autocomplete="off" />
                  <span class="hint">填 q.qq.com 审核通过的按钮模板 ID。回复没带按钮时，挂上这组固定按钮。</span>
                </div>
              </template>
              <div class="field">
                <label for="bot-maxinput">单次输入上限（字符）</label>
                <input id="bot-maxinput" v-model.number="form.max_input_chars" class="input" inputmode="numeric" />
                <span class="hint">超长消息只给模型看开头这么多字，需要时它会再去读全文。留空不限制，填写时至少 1000。</span>
              </div>
              <div class="field">
                <label for="bot-maxreply">单条回复上限（字符）</label>
                <input id="bot-maxreply" v-model.number="form.max_reply_chars" class="input" inputmode="numeric" />
              </div>
              <div class="field wide">
                <label class="switch">
                  <input v-model="form.natural_reply_split_enabled" type="checkbox" />
                  <span class="track" aria-hidden="true"></span>
                  <span class="switch-label">允许多条发送</span>
                </label>
                <span class="hint">允许把一次回复拆成几条消息发出，更像真人聊天；普通换行默认不拆，要按行拆就开下面的换行分条。关闭后每次只发一条。</span>
              </div>
              <div class="field wide">
                <label class="switch">
                  <input v-model="form.reply_line_split_enabled" type="checkbox" :disabled="!form.natural_reply_split_enabled" />
                  <span class="track" aria-hidden="true"></span>
                  <span class="switch-label">换行分条发送</span>
                </label>
                <span class="hint">每一行单独发一条；列表、表格和代码块不拆开。需要先开「允许多条发送」；闲聊插话、或本轮要求一条发送时不拆。</span>
              </div>
              <div class="field wide">
                <label class="switch">
                  <input v-model="form.reply_preserve_line_breaks" type="checkbox" />
                  <span class="track" aria-hidden="true"></span>
                  <span class="switch-label">保留普通段落换行</span>
                </label>
                <span class="hint">关闭后，普通文字的换行会合成一段；列表、表格和代码块不受影响。</span>
              </div>
              <div class="field wide">
                <label>回复过滤正则</label>
                <div class="reply-filter-list">
                  <div v-for="(_, index) in replyFilterRulesDraft" :key="index" class="reply-filter-row">
                    <input
                      v-model="replyFilterRulesDraft[index]"
                      class="input mono"
                      type="text"
                      spellcheck="false"
                      :aria-label="`回复过滤正则第 ${index + 1} 条`"
                      placeholder="一条 Go 正则，例如 ～+$"
                    />
                    <button class="btn small" type="button" :aria-label="`删除第 ${index + 1} 条`" @click="removeReplyFilterRule(index)">删除</button>
                  </div>
                  <p v-if="!replyFilterRulesDraft.length" class="muted reply-filter-empty">还没有规则，回复原样发送。</p>
                </div>
                <div class="reply-filter-actions">
                  <button class="btn small" type="button" @click="addReplyFilterRule('')">添加规则</button>
                  <button class="btn small" type="button" :disabled="replyFilterResetBusy" @click="resetReplyFilterRules">{{ replyFilterResetBusy ? "恢复中…" : "恢复默认" }}</button>
                  <button class="btn small" type="button" @click="openReplyFilterAssist">AI 帮写</button>
                  <button class="btn small" type="button" @click="replyFilterTestOpen = !replyFilterTestOpen">{{ replyFilterTestOpen ? "收起测试" : "测试" }}</button>
                </div>
                <div v-if="replyFilterTestOpen" class="reply-filter-test">
                  <textarea
                    v-model="replyFilterSample"
                    class="textarea"
                    rows="3"
                    aria-label="测试用的回复样例"
                    placeholder="贴一段回复样例，看看上面的规则会删掉什么"
                  ></textarea>
                  <div class="reply-filter-actions">
                    <button class="btn small primary" type="button" :disabled="replyFilterTestBusy || !replyFilterSample.trim()" @click="runReplyFilterTest">
                      {{ replyFilterTestBusy ? "测试中…" : "用当前规则测试" }}
                    </button>
                  </div>
                  <template v-if="replyFilterTestResult">
                    <ul class="reply-filter-steps">
                      <li v-for="(step, index) in replyFilterTestResult.steps" :key="index">
                        <code>{{ step.rule }}</code>
                        <span v-if="step.error" class="reply-filter-error">{{ step.error }}</span>
                        <span v-else-if="step.removed.length">删掉 {{ step.removed.map((item) => `「${item}」`).join("、") }}</span>
                        <span v-else class="muted">没命中</span>
                      </li>
                    </ul>
                    <span class="hint">发出去的样子</span>
                    <pre class="reply-filter-result">{{ replyFilterTestResult.result || "（整条被删光，这一轮不发送）" }}</pre>
                  </template>
                </div>
                <span class="hint">回复里匹配到的内容发送前删掉，每行一条正则，适合去掉改不掉的口头禅。整条被删光就不发。点「恢复默认」可找回默认规则。</span>
              </div>
              <div class="field wide">
                <label>分条正则</label>
                <div class="reply-filter-list">
                  <div v-for="(_, index) in replySplitRulesDraft" :key="index" class="reply-filter-row reply-split-row">
                    <input
                      v-model="replySplitRulesDraft[index]"
                      class="input mono"
                      type="text"
                      spellcheck="false"
                      :aria-label="`分条正则第 ${index + 1} 条`"
                      placeholder="一条 Go 正则，命中处另起一条消息"
                    />
                    <button class="btn small" type="button" :aria-label="`删除分条正则第 ${index + 1} 条`" @click="replySplitRulesDraft.splice(index, 1)">删除</button>
                  </div>
                  <p v-if="!replySplitRulesDraft.length" class="muted reply-filter-empty">还没有规则，只按分条标记和换行设置分条。</p>
                </div>
                <div class="reply-filter-actions">
                  <button class="btn small" type="button" @click="addReplySplitRule">添加规则</button>
                  <button class="btn small" type="button" :disabled="replySplitResetBusy" @click="resetReplySplitRules">{{ replySplitResetBusy ? "恢复中…" : "恢复默认" }}</button>
                </div>
                <span class="hint">回复里匹配到的位置另起一条发送，每行一条正则。需要先开「允许多条发送」。点「恢复默认」可找回默认规则。</span>
              </div>
              <div class="field wide">
                <label class="switch">
                  <input v-model="form.typing_delay_enabled" type="checkbox" />
                  <span class="track" aria-hidden="true"></span>
                  <span class="switch-label">模拟打字延时</span>
                </label>
                <span class="hint">连发多条时，按下一条的字数停顿一会儿，像真人边打字边发。</span>
              </div>
              <div class="field">
                <label for="bot-interval">分段发送间隔（毫秒）</label>
                <input id="bot-interval" v-model.number="form.send_chunk_interval_ms" class="input" inputmode="numeric" placeholder="留空按 1200" />
                <span class="hint">连发多条之间至少停多久，发太快容易被平台风控。</span>
              </div>
              <div class="field">
                <label for="bot-typing-speed">打字速度（毫秒/字）</label>
                <input id="bot-typing-speed" v-model.number="form.typing_delay_per_char_ms" class="input" type="number" min="1" max="1000" step="1" inputmode="numeric" placeholder="留空按 100" :disabled="!form.typing_delay_enabled" />
                <span class="hint">每个字等多久。100 约等于一秒十个字；越大越慢。</span>
              </div>
              <div v-if="isOneBotPlatform" class="field wide">
                <label class="switch">
                  <input v-model="form.forward_reply_enabled" type="checkbox" @change="onForwardReplyToggle" />
                  <span class="track" aria-hidden="true"></span>
                  <span class="switch-label">长回复改用合并转发卡片</span>
                </label>
                <span class="hint">开了允许多条发送时，回复太长或条数太多就收进一张合并转发卡片发出，避免刷屏。仅 OneBot 支持。</span>
              </div>
              <div v-if="isOneBotPlatform && form.forward_reply_enabled" class="field">
                <label for="bot-forward-len">合并转发字数</label>
                <input id="bot-forward-len" v-model.number="form.forward_reply_threshold" class="input" type="number" min="1" step="1" inputmode="numeric" placeholder="留空不按字数触发" />
                <span class="hint">回复超过这么多字就改发卡片，默认 240。</span>
              </div>
              <div v-if="isOneBotPlatform && form.forward_reply_enabled" class="field">
                <label for="bot-forward-chunks">合并转发块数</label>
                <input id="bot-forward-chunks" v-model.number="form.forward_reply_chunk_threshold" class="input" type="number" min="1" step="1" inputmode="numeric" placeholder="留空不按块数触发" />
                <span class="hint">回复超过这么多条就改发卡片，默认 5（即 6 条起）。</span>
              </div>
              <div class="field">
                <label for="bot-reply-reference-mode">群聊引用原消息</label>
                <AppSelect
                  id="bot-reply-reference-mode"
                  :model-value="form.reply_reference_mode ?? 'auto'"
                  :options="replyReferenceModeOptions"
                  @update:model-value="(value) => { if (form) form.reply_reference_mode = value as 'on' | 'off' | 'auto'; }"
                />
                <span class="hint">默认「让模型自己决定」：只有话题跳转或隔轮回应时才引用。</span>
              </div>
              <div class="field">
                <label for="bot-mention-user-mode">群聊 @ 发送者</label>
                <AppSelect
                  id="bot-mention-user-mode"
                  :model-value="form.mention_user_mode ?? 'auto'"
                  :options="mentionUserModeOptions"
                  @update:model-value="(value) => { if (form) form.mention_user_mode = value as 'on' | 'off' | 'auto'; }"
                />
                <span class="hint">默认「让模型自己决定」：群里还有别人在说话时才 @，一对一接话时不带。</span>
              </div>
              <div class="field">
                <label for="bot-sticker-reply-order">表情发送顺序</label>
                <AppSelect
                  id="bot-sticker-reply-order"
                  :model-value="form.sticker_reply_order ?? 'before'"
                  :options="stickerReplyOrderOptions"
                  @update:model-value="(value) => { if (form) form.sticker_reply_order = value as 'before' | 'after' | 'auto'; }"
                />
                <span class="hint">回复带表情时，表情先发还是文字先发。表情没来得及准备好时会跳过，先发文字。</span>
              </div>
              <div class="field">
                <label for="bot-reply-merge-confidence">合并回复置信度阈值（%）</label>
                <input id="bot-reply-merge-confidence" v-model.number="form.reply_merge_confidence_percent" class="input" type="number" min="1" max="100" step="1" inputmode="numeric" placeholder="75" />
                <span class="hint">对方在机器人回复前又补了一句时，把它并进同一次回复。数值越低越容易合并，留空默认 75。</span>
              </div>
            </div>
          </section>

          <!-- 准入与限额：在哪工作、谁能叫动它、什么时候停、回多少。 -->
          <section class="card">
            <div class="card-header">
              <div>
                <h2>准入与限额</h2>
                <span class="card-sub">在哪些群工作、满足什么条件才回复、回多少</span>
              </div>
            </div>
            <div class="card-body form-grid">
              <div class="field wide">
                <label>在哪些群工作</label>
                <p class="hint">
                  逐群开关在<a href="#" @click.prevent="navigate('groups')">群管理</a>里：一个群一个开关，还能一键全开全关，以及设定新加入的群默认工不工作。
                </p>
              </div>
              <div class="field wide">
                <label for="bot-private-admission-mode">私聊准入模式</label>
                <AppSelect
                  id="bot-private-admission-mode"
                  :model-value="privateAdmissionMode"
                  :options="privateAdmissionModeOptions"
                  @update:model-value="setPrivateAdmissionMode($event as 'disabled' | 'all' | 'owner_only' | 'whitelist')"
                />
                <span class="hint">谁私聊机器人会得到回复，默认仅主人；其他人的私聊直接忽略。选「仅主人」前先在上面填好主人账号（QQ 官方机器人走「绑定主人」）。</span>
              </div>
              <div v-if="privateAdmissionMode === 'whitelist'" class="field wide">
                <label for="bot-private-allowed-users">私聊白名单</label>
                <IdChipInput
                  input-id="bot-private-allowed-users"
                  v-model="privateAllowedUsers"
                  placeholder="填用户 ID 后回车"
                />
                <span class="hint">仅这些用户（和主人）的私聊会得到响应；名单外一律静默忽略。</span>
              </div>
              <div class="field wide">
                <ReplyGateForm v-model="globalGate" id-prefix="bot-gate" :supports-group-level="isOneBotPlatform" hide-group-level :profile="form.id" />
                <p v-if="isOneBotPlatform" class="hint">
                  群等级门槛在<a href="#" @click.prevent="navigate('groups')">群管理</a>里，和逐群开关放在一起；它仍然生效，主人豁免也仍然绕过它。
                </p>
              </div>
              <div class="field wide">
                <label class="switch">
                  <input v-model="form.muted_reply_pause_enabled" type="checkbox" />
                  <span class="track" aria-hidden="true"></span>
                  <span class="switch-label">被禁言时暂停回复</span>
                </label>
                <span class="hint">
                  机器人在群里被禁言（或全员禁言且机器人不是管理员）期间，消息照常记入上下文和记忆，但不生成回复（回复判断默认也不做），
                  也不白发再重试。解禁后从新消息开始回复，禁言期间的消息不补发。禁言和解禁会记在事件页的「通知」里。
                  关闭后按原来的方式照常生成和重试。
                </span>
              </div>
              <div v-if="form.muted_reply_pause_enabled" class="field wide">
                <label>暂停期间照常执行</label>
                <div class="stack">
                  <label class="switch">
                    <input v-model="form.muted_image_description_enabled" type="checkbox" />
                    <span class="track" aria-hidden="true"></span>
                    <span class="switch-label">图片识别成文字</span>
                  </label>
                  <label class="switch">
                    <input v-model="form.muted_voice_transcription_enabled" type="checkbox" />
                    <span class="track" aria-hidden="true"></span>
                    <span class="switch-label">语音转文字</span>
                  </label>
                  <label class="switch">
                    <input v-model="form.muted_reply_judgment_enabled" type="checkbox" />
                    <span class="track" aria-hidden="true"></span>
                    <span class="switch-label">回复判断</span>
                  </label>
                </div>
                <span class="hint">
                  图片识别和语音转文字默认开，解禁后历史里的图片、语音有文字，上下文才完整；关掉能省下这段时间的费用。
                  回复判断默认关：判断了也发不出去。打开后照常判断，该回的消息在事件页记为「判断该回，但禁言中未发送」，不生成也不发送。
                </span>
              </div>
              <div class="field">
                <label for="bot-call-quota">模型额度 · 5 小时调用次数</label>
                <input id="bot-call-quota" v-model.number="form.model_call_quota" class="input" type="number" min="0" step="1" inputmode="numeric" placeholder="留空不限" />
                <span class="hint">每个群 5 小时内最多调用模型多少次，各群分开算，主人不受限。群管理里单独设置过的群以群设置为准。</span>
              </div>
              <div class="field">
                <label for="bot-daily-limit-tz">生图、视频次数 · 重置时区</label>
                <AppSelect id="bot-daily-limit-tz" :model-value="form.daily_limit_timezone ?? ''" @update:model-value="form.daily_limit_timezone = $event" :options="timezoneOptions(form.daily_limit_timezone, '跟随机器人时区')" searchable search-placeholder="搜索城市、地区或 UTC 偏移" />
                <span class="hint">每天次数在这个时区的零点清零，留空跟随机器人时区。</span>
              </div>
              <div class="field wide">
                <div class="form-grid">
                  <div class="field">
                    <label for="bot-image-group-limit">生图次数 · 每群每天</label>
                    <input id="bot-image-group-limit" v-model.number="form.image_generation_daily_group_limit" class="input" type="number" min="0" step="1" inputmode="numeric" placeholder="留空不限" />
                    <span class="hint">每个群每天最多出几次图，改图也算，失败的不算。群管理里单独设置过的群以群设置为准。</span>
                  </div>
                  <div class="field">
                    <label for="bot-image-user-limit">生图次数 · 每人每天</label>
                    <input id="bot-image-user-limit" v-model.number="form.image_generation_daily_user_limit" class="input" type="number" min="0" step="1" inputmode="numeric" placeholder="留空不限" />
                    <span class="hint">每个人每天最多出几次图，群聊私聊合计，主人不受限。</span>
                  </div>
                  <div class="field">
                    <label for="bot-image-cooldown">生图冷却（秒）</label>
                    <input id="bot-image-cooldown" v-model.number="form.image_generation_cooldown_seconds" class="input" type="number" min="0" max="86400" step="1" placeholder="0 不冷却" />
                    <span class="hint">同一个人两次出图至少隔多少秒，主人不受限，填 0 不限制。</span>
                  </div>
                </div>
              </div>
              <div class="field wide">
                <div class="form-grid">
                  <div class="field">
                    <label for="bot-video-group-limit">视频次数 · 每群每天</label>
                    <input id="bot-video-group-limit" v-model.number="form.video_generation_daily_group_limit" class="input" type="number" min="0" step="1" inputmode="numeric" placeholder="留空不限" />
                    <span class="hint">每个群每天最多生成几段视频。提交成功就算一次，之后失败也算（已经计费）。群管理里单独设置过的群以群设置为准。</span>
                  </div>
                  <div class="field">
                    <label for="bot-video-user-limit">视频次数 · 每人每天</label>
                    <input id="bot-video-user-limit" v-model.number="form.video_generation_daily_user_limit" class="input" type="number" min="0" step="1" inputmode="numeric" placeholder="留空不限" />
                    <span class="hint">每个人每天最多生成几段视频，群聊私聊合计，和出图分开算，主人不受限。</span>
                  </div>
                  <div class="field">
                    <label for="bot-video-cooldown">视频冷却（秒）</label>
                    <input id="bot-video-cooldown" v-model.number="form.video_generation_cooldown_seconds" class="input" type="number" min="0" max="86400" step="1" placeholder="0 不冷却" />
                    <span class="hint">同一个人两次生成视频至少隔多少秒，主人不受限，填 0 不限制。</span>
                  </div>
                </div>
              </div>
            </div>
          </section>

          <section class="card">
            <div class="card-header">
              <div>
                <h2>入群欢迎</h2>
              </div>
              <span class="badge" :class="form.welcome_enabled ? 'accent' : ''">{{ form.welcome_enabled ? "已开启" : "未开启" }}</span>
            </div>
            <div class="card-body form-grid">
              <div class="field wide">
                <label class="switch">
                  <input v-model="form.welcome_enabled" type="checkbox" />
                  <span class="track" aria-hidden="true"></span>
                  <span class="switch-label">开启入群欢迎</span>
                </label>
                <span v-if="currentPlatform === 'telegram'" class="hint">Telegram 群开了「隐藏入群消息」或人数太多不再显示入群提示时，机器人要是群管理员才知道有人进群。</span>
              </div>
              <div v-if="form.welcome_enabled" class="field">
                <label for="bot-welcome-mode">欢迎词模式</label>
                <AppSelect
                  id="bot-welcome-mode"
                  :model-value="form.welcome_mode ?? 'fixed'"
                  :options="welcomeModeOptions"
                  @update:model-value="(value) => { if (form) form.welcome_mode = value as BotProfileConfig['welcome_mode']; }"
                />
              </div>
              <div v-if="form.welcome_enabled" class="field wide">
                <label for="bot-welcome">欢迎语</label>
                <textarea id="bot-welcome" v-model="form.welcome_message" class="textarea" rows="2"></textarea>
              </div>
              <div v-if="form.welcome_enabled && (form.welcome_mode ?? 'fixed') !== 'fixed'" class="field wide">
                <label for="bot-welcome-templates">欢迎词模板池</label>
                <textarea
                  id="bot-welcome-templates"
                  v-model="welcomeTemplatesDraft"
                  class="textarea"
                  rows="3"
                  placeholder="每行一条候选，发送时随机抽一条；可用 {nickname} 昵称、{user_id} 账号、{group} 群名、{group_id} 群号。LLM 模式冷却或失败时也从这里回落。"
                ></textarea>
              </div>
              <div v-if="form.welcome_enabled && (form.welcome_mode ?? 'fixed') === 'llm'" class="field">
                <label for="bot-welcome-cooldown">LLM 欢迎冷却（秒/群）</label>
                <input
                  id="bot-welcome-cooldown"
                  v-model.number="form.welcome_llm_cooldown_seconds"
                  class="input"
                  inputmode="numeric"
                  placeholder="默认 300"
                />
                <span class="hint">同一个群两次用模型写欢迎词至少隔多少秒；冷却期间改用模板或自定义欢迎词，都没配就不欢迎。</span>
              </div>
            </div>
          </section>

          <!-- 试验：没人找她时自己在群里或给主人先说一句，规则见 proactive_messaging.go。 -->
          <section v-if="form.proactive_messaging" class="card">
            <div class="card-header">
              <div>
                <h2>主动开口</h2>
                <span class="card-sub">试验功能 · 冷场或主人好久没来时自己先说一句</span>
              </div>
              <span class="badge" :class="form.proactive_messaging.enabled ? 'accent' : ''">{{ form.proactive_messaging.enabled ? "已开启" : "未开启" }}</span>
            </div>
            <div class="card-body form-grid">
              <div class="field wide">
                <label class="switch">
                  <input v-model="form.proactive_messaging.enabled" type="checkbox" />
                  <span class="track" aria-hidden="true"></span>
                  <span class="switch-label">开启主动开口（试验）</span>
                </label>
                <span class="hint">群里冷场时，机器人会自己找话题聊几句，没什么可说就不发。对所有群生效，不想要的群在群管理里单独关。</span>
              </div>
              <template v-if="form.proactive_messaging.enabled">
                <div v-if="proactiveGroupIDs.length" class="field wide">
                  <label>主动开口的群</label>
                  <span class="hint">旧版设置只对这 {{ proactiveGroupIDs.length }} 个群开：{{ proactiveGroupIDs.join("、") }}。改为所有群后，不想要的群到群管理里单独关；保存后生效。</span>
                  <div><button type="button" class="btn small" @click="proactiveGroupsDraft = ''">改为所有群</button></div>
                </div>
                <div class="field wide">
                  <label class="switch">
                    <input v-model="form.proactive_messaging.search_news" type="checkbox" />
                    <span class="track" aria-hidden="true"></span>
                    <span class="switch-label">群里冷场时联网找新鲜事聊</span>
                  </label>
                  <span class="hint">开口时搜一条群友可能感兴趣的新闻来聊，需要开着联网搜索插件；群里订了 RSS 话题池时先用池里的条目，不再搜索。</span>
                </div>
                <div class="field">
                  <label for="bot-proactive-group-idle">群里冷场多久后开口（分钟）</label>
                  <input id="bot-proactive-group-idle" v-model.number="form.proactive_messaging.group_idle_minutes" class="input" type="number" min="30" max="10080" step="10" inputmode="numeric" placeholder="默认 120" />
                  <span class="hint">之前有人在聊、安静了这么久才算冷场；说了没人接就不再说。</span>
                </div>
                <div class="field">
                  <label for="bot-proactive-daily">每个会话每天最多几次</label>
                  <input id="bot-proactive-daily" v-model.number="form.proactive_messaging.daily_limit" class="input" type="number" min="1" max="10" step="1" inputmode="numeric" placeholder="默认 2" />
                  <span class="hint">每个群、主人私聊各自计数，一次开口拆成几条气泡也只算一次。</span>
                </div>
                <div class="field wide">
                  <label class="switch">
                    <input v-model="form.proactive_messaging.owner_enabled" type="checkbox" />
                    <span class="track" aria-hidden="true"></span>
                    <span class="switch-label">主动找主人私聊</span>
                  </label>
                  <span v-if="!form.owner_id?.trim()" class="hint">还没填主人账号，填了才知道该找谁。</span>
                </div>
                <div v-if="form.proactive_messaging.owner_enabled" class="field">
                  <label for="bot-proactive-owner-idle">主人多久没来后开口（小时）</label>
                  <input id="bot-proactive-owner-idle" v-model.number="form.proactive_messaging.owner_idle_hours" class="input" type="number" min="1" max="336" step="1" inputmode="numeric" placeholder="默认 8" />
                  <span class="hint">主人没回可以再追一次，等的时间翻倍；连着两次没回就停，等主人下次说话。</span>
                </div>
                <div class="field">
                  <label for="bot-proactive-quiet-start">免打扰开始</label>
                  <input id="bot-proactive-quiet-start" v-model="form.proactive_messaging.quiet_start" class="input" type="time" />
                </div>
                <div class="field">
                  <label for="bot-proactive-quiet-end">免打扰结束</label>
                  <input id="bot-proactive-quiet-end" v-model="form.proactive_messaging.quiet_end" class="input" type="time" />
                  <span class="hint">按机器人时区，可以跨夜；开始和结束设成同一时间表示不设免打扰。</span>
                </div>
              </template>
            </div>
          </section>

          <!-- 安全：账号风险审核、拒答话术和撤回回复。 -->
          <section class="card">
            <div class="card-header">
              <div>
                <h2>安全与审核</h2>
              </div>
              <span class="badge" :class="form.reply_account_safety_audit_master_enabled ? 'accent' : ''">{{ form.reply_account_safety_audit_master_enabled ? "账号安全审核已开启" : "账号安全审核已关闭" }}</span>
            </div>
            <div class="card-body form-grid">
              <div class="field wide">
                <label class="switch">
                  <input v-model="form.reply_account_safety_audit_master_enabled" type="checkbox" />
                  <span class="track" aria-hidden="true"></span>
                  <span class="switch-label">启用账号安全审核</span>
                </label>
                <span class="hint">
                  检查主动和直接回复是否存在账号风险，群配置可单独覆盖。安全置信度低于 10% 时拦下不发，拿不准时放行。
                  关闭只停用账号安全检查，空转、拒答和对话收尾仍按各自规则处理；其中空转、疲劳和群里叫停改在回复发出后再判，不再拖慢回复。发送前审核不检查准确度或答非所问。
                </span>
              </div>
              <div class="field wide">
                <label class="switch">
                  <input v-model="form.reply_account_safety_audit_private_enabled" type="checkbox" :disabled="!form.reply_account_safety_audit_master_enabled" />
                  <span class="track" aria-hidden="true"></span>
                  <span class="switch-label">私聊也审核账号安全</span>
                </label>
                <span class="hint">
                  默认只审群聊。私聊是一对一对话，关闭后私聊回复不再为账号安全多等一次审核；私聊收尾和空转判断照常进行。
                </span>
              </div>
              <div class="field wide">
                <label class="switch">
                  <input v-model="form.reply_image_audit_enabled" type="checkbox" />
                  <span class="track" aria-hidden="true"></span>
                  <span class="switch-label">审核发出的图片</span>
                </label>
                <span class="hint">
                  机器人发出的表情包、生成图、插件和转发卡片里的图片，发出前先交给识图模型按账号安全规则逐张检查。没通过的图不发，原位置写一句说明，说法跟着下面的「拒答话术」，同条文字照常发出。
                  每条带图的消息要多等一次识图调用，同一张图 24 小时内只审一次；审核失败时放行。主人触发的不审，私聊跟随上面的私聊开关。
                  语音不另审：发出的语音都由已经审过的文字合成。
                </span>
              </div>
              <div class="field wide">
                <label for="bot-account-safety-prompt">账号安全审核规则</label>
                <textarea
                  id="bot-account-safety-prompt"
                  v-model="accountSafetyRulesDraft"
                  class="textarea"
                  rows="14"
                ></textarea>
                <span class="hint">发送前检查回复会不会给账号惹麻烦（封号、风控），这里写检查规则。改回内置原文就继续跟随系统默认。</span>
              </div>
              <div class="field wide participation-prompts">
                <div class="participation-prompt-part">
                  <span class="participation-prompt-title">审核提示词</span>
                  <span class="hint">审核用的是普通对话模型时，按这段检查要不要发。</span>
                  <PromptSectionsEditor name="发送前审核提示词" title-prefix="发送前审核 · " :keys="auditPromptKeys" :model-value="form.prompt_overrides" @update:model-value="value => { if (form) form.prompt_overrides = value; }" />
                </div>
                <div class="participation-prompt-part">
                  <span class="participation-prompt-title">判断表</span>
                  <span class="hint">审核模型是只做判断的分类模型时，用这张问题表代替上面那段。</span>
                  <PromptSectionsEditor name="发送前审核判断表" title-prefix="审核判断 · " :keys="auditDecisionPromptKeys" :model-value="form.prompt_overrides" @update:model-value="value => { if (form) form.prompt_overrides = value; }" />
                </div>
              </div>
              <div class="field wide">
                <label for="bot-refusal-strategy">拒答话术</label>
                <AppSelect
                  id="bot-refusal-strategy"
                  :model-value="form.refusal_strategy ?? 'smart'"
                  :options="refusalStrategyOptions"
                  @update:model-value="(value) => { if (form) form.refusal_strategy = value as RefusalStrategy; }"
                />
                <span class="hint">
                  机器人决定不正面回答时说什么。说明为什么不能答，本身可能就是那句会出事的话——
                  一句「这个话题涉及敏感政治，我不方便讲」把触发点原样复述了一遍，风险比闭嘴还大。
                  除「说明原因」外的档位都不会点名或影射触发拒答的具体内容。模型拒答标志不向用户展示。
                  图片没通过审核时那句说明也按这一档：说明原因写风险类别，智能和尽量改写只说未通过账号安全审核，模糊拒答只说图片发不了。
                </span>
              </div>
              <div class="field wide">
                <label class="switch">
                  <input v-model="form.recall_reply_auto_delete_enabled" type="checkbox" />
                  <span class="track" aria-hidden="true"></span>
                  <span class="switch-label">查看撤回消息后自动撤回回复</span>
                </label>
                <span class="hint">默认关闭。开启后，仅查看撤回记录产生的回复会在设定时间后撤回。</span>
              </div>
              <div v-if="form.recall_reply_auto_delete_enabled" class="field">
                <label for="bot-recall-delete-delay">回复保留时间（秒）</label>
                <input
                  id="bot-recall-delete-delay"
                  v-model.number="form.recall_reply_auto_delete_delay_seconds"
                  class="input"
                  type="number"
                  min="1"
                  :max="maximumRecallReplyAutoDeleteDelaySeconds"
                  step="1"
                  inputmode="numeric"
                />
                <span class="hint">可设置 1–{{ maximumRecallReplyAutoDeleteDelaySeconds }} 秒。</span>
              </div>
            </div>
          </section>

          <section class="card">
            <div class="card-header">
              <div>
                <h2>防空转与暂停响应</h2>
                <span class="card-sub">少回单条消息，或暂停一段时间；主人不受影响</span>
              </div>
            </div>
            <div class="card-body form-grid">
              <div class="field wide">
                <label class="switch">
                  <input v-model="form.bot_reply_loop_detection_enabled" type="checkbox" />
                  <span class="track" aria-hidden="true"></span>
                  <span class="switch-label">空转和疲劳</span>
                </label>
                <span class="hint">同时开启空转检测和回复疲劳。反复聊没新意的话题时，机器人会少回几句；有新内容或提问照常回。</span>
                <span class="hint">空转累计达标时，是否暂停回复由下面的开关决定；疲劳只跳过单条，不会暂停。</span>
              </div>
              <div v-if="form.bot_reply_loop_detection_enabled" class="field">
                <label for="bot-fatigue-limit">疲劳阈值</label>
                <input
                  id="bot-fatigue-limit"
                  v-model.number="form.reply_fatigue_limit"
                  class="input"
                  type="number"
                  min="0.1"
                  step="0.1"
                  inputmode="decimal"
                />
                <span class="hint">
                  对同一个人一轮又长又没新意的来回约涨 0.6，短句和有目的的几乎不涨，随时间消退。攒到阈值才开始判断这条要不要回。默认
                  {{ defaultReplyFatigueLimit }}，调高更耐聊。
                </span>
              </div>
              <div class="field wide">
                <label class="switch">
                  <input v-model="form.reply_suppression_enabled" type="checkbox" />
                  <span class="track" aria-hidden="true"></span>
                  <span class="switch-label">临时响应屏蔽</span>
                </label>
                <span class="hint">空转或拒答累计达标，或私聊中对方要求停止时，一段时间内不再回复该账号。</span>
                <span class="hint">关闭后不再暂停账号；回复疲劳仍可能跳过单条消息。</span>
              </div>
              <template v-if="form.reply_suppression_enabled">
                <div class="field">
                  <label for="bot-suppression-min">暂停最短时长（分钟）</label>
                  <input
                    id="bot-suppression-min"
                    v-model.number="form.reply_suppression_min_minutes"
                    class="input"
                    type="number"
                    min="1"
                    :max="maximumReplySuppressionMinutes"
                    step="1"
                    inputmode="numeric"
                  />
                  <span class="hint">暂停时长随机取，默认 {{ defaultReplySuppressionMinMinutes }}–{{ defaultReplySuppressionMaxMinutes }} 分钟。</span>
                </div>
                <div class="field">
                  <label for="bot-suppression-max">暂停最长时长（分钟）</label>
                  <input
                    id="bot-suppression-max"
                    v-model.number="form.reply_suppression_max_minutes"
                    class="input"
                    type="number"
                    min="1"
                    :max="maximumReplySuppressionMinutes"
                    step="1"
                    inputmode="numeric"
                  />
                  <span class="hint">两项相同则固定时长，最长 {{ maximumReplySuppressionMinutes }} 分钟。</span>
                </div>
              </template>
              <div v-if="form.reply_suppression_enabled" class="field">
                <label for="bot-refusal-threshold">拒答几次后暂停</label>
                <input
                  id="bot-refusal-threshold"
                  v-model.number="form.reply_refusal_threshold"
                  class="input"
                  type="number"
                  min="1"
                  :max="maximumReplySuppressionThreshold"
                  step="1"
                  inputmode="numeric"
                />
                <span class="hint">30 分钟内累计，默认 {{ defaultReplyRefusalThreshold }} 次。</span>
              </div>
              <div v-if="form.reply_suppression_enabled && form.bot_reply_loop_detection_enabled" class="field">
                <label for="bot-loop-threshold">空转几次后暂停</label>
                <input
                  id="bot-loop-threshold"
                  v-model.number="form.bot_reply_loop_threshold"
                  class="input"
                  type="number"
                  min="1"
                  :max="maximumReplySuppressionThreshold"
                  step="1"
                  inputmode="numeric"
                />
                <span class="hint">30 分钟内累计，默认 {{ defaultBotReplyLoopThreshold }} 次。</span>
              </div>
            </div>
          </section>

          <!-- 出错与重试：发送失败怎么重试、出错时要不要在聊天里说一声。 -->
          <section class="card">
            <div class="card-header">
              <div>
                <h2>出错与重试</h2>
                <span class="card-sub">发送失败怎么重试，出错时在聊天里怎么说</span>
              </div>
            </div>
            <div class="card-body form-grid">
              <div class="field wide">
                <label class="switch">
                  <input v-model="form.error_notify_enabled" type="checkbox" />
                  <span class="track" aria-hidden="true"></span>
                  <span class="switch-label">出错时在聊天里提示</span>
                </label>
                <span class="hint">
                  生图、改图失败时按原因（安全审核、限流、超时、鉴权、模型名等）说明并附处理建议。关闭后仍保留完整事件记录和运行日志，只是不把错误发进聊天。账号安全拦下的回复也走这个开关：提示会用机器人自己的口吻说，
                  并且不会复述被拦下的内容或风险类别；改写用的模型调用失败时退回固定文案。
                </span>
              </div>
              <div v-if="form.error_notify_enabled" class="field">
                <label for="bot-errprefix">错误提示前缀</label>
                <input id="bot-errprefix" v-model="form.error_reply_prefix" class="input" placeholder="出错了：" />
              </div>
              <div v-if="!form.error_notify_enabled" class="field">
                <label class="switch">
                  <input v-model="form.error_persona_reply_enabled" type="checkbox" />
                  <span class="track" aria-hidden="true"></span>
                  <span class="switch-label">出错时仍用人设回一句</span>
                </label>
                <span class="hint">默认关闭。回复出错时用人设的口吻说一句没接住，不把报错发给群友。</span>
              </div>
              <div class="field wide">
                <label>发送失败重试</label>
                <span class="hint">消息没发出去时自动重发，最多发 3 次（含第一次）。</span>
              </div>
              <div v-for="field in sendRetryFields" :key="field.key" class="field">
                <label :for="`bot-${field.key}`">{{ field.label }}</label>
                <input
                  :id="`bot-${field.key}`"
                  v-model.number="form[field.key]"
                  class="input"
                  type="number"
                  :min="field.min"
                  :max="field.max"
                  step="1"
                  inputmode="numeric"
                  :placeholder="`默认 ${field.fallback}`"
                />
                <span class="hint">{{ field.hint }}</span>
              </div>
            </div>
          </section>


        </div>

        <div v-show="editorTab === 'persona'" class="stack">
          <SoulEditor
            ref="soulEditor"
            :model-value="form.system_prompt ?? ''"
            :fallback-name="personaDisplayName"
            @update:model-value="value => { if (form) form.system_prompt = value; }"
            @generate="openPersonaComposer"
            @world-book="nodes => { worldBookNodes = nodes; }"
          />

          <section class="card">
            <div class="card-header">
              <div>
                <h2>回复口吻</h2>
                <span class="card-sub">单独控制最后怎么说，不改变回答内容</span>
              </div>
              <span class="badge" :class="form.reply_composer === 'maibot' ? 'accent' : ''">{{ form.reply_composer === "maibot" ? "已启用" : "跟随 SOUL.md" }}</span>
            </div>
            <div class="card-body form-grid">
              <div class="field wide">
                <AppSwitch
                  :model-value="form.reply_composer === 'maibot'"
                  @update:model-value="value => { if (form) form.reply_composer = value ? 'maibot' : undefined; }"
                >
                  单独设置回复口吻
                </AppSwitch>
                <span class="hint">想好要说什么之后，再按下面的口吻改写一遍，只改说法不改内容。改写用的模型在「模型」标签的「回复口吻」里选。</span>
              </div>
              <div v-if="form.reply_composer === 'maibot'" class="field wide">
                <ReplyToneEditor v-model="replyToneDraft" />
              </div>
            </div>
          </section>

          <!-- 自述只在这里开关；写下的条目在「小窝 → 自述」里看和删。 -->
          <section class="card">
            <div class="card-header">
              <div>
                <h2>自述</h2>
                <span class="card-sub">它自己记下的关于自己的观察，跨群生效</span>
              </div>
              <button v-if="form.self_note_enabled" class="btn small" type="button" @click="navigate('self-notes')">查看自述</button>
            </div>
            <div class="card-body form-grid">
              <div class="field wide">
                <label class="switch">
                  <input v-model="form.self_note_enabled" type="checkbox" />
                  <span class="track" aria-hidden="true"></span>
                  <span class="switch-label">允许它写自述</span>
                </label>
                <span class="hint">默认关闭。让它把自己注意到的说话习惯和毛病记下来，之后照着改。记下的内容在「小窝 → 自述」里查看和删除。</span>
              </div>
            </div>
          </section>

          <section class="card">
            <div class="card-header">
              <div>
                <h2>小窝</h2>
                <span class="card-sub">属于她自己的空间：零花钱、愿望单和房间</span>
              </div>
            </div>
            <div class="card-body form-grid">
              <div class="field wide">
                <label class="switch">
                  <input v-model="form.own_space_enabled" type="checkbox" />
                  <span class="track" aria-hidden="true"></span>
                  <span class="switch-label">给她一个小窝</span>
                </label>
                <span class="hint">默认关闭。开启后可以在「小窝」里给她发零花钱、看账本。只是虚拟的，不涉及真实支付。</span>
              </div>
              <div v-if="form.own_space_enabled" class="field">
                <label for="bot-wallet-auto-approve">单笔审批门槛（元）</label>
                <input id="bot-wallet-auto-approve" v-model.number="walletAutoApproveDraft" class="input" type="number" min="0" step="0.01" inputmode="decimal" placeholder="默认 200；0：每笔都确认" />
                <span class="hint">单笔花费到这个数就先私聊问主人，填 0 每笔都问。</span>
              </div>
            </div>
          </section>

          <section class="card">
            <div class="card-header">
              <div>
                <h2>动态</h2>
                <span class="card-sub">它在「小窝 → 动态」里发的动态和日记，以及评论区的互动</span>
              </div>
            </div>
            <div class="card-body form-grid">
              <div class="field wide">
                <label class="switch">
                  <input v-model="form.feed_auto_reply_enabled" type="checkbox" />
                  <span class="track" aria-hidden="true"></span>
                  <span class="switch-label">主人评论后自动回复</span>
                </label>
                <span class="hint">默认关闭。你在动态下评论后，它会回你一两句，每天最多 50 条。每条评论会调用一次模型。</span>
              </div>
            </div>
          </section>

          <!-- 拟人化：情绪、风格学习、戳一戳。都是「更像一个人」的可选行为，默认全关。 -->
          <section class="card">
            <div class="card-header">
              <div>
                <h2>拟人化</h2>
                <span class="card-sub">情绪、群内口癖和戳一戳——让它更像群里的一个人</span>
              </div>
            </div>
            <div class="card-body form-grid">
              <div class="field wide">
                <label class="switch">
                  <input v-model="form.mood_enabled" type="checkbox" />
                  <span class="track" aria-hidden="true"></span>
                  <span class="switch-label">情绪系统</span>
                </label>
                <span class="hint">
                  心情随相处涨落：默认就是开心（语气轻快、爱接梗）；被骂得多了会暂时回到人设本来的语气，不会变低落，没人再惹它两三个小时就自己回到开心。
                  复用关系评估的结果，不多花一次模型调用；只影响语气，不影响回答质量，重启后回到平静。
                </span>
              </div>
              <div class="field wide">
                <label class="switch">
                  <input v-model="form.expression_learning_enabled" type="checkbox" />
                  <span class="track" aria-hidden="true"></span>
                  <span class="switch-label">风格学习</span>
                </label>
                <span class="hint">
                  每个群大约一天学一次：让后台模型读最近的群友消息，写一小段这个群怎么说话（口头禅和梗的意思、句子长短、标点和表情习惯、怎么互相调侃），回复时带上，让它越来越像这个群的人。
                  学到的在「群管理」里编辑群时能看到，可以手动改或重新学。另外每天把各群的笔记归纳成一段整体风格，给还没学到的群和私聊用。每个群每天多一次后台模型调用，整体风格再多一次；关掉或不回复的群不学。
                </span>
              </div>
              <div v-if="form.expression_learning_enabled && !creating && form.id" class="field wide">
                <GroupStylePanel :profile-id="form.id" :group-id="GLOBAL_STYLE_GROUP_ID" />
              </div>
              <div class="field wide">
                <label class="switch">
                  <input v-model="form.style_filter_enabled" type="checkbox" />
                  <span class="track" aria-hidden="true"></span>
                  <span class="switch-label">不学怪话</span>
                </label>
                <span class="hint">
                  学群友说话时，脏话骂人、黄段子和擦边、歧视引战，以及认爹认妈、发癫复读这类崩人设的烂梗不跟着学。管风格笔记和平时「照着群友的腔调说话」两处；群友的消息照常看，只是不学这几类。
                  已经学到的风格笔记不会重写，回复时一样生效。每个群可以在「群管理」里单独开关。
                </span>
              </div>
              <div class="field wide">
                <label for="bot-style-filter-rules">自定义不学的话</label>
                <textarea
                  id="bot-style-filter-rules"
                  v-model="form.style_filter_rules"
                  class="textarea"
                  rows="3"
                  :disabled="!form.style_filter_enabled"
                  placeholder="一行一条，例如：&#10;别学「典」「急了」这类嘲讽梗&#10;别跟着叫人「老婆」"
                ></textarea>
                <span class="hint">除了上面几类，再补充一些不想让它学的说法，一行一条，最多 20 条。</span>
              </div>
              <div class="field wide">
                <label class="switch">
                  <input v-model="form.poke_reply_enabled" type="checkbox" />
                  <span class="track" aria-hidden="true"></span>
                  <span class="switch-label">戳一戳回应</span>
                </label>
                <span class="hint">被戳一戳时回一句（仅 OneBot）。同一个人连着戳只回一次。</span>
              </div>
            </div>
          </section>

          <!-- 世界书本身是全局一棵、所有机器人共用，条目在「档案 → 世界书」里编辑；
               这里只留跟着这台机器人走的开关。 -->
          <section class="card">
            <div class="card-header">
              <div>
                <h2>世界书</h2>
                <span class="card-sub">机器人所处世界的设定集：常驻设定每轮都带上，触发式设定聊到才出现</span>
              </div>
              <button class="btn small" type="button" @click="navigate('world-book')">
                编辑世界书{{ worldBookNodes.length ? ` · ${worldBookNodes.length} 条` : "" }}
                <ChevronRight :size="14" aria-hidden="true" />
              </button>
            </div>
            <div class="card-body form-grid">
              <div class="field wide">
                <label class="switch">
                  <input v-model="form.world_book_enabled" type="checkbox" />
                  <span class="track" aria-hidden="true"></span>
                  <span class="switch-label">这台机器人使用世界书</span>
                </label>
                <span class="hint">世界书所有机器人共用一本，在「记忆 → 世界书」里编辑；这里只决定这台机器人用不用。</span>
              </div>
            </div>
          </section>

        </div>

        <!-- 上下文：分同一个窗口的几件事放在一起。工具档位原来在扩展页，那一排标签
             其余几项都是「装了什么」，只有它是「这些东西占多少预算」，和这里的几个
             上限才是一回事。 -->
        <div v-show="editorTab === 'context'" class="stack">
          <section class="card">
            <div class="card-header">
              <h2>每轮带什么</h2>
            </div>
            <div class="card-body form-grid">
              <div class="field wide">
                <span class="hint">每次回复会带上最近的聊天记录、记忆和工具结果，总量不超过下面的「单次请求上下文上限」。想看某一轮具体带了什么，去<a href="#" @click.prevent="navigate('events')">运行记录</a>里。</span>
              </div>
              <div class="field">
                <label for="bot-maxcontext">单次请求上下文上限</label>
                <input id="bot-maxcontext" v-model.number="form.max_context_tokens" class="input" inputmode="numeric" placeholder="留空跟随模型窗口" />
                <span class="hint">一次调用最多带多少 token 上下文进去。留空按提供商配置档的模型窗口，填了只会收紧不会放宽。</span>
              </div>
              <div class="field wide">
                <ReplyContextChart :profile="form.id || ''" />
              </div>
            </div>
          </section>

          <!-- 媒体预处理：决定图片、视频如何转成可供上下文使用的文字。用哪个模型在「模型」页。 -->
          <section class="card">
            <div class="card-header">
              <div>
                <h2>媒体预处理</h2>
                <span class="card-sub">收到图片和视频时先在后台读一遍</span>
              </div>
            </div>
            <div class="card-body form-grid">
              <div class="field wide">
                <label class="switch">
                  <input v-model="form.auto_image_description" type="checkbox" />
                  <span class="track" aria-hidden="true"></span>
                  <span class="switch-label">自动生成图片描述</span>
                </label>
              </div>
              <div class="field wide">
                <label class="switch">
                  <input v-model="form.auto_video_preprocess" type="checkbox" />
                  <span class="track" aria-hidden="true"></span>
                  <span class="switch-label">自动下载视频并提取关键帧</span>
                </label>
                <span class="hint">关闭后不再自动看群里的图片和视频，被问到时才去看，可以省模型额度。</span>
                <span class="hint">看图看视频用的模型在<a href="#" @click.prevent="editorTab = 'model'">「模型」标签</a>的「媒体解析」里选。</span>
              </div>
            </div>
          </section>

          <!-- 隐私代理：发给模型的上下文中，账号 ID 换成别名、密钥和个人信息换成占位符。 -->
          <section class="card">
            <div class="card-header">
              <div>
                <h2>隐私代理</h2>
              </div>
              <span class="badge" :class="form.llm_identity_masking_enabled || form.llm_secret_masking_enabled ? 'accent' : ''">{{ form.llm_identity_masking_enabled || form.llm_secret_masking_enabled ? "已启用" : "已关闭" }}</span>
            </div>
            <div class="card-body form-grid">
              <div class="field wide">
                <label class="switch">
                  <input v-model="form.llm_identity_masking_enabled" type="checkbox" />
                  <span class="track" aria-hidden="true"></span>
                  <span class="switch-label">对模型隐藏账号 ID（默认开启）</span>
                </label>
                <span class="hint">
                  开启时，账号、群号和消息 ID 在发给模型前换成 im_user_xxx 这类别名，模型调用工具或发消息时再自动换回真实 ID。
                  关闭后模型直接看到真实 ID，适合需要让模型按原始账号查人、对账的场景。
                </span>
              </div>
              <div class="field wide">
                <label class="switch">
                  <input v-model="form.llm_identity_body_account_mapping_enabled" type="checkbox" :disabled="!form.llm_identity_masking_enabled" />
                  <span class="track" aria-hidden="true"></span>
                  <span class="switch-label">正文里的账号也换成别名（默认开启）</span>
                </label>
                <span class="hint">
                  有人在消息里直接写 QQ 号时，先向平台核实是不是本群成员，是就换成同一个别名，模型能认出是谁、也能拿去查；订单号等其他数字原样保留，手机号由下面的开关处理。
                  关闭后正文里没在聊天记录中出现过的号码按原样发给模型。只在上面的隐私开关打开时生效。
                </span>
              </div>
              <div class="field wide">
                <label class="switch">
                  <input v-model="form.llm_secret_masking_enabled" type="checkbox" />
                  <span class="track" aria-hidden="true"></span>
                  <span class="switch-label">对模型隐藏密钥和个人信息（默认开启）</span>
                </label>
                <span class="hint">
                  开启时，消息和工具结果里的密钥、令牌、密码、身份证号、银行卡号、手机号和邮箱在发给模型前换成 pv_api_key_xxx 这类占位符，执行命令或调用工具时再换回原值，模型不用逐字重抄长串，也拿不到原文。
                  回复里密钥只显示掩码；个人信息只有本会话里出现过的才显示原文。关闭后模型直接看到原文。
                </span>
              </div>
            </div>
          </section>

          <section class="card">
            <div class="card-body">
              <AgentResidencyPanel ref="residencyPanel" :profile="form.id || ''" />
            </div>
          </section>

          <!-- 记忆：长期记忆一直开着，这里管共享范围和检索方式。 -->
          <section class="card">
            <div class="card-header">
              <div>
                <h2>记忆</h2>
                <span class="card-sub">长期记忆一直开着；这里管记忆共享、检索和笔记本自动学习</span>
              </div>
            </div>
            <div class="card-body form-grid">
              <div class="field wide memory-settings">
                <label class="switch">
                  <input v-model="form.cross_group_memory_enabled" type="checkbox" title="公共事实和摘要按相关性跨群召回，无需共同成员；原始聊天可由模型按需用聊天记录工具跨群检索（需提问者也在目标群）" />
                  <span class="track" aria-hidden="true"></span>
                  <span class="switch-label">跨群记忆</span>
                </label>
              </div>
              <div class="field wide memory-settings">
                <label class="switch">
                  <input v-model="form.cross_platform_memory_enabled" type="checkbox" title="需要双方机器人都开跨平台记忆；仅共享非敏感群公共记忆，不合并会话上下文" />
                  <span class="track" aria-hidden="true"></span>
                  <span class="switch-label">跨平台记忆</span>
                </label>
              </div>
              <div class="field wide memory-settings">
                <label class="switch">
                  <input v-model="form.dict_segment_enabled" type="checkbox" />
                  <span class="track" aria-hidden="true"></span>
                  <span class="switch-label">词典分词</span>
                </label>
                <span class="hint">搜聊天记录和记忆时更准，多占约 130MB 内存；关闭要重启 Diana 才生效。</span>
              </div>
              <div class="field wide memory-settings">
                <label class="switch">
                  <input v-model="form.semantic_search_enabled" type="checkbox" />
                  <span class="track" aria-hidden="true"></span>
                  <span class="switch-label">语义检索</span>
                </label>
                <span class="hint">按意思搜聊天记录，比如搜「有什么吃的推荐」能找到「凤爪味道不错」。每条消息会多调用一次向量模型，模型在<a href="#" @click.prevent="editorTab = 'model'; selectedModelRole = 'embedding'">「模型」标签</a>的「向量嵌入」里选；没配时用内置的本地模型，第一次开启时自动下载。</span>
              </div>
              <div class="field wide">
                <label class="switch">
                  <input v-model="form.notebook_shared_scope_enabled" type="checkbox" />
                  <span class="track" aria-hidden="true"></span>
                  <span class="switch-label">笔记本跟随机器人（群聊私聊共用一本）</span>
                </label>
                <span class="hint">
                  默认打开：主动记下、群友明确解释或联网查实的新条目都写进机器人的共用笔记，群聊私聊通用。
                  关掉后按会话隔离：一个群记下的只在这个群生效，别的群查不到，只有主人能写全局笔记本。
                  切换不会搬动已有条目，各会话里已经记下的仍在自己会话里优先生效，可以在「笔记本」页按作用域逐条改。
                </span>
              </div>
              <div class="field wide">
                <label class="switch">
                  <input v-model="form.slang_learning_enabled" type="checkbox" />
                  <span class="track" aria-hidden="true"></span>
                  <span class="switch-label">自动学习群里的黑话</span>
                </label>
                <span class="hint">
                  默认开启，可单独关闭，不影响长期记忆。复用长期记忆提取：群友明确解释或确认的叫法直接记入笔记本，不需要联网，不覆盖已有或已作废条目；共享范围遵循「笔记本跟随机器人」，默认群聊私聊共享。
                  未知含义的说法，同一个群里至少两个人说过三次后再联网查证，查实的作为词条写进笔记本，标「自动」，可以照常改或作废。
                  查不实的会等出现更多次再查，几轮都查不实就不再管。每台机器人每天最多查证 20 次，需要开着联网搜索；作废过的词不会被写回来。
                </span>
              </div>
              <div class="field wide">
                <label for="bot-backfill-limit">回补 / 重试条数</label>
                <input id="bot-backfill-limit" v-model.number="form.history_backfill_message_limit" class="input" inputmode="numeric" min="1" max="100" placeholder="1" />
                <span class="hint">重启或断线恢复后，每个群或私聊最多补回几条错过的 @ 和私聊，默认 3。</span>
              </div>
            </div>
          </section>
        </div>

        <div v-show="editorTab === 'advanced'" class="stack">
          <!-- Agent -->
          <!-- 以前这里是「启用 Agent」开关，现在换成模式：Agent 两种模式下都开着，
               安全模式只关高风险能力。说明文字照后端规则表生成，不在这里另写一份。 -->
          <section class="card">
            <div class="card-header">
              <h2>内置 Agent</h2>
              <span class="badge" :class="agentMode === 'standard' ? 'accent' : ''">{{ agentModeLabel(agentMode) }}</span>
            </div>
            <div class="card-body form-grid">
              <div class="field wide">
                <label for="agent-mode">Agent 模式</label>
                <AppSelect id="agent-mode" v-model="agentModeSelection" :options="agentModeOptions" />
                <span class="hint">标准模式能力全开。安全模式防止网页或群消息里夹带的指令带偏机器人，连主人也一起限制，会关掉：</span>
                <ul class="hint agent-mode-impacts">
                  <li v-for="line in agentSafeModeImpacts" :key="line">{{ line }}</li>
                </ul>
                <span class="hint">查资料、记忆、提醒、画图和读文件两种模式都能用。新建机器人默认标准模式。</span>
              </div>
              <div class="field">
                <label for="subtask-max-tasks">单轮最多子任务数（≤16）</label>
                <input id="subtask-max-tasks" v-model.number="form.subtask_max_tasks" class="input" type="number" min="1" max="16" />
              </div>
              <div class="field">
                <label for="subtask-max-concurrency">子任务最大并发（≤4）</label>
                <input id="subtask-max-concurrency" v-model.number="form.subtask_max_concurrency" class="input" type="number" min="1" max="4" />
              </div>
              <div class="field wide">
                <span class="hint">机器人同时最多开几个子任务（比如并行搜索），越多越快。</span>
              </div>
              <div v-if="agentMode !== 'standard'" class="field wide">
                <span class="hint">文件写入、浏览器和命令沙盒这些设置在安全模式下不起作用，切回标准模式后按原来的值生效。</span>
              </div>
              <template v-if="agentMode === 'standard'">
                <div class="field wide">
                  <span class="hint">标准模式下，主人和管理员可以让机器人直接操作这台电脑：读写文件、执行命令、装软件，权限和运行 Diana 的账号一样。要收紧就切到安全模式。</span>
                </div>
                <!-- 存量部署升级后不会凭空拿到这些能力（那是静默扩权），所以给一次
                     显式的「填入」：只改表单，仍然要用户自己点保存。 -->
                <div class="field wide">
                  <div class="cluster" style="gap: 8px">
                    <button class="btn small ghost" type="button" :disabled="applyingAgentDefaults" @click="applyAgentDefaults">
                      {{ applyingAgentDefaults ? "读取中…" : "填入推荐默认值" }}
                    </button>
                  </div>
                  <span class="hint">
                    把写入开关和沙盒模式填成新建机器人时的推荐值。只改这张表单，点「保存配置」才生效。
                  </span>
                </div>
                <div class="field wide">
                  <label class="switch">
                    <input v-model="form.agent_file_write_enabled" type="checkbox" />
                    <span class="track" aria-hidden="true"></span>
                    <span class="switch-label">允许写入文件（write_file / edit_file / save_to_workspace / manage_files）</span>
                  </label>
                  <span class="hint">
                    默认打开。只能写 Diana 工作区里的文件，碰不到配置和数据库；删除的文件先进回收站。读文件不受这个开关影响。
                  </span>
                </div>
                <div class="field wide">
                  <label class="switch">
                    <input v-model="form.agent_browser_control_enabled" type="checkbox" />
                    <span class="track" aria-hidden="true"></span>
                    <span class="switch-label">允许使用浏览器控制扩展（browser_ext_*）</span>
                  </label>
                  <span class="hint">
                    默认关闭。让机器人操作你自己 Chrome 里的网页（带着你的登录状态）。还要在「浏览器」页连上自己的 Chrome 并授权网站。
                  </span>
                </div>
                <div class="field wide">
                  <label class="switch">
                    <input v-model="form.agent_desktop_control_enabled" type="checkbox" />
                    <span class="track" aria-hidden="true"></span>
                    <span class="switch-label">允许使用桌面控制（desktop_*）</span>
                  </label>
                  <span class="hint">
                    默认关闭。让机器人看和操作这台 Mac 上的窗口，只有主人能用。还要在「设置 → 桌面控制」里打开总开关。
                  </span>
                </div>
                <div class="field wide">
                  <label class="switch">
                    <input v-model="form.agent_browser_box_disabled" type="checkbox" />
                    <span class="track" aria-hidden="true"></span>
                    <span class="switch-label">禁止这台机器人使用内置浏览器</span>
                  </label>
                  <span class="hint">
                    默认允许主人通过机器人使用 Diana 内置浏览器（带着你在里面登录过的网站），群成员用不了。勾上后这台机器人完全不用它。
                  </span>
                </div>
                <div class="field wide">
                  <label class="switch">
                    <input v-model="form.agent_sandbox_browser_disabled" type="checkbox" />
                    <span class="track" aria-hidden="true"></span>
                    <span class="switch-label">禁止群友使用沙箱浏览器</span>
                  </label>
                  <span class="hint">
                    默认允许。群友让机器人在网页上点按钮、填表、做测试题时，每个群或私聊各开一个临时浏览器，不带任何登录状态、只能访问公网，空闲 5 分钟自动关掉并清空。安全模式下、或「浏览器」页的个人浏览器权限里操作权限选了停用时不开。
                  </span>
                </div>
                <div class="field wide">
                  <label for="agent-sandbox">插件脚本沙盒</label>
                  <AppSelect
                    id="agent-sandbox"
                    v-model="commandSandboxMode"
                    :options="[
                      { value: 'auto', label: '自动（有沙盒就用）' },
                      { value: 'require', label: '强制（没有沙盒时插件脚本也拒绝执行）' },
                      { value: 'off', label: '关闭（不用沙盒）' }
                    ]"
                  />
                  <span class="hint">
                    插件脚本和装软件在这台电脑上运行时，是否放进沙盒隔离。Linux 需要装 <code>bubblewrap</code>，macOS 自带。
                  </span>
                </div>
                <div class="field wide">
                  <label class="switch">
                    <input v-model="form.agent_command_sandbox_allow_network" type="checkbox" />
                    <span class="track" aria-hidden="true"></span>
                    <span class="switch-label">允许插件脚本和装包联网</span>
                  </label>
                  <span class="hint">默认关闭。插件脚本和装软件时能不能联网。</span>
                </div>
                <div class="field wide">
                  <label for="agent-box-access">工作区容器（run_command）</label>
                  <AppSelect
                    id="agent-box-access"
                    v-model="boxAccess"
                    :options="[
                      { value: 'owner', label: '仅主人' },
                      { value: 'all', label: '所有人' },
                      { value: 'off', label: '关闭' }
                    ]"
                  />
                  <span v-if="agentBoxStatus && !agentBoxStatus.available" class="hint warn-text">
                    这台机器用不了工作区容器，哪一档都不提供 run_command：{{ agentBoxStatus.reason }}
                  </span>
                  <span class="hint">
                    让机器人在隔离的 Docker 容器里执行命令（下载、跑脚本等），碰不到这台电脑的文件和内网。每个群、每个私聊各用一个容器；选「所有人」时群成员也能用。需要本机装好 Docker（Linux 只支持 rootless Docker），Termux 不支持；第一次使用要等几分钟构建。
                    详见 <a href="https://github.com/SuInk/Diana/blob/main/docs/workbox.md" target="_blank" rel="noopener">工作区容器说明</a>。
                  </span>
                </div>
                <div v-if="boxAccess !== 'off'" class="field">
                  <label for="agent-box-disk">工作区磁盘上限（MB）</label>
                  <input id="agent-box-disk" v-model.number="form.agent_box_disk_limit_mb" class="input" inputmode="numeric" placeholder="5120" />
                  <span class="hint">每个群或私聊的容器最多存多少 MB 文件，默认 5120（5 GB）。满了就不能再写，需要清理。</span>
                </div>
                <div class="field">
                  <label for="agent-timeout">插件脚本超时（毫秒）</label>
                  <input id="agent-timeout" v-model.number="form.agent_command_timeout_ms" class="input" inputmode="numeric" />
                </div>
              </template>
            </div>
          </section>

          <!-- 运行：排查问题和并发上限，平时不用动。 -->
          <section class="card">
            <div class="card-header">
              <div>
                <h2>运行</h2>
                <span class="card-sub">排查问题和并发上限，平时不用动</span>
              </div>
            </div>
            <div class="card-body form-grid">
              <div class="field wide memory-settings">
                <label class="switch">
                  <input v-model="form.debug_mode_enabled" type="checkbox" />
                  <span class="track" aria-hidden="true"></span>
                  <span class="switch-label">调试模式</span>
                </label>
                <span class="hint">默认开启。记下每次回复的完整过程，方便在「记录」页排查问题；内容可能包含聊天隐私。</span>
              </div>
              <div class="field">
                <label for="bot-timezone">机器人时区</label>
                <AppSelect id="bot-timezone" :model-value="form.timezone ?? ''" @update:model-value="form.timezone = $event" :options="timezoneOptions(form.timezone, '跟随系统默认')" searchable search-placeholder="搜索城市、地区或 UTC 偏移" />
                <span class="hint">机器人眼里的「现在几点」、提醒时间和每日次数清零都按这个时区。留空用服务器时区，服务器是 UTC 时按北京时间。</span>
              </div>
              <div class="field">
                <label for="bot-concurrency">全局并发数</label>
                <input id="bot-concurrency" v-model.number="form.max_bot_concurrency" class="input" inputmode="numeric" />
              </div>
            </div>
          </section>

          <!-- 内置提示词是这台机器人自己的设置，不跟着人设走：人设只回答「她是谁」。
               只存改过的正文，没改的跟着版本更新走；要解析输出的那几段把格式锁在正文后面。 -->
          <section class="card">
            <div class="card-header">
              <div>
                <h2>内置提示词</h2>
                <span class="card-sub">每一段发给模型的内置文案都在这里，属于这台机器人。改过的保存后生效，没改过的随版本更新。</span>
              </div>
              <div class="cluster">
                <span v-if="promptOverrideCount" class="badge accent">改过 {{ promptOverrideCount }} 段</span>
                <button class="btn small" type="button" :disabled="promptFileBusy || promptYamlEditing" title="在页面里直接改全部内置提示词" @click="startPromptYamlEdit">
                  <Pencil :size="14" aria-hidden="true" />
                  编辑
                </button>
                <button class="btn small" type="button" :disabled="promptFileBusy" title="导出全部内置提示词，改完可以导回来" @click="downloadPromptFile">
                  <Download :size="14" aria-hidden="true" />
                  导出
                </button>
                <button class="btn small" type="button" :disabled="promptFileBusy" title="导入一份导出过的内置提示词文件，保存配置后生效" @click="promptFileInput?.click()">
                  <Upload :size="14" aria-hidden="true" />
                  导入
                </button>
                <input ref="promptFileInput" type="file" accept=".yml,.yaml,text/yaml,application/yaml" hidden @change="uploadPromptFile" />
                <button class="btn small" type="button" :aria-expanded="promptOverridesOpen" @click="promptOverridesOpen = !promptOverridesOpen">
                  <component :is="promptOverridesOpen ? ChevronDown : ChevronRight" :size="14" aria-hidden="true" />
                  {{ promptOverridesOpen ? "收起" : "展开" }}
                </button>
              </div>
            </div>
            <!-- 两百多段，默认收起：大多数人一辈子不用打开，展开了会把整页撑到一万多像素。 -->
            <!-- 整份就地编辑：内容和导出的文件一模一样，应用时走和导入同一套宽松读取。 -->
            <div v-if="promptYamlEditing" class="card-body stack prompt-yaml-editor">
              <textarea v-model="promptYamlDraft" class="textarea prompt-yaml-text" rows="28" spellcheck="false" aria-label="全部内置提示词"></textarea>
              <p v-if="promptYamlError" class="prompt-yaml-error">{{ promptYamlError }}</p>
              <div class="cluster">
                <button class="btn small primary" type="button" :disabled="promptFileBusy" @click="applyPromptYamlEdit">应用</button>
                <button class="btn small" type="button" :disabled="promptFileBusy" @click="promptYamlEditing = false">取消</button>
                <span class="hint">应用后整份替换当前配置，没写到的项用默认值。点「保存配置」才生效。</span>
              </div>
            </div>
            <div v-else-if="promptOverridesOpen" class="card-body">
              <PromptOverridesEditor :model-value="form.prompt_overrides" @update:model-value="value => { if (form) form.prompt_overrides = value; }" />
            </div>
          </section>

        </div>

      </div>

      <!-- 侧栏状态 -->
      <div class="stack grid-side-sticky bot-editor-sidebar">
        <section class="card">
          <div class="card-header">
            <h2>运行状态</h2>
          </div>
          <div class="card-body stack" style="gap: 10px; font-size: 13px">
            <!-- 启停按钮在页头，不在这里再放一个：同一个动作摆两处，人会以为它们
                 管的是不同的东西。这张卡只负责说清现在什么状态。 -->
            <div class="cluster" style="justify-content: space-between">
              <span class="muted">运行时</span>
              <span class="badge" :class="status?.running ? 'ok' : 'warn'">{{ status?.running ? "运行中" : "已停止" }}</span>
            </div>
            <div v-for="channel in visibleChannels" :key="channel.profile_id || channel.platform" class="cluster" style="justify-content: space-between">
              <span class="muted">{{ channel.name || platformName(channel.platform) }}</span>
              <span class="badge" :class="channelOperational(channel) ? 'ok' : channel.connected || channel.last_error ? 'err' : 'warn'" :title="channelStatusHint(channel)">
                {{ channelStatusLabel(channel) }}
              </span>
            </div>
            <div class="cluster" style="justify-content: space-between">
              <span class="muted">活跃 worker</span>
              <span>{{ status?.active_workers ?? 0 }}</span>
            </div>
            <!-- worker 数不等于模型压力：一个 worker 一轮会打好几次模型。 -->
            <div class="cluster" style="justify-content: space-between">
              <span class="muted">模型并发</span>
              <span :title="`本次运行峰值 ${status?.llm_concurrency?.peak ?? 0}`">{{ status?.llm_concurrency?.active ?? 0 }}</span>
            </div>
            <p v-for="channel in failedChannels" :key="`error-${channel.profile_id || channel.platform}`" class="text-err" style="font-size: 12px">
              {{ channel.name || platformName(channel.platform) }}：{{ channelStatusHint(channel) }}
            </p>
            <p v-if="status?.last_error" class="text-err" style="font-size: 12px">{{ status.last_error }}</p>
          </div>
        </section>

        <nav v-if="outlineSections.length > 1" class="card editor-outline" aria-label="当前配置页目录">
          <div class="card-header">
            <div>
              <h2>{{ editorTabs.find(tab => tab.key === editorTab)?.label }}目录</h2>
              <span class="card-sub">{{ outlineSections.length }} 个分区 · 点击跳转</span>
            </div>
          </div>
          <div class="editor-outline-links">
            <a v-for="(section, index) in outlineSections" :key="section.id" :href="`#${section.id}`" :class="{ active: outlineActive === section.id }" :aria-current="outlineActive === section.id ? 'location' : undefined" @click.prevent="jumpToSection(section.id)">
              <span class="editor-outline-number" aria-hidden="true">{{ String(index + 1).padStart(2, '0') }}</span>
              <span>{{ section.title }}</span>
            </a>
          </div>
        </nav>

      </div>
    </div>

    <EmptyState v-else-if="!form && !loading" title="暂时无法加载机器人">
      <button class="btn" type="button" @click="load"><RefreshCw :size="15" aria-hidden="true" />重试</button>
    </EmptyState>

    <div v-if="platformPickerOpen" class="modal-backdrop" @click.self="platformPickerOpen = false">
      <section class="modal platform-picker" role="dialog" aria-modal="true" aria-labelledby="platform-picker-title">
        <div class="modal-header">
          <div>
            <h2 id="platform-picker-title">新增机器人</h2>
            <p class="muted">选择接入平台，或直接复用已有 OneBot 连接</p>
          </div>
          <button class="btn ghost icon-only" type="button" aria-label="关闭" @click="platformPickerOpen = false">
            <X :size="18" aria-hidden="true" />
          </button>
        </div>
        <div class="platform-picker-body">
          <div class="field" v-if="profiles.length" style="padding: 0 20px 16px">
            <label>从已有机器人复制配置</label>
            <div class="input-group">
              <AppSelect v-model="copySourceID" :options="copySourceOptions" />
              <button class="btn small" type="button" :disabled="busy || !copySourceID" @click="copySelectedProfile">使用这份配置</button>
            </div>
            <span class="hint">沿用人设、模型和行为，接入连接另选；保存后各自独立。</span>
          </div>
          <div class="platform-choice-list">
            <button v-for="source in reusableConnections" :key="`reuse-${source.id}`" class="platform-choice" type="button" @click="beginCreateShared(source)">
              <span class="platform-choice-icon"><Bot :size="21" aria-hidden="true" /></span>
              <span><strong>复用 {{ source.name || '未命名机器人' }} 的连接</strong><small>同一平台账号，免填地址和 Token，人设与行为单独配置</small></span>
              <ChevronRight :size="18" aria-hidden="true" />
            </button>
            <button
              v-for="platform in platforms"
              :key="platform.id"
              class="platform-choice"
              type="button"
              @click="beginCreate(platform)"
            >
              <span class="platform-choice-icon"><Bot :size="21" aria-hidden="true" /></span>
              <span>
                <strong>{{ platform.name }}<span v-if="platform.untested" class="badge warn platform-untested-badge">未测试</span></strong>
                <small>{{ platform.description }}</small>
                <code>{{ platformProtocol(platform.id) }}</code>
              </span>
              <ChevronRight :size="18" aria-hidden="true" />
            </button>
          </div>
        </div>
      </section>
    </div>

    <Modal v-if="modelRouteTestTarget" :title="`测试${modelPurposeLabel(modelRouteTestTarget.role)}模型 · ${modelRouteTestTarget.model}`" initial-focus="#bot-model-test-message" @close="modelRouteTestTarget = null">
      <div class="stack">
        <p class="muted">只调用 {{ modelRouteTestTarget.profiles[0].name || llmProviderLabel(modelRouteTestTarget.profiles[0].provider) }} 一次，不走后备模型，不保存配置，也不向聊天发送，可能产生费用。</p>
        <div class="field">
          <label id="bot-model-test-kind-label">测试方式</label>
          <div class="segmented" role="radiogroup" aria-labelledby="bot-model-test-kind-label">
            <button v-for="option in modelRouteTestKindOptions" :key="option.id" type="button" role="radio" :class="{ active: modelRouteTestTarget.kind === option.id }" :aria-checked="modelRouteTestTarget.kind === option.id" :disabled="modelRouteTestTarget.running" @click="setModelRouteTestKind(option.id)">{{ option.label }}</button>
          </div>
          <span class="hint">默认按这一行的用途选；模型能力和用途不一致时手动切换。</span>
        </div>
        <div class="field">
          <label for="bot-model-test-message">{{ modelRouteTestTarget.kind === 'image' ? '生图提示词' : '测试消息' }}</label>
          <textarea id="bot-model-test-message" v-model="modelRouteTestTarget.message" class="textarea" rows="4" :disabled="modelRouteTestTarget.running" :placeholder="modelRouteTestTarget.kind === 'image' ? '描述要生成的测试图片…' : '输入要发给模型的消息…'"></textarea>
          <span v-if="modelRouteTestTarget.kind === 'vision'" class="hint">会附一张白底红色圆形的测试图；答得出颜色和形状才说明图片真的传进去了。</span>
        </div>
        <button class="btn primary" type="button" :disabled="modelRouteTestTarget.running || !modelRouteTestTarget.message.trim()" @click="runModelRouteTest">
          {{ modelRouteTestTarget.running ? '测试中…' : modelRouteTestTarget.kind === 'image' ? '生成测试图片' : '发送测试' }}
        </button>
        <div class="stack" aria-live="polite">
          <section v-for="(result, index) in modelRouteTestTarget.results" :key="index" class="model-route-test-output">
            <strong>{{ result.provider }} · {{ result.seconds.toFixed(1) }} 秒</strong>
            <pre v-if="result.error" class="operation-error llm-test-error">{{ result.error }}</pre>
            <p v-if="result.text" class="model-route-test-text">{{ result.text }}</p>
            <div v-if="result.images.length" class="llm-test-images">
              <img v-for="(image, imageIndex) in result.images" :key="imageIndex" :src="image" :alt="`${result.provider} 生图测试结果 ${imageIndex + 1}`" />
            </div>
            <p v-if="result.usage" class="hint">{{ result.usage }}</p>
          </section>
        </div>
      </div>
    </Modal>

    <Modal v-if="modelRouteEditor" :title="`${modelRouteEditor.role === 'embedding' ? '选择' : modelRouteEditor.adding ? '添加' : '编辑'}${modelPurposeLabel(modelRouteEditor.role)}模型`" initial-focus="#model-route-editor-provider" @close="modelRouteEditor = null">
      <div class="stack model-route-editor">
        <p class="muted">选择提供商和模型，并设置它在当前用途中的调度方式。</p>
        <div class="field"><label for="model-route-editor-provider">提供商 / 分组</label><AppSelect id="model-route-editor-provider" :model-value="modelRouteEditor.source ?? routeSelectionValue(modelRouteEditor.draft)" :options="modelRouteEditorChannelOptions(modelRouteEditor.role)" searchable search-placeholder="搜索提供商或分组" placeholder="选择提供商 / 分组" @update:model-value="setModelRouteEditorChannel" /></div>
        <p v-if="modelRouteEditor.draft.follow_chat" class="hint">用对话模型，换对话模型时跟着一起换；在列表里的位置决定先用谁。</p>
        <p v-if="modelRouteEditor.source === DISABLED" class="hint">不启用后不调用向量模型，语义检索开着也只按关键词搜。</p>
        <p v-else-if="modelRouteEditor.source === AUTO_EMBEDDING" class="hint">{{ modelInheritedHint("embedding") }}</p>
        <div v-if="!modelRouteEditor.draft.follow_chat && !modelRouteEditor.source" class="field"><label for="model-route-editor-model">模型</label><AppSelect id="model-route-editor-model" :model-value="modelRouteEditor.draft.model" :options="modelOptionsFor(modelRouteEditor.role, modelRouteEditor.draft)" searchable search-placeholder="搜索模型" placeholder="选择模型" @update:model-value="setModelRouteEditorModel" /></div>
        <div v-if="roleSupportsReasoning(modelRouteEditor.role) && !modelRouteEditor.draft.follow_chat" class="field"><label for="model-route-editor-reasoning">思考强度</label><AppSelect id="model-route-editor-reasoning" :model-value="modelRouteEditor.draft.reasoning_effort ?? ''" @update:model-value="(value) => { if (modelRouteEditor) modelRouteEditor.draft.reasoning_effort = value || undefined; }" :options="roleReasoningOptions(modelRouteEditor.role, modelRouteEditor.draft)" /><span class="hint">仅用于这条模型路由，切换模型时使用各自的设置。</span></div>
        <div v-if="effectiveModelRoutingStrategy(modelRouteEditor.role) !== 'failover' && modelRouteEditor.index > 0" class="field"><AppSwitch v-model="modelRouteEditor.draft.standby">仅作后备</AppSwitch><span class="hint">关闭时参与当前策略调度；开启后只在参与渠道全部失败时使用。</span></div>
        <div v-if="roleForm[modelRouteEditor.role]?.routing_strategy === 'weighted' && !modelRouteEditor.draft.standby" class="field"><label for="model-route-editor-weight">调度权重</label><AppNumberInput id="model-route-editor-weight" v-model="modelRouteEditor.draft.weight" :min="1" :max="1000" label="调度权重" :disabled="modelRouteEditor.draft.disabled" /><span class="hint">权重越大，分配到的请求越多，范围 1–1000。</span></div>
        <div v-if="!modelRouteEditor.source" class="field"><AppSwitch :model-value="!modelRouteEditor.draft.disabled" @update:model-value="(value) => { if (modelRouteEditor) modelRouteEditor.draft.disabled = !value || undefined; }">启用模型</AppSwitch></div>
        <p v-if="modelRouteEditorError" class="warn-text" role="alert">{{ modelRouteEditorError }}</p>
      </div>
      <template #footer><span class="muted model-route-editor-save-hint">修改后，点击页面「保存配置」生效。</span><button class="btn" type="button" @click="modelRouteEditor = null">取消</button><button class="btn primary" type="button" @click="applyModelRouteEditor">{{ modelRouteEditor.source ? '确定' : modelRouteEditor.adding ? '添加' : '应用修改' }}</button></template>
    </Modal>

    <MessageRelayManager
      v-if="relayManagerOpen"
      :profiles="profiles"
      :relays="messageRelays"
      @close="relayManagerOpen = false"
      @saved="onMessageRelaysSaved"
    />

    <Modal v-if="replyFilterAssistOpen" title="AI 帮写过滤规则" @close="closeReplyFilterAssist">
      <div class="stack" style="gap: 12px">
        <div class="field">
          <label for="reply-filter-request">想删掉什么</label>
          <textarea
            id="reply-filter-request"
            ref="replyFilterRequestInput"
            v-model="replyFilterRequest"
            class="textarea"
            rows="3"
            placeholder="例如：删掉回复开头的 [reply:xxx] 这种标记"
            @keydown.ctrl.enter.prevent="runReplyFilterAssist"
            @keydown.meta.enter.prevent="runReplyFilterAssist"
          ></textarea>
        </div>
        <div class="field">
          <label for="reply-filter-assist-sample">示例回复（可选）</label>
          <textarea
            id="reply-filter-assist-sample"
            v-model="replyFilterAssistSample"
            class="textarea"
            rows="2"
            placeholder="贴一段真的漏出来的回复，写出来的规则会更准"
          ></textarea>
        </div>
        <div class="field">
          <label>用哪个模型写</label>
          <div class="persona-composer-route">
            <AppSelect
              :model-value="personaChannelValue"
              :options="personaChannelOptions"
              placeholder="请选择提供商 / 分组"
              @update:model-value="setPersonaChannel"
            />
            <AppSelect
              :model-value="personaModelValue"
              :options="personaModelOptions"
              :disabled="!personaRoute"
              :placeholder="personaRoute ? '请选择模型' : '跟随对话模型'"
              @update:model-value="setPersonaModel"
            />
          </div>
          <span class="hint">和「AI 生成人设」用同一个选择，默认跟随对话模型。</span>
        </div>
        <p class="muted" style="margin: 0; font-size: 12.5px">写好的规则会先检查能不能用，再加到列表末尾，有示例时顺便跑一遍测试；保存配置后才生效。</p>
      </div>
      <template #footer>
        <button class="btn small" type="button" :disabled="replyFilterAssistBusy" @click="closeReplyFilterAssist">取消</button>
        <button class="btn primary small" type="button" :disabled="replyFilterAssistBusy || !replyFilterRequest.trim()" @click="runReplyFilterAssist">
          {{ replyFilterAssistBusy ? "生成中…" : "生成规则" }}
        </button>
      </template>
    </Modal>

    <Modal
      v-if="personaComposerOpen"
      :title="form?.system_prompt?.trim() ? '按需求改写人设' : 'AI 生成人设'"
      @close="closePersonaComposer"
    >
      <div class="stack" style="gap: 12px">
        <div class="field">
          <label for="persona-draft">想要什么样的角色</label>
          <textarea
            id="persona-draft"
            ref="personaDraftInput"
            v-model="personaDraft"
            class="textarea"
            rows="4"
            placeholder="描述你想要的角色，例如：一个爱吐槽但很靠谱的技术群管理员"
            @keydown.ctrl.enter.prevent="runPersonaGenerate"
            @keydown.meta.enter.prevent="runPersonaGenerate"
          ></textarea>
          <span class="hint">
            {{ form?.system_prompt?.trim() ? "已有人设，会在原文基础上按这句需求改写，仍然成立的部分保留。" : "写一句话就行，模型会补齐身份、性格和说话方式。" }}
          </span>
        </div>
        <div class="field">
          <label>用哪个模型写</label>
          <div class="persona-composer-route">
            <AppSelect
              :model-value="personaChannelValue"
              :options="personaChannelOptions"
              placeholder="请选择提供商 / 分组"
              @update:model-value="setPersonaChannel"
            />
            <AppSelect
              :model-value="personaModelValue"
              :options="personaModelOptions"
              :disabled="!personaRoute"
              :placeholder="personaRoute ? '请选择模型' : '跟随对话模型'"
              @update:model-value="setPersonaModel"
            />
          </div>
          <span class="hint">默认用对话那一档的提供商和模型；也可以单独指定一个更会写文案的来起草。</span>
        </div>
        <p class="muted" style="margin: 0; font-size: 12.5px">生成的是一张标准角色卡，正文由它拼成，会填进「基础人设」；保存配置后才生效，不满意可以撤销。</p>
      </div>
      <template #footer>
        <button class="btn small" type="button" :disabled="personaBusy" @click="closePersonaComposer">取消</button>
        <button class="btn primary small" type="button" :disabled="personaBusy || !personaDraft.trim()" @click="runPersonaGenerate">
          {{ personaBusy ? "生成中…" : form?.system_prompt?.trim() ? "按需求改写" : "生成人设" }}
        </button>
      </template>
    </Modal>
  </div>
</template>

<script setup lang="ts">
import ReplyContextChart from "../components/ReplyContextChart.vue";
import { formatRelative } from "../lib/format";
import { reasoningOptions } from "../lib/reasoning-options";
import { parseTriggerWords, formatTriggerWords } from "../lib/trigger-words";
import { parseProactiveGroupIDs, proactiveFormValue, proactivePayload } from "../lib/proactive-messaging";
import { currentView, navigate, viewPath, viewQuery } from "../router";
import { ALL_PROFILES, botCreateRequested, botScope, setBotScope, setScopeLeaveGuard } from "../lib/bot-scope";
import { copyBotConfiguration } from "../lib/bot-config-copy";
import { findWebSocketConnectionConflict } from "../lib/bot-connection-conflicts";
import { maximumModelRequestTimeoutSeconds, modelRequestTimeoutMilliseconds, modelRequestTimeoutSeconds, useConfigurationRefresh } from "../lib/configuration-sync";
import { mergeModelMetadata, effectiveModelInfo, imageModelSupportsAnimation } from "../lib/model-metadata";
import { computed, nextTick, onActivated, onBeforeUnmount, onDeactivated, onMounted, ref, watch, type Ref } from "vue";
import { useSectionOutline } from "../lib/section-outline";
import LoadingSkeleton from "../components/LoadingSkeleton.vue";
import SkeletonBlock from "../components/SkeletonBlock.vue";
import { ArrowLeft, Bot, ChevronDown, ChevronRight, Copy, Download, Eye, EyeOff, GitBranch, GripVertical, History, Image, Layers, MessageSquare, Pencil, Play, Plus, Power, PowerOff, RefreshCw, RotateCcw, Save, ScanLine, Search, Settings2, Shuffle, SlidersHorizontal, Sparkles, Trash2, Upload, Waypoints, X } from "@lucide/vue";
import { sendRetryFields, sendRetryPayload, sendRetryValidationError } from "../lib/send-retry-settings";
import { timezoneOptions } from "../lib/timezone-options";
import { botImageGenerationLimitsPayload, botVideoGenerationLimitsPayload, mediaGenerationCooldownPayload } from "../lib/media-generation-quota";
import {
  GLOBAL_STYLE_GROUP_ID,
  deleteBotProfile,
  generatePersona,
  assistReplyFilterRule,
  testReplyFilters,
  type ReplyFilterTestResponse,
  exportPromptFile,
  importPromptFile,
  getConfig,
  getBuiltinEmbeddingStatus,
  getBotProfileConfig,
  getModelHealth,
  listAppLogs,
  testLLM,
  testLLMImage,
  resetModelHealth,
  getBotPlatforms,
  listLLMModels,
  saveBotProfileConfig,
  getMediaBaseURLSetting,
  saveMediaBaseURLSetting,
  type MediaBaseURLSetting,
  createBotProfileConfig,
  getNewBotProfileDefaults,
  type MessageRelayPair,
  type LLMConfig,
  type BuiltinEmbeddingStatus,
  type LLMModelInfo,
  type ModelCandidateCall,
  type ModelCandidateHealth,
  type ModelHealthSnapshot,
  type AppLogEntry,
  type ModelRecoveryPolicy,
  type BotProfileConfig,
  type BotChannelStatus,
  type BotPlatform,
  type AliasTriggerMode,
  type ImageInputMode,
  type RefusalStrategy,
  listWorldBook,
  type WorldBookNode,
  getAgentDefaults,
  getAgentModeImpact,
  listManagedExtensions,
  saveProfileEnabled,
  saveAllProfilesEnabled,
  startBot,
  stopBot,
  testIMessageServer,
  type IMessageProbeResult
} from "../api";
import SearchRoutingPanel from "../components/SearchRoutingPanel.vue";
import AccountNameHint from "../components/AccountNameHint.vue";
import OwnerBindPanel from "../components/OwnerBindPanel.vue";
import GroupStylePanel from "../components/GroupStylePanel.vue";
import { builtinSpeechAPIs, mediaParamFields, resolveSpeechAPI, isSpeechBehaviorParam, updateSpeechParam, type MediaParamField } from "../lib/speech-params";
import { SECRET_INPUT_ATTRS, telegramBotTokenError } from "../lib/secret-input";
import AppSelect, { type AppSelectOption } from "../components/AppSelect.vue";
import AppNumberInput from "../components/AppNumberInput.vue";
import AppSwitch from "../components/AppSwitch.vue";
import AppDisclosure from "../components/AppDisclosure.vue";
import RandomRepeatControls from "../components/RandomRepeatControls.vue";
import ParticipationControls from "../components/ParticipationControls.vue";
import BotMarkerList from "../components/BotMarkerList.vue";
import AgentResidencyPanel from "../components/AgentResidencyPanel.vue";
import PromptOverridesEditor from "../components/PromptOverridesEditor.vue";

// 发送前审核的提示词和判断表，放在行为页「安全与审核」里，各合成一个框改。
const auditPromptKeys = ["audit.quality", "audit.safety_rules_wrapper", "audit.quality_closing", "audit.loop", "audit.loop_purposeless", "audit.closing", "audit.exchange", "audit.image"];
const auditDecisionPromptKeys = [
  "audit.decision.send_confidence",
  "audit.decision.account_safe",
  "audit.decision.account_risk",
  "audit.decision.account_risk.options",
  "audit.decision.count_refusal",
  "audit.decision.count_refusal.true",
  "audit.decision.count_refusal.false",
  "audit.decision.reply_loop_meaningless",
  "audit.decision.reply_loop_meaningless.true",
  "audit.decision.reply_loop_meaningless.false",
  "audit.decision.reply_loop_purposeless",
  "audit.decision.reply_loop_purposeless.true",
  "audit.decision.reply_loop_purposeless.false",
  "audit.decision.conversation_closing",
  "audit.decision.conversation_closing.true",
  "audit.decision.conversation_closing.false",
  "audit.decision.stop_requested",
  "audit.decision.stop_requested.true",
  "audit.decision.stop_requested.false",
  "audit.decision.exchange_novelty",
  "audit.decision.exchange_purpose"
];
import PromptSectionsEditor from "../components/PromptSectionsEditor.vue";
import ParticipationPromptPreview from "../components/ParticipationPromptPreview.vue";
import { participationFromConfig, type ParticipationPreferences } from "../lib/participation";
import SoulEditor from "../components/SoulEditor.vue";
import ReplyToneEditor from "../components/ReplyToneEditor.vue";
import EmptyState from "../components/EmptyState.vue";
import IdChipInput from "../components/IdChipInput.vue";
import MessageRelayManager from "../components/MessageRelayManager.vue";
import Modal from "../components/Modal.vue";
import ReplyGateForm from "../components/ReplyGateForm.vue";
import SecretField from "../components/SecretField.vue";
import WeixinLoginPanel from "../components/WeixinLoginPanel.vue";
import { pushStatusSnapshot, stream } from "../lib/stream";
import { askConfirm } from "../lib/confirm";
import {
  agentModeLabel,
  agentModeOptions,
  needsSafeModeConfirm,
  normalizeAgentMode,
  safeModeImpactLines,
  safeModeSwitchConfirm,
  type AgentMode,
  type AgentModeImpact,
  type AgentSafeModeCategory
} from "../lib/agent-mode";
import { toastError, toastSuccess } from "../lib/toast";
import { describeLLMTestError, visionTestMessage, type LLMTestKind } from "../lib/llm-test";
import { channelAccountUnhealthy, channelOperational, channelStatusHint, channelStatusLabel } from "../lib/channel-status";
import { effectiveReplyTone, FALLBACK_REPLY_TONE, normalizeReplyTone, replyToneOverride } from "../lib/reply-tone";
import { accountSafetyRulesOverride, effectiveAccountSafetyRules, FALLBACK_ACCOUNT_SAFETY_RULES, normalizeAccountSafetyRules } from "../lib/account-safety-rules";

const form = ref<BotProfileConfig | null>(null);
const modelRequestTimeoutDraft = ref<number | string>(0);
// 单笔审批门槛：输入框按元填，存的是分；未配置时统一默认 200 元。
const walletAutoApproveDraft = ref<number | string>("");
const savedModelRequestTimeoutMS = ref(0);

const loading = ref(true);
// 进页会直达某台的配置（地址点名了，或侧栏选着某台）：读配置这段时间占位画成编辑页
// 的样子，不先闪一下列表。打开之后（或者那台不存在、留在列表）就清掉。
const openingProfile = ref(viewQuery().has("profile") || (botScope.value !== ALL_PROFILES && !botCreateRequested.value));
const personaComposerOpen = ref(false);
const personaDraft = ref("");
const personaDraftInput = ref<HTMLTextAreaElement | null>(null);
const personaBusy = ref(false);
const replyToneDraft = ref("");
const replyToneDefault = ref(FALLBACK_REPLY_TONE);
const accountSafetyRulesDraft = ref("");
const accountSafetyRulesDefault = ref(FALLBACK_ACCOUNT_SAFETY_RULES);
// 保留生成前的那一版，生成结果不合适可以一键退回，不用自己 Ctrl+Z。
const soulEditor = ref<InstanceType<typeof SoulEditor> | null>(null);
const promptOverridesOpen = ref(false);
// 接话评分用到的每一段内置提示词分两个框放在「接话」卡片里，两个框前后接起来就是拼进去
// 的顺序，和预览逐段对得上；和「内置提示词」页读写的是同一份覆盖。旧版意图路由的提示词
// 不在这里（启用参与度后不再发送）。
const relevancePromptKeys = [
  "routing.participation.header",
  "routing.participation.intro",
  "routing.participation.relevance_intro",
  "routing.participation.relevance_true",
  "routing.participation.relevance_false",
  "routing.participation.relevance_note"
];
const chatPromptKeys = [
  "routing.participation.chat_in_intro",
  "routing.participation.willingness",
  "routing.participation.willingness_scale",
  "routing.participation.chat_in_note",
  "routing.participation.shared_note",
  "routing.participation.format",
  "routing.criteria.heading",
  "routing.criteria.guard",
  "routing.route_instruction.participation",
  "routing.participation.retry",
  "routing.participation.chat_in_levels"
];
const promptOverrideCount = computed(() => Object.keys(form.value?.prompt_overrides ?? {}).length);

// 内置提示词 YAML：导出的是编辑器里眼前这一份（可能还没保存），导入只填回编辑器，
// 保存配置才生效——和改一段提示词是同一个节奏。
const promptFileBusy = ref(false);
const promptFileInput = ref<HTMLInputElement | null>(null);

async function downloadPromptFile(): Promise<void> {
  promptFileBusy.value = true;
  try {
    const yaml = await exportPromptFile(form.value?.prompt_overrides);
    const url = URL.createObjectURL(new Blob([yaml], { type: "application/yaml;charset=utf-8" }));
    const link = document.createElement("a");
    link.href = url;
    link.download = `diana-prompts-${new Date().toISOString().slice(0, 10)}.yml`;
    link.click();
    URL.revokeObjectURL(url);
  } catch (error) {
    toastError(error instanceof Error ? error.message : "导出失败");
  } finally {
    promptFileBusy.value = false;
  }
}

const promptYamlEditing = ref(false);
const promptYamlDraft = ref("");
const promptYamlError = ref("");

async function startPromptYamlEdit(): Promise<void> {
  promptFileBusy.value = true;
  try {
    promptYamlDraft.value = await exportPromptFile(form.value?.prompt_overrides);
    promptYamlError.value = "";
    promptYamlEditing.value = true;
  } catch (error) {
    toastError(error instanceof Error ? error.message : "读取提示词失败");
  } finally {
    promptFileBusy.value = false;
  }
}

async function applyPromptYamlEdit(): Promise<void> {
  if (!form.value) return;
  promptFileBusy.value = true;
  try {
    const result = await importPromptFile(promptYamlDraft.value);
    form.value.prompt_overrides = result.overrides && Object.keys(result.overrides).length ? result.overrides : undefined;
    promptYamlEditing.value = false;
    promptYamlError.value = "";
    toastSuccess(result.changed ? `已应用 ${result.changed} 段改动，保存配置后生效` : "都是默认原文，已恢复默认，保存配置后生效");
    if (result.unknown?.length) {
      toastError(`这一版没有这几段提示词，已跳过：${result.unknown.slice(0, 6).join("、")}${result.unknown.length > 6 ? ` 等 ${result.unknown.length} 段` : ""}`);
    }
  } catch (error) {
    // 格式错误留在编辑框下面：带行号，改完直接再点应用。
    promptYamlError.value = error instanceof Error ? error.message : "格式不对，没能读出来";
  } finally {
    promptFileBusy.value = false;
  }
}

async function uploadPromptFile(event: Event): Promise<void> {
  const input = event.target as HTMLInputElement;
  const file = input.files?.[0];
  input.value = "";
  if (!file || !form.value) return;
  promptFileBusy.value = true;
  try {
    const result = await importPromptFile(await file.text());
    // 文件是完整的一份：导入等于整份替换，编辑器里原来改过的段落如果文件里是默认值，就回到默认。
    if (promptOverrideCount.value) {
      const ok = await askConfirm({
        title: "用这份文件替换现在的提示词改动？",
        message: `现在改过 ${promptOverrideCount.value} 段，文件里改过 ${result.changed} 段。替换后保存配置才生效。`,
        confirmLabel: "替换"
      });
      if (!ok) return;
    }
    form.value.prompt_overrides = result.overrides && Object.keys(result.overrides).length ? result.overrides : undefined;
    toastSuccess(result.changed ? `导入 ${result.changed} 段改动，保存配置后生效` : "文件里都是默认原文，已恢复默认，保存配置后生效");
    if (result.unknown?.length) {
      toastError(`这一版没有这几段提示词，已跳过：${result.unknown.slice(0, 6).join("、")}${result.unknown.length > 6 ? ` 等 ${result.unknown.length} 段` : ""}`);
    }
  } catch (error) {
    toastError(error instanceof Error ? error.message : "导入失败");
  } finally {
    promptFileBusy.value = false;
  }
}
const profileSet = ref<BotProfileConfig | null>(null);
const busy = ref(false);
const tokenDraft = ref("");
const triggersDraft = ref("");
const welcomeTemplatesDraft = ref("");
const proactiveGroupsDraft = ref("");
// 旧版群名单，只读展示；清空后所有群跟随机器人。
const proactiveGroupIDs = computed(() => parseProactiveGroupIDs(proactiveGroupsDraft.value));
const replyFilterRulesDraft = ref<string[]>([]);
const replyFilterResetBusy = ref(false);
const replySplitRulesDraft = ref<string[]>([]);
const replySplitResetBusy = ref(false);
const replyFilterTestOpen = ref(false);
const replyFilterSample = ref("");
const replyFilterTestBusy = ref(false);
const replyFilterTestResult = ref<ReplyFilterTestResponse | null>(null);
const replyFilterAssistOpen = ref(false);
const replyFilterRequest = ref("");
const replyFilterAssistSample = ref("");
const replyFilterRequestInput = ref<HTMLTextAreaElement | null>(null);
const replyFilterAssistBusy = ref(false);
// AppSelect 要一个确定的值，而配置里这一项是可选的：留空按 auto。
// 推荐默认值从后端要，不在前端抄一份——抄一份迟早和 DefaultBotConfig 对不上。
const applyingAgentDefaults = ref(false);
async function applyAgentDefaults(): Promise<void> {
  if (!form.value) return;
  applyingAgentDefaults.value = true;
  try {
    const defaults = await getAgentDefaults();
    form.value.agent_file_write_enabled = defaults.agent_file_write_enabled;
    form.value.agent_command_sandbox = defaults.agent_command_sandbox;
    form.value.subtask_max_tasks = defaults.subtask_max_tasks;
    form.value.subtask_max_concurrency = defaults.subtask_max_concurrency;
    form.value.agent_command_timeout_ms = defaults.agent_command_timeout_ms;
    if (defaults.agent_box_access) form.value.agent_box_access = defaults.agent_box_access;
    if (defaults.agent_box_disk_limit_mb) form.value.agent_box_disk_limit_mb = defaults.agent_box_disk_limit_mb;
    toastSuccess("已填入推荐默认值，点「保存配置」后生效");
  } catch (err) {
    toastError(err instanceof Error ? err.message : String(err));
  } finally {
    applyingAgentDefaults.value = false;
  }
}

// Agent 模式。切进安全模式要二次确认：确认框按后端规则表列出会停掉的能力，再补上
// 能便宜查到的现场情况（还在跑的编码任务、已启用的 MCP 服务）。确认之前表单不变，
// 确认之后也只改表单，照常点「保存配置」才生效。
const agentSafeModeCatalog = ref<AgentSafeModeCategory[]>([]);
const agentBoxStatus = ref<{ available: boolean; reason?: string } | null>(null);
// 留空按「仅主人」，和后端 NormalizeBoxAccess 一致。
const boxAccess = computed<string>({
  get: () => (["off", "all"].includes(form.value?.agent_box_access ?? "") ? (form.value?.agent_box_access as string) : "owner"),
  set: (value) => {
    if (form.value) form.value.agent_box_access = value;
  }
});
const agentMode = computed<AgentMode>(() => normalizeAgentMode(form.value?.agent_mode, form.value?.agent_enabled));
const agentSafeModeImpacts = computed(() => safeModeImpactLines(agentSafeModeCatalog.value));
let agentSafeModeCatalogRequest: Promise<void> | null = null;
function loadAgentSafeModeCatalog(): Promise<void> {
  if (!agentSafeModeCatalogRequest) {
    agentSafeModeCatalogRequest = getAgentDefaults()
      .then((defaults) => {
        agentSafeModeCatalog.value = defaults.agent_safe_mode ?? [];
        agentBoxStatus.value = defaults.agent_box_status ?? null;
      })
      .catch(() => {
        // 拿不到时说明文字退回兜底版本，下次再试。
        agentSafeModeCatalogRequest = null;
      });
  }
  return agentSafeModeCatalogRequest;
}
async function loadAgentModeImpact(profileID: string): Promise<AgentModeImpact | null> {
  if (!profileID) return null;
  const [jobs, extensions] = await Promise.allSettled([getAgentModeImpact(profileID), listManagedExtensions(profileID)]);
  return {
    runningCodingJobs: jobs.status === "fulfilled" ? jobs.value.running_coding_jobs : null,
    heldTasks: jobs.status === "fulfilled" ? (jobs.value.held_tasks ?? null) : null,
    enabledMCPServers: extensions.status === "fulfilled" ? extensions.value.items.filter((item) => item.kind === "mcp" && item.enabled).length : null
  };
}
const switchingAgentMode = ref(false);
async function requestAgentModeChange(next: AgentMode): Promise<void> {
  const current = form.value;
  if (!current || switchingAgentMode.value) return;
  const from = agentMode.value;
  if (from === next) return;
  if (needsSafeModeConfirm(from, next)) {
    switchingAgentMode.value = true;
    try {
      const [, impact] = await Promise.all([loadAgentSafeModeCatalog(), loadAgentModeImpact(current.id ?? "")]);
      const confirmed = await askConfirm(safeModeSwitchConfirm(agentSafeModeCatalog.value, impact));
      // 确认框开着的时候换了机器人或重新加载了表单，这次选择作废。
      if (!confirmed || form.value !== current) return;
    } finally {
      switchingAgentMode.value = false;
    }
  }
  current.agent_mode = next;
  current.agent_enabled = true;
  toastSuccess(`已切换到${agentModeLabel(next)}，点「保存配置」后生效`);
}
const agentModeSelection = computed<string>({
  get: () => agentMode.value,
  set: (value) => {
    void requestAgentModeChange(normalizeAgentMode(value));
  }
});

const commandSandboxMode = computed<string>({
  get: () => form.value?.agent_command_sandbox || "auto",
  set: (value) => {
    if (form.value) form.value.agent_command_sandbox = value;
  }
});
const privateAllowedUsers = ref<string[]>([]);
const oneBotHTTPSecretDraft = ref("");
const telegramTokenDraft = ref("");
const qqSecretDraft = ref("");
const iMessagePasswordDraft = ref("");
const iMessageWebhookDraft = ref("");
const iMessageTesting = ref(false);
const iMessageTestResult = ref<IMessageProbeResult | null>(null);
const iMessageTestSummary = computed(() => {
  const result = iMessageTestResult.value;
  if (!result) return "";
  if (!result.connected) return `连不上：${result.error || "未知错误"}`;
  const account = result.detected_imessage ? `，登录账号 ${result.detected_imessage}` : "";
  const privateAPI = result.private_api && result.helper_connected ? "Private API 已启用，可以引用回复" : "未启用 Private API，引用回复会退回普通发送";
  return `已连接 BlueBubbles ${result.server_version || ""}${account}；${privateAPI}。`;
});

async function probeIMessageServer(): Promise<void> {
  if (!form.value) return;
  iMessageTesting.value = true;
  iMessageTestResult.value = null;
  try {
    iMessageTestResult.value = await testIMessageServer(form.value.id ?? "", form.value.imessage_server_url ?? "", iMessagePasswordDraft.value);
  } catch (error) {
    iMessageTestResult.value = { connected: false, error: error instanceof Error ? error.message : String(error) };
  } finally {
    iMessageTesting.value = false;
  }
}

// 每个平台的凭据都走同一套「留空沿用、点开才取明文」的流程，差别只有草稿变量。
// 后端的字段名有固定规律（<字段> 和 <字段>_configured），所以这里只登记草稿，
// 读取和判断都按约定推导——否则每加一个平台都要在三个 switch 里各补一遍。
const tokenDrafts = {
  onebot_access_token: tokenDraft,
  onebot_http_secret: oneBotHTTPSecretDraft,
  telegram_bot_token: telegramTokenDraft,
  qq_app_secret: qqSecretDraft,
  imessage_password: iMessagePasswordDraft,
  imessage_webhook_token: iMessageWebhookDraft
} satisfies Record<string, Ref<string>>;

type TokenField = keyof typeof tokenDrafts;

const emptyRevealState = (): Record<TokenField, boolean> =>
  Object.fromEntries(Object.keys(tokenDrafts).map((key) => [key, false])) as Record<TokenField, boolean>;

// 凭据输入框共用一套「查看」状态：key 是字段名，值表示当前是否明文显示。
const tokenRevealed = ref<Record<TokenField, boolean>>(emptyRevealState());
const tokenRevealBusy = ref<TokenField | "">("");

function tokenDraftRef(field: TokenField): Ref<string> {
  return tokenDrafts[field];
}

/** 按后端的命名约定读取任意字段，配合上面的 tokenDrafts 表使用。 */
function readField(config: BotProfileConfig | null, key: string): unknown {
  return config ? (config as unknown as Record<string, unknown>)[key] : undefined;
}

function tokenConfigured(field: TokenField): boolean {
  return Boolean(readField(form.value, `${field}_configured`));
}

function tokenValue(config: BotProfileConfig, field: TokenField): string {
  return (readField(config, field) as string | undefined) ?? "";
}

// 用 CSPRNG 生成足够长的随机 token，满足后端的最低长度要求；
// 生成后自动切到明文，方便用户复制到 OneBot 客户端。
function generateOneBotToken(): void {
  const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789";
  const bytes = new Uint8Array(32);
  crypto.getRandomValues(bytes);
  let token = "";
  for (const byte of bytes) {
    token += alphabet[byte % alphabet.length];
  }
  tokenDraft.value = token;
  tokenRevealed.value.onebot_access_token = true;
  toastSuccess("已生成随机 Token，请同步填写到 OneBot 客户端");
}

// 点「查看」才去后端要一次真实凭据：草稿是空的说明用户没改过,值只在服务端,
// 常规配置接口不会带回来。取到后填进草稿,再保存等于原样写回,不会误清空。
async function toggleTokenReveal(field: TokenField): Promise<void> {
  if (tokenRevealed.value[field]) {
    tokenRevealed.value = { ...tokenRevealed.value, [field]: false };
    return;
  }
  const draft = tokenDraftRef(field);
  if (!draft.value && tokenConfigured(field)) {
    tokenRevealBusy.value = field;
    try {
      const secrets = await getBotProfileConfig(true);
      const profileID = form.value?.id;
      const profile = (secrets.profiles ?? []).find((item) => item.id === profileID) ?? secrets;
      draft.value = tokenValue(profile, field);
    } catch (error) {
      toastError(error instanceof Error ? error.message : "读取凭据失败");
      return;
    } finally {
      tokenRevealBusy.value = "";
    }
  }
  tokenRevealed.value = { ...tokenRevealed.value, [field]: true };
}

/** OneBot v11 与 Telegram 的接入字段完全不同。 */
/** 账号字段在不同平台叫法不同，列表卡片的占位文案跟着平台走。 */
function accountPlaceholder(profile: BotProfileConfig): string {
  // 内置机器人没有平台账号，「未填账号」会让人以为没配好。
  if (profile.platform === "local") return "只在 Diana 里";
  return "未填账号";
}

/** 平台筛选项，按机器人实际使用的平台生成。 */
const selectedPlatforms = ref<string[]>([]);

function platformCategoryOf(profile: BotProfileConfig): { category: string; label: string } {
  const def = platforms.value.find((item) => item.id === profile.platform);
  return { category: def?.category ?? "other", label: def?.category_label ?? "其他" };
}

const platformFilters = computed(() => {
  const byCategory = new Map<string, { category: string; label: string; count: number }>();
  for (const profile of profiles.value) {
    const { category, label } = platformCategoryOf(profile);
    const current = byCategory.get(category);
    byCategory.set(category, { category, label, count: (current?.count ?? 0) + 1 });
  }
  return [...byCategory.values()];
});

// 空数组表示「全部」，这样新增平台时不用回头维护默认选中列表。
const allPlatformsSelected = computed(() => selectedPlatforms.value.length === 0);

const filteredProfiles = computed(() => {
  if (allPlatformsSelected.value) {
    return profiles.value;
  }
  return profiles.value.filter((profile) => selectedPlatforms.value.includes(platformCategoryOf(profile).category));
});

function selectAllPlatforms(): void {
  selectedPlatforms.value = [];
}

// 单选切换：点哪个平台就只看哪个，不保留上一个选中项。
// 再点一次当前选中的标签回到「全部」。
function togglePlatform(category: string): void {
  const only = selectedPlatforms.value.length === 1 && selectedPlatforms.value[0] === category;
  selectedPlatforms.value = only ? [] : [category];
}

// 打开合并转发时两个阈值都空着，就先填上新建机器人的默认 240 字，免得开了等于没开。
function onForwardReplyToggle(): void {
  const current = form.value;
  if (!current?.forward_reply_enabled) {
    return;
  }
  if (!(Number(current.forward_reply_threshold) > 0) && !(Number(current.forward_reply_chunk_threshold) > 0)) {
    current.forward_reply_threshold = 240;
  }
}
const isOneBotPlatform = computed(() => {
  const id = form.value?.platform ?? "";
  const def = platforms.value.find((item) => item.id === id);
  if (!def && isRetiredPlatform(id)) return false;
  return def ? def.protocol.startsWith("onebot") : true;
});

/** 当前平台的 ID，用于在接入区按平台切换凭据表单。 */
const currentPlatform = computed(() => form.value?.platform ?? "");

function endpointHostname(endpoint: string): string {
  const trimmed = endpoint.trim();
  if (!trimmed) return "";
  try {
    // ws://host:port/path 与 http(s) 都能被 URL 解析。
    return (new URL(trimmed).hostname || "").replace(/^\[|\]$/g, "").toLowerCase();
  } catch {
    return "";
  }
}

function isLocalOriginHost(host: string): boolean {
  return host === "localhost" || host.endsWith(".localhost") ||
    host === "0.0.0.0" || host === "::" || host === "::1" ||
    host.startsWith("127.") || host === "host.docker.internal";
}

/**
 * 正向 ws / HTTP 接入下，文件和图片靠「接入端回源 Diana」投递：后端按这里填的
 * 地址推主机名，再加 Diana 自己的 Web 端口。填回环或 docker 内网名时多半没事；
 * 填的是另一台主机（和浏览器当前访问 Diana 用的主机名也对不上）时，接入端很
 * 可能回源失败，必须在服务端显式配置 storage.local_media_base_url——这种情况
 * 要在界面上直接警告，而不是只留一行灰字 hint。纯函数，便于单测。
 */
const oneBotTransportOptions: AppSelectOption[] = [
  { value: "reverse_ws", label: "反向 WebSocket" },
  { value: "forward_ws", label: "正向 WebSocket" },
  { value: "http", label: "HTTP API + HTTP 事件上报" }
];

// 媒体回源基址是实例级设置，放在接入页是因为只有配连接时才想得到它；
// 跟着机器人的保存按钮一起提交，没改就不发请求。
const mediaBaseURLDraft = ref("");
const mediaBaseURLLoaded = ref<MediaBaseURLSetting | null>(null);
const mediaBaseURLSource = computed(() => mediaBaseURLLoaded.value?.source ?? "auto");
const mediaBaseURLLoading = ref(true);
const mediaBaseURLError = ref("");
const mediaBaseURLSourceLabel = computed(() => ({
  database: "已保存的设置",
  config: "config.yaml",
  auto: "自动推断"
})[mediaBaseURLSource.value]);
function applyMediaBaseURL(setting: MediaBaseURLSetting): void {
  mediaBaseURLLoaded.value = setting;
  mediaBaseURLDraft.value = setting.base_url;
}
async function loadMediaBaseURL(): Promise<void> {
  mediaBaseURLLoading.value = true;
  mediaBaseURLError.value = "";
  try {
    applyMediaBaseURL(await getMediaBaseURLSetting());
  } catch (error) {
    mediaBaseURLError.value = error instanceof Error ? error.message : "媒体回源基址加载失败";
  } finally {
    mediaBaseURLLoading.value = false;
  }
}
// 和加载时的生效值比，没改就不发请求；没加载成功时不知道原值，也不写。
async function saveMediaBaseURLIfChanged(): Promise<void> {
  const loaded = mediaBaseURLLoaded.value;
  const next = mediaBaseURLDraft.value.trim().replace(/\/+$/, "");
  if (!loaded || next === loaded.base_url) return;
  mediaBaseURLError.value = "";
  applyMediaBaseURL(await saveMediaBaseURLSetting({ base_url: next }));
}

function oneBotMediaOriginWarningText(transport: string, wsEndpoint: string, httpEndpoint: string, currentHost: string): string {
  if (transport === "reverse_ws") return "";
  const host = endpointHostname(transport === "forward_ws" ? wsEndpoint : httpEndpoint);
  if (!host) return "";
  if (isLocalOriginHost(host) || host === (currentHost || "").replace(/^\[|\]$/g, "").toLowerCase()) return "";
  return `接入端将按 ${host} 回源拉取文件/媒体（端口为 Diana 的 Web 端口）。若该主机访问不到 Diana，文件发送会失败，请在下方填写媒体回源基址。`;
}

const oneBotMediaOriginWarning = computed(() => {
  if (!isOneBotPlatform.value || mediaBaseURLSource.value !== "auto") return "";
  return oneBotMediaOriginWarningText(
    form.value?.onebot_transport || "reverse_ws",
    form.value?.onebot_ws_endpoint ?? "",
    form.value?.onebot_http_url ?? "",
    window.location.hostname || ""
  );
});

/**
 * 回调型平台要把这个地址填到对方后台。
 *
 * 用浏览器当前的 origin 拼：用户是从哪个地址访问控制台的，多半也就是外部能
 * 访问到的那个地址。内网访问时拼出来的是内网地址，所以旁边要提示必须公网可达。
 */
const callbackURL = computed(() => {
  const path = platformDefinition(currentPlatform.value)?.callback_path ?? "";
  if (!path) return "";
  const origin = typeof window === "undefined" ? "" : window.location.origin;
  const url = origin ? `${origin}${path}` : path;
  if (currentPlatform.value !== "imessage") return url;
  // BlueBubbles 的 webhook 只能靠地址里的 token 证明来源，给出带 token 的完整地址，
  // 免得用户自己拼时顺手填成服务器密码。
  const token = iMessageWebhookDraft.value.trim() || iMessageWebhookSaved.value;
  return `${url}?token=${token ? encodeURIComponent(token) : "保存后生成"}`;
});

// 已保存的 webhook token 只以 configured 标志回传；编辑 iMessage 机器人时单独取一次明文，
// 用来拼回调地址。
const iMessageWebhookSaved = ref("");
watch(
  () => [form.value?.id, currentPlatform.value, form.value?.imessage_webhook_token_configured] as const,
  async ([id, platform, configured]) => {
    iMessageWebhookSaved.value = "";
    if (platform !== "imessage" || !configured || !id) return;
    try {
      const secrets = await getBotProfileConfig(true);
      const profile = (secrets.profiles ?? []).find((item) => item.id === id) ?? secrets;
      if (form.value?.id === id) iMessageWebhookSaved.value = profile.imessage_webhook_token ?? "";
    } catch {
      /* 取不到时地址里显示占位，用户仍可点「查看」手动取 */
    }
  },
  { immediate: true }
);

async function copyCallbackURL(): Promise<void> {
  if (!callbackURL.value) return;
  try {
    await navigator.clipboard.writeText(callbackURL.value);
    toastSuccess("回调地址已复制");
  } catch {
    toastError("复制失败，请手动选中地址");
  }
}

// 机器人配置项太多（41 个字段），平铺成一列要滚 6 屏。按「配一次就不动」
// 和「经常调」的区别分区，每区一屏内看完。
//
// 顺序按新建一台机器人的配置次序排：先接上通道，再指定模型——没有模型
// 后面全都跑不起来，所以它排在行为和人设之前。模板里的面板顺序与这里
// 保持一致，免得读代码时对不上。
const editorTabs = [
  { key: "access", label: "接入" },
  { key: "model", label: "模型" },
  { key: "persona", label: "人设" },
  { key: "behavior", label: "行为" },
  { key: "context", label: "上下文" },
  { key: "advanced", label: "高级" }
] as const;
type EditorTab = (typeof editorTabs)[number]["key"];
const editorTab = ref<EditorTab>("access");
const residencyPanel = ref<InstanceType<typeof AgentResidencyPanel> | null>(null);
const defaultRecallReplyAutoDeleteDelaySeconds = 60;
const maximumRecallReplyAutoDeleteDelaySeconds = 60 * 60;
// 临时响应屏蔽的默认值与上限，和后端 types.go 里的同名常量保持一致。
const defaultReplySuppressionMinMinutes = 10;
const defaultReplySuppressionMaxMinutes = 30;
const defaultBotReplyLoopThreshold = 3;
const defaultReplyRefusalThreshold = 4;
const maximumReplySuppressionMinutes = 24 * 60;
const maximumReplySuppressionThreshold = 20;
// 回复疲劳阈值的默认值，和后端 reply_fatigue.go 保持一致；不设上限。
const defaultReplyFatigueLimit = 1;
const platforms = ref<BotPlatform[]>([]);

// 能不能渲染 Markdown 由后端的平台注册表说了算，前端不另维护一份清单——
// 两处各写一份，新增平台时必然有一边忘记改。
function platformSupportsRichText(id: string | undefined): boolean {
  return platforms.value.find((item) => item.id === id)?.rich_text === true;
}
const richTextPlatform = computed(() => platformSupportsRichText(form.value?.platform));

// 换平台时「发送 Markdown」跟着回到新平台的默认值：这个开关保存时总是显式落库，
// 从 Telegram 复制过来再改成 QQ 官方机器人，不重置就会带着「发送 Markdown」上线，
// 标记以字面量出现在聊天里。
function changeFormPlatform(value: string): void {
  if (!form.value) return;
  form.value.platform = value;
  form.value.connection_profile_id = "";
  form.value.markdown_to_plain = !platformSupportsRichText(value);
}
const page = ref<"list" | "edit">("list");

// 表头吸顶之后（.view-header 全站生效），右侧状态卡的停靠位置要落在它下面。
// 表头会随窗口宽度换行、按钮也会随运行状态增减，高度不是常数，写死一个数
// 迟早错位——所以量出来写进 CSS 变量，让样式表去用。
const viewRoot = ref<HTMLElement | null>(null);
const viewHeader = ref<HTMLElement | null>(null);
const editorContent = ref<HTMLElement | null>(null);
const mobileOutline = ref<HTMLElement | null>(null);
const { sections: outlineSections, active: outlineActive, jump: jumpToSection } = useSectionOutline(editorContent, editorTab, () => {
  const topbarHeight = parseFloat(getComputedStyle(document.documentElement).getPropertyValue("--topbar-height")) || 56;
  const header = viewHeader.value;
  const headerHeight = header && getComputedStyle(header).position === "sticky" ? header.getBoundingClientRect().height : 0;
  const mobileHeight = mobileOutline.value?.getBoundingClientRect().height ?? 0;
  return topbarHeight + headerHeight + mobileHeight + 16;
});
let headerResizeObserver: ResizeObserver | null = null;

function trackHeaderHeight(): void {
  if (typeof ResizeObserver === "undefined") return;
  headerResizeObserver = new ResizeObserver(() => {
    const header = viewHeader.value;
    const root = viewRoot.value;
    if (!header || !root) return;
    root.style.setProperty("--view-header-height", `${Math.round(header.getBoundingClientRect().height)}px`);
  });
  if (viewHeader.value) headerResizeObserver.observe(viewHeader.value);
}
const platformPickerOpen = ref(false);
const creating = ref(false);

const triggerModeOptions: AppSelectOption[] = [
  { value: "smart", label: "智能（推荐）" },
  { value: "strict", label: "严格" },
  { value: "loose", label: "宽松" }
];

// 拒答话术。默认「智能」：什么时候能绕开、什么时候原因本身不能说，是看语境的
// 判断，固定档位在群里连着触发几次会很假。
// 看图方式：描述本来就会写，默认只给描述，要细节时带着问题问视觉理解。
const imageInputModeOptions: AppSelectOption[] = [
  { value: "auto", label: "自动（推荐）", hint: "平时看描述，要看细节时带着问题问视觉理解" },
  { value: "text", label: "仅文字描述", hint: "只看描述，不再追问" },
  { value: "off", label: "关闭", hint: "不经过视觉理解，原图直接给对话模型；对话模型要能看图" }
];

const refusalStrategyOptions: AppSelectOption[] = [
  { value: "smart", label: "智能（推荐）", hint: "先试着改写，改不动再按原因性质决定说不说" },
  { value: "rewrite", label: "尽量改写", hint: "优先绕开，实在不行才模糊拒答" },
  { value: "explain", label: "说明原因", hint: "把不能答的原因直接讲清楚" },
  { value: "vague", label: "模糊拒答", hint: "一律带过，任何情况都不交代原因" }
];

const stickerReplyOrderOptions: AppSelectOption[] = [
  { value: "before", label: "先发表情（默认）" },
  { value: "after", label: "后发表情" },
  { value: "auto", label: "让模型决定" }
];

const replyReferenceModeOptions: AppSelectOption[] = [
  { value: "auto", label: "让模型自己决定（默认）" },
  { value: "on", label: "总是引用" },
  { value: "off", label: "从不引用" }
];

const disclosureOptions: AppSelectOption[] = [
  { value: "owner", label: "仅主人" },
  { value: "everyone", label: "所有人" }
];

const welcomeModeOptions: AppSelectOption[] = [
  { value: "fixed", label: "固定文本" },
  { value: "template", label: "口吻模板池" },
  { value: "llm", label: "按人设实时生成" }
];

const mentionUserModeOptions: AppSelectOption[] = [
  { value: "auto", label: "让模型自己决定（默认）" },
  { value: "on", label: "总是 @" },
  { value: "off", label: "从不 @" }
];


// ---- 世界书（世界观设定库） ----
// 条目在「档案 → 世界书」里编辑，这里只读条数给入口按钮用；world_book_enabled 跟着机器人配置走。

const worldBookNodes = ref<WorldBookNode[]>([]);

async function loadWorldBook(): Promise<void> {
  try {
    worldBookNodes.value = (await listWorldBook()).nodes ?? [];
  } catch {
    // 世界书读不出来不该挡住机器人页：没有设定集机器人照样聊天。
    worldBookNodes.value = [];
  }
}

function setParticipation(value: ParticipationPreferences | undefined): void {
  if (!form.value || !value) return;
  form.value.response_mode = "custom";
  form.value.chat_in_level = undefined;
  form.value.chat_in_enabled = undefined;
  form.value.natural_interjection_enabled = undefined;
  form.value.chat_in_threshold = undefined;
  form.value.chat_in_chance = undefined;
  form.value.participation = value;
}

// 新群默认在群管理里改，这里只是把读到的值原样带回去：保存机器人配置不该
// 顺手把它重置成默认的「新群照常工作」。
const admissionMode = computed(() => form.value?.group_admission?.mode ?? "blacklist");

const privateAdmissionModeOptions = computed<AppSelectOption[]>(() => [
  ...(form.value?.private_admission?.mode === "disabled"
    ? [{ value: "disabled", label: "关闭（旧配置）", hint: "主人也被拦截，请切换到仅主人以恢复私聊" }]
    : []),
  { value: "owner_only", label: "仅主人", hint: "非主人的私聊静默忽略" },
  { value: "all", label: "所有人", hint: "任何用户的私聊都会响应" },
  { value: "whitelist", label: "白名单", hint: "仅主人与白名单用户的私聊响应" }
]);

const privateAdmissionMode = computed(() => {
  const mode = form.value?.private_admission?.mode;
  return mode === "disabled" || mode === "all" || mode === "whitelist" ? mode : "owner_only";
});

function setPrivateAdmissionMode(mode: "disabled" | "all" | "owner_only" | "whitelist"): void {
  if (!form.value) {
    return;
  }
  form.value.private_admission = { ...(form.value.private_admission ?? {}), mode: mode === "disabled" ? "owner_only" : mode };
}

// 全局门槛用 null 表示「不设门槛」，和群级的「跟随全局」是不同语义，
// 所以全局表单不给「跟随」那一档。
const globalGate = computed({
  get: () => form.value?.reply_gate ?? {},
  set: (value) => {
    if (form.value) {
      form.value.reply_gate = value;
    }
  }
});

const status = computed(() => stream.status);
const profiles = computed<BotProfileConfig[]>(() => profileSet.value?.profiles ?? []);
// 扫码要挂在一台已经按微信平台保存过的机器人上；刚在下拉框里切过来还没保存时，
// 后端会拒绝，干脆先让面板提示保存。
const weixinLoginProfileID = computed(() => {
  const id = form.value?.id;
  if (creating.value || !id) return undefined;
  return profiles.value.find((profile) => profile.id === id)?.platform === "weixin" ? id : undefined;
});
const copiedFrom = ref<Pick<BotProfileConfig, "id" | "name" | "platform" | "connection_profile_id"> | null>(null);
const copySourceID = ref("");
const copySourceOptions = computed<AppSelectOption[]>(() => [
  { value: "", label: "选择配置来源" },
  ...profiles.value.filter((profile) => profile.id).map((profile) => ({ value: profile.id!, label: profile.name || "未命名机器人", hint: platformName(profile.platform) }))
]);
const copiedConnectionSource = computed(() => form.value?.platform === "onebot-v11" && copiedFrom.value?.platform === "onebot-v11" ? copiedFrom.value.connection_profile_id || copiedFrom.value.id : undefined);
async function copySelectedProfile(): Promise<void> {
  const source = profiles.value.find((profile) => profile.id === copySourceID.value);
  if (source) await beginCopyProfile(source);
}
async function beginCopyProfile(source: BotProfileConfig): Promise<void> {
  if (busy.value) return;
  busy.value = true;
  try {
    const defaults = await getNewBotProfileDefaults(source.platform || "onebot-v11");
    setForm(copyBotConfiguration(source, defaults));
    copiedFrom.value = { id: source.id, name: source.name, platform: source.platform, connection_profile_id: source.connection_profile_id };
    creating.value = true;
    platformPickerOpen.value = false;
    editorTab.value = "access";
    page.value = "edit";
  } catch (error) {
    toastError(error instanceof Error ? error.message : "复制机器人配置失败");
  } finally {
    busy.value = false;
  }
}
const connectionConflict = computed(() => form.value ? findWebSocketConnectionConflict(form.value, profiles.value) : undefined);
function reuseConflictingConnection(): void {
  const source = connectionConflict.value;
  if (!form.value || !source?.id || connectionUsers(form.value).length) return;
  form.value.connection_profile_id = source.id;
}
const reusableConnections = computed(() => profiles.value.filter((profile) => profile.id && profile.platform === "onebot-v11" && !profile.connection_profile_id));
const connectionOptions = computed<AppSelectOption[]>(() => [
  { value: "", label: "独立配置连接" },
  ...reusableConnections.value.filter((profile) => profile.id !== form.value?.id).map((profile) => ({ value: profile.id!, label: `复用 · ${profile.name || "未命名机器人"}` }))
]);
function connectionAccount(profile: BotProfileConfig): string | undefined {
  return profile.connection_profile_id ? profiles.value.find((source) => source.id === profile.connection_profile_id)?.bot_account : profile.bot_account;
}
function connectionSourceName(profile: BotProfileConfig): string {
  return profiles.value.find((source) => source.id === profile.connection_profile_id)?.name || "来源不存在";
}
function connectionUsers(profile: BotProfileConfig): BotProfileConfig[] {
  if (!profile.id) return [];
  return profiles.value.filter((item) => item.connection_profile_id === profile.id);
}
async function beginCreateShared(source: BotProfileConfig): Promise<void> {
  const platform = platforms.value.find((item) => item.id === source.platform);
  if (platform) await beginCreate(platform, source.id);
}
const relayManagerOpen = ref(false);
const messageRelays = computed<MessageRelayPair[]>(() => profileSet.value?.message_relays ?? []);
const relaySummary = computed(() => {
  const total = messageRelays.value.length;
  if (total === 0) return "把两个会话连起来，两边的消息互相转发。还没有配置链路。";
  const active = messageRelays.value.filter((pair) => pair.enabled).length;
  return active === total ? `已配置 ${total} 条链路，全部在转发。` : `已配置 ${total} 条链路，其中 ${active} 条在转发。`;
});
// 卡片右上角的启停只动这一台机器人的 enabled，其他机器人不受影响。
const profileEnabledToggling = ref("");
async function toggleProfileEnabled(profile: BotProfileConfig, enabled: boolean): Promise<void> {
  if (!profile.id) return;
  profileEnabledToggling.value = profile.id;
  try {
    applyConfig(await saveProfileEnabled(profile.id, enabled));
    toastSuccess(enabled ? `机器人「${profile.name || "未命名"}」已启用` : `机器人「${profile.name || "未命名"}」已停用`);
  } catch (error) {
    toastError(error instanceof Error ? error.message : "机器人启停保存失败");
  } finally {
    profileEnabledToggling.value = "";
  }
}

// 页头的批量开关：全部启用 = 把每台机器人都置为启用；全部停止 = 全部停用。
// 有一台没启用时显示「全部启用」，全部启用后才显示「全部停止」。
const allProfilesEnabled = computed(() => profiles.value.length > 0 && profiles.value.every((profile) => profile.enabled));
async function toggleAllProfiles(enabled: boolean): Promise<void> {
  busy.value = true;
  try {
    applyConfig(await saveAllProfilesEnabled(enabled));
    toastSuccess(enabled ? "全部机器人已启用" : "全部机器人已停用");
  } catch (error) {
    toastError(error instanceof Error ? error.message : "批量启停保存失败");
  } finally {
    busy.value = false;
  }
}
// 运行时的启停是整个进程一份，不分机器人：停掉就是所有启用的机器人一起断开。
async function toggleRuntime(start: boolean): Promise<void> {
  busy.value = true;
  try {
    pushStatusSnapshot(start ? await startBot() : await stopBot());
    toastSuccess(start ? "机器人已启动" : "机器人已停止");
  } catch (error) {
    toastError(error instanceof Error ? error.message : "操作失败");
  } finally {
    busy.value = false;
  }
}
const channelStatuses = computed<readonly BotChannelStatus[]>(() => status.value?.channels ?? (status.value?.channel ? [status.value.channel] : []));
const visibleChannels = computed(() => {
  const profileID = form.value?.id;
  if (!profileID) return channelStatuses.value;
  return channelStatuses.value.filter((channel) => channel.profile_id === profileID);
});
const failedChannels = computed(() => visibleChannels.value.filter((channel) => Boolean(channel.last_error) || channelAccountUnhealthy(channel)));
const platformOptions = computed<AppSelectOption[]>(() => {
  const options: AppSelectOption[] = platforms.value.map((platform) => ({
    value: platform.id,
    label: platform.untested ? `${platform.name}（未测试）` : platform.name,
    hint: platform.protocol
  }));
  // 老配置里的已下线平台不在注册表里，留一个禁用项让下拉框仍显示原始平台 ID。
  const current = form.value?.platform ?? "";
  if (isRetiredPlatform(current)) options.push({ value: current, label: `${current}（已暂时下线）`, disabled: true });
  return options;
});

function platformDefinition(id?: string): BotPlatform | undefined {
  return platforms.value.find((platform) => platform.id === id);
}

/**
 * 注册表里查不到的平台：老版本配过、现在已暂时下线的那几个（例如飞书）。后端仍会
 * 原样列出这些机器人，界面退回显示原始平台 ID 并提示已下线。注册表还没加载时不算。
 */
function isRetiredPlatform(id?: string): boolean {
  return Boolean(id) && platforms.value.length > 0 && !platformDefinition(id);
}

function platformName(id?: string): string {
  return platformDefinition(id)?.name ?? id ?? "未选择平台";
}

function platformProtocol(id?: string): string {
  if (platformDefinition(id)?.protocol.startsWith("onebot-v11")) {
    const source = form.value?.connection_profile_id ? profiles.value.find((profile) => profile.id === form.value?.connection_profile_id) : form.value;
    const mode = source?.onebot_transport || "reverse_ws";
    return ({ reverse_ws: "OneBot v11 反向 WebSocket", forward_ws: "OneBot v11 正向 WebSocket", http: "OneBot v11 HTTP" } as Record<string, string>)[mode] || "OneBot v11";
  }
  if (platformDefinition(id)?.protocol === "diana-local") return "Diana 内置，不接平台";
  return platformDefinition(id)?.protocol ?? "未识别协议";
}

function platformDescription(id?: string): string {
  return platformDefinition(id)?.description ?? "请选择已安装适配器支持的平台。";
}

function profileState(profile: BotProfileConfig): { label: string; tone: string } {
  if (!profile.enabled) return { label: "未启用", tone: "idle" };
  const channel = channelStatuses.value.find((item) => item.profile_id === profile.id);
  if (channel && channelAccountUnhealthy(channel)) return { label: channelStatusLabel(channel), tone: "error" };
  if (channel?.connected) return { label: "已连接", tone: "online" };
  if (channel?.last_error) return { label: "连接失败", tone: "error" };
  if (status.value?.running) return { label: "连接中", tone: "pending" };
  return { label: "已停止", tone: "idle" };
}

function onMessageRelaysSaved(config: BotProfileConfig): void {
  applyConfig(config);
  relayManagerOpen.value = false;
  toastSuccess("消息互通链路已保存");
}

// —— 模型分配 ——
// 细分用途：要写文字的旁路调用，从「意图识别」里拆出来——那一档能绑只做判断的模型，
// 这些绑上去只会每次先失败一次再降级。再按时机分两档：回复辅助在回复发出前同步跑，
// 要快；后台生成在回复之外异步跑，慢一点没关系。
const purposeRoleKeys = ["reply_tone", "reply_assist", "background"] as const;

// 音视频插槽：不配就没有这项能力，不跟随对话——对话模型接不了这些接口。
const mediaRoleKeys = ["tts", "stt", "video"] as const;
type MediaRoleKey = (typeof mediaRoleKeys)[number];

type RoleKey = "chat" | "vision" | "intent" | "image" | "media_parse" | "embedding" | (typeof purposeRoleKeys)[number] | MediaRoleKey;
type RoleRoute = { profile_id?: string; group?: string; model: string; provider_id?: string; model_id?: string; follow_chat?: boolean; weight?: number; disabled?: boolean; standby?: boolean; reasoning_effort?: string };
// params 只在音视频插槽的主路由上有，后备沿用同一份。
// reasoning_effort 随每条模型路由保存；空表示不发，交给模型默认。
type RoleAssignment = RoleRoute & { routing_strategy?: "smart" | "failover" | "round_robin" | "weighted"; fallbacks?: RoleRoute[]; params?: Record<string, string> };
type ModelRoleRow = { key: RoleKey; label: string; sublabel?: string; description: string };
const modelRoleRows: ModelRoleRow[] = [
  {
    key: "chat",
    label: "对话",
    description: "机器人聊天回复用的模型。其他用途选「跟随对话」时也用这里的模型。"
  },
  {
    key: "vision",
    label: "视觉理解",
    sublabel: "可选",
    description: "替对话模型看图、写图片描述。对话模型能看图时跟随对话即可；对话模型不能看图，或想单独指定写描述的模型时再配。"
  },
  {
    key: "media_parse",
    label: "媒体解析",
    sublabel: "可选",
    description: "看图片、视频和识别图中文字用的模型。不指定时沿用视觉理解。"
  },
  {
    key: "intent",
    label: "意图识别",
    description:
      "判断该不该接话、回复能不能发出去。只做判断、不写文字，可以选专门的判断模型。"
  }
];
// 生图和其余几档不是一类活——那些都在读和写文字，它只出图——排在最后，不夹在
// 文字用途中间。
const imageRoleRow: ModelRoleRow = {
  key: "image",
  label: "图片生成",
  description: "生成和编辑图片。选「跟随对话」时，对话模型本身必须支持出图。"
};
// 回复辅助留空时沿用后台生成（它就是从那一档拆出来的），后台生成留空时跟随对话。
const purposeRoleRows: ModelRoleRow[] = [
  {
    key: "reply_tone",
    label: "回复口吻",
    sublabel: "最终表达",
    description: "把想好的回复改写成最终的聊天口吻。不指定时跟随对话，单独指定时选个快且便宜的模型就行。"
  },
  {
    key: "background",
    label: "后台生成",
    sublabel: "好感度 · 记忆",
    description:
      "评估好感度、整理长期记忆、筛选订阅推送。在后台慢慢做，不影响回复速度，适合选便宜的模型。不指定时跟随对话。"
  },
  {
    key: "reply_assist",
    label: "回复辅助",
    sublabel: "指代 · 摘要 · 提示",
    description:
      "回复前的准备工作：理解指代、总结较早的聊天、回应戳一戳、写出错时的提示语等。它慢回复就慢，选个响应快的模型。不指定时沿用后台生成。"
  }
];

// 向量嵌入只给语义检索用，接的是 /embeddings，对话模型顶替不了，所以没有「跟随对话」。
// 不选时自动取提供商里 embedding 分组的第一个配置档，和这一档出现之前一样。
// 向量按模型名存取，换模型后旧消息要重新向量化才搜得到，也就不给后备：失败换一个
// 模型生成的向量和库里的对不上。
const embeddingRoleRow: ModelRoleRow = {
  key: "embedding",
  label: "向量嵌入",
  sublabel: "语义检索",
  description:
    "按意思搜聊天记录用的模型，只在开了「语义检索」时才用。不指定时自动选提供商里第一个向量模型。换模型后，旧消息要等重新处理完才能搜到。"
};

const mediaRoleRows: ModelRoleRow[] = [
  {
    key: "tts",
    label: "语音合成",
    sublabel: "可选 · TTS",
    description:
      "让机器人能发语音消息。支持 OpenAI 兼容、ElevenLabs、MiniMax、火山、百炼、Azure、GPT-SoVITS 等；免费的 Edge 朗读和谷歌翻译朗读不用另配提供商。"
  },
  {
    key: "stt",
    label: "语音识别",
    sublabel: "可选 · STT",
    description:
      "把收到的语音转成文字，机器人才听得懂。支持 Whisper 等 OpenAI 兼容服务、ElevenLabs、MiMo，也可以用内置的「本机 Whisper」。"
  },
  {
    key: "video",
    label: "视频生成",
    sublabel: "可选",
    description:
      "让机器人能按文字或图片生成视频，支持可灵、Vidu、Seedance、Runway、Luma、MiniMax 等。能出图的人都能用，生成好了再发出来。不配就没有这项能力。"
  }
];

function mediaParamFieldsFor(role: RoleKey): MediaParamField[] {
  const assignment = roleForm.value[role];
  const builtin = builtinSpeechAPIs[assignment?.profile_id ?? ""];
  const profile = selectedRoleProfiles(role, assignment)[0];
  // 视频接口不按地址猜，没选就是 Sora 格式。
  const api = role === "video" ? assignment?.params?.api ?? "" : builtin || resolveSpeechAPI(assignment?.params?.api, profile?.base_url);
  const fields = mediaParamFields(role, api, Boolean(builtin));
  if (builtin) return fields;
  // 旧机器人配置仍可编辑；新建的服务参数统一到提供商，插槽只选模型。
  const legacy = Object.keys(assignment?.params ?? {}).some(key => !isSpeechBehaviorParam(key));
  const configured = profile?.speech_params?.[role as "tts" | "stt" | "video"] !== undefined;
  return legacy && !configured ? fields : fields.filter(field => isSpeechBehaviorParam(field.key));
}

function isMediaRole(role: RoleKey): role is MediaRoleKey {
  return mediaRoleKeys.includes(role as MediaRoleKey);
}

function mediaParamValue(role: RoleKey, key: string): string {
  return roleForm.value[role]?.params?.[key] ?? "";
}

function setMediaParam(role: RoleKey, key: string, value: string): void {
  const assignment = roleForm.value[role];
  if (!assignment) return;
  const params = updateSpeechParam(assignment.params ?? {}, key, value);
  assignment.params = Object.keys(params).length > 0 ? params : undefined;
}

// 思考强度只对读写文字的用途有意义；生图和音视频插槽不是对话模型，不显示。
// 跟随对话的那几档连同思考强度一起跟着对话走，也不显示。
function roleSupportsReasoning(role: RoleKey): boolean {
  return role !== "image" && role !== "embedding" && !isMediaRole(role);
}

function roleReasoningOptions(role: RoleKey, route: RoleRoute): AppSelectOption[] {
  const profiles = selectedRoleProfiles(role, route);
  const metadata = profiles.map(profile => profileModels(profile).find(model => model.id === route?.model)?.reasoning_efforts);
  // Group routes can select multiple providers: only disable a level if every
  // possible primary provider has metadata and none supports it.
  const supported = metadata.length && metadata.every(values => values?.length)
    ? [...new Set(metadata.flatMap(values => values ?? []))] : undefined;
  return reasoningOptions(route?.reasoning_effort ?? "", supported, "", "模型默认（不发）");
}

function clearRole(role: RoleKey): void {
  delete roleForm.value[role];
}

// 细分用途只有这两档，直接和其他用途一起铺开，不再折叠。音视频插槽排在最后。
const visibleModelRoleRows = [...modelRoleRows, ...purposeRoleRows, embeddingRoleRow, imageRoleRow, ...mediaRoleRows];

function isPurposeRole(role: RoleKey): boolean {
  return purposeRoleKeys.includes(role as (typeof purposeRoleKeys)[number]);
}

// 媒体解析和细分用途可以不配，不配时模型一栏锁定，占位文字说明它跟着谁走。
function isOptionalRole(role: RoleKey): boolean {
  return role === "media_parse" || role === "embedding" || isPurposeRole(role) || isMediaRole(role);
}

// 只能配一个模型的用途：向量嵌入换模型就和库里的向量对不上，不做后备。
function roleSingleRoute(role: RoleKey): boolean {
  return role === "embedding";
}

// 细分用途留空时跟着谁：回复辅助先找后台生成，后台生成直接跟随对话。
function purposeRoleFallbackLabel(role: RoleKey): string {
  return role === "reply_assist" ? "后台生成" : "对话";
}

function roleModelPlaceholder(role: RoleKey): string {
  if (!roleForm.value[role]) {
    if (role === "media_parse") return "跟随视觉理解模型";
    if (isPurposeRole(role)) return `跟随${purposeRoleFallbackLabel(role)}模型`;
    if (isMediaRole(role)) return "未配置，不启用";
    if (role === "embedding") return "自动：embedding 分组优先，没有就用内置模型";
  }
  return roleForm.value[role]?.follow_chat ? "跟随对话模型" : "请选择模型（必填）";
}

// 所有用途都在侧栏中，右侧只展开当前选择的用途。
const selectedModelRole = ref<RoleKey>("chat");
const searchSummary = computed(() => {
  const value = form.value?.web_search_override;
  if (!value) return "默认配置";
  if (value.disabled) return "已关闭";
  return value.source_priority === "browser" ? "浏览器优先" : value.source_priority === "api" ? "API 优先" : "按列表顺序";
});const modelRouteSearch = ref("");
const modelRouteStatusFilter = ref("all");
const modelRouteStatusOptions = [
  { value: "all", label: "全部状态" },
  { value: "enabled", label: "已启用" },
  { value: "disabled", label: "已停用" },
  { value: "standby", label: "后备模型" },
  { value: "cooling", label: "冷却中" },
  { value: "degraded", label: "近期失败" }
];
// source 只给向量嵌入用：在弹窗里选「自动」或「不启用」时记在这里，不落到 draft 上。
const modelRouteEditor = ref<{ role: RoleKey; index: number; adding: boolean; draft: RoleRoute; baseline: string; source?: string } | null>(null);
const modelRouteEditorError = ref("");
watch(selectedModelRole, clearModelRouteFilters);
const modelRoutingStrategies = [
  { value: "smart", label: "智能切换", hint: "按顺序使用，冷却中的渠道暂时让后", icon: GitBranch },
  { value: "failover", label: "主备切换", hint: "失败时按顺序切换", icon: GitBranch },
  { value: "round_robin", label: "轮询", hint: "请求依次均匀分配", icon: RotateCcw },
  { value: "weighted", label: "加权轮询", hint: "按渠道权重分配", icon: SlidersHorizontal }
];

const defaultModelRecoveryPolicy: ModelRecoveryPolicy = {
  transient_retries: 2,
  retry_delay_milliseconds: 700,
  transient_cooldown_seconds: 10,
  status_cooldown_seconds: 60,
  max_cooldown_seconds: 1800,
  respect_retry_after: true,
  failures_before_cooldown: 3
};

function modelRecoveryPolicy(): ModelRecoveryPolicy {
  return form.value?.model_recovery_policy ?? defaultModelRecoveryPolicy;
}

function modelRecoveryIsCustom(): boolean {
  return !!form.value?.model_recovery_policy;
}

function setModelRecoveryPolicyField<K extends keyof ModelRecoveryPolicy>(key: K, value: ModelRecoveryPolicy[K]): void {
  if (!form.value) return;
  form.value.model_recovery_policy = { ...modelRecoveryPolicy(), [key]: value };
}

function resetModelRecoveryPolicy(): void {
  if (form.value) delete form.value.model_recovery_policy;
}

// 生图、语音、视频的失败也记进冷却表了，所有用途都能选智能切换。
function modelRoutingStrategiesFor(_role: RoleKey): AppSelectOption[] {
  return modelRoutingStrategies;
}

// 「跟随对话」可以只是候选表里的一行，和独立模型并排；整张表只有这一行时就是整档跟随。
function isPureFollowChat(assignment?: RoleRoute & { fallbacks?: RoleRoute[] }): boolean {
  return !!assignment?.follow_chat && !assignment.fallbacks?.length;
}

// 对话是被跟随的那一档，不能跟随自己；音视频插槽和向量嵌入没有可跟随的对话模型。
function roleCanFollowChat(role: RoleKey): boolean {
  return role !== "chat" && role !== "embedding" && !isMediaRole(role);
}

// 不单独配置时本来就跟着对话走的细分用途：没配时表里那一行就是「跟随对话」，添加模型时把它留下。
function roleDefaultsToFollowChat(role: RoleKey): boolean {
  return isPurposeRole(role) && purposeRoleFallbackLabel(role) === "对话";
}

function effectiveModelRoutingStrategy(role: RoleKey): NonNullable<RoleAssignment["routing_strategy"]> {
  const assignment = roleForm.value[role];
  if (isPureFollowChat(assignment) && role !== "chat") return effectiveModelRoutingStrategy("chat");
  const strategy = assignment?.routing_strategy?.trim();
  if (strategy === "failover" || strategy === "round_robin" || strategy === "weighted") return strategy;
  return "smart";
}

function clearModelRouteFilters(): void {
  modelRouteSearch.value = "";
  modelRouteStatusFilter.value = "all";
}

// 向量嵌入可以像视频生成一样「不启用」：存成 disabled 的一档，后端不再找向量模型。
// 和语义检索开关分开：语义检索开着时退回只按关键词搜。向量嵌入只有一个模型，这一档的
// disabled 就是整档不启用。
function embeddingOff(role: RoleKey): boolean {
  return role === "embedding" && !!roleForm.value.embedding?.disabled;
}

function setEmbeddingOff(off: boolean): void {
  const current = roleForm.value.embedding;
  if (off) {
    roleForm.value.embedding = { ...(current ?? { model: "" }), disabled: true };
    return;
  }
  // 停用前选过模型就恢复它，没选过就回到「自动」。
  if (current?.model?.trim()) roleForm.value.embedding = { ...current, disabled: undefined };
  else delete roleForm.value.embedding;
}

// 没单独配置、走默认来源的用途。跟随对话不算：它是表里实实在在的一行。
function modelRoleInherited(role: RoleKey): boolean {
  return !roleForm.value[role] && (role === "media_parse" || role === "embedding" || isPurposeRole(role));
}

function modelRoleSource(role: RoleKey): string {
  if (isPureFollowChat(roleForm.value[role])) return FOLLOW_CHAT;
  if (roleForm.value[role]) return "independent";
  if (role === "media_parse") return FOLLOW_VISION;
  if (role === "embedding") return AUTO_EMBEDDING;
  return isPurposeRole(role) ? UNSPECIFIED : "independent";
}

// 没单独配置时表里那一行写什么。
function modelInheritedText(role: RoleKey): string {
  const source = modelRoleSource(role);
  if (source === FOLLOW_VISION) return "跟随视觉理解";
  if (source === UNSPECIFIED) return `跟随${purposeRoleFallbackLabel(role)}`;
  if (source === AUTO_EMBEDDING) return "自动选择";
  return "跟随对话";
}

function modelInheritedHint(role: RoleKey): string {
  if (modelRoleSource(role) === AUTO_EMBEDDING) {
    const profile = llmChannels.value.find((channel) => channel.group?.trim() === "embedding" && channel.model?.trim());
    return profile ? `当前 ${profile.name || profile.id} · ${profile.model}` : builtinEmbeddingHint();
  }
  return roleDefaultsToFollowChat(role) ? `${modelRouteProviderLabel({ model: "", follow_chat: true })} · 不单独配置时默认` : "不单独配置时默认，添加模型后换成独立配置";
}

// 内置模型：没配 embedding 分组时语义检索用它，第一次用时后台下载。
const builtinEmbedding = ref<BuiltinEmbeddingStatus | null>(null);
let builtinEmbeddingTimer: ReturnType<typeof setTimeout> | undefined;

function builtinEmbeddingHint(): string {
  const status = builtinEmbedding.value;
  const name = "内置 bge-small-zh 本地模型";
  switch (status?.state) {
    case "downloading":
      return status.total > 0 ? `${name} · 下载中 ${Math.floor((status.downloaded / status.total) * 100)}%` : `${name} · 下载中`;
    case "loading":
      return `${name} · 加载中`;
    case "ready":
      return `${name} · 已就绪`;
    case "failed":
      return `${name} · 下载失败，10 分钟后自动重试${status.error ? `（${status.error}）` : ""}`;
    default:
      return `${name} · 开启语义检索后自动下载（约 95 MB），不花钱`;
  }
}

async function refreshBuiltinEmbedding() {
  clearTimeout(builtinEmbeddingTimer);
  if (selectedModelRole.value !== "embedding" || modelRoleSource("embedding") !== AUTO_EMBEDDING) return;
  try {
    builtinEmbedding.value = await getBuiltinEmbeddingStatus();
  } catch {
    return;
  }
  const state = builtinEmbedding.value?.state;
  if (state === "downloading" || state === "loading") builtinEmbeddingTimer = setTimeout(() => void refreshBuiltinEmbedding(), 2000);
}

function modelRoleRoutes(role: RoleKey): { route: RoleRoute; index: number }[] {
  const assignment = roleForm.value[role];
  if (!assignment) return [];
  return [assignment, ...(assignment.fallbacks ?? [])].map((route, index) => ({ route, index }));
}

function modelRouteIsStandby(role: RoleKey, index: number): boolean {
  const assignment = roleForm.value[role];
  return index > 0 && (effectiveModelRoutingStrategy(role) === "failover" || !!assignment?.fallbacks?.[index - 1]?.standby);
}

function modelRoleRouteSummary(role: RoleKey): string {
  if (isPureFollowChat(roleForm.value[role])) return "跟随对话";
  if (modelRoleInherited(role)) return modelRoleSource(role) === FOLLOW_VISION ? "跟随视觉理解" : modelRoleSource(role) === UNSPECIFIED ? `跟随${purposeRoleFallbackLabel(role)}` : modelRoleSource(role) === AUTO_EMBEDDING ? "自动" : "跟随对话";
  const routes = modelRoleRoutes(role);
  return `${routes.length} 个模型 · ${routes.filter(({ route }) => !route.disabled).length} 已启用`;
}

function modelRoutingDescription(role: RoleKey): string {
  const strategy = effectiveModelRoutingStrategy(role);
  return strategy === "smart" ? "按配置顺序使用，出错冷却的渠道暂时让后，冷却结束即回切" : strategy === "weighted" ? "权重越大，分配请求越多" : strategy === "round_robin" ? "在参与渠道间均匀分配请求" : "主模型失败后，按顺序尝试后备";
}

function modelRouteProviderLabel(route: RoleRoute): string {
  if (route.follow_chat) {
    const chat = roleForm.value.chat;
    return chat?.model ? `当前 ${chat.model}` : "对话还没配模型";
  }
  if (route.group) return route.group === "default" ? "默认分组" : route.group;
  const provider = [...llmChannels.value, ...builtinSpeechChannels.tts, ...builtinSpeechChannels.stt].find((channel) => channel.id === route.profile_id);
  if (provider) return provider.name || llmProviderLabel(provider.provider);
  const rawID = (route.profile_id ?? "").trim();
  if (!rawID) return "尚未选择提供商";
  return rawID.length > 16 ? `已删除提供商（${rawID.slice(0, 8)}）` : rawID;
}

type ModelRouteHealth = { label: string; className: "ok" | "warn" | "err" | ""; title: string; cooling: boolean; degraded: boolean };
const modelHealth = ref<ModelHealthSnapshot>({ checked_at: "", candidates: [] });
const modelHealthReceivedAt = ref(0);
const modelHealthLoading = ref(false);
let modelHealthTimer: number | undefined;

function modelHealthNow(): number {
  const checkedAt = Date.parse(modelHealth.value.checked_at);
  return Number.isFinite(checkedAt) && modelHealthReceivedAt.value ? checkedAt + Math.max(0, Date.now() - modelHealthReceivedAt.value) : Date.now();
}

function modelRouteCandidateHealth(role: RoleKey, route: RoleRoute): ModelCandidateHealth[] {
  const profileIDs = new Set(selectedRoleProfiles(role, route).map((profile) => profile.id).filter((id): id is string => !!id));
  return modelHealth.value.candidates.filter((candidate) => profileIDs.has(candidate.profile_id) && candidate.model === route.model);
}

function modelRouteHealth(role: RoleKey, route: RoleRoute): ModelRouteHealth {
  if (route.disabled) return { label: "已停用", className: "", title: "这条路由已停用，不参与调度。", cooling: false, degraded: false };
  // 跟随对话的健康状况看对话那一档，这里不重复标。
  if (route.follow_chat) return { label: "跟随对话", className: "", title: "使用对话那一档的模型和后备。", cooling: false, degraded: false };
  const profiles = selectedRoleProfiles(role, route);
  if (!profiles.length || !route.model) return { label: "未就绪", className: "warn", title: "没有找到可用于这条路由的提供商或模型。", cooling: false, degraded: false };
  const health = modelRouteCandidateHealth(role, route);
  const now = modelHealthNow();
  const cooling = health.filter((candidate) => candidate.cooldown_until && Date.parse(candidate.cooldown_until) > now);
  const coolingIDs = new Set(cooling.map((candidate) => candidate.profile_id));
  const allCooling = profiles.every((profile) => !!profile.id && coolingIDs.has(profile.id));
  const failures = health.reduce((total, candidate) => total + candidate.failure_count, 0);
  const details = health.map((candidate) => {
    const provider = llmChannels.value.find((channel) => channel.id === candidate.profile_id);
    const name = provider?.name || candidate.profile_id;
    const until = candidate.cooldown_until && Date.parse(candidate.cooldown_until) > now ? `，冷却至 ${new Date(candidate.cooldown_until).toLocaleTimeString()}` : "";
    return `${name}：近期失败 ${candidate.failure_count} 次${until}`;
  });
  if (cooling.length) {
    // 预计恢复时间直接写在徽标上：只放在悬停提示里的话，手机上看不到。
    const earliest = Math.min(...cooling.map((candidate) => Date.parse(candidate.cooldown_until as string)));
    const recoverAt = new Date(earliest).toLocaleTimeString([], { hour: "2-digit", minute: "2-digit", second: "2-digit" });
    const label = allCooling ? `冷却中 · ${recoverAt} 恢复` : `${cooling.length} 个冷却 · ${recoverAt} 恢复`;
    const summary = allCooling ? "存在其他可用候选时，这条路由当前不会参与调度。" : "组内冷却候选会被跳过，其余候选仍可参与调度。";
    return { label, className: allCooling ? "err" : "warn", title: [summary, ...details].join("\n"), cooling: true, degraded: false };
  }
  if (failures > 0) {
    const smart = effectiveModelRoutingStrategy(role) === "smart";
    // 冷却结束就按配置顺序回到原位，不会因为残留的失败次数排到后面（见 model_routing.go）。
    return { label: "近期失败", className: "warn", title: ["冷却已结束，已按配置顺序重新参与调度；10 分钟内没有新失败，计数会清零。", ...details].join("\n"), cooling: false, degraded: true };
  }
  return { label: "正常", className: "ok", title: "当前进程内没有保留这条路由的近期健康故障。", cooling: false, degraded: false };
}

// 上次调用取这条路由下所有候选里最近的一次；分组路由的每个渠道都算。记录只在
// 服务端进程内保留，重启后从「未调用」重新开始。
function modelRouteLastCall(role: RoleKey, route: RoleRoute): { label: string; title: string; className: string } {
  const profileIDs = new Set(selectedRoleProfiles(role, route).map((profile) => profile.id).filter((id): id is string => !!id));
  let latest: ModelCandidateCall | undefined;
  for (const call of modelHealth.value.calls ?? []) {
    if (!profileIDs.has(call.profile_id) || call.model !== route.model) continue;
    if (!latest || Date.parse(call.at) > Date.parse(latest.at)) latest = call;
  }
  if (!latest) return { label: "本次启动后未调用", title: "服务启动以来这条路由还没有被调用过。", className: "" };
  const at = Date.parse(latest.at);
  const seconds = Math.max(0, Math.floor((modelHealthNow() - at) / 1000));
  const ago = seconds < 60 ? "刚刚" : seconds < 3600 ? `${Math.floor(seconds / 60)} 分钟前` : seconds < 86_400 ? `${Math.floor(seconds / 3600)} 小时前` : `${Math.floor(seconds / 86_400)} 天前`;
  const provider = llmChannels.value.find((channel) => channel.id === latest?.profile_id)?.name || latest.profile_id;
  return {
    label: `上次调用 ${ago}${latest.ok ? "" : " · 失败"}`,
    title: `${new Date(at).toLocaleString()} · ${provider} · ${latest.ok ? "成功" : "失败"}`,
    className: latest.ok ? "" : "warn"
  };
}

function modelRouteCanRecover(role: RoleKey, route: RoleRoute): boolean {
  return !route.disabled && modelRouteCandidateHealth(role, route).length > 0;
}

interface ModelRouteTestResult {
  running: boolean;
  label: string;
  className: string;
  detail: string;
}

// 测试结果只留在当前页面：它回答的是「刚才这一下能不能调通」，不是健康状态。
const modelRouteTests = ref<Record<string, ModelRouteTestResult>>({});
const modelRouteTestMessage = "hi";
interface ModelRouteTestOutput {
  provider: string;
  seconds: number;
  text: string;
  images: string[];
  error?: string;
  usage?: string;
}
const modelRouteTestTarget = ref<{
  key: string;
  role: RoleKey;
  model: string;
  profiles: LLMConfig[];
  message: string;
  running: boolean;
  results: ModelRouteTestOutput[];
  kind: LLMTestKind;
} | null>(null);
const modelRouteTestKindOptions: { id: LLMTestKind; label: string }[] = [
  { id: "text", label: "文字" },
  { id: "vision", label: "看图" },
  { id: "image", label: "生图" }
];

function modelRouteTestDefaultMessage(kind: LLMTestKind): string {
  return kind === "image" ? "画一只坐在窗边晒太阳的橘猫，简洁插画风格。" : kind === "vision" ? visionTestMessage : modelRouteTestMessage;
}

// 消息还是上一种方式的默认值就跟着换；用户改过的不动。
function setModelRouteTestKind(kind: LLMTestKind): void {
  const target = modelRouteTestTarget.value;
  if (!target || target.running || target.kind === kind) return;
  if (target.message.trim() === modelRouteTestDefaultMessage(target.kind)) target.message = modelRouteTestDefaultMessage(kind);
  target.kind = kind;
}

function modelRouteTestKey(role: RoleKey, route: RoleRoute): string {
  return [role, route.group || route.profile_id || "", route.model || ""].join("\u0000");
}

function modelRouteTestable(role: RoleKey, route: RoleRoute): boolean {
  return !isMediaRole(role) && role !== "embedding" && !!route.model?.trim() && selectedRoleProfiles(role, route).length > 0;
}

function modelRouteTestResult(role: RoleKey, route: RoleRoute): ModelRouteTestResult | undefined {
  return modelRouteTests.value[modelRouteTestKey(role, route)];
}

// 只测路由里的第一个提供商：分组路由逐个测太费钱也太慢，看一眼能不能调通就够了。
// 直接测这一档，不走降级链，所以测出来的就是它自己的情况。
function testModelRoute(role: RoleKey, route: RoleRoute): void {
  const key = modelRouteTestKey(role, route);
  const model = route.model?.trim() || "";
  const profiles = selectedRoleProfiles(role, route);
  if (!model || !profiles.length || modelRouteTests.value[key]?.running) return;
  const kind: LLMTestKind = role === "image" ? "image" : role === "vision" ? "vision" : "text";
  modelRouteTestTarget.value = {
    key, role, model, profiles: [{ ...profiles[0], model }],
    kind, message: modelRouteTestDefaultMessage(kind),
    running: false, results: []
  };
}

async function runModelRouteTest(): Promise<void> {
  const target = modelRouteTestTarget.value;
  if (!target || target.running || !target.message.trim()) return;
  const { key, model, profiles } = target;
  const message = target.message.trim();
  target.running = true;
  target.results = [];
  modelRouteTests.value = { ...modelRouteTests.value, [key]: { running: true, label: "测试中…", className: "", detail: "" } };
  const lines: string[] = [];
  let failed = 0;
  let slowest = 0;
  for (const profile of profiles) {
    if (modelRouteTestTarget.value !== target) break;
    const name = profile.name || llmProviderLabel(profile.provider);
    const started = performance.now();
    const output: ModelRouteTestOutput = { provider: name, seconds: 0, text: "", images: [] };
    try {
      if (target.kind === "image") {
        const result = await testLLMImage(message, { ...profile, model });
        if (!result.images?.length) throw new Error("上游未返回图片");
        output.images = result.images;
        output.usage = `${result.model || model} · 已生成 ${result.images.length} 张`;
      } else {
        // 看图要真带图测：只发文字的话，不认图的通道也会照样回话。
        const result = await testLLM(message, { ...profile, model }, target.kind === "vision" ? "vision" : "text");
        output.text = result.text;
        if (result.usage) output.usage = `输入 ${result.usage.input_tokens ?? 0} / 输出 ${result.usage.output_tokens ?? 0} tokens`;
      }
      const seconds = (performance.now() - started) / 1000;
      slowest = Math.max(slowest, seconds);
      lines.push(`${name}：调用成功，用时 ${seconds.toFixed(1)} 秒`);
    } catch (error) {
      failed++;
      output.error = describeLLMTestError(error, llmProviderLabel(profile.provider), model);
      lines.push(`${name}：${output.error}`);
    } finally {
      output.seconds = (performance.now() - started) / 1000;
      target.results.push(output);
    }
  }
  target.running = false;
  const stopped = target.results.length < profiles.length;
  if (stopped) lines.push(`已停止，完成 ${target.results.length}/${profiles.length} 个提供商`);
  const detail = lines.join("\n");
  const result: ModelRouteTestResult = stopped
    ? { running: false, label: "测试已停止", className: "warn", detail }
    : failed === 0
    ? { running: false, label: `测试通过 · ${slowest.toFixed(1)}s`, className: "ok", detail }
    : { running: false, label: failed === profiles.length ? "测试失败" : `${failed}/${profiles.length} 失败`, className: failed === profiles.length ? "err" : "warn", detail };
  modelRouteTests.value = { ...modelRouteTests.value, [key]: result };
  if (modelRouteTestTarget.value !== target) return;
  if (failed) toastError(`${model} 测试失败：${lines.find((line) => !line.includes("调用成功")) || detail}`);
  else toastSuccess(`${model} 调用正常，用时 ${slowest.toFixed(1)} 秒`);
}

async function recoverModelRoute(role: RoleKey, route: RoleRoute): Promise<void> {
  const profileIDs = selectedRoleProfiles(role, route).map((profile) => profile.id).filter((id): id is string => !!id);
  if (!profileIDs.length || !route.model || modelHealthLoading.value) return;
  modelHealthLoading.value = true;
  try {
    const result = await resetModelHealth(profileIDs, route.model);
    modelHealth.value = result.health;
    modelHealthReceivedAt.value = Date.now();
    toastSuccess(result.cleared > 0 ? "已清除故障记录，模型会在下次请求重新参与调度" : "当前没有需要清除的故障记录");
  } catch (error) {
    toastError(error instanceof Error ? error.message : "恢复模型失败");
  } finally {
    modelHealthLoading.value = false;
  }
}

async function loadModelHealth(): Promise<void> {
  if (modelHealthLoading.value) return;
  modelHealthLoading.value = true;
  try {
    const [health, switches] = await Promise.all([
      getModelHealth(),
      listAppLogs("error", 30, { actions: ["llm_failover"] }).catch(() => null)
    ]);
    modelHealth.value = health;
    modelHealthReceivedAt.value = Date.now();
    if (switches) modelSwitchLogs.value = switches.logs;
  } catch {
    // 运行状态是辅助信息，暂时读不到时保留上一次结果，不打断配置编辑。
  } finally {
    modelHealthLoading.value = false;
  }
}

const modelSwitchLogs = ref<AppLogEntry[]>([]);

// 这一用途下所有候选的「配置档 ID + 模型」，用来认出哪些切换记录属于它。
function modelRoleCandidateKeys(role: RoleKey): Set<string> {
  const keys = new Set<string>();
  for (const { route } of modelRoleRoutes(role)) {
    for (const profile of selectedRoleProfiles(role, route)) {
      if (profile.id && route.model) keys.add(`${profile.id}\u0000${route.model}`);
    }
  }
  return keys;
}

// 最近三次切换：切走的那一档属于这个用途才算。切换记录同一种一分钟最多一条。
function modelRoleSwitches(role: RoleKey): AppLogEntry[] {
  const keys = modelRoleCandidateKeys(role);
  return modelSwitchLogs.value
    .filter((entry) => {
      const from = typeof entry.metadata?.from === "string" ? entry.metadata.from : entry.target ?? "";
      const model = typeof entry.metadata?.model === "string" ? entry.metadata.model : "";
      return keys.has(`${from}\u0000${model}`);
    })
    .slice(0, 3);
}

// 现在实际先用哪一档。智能调度和主备切换都是「按顺序，跳过冷却中的」，后备排在
// 参与调度的后面；轮询和权重没有固定的一档，只说明怎么分。
function modelRoleCurrent(role: RoleKey): { title: string; detail: string; className: string } {
  const strategy = effectiveModelRoutingStrategy(role);
  const all = modelRoleRoutes(role);
  const ordered = [...all.filter(({ index }) => !modelRouteIsStandby(role, index)), ...all.filter(({ index }) => modelRouteIsStandby(role, index))]
    .filter(({ route }) => !route.disabled && (!!route.model || !!route.follow_chat));
  if (!ordered.length) return { title: "没有可用的模型", detail: "全部停用或未选择模型。", className: "err" };
  if (strategy === "round_robin" || strategy === "weighted") {
    const cooling = ordered.filter(({ route }) => modelRouteHealth(role, route).cooling).length;
    const label = strategy === "round_robin" ? "轮询" : "按权重";
    return { title: `${label}分配给 ${ordered.length - cooling} 个模型`, detail: cooling ? `，${cooling} 个冷却中暂时跳过` : "", className: cooling ? "warn" : "" };
  }
  const primary = ordered[0];
  const current = ordered.find(({ route }) => modelRouteHealth(role, route).className !== "err") ?? primary;
  const provider = modelRouteProviderLabel(current.route);
  const name = `${current.route.follow_chat ? "跟随对话" : current.route.model}${provider ? `（${provider}）` : ""}`;
  if (current.index === primary.index) {
    return { title: `当前先用主模型：${name}`, detail: "，失败后按顺序换下一个，冷却结束自动回切。", className: "" };
  }
  const primaryHealth = modelRouteHealth(role, primary.route);
  const recover = primaryHealth.label.includes("恢复") ? `，${primaryHealth.label.replace(/^.*·\s*/, "")}后自动回切` : "";
  return { title: `已切到后备：${name}`, detail: `主模型 ${primary.route.follow_chat ? "跟随对话" : primary.route.model} 冷却中${recover}。`, className: "warn" };
}

function filteredModelRoutes(role: RoleKey): { route: RoleRoute; index: number }[] {
  const term = modelRouteSearch.value.trim().toLowerCase();
  return modelRoleRoutes(role).filter(({ route, index }) => {
    if (term && !`${route.follow_chat ? "跟随对话" : route.model} ${modelRouteProviderLabel(route)}`.toLowerCase().includes(term)) return false;
    const status = modelRouteStatusFilter.value;
    if (status === "disabled") return !!route.disabled;
    if (status === "enabled") return !route.disabled;
    if (status === "standby") return modelRouteIsStandby(role, index);
    if (status !== "cooling" && status !== "degraded") return true;
    const health = modelRouteHealth(role, route);
    return status === "cooling" ? health.cooling : status === "degraded" ? health.degraded : true;
  });
}

function openModelRouteEditor(role: RoleKey, index?: number): void {
  const routes = modelRoleRoutes(role);
  const target = index ?? routes.length;
  const adding = target >= routes.length;
  const selected = routes[target]?.route;
  // 编辑器只操作副本，取消不会改变模型列表或解除跟随。
  const draft: RoleRoute = selected ? { ...selected } : { profile_id: routes[0]?.route.profile_id, group: routes[0]?.route.group, model: "", weight: 1 };
  delete (draft as RoleAssignment).fallbacks;
  delete (draft as RoleAssignment).routing_strategy;
  delete draft.follow_chat;
  draft.weight ??= 1;
  // 向量嵌入只有一个模型：弹窗里还能选「自动」和「不启用」，打开时停在当前状态上。
  const source = role !== "embedding" ? undefined : embeddingOff(role) ? DISABLED : !roleForm.value[role] ? AUTO_EMBEDDING : undefined;
  modelRouteEditor.value = { role, index: target, adding, draft, baseline: roleSnapshot({ [role]: roleForm.value[role] }), source };
  modelRouteEditorError.value = "";
}

function setModelRouteEditorChannel(value: string): void {
  const editor = modelRouteEditor.value;
  if (!editor || !value || value === FOLLOW_VISION) return;
  if (editor.role === "embedding" && (value === DISABLED || value === AUTO_EMBEDDING)) {
    editor.source = value;
    modelRouteEditorError.value = "";
    return;
  }
  editor.source = undefined;
  // 从「不启用」改选具体提供商就是要用它，模型这一条不能还带着停用标记。
  if (editor.role === "embedding") delete editor.draft.disabled;
  if (value === FOLLOW_CHAT) {
    // 跟随对话这一行不带提供商、模型和思考强度，只留顺序、启停、权重和后备标记。
    const { weight, disabled, standby } = editor.draft;
    editor.draft = { model: "", follow_chat: true, weight, disabled, standby };
    modelRouteEditorError.value = "";
    return;
  }
  const draft = editor.draft;
  delete draft.follow_chat;
  delete draft.profile_id;
  delete draft.group;
  delete draft.provider_id;
  delete draft.model_id;
  if (value.startsWith(GROUP_PREFIX)) draft.group = value.slice(GROUP_PREFIX.length);
  else draft.profile_id = value;
  const options = modelOptionsFor(editor.role, draft);
  if (!options.some((option) => option.value === draft.model)) draft.model = options[0]?.value ?? "";
  modelRouteEditorError.value = "";
}

function setModelRouteEditorModel(value: string): void {
  const editor = modelRouteEditor.value;
  if (!editor || !value) return;
  const draft = editor.draft;
  delete draft.provider_id;
  delete draft.model_id;
  const separator = value.indexOf(MODEL_PAIR_SEP);
  if (separator >= 0) {
    draft.profile_id = value.slice(0, separator);
    delete draft.group;
    draft.model = value.slice(separator + MODEL_PAIR_SEP.length);
  } else draft.model = value;
  modelRouteEditorError.value = "";
}

function applyModelRouteEditor(): void {
  const editor = modelRouteEditor.value;
  if (!editor) return;
  if (editor.baseline !== roleSnapshot({ [editor.role]: roleForm.value[editor.role] })) {
    modelRouteEditorError.value = "模型配置已在别处更新，请关闭后重新打开编辑。";
    return;
  }
  if (editor.source === DISABLED) {
    setEmbeddingOff(true);
    modelRouteEditor.value = null;
    return;
  }
  if (editor.source === AUTO_EMBEDDING) {
    delete roleForm.value.embedding;
    setEmbeddingOff(false);
    modelRouteEditor.value = null;
    return;
  }
  const draft = editor.draft;
  if (!draft.follow_chat && (!draft.model || !selectedRoleProfiles(editor.role, draft).some((profile) => profileCanRouteRoleModel(profile, editor.role, draft.model)))) {
    modelRouteEditorError.value = "请选择提供商和该用途可用的模型。";
    return;
  }
  const weight = Math.max(1, Math.min(1000, Math.round(Number(draft.weight)) || 1));
  const route: RoleRoute = draft.follow_chat ? { model: "", follow_chat: true, weight, disabled: draft.disabled, standby: draft.standby } : { ...draft, weight };
  const current = roleForm.value[editor.role];
  const onlyFollowChat = current ? isPureFollowChat(current) : roleDefaultsToFollowChat(editor.role);
  if (editor.adding && onlyFollowChat && !route.follow_chat) {
    // 表里只有「跟随对话」一行时，新加的模型排到它前面，跟随留作下一条；不想要再删掉那一行。
    route.standby = undefined;
    roleForm.value[editor.role] = { ...route, params: current?.params, routing_strategy: current?.routing_strategy, fallbacks: [{ model: "", follow_chat: true, weight: current?.weight, disabled: current?.disabled }] };
  } else if (editor.index === 0) {
    route.standby = undefined;
    roleForm.value[editor.role] = { ...route, params: current?.params, routing_strategy: current?.routing_strategy, fallbacks: current?.fallbacks };
  } else if (current) {
    current.fallbacks ??= [];
    if (editor.adding) current.fallbacks.push(route);
    else current.fallbacks[editor.index - 1] = route;
  }
  // 向量嵌入选了具体模型就是要用它：顺手打开，免得加完模型还关着。
  if (editor.role === "embedding" && !route.disabled) setEmbeddingOff(false);
  clearModelRouteFilters();
  modelRouteEditor.value = null;
}

function modelPurposeLabel(role: RoleKey): string {
  return role === "media_parse" ? "媒体解析" : role === "background" ? "后台生成" : visibleModelRoleRows.find((row) => row.key === role)?.label || role;
}

function modelPurposeIcon(role: RoleKey) {
  return { chat: MessageSquare, vision: Eye, media_parse: ScanLine, intent: Waypoints, image: Image, embedding: Search, background: Layers, reply_tone: MessageSquare, reply_assist: MessageSquare, tts: MessageSquare, stt: MessageSquare, video: Image }[role];
}

function modelPurposeSummary(role: RoleKey): string {
  const assignment = roleForm.value[role];
  if (isPureFollowChat(assignment)) return "跟随对话";
  if (assignment?.follow_chat) return `跟随对话等 ${modelRoleRoutes(role).length} 个`;
  if (embeddingOff(role)) return "未启用";
  if (!assignment) return role === "media_parse" ? "跟随视觉理解" : role === "embedding" ? "自动" : isPurposeRole(role) ? `跟随${purposeRoleFallbackLabel(role)}` : isMediaRole(role) ? "未启用" : "尚未配置";
  return assignment.model || "请选择模型";
}

// 左栏每个用途前的健康点：取这个用途所有路由里最差的状态，冷却或近期失败不用点进去就能看到。
// 跟随别的用途、未启用的不画点。
function modelPurposeHealth(role: RoleKey): "" | "ok" | "warn" | "err" {
  if (embeddingOff(role) || modelRoleInherited(role) || !roleForm.value[role] || isPureFollowChat(roleForm.value[role])) return "";
  const classes = modelRoleRoutes(role).filter(({ route }) => !route.follow_chat).map(({ route }) => modelRouteHealth(role, route).className);
  return classes.includes("err") ? "err" : classes.includes("warn") ? "warn" : "ok";
}

function modelPurposeHealthTitle(role: RoleKey): string {
  return modelRoleRoutes(role).map(({ route, index }) => `${index + 1}. ${route.model || "未选模型"}：${modelRouteHealth(role, route).label}`).join("\n");
}

// —— 左栏：常用六档在前，细分用途另起一组；每档一行，健康点加一句状态，正常时不写「正常」。
const primaryModelRoleKeys: RoleKey[] = ["chat", "vision", "image", "tts", "stt", "video"];
type ModelNavItem = { kind: "row"; role: ModelRoleRow } | { kind: "group" };
const modelNavItems = computed<ModelNavItem[]>(() => {
  const primary = primaryModelRoleKeys.map((key) => visibleModelRoleRows.find((row) => row.key === key)).filter((row): row is ModelRoleRow => !!row);
  const secondary = visibleModelRoleRows.filter((row) => !primaryModelRoleKeys.includes(row.key));
  return [...primary.map((role) => ({ kind: "row" as const, role })), { kind: "group" }, ...secondary.map((role) => ({ kind: "row" as const, role }))];
});
// 「跟随对话」只是每档可选的一种来源，和选具体模型并列，分组标题不再按单独/跟随计数，只在有异常时提示。
const secondaryModelRoleKeys = computed(() => visibleModelRoleRows.map((row) => row.key).filter((key) => !primaryModelRoleKeys.includes(key)));
const secondaryModelRolesProblemCount = computed(() => secondaryModelRoleKeys.value.filter((key) => modelPurposeStatus(key).problem).length);

function modelPurposeStatus(role: RoleKey): { text: string; problem: boolean } {
  if (embeddingOff(role)) return { text: "未启用", problem: false };
  if (isPureFollowChat(roleForm.value[role])) return { text: "跟随对话", problem: false };
  if (modelRoleInherited(role)) return { text: modelRoleRouteSummary(role).replace("视觉理解", "视觉").replace("后台生成", "后台"), problem: false };
  if (!roleForm.value[role]) return isMediaRole(role) ? { text: "未启用", problem: false } : { text: "未配置", problem: true };
  const routes = modelRoleRoutes(role);
  const bad = routes.map(({ route }) => modelRouteHealth(role, route)).filter((health) => health.className === "warn" || health.className === "err");
  if (!bad.length) return { text: `${routes.length} 个`, problem: false };
  if (routes.length === 1) return { text: bad[0].cooling ? "冷却中" : "异常", problem: true };
  return { text: `${routes.length} 个 · ${bad.length} 异常`, problem: true };
}

// 右侧列表按「参与调度」「后备」分组：组名说清怎么用，行里就不用再挂徽标。只有一个模型时不分组。
type GroupedModelRoute = { route: RoleRoute; index: number; groupLabel: string; groupHint: string };
function groupedModelRoutes(role: RoleKey): GroupedModelRoute[] {
  const rows = filteredModelRoutes(role);
  if (modelRoleRoutes(role).length < 2) return rows.map((row) => ({ ...row, groupLabel: "", groupHint: "" }));
  const failover = effectiveModelRoutingStrategy(role) === "failover";
  const active = rows.filter(({ index }) => !modelRouteIsStandby(role, index));
  const standby = rows.filter(({ index }) => modelRouteIsStandby(role, index));
  return [
    ...active.map((row, position) => ({ ...row, groupLabel: position === 0 ? (failover ? "主模型" : "参与调度") : "", groupHint: position === 0 ? (failover ? "先用它" : modelRoutingShortHints[effectiveModelRoutingStrategy(role)] ?? "") : "" })),
    ...standby.map((row, position) => ({ ...row, groupLabel: position === 0 ? "后备" : "", groupHint: position === 0 ? (failover ? "上面失败后按顺序用" : "上面都失败才用") : "" }))
  ];
}

const modelRoutingShortHints: Record<string, string> = { smart: "按顺序，出错的先让后", round_robin: "轮流用", weighted: "按权重分" };

// 徽标上的「冷却中 · 12:03:45 恢复」在行里太长，收成「冷却至 12:03」。
function shortHealthLabel(label: string): string {
  return label.replace("冷却中", "冷却").replace(/ · (\d{2}:\d{2}):\d{2} 恢复/, "至 $1");
}

const chatExtrasOpen = ref(false);
const modelRequestTimeoutInvalid = computed(() => {
  try {
    modelRequestTimeoutMilliseconds(modelRequestTimeoutDraft.value);
    return false;
  } catch {
    return true;
  }
});
const modelRequestTimeoutSummary = computed(() => {
  const value = Number(modelRequestTimeoutDraft.value);
  return modelRequestTimeoutInvalid.value ? "无效" : !value ? "不限" : `${value} 秒`;
});
const imageInputModeLabel = computed(() => String(imageInputModeOptions.find((option) => option.value === (form.value?.image_input_mode ?? "auto"))?.label ?? "自动").replace(/（.*）$/, ""));

async function onModelPurposeKeydown(role: RoleKey, event: KeyboardEvent): Promise<void> {
  const rows = modelNavItems.value.flatMap((item) => (item.kind === "row" ? [item.role.key] : []));
  const index = rows.indexOf(role);
  const delta = event.key === "ArrowDown" || event.key === "ArrowRight" ? 1 : event.key === "ArrowUp" || event.key === "ArrowLeft" ? -1 : 0;
  const target = event.key === "Home" ? 0 : event.key === "End" ? rows.length - 1 : delta ? (index + delta + rows.length) % rows.length : -1;
  if (target < 0) return;
  event.preventDefault();
  selectedModelRole.value = rows[target];
  await nextTick();
  document.getElementById(`model-purpose-${selectedModelRole.value}`)?.focus();
}

function setRoleRoutingStrategy(role: RoleKey, value: string): void {
  const assignment = roleForm.value[role];
  if (!assignment || isPureFollowChat(assignment)) return;
  if (!modelRoutingStrategiesFor(role).some(option => option.value === value)) return;
  assignment.routing_strategy = value === "smart" || value === "failover" || value === "round_robin" || value === "weighted" ? value : undefined;
}

function setRoleRouteWeight(role: RoleKey, index: number, value: number): void {
  const assignment = roleForm.value[role];
  const route = index === 0 ? assignment : assignment?.fallbacks?.[index - 1];
  if (route) route.weight = Math.max(1, Math.min(1000, Math.round(Number(value)) || 1));
}

function setRoleRouteDisabled(role: RoleKey, index: number, disabled: boolean): void {
  const assignment = roleForm.value[role];
  const route = index === 0 ? assignment : assignment?.fallbacks?.[index - 1];
  if (route) route.disabled = disabled || undefined;
}

const llmChannels = ref<LLMConfig[]>([]);
const roleForm = ref<Partial<Record<RoleKey, RoleAssignment>>>({});

// 模型分配不止这一页能改：主人在聊天里让机器人换模型，写的是同一份机器人配置。
// savedRoleSnapshot 记着草稿出发时服务端那一版，用来分辨「这一档没动过」和
// 「两边同时在改」——前者直接跟上新值，后者只提示，不替主人决定保留哪一份。
const savedRoleSnapshot = ref("");
const modelRolesChangedElsewhere = ref(false);
const incomingModelRoles = ref<BotProfileConfig["model_roles"]>();

// roleSnapshot 按固定字段顺序拍平，保证服务端回来的那份和页面草稿能直接比。
function roleSnapshot(roles: Record<string, RoleAssignment | undefined> | undefined): string {
  const implicit = (key: string, role?: RoleAssignment): boolean => role?.follow_chat === true && defaultFollowChatRoles.includes(key as RoleKey);
  const route = (item: RoleRoute & { follow_chat_route?: boolean }): unknown[] => [item.profile_id ?? "", item.group ?? "", item.model ?? "", item.provider_id ?? "", item.model_id ?? "", item.follow_chat === true || item.follow_chat_route === true, item.weight || 1, item.disabled === true, item.standby === true, item.reasoning_effort ?? ""];
  const params = (item: RoleAssignment): unknown[] => Object.entries(item.params ?? {}).sort(([a], [b]) => a.localeCompare(b));
  return JSON.stringify(
    Object.keys(roles ?? {})
      .filter((key) => !implicit(key, roles?.[key]))
      .sort()
      .map((key) => {
        const role = roles?.[key];
        // 整档跟随带着的后备是旧配置的残留，后端也不认，比较时一并忽略。
        return role ? [key, role.routing_strategy ?? "", route(role), role.follow_chat ? [] : (role.fallbacks ?? []).map(route), params(role)] : [key];
      })
  );
}

// orderedRoleKeys 按「模型分配」那几行的排法给用途排序，不跟数据来源走。
// 服务端的 model_roles 是个 map，序列化出来按字母排；草稿又可能在编辑途中被
// 别处的改动整份换掉，或者因为后加了一档而把新键追加在末尾。键序跟着这些走，
// 保存出去的配置就会莫名其妙换个样子，配置对比和导出全是噪音。认不出的键按
// 原样排在后面，别把以后新增的用途悄悄丢掉。
function orderedRoleKeys(roles: Partial<Record<string, unknown>>): string[] {
  const known = visibleModelRoleRows.map((row) => row.key).filter((key) => key in roles);
  return [...known, ...Object.keys(roles).filter((key) => !known.includes(key as RoleKey))];
}

function setRoleForm(source: BotProfileConfig["model_roles"]): void {
  const incoming: NonNullable<BotProfileConfig["model_roles"]> = { ...(source ?? {}) };
  for (const key of defaultFollowChatRoles) {
    incoming[key] ??= { model: "", follow_chat: true };
  }
  const roles: typeof roleForm.value = {};
  for (const key of orderedRoleKeys(incoming)) {
    const role = incoming[key];
    // 整档跟随（follow_chat）带的后备是残留，不读；混排里的跟随行（follow_chat_route）在页面里统一记成 follow_chat。
    if (role.follow_chat && key !== "chat") {
      roles[key as RoleKey] = { model: "", follow_chat: true };
      continue;
    }
    const followRow = (route: { follow_chat_route?: boolean; weight?: number; disabled?: boolean; standby?: boolean }): RoleRoute => ({ model: "", follow_chat: true, weight: route.weight, disabled: route.disabled, standby: route.standby });
    if (role.follow_chat_route && key !== "chat") {
      roles[key as RoleKey] = { ...followRow(role), routing_strategy: role.routing_strategy, params: role.params ? { ...role.params } : undefined, fallbacks: role.fallbacks?.map((fallback) => (fallback.follow_chat_route ? followRow(fallback) : { ...fallback })) };
      continue;
    }
    roles[key as RoleKey] = {
      profile_id: role.profile_id,
      group: role.group,
      model: role.model,
      provider_id: role.provider_id,
      model_id: role.model_id,
      follow_chat: role.follow_chat,
      routing_strategy: role.routing_strategy,
      weight: role.weight,
      disabled: role.disabled,
      standby: role.standby,
      fallbacks: role.fallbacks?.map((fallback) => (fallback.follow_chat_route ? followRow(fallback) : { ...fallback })),
      params: role.params ? { ...role.params } : undefined,
      reasoning_effort: role.reasoning_effort || undefined
    };
  }
  roleForm.value = roles;
  savedRoleSnapshot.value = roleSnapshot(roles);
  modelRolesChangedElsewhere.value = false;
}

// 生成人设时用哪个提供商和模型。undefined 表示跟随对话那一档，和「模型分配」里的
// 「跟随对话」是同一个意思，也是原来唯一的行为——想换一个更会写文案的模型来起草人设
// 以前做不到，只能先把对话那一档改掉、生成完再改回去。
const personaRoute = ref<RoleRoute | undefined>(undefined);

const personaChannelOptions = computed<AppSelectOption[]>(() => [
  { value: FOLLOW_CHAT, label: "跟随对话", hint: "用对话那一档的提供商和模型来写" },
  ...channelOptionsFor("chat")
]);

const personaChannelValue = computed(() => (personaRoute.value ? routeSelectionValue(personaRoute.value) : FOLLOW_CHAT));

const personaModelOptions = computed<AppSelectOption[]>(() =>
  personaRoute.value ? modelOptionsFor("chat", personaRoute.value) : []
);

const personaModelValue = computed(() => personaRoute.value?.model ?? "");

function setPersonaChannel(value: string): void {
  if (!value) return;
  if (value === FOLLOW_CHAT) {
    personaRoute.value = undefined;
    return;
  }
  const model = personaRoute.value?.model ?? "";
  personaRoute.value = value.startsWith(GROUP_PREFIX)
    ? { group: value.slice(GROUP_PREFIX.length), model }
    : { profile_id: value, model };
  // 换了提供商之后原来那个模型多半不在这一家里，就近挑一个能用的，别留着一个报错的组合。
  const options = personaModelOptions.value.filter((option) => option.value);
  if (!options.some((option) => option.value === model)) {
    setPersonaModel(options[0]?.value ?? "");
  }
}

function setPersonaModel(value: string): void {
  if (!personaRoute.value) return;
  if (value.includes(MODEL_PAIR_SEP)) {
    const [profileID, model] = value.split(MODEL_PAIR_SEP);
    personaRoute.value = { profile_id: profileID, model };
    return;
  }
  personaRoute.value.model = value;
}

// 下拉里分组选项用 group: 前缀编码，与单渠道的 profile id 区分。
const GROUP_PREFIX = "group:";

// 「跟随对话」是提供商一栏的一个特殊值：选中后这一档不自己绑提供商和模型，运行时
// 直接用对话那一档的绑定（含后备路由）。它以前藏在视觉理解的模型下拉里，只有那一
// 个用途有；实际上每个用途都需要——不然「我就是要跟着对话走」这件事在界面上没法表达，
// 只能靠「什么都不填」隐式回落，改了对话之后也看不出哪些用途跟着变了。
const FOLLOW_CHAT = "__follow_chat__";
const FOLLOW_VISION = "__follow_vision__";
const DISABLED = "__disabled__";
// 细分用途的「不指定」：不存这一档，跟随它所属的那一档（见 purposeRoleFallbackLabel）。
const UNSPECIFIED = "__unspecified__";
// 向量嵌入的「自动」：不存这一档，后端取 embedding 分组的第一个配置档。
const AUTO_EMBEDDING = "__auto_embedding__";
// 放在这些常量和 roleForm 之后：watch 建立时就会求一次值。
watch(() => selectedModelRole.value === "embedding" && modelRoleSource("embedding") === AUTO_EMBEDDING, (active) => {
  if (active) void refreshBuiltinEmbedding();
  else clearTimeout(builtinEmbeddingTimer);
}, { immediate: true });
onBeforeUnmount(() => clearTimeout(builtinEmbeddingTimer));

// 没设过就跟随对话的用途：视觉理解、意图识别、图片生成。留空和显式「跟随对话」
// 是同一个意思，界面上统一显示成后者，保存时也写成后者。
const defaultFollowChatRoles: RoleKey[] = ["vision", "intent", "image"];

function llmProviderLabel(provider: LLMConfig["provider"]): string {
  const labels: Record<LLMConfig["provider"], string> = {
    openai_compatible: "OpenAI 兼容",
    gemini: "Gemini",
    anthropic: "Anthropic",
    openai_decisions: "OpenAI Decisions 判断模型",
    typesafe: "TypeSafe 判断模型"
  };
  return labels[provider];
}

type ModelCompatibility = "compatible" | "unknown" | "incompatible";

function normalizedModalities(values?: string[]): string[] {
  return [...new Set((values ?? []).map((value) => value.trim().toLowerCase()).filter(Boolean))];
}

function mergeModelInfo(preferred: LLMModelInfo, fallback?: LLMModelInfo): LLMModelInfo {
  return mergeModelMetadata(preferred, fallback);
}

function profileModels(profile: LLMConfig): LLMModelInfo[] {
  const models = new Map<string, LLMModelInfo>();
  for (const model of profile.models ?? []) {
    if (!model.id) continue;
    models.set(model.id, mergeModelInfo(models.get(model.id) ?? model, model));
  }
  if (profile.model && !models.has(profile.model)) {
    models.set(profile.model, { id: profile.model });
  }

  // image_model 是 Provider 配置明确声明的生图模型；即使 /models 没返回它，
  // 也应出现在图片生成用途里。已有明确输出能力时尊重目录结果。
  const declaredImageModels = [profile.image_model, profile.group === "image" ? profile.model : undefined];
  for (const id of declaredImageModels) {
    if (!id) continue;
    const current = models.get(id);
    if (!current) {
      models.set(id, { id, output_modalities: ["image"] });
    } else if (!current.capabilities_override && normalizedModalities(current.output_modalities).length === 0) {
      models.set(id, { ...current, output_modalities: ["image"] });
    }
  }
  return [...models.values()].filter(model => !model.disabled);
}

function modelCompatibility(model: LLMModelInfo, role: RoleKey): ModelCompatibility {
  model = effectiveModelInfo(model);
  const input = new Set(normalizedModalities(model.input_modalities));
  const output = new Set(normalizedModalities(model.output_modalities));
  const inputKnown = input.size > 0;
  const outputKnown = output.size > 0;

  if (role === "image") {
    return !outputKnown ? "unknown" : output.has("image") ? "compatible" : "incompatible";
  }
  // 模型目录很少给音视频模型标模态：标了对上就排前面，对不上也不藏，
  // 自建 TTS/STT 服务的模型名五花八门，藏了就没法选。
  if (role === "tts") return output.has("audio") ? "compatible" : "unknown";
  if (role === "stt") return input.has("audio") ? "compatible" : "unknown";
  if (role === "video") return output.has("video") ? "compatible" : "unknown";
  if (role === "embedding") return output.has("embedding") || output.has("embeddings") ? "compatible" : "unknown";
  if (role === "chat" || role === "intent" || isPurposeRole(role)) {
    return !outputKnown ? "unknown" : output.has("text") ? "compatible" : "incompatible";
  }
  if ((inputKnown && !input.has("image")) || (outputKnown && !output.has("text"))) {
    return "incompatible";
  }
  return input.has("image") && output.has("text") ? "compatible" : "unknown";
}

function compatibilityRank(value: ModelCompatibility): number {
  if (value === "compatible") return 0;
  if (value === "unknown") return 1;
  return 2;
}

function modelCapabilityLabel(model: LLMModelInfo): string {
  const input = new Set(normalizedModalities(model.input_modalities));
  const output = new Set(normalizedModalities(model.output_modalities));
  const labels: string[] = [];
  if (output.has("text")) {
    labels.push(input.has("image") ? "文字 / 视觉理解" : "文字");
  }
  if (output.has("image")) {
    labels.push(input.has("image") ? "图片生成 / 编辑" : "图片生成");
  }
  return labels.join(" · ") || "能力待验证";
}

function modelHint(model: LLMModelInfo, compatibility: ModelCompatibility, prefix?: string): string {
  const capability = [modelCapabilityLabel(model), compatibility === "incompatible" ? "能力标注与用途不匹配，仍可选择" : ""].filter(Boolean).join(" · ");
  return [prefix, capability].filter(Boolean).join(" · ");
}

function modelsForRole(profile: LLMConfig, role: RoleKey, _current?: RoleRoute): { model: LLMModelInfo; compatibility: ModelCompatibility }[] {
  return profileModels(profile)
    .map((model) => ({ model, compatibility: modelCompatibility(model, role) }))
    .sort((a, b) => compatibilityRank(a.compatibility) - compatibilityRank(b.compatibility));
}

function channelGroups(): { name: string; count: number }[] {
  const counts = new Map<string, number>();
  for (const channel of llmChannels.value) {
    const group = channel.group?.trim() || "default";
    counts.set(group, (counts.get(group) ?? 0) + 1);
  }
  return [...counts.entries()]
    .filter(([, count]) => count > 1)
    .map(([name, count]) => ({ name, count }));
}

// 内置语音服务：免费不要 Key，或者就在本机，不用先建提供商。ID 与后端
// model/assistant/media_slots.go 的 builtinSpeechProfiles 一一对应。
const builtinSpeechChannels: Record<"tts" | "stt", LLMConfig[]> = {
  tts: [
    { id: "builtin:cosyvoice", name: "本机 CosyVoice 2（零样本克隆）", group: "tts", provider: "openai_compatible", model: "cosyvoice2-0.5b", models: [{ id: "cosyvoice2-0.5b", output_modalities: ["audio"] }] },
    { id: "builtin:edge-tts", name: "Edge 朗读（免费）", group: "tts", provider: "openai_compatible", model: "edge-tts", models: [{ id: "edge-tts", output_modalities: ["audio"] }] },
    { id: "builtin:google-translate-tts", name: "谷歌翻译朗读（免费）", group: "tts", provider: "openai_compatible", model: "google-translate", base_url: "https://translate.google.com", models: [{ id: "google-translate", output_modalities: ["audio"] }] }
  ],
  stt: [{ id: "builtin:whisper-cli", name: "本机 Whisper（whisper.cpp）", group: "stt", provider: "openai_compatible", model: "whisper-cli", models: [{ id: "whisper-cli", input_modalities: ["audio"] }] }]
};

function isBuiltinSpeechChannel(id?: string): boolean {
  return !!id?.startsWith("builtin:");
}

// roleChannels 是这个用途能选的提供商：语音两档在已配置的提供商之外再加内置服务。
function roleChannels(role: RoleKey): LLMConfig[] {
  if (role === "tts" || role === "stt") return [...llmChannels.value, ...builtinSpeechChannels[role]];
  return llmChannels.value;
}

// 添加或编辑一条模型路由时只能选具体的提供商或分组：「跟随」「不指定」「不启用」
// 都是整档的来源设置，放在「模型来源」和「停用这个插槽」里，选进单条路由没有意义。
function modelRouteEditorChannelOptions(role: RoleKey): AppSelectOption[] {
  const options = channelOptionsFor(role).filter((option) => ![FOLLOW_CHAT, FOLLOW_VISION, UNSPECIFIED, DISABLED, AUTO_EMBEDDING].includes(option.value));
  // 「跟随对话」可以作为候选表里的一行，和具体模型排在一起；一张表里只放一行。
  const editing = modelRouteEditor.value;
  // 没单独配置、本来就跟着对话走的用途，表里那一行已经是跟随对话，也不再重复给。
  const listed = (!roleForm.value[role] && roleDefaultsToFollowChat(role)) || modelRoleRoutes(role).some(({ route, index }) => route.follow_chat && !(editing && !editing.adding && editing.index === index));
  if (roleCanFollowChat(role) && !listed) options.unshift({ value: FOLLOW_CHAT, label: "跟随对话", hint: "用对话那一档的模型和后备，换对话模型时跟着一起换" });
  // 向量嵌入只有一个模型，整档的「自动」「不启用」也在这里选。
  if (role === "embedding") {
    options.unshift(
      { value: AUTO_EMBEDDING, label: "自动", hint: "自动用提供商里第一个向量模型" },
      { value: DISABLED, label: "不启用", hint: "不调用向量模型，搜聊天记录只按关键词" }
    );
  }
  return options;
}

function channelOptionsFor(role: RoleKey): AppSelectOption[] {
  const base: AppSelectOption[] = [];
  if (role === "media_parse") base.push({ value: FOLLOW_VISION, label: "跟随视觉理解", hint: "不单独绑定媒体解析模型" });
  // 对话是被跟随的那一档，不能跟随自己；音视频插槽没有可跟随的对话模型。
  if (isMediaRole(role)) base.push({ value: DISABLED, label: "不启用", hint: "不配置这项能力" });
  if (role === "embedding") base.push({ value: AUTO_EMBEDDING, label: "自动", hint: "自动用提供商里第一个向量模型" });
  if (isPurposeRole(role)) {
    base.push({ value: UNSPECIFIED, label: `不指定，跟随${purposeRoleFallbackLabel(role)}`, hint: "不单独绑定，换模型时跟着一起换" });
  }
  if (role !== "chat" && role !== "reply_tone" && role !== "embedding" && !isMediaRole(role)) {
    base.push({
      value: FOLLOW_CHAT,
      label: "跟随对话",
      hint:
        role === "image"
          ? "沿用对话的提供商与模型；对话模型本身要支持出图"
          : "沿用对话选定的提供商、模型和后备路由"
    });
  }
  for (const group of channelGroups()) {
    base.push({
      value: GROUP_PREFIX + group.name,
      label: `${group.name === "default" ? "默认分组" : group.name}（提供商分组）`,
      hint: `${group.count} 个提供商按顺序降级`
    });
  }
  for (const channel of roleChannels(role)) {
    const selectableModels = modelsForRole(channel, role);
    base.push({
      value: channel.id ?? "",
      label: channel.name || llmProviderLabel(channel.provider),
      hint: isBuiltinSpeechChannel(channel.id) ? "内置，无需配置提供商" : `${llmProviderLabel(channel.provider)} · ${selectableModels.length} 个模型`
    });
  }
  return base;
}

// 动图请求只发给能出 GIF 的图片模型（见后端 animationImageConfigs），这里按同一套
// 规则给每一行标出来，一个都没有时在表格下提醒，不用等群友要了动图才发现做不了。
function imageRouteSupportsAnimation(route: RoleRoute): boolean {
  const id = route.model?.trim();
  if (!id) return false;
  const info = selectedRoleProfiles("image", route).flatMap(profile => profileModels(profile)).find(model => model.id === id);
  return imageModelSupportsAnimation(id, info);
}

function imageAnimationAvailable(): boolean {
  return modelRoleRoutes("image").some(({ route }) => !route.disabled && imageRouteSupportsAnimation(route));
}

function selectedRoleProfiles(role: RoleKey, selection: RoleRoute | undefined = roleForm.value[role]): LLMConfig[] {
  if (!selection) return [];
  if (selection.group) {
    return llmChannels.value.filter((channel) => (channel.group?.trim() || "default") === selection.group);
  }
  return roleChannels(role).filter((channel) => channel.id === selection.profile_id);
}

// 未指定 Provider 时，模型下拉直接聚合所有 Provider 的模型，选中即自动
// 带出对应 Provider——不必先在左边选一次再回来选模型。
const MODEL_PAIR_SEP = "::";

function crossProviderModelOptions(role: RoleKey): AppSelectOption[] {
  const options: AppSelectOption[] = [];
  const candidates: { option: AppSelectOption; compatibility: ModelCompatibility }[] = [];
  for (const channel of roleChannels(role)) {
    const channelName = channel.name || llmProviderLabel(channel.provider);
    for (const { model, compatibility } of modelsForRole(channel, role)) {
      candidates.push({
        compatibility,
        option: {
          value: `${channel.id ?? ""}${MODEL_PAIR_SEP}${model.id}`,
          label: model.name && model.name !== model.id ? `${model.name} (${model.id})` : model.id,
          hint: modelHint(model, compatibility, channelName)
        }
      });
    }
  }
  candidates.sort((a, b) => compatibilityRank(a.compatibility) - compatibilityRank(b.compatibility));
  options.push(...candidates.map(({ option }) => option));
  return options;
}

function modelOptionsFor(role: RoleKey, selection: RoleRoute | undefined = roleForm.value[role]): AppSelectOption[] {
  // 跟随对话时模型由对话那一档决定，这里没有可选项。
  if (selection?.follow_chat) return [];
  const profiles = selectedRoleProfiles(role, selection);
  if (profiles.length === 0) {
    return crossProviderModelOptions(role);
  }
  const models = new Map<string, { model: LLMModelInfo; compatibility: ModelCompatibility }>();
  for (const profile of profiles) {
    const seen = new Set<string>();
    for (const { model, compatibility } of modelsForRole(profile, role, selection)) {
      if (seen.has(model.id)) continue;
      seen.add(model.id);
      const current = models.get(model.id);
      models.set(model.id, {
        model: current ? mergeModelInfo(current.model, model) : model,
        compatibility:
          current && compatibilityRank(current.compatibility) < compatibilityRank(compatibility)
            ? current.compatibility
            : compatibility
      });
    }
  }
  const options: AppSelectOption[] = [];
	const candidates = [...models.values()].sort(
    (a, b) => compatibilityRank(a.compatibility) - compatibilityRank(b.compatibility)
  );
  for (const { model, compatibility } of candidates) {
    const providers = profiles
      .filter((profile) => profileCanRouteRoleModel(profile, role, model.id))
      .map((profile) => profile.name || llmProviderLabel(profile.provider));
    if (providers.length === 0) continue;
    options.push({
      value: model.id,
      label: model.name && model.name !== model.id ? `${model.name} (${model.id})` : model.id,
      hint: modelHint(
        model,
        compatibility,
        profiles.length > 1
          ? `${providers.length}/${profiles.length} 个提供商将参与路由：${providers.join("、")}`
          : (model.owned_by || undefined)
      )
    });
  }
  return options;
}

function mergeModelLists(preferred: LLMModelInfo[], fallback: LLMModelInfo[]): LLMModelInfo[] {
  const models = new Map<string, LLMModelInfo>();
  for (const model of fallback) {
    if (model.id) models.set(model.id, model);
  }
  for (const model of preferred) {
    if (model.id) models.set(model.id, mergeModelInfo(model, models.get(model.id)));
  }
  return [...models.values()];
}

async function refreshLLMChannelCapabilities(channels: LLMConfig[]): Promise<void> {
  const refreshed = await Promise.all(
    channels.map(async (channel) => {
      if (channel.provider === "openai_compatible" && !channel.api_key_configured && !channel.api_key) {
        return channel;
      }
      try {
        const result = await listLLMModels(channel);
        return { ...channel, models: mergeModelLists(result.models, channel.models ?? []) };
      } catch {
        return channel;
      }
    })
  );
  llmChannels.value = refreshed;
}

function roleModelValue(role: RoleKey): string {
  // 跟随对话时模型一栏是锁定的，留空让 placeholder 说明它跟着谁走。
  if (roleForm.value[role]?.follow_chat) return "";
  return roleForm.value[role]?.model ?? "";
}

function roleSelectionValue(role: RoleKey): string {
  if (role === "media_parse" && !roleForm.value[role]) return FOLLOW_VISION;
  if (isMediaRole(role) && !roleForm.value[role]) return DISABLED;
  if (role === "embedding" && !roleForm.value[role]) return AUTO_EMBEDDING;
  if (isPurposeRole(role) && !roleForm.value[role]) return UNSPECIFIED;
  return routeSelectionValue(roleForm.value[role]);
}

function routeSelectionValue(route?: RoleRoute): string {
  if (!route) return "";
  if (route.follow_chat) return FOLLOW_CHAT;
  return route.group ? GROUP_PREFIX + route.group : (route.profile_id ?? "");
}

function setRoleChannel(role: RoleKey, value: string): void {
  if (role === "media_parse" && value === FOLLOW_VISION) {
    delete roleForm.value[role];
    return;
  }
  if ((isMediaRole(role) && value === DISABLED) || (isPurposeRole(role) && value === UNSPECIFIED) || (role === "embedding" && value === AUTO_EMBEDDING)) {
    delete roleForm.value[role];
    return;
  }
  if (!value) {
    return;
  }
  if (value === FOLLOW_CHAT) {
    // 跟随对话不带自己的模型和后备：这两样都从对话那一档现取，留着只会在界面上
    // 显示一份早就不生效的旧绑定。
    roleForm.value[role] = { model: "", follow_chat: true };
    return;
  }
  const current = roleForm.value[role];
  const model = current?.follow_chat ? "" : (current?.model ?? "");
  const fallbacks = current?.follow_chat ? undefined : current?.fallbacks;
  const params = current?.params;
  // 更换渠道时保留当前路由的思考强度。
  const reasoning_effort = current?.reasoning_effort;
  const routing = current?.follow_chat ? {} : { routing_strategy: current?.routing_strategy, weight: current?.weight, disabled: current?.disabled };
  if (value.startsWith(GROUP_PREFIX)) {
    roleForm.value[role] = { ...routing, params, reasoning_effort, group: value.slice(GROUP_PREFIX.length), model, fallbacks };
  } else {
    roleForm.value[role] = { ...routing, params, reasoning_effort, profile_id: value, model, fallbacks };
  }
  const options = modelOptionsFor(role).filter((option) => option.value !== "");
  if (!roleModelIsSelectable(role, model)) {
    roleForm.value[role]!.model = options.find((option) => roleModelIsSelectable(role, option.value))?.value ?? "";
  }
}

function addRoleFallback(role: RoleKey): void {
  const assignment = roleForm.value[role];
  if (!assignment) return;
  assignment.fallbacks ??= [];
  assignment.fallbacks.push({ model: "" });
}

function removeRoleRoute(role: RoleKey, index: number): void {
  const assignment = roleForm.value[role];
  if (!assignment) return;
  const { fallbacks = [], params, routing_strategy, ...primary } = assignment;
  const routes: RoleRoute[] = [primary, ...fallbacks];
  if (index < 0 || index >= routes.length) return;
  routes.splice(index, 1);
  const [first, ...rest] = routes;
  if (!first) {
    delete roleForm.value[role];
    return;
  }
  roleForm.value[role] = { ...first, standby: undefined, routing_strategy, fallbacks: rest, params };
}

// 主路由和后备路由是同一张有序列表：下标 0 是主路由，i 是后备 i。
// 拖动或方向键调整顺序，排到最上面的那条成为主路由。「跟随对话」也是其中一行，照样能排。
// touch 标记这次拖动是手指发起的，由指针事件驱动，不走原生拖放。
const routeDrag = ref<{ role: RoleKey; from: number; over: number | null; touch?: boolean } | null>(null);

function routeReorderable(role: RoleKey): boolean {
  const assignment = roleForm.value[role];
  return !!assignment && (assignment.fallbacks?.length ?? 0) > 0;
}

function moveRoleRoute(role: RoleKey, from: number, to: number): void {
  const assignment = roleForm.value[role];
  if (!assignment) return;
  // params 属于这个用途而不是某一条路由，换主路由时留在原地，
  // 不能跟着原来的主路由一起挪进后备。
  const { fallbacks = [], params, routing_strategy, ...primary } = assignment;
  const routes: RoleRoute[] = [primary, ...fallbacks];
  if (from === to || from < 0 || to < 0 || from >= routes.length || to >= routes.length) return;
  const [moved] = routes.splice(from, 1);
  routes.splice(to, 0, moved);
  const [first, ...rest] = routes;
  roleForm.value[role] = { ...first, standby: undefined, routing_strategy, fallbacks: rest, params };
}

function routeDragClasses(role: RoleKey, index: number): Record<string, boolean> {
  const drag = routeDrag.value;
  const active = drag?.role === role;
  return {
    "is-dragging": active && drag.from === index,
    "is-drop-target": active && drag.over === index && drag.from !== index
  };
}

function onRouteDragStart(role: RoleKey, index: number, event: DragEvent): void {
  // 手指拖动已经在走指针事件；有的浏览器长按后还会补一个原生 dragstart，拦掉，
  // 否则两套拖动抢同一次手势。
  if (routeDrag.value?.touch) {
    event.preventDefault();
    return;
  }
  routeDrag.value = { role, from: index, over: null };
  if (event.dataTransfer) {
    event.dataTransfer.effectAllowed = "move";
    event.dataTransfer.setData("text/plain", `${role}:${index}`);
  }
}

function onRouteDragOver(role: RoleKey, index: number, event: DragEvent): void {
  const drag = routeDrag.value;
  if (!drag || drag.role !== role) return;
  event.preventDefault();
  if (event.dataTransfer) event.dataTransfer.dropEffect = "move";
  drag.over = index;
}

function onRouteDrop(role: RoleKey, index: number, event: DragEvent): void {
  const drag = routeDrag.value;
  if (!drag || drag.role !== role) return;
  event.preventDefault();
  moveRoleRoute(role, drag.from, index);
  routeDrag.value = null;
}

function onRouteDragEnd(): void {
  if (!routeDrag.value?.touch) routeDrag.value = null;
}

// 原生拖放只认鼠标：手机上按住手柄滑动，浏览器当成滚动页面，dragstart 根本不来，
// 于是排序拖不动。触摸和触控笔改走指针事件：捕获指针，每次移动看手指下面是
// 哪一行，松手时按鼠标拖放同样的规则落位。手柄上的 touch-action: none 让这次
// 滑动不被浏览器拿去滚页面。
function onRouteHandlePointerDown(role: RoleKey, index: number, event: PointerEvent): void {
  if (event.pointerType === "mouse" || !event.isPrimary) return;
  const handle = event.currentTarget as HTMLElement;
  handle.setPointerCapture(event.pointerId);
  routeDrag.value = { role, from: index, over: null, touch: true };
  const onMove = (move: PointerEvent) => {
    const drag = routeDrag.value;
    if (drag?.touch) drag.over = routeSlotAt(role, move.clientX, move.clientY);
  };
  const finish = (commit: boolean) => {
    handle.removeEventListener("pointermove", onMove);
    handle.removeEventListener("pointerup", onUp);
    handle.removeEventListener("pointercancel", onCancel);
    handle.removeEventListener("lostpointercapture", onCancel);
    const drag = routeDrag.value;
    routeDrag.value = null;
    if (commit && drag?.touch && drag.over !== null) moveRoleRoute(role, drag.from, drag.over);
  };
  const onUp = () => finish(true);
  const onCancel = () => finish(false);
  handle.addEventListener("pointermove", onMove);
  handle.addEventListener("pointerup", onUp);
  handle.addEventListener("pointercancel", onCancel);
  // 捕获被系统收走（来电、切后台）时没有 pointerup，不收尾的话拖动状态会一直挂着。
  handle.addEventListener("lostpointercapture", onCancel);
}

// routeSlotAt 返回坐标下面是这一档的第几条路由；拖到别的用途或空白处返回 null，
// 松手就不动。
function routeSlotAt(role: RoleKey, x: number, y: number): number | null {
  const slot = document.elementFromPoint(x, y)?.closest<HTMLElement>("[data-route-slot]")?.dataset.routeSlot;
  const [slotRole, slotIndex] = slot?.split(":") ?? [];
  return slotRole === role ? Number(slotIndex) : null;
}

async function onRouteHandleKeydown(role: RoleKey, index: number, event: KeyboardEvent): Promise<void> {
  const delta = event.key === "ArrowUp" ? -1 : event.key === "ArrowDown" ? 1 : 0;
  const count = 1 + (roleForm.value[role]?.fallbacks?.length ?? 0);
  if (!delta || index + delta < 0 || index + delta >= count) return;
  event.preventDefault();
  moveRoleRoute(role, index, index + delta);
  await nextTick();
  document.querySelector<HTMLElement>(`[data-route-handle="${role}-${index + delta}"]`)?.focus();
}

function setFallbackChannel(role: RoleKey, index: number, value: string): void {
  const route = roleForm.value[role]?.fallbacks?.[index];
  if (!route) return;
  delete route.profile_id;
  delete route.group;
  delete route.provider_id;
  delete route.model_id;
  if (value.startsWith(GROUP_PREFIX)) route.group = value.slice(GROUP_PREFIX.length);
  else route.profile_id = value;
  const options = modelOptionsFor(role, route).filter((option) => option.value !== "");
  if (!selectedRoleProfiles(role, route).some((profile) => profileCanRouteRoleModel(profile, role, route.model))) {
    route.model = options[0]?.value ?? "";
  }
}

function setFallbackModel(role: RoleKey, index: number, value: string): void {
  const route = roleForm.value[role]?.fallbacks?.[index];
  if (!route) return;
  if (value.includes(MODEL_PAIR_SEP)) {
    const [profileID, model] = value.split(MODEL_PAIR_SEP);
    route.profile_id = profileID;
    delete route.group;
    route.model = model;
    return;
  }
  route.model = value;
}

function roleModelIsSelectable(role: RoleKey, modelID: string): boolean {
  if (!modelID) return false;
  return selectedRoleProfiles(role).some((profile) => profileCanRouteRoleModel(profile, role, modelID));
}

function profileCanRouteRoleModel(profile: LLMConfig, _role: RoleKey, modelID: string): boolean {
  const catalog = profile.models ?? [];
  // 没有同步到模型目录的 Provider 能力未知，运行时仍可尝试。
  if (catalog.length === 0) return true;
  // 能力只用于提示和排序；用户可以主动选任何已配置的模型。
  return profileModels(profile).some(model => model.id === modelID);
}

function setRoleModel(role: RoleKey, value: string): void {
  if (value.includes(MODEL_PAIR_SEP)) {
    // 跨 Provider 选择：一次确定 Provider 和模型。
    const [profileID, model] = value.split(MODEL_PAIR_SEP);
    const current = roleForm.value[role];
    roleForm.value[role] = { profile_id: profileID, model, fallbacks: current?.fallbacks, routing_strategy: current?.routing_strategy, weight: current?.weight, disabled: current?.disabled, params: current?.params, reasoning_effort: current?.reasoning_effort };
    return;
  }
  if (!value) {
    return;
  }
  const current = roleForm.value[role];
  if (current) {
	delete current.follow_chat;
    current.model = value;
  }
}

function setForm(config: BotProfileConfig): void {
  savedModelRequestTimeoutMS.value = config.model_request_timeout_ms ?? 0;
  modelRequestTimeoutDraft.value = modelRequestTimeoutSeconds(config.model_request_timeout_ms);
  walletAutoApproveDraft.value = (config.wallet_auto_approve_cents ?? 20000) / 100;
  replyToneDefault.value = normalizeReplyTone(config.reply_tone_default) || FALLBACK_REPLY_TONE;
  replyToneDraft.value = effectiveReplyTone(config.maibot_reply_style, replyToneDefault.value);
  accountSafetyRulesDefault.value = normalizeAccountSafetyRules(config.reply_account_safety_audit_default) || FALLBACK_ACCOUNT_SAFETY_RULES;
  accountSafetyRulesDraft.value = effectiveAccountSafetyRules(config.reply_account_safety_audit_prompt, accountSafetyRulesDefault.value);
  form.value = {
    ...config,
    participation: participationFromConfig(config),
    proactive_messaging: proactiveFormValue(config.proactive_messaging),
    profiles: undefined,
    // 可选布尔字段先归一化成具体值供开关绑定；少数安全行为默认关闭。
    owner_llm_config_enabled: config.owner_llm_config_enabled ?? true,
    bot_reply_loop_detection_enabled: config.bot_reply_loop_detection_enabled ?? true,
    reply_suppression_enabled: config.reply_suppression_enabled ?? true,
    reply_suppression_min_minutes: config.reply_suppression_min_minutes || defaultReplySuppressionMinMinutes,
    reply_suppression_max_minutes: config.reply_suppression_max_minutes || defaultReplySuppressionMaxMinutes,
    bot_reply_loop_threshold: config.bot_reply_loop_threshold || defaultBotReplyLoopThreshold,
    reply_fatigue_limit: config.reply_fatigue_limit || defaultReplyFatigueLimit,
    reply_refusal_threshold: config.reply_refusal_threshold || defaultReplyRefusalThreshold,
    reply_account_safety_audit_master_enabled: config.reply_account_safety_audit_master_enabled ?? true,
    reply_account_safety_audit_private_enabled: config.reply_account_safety_audit_private_enabled ?? false,
    reply_image_audit_enabled: config.reply_image_audit_enabled ?? false,
    natural_reply_split_enabled: config.natural_reply_split_enabled ?? true,
    reply_preserve_line_breaks: config.reply_preserve_line_breaks ?? true,
    reply_line_split_enabled: config.reply_line_split_enabled ?? false,
    typing_delay_enabled: config.typing_delay_enabled ?? true,
    // 旧后端不回这个字段：按阈值推出实际状态，和后端的迁移规则一致。
    forward_reply_enabled: config.forward_reply_enabled ?? ((config.forward_reply_threshold ?? 0) > 0 || (config.forward_reply_chunk_threshold ?? 0) > 0),
    social_reply_enabled: config.social_reply_enabled ?? false,
    notebook_shared_scope_enabled: config.notebook_shared_scope_enabled ?? true,
    slang_learning_enabled: config.slang_learning_enabled ?? true,
    telegram_suppress_bot_messages: config.telegram_suppress_bot_messages ?? true,
    telegram_rich_messages: config.telegram_rich_messages ?? false,
    qq_typing_enabled: config.qq_typing_enabled ?? true,
    // 后端归一化后总会回填 mode；旧配置没有该字段时按布尔开关折算。
    // 沙盒模式后端会归一化后回填；旧配置没有这个字段时按 auto 展示。
    agent_command_sandbox: config.agent_command_sandbox ?? "auto",
    agent_command_sandbox_allow_network: config.agent_command_sandbox_allow_network ?? false,
    agent_box_access: config.agent_box_access ?? 'owner',
    agent_box_disk_limit_mb: config.agent_box_disk_limit_mb ?? 5120,
    agent_file_write_enabled: config.agent_file_write_enabled ?? false,
    agent_browser_control_enabled: config.agent_browser_control_enabled ?? false,
    agent_desktop_control_enabled: config.agent_desktop_control_enabled ?? false,
    agent_browser_box_disabled: config.agent_browser_box_disabled ?? false,
    agent_sandbox_browser_disabled: config.agent_sandbox_browser_disabled ?? false,
    reply_reference_mode: config.reply_reference_mode ?? "auto",
    model_disclosure: config.model_disclosure ?? "everyone",
    repository_disclosure: config.repository_disclosure ?? "everyone",
    mention_user_mode: config.mention_user_mode ?? "auto",
    sticker_reply_order: config.sticker_reply_order ?? "before",
    markdown_to_plain: config.markdown_to_plain ?? !platformSupportsRichText(config.platform),
    qq_official_input_notify: config.qq_official_input_notify ?? false,
    qq_official_keyboard_template: config.qq_official_keyboard_template ?? "",
    error_notify_enabled: config.error_notify_enabled ?? true,
    muted_reply_pause_enabled: config.muted_reply_pause_enabled ?? true,
    muted_voice_transcription_enabled: config.muted_voice_transcription_enabled ?? true,
    muted_image_description_enabled: config.muted_image_description_enabled ?? true,
    muted_reply_judgment_enabled: config.muted_reply_judgment_enabled ?? false,
    error_persona_reply_enabled: config.error_persona_reply_enabled ?? false,
    recall_reply_auto_delete_enabled: config.recall_reply_auto_delete_enabled ?? false,
    recall_reply_auto_delete_delay_seconds: config.recall_reply_auto_delete_delay_seconds ?? defaultRecallReplyAutoDeleteDelaySeconds,
    debug_mode_enabled: config.debug_mode_enabled ?? true,
    cross_group_memory_enabled: config.cross_group_memory_enabled ?? false,
    cross_platform_memory_enabled: config.cross_platform_memory_enabled ?? false,
    world_book_enabled: config.world_book_enabled ?? true,
    self_note_enabled: config.self_note_enabled ?? false,
    own_space_enabled: config.own_space_enabled ?? false,
    feed_auto_reply_enabled: config.feed_auto_reply_enabled ?? false,
    mood_enabled: config.mood_enabled ?? false,
    poke_reply_enabled: config.poke_reply_enabled ?? false,
    expression_learning_enabled: config.expression_learning_enabled ?? false,
    style_filter_enabled: config.style_filter_enabled ?? true,
    style_filter_rules: config.style_filter_rules ?? "",
    dict_segment_enabled: config.dict_segment_enabled ?? false,
    semantic_search_enabled: config.semantic_search_enabled ?? false,
    natural_interjection_enabled: undefined,
    chat_in_level: undefined,
    chat_in_enabled: undefined,
    chat_in_threshold: undefined,
    chat_in_chance: undefined,
    response_mode: "custom",
    auto_image_description: config.auto_image_description ?? true,
    auto_video_preprocess: config.auto_video_preprocess ?? true,
    image_input_mode: config.image_input_mode ?? "auto",
    llm_streaming_enabled: config.llm_streaming_enabled ?? true,
    llm_identity_masking_enabled: config.llm_identity_masking_enabled ?? true,
    llm_identity_body_account_mapping_enabled: config.llm_identity_body_account_mapping_enabled ?? true,
    llm_secret_masking_enabled: config.llm_secret_masking_enabled ?? true,
    group_trigger_mode: config.group_trigger_mode ?? "smart",
    refusal_strategy: config.refusal_strategy ?? "smart",
    prompt_inject_time: config.prompt_inject_time ?? true,
    prompt_inject_plaintext_rules: config.prompt_inject_plaintext_rules ?? true,
    prompt_inject_group_sender: config.prompt_inject_group_sender ?? true,
    prompt_chinese_slang_hint: config.prompt_chinese_slang_hint ?? true
  };
  triggersDraft.value = formatTriggerWords(config.group_triggers ?? []);
  welcomeTemplatesDraft.value = (config.welcome_templates ?? []).join("\n");
  proactiveGroupsDraft.value = (config.proactive_messaging?.group_ids ?? []).join("\n");
  replyFilterRulesDraft.value = [...(config.reply_filter_rules ?? [])];
  replySplitRulesDraft.value = [...(config.reply_split_rules ?? [])];
  replyFilterTestResult.value = null;
  privateAllowedUsers.value = [...(config.private_admission?.allowed_users ?? [])];
  for (const draft of Object.values(tokenDrafts)) {
    draft.value = "";
  }
  // 换一个配置档就得重新索取，别把上一档的明文状态带过来。
  tokenRevealed.value = emptyRevealState();
  setRoleForm(config.model_roles);
  markEditorClean();
}

function applyConfig(config: BotProfileConfig): void {
  profileSet.value = config;
  setForm(config);
}

// 扫码结果已经在后端落库。只把微信那几个字段和后端代填的主人 ID 合进表单，
// 别整份替换——用户可能正改着别的设置还没保存。
function onWeixinLoginUpdated(config: BotProfileConfig): void {
  profileSet.value = config;
  const current = form.value;
  if (!current) return;
  current.weixin_bot_id = config.weixin_bot_id;
  current.weixin_user_id = config.weixin_user_id;
  current.weixin_bot_token_configured = config.weixin_bot_token_configured;
  if (!current.owner_id?.trim() && config.owner_id) current.owner_id = config.owner_id;
}

// 人设变量取配置里的机器人名称，不取触发别名。
const personaDisplayName = computed(() => form.value?.name?.trim() || "");

function addReplyFilterRule(rule: string): void {
  replyFilterRulesDraft.value.push(rule);
  if (rule) return;
  // 手动加的空行直接把光标放进去，不用再点一次。
  void nextTick(() => {
    const inputs = document.querySelectorAll<HTMLInputElement>(".reply-filter-row input");
    inputs[inputs.length - 1]?.focus();
  });
}

function removeReplyFilterRule(index: number): void {
  replyFilterRulesDraft.value.splice(index, 1);
}

function addReplySplitRule(): void {
  replySplitRulesDraft.value.push("");
  void nextTick(() => {
    const inputs = document.querySelectorAll<HTMLInputElement>(".reply-split-row input");
    inputs[inputs.length - 1]?.focus();
  });
}

async function resetReplySplitRules(): Promise<void> {
  if (!form.value || replySplitResetBusy.value) return;
  const current = form.value;
  const before = JSON.stringify(replySplitRulesDraft.value);
  replySplitResetBusy.value = true;
  try {
    if (!(await askConfirm({ title: "恢复默认分条正则？", message: "将替换当前分条正则列表，其它配置不变。保存配置后生效。", confirmLabel: "恢复默认" }))) return;
    const defaults = await getNewBotProfileDefaults(current.platform || "onebot-v11");
    if (form.value !== current || JSON.stringify(replySplitRulesDraft.value) !== before) return;
    if (!Array.isArray(defaults.reply_split_rules)) throw new Error("服务端未返回默认分条正则，请升级后重试");
    replySplitRulesDraft.value = [...defaults.reply_split_rules];
    toastSuccess("已恢复默认分条正则，保存配置后生效");
  } catch (error) {
    toastError(error instanceof Error ? error.message : "恢复默认失败");
  } finally {
    replySplitResetBusy.value = false;
  }
}

async function resetReplyFilterRules(): Promise<void> {
  if (!form.value || replyFilterResetBusy.value) return;
  const current = form.value;
  const before = JSON.stringify(replyFilterRulesDraft.value);
  replyFilterResetBusy.value = true;
  try {
    if (!(await askConfirm({ title: "恢复默认回复过滤规则？", message: "将替换当前规则列表，其它配置不变。保存配置后生效。", confirmLabel: "恢复默认" }))) return;
    const defaults = await getNewBotProfileDefaults(current.platform || "onebot-v11");
    if (form.value !== current || JSON.stringify(replyFilterRulesDraft.value) !== before) return;
    if (!Array.isArray(defaults.reply_filter_rules)) throw new Error("服务端未返回默认回复过滤规则，请升级后重试");
    replyFilterRulesDraft.value = [...defaults.reply_filter_rules];
    replyFilterTestResult.value = null;
    toastSuccess("已恢复默认回复过滤规则，保存配置后生效");
  } catch (error) {
    toastError(error instanceof Error ? error.message : "恢复默认失败");
  } finally {
    replyFilterResetBusy.value = false;
  }
}

async function runReplyFilterTest(): Promise<void> {
  if (replyFilterTestBusy.value || !replyFilterSample.value.trim()) return;
  replyFilterTestBusy.value = true;
  try {
    replyFilterTestResult.value = await testReplyFilters(replyFilterRulesDraft.value, replyFilterSample.value);
  } catch (error) {
    toastError(error instanceof Error ? error.message : "测试失败");
  } finally {
    replyFilterTestBusy.value = false;
  }
}

function openReplyFilterAssist(): void {
  replyFilterAssistOpen.value = true;
  void nextTick(() => replyFilterRequestInput.value?.focus());
}

function closeReplyFilterAssist(): void {
  if (replyFilterAssistBusy.value) return;
  replyFilterAssistOpen.value = false;
}

async function runReplyFilterAssist(): Promise<void> {
  const request = replyFilterRequest.value.trim();
  if (!request || replyFilterAssistBusy.value) return;
  replyFilterAssistBusy.value = true;
  try {
    const route = personaRoute.value ?? roleForm.value.chat;
    const sample = replyFilterAssistSample.value.trim();
    const result = await assistReplyFilterRule(request, sample, {
      profile_id: route?.profile_id || route?.provider_id,
      group: route?.group,
      model: route?.model_id || route?.model
    });
    addReplyFilterRule(result.rule);
    replyFilterAssistOpen.value = false;
    replyFilterRequest.value = "";
    replyFilterAssistSample.value = "";
    if (sample) {
      replyFilterSample.value = sample;
      replyFilterTestOpen.value = true;
      await runReplyFilterTest();
    }
    toastSuccess("规则已加到列表末尾，确认后记得保存配置");
  } catch (error) {
    toastError(error instanceof Error ? error.message : "生成失败");
  } finally {
    replyFilterAssistBusy.value = false;
  }
}

function openPersonaComposer(): void {
  personaComposerOpen.value = true;
  void nextTick(() => personaDraftInput.value?.focus());
}

function closePersonaComposer(): void {
  // 生成中不让关：请求还在路上，关掉之后结果会填进一个用户以为已经放弃的表单。
  if (personaBusy.value) return;
  personaComposerOpen.value = false;
}

async function runPersonaGenerate(): Promise<void> {
  const description = personaDraft.value.trim();
  if (!form.value || !description || personaBusy.value) return;
  personaBusy.value = true;
  try {
    const current = form.value.system_prompt?.trim() || "";
    // 没单独指定就跟随对话那一档，和界面上「跟随对话」那个选项对应。
    const route = personaRoute.value ?? roleForm.value.chat;
    const result = await generatePersona(description, personaDisplayName.value, current, {
      response_mode: form.value.response_mode,
      profile_id: route?.profile_id || route?.provider_id,
      group: route?.group,
      model: route?.model_id || route?.model
    });
    const persona = result.persona?.trim();
    if (!persona) {
      toastError("模型没有返回可用的 SOUL.md");
      return;
    }
    // 走编辑器的 replace：它记下上一版，「撤销」和手动换人设是同一个按钮。
    if (soulEditor.value) soulEditor.value.replace(persona);
    else form.value.system_prompt = persona;
    personaComposerOpen.value = false;
    personaDraft.value = "";
    toastSuccess("SOUL.md 已写好，确认后记得保存配置");
  } catch (error) {
    toastError(error instanceof Error ? error.message : "生成失败");
  } finally {
    personaBusy.value = false;
  }
}

async function save(): Promise<void> {
  const current = form.value;
  if (!current) {
    return;
  }
  if (!current.connection_profile_id && (!current.platform || current.platform === "onebot-v11") && current.onebot_transport !== "http" && !validWebSocketURL(current.onebot_transport === "forward_ws" ? current.onebot_ws_endpoint || "" : current.onebot_reverse_ws_endpoint)) {
    toastError("请填写有效的 ws:// 或 wss:// 连接地址");
    return;
  }
  if (connectionConflict.value) {
    editorTab.value = "access";
    toastError(`此 WebSocket 地址已由「${connectionConflict.value.name || "未命名机器人"}」使用，请选择复用或填写不同的地址`);
    return;
  }
  // 后端会拒绝「启用 + 反向 WS + 空 token」的保存；提前拦住，错误提示更贴上下文。
  if (
    !current.connection_profile_id &&
    (!current.platform || current.platform === "onebot-v11") &&
    current.enabled &&
    (!current.onebot_transport || current.onebot_transport === "reverse_ws") &&
    !current.onebot_access_token_configured &&
    !tokenDraft.value.trim()
  ) {
    toastError("反向 WebSocket 模式必须配置 Access Token，需与 OneBot v11 客户端保持一致");
    return;
  }
  if (current.platform === "telegram") {
    const tokenError = telegramBotTokenError(telegramTokenDraft.value);
    if (tokenError) {
      editorTab.value = "access";
      toastError(tokenError);
      return;
    }
  }
  const recallDeleteDelay = Number(current.recall_reply_auto_delete_delay_seconds);
  if (
    current.recall_reply_auto_delete_enabled &&
    (!Number.isInteger(recallDeleteDelay) || recallDeleteDelay < 1 || recallDeleteDelay > maximumRecallReplyAutoDeleteDelaySeconds)
  ) {
    toastError(`回复保留时间请输入 1 到 ${maximumRecallReplyAutoDeleteDelaySeconds} 秒之间的整数`);
    return;
  }
  let modelRequestTimeoutMS: number;
  try {
    modelRequestTimeoutMS = modelRequestTimeoutMilliseconds(modelRequestTimeoutDraft.value);
  } catch (error) {
    editorTab.value = "model";
    selectedModelRole.value = "chat";
    toastError(error instanceof Error ? error.message : "单次模型请求超时无效");
    return;
  }
  const submittedTimeoutDraft = modelRequestTimeoutDraft.value;
  const sendRetryError = sendRetryValidationError(current);
  if (sendRetryError) {
    toastError(sendRetryError);
    return;
  }
  for (const row of visibleModelRoleRows) {
    const role = roleForm.value[row.key];
    // 细分用途和媒体解析都可以留空：留空表示跟随它所属的那一档。
    if (!role && (row.key === "media_parse" || row.key === "embedding" || purposeRoleKeys.includes(row.key as (typeof purposeRoleKeys)[number]) || isMediaRole(row.key))) continue;
    // 向量嵌入不启用时可以不选模型。
    if (row.key === "embedding" && role?.disabled && !role.model.trim()) continue;
    // 整档跟随对话没有自己的提供商和模型，跳过校验；对话本身没有这个选项。
    if (row.key !== "chat" && isPureFollowChat(role)) continue;
    const primaryFollowsChat = row.key !== "chat" && !!role?.follow_chat;
    const modelError = (message: string) => {
      editorTab.value = "model";
      selectedModelRole.value = row.key;
      toastError(message);
    };
    if (!role || (!primaryFollowsChat && !role.profile_id && !role.group && !(role.provider_id && role.model_id))) {
      editorTab.value = "model";
      modelError(`${row.label}必须选择提供商和模型`);
      return;
    }
    if (!primaryFollowsChat && !role.model.trim()) {
      modelError(`${row.label}模型尚未选择`);
      return;
    }
    if (!primaryFollowsChat && !role.disabled && !role.provider_id && !role.model_id && !roleModelIsSelectable(row.key, role.model.trim())) {
      modelError(`${row.label}模型 ${role.model.trim()} 不在当前提供商的模型列表中，请重新选择`);
      return;
    }
    for (const [index, fallback] of (role.fallbacks ?? []).entries()) {
      if (fallback.disabled || (row.key !== "chat" && fallback.follow_chat)) continue;
      if ((!fallback.profile_id && !fallback.group && !(fallback.provider_id && fallback.model_id)) || !fallback.model.trim()) {
        modelError(`${row.label}后备 ${index + 1} 尚未完整选择`);
        return;
      }
      if (!fallback.provider_id && !fallback.model_id && !selectedRoleProfiles(row.key, fallback).some((profile) => profileCanRouteRoleModel(profile, row.key, fallback.model.trim()))) {
        modelError(`${row.label}后备 ${index + 1} 的模型不在所选提供商的模型列表中`);
        return;
      }
    }
    if (role.disabled && !(role.fallbacks ?? []).some((fallback) => !fallback.disabled)) {
      modelError(`${row.label}至少需要启用一个模型`);
      return;
    }
  }
  if (
    isOneBotPlatform.value &&
    current.forward_reply_enabled &&
    !(Number(current.forward_reply_threshold) > 0) &&
    !(Number(current.forward_reply_chunk_threshold) > 0)
  ) {
    toastError("合并转发卡片已开启，请至少填写字数或块数中的一项");
    return;
  }
  busy.value = true;
  try {
    const modelRoles: BotProfileConfig["model_roles"] = {};
    for (const key of orderedRoleKeys(roleForm.value)) {
      const role = roleForm.value[key as RoleKey];
      if (key !== "chat" && isPureFollowChat(role)) {
        modelRoles[key] = { model: "", follow_chat: true };
        continue;
      }
      // 向量嵌入不启用、没选过模型：只存不启用标记，否则读回来又成了「自动」。
      if (key === "embedding" && role?.disabled && !role.model.trim()) {
        modelRoles[key] = { model: "", disabled: true };
        continue;
      }
      const followsChat = key !== "chat" && !!role?.follow_chat;
      if (role && (followsChat || ((role.profile_id || role.group || (role.provider_id && role.model_id)) && role.model.trim()))) {
        modelRoles[key] = {
        follow_chat_route: followsChat || undefined,
        profile_id: role.profile_id,
        group: role.group,
        model: role.model.trim(),
        provider_id: role.provider_id,
        model_id: role.model_id,
        routing_strategy: role.routing_strategy,
        weight: role.weight,
        disabled: role.disabled,
        // 对话自己不能跟随对话，混进来的跟随行保存时去掉（后端也会再去一次）。
        fallbacks: role.fallbacks?.filter((fallback) => key !== "chat" || !fallback.follow_chat).map((fallback) => (fallback.follow_chat ? { model: "", follow_chat_route: true, weight: fallback.weight, disabled: fallback.disabled, standby: fallback.standby } : { ...fallback, model: fallback.model.trim() })),
        params: role.params,
        reasoning_effort: role.reasoning_effort || undefined
      };
      }
    }
    // 草稿为空表示「没改过」，字段留空提交，后端会沿用已存的那份；填了才覆盖。
    const secrets: Record<string, string | undefined> = {};
    for (const [field, draft] of Object.entries(tokenDrafts)) {
      secrets[field] = current.connection_profile_id && (field === "onebot_access_token" || field === "onebot_http_secret") ? undefined : draft.value.trim() || undefined;
    }
    const payload: BotProfileConfig = {
      ...current,
      // 输入框清空时 v-model.number 给的是 ""，原样发出去后端解析不了；留空就是没填，按默认不限制。
      max_input_chars: typeof current.max_input_chars === "number" ? current.max_input_chars : undefined,
      model_request_timeout_ms: modelRequestTimeoutMS,
      wallet_auto_approve_cents: Math.max(0, Math.round((walletAutoApproveDraft.value === "" ? 200 : Number(walletAutoApproveDraft.value) || 0) * 100)),
      maibot_reply_style: replyToneOverride(replyToneDraft.value, replyToneDefault.value),
      reply_account_safety_audit_prompt: accountSafetyRulesOverride(accountSafetyRulesDraft.value, accountSafetyRulesDefault.value),
      // 只读默认值由后端回传，不写进机器人自己的配置。
      reply_tone_default: undefined,
      reply_account_safety_audit_default: undefined,
      // 截图权限在交互式浏览器页管理，编辑其他配置时不能覆盖那里新保存的授权。
      agent_browser_screenshot_access: creating.value ? current.agent_browser_screenshot_access : undefined,
      agent_browser_operation_access: creating.value ? current.agent_browser_operation_access : undefined,
      forward_reply_threshold: Number(current.forward_reply_threshold) || 0,
      // 数字框清空后 v-model.number 给的是空串，后端按整数解析会整份拒收。
      model_call_quota: Math.max(0, Math.round(Number(current.model_call_quota) || 0)),
      ...botImageGenerationLimitsPayload(current),
      ...botVideoGenerationLimitsPayload(current),
      ...mediaGenerationCooldownPayload(current),
      timezone: (current.timezone ?? "").trim(),
      forward_reply_chunk_threshold: Number(current.forward_reply_chunk_threshold) || 0,
      reply_merge_confidence_percent: Number(current.reply_merge_confidence_percent) || 0,
      ...sendRetryPayload(current),
      typing_delay_per_char_ms: Number(current.typing_delay_per_char_ms) || 0,
      imessage_poll_seconds: Math.max(0, Math.round(Number(current.imessage_poll_seconds) || 0)),
      ...secrets,
      group_triggers: parseTriggerWords(triggersDraft.value),
      welcome_templates: welcomeTemplatesDraft.value
        .split("\n")
        .map((item) => item.trim())
        .filter((item) => item !== ""),
      reply_filter_rules: replyFilterRulesDraft.value.map((item) => item.trim()).filter((item) => item !== ""),
      reply_split_rules: replySplitRulesDraft.value.map((item) => item.trim()).filter((item) => item !== ""),
      welcome_llm_cooldown_seconds: Number(current.welcome_llm_cooldown_seconds) || 0,
      proactive_messaging: proactivePayload(current.proactive_messaging, proactiveGroupsDraft.value),
      // 清空的输入框是空字符串，后端的整数字段读不了；0 表示用默认值。
      reply_suppression_min_minutes: Math.trunc(Number(current.reply_suppression_min_minutes)) || 0,
      reply_suppression_max_minutes: Math.trunc(Number(current.reply_suppression_max_minutes)) || 0,
      bot_reply_loop_threshold: Math.trunc(Number(current.bot_reply_loop_threshold)) || 0,
      reply_fatigue_limit: Number(current.reply_fatigue_limit) || 0,
      reply_refusal_threshold: Math.trunc(Number(current.reply_refusal_threshold)) || 0,
      recall_reply_auto_delete_delay_seconds: Number.isInteger(recallDeleteDelay)
        ? recallDeleteDelay
        : defaultRecallReplyAutoDeleteDelaySeconds,
      group_admission: { mode: admissionMode.value },
      private_admission: {
        mode: privateAdmissionMode.value,
        allowed_users: [...privateAllowedUsers.value]
      },
      model_roles: modelRoles
    };
    const saved = await (creating.value ? createBotProfileConfig(payload) : saveBotProfileConfig(payload));
    if (form.value !== current || page.value !== "edit") {
      profileSet.value = saved;
      toastSuccess("机器人配置已保存");
      return;
    }
    const latestTimeoutDraft = modelRequestTimeoutDraft.value;
    applyConfig(saved);
    if (latestTimeoutDraft !== submittedTimeoutDraft) modelRequestTimeoutDraft.value = latestTimeoutDraft;
    creating.value = false;
    // 档位走自己的接口，但用户看到的是同一个保存按钮：配置存好之后立刻补上，
    // 失败了单独报，不能把「机器人配置已保存」这句也一起吞掉。
    try {
      await residencyPanel.value?.applyPending();
    } catch (error) {
      toastError(error instanceof Error ? `档位没保存成功：${error.message}` : "档位没保存成功");
    }
    try {
      await saveMediaBaseURLIfChanged();
    } catch (error) {
      mediaBaseURLError.value = error instanceof Error ? error.message : "媒体回源基址保存失败";
      toastError(`媒体回源基址没保存成功：${mediaBaseURLError.value}`);
    }
    toastSuccess("机器人配置已保存");
  } catch (error) {
    toastError(error instanceof Error ? error.message : "保存失败");
  } finally {
    busy.value = false;
  }
}

function validWebSocketURL(value: string): boolean {
  try {
    const parsed = new URL(value);
    return (parsed.protocol === "ws:" || parsed.protocol === "wss:") && Boolean(parsed.host);
  } catch {
    return false;
  }
}


// 编辑哪台机器人不通知服务端：直接用列表里的那台填表单。以前这里会先调用「切换
// 激活」，把选中的机器人写成全局的当前机器人，影响运行时判断，两个人同时开控制台
// 还会互相覆盖。
//
// 侧栏的作用域（只存在这个浏览器里）倒要跟着换：顶上那条写着「当前机器人」，
// 编辑的却是另一台，人会以为改错了地方；别的页面也该看这一台。keepTab 用于在
// 编辑页里换机器人，停在同一档方便对照。
async function editProfile(profile: BotProfileConfig, keepTab = false): Promise<void> {
  if (!profile.id) {
    return;
  }
  setForm(profile);
  creating.value = false;
  if (!keepTab) editorTab.value = "access";
  page.value = "edit";
  followedScope = profile.id;
  setBotScope(profile.id);
}

// 未保存修改的判断：保存时会读的那些状态拼成一份快照，载入表单时记下基准，之后
// 和当前值比。不逐个字段维护脏标记，字段再多也不会漏掉新加的开关。基准等一个
// tick 再取，表单载入后组件会做一轮归一化，那不算用户改的。
function editorSnapshot(): string {
  return JSON.stringify([
    form.value,
    roleForm.value,
    triggersDraft.value,
    welcomeTemplatesDraft.value,
    proactiveGroupsDraft.value,
    replyFilterRulesDraft.value,
    replySplitRulesDraft.value,
    privateAllowedUsers.value,
    Object.values(tokenDrafts).map((draft) => draft.value),
    modelRequestTimeoutDraft.value,
    replyToneDraft.value,
    accountSafetyRulesDraft.value
  ]);
}
// 媒体回源基址是全局设置，异步单独加载，不进快照；和加载时的值比，规则同保存。
const mediaBaseURLDirty = computed(() => {
  const loaded = mediaBaseURLLoaded.value;
  return !!loaded && mediaBaseURLDraft.value.trim().replace(/\/+$/, "") !== loaded.base_url;
});
const editorBaseline = ref("");
function markEditorClean(): void {
  void nextTick(() => {
    editorBaseline.value = editorSnapshot();
  });
}
const editorDirty = computed(() => page.value === "edit" && ((editorBaseline.value !== "" && editorSnapshot() !== editorBaseline.value) || mediaBaseURLDirty.value));

async function confirmDiscardChanges(): Promise<boolean> {
  if (!editorDirty.value) return true;
  return askConfirm({
    title: "放弃未保存的修改？",
    message: `「${form.value?.name || "新机器人"}」还有没保存的修改，离开后会丢失。`,
    confirmLabel: "放弃修改",
    danger: true
  });
}

async function backToList(): Promise<void> {
  if (await confirmDiscardChanges()) leaveEditor();
}

// 切换机器人、关闭或刷新页面都会丢掉表单，有修改时先问。
setScopeLeaveGuard(confirmDiscardChanges);
function warnBeforeUnload(event: BeforeUnloadEvent): void {
  if (!editorDirty.value) return;
  event.preventDefault();
  event.returnValue = "";
}
window.addEventListener("beforeunload", warnBeforeUnload);
onBeforeUnmount(() => {
  setScopeLeaveGuard(null);
  window.removeEventListener("beforeunload", warnBeforeUnload);
});

function leaveEditor(): void {
  // 放弃未保存的修改：按表单里这台机器人的 ID 找回列表里保存过的配置。
  const current = profiles.value.find((profile) => profile.id === form.value?.id);
  if (current) {
    setForm(current);
  }
  creating.value = false;
  page.value = "list";
}

// 地址里记着正在编辑哪台：刷新、复制链接都回到同一台的同一档。回到列表就去掉。
// 只在这一页显示时改，页面被缓存在后台时别去动别的页的地址。首次读配置时表单会
// 先填上一份，那时地址里点名的那台还没打开，不能先把 ?profile= 抹掉。
let viewActive = false;
let locationReady = false;
function syncEditorLocation(): void {
  if (!viewActive || !locationReady || currentView.value !== "bot") return;
  const query = viewQuery();
  const id = page.value === "edit" && !creating.value ? form.value?.id : undefined;
  if (id) {
    query.set("profile", id);
    if (editorTab.value === "access") query.delete("tab");
    else query.set("tab", editorTab.value);
  } else {
    query.delete("profile");
    query.delete("tab");
  }
  const target = viewPath("bot", query);
  if (`${window.location.pathname}${window.location.search}` !== target) window.history.replaceState(null, "", target);
}
watch([page, () => form.value?.id, creating, editorTab], syncEditorLocation);

// 侧栏换了机器人就打开那一台；本来就在编辑页时停在同一档。选「全部机器人」回列表。
// 只认作用域真的变了：点「机器人列表」返回之后，侧栏还选着这台，别又把人弹回去。
// 有未保存的修改时 requestBotScope 已经问过了。
let followedScope = botScope.value;
function followBotScope(): void {
  if (botScope.value === followedScope) return;
  followedScope = botScope.value;
  if (botScope.value === ALL_PROFILES) {
    if (page.value === "edit") leaveEditor();
    return;
  }
  const editing = page.value === "edit" && !creating.value;
  if (editing && form.value?.id === botScope.value) return;
  const target = profiles.value.find((profile) => profile.id === botScope.value);
  if (target) void editProfile(target, editing);
}
watch(botScope, () => {
  if (viewActive) followBotScope();
});

async function beginCreate(platform: BotPlatform, connectionProfileID = ""): Promise<void> {
  if (busy.value) return;
  busy.value = true;
  try {
    const defaults = await getNewBotProfileDefaults(platform.id);
    copiedFrom.value = null;
    setForm({
      ...defaults,
      id: undefined,
      name: platform.name.endsWith("机器人") ? `新建${platform.name}` : `新建 ${platform.name} 机器人`,
      connection_profile_id: connectionProfileID,
      platform: platform.id
    });
    creating.value = true;
    platformPickerOpen.value = false;
    editorTab.value = "access";
    page.value = "edit";
  } catch (error) {
    toastError(error instanceof Error ? error.message : "加载机器人默认配置失败");
  } finally {
    busy.value = false;
  }
}

async function removeProfile(profile: BotProfileConfig): Promise<void> {
  if (!profile.id) {
    return;
  }
  const users = connectionUsers(profile);
  if (users.length) {
    toastError(`「${users.map((item) => item.name || "未命名机器人").join("、")}」仍在复用此连接，请先更换它们的连接来源`);
    return;
  }
  const ok = await askConfirm({
    title: "删除机器人",
    message: `确定删除「${profile.name || "未命名"}」吗？该机器人的配置会被移除，此操作不可撤销。`,
    confirmLabel: "删除",
    danger: true
  });
  if (!ok) {
    return;
  }
  busy.value = true;
  try {
    applyConfig(await deleteBotProfile(profile.id));
    toastSuccess("配置档已删除");
  } catch (error) {
    toastError(error instanceof Error ? error.message : "删除失败");
  } finally {
    busy.value = false;
  }
}

async function copyEndpoint(): Promise<void> {
  const endpoint = form.value?.onebot_reverse_ws_endpoint;
  if (!endpoint) {
    return;
  }
  try {
    await navigator.clipboard.writeText(endpoint);
    toastSuccess("已复制连接地址");
  } catch {
    toastError("复制失败，请手动选择复制");
  }
}

onBeforeUnmount(() => {
  modelRouteTestTarget.value = null;
  headerResizeObserver?.disconnect();
  headerResizeObserver = null;
  if (modelHealthTimer !== undefined) window.clearInterval(modelHealthTimer);
});

async function load(): Promise<void> {
  loading.value = true;
  // 世界书条数不在这里拉，见下面的 onActivated。人设库由 SoulEditor 自己拉。
  const [platformResult, botConfig, llmConfig, health] = await Promise.all([
    getBotPlatforms().catch(() => ({ platforms: [] as BotPlatform[] })),
    getBotProfileConfig().catch((error: unknown) => {
      toastError(error instanceof Error ? error.message : "加载配置失败");
      return null;
    }),
    getConfig().catch(() => null),
    getModelHealth().catch(() => null)
  ]);
  platforms.value = platformResult.platforms.length
    ? platformResult.platforms
    : [{ id: "onebot-v11", name: "OneBot v11", protocol: "onebot-v11", category: "qq", category_label: "QQ" }];
  if (botConfig) {
    applyConfig(botConfig);
  }
  const channels = llmConfig?.profiles ?? [];
  llmChannels.value = channels;
  if (health) {
    modelHealth.value = health;
    modelHealthReceivedAt.value = Date.now();
  }
  // 模型清单由提供商配置页维护。机器人页只用已保存结果，不再为每个提供商
  // 自动发一次远程模型请求；账号多时这曾是页面打开后最大的网络开销。
  loading.value = false;
}

// 世界书只读个条数给入口按钮：它不放进 load() 那组 Promise.all，慢一点或者读不出来
// 都不该拖住机器人配置本身的加载。条目在「档案 → 世界书」里改，这一页被 KeepAlive
// 缓存着，每次切回来都要重新读，否则按钮上的条数还是离开前的。
onActivated(() => {
  viewActive = true;
  void loadWorldBook();
  // 第一次挂载时配置还没读到，交给 onMounted 里 load() 之后那一次。
  if (loading.value) return;
  if (!openRequestedProfile()) followBotScope();
  syncEditorLocation();
});
onDeactivated(() => {
  viewActive = false;
});

onMounted(() => {
  trackHeaderHeight();
  void loadAgentSafeModeCatalog();
  void load().then(() => {
    openRequestedProfile(true);
    openingProfile.value = false;
    locationReady = true;
    syncEditorLocation();
  });
  void loadMediaBaseURL();
  modelHealthTimer = window.setInterval(() => {
    if (page.value === "edit" && editorTab.value === "model") void loadModelHealth();
  }, 10_000);
});

// 侧栏选择器里点了「添加机器人」：回到列表并打开选平台的弹窗。有未保存的修改
// 时和「返回列表」一样先确认。
watch(
  botCreateRequested,
  async (requested) => {
    if (!requested) return;
    botCreateRequested.value = false;
    if (page.value === "edit") {
      if (!(await confirmDiscardChanges())) return;
      leaveEditor();
    }
    platformPickerOpen.value = true;
  },
  { immediate: true }
);

watch(editorTab, (tab) => {
  if (tab === "model") void loadModelHealth();
});

// 侧栏已经选了一台机器人，进页就直接进它的配置，不用在列表里再点一次同一台；选
// 「全部机器人」时停在列表，新建、复制、删除和消息互通这些跨机器人的事在那里做。
// 只在第一次挂载时这么判断（initial），之后页面被缓存着，停在哪就是哪，返回按钮照样
// 能回列表；侧栏再换机器人由 followBotScope 跟。
//
// 地址点名的优先：?profile=<id> 是编辑页自己写进地址的（刷新、分享链接）；别处（运行
// 记录里的上下文构成）跳过来时带着 ?tab=context，那边看到工具占了多少，这边才是改它
// 的地方——没带 profile 就用侧栏选着的那台，只有一台时就是它。返回是否打开了编辑页。
function openRequestedProfile(initial = false): boolean {
  if (platformPickerOpen.value) return false;
  const query = viewQuery();
  const requestedID = query.get("profile");
  const requestedTab = query.get("tab") as EditorTab | null;
  const validTab = requestedTab && editorTabs.some((tab) => tab.key === requestedTab) ? requestedTab : null;
  if (!requestedID && !validTab && !(initial && botScope.value !== ALL_PROFILES)) return false;
  const target = requestedID
    ? profiles.value.find((profile) => profile.id === requestedID)
    : profiles.value.find((profile) => profile.id === botScope.value) ?? (profiles.value.length === 1 ? profiles.value[0] : undefined);
  if (!target) return false;
  if (page.value === "edit" && form.value?.id === target.id && !creating.value) {
    if (validTab) editorTab.value = validTab;
    return true;
  }
  const open = (): void => {
    void editProfile(target);
    if (validTab) editorTab.value = validTab;
  };
  // 页面缓存着，可能还停在另一台没保存的编辑页上，换之前先问。
  if (!editorDirty.value) open();
  else void confirmDiscardChanges().then((ok) => ok && open());
  return true;
}
useConfigurationRefresh(["llm"], async () => {
  const config = await getConfig();
  llmChannels.value = config.profiles ?? [];
});
useConfigurationRefresh(["bot"], async () => {
  const config = await getBotProfileConfig();
  profileSet.value = config;
  // An editor can have unsaved changes while another cached page saves data.
  if (page.value !== "edit") {
    setForm(config);
    return;
  }
  syncModelRequestTimeoutWhileEditing(config);
  syncModelRolesWhileEditing(config);
});

function syncModelRequestTimeoutWhileEditing(config: BotProfileConfig): void {
  const editing = form.value?.id;
  if (!editing) return;
  const latest = config.id === editing ? config : (config.profiles ?? []).find((profile) => profile.id === editing);
  if (!latest) return;
  if (modelRequestTimeoutDraft.value === modelRequestTimeoutSeconds(savedModelRequestTimeoutMS.value)) {
    modelRequestTimeoutDraft.value = modelRequestTimeoutSeconds(latest.model_request_timeout_ms);
    form.value!.model_request_timeout_ms = latest.model_request_timeout_ms;
  }
  savedModelRequestTimeoutMS.value = latest.model_request_timeout_ms ?? 0;
}

// 编辑页开着的时候不能拿服务端那份覆盖整个草稿，但模型分配这一档得跟上：主人
// 多半就是刚在聊天里让机器人换完模型，再回到这一页看结果，页面停在旧值等于告诉
// 他没换成。草稿里这一档没动过就直接换成新值；动过了只挂一条提示，两边都改时
// 替谁做主都是错的。
function syncModelRolesWhileEditing(config: BotProfileConfig): void {
  const editing = form.value?.id;
  if (!editing) return;
  const latest = config.id === editing ? config : (config.profiles ?? []).find((profile) => profile.id === editing);
  if (!latest) return;
  const incoming = roleSnapshot(latest.model_roles);
  if (incoming === savedRoleSnapshot.value) return;
  if (roleSnapshot(roleForm.value) === savedRoleSnapshot.value) {
    setRoleForm(latest.model_roles);
    return;
  }
  incomingModelRoles.value = latest.model_roles;
  modelRolesChangedElsewhere.value = true;
}

// 放弃这一档的草稿，改用服务端最新的模型分配；其余草稿字段不动。
function adoptIncomingModelRoles(): void {
  setRoleForm(incomingModelRoles.value);
}

</script>
