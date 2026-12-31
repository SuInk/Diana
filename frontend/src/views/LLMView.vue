<!-- Copyright (c) 2025-now SuInk.
     Licensed under the Limited Redistribution License in the repository root. -->

<template>
  <div class="provider-view">
    <header class="view-header">
      <div class="view-title">
        <p>各类提供商的接入与凭据，机器人页按用途选用</p>
      </div>
      <div class="view-actions">
        <button v-if="providerTab === 'model'" class="btn" type="button" @click="openPlanProvider">ChatGPT OAuth</button>
        <button class="btn" type="button" :disabled="!profileSet" title="导出模型、语音、视频与搜索提供商（含密钥）" @click="exportProfiles">
          <Download :size="15" aria-hidden="true" />
          导出
        </button>
        <button class="btn" type="button" title="导入模型、语音、视频与搜索提供商" @click="importInputClick">
          <Upload :size="15" aria-hidden="true" />
          导入
        </button>
        <input ref="importInput" type="file" accept="application/json" style="display: none" @change="importProfiles" />
        <button class="btn primary" type="button" @click="createForTab">
          <Plus :size="15" aria-hidden="true" />
          {{ createLabel }}
        </button>
      </div>
    </header>

    <nav class="editor-tabs provider-tabs" aria-label="提供商类型" role="tablist">
      <button v-for="tab in providerTabs" :id="`provider-tab-${tab.key}`" :key="tab.key" class="editor-tab" :class="{ active: providerTab === tab.key }" type="button" role="tab" :aria-selected="providerTab === tab.key" :aria-controls="`provider-panel-${tab.key}`" @click="selectTab(tab.key)">
        <component :is="tab.icon" :size="14" aria-hidden="true" />
        {{ tab.label }}
        <span v-if="tab.count !== null" class="provider-tab-count">{{ tab.count }}</span>
      </button>
    </nav>
    <div v-show="providerTab === 'model'" id="provider-panel-model" role="tabpanel" aria-labelledby="provider-tab-model" class="stack">
      <section class="card provider-list-card">
        <div class="card-header">
          <div>
            <h2>模型提供商</h2>
            <span class="card-sub">同一分组里排在前面的优先用，出错时依次换下一个。</span>
          </div>
        </div>
        <div class="card-body stack" style="gap: 14px">
          <input v-if="modelProfiles.length > 5" v-model="profileFilter" class="input provider-filter" type="search" placeholder="按名称、地址、模型或分组筛选" aria-label="筛选模型提供商" />
          <LoadingSkeleton v-if="loading && !profileSet" kind="providers" label="正在加载提供商" />
          <div v-for="section in groupedProfiles" :key="section.group" class="stack" style="gap: 6px">
            <div class="group-header">
              <span>{{ groupLabel(section.group) }}</span>
              <span class="muted" style="font-size: 12px">
                {{ section.items.length }} 个提供商 · {{ sectionModelCount(section.items) }} 个模型<template v-if="section.items.length > 1"> · 顺序即降级优先级</template>
              </span>
            </div>
            <div class="row-list">
            <div
              v-for="profile in section.items"
              :key="profile.id ?? profile.name ?? profile.model"
              class="row-item"
              :class="{ selected: editingID === profile.id }"
            >
              <div class="row-main">
                <div class="row-title">
                  {{ profile.name || profile.model }}
                  <span v-if="profile.chatgpt_plan" class="badge accent">订阅 · {{ profile.model }}</span>
                  <span v-if="profile.speech_params?.tts" class="badge accent">语音合成</span>
                  <span v-if="profile.speech_params?.stt" class="badge accent">语音识别</span>
                </div>
                <div class="row-sub">
                  {{ providerLabel(profile.provider, profile.api_style) }} · {{ profileAddress(profile) }} · {{ profileModelCount(profile) }} 个模型
                  <template v-if="profile.auto_sync_models"> · <span :title="modelSyncTitle(profile)">自动同步</span></template>
                  <template v-if="profile.description"> · {{ profile.description }}</template>
                </div>
                <div class="row-sub provider-usage" :class="{ unused: !profile.role_bindings?.length }">{{ usageSummary(profile) }}</div>
              </div>
              <div class="row-actions">
                <span v-if="!profileFilter.trim()" class="cluster" style="gap: 2px" title="组内顺序即失败降级优先级">
                  <button class="btn small ghost icon-only" type="button" :aria-label="`上移 ${profile.name || profile.model}`" :disabled="busy || !canMove(profile, -1)" @click="move(profile, -1)">
                    <ChevronUp :size="13" aria-hidden="true" />
                  </button>
                  <button class="btn small ghost icon-only" type="button" :aria-label="`下移 ${profile.name || profile.model}`" :disabled="busy || !canMove(profile, 1)" @click="move(profile, 1)">
                    <ChevronDown :size="13" aria-hidden="true" />
                  </button>
                </span>
                <button
                  class="btn small ghost"
                  type="button"
                  v-if="!profile.chatgpt_plan"
                  :disabled="busy || refreshingModelsID === profile.id"
                  title="从上游刷新模型列表：新模型加进来，已有的不删"
                  :aria-label="`刷新提供商 ${profile.name || profile.model} 的模型列表`"
                  @click="refreshModels(profile)"
                >
                  <RefreshCw :size="13" aria-hidden="true" :class="{ spin: refreshingModelsID === profile.id }" />
                </button>
                <button class="btn small ghost" type="button" title="测试这套配置" :aria-label="`测试提供商 ${profile.name || profile.model}`" @click="openTest(profile)">
                  <FlaskConical :size="13" aria-hidden="true" />
                </button>
                <button class="btn small ghost" type="button" :aria-label="`编辑提供商 ${profile.name || profile.model}`" @click="profile.chatgpt_plan ? openPlanProvider() : startEdit(profile)">
                  <Pencil :size="13" aria-hidden="true" />
                </button>
                <button class="btn small ghost" type="button" v-if="!profile.chatgpt_plan" :disabled="busy" title="克隆" :aria-label="`克隆提供商 ${profile.name || profile.model}`" @click="clone(profile)">
                  <Copy :size="13" aria-hidden="true" />
                </button>
                <button
                  class="btn small ghost danger"
                  type="button"
                  :disabled="busy || profiles.length <= 1"
                  title="删除"
                  :aria-label="`删除提供商 ${profile.name || profile.model}`"
                  @click="remove(profile)"
                >
                  <Trash2 :size="13" aria-hidden="true" />
                </button>
              </div>
            </div>
            </div>
          </div>
          <EmptyState v-if="!loading && loadError && !profileSet" title="暂时无法加载提供商" :hint="loadError">
            <button class="btn" type="button" @click="reload().catch(() => undefined)"><RefreshCw :size="15" aria-hidden="true" />重试</button>
          </EmptyState>
          <EmptyState v-else-if="!loading && modelProfiles.length === 0" title="还没有模型提供商" hint="点击「新建模型提供商」开始" />
          <p v-else-if="profileFilter.trim() && groupedProfiles.length === 0" class="muted">没有匹配「{{ profileFilter.trim() }}」的提供商。</p>
        </div>
      </section>
    </div>

    <div v-show="providerTab === 'voice'" id="provider-panel-voice" role="tabpanel" aria-labelledby="provider-tab-voice" class="stack">
      <LocalVoiceEnginePanel @changed="reload().catch(() => undefined)" />
      <section class="card provider-list-card">
        <div class="card-header">
          <div>
            <h2>语音提供商</h2>
            <span class="card-sub">在机器人页「模型」里选用。</span>
          </div>
        </div>
        <div class="card-body stack" style="gap: 14px">
          <LoadingSkeleton v-if="loading && !profileSet" kind="providers" label="正在加载语音提供商" />
          <div v-for="section in voiceSections" :key="section.role" class="stack" style="gap: 6px">
            <div class="group-header">
              <span>{{ section.label }}</span>
              <span class="muted" style="font-size: 12px">{{ section.hint }}</span>
            </div>
            <div class="row-list">
              <div v-for="profile in section.items" :key="profile.id" class="row-item" :class="{ selected: editingID === profile.id }">
                <div class="row-main">
                  <div class="row-title">
                    {{ profile.name || profile.model }}
                    </div>
                  <div class="row-sub">{{ voiceSummary(profile, section.role) }}</div>
                  <div class="row-sub provider-usage" :class="{ unused: !voiceBindings(profile, section.role).length }">{{ voiceUsageSummary(profile, section.role) }}</div>
                </div>
                <div class="row-actions">
                  <button class="btn small ghost" type="button" :aria-label="`编辑语音提供商 ${profile.name || profile.model}`" @click="startEdit(profile, 'voice')">
                    <Pencil :size="13" aria-hidden="true" />
                  </button>
                  <button v-if="voiceGroups.has(groupOf(profile))" class="btn small ghost danger" type="button" :disabled="busy || profiles.length <= 1" title="删除" :aria-label="`删除语音提供商 ${profile.name || profile.model}`" @click="remove(profile)">
                    <Trash2 :size="13" aria-hidden="true" />
                  </button>
                </div>
              </div>
              <!-- 内置服务不用建提供商，直接排在对应那一节里，在机器人页「模型」里就能选。 -->
              <div v-for="item in builtinVoiceServices.filter((builtin) => builtin.role === section.role)" :key="item.label" class="row-item">
                <div class="row-main">
                  <div class="row-title">{{ item.label }} <span class="badge">内置</span></div>
                  <div class="row-sub">{{ item.hint }}</div>
                </div>
              </div>
              <p v-if="section.items.length === 0 && !builtinVoiceServices.some((builtin) => builtin.role === section.role)" class="muted provider-section-empty">{{ section.empty }}</p>
            </div>
          </div>
        </div>
      </section>
    </div>

    <div v-show="providerTab === 'video'" id="provider-panel-video" role="tabpanel" aria-labelledby="provider-tab-video" class="stack">
      <section class="card provider-list-card">
        <div class="card-header">
          <div>
            <h2>视频提供商</h2>
            <span class="card-sub">在机器人页「模型 → 视频生成」里选用。</span>
          </div>
        </div>
        <div class="card-body stack" style="gap: 6px">
          <LoadingSkeleton v-if="loading && !profileSet" kind="providers" label="正在加载视频提供商" />
          <div class="row-list">
            <div v-for="profile in videoProfiles" :key="profile.id" class="row-item" :class="{ selected: editingID === profile.id }">
              <div class="row-main">
                <div class="row-title">{{ profile.name || profile.model }}</div>
                <div class="row-sub">{{ videoSummary(profile) }}</div>
                <div class="row-sub provider-usage" :class="{ unused: !videoBindings(profile).length }">{{ videoUsageSummary(profile) }}</div>
              </div>
              <div class="row-actions">
                <button class="btn small ghost" type="button" :aria-label="`编辑视频提供商 ${profile.name || profile.model}`" @click="startEdit(profile, 'video')">
                  <Pencil :size="13" aria-hidden="true" />
                </button>
                <button v-if="groupOf(profile) === videoGroup" class="btn small ghost danger" type="button" :disabled="busy || profiles.length <= 1" title="删除" :aria-label="`删除视频提供商 ${profile.name || profile.model}`" @click="remove(profile)">
                  <Trash2 :size="13" aria-hidden="true" />
                </button>
              </div>
            </div>
            <p v-if="profileSet && videoProfiles.length === 0" class="muted provider-section-empty">还没有视频提供商，可灵、Vidu、Seedance、海螺等都能直连。</p>
          </div>
        </div>
      </section>
    </div>

    <div v-if="providerTab === 'search'" id="provider-panel-search" role="tabpanel" aria-labelledby="provider-tab-search" class="stack">
      <SearchProviderManager ref="searchManager" :key="searchProvidersVersion" hide-create />
    </div>

    <!-- 一键刷新模型列表：先列出上游新出的模型，确认才加进列表，取消什么都不改 -->
    <Modal v-if="planOpen" title="ChatGPT OAuth" @close="planOpen = false">
      <ChatGPTPlanPanel v-model="planModel" provider />
    </Modal>
    <Modal v-if="refreshResult" :title="`刷新模型列表 · ${refreshResult.name}`" @close="refreshResult = null">
      <div class="stack" style="gap: 10px">
        <template v-if="refreshResult.added.length > 0">
          <p style="margin: 0">上游新出了 {{ refreshResult.added.length }} 个模型，确认后加进列表并启用：</p>
          <ul class="refresh-added-models">
            <li v-for="model in refreshResult.added" :key="model.id">
              <span class="mono">{{ model.id }}</span>
              <span class="muted">{{ modelCapabilitySummary(model) }}</span>
            </li>
          </ul>
        </template>
        <p v-else style="margin: 0">上游没有新模型，列表已是最新（共 {{ refreshResult.total }} 个模型）。</p>
        <p class="hint" style="margin: 0">已有的模型不会删除。要清理上游下架的模型，进编辑页点「同步模型列表」。</p>
      </div>
      <template #footer>
        <template v-if="refreshResult.added.length > 0">
          <button class="btn" type="button" :disabled="refreshApplying" @click="refreshResult = null">取消</button>
          <button class="btn primary" type="button" :disabled="refreshApplying" @click="applyRefreshedModels">
            {{ refreshApplying ? "添加中…" : `确认添加 ${refreshResult.added.length} 个` }}
          </button>
        </template>
        <button v-else class="btn primary" type="button" @click="refreshResult = null">知道了</button>
      </template>
    </Modal>

    <!-- 单配置连通测试弹窗 -->
    <Modal v-if="testTarget" :title="`测试 · ${testTarget.name || testTarget.model}`" @close="testTarget = null">
      <div class="stack" style="gap: 10px">
        <p class="muted" style="margin: 0; font-size: 12.5px">
          {{ providerLabel(testTarget.provider, testTarget.api_style) }} · {{ groupLabel(groupOf(testTarget)) }}
        </p>
        <!-- 一套配置底下往往挂着十几个模型，能不能连通是逐个模型的事：中转站
             常见的情况就是大部分模型通、个别模型 404。只测一个说明不了别的。 -->
        <div class="field">
          <label for="llm-test-model">测试模型</label>
          <AppSelect
            v-if="testModelOptions.length > 1"
            id="llm-test-model"
            v-model="testModel"
            :options="testModelOptions"
          />
          <input
            v-else
            id="llm-test-model"
            class="input"
            :value="testModel"
            placeholder="（未指定，按服务商默认模型测）"
            disabled
          />
          <span v-if="testModelOptions.length <= 1" class="hint">
            这套配置只有一个模型；到「模型列表」里同步或手动添加后可以逐个测。
          </span>
        </div>
        <div class="field">
          <label id="llm-test-kind-label">测试方式</label>
          <div class="segmented" role="radiogroup" aria-labelledby="llm-test-kind-label">
            <button
              v-for="option in testKindOptions"
              :key="option.id"
              type="button"
              role="radio"
              :class="{ active: testKind === option.id }"
              :aria-checked="testKind === option.id"
              :disabled="busy"
              @click="testKindChoice = option.id"
            >
              {{ option.label }}
            </button>
          </div>
          <span class="hint">默认按模型标注的能力自动选；能力没标或标错时手动切换。</span>
        </div>
        <textarea
          v-model="testMessage"
          class="textarea"
          rows="3"
          :placeholder="isImageTest ? '描述要生成的测试图片…' : '输入一句话测试连通…'"
        ></textarea>
        <p v-if="testKind === 'vision'" class="muted" style="margin: 0; font-size: 12px">会附一张白底红色圆形的测试图；答得出颜色和形状才说明图片真的传进去了。</p>
        <button class="btn primary" type="button" :disabled="busy || !testMessage.trim()" @click="runTest">
          <ImageIcon v-if="isImageTest" :size="15" aria-hidden="true" />
          <Play v-else :size="15" aria-hidden="true" />
          {{ busy ? (isImageTest ? "生成中…" : "请求中…") : (isImageTest ? "生成测试图片" : "发送测试") }}
        </button>
        <div v-if="testImages.length > 0" class="llm-test-images" aria-live="polite">
          <img
            v-for="(image, index) in testImages"
            :key="`${index}-${image.slice(0, 48)}`"
            :src="image"
            :alt="`生图测试结果 ${index + 1}`"
          />
        </div>
        <div v-if="testReply" class="event-reply" style="margin: 0">{{ testReply }}</div>
        <pre v-if="testError" class="operation-error mono llm-test-error" aria-live="assertive">{{ testError }}</pre>
        <p v-if="testUsage" class="muted" style="font-size: 12px; margin: 0">{{ testUsage }}</p>
      </div>
    </Modal>

    <!-- 编辑弹窗 -->
    <Modal v-if="editorOpen" :title="editorTitle" wide @close="closeEditor">
      <div class="provider-editor">
        <section class="provider-editor-section" style="order: 0">
          <h3 class="provider-editor-title">连接</h3>
          <div class="form-grid">
            <div v-if="videoOnly" class="field">
              <label for="llm-video-service">视频服务</label>
              <AppSelect id="llm-video-service" :model-value="videoServiceKey" :options="videoServiceOptions" @update:model-value="applyVideoService" />
              <span v-if="currentVideoServiceHint" class="hint">{{ currentVideoServiceHint }}</span>
            </div>
            <div v-if="voiceOnly" class="field">
              <label for="llm-voice-service">语音服务</label>
              <AppSelect id="llm-voice-service" :model-value="voiceService" :options="voiceServiceOptions" @update:model-value="applyVoiceService" />
              <span v-if="currentVoiceService?.hint" class="hint">{{ currentVoiceService.hint }}</span>
            </div>
            <div v-if="voiceUsageEditable" class="field">
              <label for="llm-voice-usage">用途</label>
              <AppSelect id="llm-voice-usage" :model-value="voiceUsage" :options="voiceUsageOptions" placeholder="未设置，沿用机器人页的旧参数" @update:model-value="setVoiceUsage" />
            </div>
            <div class="field">
              <label for="llm-name">名称</label>
              <input id="llm-name" v-model="form.name" class="input" :placeholder="videoOnly ? '例如 可灵' : voiceOnly ? '例如 MiniMax 语音' : '例如 主力 · GPT'" />
            </div>
            <div v-if="!mediaOnly" class="field">
              <label for="llm-channel-group">渠道分组（可选）</label>
              <input id="llm-channel-group" v-model="form.group" class="input" placeholder="例如 主力、备用" />
              <span class="hint">分组相同的提供商互为备用，一个出错自动换下一个。</span>
            </div>
            <div v-if="!mediaOnly" class="field">
              <label for="llm-provider-kind">接入类型</label>
              <AppSelect
                id="llm-provider-kind"
                :model-value="form.provider"
                :options="providerKindOptions"
                @update:model-value="applyProviderKind"
              />
              <span class="hint">{{ currentProviderKind.hint }}。</span>
            </div>
            <div v-if="!mediaOnly" class="field">
              <label for="llm-service">服务平台</label>
              <AppSelect
                id="llm-service"
                :model-value="selectedService"
                :options="serviceOptions"
                @update:model-value="applyServicePreset"
              />
            </div>
            <div class="field wide">
              <label for="llm-baseurl">API 地址</label>
              <input
                id="llm-baseurl"
                v-model="baseURLInput"
                class="input mono"
                :class="{ invalid: invalidField === 'base_url' }"
                :aria-invalid="invalidField === 'base_url'"
                :placeholder="defaultBaseURL || '填写服务根地址'"
                @input="clearInvalid('base_url')"
                @blur="restoreBaseURL"
              />
              <span class="hint">
                <template v-if="!mediaOnly">{{ selectedPreset?.hint }}。</template>
                <template v-if="defaultBaseURL">清空后恢复该服务的默认地址。</template>
                <template v-else-if="voiceOnly && voiceService === 'azure'">留空按区域使用官方地址。</template>
                <template v-else>填写完整的接口地址，包括服务要求的 /v1 等路径。</template>
              </span>
            </div>
            <div class="field wide">
              <label for="llm-apikey">API Key</label>
              <div class="input-group">
                <input
                  id="llm-apikey"
                  v-model="form.api_key"
                  class="input"
                  :class="{ invalid: invalidField === 'api_key', 'input-secret-masked': !showKey }"
                  :aria-invalid="invalidField === 'api_key'"
                  type="text"
                  v-bind="SECRET_INPUT_ATTRS"
                  :placeholder="apiKeyPlaceholder"
                  @input="clearInvalid('api_key')"
                />
                <button class="btn icon-only" type="button" :aria-label="showKey ? '隐藏 Key' : '显示 Key'" @click="showKey = !showKey">
                  <EyeOff v-if="showKey" :size="14" aria-hidden="true" />
                  <Eye v-else :size="14" aria-hidden="true" />
                </button>
              </div>
              <span v-if="voiceOnly && currentVoiceService?.local" class="hint">本机服务填任意值即可。</span>
            </div>
            <div v-if="mediaOnly && modelOptions.length <= 1" class="field wide">
              <label for="llm-voice-model">模型 ID</label>
              <input id="llm-voice-model" v-model="voiceModel" class="input mono" :placeholder="videoOnly ? (videoService === '' ? 'sora-2' : '按服务文档填写，如 kling-v2-6、viduq3、ray-3.2') : voiceService === 'openai' ? 'tts-1、gpt-4o-mini-tts、FunAudioLLM/SenseVoiceSmall' : '按服务文档填写'" />
              <span class="hint">没有模型概念的服务填服务名即可。</span>
            </div>
          </div>
        </section>
        <!-- 语音、视频参数只在语音和视频标签里编辑；模型提供商的编辑框不列这一节。
             用哪几项由「用途」决定，不再一项项开关。 -->
        <section v-if="(editorMode !== 'model' || mediaOnly) && editorParamRoles.some((role) => speechFieldsFor(role.key).length)" class="provider-editor-section" style="order: 1">
          <h3 class="provider-editor-title">{{ videoOnly ? "视频参数" : "语音参数" }}</h3>
          <template v-for="role in editorParamRoles" :key="role.key">
            <h4 v-if="editorParamRoles.length > 1 && speechFieldsFor(role.key).length" class="provider-editor-subtitle">{{ role.label }}</h4>
            <div class="form-grid">
              <label v-for="field in speechFieldsFor(role.key)" :key="field.key" class="field" :class="{ wide: field.multiline }">
                <span>{{ field.label }}</span>
                <AppSelect v-if="field.options" :model-value="form.speech_params[role.key]?.[field.key] ?? ''" :options="field.options" :placeholder="field.placeholder" @update:model-value="value => setProviderSpeechParam(role.key, field.key, value)" />
                <textarea v-else-if="field.multiline" class="input" rows="3" :value="form.speech_params[role.key]?.[field.key] ?? ''" :placeholder="field.placeholder" @change="event => setProviderSpeechParam(role.key, field.key, (event.target as HTMLTextAreaElement).value)" />
                <input v-else class="input" :value="form.speech_params[role.key]?.[field.key] ?? ''" :placeholder="field.placeholder" @change="event => setProviderSpeechParam(role.key, field.key, (event.target as HTMLInputElement).value)" />
                <span v-if="field.hint" class="hint">{{ field.hint }}</span>
                <span v-if="speechWarningFor(role.key, field.key)" class="hint warn-text">{{ speechWarningFor(role.key, field.key) }}</span>
              </label>
            </div>
          </template>
        </section>
        <section v-if="!mediaOnly || modelOptions.length > 1" class="provider-editor-section" style="order: 2">
          <h3 class="provider-editor-title">模型</h3>
          <div class="form-grid">
            <div class="field wide model-config-field">
              <div class="model-sync-row">
                <div class="model-sync-copy">
                  <span class="model-sync-title">模型列表</span>
                  <span v-if="modelOptions.length > 0" class="hint">{{ modelOptions.length }} 个模型，勾选启用。</span>
                  <span v-else class="hint">同步或手动添加模型 ID。</span>
                </div>
                <span class="cluster" style="gap: 8px">
                  <button
                    v-if="modelOptions.length > 0"
                    class="btn ghost"
                    type="button"
                    :disabled="modelsLoading || modelMetadataEditing"
                    title="移除全部模型，然后手动补上要留的那几个"
                    @click="clearModels"
                  >
                    <Trash2 :size="14" aria-hidden="true" />
                    清空
                  </button>
                  <button class="btn" type="button" :disabled="modelsLoading || modelMetadataEditing" @click="loadModels(false)">
                    <RefreshCw :size="14" aria-hidden="true" />
                    {{ modelsLoading ? "同步中…" : "同步模型列表" }}
                  </button>
                </span>
              </div>
              <label class="switch">
                <input v-model="form.auto_sync_models" type="checkbox" />
                <span class="track" aria-hidden="true"></span>
                <span class="switch-label">自动同步模型</span>
              </label>
              <span v-if="form.auto_sync_models" class="hint">每 6 小时自动加入上游新模型，不删已有模型。</span>
              <ModelCatalogEditor
                v-model="modelOptions"
                :disabled="modelsLoading || busy"
                :provider-window="optionalTokenInput(form.context_window_tokens)"
                :provider="form.provider === 'openai_compatible' ? (form.api_style === 'chat_completions' ? 'openai_chat' : 'openai_responses') : form.provider"
                @editing-change="modelMetadataEditing = $event"
                @test="openTest(formToPayload(), $event)"
              />
            </div>
            <div v-if="!mediaOnly" class="field">
              <label for="llm-window">统一上下文窗口（可选）</label>
              <input id="llm-window" v-model="form.context_window_tokens" class="input" inputmode="numeric" placeholder="使用每个模型的设置" />
              <span class="hint">
                {{ effectiveContextHint }}
                <template v-if="contextWindowBindings.length > 0">在用这套配置的用途：</template>
              </span>
              <ul v-if="contextWindowBindings.length > 0" class="hint context-binding-list">
                <li v-for="line in contextWindowBindings" :key="line">{{ line }}</li>
              </ul>
            </div>
          </div>
        </section>
        <section class="provider-editor-section" style="order: 4">
          <h3 class="provider-editor-title">高级设置</h3>
          <div class="form-grid">
            <div v-if="supportsOpenAIOptions" class="field wide">
              <label for="llm-header-name-0">自定义请求头（可选）</label>
              <div class="target-list" style="margin-top: 0">
                <div v-for="(row, index) in headerRows" :key="row.key" class="header-row">
                  <input
                    :id="`llm-header-name-${index}`"
                    v-model="row.name"
                    class="input"
                    autocomplete="off"
                    spellcheck="false"
                    :readonly="row.configured"
                    :title="row.name"
                    placeholder="请求头名，如 X-Session-Affinity"
                  />
                  <input
                    v-model="row.value"
                    class="input"
                    autocomplete="off"
                    spellcheck="false"
                    :placeholder="row.configured ? '已保存，留空则沿用' : '值'"
                  />
                  <button
                    class="btn icon-only ghost danger"
                    type="button"
                    :title="row.name ? `删除请求头 ${row.name}` : '清空这一行'"
                    :aria-label="row.name ? `删除请求头 ${row.name}` : '清空这一行'"
                    @click="removeHeader(index)"
                  >
                    <Trash2 :size="14" aria-hidden="true" />
                  </button>
                </div>
                <button class="btn small ghost header-add" type="button" @click="addHeader"><Plus :size="14" aria-hidden="true" />添加请求头</button>
              </div>
              <span class="hint">
                每次请求都会带上这些请求头，同名的会替换默认值。已保存的值不显示，留空保持不变。
              </span>
            </div>
            <div v-if="supportsOpenAIOptions" class="field wide">
              <label for="llm-ua">User-Agent</label>
              <input
                id="llm-ua"
                v-model="form.user_agent"
                class="input mono"
                autocomplete="off"
                spellcheck="false"
                placeholder="使用服务端默认值"
                @blur="fillDefaultUserAgent"
              />
              <span class="hint">
                清空后恢复默认值。网关只认特定客户端时再改。
              </span>
            </div>
            <div class="field">
              <label for="llm-max-concurrency">最大并发请求</label>
              <input id="llm-max-concurrency" v-model="form.max_concurrency" class="input" type="number" min="0" max="10000" step="1" />
              <span class="hint">同时最多发几个请求，0 为不限；用这套配置的机器人一起排队。</span>
            </div>
            <div class="field">
              <label for="llm-max-rps">每秒请求上限（RPS）</label>
              <input id="llm-max-rps" v-model="form.max_rps" class="input" type="number" min="0" max="10000" step="0.001" />
              <span class="hint">每秒最多发几个请求，0 为不限，可填小数（最小 0.001）。</span>
            </div>
          </div>
        </section>
        <!-- 备注不影响调用，放在编辑框最下面。 -->
        <section class="provider-editor-section" style="order: 5">
          <div class="form-grid">
            <div class="field wide">
              <label for="llm-desc">备注（可选）</label>
              <input id="llm-desc" v-model="form.description" class="input" placeholder="这套配置的用途" />
            </div>
          </div>
        </section>
      </div>
      <template #footer>
        <button class="btn ghost" type="button" @click="closeEditor">取消</button>
        <button class="btn primary" type="button" :disabled="busy || modelsLoading || modelMetadataEditing" @click="save">
          <Save :size="15" aria-hidden="true" />
          保存
        </button>
      </template>
    </Modal>
  </div>
</template>

<script setup lang="ts">
import { useConfigurationRefresh } from "../lib/configuration-sync";
import { computed, onActivated, onMounted, ref, watch } from "vue";
import { viewPath, viewQuery } from "../router";
import SearchProviderManager from "../components/SearchProviderManager.vue";
import LocalVoiceEnginePanel from "../components/LocalVoiceEnginePanel.vue";
import ModelCatalogEditor from "../components/ModelCatalogEditor.vue";
import { modelCapabilitySummary, syncModelMetadata } from "../lib/model-metadata";
import { SECRET_INPUT_ATTRS } from "../lib/secret-input";
import LoadingSkeleton from "../components/LoadingSkeleton.vue";
import { AudioLines, Boxes, ChevronDown, ChevronUp, Clapperboard, Copy, Download, Eye, EyeOff, FlaskConical, Globe, Image as ImageIcon, Pencil, Play, Plus, RefreshCw, Save, Trash2, Upload } from "@lucide/vue";
import {
  cloneConfigProfile,
  refreshConfigProfileModels,
  deleteConfigProfile,
  exportConfig,
  exportSearchProviders,
  importSearchProviders,
  type SearchProviderWithKey,
  reorderConfigProfiles,
  getConfig,
  importConfigProfiles,
  listLLMModels,
  saveConfig,
  testLLM,
  testLLMImage,
  type LLMConfig,
  type LLMModelInfo,
  type Provider
} from "../api";
import { askConfirm } from "../lib/confirm";
import { toastError, toastSuccess } from "../lib/toast";
import ChatGPTPlanPanel from "../components/ChatGPTPlanPanel.vue";
import Modal from "../components/Modal.vue";
import { resolveSpeechAPI, speechAPILabel, speechParamWarning, speechServiceFields, speechServices, updateSpeechParam, videoAPIOptions, videoServiceBaseURLs } from "../lib/speech-params";
import AppSwitch from "../components/AppSwitch.vue";
import AppSelect from "../components/AppSelect.vue";
import type { AppSelectOption } from "../components/AppSelect.vue";
import EmptyState from "../components/EmptyState.vue";
import { describeLLMTestError, modelTestKind, randomTestModel, testModelIDs, visionTestMessage, type LLMTestKind } from "../lib/llm-test";
import {
  defaultPresetForProvider,
  detectLLMService,
  llmErrorField,
  llmProviderKinds,
  apiStyleForProvider,
  isOpenAIProvider,
  llmServicePresets,
  normalizeOpenAIProvider,
  presetsForProvider,
  type LLMErrorField
} from "../lib/llm-presets";

// 按能力分标签，参照 Open WebUI、LobeChat 把语音、搜索从模型里拆出来；?section= 记住当前标签，
// 机器人页的「管理搜索提供商」等入口靠它直达。
type ProviderTab = "model" | "voice" | "video" | "search";
const providerTabKeys: ProviderTab[] = ["model", "voice", "video", "search"];
function tabFromQuery(): ProviderTab | null {
  const section = viewQuery().get("section") as ProviderTab | null;
  return section && providerTabKeys.includes(section) ? section : null;
}
const providerTab = ref<ProviderTab>(tabFromQuery() ?? "model");
onActivated(() => { const tab = tabFromQuery(); if (tab) providerTab.value = tab; });
function selectTab(tab: ProviderTab): void {
  providerTab.value = tab;
  const query = viewQuery();
  if (tab === "model") query.delete("section");
  else query.set("section", tab);
  window.history.replaceState(null, "", viewPath("provider", query));
}
// 三个标签的「新建」统一放在页头导入右边，按当前标签新建对应的提供商。
const searchManager = ref<InstanceType<typeof SearchProviderManager> | null>(null);
const createLabel = computed(() => ({ model: "新建模型提供商", voice: "新建语音提供商", video: "新建视频提供商", search: "新建搜索提供商" })[providerTab.value]);
function createForTab(): void {
  if (providerTab.value === "search") searchManager.value?.startCreate();
  else startCreate(providerTab.value);
}
const providerTabs = computed(() => [
  { key: "model" as const, label: "模型", icon: Boxes, count: profileSet.value ? modelProfiles.value.length : null },
  { key: "voice" as const, label: "语音", icon: AudioLines, count: profileSet.value ? voiceProfileCount.value : null },
  { key: "video" as const, label: "视频", icon: Clapperboard, count: profileSet.value ? videoProfiles.value.length : null },
  { key: "search" as const, label: "搜索", icon: Globe, count: null }
]);

interface LLMFormState {
  speech_params: NonNullable<LLMConfig["speech_params"]>;
  max_concurrency: string;
  max_rps: string;
  name: string;
  provider: Provider;
  api_style: "responses" | "chat_completions" | "";
  group: string;
  model: string;
  base_url?: string;
  api_key: string;
  user_agent: string;
  description: string;
  context_window_tokens: string;
  auto_sync_models: boolean;
  /** default 表示跟随模型，保存时显式提交，好把之前设过的值清掉。 */
}

const emptyForm: LLMFormState = {
  speech_params: {},
  max_concurrency: "0",
  max_rps: "0",
  name: "",
  provider: "openai_responses",
  api_style: "responses",
  group: "default",
  model: "",
  api_key: "",
  user_agent: "",
  description: "",
  context_window_tokens: "",
  auto_sync_models: false,
};

const profileSet = ref<LLMConfig | null>(null);
const loading = ref(true);
const loadError = ref("");
const busy = ref(false);
const planOpen = ref(false);
const planModel = ref("");
function openPlanProvider(): void {
  planModel.value = profiles.value.find(p => p.chatgpt_plan)?.model ?? "";
  planOpen.value = true;
}
const editorOpen = ref(false);
const editingID = ref<string | undefined>(undefined);
const editingConfigured = ref(false);
const editingKeyPreview = ref("");
// 正在编辑的那份配置的服务端回显，只用来读「当前实际生效的窗口」这类只读字段。
const editingProfile = ref<LLMConfig | null>(null);
const showKey = ref(false);
const form = ref<LLMFormState>({ ...emptyForm });
const selectedService = ref("deepseek");
const modelOptions = ref<LLMModelInfo[]>([]);
// 请求头按「名字 + 值」逐行编辑，和正上方的模型列表用同一套范式。configured 记住
// 这一行是从服务端读回来的：它的值被脱敏成空串，留空表示沿用而不是改成空。
type HeaderRow = { key: number; name: string; value: string; configured: boolean };
const headerRows = ref<HeaderRow[]>([]);
let headerRowSeq = 0;
const modelMetadataEditing = ref(false);
const modelsLoading = ref(false);
// invalidField 记的是「这次失败该回去改哪一格」，由报错文本推出来（见 llmErrorField）。
const invalidField = ref<LLMErrorField>("");

// 一开始改那一格就把标红撤掉：红框是「这里要改」的提示，人动手了它就该让位，
// 一直挂着会变成「改完了还在报错」的错觉。
function clearInvalid(field: LLMErrorField): void {
  if (invalidField.value === field) {
    invalidField.value = "";
  }
}
const importInput = ref<HTMLInputElement | null>(null);
// 导入搜索提供商后递增，让搜索标签页重新加载列表。
const searchProvidersVersion = ref(0);

const testMessage = ref("");
const testTarget = ref<LLMConfig | null>(null);
const testModel = ref("");
const testReply = ref("");
const testUsage = ref("");
const testImages = ref<string[]>([]);
const testError = ref("");
// 测试方式跟着弹窗里选中的模型走：同一套配置下常常文字、看图、生图模型混在一起。
// 手动选过就用手动的；换了测试模型回到自动。
const testKindChoice = ref<LLMTestKind | "">("");
const testKindOptions: { id: LLMTestKind; label: string }[] = [
  { id: "text", label: "文字" },
  { id: "vision", label: "看图" },
  { id: "image", label: "生图" }
];
const testKind = computed<LLMTestKind>(() => testKindChoice.value || (testTarget.value ? modelTestKind(testTarget.value, testModel.value) : "text"));
watch(testModel, () => { testKindChoice.value = ""; });
const isImageTest = computed(() => testKind.value === "image");
// 换模型时，消息还是上一种测试的默认值就跟着换；用户自己改过的不动。
watch(testKind, (kind, previous) => {
  if (previous && testMessage.value.trim() === defaultTestMessage(previous)) testMessage.value = defaultTestMessage(kind);
});

// 测试用的模型候选＝这套配置存下来的模型列表。profile.model 单独并进去：
// 它可能是手填后没同步进列表的，漏掉的话原本能测的模型反而选不到了。
const testModelOptions = computed<AppSelectOption[]>(() => {
  const target = testTarget.value;
  if (!target) return [];
  const ids = testModelIDs(target);
  // 标签上点测试时可能点的是没启用的模型：候选里默认不列它，但要能选中。
  if (testModel.value && !ids.includes(testModel.value)) ids.unshift(testModel.value);
  return ids.map((id) => ({ value: id, label: id }));
});
const providerKindOptions = llmProviderKinds.map((kind) => ({
  value: kind.id,
  label: kind.label,
  hint: kind.hint
}));

const currentProviderKind = computed(() =>
  llmProviderKinds.find((kind) => kind.id === form.value.provider) ?? llmProviderKinds[0]
);

/** OpenAI 协议家族（Responses / Chat）支持自定义请求头、User-Agent 与 /v1 地址提示。 */
const supportsOpenAIOptions = computed(() => currentProviderKind.value.supportsOpenAIOptions);

/** 切换接入类型：在 OpenAI Responses 与 OpenAI Completions 之间互切时保留已填写地址和模型，其余按类型落到首个服务商。 */
function applyProviderKind(provider: string): void {
  const nextProvider = provider as Provider;
  if (isOpenAIProvider(form.value.provider) && isOpenAIProvider(nextProvider) && baseURLInput.value.trim() !== "") {
    form.value.base_url = baseURLInput.value;
    form.value.provider = nextProvider;
    form.value.api_style = apiStyleForProvider(nextProvider) ?? "";
    selectedService.value = detectLLMService(baseURLInput.value, nextProvider);
    invalidField.value = "";
    return;
  }
  const preset = defaultPresetForProvider(nextProvider);
  if (!preset) return;
  applyServicePreset(preset.id);
}

const serviceOptions = computed(() =>
  presetsForProvider(form.value.provider).map((preset) => ({
    value: preset.id,
    label: preset.label,
    hint: preset.hint
  }))
);
const selectedPreset = computed(() => llmServicePresets.find((preset) => preset.id === selectedService.value));
const apiKeyPlaceholder = computed(() => {
  if (!editingConfigured.value) return "粘贴 API Key";
  return editingKeyPreview.value ? `已保存 ${editingKeyPreview.value}，留空则沿用` : "留空表示沿用已保存的 Key";
});

function applyServicePreset(id: string): void {
  const preset = llmServicePresets.find((item) => item.id === id);
  if (!preset) return;
  selectedService.value = id;
  form.value.provider = preset.provider;
  form.value.api_style = preset.apiStyle;
  form.value.base_url = preset.baseURL;
  form.value.model = preset.model;
  modelOptions.value = preset.model ? [{ id: preset.model }] : [];
  invalidField.value = "";
}

const profiles = computed<LLMConfig[]>(() => profileSet.value?.profiles ?? []);
const defaultUserAgent = computed(() => profileSet.value?.default_user_agent ?? "");

function fillDefaultUserAgent(): void {
  if (editorOpen.value && supportsOpenAIOptions.value && !form.value.user_agent.trim()) {
    form.value.user_agent = defaultUserAgent.value;
  }
}

// 新建弹窗可能先于配置加载完成。只在打开、切换协议或默认值到达时补空，避免打断输入。
watch([editorOpen, supportsOpenAIOptions, defaultUserAgent], fillDefaultUserAgent);

function providerLabel(provider: Provider, apiStyle?: LLMConfig["api_style"]): string {
  const normalized = normalizeOpenAIProvider(provider, apiStyle);
  const labels: Record<Provider, string> = {
    openai_responses: "OpenAI Responses",
    openai_chat: "OpenAI Completions",
    openai_compatible: "OpenAI 兼容",
    gemini: "Gemini",
    anthropic: "Anthropic",
    typesafe: "TypeSafe 判断模型"
  };
  return labels[normalized];
}

async function reload(): Promise<void> {
  loading.value = true;
  loadError.value = "";
  try {
    profileSet.value = await getConfig();
  } catch (error) {
    loadError.value = error instanceof Error ? error.message : "加载配置失败";
    throw error;
  } finally {
    loading.value = false;
  }
}

// editorMode 只决定编辑框的标题和分区顺序：从语音标签进来时语音服务排在模型列表前、默认展开。
type EditorMode = "model" | "voice" | "video";
const editorMode = ref<EditorMode>("model");
// 纯语音分组用不上对话那套预设：服务平台、接口模式和上下文窗口都只影响对话请求，藏起来少一层干扰。
const voiceOnly = computed(() => voiceGroups.has(form.value.group.trim()));
const videoOnly = computed(() => form.value.group.trim() === videoGroup);
// 纯语音、纯视频提供商都用不上对话那套预设：服务平台、接入类型、接口模式和上下文窗口都只影响对话请求。
const mediaOnly = computed(() => voiceOnly.value || videoOnly.value);
// 编辑框里列哪几项参数：视频提供商只有视频；语音提供商按「用途」，即 speech_params 里有哪几项。
const editorParamRoles = computed(() => speechRoles.filter((role) => videoOnly.value || editorMode.value === "video" ? role.key === "video" : role.key !== "video" && form.value.speech_params[role.key] !== undefined));
function speechFieldsFor(role: "tts" | "stt" | "video") {
  // 语音服务已经在连接一节选过，参数里不再重复列接口。
  return speechServiceFields(role, form.value.speech_params[role] ?? {}, form.value.base_url ?? "").filter((field) => !(mediaOnly.value && field.key === "api"));
}
function speechWarningFor(role: "tts" | "stt" | "video", key: string): string {
  if (role !== "tts") return "";
  const params = form.value.speech_params.tts ?? {};
  return speechParamWarning(resolveSpeechAPI(params.api, form.value.base_url), params, key);
}
const videoServiceOptions = videoAPIOptions.map((option) => ({ ...option, value: option.value || "sora" }));
// Sora 格式在参数里是空的 api；下拉框不收空值，用 "sora" 代替。
const videoService = computed(() => form.value.speech_params.video?.api ?? "");
const videoServiceKey = computed(() => videoService.value || "sora");
const currentVideoServiceHint = computed(() => videoAPIOptions.find((option) => option.value === videoService.value)?.hint ?? "");
function applyVideoService(value: string): void {
  const api = value === "sora" ? "" : value;
  const next = { ...(form.value.speech_params.video ?? {}) };
  if (api) next.api = api;
  else delete next.api;
  form.value.speech_params = { ...form.value.speech_params, video: next };
  const label = videoAPIOptions.find((option) => option.value === api)?.label ?? "";
  if (!form.value.name.trim() || videoAPIOptions.some((option) => option.label === form.value.name.trim())) form.value.name = label;
}
// 纯语音提供商先选服务，接口写进语音参数，不用再选接入类型。
const voiceServiceOptions = speechServices.map((service) => ({ value: service.value, label: service.label, hint: service.hint || undefined }));
const voiceService = computed(() => {
  const params = form.value.speech_params.tts ?? form.value.speech_params.stt ?? {};
  return resolveSpeechAPI(params.api, form.value.base_url);
});
const currentVoiceService = computed(() => speechServices.find((service) => service.value === voiceService.value));
// 未指定的地址随服务切换，保留空配置让后端按服务选择地址。编辑中的空串等失焦后再补。
const defaultBaseURL = computed(() => {
  if (videoOnly.value) return videoServiceBaseURLs[videoService.value] ?? "";
  if (voiceOnly.value) return currentVoiceService.value?.baseURL ?? "";
  return selectedPreset.value?.baseURL ?? "";
});
const baseURLInput = computed({
  get: () => form.value.base_url ?? defaultBaseURL.value,
  set: (value: string) => { form.value.base_url = value; }
});
function restoreBaseURL(): void {
  if (!baseURLInput.value.trim()) form.value.base_url = mediaOnly.value ? undefined : defaultBaseURL.value;
}
function applyVoiceService(value: string): void {
  const service = speechServices.find((item) => item.value === value);
  if (!service) return;
  const params = { ...form.value.speech_params };
  if (!params.tts && !params.stt) params.tts = {};
  if (params.tts) params.tts = { ...params.tts, api: value };
  // 识别只有几家支持；选了不支持识别的服务就把识别参数关掉，免得留着一个对不上的接口。
  if (params.stt) {
    if (service.stt) params.stt = { ...params.stt, api: value };
    else delete params.stt;
  }
  form.value.speech_params = params;
  if (!form.value.name.trim() || speechServices.some((item) => item.label === form.value.name.trim())) form.value.name = service.label;
}
// 纯语音提供商通常只有一个模型：直接给一个输入框，多了再回到完整的模型列表。
const voiceModel = computed({
  get: () => modelOptions.value[0]?.id ?? "",
  set: (value: string) => {
    const id = value.trim();
    modelOptions.value = id ? [{ ...(modelOptions.value[0] ?? {}), id }] : [];
    form.value.model = id;
  }
});
const editorTitle = computed(() => {
  const noun = { model: "模型提供商", voice: "语音提供商", video: "视频提供商" }[editorMode.value];
  return editingID.value ? `编辑${noun}` : `新建${noun}`;
});
function startCreate(mode: EditorMode = "model"): void {
  editorMode.value = mode;
  editingID.value = undefined;
  editingConfigured.value = false;
  editingKeyPreview.value = "";
  editingProfile.value = null;
  form.value = { ...emptyForm };
  if (mode === "model") applyServicePreset("deepseek");
  else {
    // 语音、视频按各自的服务取地址，不能沿用对话预设。
    modelOptions.value = [];
  }
  resetHeaderRows(undefined);
  modelMetadataEditing.value = false;
  invalidField.value = "";
  if (mode === "voice") {
    // 语音提供商多是自建或专门的语音服务：从自定义兼容接口起步，单独成组，
    // 免得落进默认分组被对话的失败降级轮到。
    form.value.group = speechGroup;
    form.value.speech_params = { tts: { api: "openai" } };
    form.value.name = "";
  }
  if (mode === "video") {
    // 视频提供商同理单独成组；默认 Sora 格式，换服务后参数跟着换。
    form.value.group = videoGroup;
    form.value.speech_params = { video: {} };
    form.value.name = "";
  }
  editorOpen.value = true;
}

// 分组名是用户自己起的；常见的几个用途分组给中文名，其余照原样显示。
const groupLabels: Record<string, string> = {
  default: "默认分组",
  vision: "视觉理解",
  intent: "意图识别",
  image: "图片生成",
  video: "视频生成",
  embedding: "向量嵌入（语义检索）",
  speech: "语音",
  tts: "语音合成",
  stt: "语音识别"
};

const groupOrder = ["default", "vision", "intent", "image", "video", "embedding", "speech", "tts", "stt"];

// 「语音」分组是在语音标签新建的纯语音提供商，模型标签不重复列；放在别的分组、
// 同时开了语音参数的配置两边都列，模型标签上用徽标标出来。
// 后端另有 tts、stt 两个分组（旧版 GPT-SoVITS 插件迁移、手填分组都会落在这里），
// 它们同样是纯语音提供商，归到语音标签对应的那一节，不再混进模型标签。
const speechGroup = "speech";
const voiceGroups = new Set([speechGroup, "tts", "stt"]);
const videoGroup = "video";
const profileFilter = ref("");
const modelProfiles = computed(() => profiles.value.filter((profile) => !voiceGroups.has(groupOf(profile)) && groupOf(profile) !== videoGroup));

// 这个配置在语音标签的哪一节：开了哪种语音参数就进哪节；tts、stt 分组没开参数时按分组归节，
// 语音按地址识别接口，不开参数也能用。
function profileServesVoice(profile: LLMConfig, role: SpeechRole): boolean {
  return profile.speech_params?.[role] !== undefined || groupOf(profile) === role;
}
const videoProfiles = computed(() => profiles.value.filter((profile) => profile.speech_params?.video !== undefined || groupOf(profile) === videoGroup));

function videoSummary(profile: LLMConfig): string {
  const params = profile.speech_params?.video;
  if (!params) return `${profileAddress(profile)} · 编辑后开启视频参数`;
  const api = videoAPIOptions.find((option) => option.value === (params.api ?? ""))?.label ?? params.api;
  const parts = [api, profile.base_url?.trim() ? profileAddress(profile) : "官方地址", `${profileModelCount(profile)} 个模型`];
  if (params.resolution || params.size) parts.push(params.resolution || params.size);
  return parts.join(" · ");
}

function videoBindings(profile: LLMConfig) {
  return (profile.role_bindings ?? []).filter((binding) => binding.role === "video");
}

function videoUsageSummary(profile: LLMConfig): string {
  const bots = [...new Set(videoBindings(profile).map((binding) => binding.bot_name || binding.bot_id || "未命名机器人"))];
  return bots.length ? `在用：${bots.join("、")}` : "还没有机器人选用";
}

function profileMatches(profile: LLMConfig, keyword: string): boolean {
  const haystack = [profile.name, profile.description, profile.base_url, profile.model, groupOf(profile), groupLabel(groupOf(profile)), ...(profile.models ?? []).map((model) => model.id)]
    .filter(Boolean)
    .join("\n")
    .toLowerCase();
  return haystack.includes(keyword);
}

// 配置列表按用途分节展示；已知用途按固定顺序排前，自定义分组跟在后面。
const groupedProfiles = computed<{ group: string; items: LLMConfig[] }[]>(() => {
  const keyword = profileFilter.value.trim().toLowerCase();
  const sections = new Map<string, LLMConfig[]>();
  for (const profile of modelProfiles.value) {
    if (keyword && !profileMatches(profile, keyword)) continue;
    const group = groupOf(profile);
    if (!sections.has(group)) {
      sections.set(group, []);
    }
    sections.get(group)!.push(profile);
  }
  const keys = [...sections.keys()].sort((a, b) => {
    const ia = groupOrder.indexOf(a);
    const ib = groupOrder.indexOf(b);
    return (ia < 0 ? 99 : ia) - (ib < 0 ? 99 : ib);
  });
  return keys.map((group) => ({ group, items: sections.get(group)! }));
});

type SpeechRole = "tts" | "stt";
const voiceSections = computed(() => {
  const sections: { role: SpeechRole | "pending"; label: string; hint: string; empty: string; items: LLMConfig[] }[] = [
    { role: "tts", label: "语音合成", hint: "把回复读成语音消息", empty: "还没有配置语音合成。", items: profiles.value.filter((profile) => profileServesVoice(profile, "tts")) },
    { role: "stt", label: "语音识别", hint: "把收到的语音转成文字", empty: "还没有配置语音识别。", items: profiles.value.filter((profile) => profileServesVoice(profile, "stt")) }
  ];
  const pending = profiles.value.filter((profile) => groupOf(profile) === speechGroup && !profile.speech_params?.tts && !profile.speech_params?.stt);
  if (pending.length > 0) sections.push({ role: "pending", label: "待配置", hint: "还没选用途，编辑后选语音合成或识别即可", empty: "", items: pending });
  return sections;
});
const voiceProfileCount = computed(() => profiles.value.filter((profile) => profile.speech_params?.tts || profile.speech_params?.stt || voiceGroups.has(groupOf(profile))).length);

const builtinVoiceServices = [
  { label: "本机 CosyVoice 2", role: "tts", hint: "由上方「本机引擎」托管，零样本克隆说话" },
  { label: "Edge 朗读", role: "tts", hint: "免费，不要 Key，不用建提供商；音色用 zh-CN-XiaoxiaoNeural 这类名字" },
  { label: "谷歌翻译朗读", role: "tts", hint: "免费，不要 Key，不用建提供商；只能选语言不能选音色" },
  { label: "本机 Whisper（whisper.cpp）", role: "stt", hint: "由上方「本机引擎」托管，按需下载模型档位" }
];

const speechRoleLabels: Record<string, string> = { tts: "语音合成", stt: "语音识别", video: "视频生成" };

function voiceSummary(profile: LLMConfig, role: SpeechRole | "pending"): string {
  if (role === "pending") return `${profileAddress(profile)} · 编辑后开启语音合成或语音识别参数`;
  const params = profile.speech_params?.[role] ?? {};
  const api = resolveSpeechAPI(params.api, profile.base_url);
  const parts = [speechAPILabel(role, api) + (params.api ? "" : "（按地址识别）"), profileAddress(profile)];
  if (params.voice) parts.push(`${api === "google_translate" ? "语言" : "音色"} ${params.voice}`);
  if (params.format) parts.push(params.format);
  if (role === "stt" && params.language) parts.push(`语言 ${params.language}`);
  return parts.join(" · ");
}

function voiceBindings(profile: LLMConfig, role: SpeechRole | "pending") {
  return (profile.role_bindings ?? []).filter((binding) => role === "pending" ? binding.role === "tts" || binding.role === "stt" : binding.role === role);
}

function voiceUsageSummary(profile: LLMConfig, role: SpeechRole | "pending"): string {
  const bots = [...new Set(voiceBindings(profile, role).map((binding) => binding.bot_name || binding.bot_id || "未命名机器人"))];
  return bots.length ? `在用：${bots.join("、")}` : "还没有机器人选用";
}

// usageSummary 汇总「谁在用这套配置」：按机器人归并，避免一台机器人绑了五个用途刷满一行。
function usageSummary(profile: LLMConfig): string {
  const bindings = profile.role_bindings ?? [];
  if (bindings.length === 0) return "还没有机器人选用";
  const byBot = new Map<string, string[]>();
  for (const binding of bindings) {
    const bot = binding.bot_name || binding.bot_id || "未命名机器人";
    const label = binding.role_label || speechRoleLabels[binding.role] || binding.role;
    const roles = byBot.get(bot) ?? [];
    if (!roles.includes(label)) roles.push(label);
    byBot.set(bot, roles);
  }
  return "在用：" + [...byBot.entries()].map(([bot, roles]) => `${bot}（${roles.join("、")}）`).join("；");
}

function profileAddress(profile: LLMConfig): string {
  const raw = profile.base_url?.trim();
  if (!raw) return "官方地址";
  try {
    return new URL(raw).host;
  } catch {
    return raw;
  }
}

function groupOf(profile: LLMConfig): string {
  return profile.group?.trim() || "default";
}


function groupLabel(group: string): string {
  return groupLabels[group] ?? group;
}

function profileModelCount(profile: LLMConfig): number {
  const ids = new Set((profile.models ?? []).map((model) => model.id).filter(Boolean));
  if (profile.model) ids.add(profile.model);
  return ids.size;
}

function modelSyncTitle(profile: LLMConfig): string {
  if (!profile.models_synced_at) return "每 6 小时按上游清单刷新，还没有同步过";
  return `每 6 小时按上游清单刷新，上次同步：${new Date(profile.models_synced_at).toLocaleString()}`;
}

function sectionModelCount(items: LLMConfig[]): number {
  const ids = new Set<string>();
  for (const profile of items) {
    for (const model of profile.models ?? []) ids.add(model.id);
    if (profile.model) ids.add(profile.model);
  }
  return ids.size;
}

function defaultTestMessage(kind: LLMTestKind): string {
  return kind === "image" ? "生成小猫" : kind === "vision" ? visionTestMessage : "hi";
}

// 同用途组内上下移动；组内顺序就是失败降级的优先级。
function sameGroupSiblings(profile: LLMConfig): LLMConfig[] {
  return profiles.value.filter((item) => groupOf(item) === groupOf(profile));
}

function canMove(profile: LLMConfig, delta: number): boolean {
  const siblings = sameGroupSiblings(profile);
  const index = siblings.findIndex((item) => item.id === profile.id);
  const target = index + delta;
  return index >= 0 && target >= 0 && target < siblings.length;
}

async function move(profile: LLMConfig, delta: number): Promise<void> {
  const siblings = sameGroupSiblings(profile);
  const index = siblings.findIndex((item) => item.id === profile.id);
  const target = index + delta;
  if (index < 0 || target < 0 || target >= siblings.length) {
    return;
  }
  // 在全量列表里交换两个同组条目的位置，然后按新顺序提交。
  const ids = profiles.value.map((item) => item.id ?? "");
  const from = ids.indexOf(profile.id ?? "");
  const to = ids.indexOf(siblings[target].id ?? "");
  [ids[from], ids[to]] = [ids[to], ids[from]];
  busy.value = true;
  try {
    profileSet.value = await reorderConfigProfiles(ids);
    toastSuccess("优先级已调整");
  } catch (error) {
    toastError(error instanceof Error ? error.message : "调整失败");
  } finally {
    busy.value = false;
  }
}

function startEdit(profile: LLMConfig, mode: EditorMode = "model"): void {
  editorMode.value = mode;
  editingID.value = profile.id;
  editingConfigured.value = Boolean(profile.api_key_configured);
  editingKeyPreview.value = profile.api_key_preview ?? "";
  editingProfile.value = profile;
  const normalizedProvider = normalizeOpenAIProvider(profile.provider, profile.api_style);
  form.value = {
    speech_params: Object.fromEntries(Object.entries(profile.speech_params ?? {}).map(([key, params]) => [key, { ...params }])),
    max_concurrency: String(profile.max_concurrency ?? 0),
    max_rps: String(profile.max_rps ?? 0),
    name: profile.name ?? "",
    provider: normalizedProvider,
    api_style: apiStyleForProvider(normalizedProvider) ?? "",
    group: profile.group === "default" ? "" : (profile.group ?? ""),
    model: profile.model,
    base_url: profile.base_url?.trim() || undefined,
    api_key: "",
    user_agent: profile.user_agent ?? "",
    description: profile.description ?? "",
    context_window_tokens: profile.context_window_tokens ? String(profile.context_window_tokens) : "",
    auto_sync_models: Boolean(profile.auto_sync_models),
  };
  selectedService.value = detectLLMService(profile.base_url, normalizedProvider);
  modelOptions.value = [...(profile.models ?? [])];
  resetHeaderRows(profile.headers);
  if (profile.model && !modelOptions.value.some(model => model.id === profile.model)) {
    modelOptions.value.push({ id: profile.model, custom: true });
  }
  modelMetadataEditing.value = false;
  invalidField.value = "";
  editorOpen.value = true;
}

// optionalTokenInput 把输入框翻译成「用户覆盖值」：留空是 0（自动），填了才是数字。
function optionalTokenInput(raw: string): number {
  const value = raw.trim();
  if (value === "" || Number.isNaN(Number(value))) {
    return 0;
  }
  return Number(value);
}



// 编辑器里这两个框留空是常态，所以要如实说明「留空时到底用多少、这个数哪来的」，
// 而不是把推断值预填进输入框冒充用户设置。
// 提供商统一覆盖优先，其次是所选模型的手动窗口；目录窗口只作参考。
const effectiveContextHint = computed(() => {
  const profile = editingProfile.value;
  const window = profile?.effective_context_window_tokens;
  if (profile?.context_window_source === "user" && window) {
    return `当前生效 ${window.toLocaleString("en-US")}，这套配置的所有模型都用它。`;
  }
  if (profile?.context_window_source === "model" && window) {
    return `当前默认模型手动设成了 ${window.toLocaleString("en-US")}，换模型时按那个模型的设置。`;
  }
  const fallback = window ? window.toLocaleString("en-US") : "内置兜底值";
  const reference = profile?.catalog_context_window_tokens
    ? `模型清单里 ${profile.model} 写的是 ${profile.catalog_context_window_tokens.toLocaleString("en-US")}，可以照着填。`
    : "";
  return `留空就按每个模型自己的设置，没设置的按 ${fallback} 算。${reference}`;
});

// 这套配置被哪些用途在用：改窗口会一起影响它们，所以列出来。
const contextWindowBindings = computed(() =>
  (editingProfile.value?.role_bindings ?? []).filter((binding) => !(binding.role in speechRoleLabels)).map((binding) => {
    const owner = binding.bot_name ? `${binding.role_label}（${binding.bot_name}）` : binding.role_label;
    return `${owner}：${binding.model}`;
  })
);

// resolvedDefaultModel 决定提交给后端的 model。
//
// 这一格以前是让人手填的「默认模型（可选）」，但它跟上面的模型列表表达的是同一
// 件事：机器人页的「模型分配」按用途挑模型，挑的就是列表里的项，这个字段只是
// 后端在没有任何分配时的兜底。让人再填一遍，只会填出一个不在列表里的值——那时
// 兜底指向一个这套配置里根本没有的模型。现在跟着列表走，选不出不一致的状态。
function resolvedDefaultModel(): string {
  const current = form.value.model.trim();
  if (current !== "" && modelOptions.value.some((model) => model.id === current && !model.disabled)) {
    return current;
  }
  return modelOptions.value.find(model => !model.disabled)?.id ?? modelOptions.value[0]?.id ?? current;
}

function blankHeaderRow(): HeaderRow {
  return { key: ++headerRowSeq, name: "", value: "", configured: false };
}

// 至少留一行空的可填：没有请求头时也不用先点「添加」。
function resetHeaderRows(headers: Record<string, string> | undefined): void {
  const rows = Object.keys(headers ?? {})
    .sort()
    .map((name) => ({ key: ++headerRowSeq, name, value: "", configured: true }));
  headerRows.value = rows.length > 0 ? rows : [blankHeaderRow()];
}

function addHeader(): void {
  headerRows.value = [...headerRows.value, blankHeaderRow()];
}

// 每行右边都是删除；删的是最后一行时换成空行，也就是清空。
function removeHeader(index: number): void {
  const rows = headerRows.value.filter((_, at) => at !== index);
  headerRows.value = rows.length > 0 ? rows : [blankHeaderRow()];
}

// headersFromRows 按后端契约拼提交值：值留空表示沿用已存的那个，所以从服务端读回
// 来的行即使没改也要原样带上；删掉的行不出现在结果里，后端据此删除。没配过的新行
// 留空则没有意义，直接丢弃。HTTP 头名大小写不敏感，同名只留最后填的那行。
function headersFromRows(): Record<string, string> {
  const byLower = new Map<string, [string, string]>();
  for (const row of headerRows.value) {
    const name = row.name.trim();
    if (!name) continue;
    if (!row.configured && row.value.trim() === "") continue;
    byLower.set(name.toLowerCase(), [name, row.value]);
  }
  return Object.fromEntries(byLower.values());
}

function formToPayload(): LLMConfig {
  const payload: LLMConfig = {
    max_concurrency: Number(form.value.max_concurrency),
    max_rps: Number(form.value.max_rps),
    id: editingID.value,
    name: form.value.name.trim() || undefined,
    provider: form.value.provider,
    api_style: apiStyleForProvider(form.value.provider),
    group: form.value.group.trim() || "default",
    model: resolvedDefaultModel(),
    base_url: form.value.base_url?.trim() || undefined,
    api_key: form.value.api_key.trim() || undefined,
    models: modelOptions.value,
    auto_sync_models: form.value.auto_sync_models,
    user_agent: form.value.user_agent.trim() || undefined,
    // 必须每次都提交：后端把缺省的 headers 当成「这个客户端没提交」而保留旧值，
    // 省略掉的话清空输入框永远删不掉已经填过的头。
    speech_params: form.value.speech_params,
    headers: isOpenAIProvider(form.value.provider) ? headersFromRows() : {},
    description: form.value.description.trim() || undefined
  };
  // temperature、max_context_tokens、max_output_tokens 界面上没有入口，所以一律不
  // 提交——nil 在后端表示「没碰过」，通过 API 设过值的部署不会被这个表单悄悄清掉。
  // 最大输出没填就不发，交给服务端按模型处理；只有 Anthropic 必填，按 config.yaml 的
  // llm_runtime.output_token_max 发。
  payload.context_window_tokens = optionalTokenInput(form.value.context_window_tokens);
  return payload;
}

const speechRoles = [
  { key: "tts", label: "语音合成（TTS）", hint: "语音接口、音色与格式。", botHint: "发送模式和字数上限仍在机器人页设置。" },
  { key: "stt", label: "语音识别（STT）", hint: "识别接口、语言与提示词。", botHint: "私聊转写和时长上限仍在机器人页设置。" },
  { key: "video", label: "视频生成", hint: "视频接口格式（可灵、Vidu、Seedance、自定义等）、分辨率与时长。", botHint: "" }
] as const;

// 语音提供商的用途：合成、识别或两者都用，决定保存哪几项语音参数。识别只有几家支持。
// 两项都没有的是旧配置（参数还在机器人页的插槽上），显示为未设置，不替它补参数。
const voiceUsageEditable = computed(() => editorMode.value === "voice" || voiceOnly.value);
const voiceUsageOptions = computed(() => {
  const sttSupported = Boolean(currentVoiceService.value?.stt || form.value.speech_params.stt);
  return [
    { value: "tts", label: "语音合成" },
    ...(sttSupported ? [{ value: "stt", label: "语音识别" }, { value: "both", label: "合成和识别都用" }] : [])
  ];
});
const voiceUsage = computed(() => {
  const { tts, stt } = form.value.speech_params;
  return tts && stt ? "both" : stt ? "stt" : tts ? "tts" : "";
});
function setVoiceUsage(value: string): void {
  const params = { ...form.value.speech_params };
  const api = (params.tts ?? params.stt)?.api;
  const seed: Record<string, string> = api ? { api } : {};
  if (value === "tts" || value === "both") params.tts ??= { ...seed };
  else delete params.tts;
  if (value === "stt" || value === "both") params.stt ??= { ...seed };
  else delete params.stt;
  form.value.speech_params = params;
}

function setProviderSpeechParam(role: "tts" | "stt" | "video", key: string, value: string): void {
  form.value.speech_params = { ...form.value.speech_params, [role]: updateSpeechParam(form.value.speech_params[role] ?? {}, key, value) };
}

// closeEditor 关闭编辑弹窗，并把「正在编辑哪一条」一起复位。
//
// 列表项的绿色边框绑的是 editingID：它表达的是「这条正在编辑中」。以前三个关闭
// 路径（保存成功、取消、右上角叉）都只把 editorOpen 置 false，editingID 留在原地，
// 于是编辑过的那条会一直亮着边框，直到点「新建配置」或刷新页面。更糟的是这个
// 高亮很容易被读成「当前启用的是这套」——那是完全不同的意思。
function closeEditor(): void {
  editorOpen.value = false;
  editingID.value = undefined;
  editingProfile.value = null;
  modelMetadataEditing.value = false;
}

async function save(): Promise<void> {
  const concurrency = Number(form.value.max_concurrency);
  const rps = Number(form.value.max_rps);
  if (!Number.isInteger(concurrency) || concurrency < 0 || concurrency > 10000 || !Number.isFinite(rps) || rps < 0 || rps > 10000 || (rps > 0 && rps < 0.001)) {
    toastError("并发须为 0–10000 的整数；RPS 须为 0 或 0.001–10000，0 表示不限");
    return;
  }
  if (modelMetadataEditing.value || modelsLoading.value) return;
  // 一个模型都没有就没法保存：兜底模型和机器人页的模型分配都得从这个列表里取。
  if (modelOptions.value.length === 0) {
    const resolved = await loadModels(true);
    if (!resolved) return;
  }
  busy.value = true;
  try {
    const editingProfileID = editingID.value;
    // 新建时还没有 id，只能靠「保存前不存在的那个 id」认出刚存下的那条。以前这里
    // 直接退回 profiles[0]，于是新建完弹出来的是列表第一条的测试框——测的根本不是
    // 刚填的那套配置，还容易被读成「保存到了别处」。
    const knownIDs = new Set((profiles.value ?? []).map((profile) => profile.id).filter(Boolean));
    const saved = await saveConfig(formToPayload());
    profileSet.value = saved;
    closeEditor();
    const savedProfile =
      (editingProfileID
        ? saved.profiles?.find((profile) => profile.id === editingProfileID)
        : saved.profiles?.find((profile) => profile.id && !knownIDs.has(profile.id))) ??
      saved.profiles?.[0] ??
      saved;
    if (Object.keys(savedProfile.speech_params ?? {}).length) {
      toastSuccess("配置已保存，语音与视频参数将用于引用此提供商的机器人");
    } else if (testModelIDs(savedProfile).length) {
      openTest(savedProfile);
      toastSuccess("配置已保存，请完成连通测试");
    } else {
      toastSuccess("配置已保存，当前模型均未启用");
    }
  } catch (error) {
    toastError(error instanceof Error ? error.message : "保存失败");
  } finally {
    busy.value = false;
  }
}


const refreshingModelsID = ref("");
const refreshResult = ref<{ id: string; name: string; added: LLMModelInfo[]; total: number } | null>(null);
const refreshApplying = ref(false);

// refreshModels 是卡片上的一键刷新：先预览上游新出的模型，弹窗里确认才保存，取消什么
// 都不改。只加不删；要清理上游下架的模型，进编辑页点「同步模型列表」。
async function refreshModels(profile: LLMConfig): Promise<void> {
  if (!profile.id || refreshingModelsID.value) return;
  refreshingModelsID.value = profile.id;
  try {
    const { added_models: added } = await refreshConfigProfileModels(profile.id, { preview: true });
    refreshResult.value = { id: profile.id, name: profile.name || profile.model, added, total: profileModelCount(profile) };
  } catch (error) {
    toastError(error instanceof Error ? error.message : "刷新模型列表失败");
  } finally {
    refreshingModelsID.value = "";
  }
}

async function applyRefreshedModels(): Promise<void> {
  const result = refreshResult.value;
  if (!result || refreshApplying.value) return;
  refreshApplying.value = true;
  try {
    const { added_models: added, ...set } = await refreshConfigProfileModels(result.id, { add: result.added.map((model) => model.id) });
    profileSet.value = set;
    refreshResult.value = null;
    toastSuccess(`已添加 ${added.length} 个模型`);
  } catch (error) {
    toastError(error instanceof Error ? error.message : "添加模型失败");
  } finally {
    refreshApplying.value = false;
  }
}

async function clone(profile: LLMConfig): Promise<void> {
  if (!profile.id) {
    return;
  }
  busy.value = true;
  try {
    profileSet.value = await cloneConfigProfile(profile.id);
    toastSuccess("已克隆配置");
  } catch (error) {
    toastError(error instanceof Error ? error.message : "克隆失败");
  } finally {
    busy.value = false;
  }
}

async function remove(profile: LLMConfig): Promise<void> {
  if (!profile.id) {
    return;
  }
  const ok = await askConfirm({
    title: "删除配置档",
    message: `确定删除「${profile.name || profile.model}」吗？此操作不可撤销。`,
    confirmLabel: "删除",
    danger: true
  });
  if (!ok) {
    return;
  }
  busy.value = true;
  try {
    profileSet.value = await deleteConfigProfile(profile.id);
    toastSuccess("配置已删除");
  } catch (error) {
    toastError(error instanceof Error ? error.message : "删除失败");
  } finally {
    busy.value = false;
  }
}

async function loadModels(selectFirst: boolean): Promise<boolean> {
  if (modelsLoading.value) return false;
  invalidField.value = "";
  modelsLoading.value = true;
  try {
    const payload = formToPayload();
    // 模型列表接口不识别媒体服务的默认地址，空地址会把请求发到 OpenAI。
    if (mediaOnly.value && !payload.base_url) {
      if (!defaultBaseURL.value) {
        toastError("请填写模型 ID 或服务地址");
        return false;
      }
      payload.base_url = defaultBaseURL.value;
    }
    const result = await listLLMModels(payload);
    if (result.models.length === 0) {
      toastError("该提供商未返回模型列表");
      return false;
    } else {
      modelOptions.value = syncModelMetadata(result.models, modelOptions.value);
      if (selectFirst && !form.value.model.trim()) {
        form.value.model = result.models[0].id;
      }
      toastSuccess(`成功同步 ${result.models.length} 个模型，手动设置已保留`);
    }
    return true;
  } catch (error) {
    // 报错原文直接进 toast：后端带着请求地址、状态码和响应片段，那是排查的全部
    // 线索，摘成一句「获取失败」等于把它扔了。同时把该回去改的那一格标红。
    const message = error instanceof Error ? error.message : "拉取模型失败";
    invalidField.value = llmErrorField(message);
    toastError(message);
    return false;
  } finally {
    modelsLoading.value = false;
  }
}

// clearModels 一次清掉整张模型清单。同步会把服务端返回的全部模型拉进来，中转动辄
// 上百个，而一套配置通常只用其中两三个——逐个点 X 不现实，这个洞正是「清空之后
// 手动补上要留的那几个」这个用法要补的。
//
// 只改本地状态，保存后才落库。save() 在清单为空时会自动重新同步，所以清空之后
// 必须先手动添加再保存，否则保存会把整张清单原样拉回来。
async function clearModels(): Promise<void> {
  const count = modelOptions.value.length;
  if (count === 0) {
    return;
  }
  const ok = await askConfirm({
    title: "清空模型列表",
    message: `确定移除全部 ${count} 个模型吗？保存前可以重新同步找回；保存时如果清单仍为空，会自动重新同步拉回全部模型。`,
    confirmLabel: "清空",
    danger: true
  });
  if (!ok) {
    return;
  }
  modelOptions.value = [];
  if (form.value) {
    form.value.model = "";
  }
}

// 从编辑框里某个模型标签点进来时带着 model：测的是编辑框当前的草稿（没保存的地址、
// Key 也算，Key 留空由后端按 id 沿用已保存的），并直接选中那个模型。
function openTest(profile: LLMConfig, model?: string): void {
  testTarget.value = profile;
  testModel.value = model ?? randomTestModel(profile);
  testKindChoice.value = "";
  testMessage.value = defaultTestMessage(modelTestKind(profile, testModel.value));
  testReply.value = "";
  testUsage.value = "";
  testImages.value = [];
  testError.value = "";
}

async function runTest(): Promise<void> {
  const target = testTarget.value;
  busy.value = true;
  testReply.value = "";
  testUsage.value = "";
  testImages.value = [];
  testError.value = "";
  try {
    // 带上目标配置（含 id），后端会自动复用该配置已保存的 API Key，无需先激活。
    // model 用弹窗里选的那个覆盖：后端 /api/llm/test 直接认请求体里的 model，
    // 于是同一套配置能逐个模型验，不用为了测一个模型去改保存的配置。
    const probe = target ? { ...target, model: testModel.value.trim() || target.model } : undefined;
    const kind = testKind.value;
    if (probe && kind === "image") {
      const result = await testLLMImage(testMessage.value.trim(), probe);
      testImages.value = result.images;
      testUsage.value = `${result.model || probe.model} · 已生成 ${result.images.length} 张`;
      return;
    }
    const result = await testLLM(testMessage.value.trim(), probe, kind === "vision" ? "vision" : "text");
    testReply.value = result.text;
    if (result.usage) {
      testUsage.value = `输入 ${result.usage.input_tokens ?? 0} / 输出 ${result.usage.output_tokens ?? 0} tokens`;
    }
  } catch (error) {
    testError.value = describeLLMTestError(error, target ? providerLabel(target.provider, target.api_style) : "", testModel.value);
    toastError(testError.value);
  } finally {
    busy.value = false;
  }
}

async function exportProfiles(): Promise<void> {
  try {
    const [llm, search] = await Promise.all([exportConfig(), exportSearchProviders()]);
    // 同一份文件带上搜索提供商；旧版导入只认 profiles，多出的字段会被忽略。
    const data = { ...llm, search_providers: search.providers };
    const blob = new Blob([JSON.stringify(data, null, 2)], { type: "application/json" });
    const url = URL.createObjectURL(blob);
    const anchor = document.createElement("a");
    anchor.href = url;
    anchor.download = `diana-llm-profiles-${new Date().toISOString().slice(0, 10)}.json`;
    anchor.click();
    URL.revokeObjectURL(url);
    toastSuccess("已导出（包含密钥，请妥善保管）");
  } catch (error) {
    toastError(error instanceof Error ? error.message : "导出失败");
  }
}

function importInputClick(): void {
  importInput.value?.click();
}

async function importProfiles(event: Event): Promise<void> {
  const input = event.target as HTMLInputElement;
  const file = input.files?.[0];
  input.value = "";
  if (!file) {
    return;
  }
  try {
    const text = await file.text();
    const parsed = JSON.parse(text) as Partial<LLMConfig> & { search_providers?: SearchProviderWithKey[] };
    const searchProviders = Array.isArray(parsed.search_providers) ? parsed.search_providers : null;
    if (!Array.isArray(parsed.profiles) && !searchProviders) {
      throw new Error("导入失败：文件里没有提供商配置");
    }
    // 旧导出文件只有 profiles，照旧只导入模型提供商。
    if (Array.isArray(parsed.profiles)) {
      profileSet.value = await importConfigProfiles({ profiles: parsed.profiles });
    }
    if (searchProviders) {
      await importSearchProviders(searchProviders);
      searchProvidersVersion.value++;
    }
    toastSuccess(searchProviders ? `配置已导入（含 ${searchProviders.length} 个搜索提供商）` : "配置已导入");
  } catch (error) {
    toastError(error instanceof Error ? error.message : "导入失败：文件格式不正确");
  }
}

onMounted(() => {
  void reload().catch((error: unknown) => {
    toastError(error instanceof Error ? error.message : "加载配置失败");
  });
});
// Refresh role bindings and provider lists without replacing the editing form.
useConfigurationRefresh(["bot", "llm"], reload);

</script>

<style scoped>
/* 请求头行：两个输入框平分，尾列是「删除」。删除是破坏性动作，走 ghost 不抢眼，
   但 ghost 默认没有边框会像一行浮着的文字，所以补回较淡的那档边框。添加按钮照仓库
   设置的授权列表，放在列表下面。 */
.header-row {
  display: grid;
  grid-template-columns: minmax(0, 1fr) minmax(0, 1fr) auto;
  gap: 8px;
  align-items: center;
}

.header-row > .btn {
  justify-content: center;
}

.header-row > .btn.ghost {
  border-color: var(--border);
}

/* 光一行文字看不出能点，虚线框又太扎眼：用和「删除」同一档的实线淡边框。 */
.header-add {
  border-color: var(--border);
}

/* 模型分配引用列表：跟在 hint 后面的一小段列表，排版继承 hint 的字号和颜色。 */
.context-binding-list {
  margin: 2px 0 0;
  padding-left: 16px;
  list-style: disc;
}

/* 标签上的数量：和标签文字同色，弱一档，不做成彩色角标抢视线。 */
.provider-tab-count {
  font-size: 11.5px;
  font-variant-numeric: tabular-nums;
  opacity: 0.6;
}

.editor-tab :deep(svg) {
  vertical-align: -2px;
  margin-right: 2px;
}

.provider-filter {
  max-width: 320px;
}

/* 「谁在用」是次要信息，没人用时再淡一档，一眼能扫出闲置的配置。 */
.provider-usage {
  color: var(--text-secondary);
}

.provider-usage.unused {
  color: var(--muted);
  opacity: 0.75;
}

.provider-section-empty {
  margin: 0;
  padding: 10px 2px;
  font-size: 12.5px;
}

/* 编辑框分区：连接、语音、模型、高级。用 flex order 按入口调顺序，模板只写一份。 */
.provider-editor {
  display: flex;
  flex-direction: column;
  gap: 18px;
}

.provider-editor-section + .provider-editor-section {
  border-top: 1px solid var(--border);
  padding-top: 14px;
}

.provider-editor-title {
  margin: 0 0 12px;
  font-size: 13.5px;
  font-weight: 600;
  color: var(--text);
}

.provider-editor-subtitle {
  margin: 12px 0 8px;
  font-size: 12.5px;
  font-weight: 600;
  color: var(--text-muted, var(--muted));
}

summary.provider-editor-title {
  margin: 0;
  padding: 0;
}

details[open] > summary.provider-editor-title {
  margin-bottom: 12px;
}

.provider-editor-summary {
  margin-left: 10px;
  font-size: 12px;
  font-weight: 400;
}

.llm-test-error {
  margin: 0;
  padding: 10px;
  white-space: pre-wrap;
  overflow-wrap: anywhere;
  color: var(--err);
  border: 1px solid var(--err);
  border-radius: 8px;
  background: var(--err-soft);
  font-size: 11.5px;
}
</style>
