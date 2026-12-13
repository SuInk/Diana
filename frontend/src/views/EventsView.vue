<!-- Copyright (c) 2025-now SuInk.
     Licensed under the Limited Redistribution License in the repository root. -->

<template>
  <div>
    <ObservationLab v-if="observing && (!observedID || observedEvent)" :key="observedID || botScope" :event="observedEvent" :steps="observedSteps"
      :loading="observedEvent && traceLoading[observedEvent.id]" :error="observationError"
      :reason="observedEvent && traceEmptyReason[observedEvent.id]" @close="closeObservation" @retry="observe(observedEvent)">
      <div v-if="observedEvent" class="observation-summary">
        <div class="event-actions">
          <span class="badge" :class="decisionClass(observedEvent)">{{ decisionLabel(observedEvent) }}</span>
          <strong>{{ senderDisplayName(observedEvent) }}</strong>
          <span v-if="observedEvent.duration_ms" class="muted">总耗时 {{ formatDuration(observedEvent.duration_ms) }}</span>
          <span v-else class="muted">{{ pendingElapsedText(observedEvent) }}</span>
          <span v-if="observedEvent.total_tokens" class="muted">{{ formatNumber(observedEvent.total_tokens) }} tokens</span>
        </div>
        <p>{{ displayMessageText(observedEvent.text) || "无文字内容" }}</p>
        <p class="muted">{{ observedEvent.reason || fallbackDecisionReason(observedEvent) }}</p>
        <p v-if="observedEvent.reply || observedEvent.handled || observedEvent.decision === 'replied'" class="observed-reply">{{ replyResultText(observedEvent) }}</p>
        <span v-if="observedEvent.delivery_stage" class="muted">{{ deliveryLabel(observedEvent) }}</span>
        <span v-if="observedEvent.error && observedEvent.reason && !observedEvent.reason.includes(observedEvent.error)" class="event-error">{{ observedEvent.error }}</span>
        <span v-if="observedEvent.delivery_error" class="event-error">{{ observedEvent.delivery_error }}</span>
      </div>
    </ObservationLab>
    <!-- 刷新放最右，跟其他记录页的刷新同一个位置。刷新和回补是整页的动作，不是筛选条件：teleport 到页头那排标签的右边去。 -->
    <Teleport v-if="actionsHost" :to="actionsHost">
      <button class="btn" type="button" @click="observe()">模拟</button>
      <!-- 回补原来在机器人配置的页头。但发现「有消息漏了」是在这一页：翻记录时
           看见某段时间一条都没有，手要伸的地方就该在手边，而不是跳去配置页。 -->
      <button
        v-if="canBackfill"
        class="btn"
        type="button"
        :disabled="backfilling"
        title="重新拉取最近 24 小时的会话历史，补入错过的消息（已处理过的消息会自动去重）"
        @click="triggerBackfill"
      >
        <History :size="15" aria-hidden="true" />
        回补消息
      </button>
      <button
        v-if="stream.status?.running && failedCount > 0"
        class="btn"
        type="button"
        :disabled="retryingAll"
        title="把最近 24 小时处理失败的消息重新处理一遍，每个会话只重跑最近几条（机器人设置里的「回补 / 重试条数」）"
        @click="retryAllFailed"
      >
        <RotateCcw :size="15" aria-hidden="true" />
        重试失败
      </button>
      <button class="btn" type="button" :disabled="loading" @click="load(true)">
        <RefreshCw :size="15" :class="{ spin: loading }" aria-hidden="true" />
        刷新
      </button>
    </Teleport>

    <div class="stack">
      <section class="event-filter-band" aria-label="事件筛选">
        <div class="event-filter-lead">
          <div class="segmented event-range" role="radiogroup" aria-label="按时间筛选事件">
            <button
              v-for="option in quickRangeOptions"
              :key="option.value"
              type="button"
              :class="{ active: selectedRange === option.value }"
              :aria-checked="selectedRange === option.value"
              role="radio"
              @click="selectRange(option.value)"
            >
              {{ option.label }}
            </button>
          </div>
          <AppSelect
            class="event-extra-range"
            :class="{ 'is-selected': !!extraRangeValue }"
            aria-label="更多时间范围"
            placeholder="更多范围"
            :model-value="extraRangeValue"
            :options="extraRangeOptions"
            @update:model-value="onSelectExtraRange"
          />
          <DateRangePicker
            v-if="selectedRange === 'custom'"
            v-model:from="customFrom"
            v-model:to="customTo"
            :open-signal="datePickerSignal"
            @change="onCustomDateChange"
          />
          <AppSelect
            class="event-group-filter"
            :model-value="selectedGroup"
            :options="groupOptions"
            searchable
            search-placeholder="搜索群聊或私聊"
            aria-label="按会话筛选事件"
            @update:model-value="(value) => selectGroup(String(value))"
          />
        </div>
        <div class="segmented event-result-filter" role="radiogroup" aria-label="按处理结果筛选事件">
            <button
              v-for="option in resultOptions"
              :key="option.value"
              type="button"
              :class="{ active: selectedResult === option.value }"
              :aria-checked="selectedResult === option.value"
              role="radio"
              @click="selectResult(option.value)"
            >
              <span>{{ option.label }}</span>
            <span class="event-filter-count"><SkeletonBlock v-if="summaryLoading" width="2ch" inline /><template v-else>{{ summaryResponse ? formatNumber(resultOptionCount(option.value)) : "—" }}</template></span>
          </button>
        </div>
        <div class="event-search">
          <Search :size="14" class="event-search-icon" aria-hidden="true" />
          <input
            v-model="searchDraft"
            type="search"
            class="input event-search-input"
            placeholder="搜索消息、回复或消息号"
            aria-label="搜索事件"
            @keyup.enter="applySearch"
            @search="applySearch"
          />
        </div>
      </section>

      <!-- 这张卡原先一直摊在事件列表上面，手机上要滚过大半屏才看得到第一条事件。
           它是「偶尔查一次」的东西，不是每次打开这一页都要读的，所以收成一行入口，
           内容搬进弹窗，默认不占版面。 -->
      <button
        v-if="contextBudget || residentContext"
        type="button"
        class="context-budget-trigger"
        @click="contextOpen = true"
      >
        <PieChart :size="15" aria-hidden="true" />
        <span class="context-budget-trigger-label">上下文占比{{ contextScopeLabel }}</span>
        <span class="context-budget-trigger-value mono">{{ contextTriggerSummary }}</span>
        <ChevronRight :size="15" class="context-budget-trigger-caret" aria-hidden="true" />
      </button>

      <div v-if="summaryLoading" class="event-stats-line" role="status" aria-label="正在加载事件统计">
        <SkeletonBlock width="180px" height="22px" />
        <span class="event-token-skeleton"><SkeletonBlock width="110px" height="22px" /><span class="skeleton skeleton-text" aria-hidden="true">输入 000,000（缓存命中 00%） / 输出 00,000 · 00 次调用</span></span>
        <SkeletonBlock width="130px" height="22px" />
      </div>
      <p v-else-if="summaryResponse" class="event-stats-line">
        <span>
          <MessageCircle :size="13" aria-hidden="true" />
          <strong>{{ formatNumber(summary.total) }}</strong> 条事件
          <span class="muted">{{ eventBreakdown }}</span>
        </span>
        <span>
          <Sigma :size="13" aria-hidden="true" />
          Token <strong>{{ formatNumber(summary.total_tokens) }}</strong>
          <span class="muted">{{ tokenBreakdown }}</span>
        </span>
        <span>
          <Gauge :size="13" aria-hidden="true" />
          <strong>{{ throughputText }}</strong>
          <span class="muted">{{ throughputFoot }}</span>
        </span>
      </p>

      <section class="card event-detail-card">
        <div class="card-header">
          <div class="cluster">
            <h2>事件记录</h2>
            <span class="badge" :class="stream.connected ? 'ok' : 'warn'">
              <span class="status-dot" :class="{ pulse: stream.connected }" aria-hidden="true" />
              {{ stream.connected ? "实时连接" : "实时连接中断" }}
            </span>
            <button v-if="pendingLiveEvents" class="btn small" type="button" :disabled="loading" @click="showLatestEvents">
              有新事件
            </button>
          </div>
          <SkeletonBlock v-if="loading && !response" width="90px" height="18px" />
          <span v-else class="muted event-result-count">{{ resultCountText }}</span>
        </div>

        <div v-if="visibleEvents.length > 0" class="event-detail-list">
          <template v-for="(event, index) in visibleEvents" :key="event.id">
            <div v-if="showDateSeparator(index)" class="event-date-separator">{{ formatDate(event.at) }}</div>
            <article :id="eventAnchorID(event)" class="event-detail-row" :class="{ flash: flashedEventID === event.id }">
            <div class="event-detail-time">
              <strong>{{ formatClock(event.at) }}</strong>
            </div>

            <div class="event-detail-main">
              <div class="event-detail-meta">
                <span v-if="event.platform" class="badge">{{ platformLabel(event.platform) }}</span>
                <span class="badge">{{ eventKindLabel(event.kind) }}</span>
                <span class="badge" :class="decisionClass(event)">
                  <LoaderCircle v-if="isInFlightEvent(event)" :size="12" class="spin" aria-hidden="true" />
                  {{ decisionLabel(event) }}
                </span>
                <span v-if="event.edited" class="badge" :title="event.edit_time ? `编辑于 ${formatTime(event.edit_time)}` : '消息已编辑'">已编辑</span>
                <span v-if="event.recalls?.length" class="badge warn">{{ eventHasTelegramProbeRecall(event) ? "已不可访问" : "已撤回" }}</span>
                <span v-if="event.duration_ms" class="muted">{{ formatDuration(event.duration_ms) }}</span>
                <span v-else-if="pendingElapsedText(event)" class="muted mono">{{ pendingElapsedText(event) }}</span>
                <div class="event-sender-row">
                  <span class="event-sender" :title="senderTitle(event)">
                    <img
                      v-if="event.sender_avatar_url && !failedAvatars[event.id]"
                      class="event-avatar"
                      :src="event.sender_avatar_url"
                      alt=""
                      loading="lazy"
                      decoding="async"
                      @error="markAvatarFailed(event)"
                    />
                    <span v-else class="event-avatar event-avatar-fallback" aria-hidden="true">{{ senderInitial(event) }}</span>
                    <span class="event-sender-name">{{ senderDisplayName(event) }}</span>
                    <span v-if="event.sender_name && event.user_id" class="event-sender-id mono" :title="event.user_id">{{ compactID(event.user_id) }}</span>
                  </span>
                  <span v-if="senderLevelLabel(event)" class="badge" :title="senderLevelTitle(event)">{{ senderLevelLabel(event) }}</span>
                  <template v-if="event.group_id">
                    <span class="event-meta-sep" aria-hidden="true">·</span>
                    <span class="muted event-meta-group" :title="[event.group_name, event.group_id].filter(Boolean).join(' · ')">{{ groupShortName(event) }}</span>
                  </template>
                </div>
              </div>

              <div v-if="isRecallEvent(event)" class="event-recall-summary">
                <strong>{{ event.operator_role === "telegram_recall_probe" ? "消息可用性探测记录" : "撤回记录" }}</strong>
                <p>{{ recallActorText(event) }}</p>
                <span v-if="event.original_time" class="muted">原消息发送于 {{ formatClock(event.original_time) }}</span>
              </div>

              <!-- 引用原先以「[回复 某人：原话] 正文」夹在正文里，原话截到 30 字，还和正文
                   粘成一句。单独成块后原话能多给一些；被引用的那条就在列表里时点一下跳过去。 -->
              <component
                :is="quoteTarget(event) ? 'button' : 'div'"
                v-if="event.quote"
                class="event-quote"
                :class="{ linked: quoteTarget(event) }"
                :type="quoteTarget(event) ? 'button' : undefined"
                :title="quoteTarget(event) ? '跳到被引用的消息' : undefined"
                @click="jumpToQuote(event)"
              >
                <Reply :size="13" class="event-quote-icon" aria-hidden="true" />
                <span class="event-quote-body">
                  <strong>{{ quoteSender(event) }}</strong>
                  <span class="event-quote-text">{{ event.quote.text ? displayMessageText(event.quote.text) : "原消息未保存" }}</span>
                </span>
              </component>

              <p v-if="displayMessageText(event.text)" class="event-detail-message">{{ displayMessageText(event.text) }}</p>
              <p v-else-if="!event.images?.length && !event.quote" class="event-detail-message">[无文本内容]</p>

              <div v-if="event.images?.length" class="event-image-grid" aria-label="消息图片">
                <template v-for="image in event.images" :key="image.index">
                  <div
                    v-if="image.unavailable || failedImages[imageKey(event, image.index)]"
                    class="event-image-preview unavailable"
                    :aria-label="`${imageAlt(image.index, image.summary)}，图片不可用`"
                  >
                    <span class="event-image-unavailable">
                      <ImageOff :size="22" aria-hidden="true" />
                      <span>图片不可用</span>
                    </span>
                  </div>
                  <button
                    v-else
                    class="event-image-preview"
                    type="button"
                    :aria-label="imageAriaLabel(image.index, image.summary)"
                    title="查看原图"
                    @click="openImage(event, image.index, image.summary)"
                  >
                    <img
                      :src="eventImageThumbnailURL(event, image.index)"
                      :alt="imageAlt(image.index, image.summary)"
                      loading="lazy"
                      decoding="async"
                      @error="markImageFailed(event, image.index)"
                    />
                  </button>
                </template>
              </div>

              <div v-if="!isNoticeEvent(event)" class="event-decision" :class="decisionClass(event)">
                <component :is="decisionIcon(event)" :class="{ spin: isInFlightEvent(event) }" :size="16" aria-hidden="true" />
                <div>
                  <div class="event-decision-heading">
                    <strong>{{ decisionReasonLabel(event) }}</strong>
                    <span v-if="pendingElapsedText(event)" class="muted mono event-decision-elapsed">{{ pendingElapsedText(event) }}</span>
                  </div>
                  <p>{{ event.reason || fallbackDecisionReason(event) }}</p>
                </div>
              </div>

              <div v-if="event.decision === 'replied' || event.handled" class="event-detail-reply">
                <div class="event-reply-heading">
                  <strong>回复结果</strong>
                  <span v-if="event.delivery_stage && deliverySettled(event)" class="event-delivery-inline" :class="deliveryClass(event)">
                    <component :is="deliveryIcon(event)" :size="14" aria-hidden="true" />
                    <span>{{ deliveryLabel(event) }}</span>
                  </span>
                </div>
                <p>{{ replyResultText(event) }}</p>
                <p v-if="deliverySummary(event)" class="muted">{{ deliverySummary(event) }}</p>
                <div v-if="event.delivery?.media?.length" class="event-image-grid" aria-label="机器人发出的图片">
                  <template v-for="(media, index) in event.delivery.media" :key="index">
                    <div
                      v-if="media.inline || failedImages[outboundImageKey(event, index + 1)]"
                      class="event-image-preview unavailable"
                      :title="media.label || ''"
                      :aria-label="`${outboundImageAlt(index + 1, media.label)}，${media.inline ? '内联图片未保存' : '图片不可用'}`"
                    >
                      <span class="event-image-unavailable">
                        <ImageOff :size="22" aria-hidden="true" />
                        <span>{{ media.inline ? "未保存" : "图片不可用" }}</span>
                      </span>
                    </div>
                    <button
                      v-else
                      class="event-image-preview"
                      type="button"
                      :title="media.label || '查看原图'"
                      :aria-label="`${outboundImageAlt(index + 1, media.label)}，点击查看原图`"
                      @click="openOutboundImage(event, index + 1, media.label)"
                    >
                      <img
                        :src="eventOutboundImageThumbnailURL(event, index + 1)"
                        :alt="outboundImageAlt(index + 1, media.label)"
                        loading="lazy"
                        decoding="async"
                        @error="markOutboundImageFailed(event, index + 1)"
                      />
                    </button>
                  </template>
                </div>
              </div>
              <div v-for="recall in event.recalls ?? []" :key="recall.message_id" class="event-recall-summary">
                <strong>{{ recallHeadline(event, recall) }}</strong>
                <p>{{ isMessageRecall(event, recall) ? messageRecallText(event, recall) : replyRecallText(event, recall) }}</p>
                <span class="muted">{{ recall.operator_role === "telegram_recall_probe" ? "探测发现于" : "撤回于" }} {{ formatClock(recall.at) }}</span>
              </div>
              <div v-if="event.subtasks?.length" class="event-subtasks">
                <strong>触发的后台任务</strong>
                <ul>
                  <li v-for="task in event.subtasks" :key="task.task_id" :class="subtaskClass(task)">
                    <span class="subtask-name">{{ task.name || task.kind }}</span>
                    <span class="badge" :class="subtaskClass(task)">{{ subtaskPhaseLabel(task) }}</span>
                    <span v-if="subtaskProgress(task)" class="muted">{{ subtaskProgress(task) }}</span>
                    <span v-if="subtaskDuration(task)" class="muted">{{ subtaskDuration(task) }}</span>
                    <span class="muted mono">{{ task.task_id }}</span>
                    <p v-if="task.error" class="event-error">{{ task.error }}</p>
                    <p v-else-if="task.detail" class="muted">{{ task.detail }}</p>
                    <div v-if="task.kind === 'subtask' || task.kind === 'image'" class="subtask-debug-action">
                      <button class="btn event-debug-toggle" type="button" :disabled="traceLoading[event.id]" :aria-expanded="!!subtaskTraceOpen[task.task_id]" @click="toggleSubtaskTrace(event, task)">
                        <span>调试信息</span>
                        <LoaderCircle v-if="traceLoading[event.id]" :size="14" class="spin" aria-hidden="true" />
                        <ChevronDown v-else :size="14" :class="{ 'trace-chevron-open': subtaskTraceOpen[task.task_id] }" aria-hidden="true" />

                      </button>
                    </div>
                    <div v-if="subtaskTraceOpen[task.task_id]" class="debug-trace-panel subtask-debug-panel">
                      <div v-if="traceLoading[event.id]" class="debug-trace-empty muted">正在读取调试记录</div>
                      <div v-else-if="!subtaskTraceSteps(event.id, task.task_id).length" class="debug-trace-empty muted">{{ subtaskTraceEmptyMessage(event, task) }}</div>
                  <ol v-else class="debug-trace-list">
                    <li v-for="(step, index) in visibleTraceSteps(subtaskTraceSteps(event.id, task.task_id))" :key="step.id" class="debug-trace-step">
                      <div class="debug-step-header">
                        <span class="debug-step-index mono">{{ index + 1 }}</span>
                        <strong>{{ tracePhaseLabel(step) }}</strong>
                        <span class="muted mono">{{ formatClock(step.created_at) }}</span>
                        <span v-if="traceDuration(step)" class="muted">{{ traceDuration(step) }}</span>
                      </div>
                      <p v-if="traceSummary(step)" class="debug-step-summary">{{ traceSummary(step) }}</p>
                      <div v-if="step.action === 'cross_group_context' && traceJSON(step, 'selected_messages')" class="debug-payload">
                        <span>补入历史的消息</span>
                        <pre>{{ traceJSON(step, "selected_messages") }}</pre>
                      </div>
                      <div v-if="traceJSON(step, 'request')" class="debug-payload">
                        <span>模型请求上下文</span>
                        <pre>{{ traceJSON(step, "request") }}</pre>
                      </div>
                      <div v-if="traceJSON(step, 'response')" class="debug-payload">
                        <span>模型响应</span>
                        <pre>{{ traceJSON(step, "response") }}</pre>
                      </div>
                      <details v-if="traceToolNames(step).length" class="debug-payload debug-tools">
                        <summary>可用工具 {{ traceToolNames(step).length }} 个</summary>
                        <p class="mono">{{ traceToolNames(step).join("、") }}</p>
                      </details>
                      <div v-if="traceText(step, 'notice')" class="debug-payload">
                        <span>{{ traceMetadata(step).notice_sent ? "发进聊天的提示" : "未发出的提示" }}</span>
                        <pre>{{ traceText(step, "notice") }}</pre>
                      </div>
                      <div v-if="traceSearchAPIs(step)" class="debug-payload">
                        <span>搜索 API</span>
                        <pre>{{ traceSearchAPIs(step) }}</pre>
                      </div>
                      <div v-if="traceJSON(step, 'tool_input')" class="debug-payload">
                        <span>工具参数</span>
                        <pre>{{ traceJSON(step, "tool_input") }}</pre>
                      </div>
                      <div v-if="traceText(step, 'tool_output')" class="debug-payload">
                        <span>工具结果</span>
                        <pre>{{ traceText(step, "tool_output") }}</pre>
                      </div>
                      <div v-if="traceText(step, 'error')" class="debug-payload err">
                        <span>错误</span>
                        <pre>{{ traceText(step, "error") }}</pre>
                      </div>
                    </li>
                  </ol>
                    </div>
                  </li>
                </ul>
              </div>
              <div v-if="event.delivery_stage && !(deliverySettled(event) && (event.decision === 'replied' || event.handled))" class="event-delivery" :class="[deliveryClass(event), { quiet: deliverySettled(event) }]">
                <component :is="deliveryIcon(event)" :size="deliverySettled(event) ? 14 : 16" aria-hidden="true" />
                <div>
                  <strong>{{ deliveryLabel(event) }}</strong>
                  <p v-if="!deliverySettled(event)">{{ deliveryDetail(event) }}</p>
                </div>
              </div>
              <p v-if="event.error && !(event.reason || '').includes(event.error)" class="event-error">{{ event.error }}</p>
              <p v-if="event.delivery_error" class="event-error">{{ event.delivery_error }}</p>

              <div class="event-technical muted mono">
                <span v-if="event.message_id" :title="event.message_id">消息 {{ compactID(event.message_id) }}</span>
                <span>结果 {{ event.outcome || event.status }}</span>
                <span v-if="event.outbound_message_id" :title="event.outbound_message_id">出站 {{ compactID(event.outbound_message_id) }}</span>
                <span v-if="event.reply_models?.length">主对话模型 {{ event.reply_models.join(" → ") }}</span>
                <span v-if="eventOtherModelsText(event)">调用模型 {{ eventOtherModelsText(event) }}</span>
                <span v-if="event.tool_calls">工具调用 {{ formatNumber(event.tool_calls) }} 次</span>
                <span v-if="event.total_tokens">
                  Token {{ formatNumber(event.total_tokens) }}（输入 {{ formatNumber(event.input_tokens || 0) }} / 输出 {{ formatNumber(event.output_tokens || 0) }}<template v-if="eventCacheHitText(event)"> / {{ eventCacheHitText(event) }}</template>）
                </span>
                <span v-if="eventPurposeTokensText(event)">用途 {{ eventPurposeTokensText(event) }}</span>
                <span v-if="eventPurposeCacheText(event)">缓存命中率 {{ eventPurposeCacheText(event) }}</span>
                <span v-if="event.usage_missing_calls" class="usage-missing" :title="'上游没返回用量的调用不计 token，这条的实际消耗比显示的多'">{{ event.usage_missing_calls }} 次调用未报用量</span>
                <span v-if="event.output_tokens_per_second">
                  {{ event.output_tokens_per_second.toFixed(1) }} tok/s（模型耗时 {{ formatDurationMS(event.llm_duration_ms || 0) }}<template v-if="event.ttft_calls"> / 首 token {{ formatDurationMS(event.avg_ttft_ms || 0) }}</template>）
                </span>
              </div>

              <div v-if="!isNoticeEvent(event)" class="event-debug-trace">
                <div class="event-actions">
                  <button
                    v-if="event.decision === 'error' && stream.status?.running"
                    class="btn event-action"
                    type="button"
                    :disabled="retrying[event.id]"
                    title="把这条消息重新处理一遍"
                    @click="retryEvent(event)"
                  >
                    <LoaderCircle v-if="retrying[event.id]" :size="14" class="spin" aria-hidden="true" />
                    <RotateCcw v-else :size="14" aria-hidden="true" />
                    重试
                  </button>
                  <button class="btn event-action" type="button" @click="observe(event)"><Activity :size="14" aria-hidden="true" />观测</button>
                  <button class="btn event-action event-debug-toggle" type="button" :disabled="traceLoading[event.id]" :aria-expanded="!!traceOpen[event.id]" @click="toggleTrace(event)">
                    <span>调试信息</span>
                    <LoaderCircle v-if="traceLoading[event.id]" :size="14" class="spin" aria-hidden="true" />
                    <ChevronDown v-else :size="14" :class="{ 'trace-chevron-open': traceOpen[event.id] }" aria-hidden="true" />
                  </button>
                </div>

                <div v-if="traceOpen[event.id]" class="debug-trace-panel">
                  <section v-if="event.memories?.length" class="event-memories" aria-label="本轮调用的长期记忆">
                    <button
                      class="event-memory-toggle"
                      type="button"
                      :aria-expanded="memoriesOpen[event.id] ? 'true' : 'false'"
                      @click="toggleMemories(event.id)"
                    >
                      <ChevronDown :size="13" :class="{ 'trace-chevron-open': memoriesOpen[event.id] }" aria-hidden="true" />
                      本轮调用的长期记忆（{{ event.memories.length }}）
                      <span v-if="!memoriesOpen[event.id]" class="event-memory-peek muted">{{ memoryPeek(event.memories) }}</span>
                    </button>
                    <div v-if="memoriesOpen[event.id]" class="event-memory-list">
                      <article v-for="memory in event.memories" :key="memory.id || `${memory.kind}:${memory.content}`" class="event-memory-item">
                        <div class="event-memory-head">
                          <span class="badge">{{ memoryKindLabel(memory.kind) }}</span>
                          <strong>{{ memory.topic || memory.entity || "未命名记忆" }}</strong>
                          <span v-if="memory.sensitive" class="badge warn">敏感</span>
                        </div>
                        <p>{{ memory.content }}</p>
                        <div class="event-memory-meta muted mono">
                          <span v-if="memory.source_type">来源 {{ memory.source_type }}</span>
                          <span v-if="memory.visibility">可见性 {{ memory.visibility }}</span>
                          <span v-if="memory.source_group_id" :title="memory.source_group_id">来源群 {{ compactID(memory.source_group_id) }}</span>
                          <span v-if="memory.confidence">置信度 {{ formatMemoryScore(memory.confidence) }}</span>
                          <span v-if="memory.retrieval_score">召回分 {{ memory.retrieval_score.toFixed(3) }}</span>
                        </div>
                      </article>
                    </div>
                  </section>

                  <section v-if="event.temporary_memories?.length" class="event-memories temporary" aria-label="本轮调用的临时记忆">
                    <button
                      class="event-memory-toggle"
                      type="button"
                      :aria-expanded="temporaryMemoriesOpen[event.id] ? 'true' : 'false'"
                      @click="toggleTemporaryMemories(event.id)"
                    >
                      <ChevronDown :size="13" :class="{ 'trace-chevron-open': temporaryMemoriesOpen[event.id] }" aria-hidden="true" />
                      本轮调用的临时记忆（{{ event.temporary_memories.length }}）
                    </button>
                    <div v-if="temporaryMemoriesOpen[event.id]" class="event-memory-list">
                      <article v-for="memory in event.temporary_memories" :key="memory.id || `${memory.kind}:${memory.task_kind || memory.topic || ''}`" class="event-memory-item">
                        <div class="event-memory-head">
                          <span class="badge">{{ temporaryMemoryKindLabel(memory.kind) }}</span>
                          <span v-if="memory.scope" class="badge">{{ memory.scope === "session" ? "会话共享" : "用户私有" }}</span>
                          <strong>{{ memory.task_kind || memory.topic || "当前会话状态" }}</strong>
                          <span v-if="memory.version" class="badge">v{{ memory.version }}</span>
                        </div>
                        <pre>{{ temporaryMemoryContent(memory.content) }}</pre>
                        <div class="event-memory-meta muted mono">
                          <span v-if="memory.expires_at">到期 {{ formatDate(memory.expires_at) }}</span>
                          <span v-if="memory.source_message_id" :title="memory.source_message_id">来源消息 {{ compactID(memory.source_message_id) }}</span>
                        </div>
                      </article>
                    </div>
                  </section>
                  <div v-if="traceLoading[event.id]" class="debug-trace-empty muted">正在读取调试记录</div>
                  <div v-else-if="(traceSteps[event.id]?.length ?? 0) === 0" class="debug-trace-empty muted">
                    {{ traceEmptyReason[event.id] || "这条事件没有调试记录。" }}
                  </div>
                  <ol v-else class="debug-trace-list">
                    <li v-for="(step, index) in visibleTraceSteps(traceSteps[event.id] ?? [])" :key="step.id" class="debug-trace-step">
                      <div class="debug-step-header">
                        <span class="debug-step-index mono">{{ index + 1 }}</span>
                        <strong>{{ tracePhaseLabel(step) }}</strong>
                        <span class="muted mono">{{ formatClock(step.created_at) }}</span>
                        <span v-if="traceDuration(step)" class="muted">{{ traceDuration(step) }}</span>
                      </div>
                      <p v-if="traceSummary(step)" class="debug-step-summary">{{ traceSummary(step) }}</p>
                      <div v-if="step.action === 'cross_group_context' && traceJSON(step, 'selected_messages')" class="debug-payload">
                        <span>补入历史的消息</span>
                        <pre>{{ traceJSON(step, "selected_messages") }}</pre>
                      </div>
                      <div v-if="traceJSON(step, 'request')" class="debug-payload">
                        <span>模型请求上下文</span>
                        <pre>{{ traceJSON(step, "request") }}</pre>
                      </div>
                      <div v-if="traceJSON(step, 'response')" class="debug-payload">
                        <span>模型响应</span>
                        <pre>{{ traceJSON(step, "response") }}</pre>
                      </div>
                      <details v-if="traceToolNames(step).length" class="debug-payload debug-tools">
                        <summary>可用工具 {{ traceToolNames(step).length }} 个</summary>
                        <p class="mono">{{ traceToolNames(step).join("、") }}</p>
                      </details>
                      <div v-if="traceText(step, 'notice')" class="debug-payload">
                        <span>{{ traceMetadata(step).notice_sent ? "发进聊天的提示" : "未发出的提示" }}</span>
                        <pre>{{ traceText(step, "notice") }}</pre>
                      </div>
                      <div v-if="traceSearchAPIs(step)" class="debug-payload">
                        <span>搜索 API</span>
                        <pre>{{ traceSearchAPIs(step) }}</pre>
                      </div>
                      <div v-if="traceJSON(step, 'tool_input')" class="debug-payload">
                        <span>工具参数</span>
                        <pre>{{ traceJSON(step, "tool_input") }}</pre>
                      </div>
                      <div v-if="traceText(step, 'tool_output')" class="debug-payload">
                        <span>工具结果</span>
                        <pre>{{ traceText(step, "tool_output") }}</pre>
                      </div>
                      <div v-if="traceText(step, 'error')" class="debug-payload err">
                        <span>错误</span>
                        <pre>{{ traceText(step, "error") }}</pre>
                      </div>
                    </li>
                  </ol>
                </div>
              </div>
            </div>
            </article>
          </template>
        </div>

        <div v-else-if="loading" class="event-detail-list" role="status" aria-label="正在加载事件">
          <div class="event-date-separator" aria-hidden="true"><SkeletonBlock width="48px" height="18px" /></div>
          <article v-for="n in 4" :key="n" class="event-detail-row" aria-hidden="true">
            <div class="event-detail-time"><SkeletonBlock width="64px" height="20px" /></div>
            <div class="event-detail-main">
              <div class="event-detail-meta">
                <SkeletonBlock v-for="badge in 3" :key="badge" width="58px" height="22px" />
                <div class="event-sender-row">
                  <span class="event-sender"><SkeletonBlock width="20px" height="20px" rounded /><SkeletonBlock width="120px" height="20px" /></span>
                  <SkeletonBlock width="96px" height="20px" />
                </div>
              </div>
              <div class="event-detail-message"><SkeletonBlock width="70%" height="23px" /></div>
              <div class="event-decision">
                <SkeletonBlock width="16px" height="16px" />
                <div class="skeleton-copy"><SkeletonBlock width="80px" height="18px" /><SkeletonBlock width="90%" height="20px" /><SkeletonBlock class="skeleton-mobile-line" width="65%" height="20px" /></div>
              </div>
              <div v-if="n % 2" class="event-detail-reply event-reply-skeleton skeleton-copy">
                <SkeletonBlock width="80px" height="18px" /><SkeletonBlock width="85%" height="20px" /><SkeletonBlock class="skeleton-mobile-line" width="70%" height="20px" />
              </div>
              <div v-if="n % 2" class="event-delivery quiet"><SkeletonBlock width="14px" height="14px" /><SkeletonBlock width="100px" height="18px" /></div>
              <div class="event-technical"><SkeletonBlock v-for="item in 3" :key="item" width="120px" height="17px" /></div>
              <div class="event-debug-trace"><SkeletonBlock width="205px" height="36px" /></div>
            </div>
          </article>
        </div>
        <EmptyState v-else :title="emptyStateTitle" hint="切换处理结果或时间范围，或等待机器人收到新消息">
          <template #icon><Activity :size="20" aria-hidden="true" /></template>
        </EmptyState>

        <div v-if="hasMore" class="event-load-more">
          <button class="btn" type="button" :disabled="loadingMore" @click="load(false)">
            <LoaderCircle v-if="loadingMore" :size="15" class="spin" aria-hidden="true" />
            <ChevronDown v-else :size="15" aria-hidden="true" />
            加载更多
          </button>
        </div>
      </section>
    </div>

    <Teleport to="body">
      <div v-if="activeImage" class="event-image-lightbox" role="presentation" @click.self="closeImage">
        <div class="event-image-lightbox-dialog" role="dialog" aria-modal="true" :aria-label="activeImage.alt">
          <div class="event-image-lightbox-header">
            <span>{{ activeImage.alt }}</span>
            <button class="btn ghost icon-only small" type="button" aria-label="关闭原图" title="关闭" @click="closeImage">
              <X :size="17" aria-hidden="true" />
            </button>
          </div>
          <div class="event-image-lightbox-body">
            <img :src="activeImage.url" :alt="activeImage.alt" />
          </div>
        </div>
      </div>
    </Teleport>

    <Modal
      v-if="contextOpen && (contextBudget || residentContext)"
      :title="`上下文占比${contextScopeLabel}`"
      wide
      @close="contextOpen = false"
    >
      <p class="card-sub context-budget-intro">
        <template v-if="contextBudget">
          窗口 {{ formatNumber(contextBudget.context_window) }} token<template v-if="contextBudget.context_window_fallback">（模型配置里没填窗口，这是默认值，不是模型的真实上限）</template>，各层合计
          {{ formatNumber(contextBudget.allocated) }}，其余留给系统提示、当前消息、工具结果与输出。
        </template>
        <template v-if="residentContext">
          常驻内容合计约 {{ formatNumber(residentContext.total_tokens) }} token，工具开销会随权限和插件开关变化。
        </template>
      </p>
      <!-- 这里只说「这一轮长什么样」，改在机器人配置里：看见代价的地方给入口，
           但不在排查现场编辑配置。 -->
      <p class="card-sub">
        主聊天每一步都带上当前发言者可用的全部工具。要调整延迟加载任务的工具名单或常驻 Skill，请到
        <a href="#" @click.prevent="openContextSettings">机器人 → 能力</a>。
      </p>
      <template v-if="contextBudget">
        <div class="budget-bar" role="img" :aria-label="`各层合计 ${contextBudget.allocated} token，留白 ${contextBudget.headroom} token`">
          <span
            v-for="segment in contextBudgetSegments"
            :key="segment.key"
            class="budget-slice"
            :class="`budget-slice-${segment.key}`"
            :style="{ width: `${segment.percent}%` }"
            :title="`${segment.label} ${segment.tokens} token`"
          ></span>
          <span class="budget-slice budget-slice-headroom" :style="{ width: `${contextBudgetHeadroomPercent}%` }"></span>
        </div>
        <ul class="budget-legend">
          <li v-for="layer in contextBudget.layers" :key="layer.key">
            <span class="budget-dot" :class="`budget-slice-${layer.key}`" aria-hidden="true"></span>
            <span class="budget-legend-label">{{ layer.label }}</span>
            <span class="budget-legend-value mono">{{ formatNumber(layer.tokens) }}</span>
            <span class="budget-legend-foot">{{ contextBudgetLayerFoot(layer) }}</span>
          </li>
          <li>
            <span class="budget-dot budget-slice-headroom" aria-hidden="true"></span>
            <span class="budget-legend-label">留白</span>
            <span class="budget-legend-value mono">{{ formatNumber(contextBudget.headroom) }}</span>
            <span class="budget-legend-foot">系统提示 / 当前消息 / 工具结果 / 输出</span>
          </li>
        </ul>
      </template>

      <!-- 预算分配是按配置算的「重新组装时长什么样」。续接时历史在前缀里一路累积，实际
           请求比它大得多，所以紧跟着放最近实际发出去的请求，两者对着看。 -->
      <div v-if="recentRequests" class="resident-section">
        <h3 class="resident-title">最近实际请求</h3>
        <p class="resident-intro muted">
          最近 {{ recentRequests.turns }} 轮主回复（一天内），共调用模型 {{ recentRequests.requests }} 次。续接时历史留在前缀里累积，实际请求会比上面的预算分配大。
        </p>
        <ul class="budget-legend request-stats">
          <li>
            <span class="budget-legend-label">每轮首次请求（中位）</span>
            <span class="budget-legend-value mono">{{ formatNumber(recentRequests.first_input_median) }}</span>
            <span class="budget-legend-foot">最大 {{ formatNumber(recentRequests.first_input_max) }} token</span>
          </li>
          <li>
            <span class="budget-legend-label">缓存占比</span>
            <span class="budget-legend-value mono">{{ formatPercentValue(recentRequests.first_cached_percent) }}</span>
            <span class="budget-legend-foot">每轮首次请求；含工具步骤 {{ formatPercentValue(recentRequests.all_cached_percent) }}</span>
          </li>
          <li>
            <span class="budget-legend-label">没命中缓存</span>
            <span class="budget-legend-value mono">{{ recentRequests.misses }} 轮</span>
            <span class="budget-legend-foot">首次请求命中不到三成</span>
          </li>
        </ul>
      </div>

      <!-- 上面是「窗口怎么切的」，下面是「每轮实际被灌了什么」。放在同一个弹窗里，
           因为看的人问的本来就是同一个问题：这点占比到底装了些什么东西。 -->
      <div v-if="residentContext && residentContext.blocks.length" class="resident-section">
        <h3 class="resident-title">常驻内容</h3>
        <p class="resident-intro muted">{{ residentContext.note }}</p>
        <ul class="resident-list">
          <li v-for="block in residentContext.blocks" :key="block.key" class="resident-item">
            <button
              type="button"
              class="resident-head"
              :aria-expanded="expandedResidentBlocks.has(block.key)"
              @click="toggleResidentBlock(block.key)"
            >
              <ChevronDown :size="14" class="resident-caret" :class="{ open: expandedResidentBlocks.has(block.key) }" aria-hidden="true" />
              <!-- 和上面比例条同层的块用同一个色点，看的人一眼对得上是哪一段。 -->
              <span class="budget-dot" :class="`budget-slice-${block.key}`" aria-hidden="true"></span>
              <span class="resident-label">{{ block.label }}</span>
              <span class="resident-tokens mono">{{ block.content ? `${formatNumber(block.tokens)} token` : "空" }}</span>
              <span v-if="block.budget" class="resident-budget muted">配额 {{ formatNumber(block.budget) }}</span>
            </button>
            <p v-if="block.note" class="resident-note muted">{{ block.note }}</p>
            <pre v-if="expandedResidentBlocks.has(block.key) && block.content" class="resident-body">{{ block.content }}</pre>
            <p v-else-if="expandedResidentBlocks.has(block.key)" class="resident-body muted">这一块当前是空的，本轮不会注入任何内容。</p>
          </li>
        </ul>
      </div>
    </Modal>
  </div>
</template>

<script setup lang="ts">
import { computed, inject, nextTick, onActivated, onBeforeUnmount, onDeactivated, onMounted, ref, watch } from "vue";
import { simulationPlatform, simulationPlatforms } from "../lib/observation";
import ObservationLab from "../components/ObservationLab.vue";
import { botScope } from "../lib/bot-scope";
import type { Component } from "vue";
import {
  Activity,
  CheckCircle2,
  ChevronDown,
  ChevronRight,
  Gauge,
  History,
  ImageOff,
  LoaderCircle,
  MessageCircle,
  MessageCircleOff,
  MessageCircleReply,
  PieChart,
  RefreshCw,
  RotateCcw,
  Reply,
  Search,
  Sigma,
  Send,
  TimerReset,
  TriangleAlert,
  X
} from "@lucide/vue";
import {
  getAssistantEventTrace,
  getAssistantEvents,
  requestBotBackfill,
  retryAssistantEvent,
  retryFailedAssistantEvents,
  type AppLogEntry,
  type AssistantEventDetail,
  type AssistantEventMemory,
  type AssistantEventRecall,
  type AssistantEventDelivery,
  type AssistantEventSubtask,
  type AssistantEventRange,
  type AssistantEventResultFilter,
  type AssistantEventsResponse,
  type AssistantContextBudgetLayer
} from "../api";
import { formatClock, formatNumber, formatTime } from "../lib/format";
import { cacheUtilization, eventPurposeTokens, groupCacheByPurpose } from "../lib/llm-usage";
import { askConfirm } from "../lib/confirm";
import { compactID, displayMessageText, displayChatIdentity } from "../lib/message-display";
import { demoStickerImage } from "../demo/demo-sticker-image";
import { currentView, navigate, viewQuery } from "../router";
import { recordsActionsHost } from "../lib/records-actions";
import { onLiveEvent, stream } from "../lib/stream";
import { createLiveEventSync, hasUnlistedNewest, isSameLiveEvent, type LiveEventRef } from "../lib/live-events";
import { toastError, toastSuccess } from "../lib/toast";
import EmptyState from "../components/EmptyState.vue";
import Modal from "../components/Modal.vue";
import SkeletonBlock from "../components/SkeletonBlock.vue";
import AppSelect, { type AppSelectOption } from "../components/AppSelect.vue";
import DateRangePicker from "../components/DateRangePicker.vue";

// 常用四档平铺，其余跨度、自定义日期与全部时间收进下拉框，避免窄栏撑出横向滚动条。
const quickRangeOptions: Array<{ value: AssistantEventRange; label: string }> = [
  { value: "today", label: "今日" },
  { value: "24h", label: "24h" },
  { value: "7d", label: "7 天" },
  { value: "30d", label: "30 天" }
];

const extraRangeOptions: AppSelectOption[] = [
  { value: "1h", label: "最近 1 小时" },
  { value: "12h", label: "最近 12 小时" },
  { value: "90d", label: "最近 90 天" },
  { value: "365d", label: "近一年" },
  { value: "custom", label: "自定义日期" },
  { value: "all", label: "全部时间" }
];

const extraRangeSet = new Set<AssistantEventRange>(["1h", "12h", "90d", "365d", "custom", "all"]);
const validEventRanges = new Set<AssistantEventRange>(["today", "1h", "12h", "24h", "7d", "30d", "90d", "365d", "custom", "all"]);
const validEventResults = new Set<AssistantEventResultFilter>(["all", "replied", "not_replied", "processing", "pending", "error", "notice"]);

const resultOptions: Array<{ value: AssistantEventResultFilter; label: string }> = [
  { value: "all", label: "全部" },
  { value: "replied", label: "已回复" },
  { value: "not_replied", label: "未回复" },
  { value: "processing", label: "处理中" },
  { value: "pending", label: "等待处理" },
  { value: "error", label: "处理异常" },
  { value: "notice", label: "通知" }
];

const selectedRange = ref<AssistantEventRange>("24h");
const extraRangeValue = computed(() => (extraRangeSet.has(selectedRange.value) ? selectedRange.value : ""));
const customFrom = ref("");
const customTo = ref("");
const datePickerSignal = ref(0);
const exactSince = ref("");
const exactUntil = ref("");
const selectedResult = ref<AssistantEventResultFilter>("all");
const selectedGroup = ref("");
const pendingFlashEventID = ref("");
// 搜索按回车提交，不做输入即查：事件表没有全文索引，每敲一个字就查一次
// 既慢又会把结果刷得跳来跳去。
const searchDraft = ref("");
const searchTerm = ref("");

// 换了机器人就重新拉：事件按 profile 在服务端过滤，前端筛没有意义（分页会漏）。
watch(botScope, () => {
  closeObservation();
  if (currentView.value === "events") void load(true);
});
const events = ref<AssistantEventDetail[]>([]);
// 撤回通知原先单独占一行：撤机器人回复的只写得出「某某撤回了 Diana 的消息」，
// 群友撤自己的消息也多出一行，原消息那行却看不出被撤过。后端已经把撤回挂到原消息
// 或原回复上，这里把那一行藏掉；原消息还没翻到时照常显示，信息不会丢。
const visibleEvents = computed(() => {
  const merged = new Set<string>();
  for (const event of events.value) {
    for (const recall of event.recalls ?? []) merged.add(recallKey(event.group_id, recall.message_id));
  }
  if (merged.size === 0) return events.value;
  return events.value.filter((event) => !(isRecallEvent(event) && merged.has(recallKey(event.group_id, event.message_id))));
});
const response = ref<AssistantEventsResponse | null>(null);
const summaryResponse = ref<AssistantEventsResponse | null>(null);
const summaryLoading = ref(false);
const page = ref(1);
const loading = ref(true);
const loadingMore = ref(false);
const EVENT_PAGE_SIZE = 30;
const REACTIVATE_REFRESH_INTERVAL_MS = 30_000;
// 同一条事件连续推送合并后再重拉；调用链一轮能写几十步。
const LIVE_EVENT_SYNC_DELAY_MS = 800;
let lastLoadedAt = 0;

function memoryKindLabel(kind?: string): string {
  const labels: Record<string, string> = {
    fact: "事实", preference: "偏好", episode: "情景", instruction: "长期要求",
    summary: "摘要", thread: "会话状态"
  };
  return labels[kind ?? ""] ?? kind ?? "记忆";
}

function temporaryMemoryKindLabel(kind?: string): string {
  if (kind === "private_thread_state") return "私有任务状态";
  if (kind === "session_thread") return "会话线程便签";
  return kind || "临时记忆";
}

function temporaryMemoryContent(content: unknown): string {
  if (typeof content === "string") return content;
  try {
    return JSON.stringify(content, null, 2);
  } catch {
    return String(content ?? "");
  }
}

function formatMemoryScore(value: number): string {
  return `${Math.round(value * 100)}%`;
}
// 记忆块默认收起：一条消息动辄召回十来条长期记忆，全展开会把事件本身挤出屏幕。
const memoriesOpen = ref<Record<string, boolean>>({});
const temporaryMemoriesOpen = ref<Record<string, boolean>>({});
const observing = ref(false);
const observedID = ref("");
const observationError = ref("");
const observedEvent = computed(() => events.value.find(event => event.id === observedID.value));
const observedSteps = computed(() => visibleTraceSteps(traceSteps.value[observedID.value] ?? []));
function closeObservation() {
  observing.value = false;
  observedID.value = "";
  observationError.value = "";
}
function observe(event?: AssistantEventDetail) {
  observedID.value = event?.id ?? "";
  observationError.value = "";
  observing.value = true;
  if (event && !traceLoading.value[event.id]) void fetchTrace(event, !traceLoaded.value[event.id]);
}
const traceOpen = ref<Record<string, boolean>>({});
const subtaskTraceOpen = ref<Record<string, boolean>>({});
const traceLoading = ref<Record<string, boolean>>({});
const traceLoaded = ref<Record<string, boolean>>({});
const traceSteps = ref<Record<string, AppLogEntry[]>>({});
const traceEmptyReason = ref<Record<string, string>>({});
const demoImages = import.meta.env.VITE_DEMO_MODE === "true";
const failedImages = ref<Record<string, boolean>>({});
const activeImage = ref<{ url: string; alt: string } | null>(null);
const pendingLiveEvents = ref(false);
let loadGeneration = 0;
let eventsAbort: AbortController | undefined;

const summary = computed(() => ({
  total: summaryResponse.value?.total ?? 0,
  replied: summaryResponse.value?.replied ?? 0,
  not_replied: summaryResponse.value?.not_replied ?? 0,
  processing: summaryResponse.value?.processing ?? 0,
  pending: summaryResponse.value?.pending ?? 0,
  errors: summaryResponse.value?.errors ?? 0,
  notices: summaryResponse.value?.notices ?? 0,
  llm_calls: summaryResponse.value?.llm_calls ?? 0,
  input_tokens: summaryResponse.value?.input_tokens ?? 0,
  output_tokens: summaryResponse.value?.output_tokens ?? 0,
  total_tokens: summaryResponse.value?.total_tokens ?? 0,
  cached_input_tokens: summaryResponse.value?.cached_input_tokens ?? 0,
  cache_rate_input_tokens: summaryResponse.value?.cache_rate_input_tokens ?? summaryResponse.value?.input_tokens ?? 0,
  cache_rate_cached_input_tokens: summaryResponse.value?.cache_rate_cached_input_tokens ?? summaryResponse.value?.cached_input_tokens ?? 0,
  llm_duration_ms: summaryResponse.value?.llm_duration_ms ?? 0,
  output_tokens_per_second: summaryResponse.value?.output_tokens_per_second ?? 0,
  avg_ttft_ms: summaryResponse.value?.avg_ttft_ms ?? 0,
  ttft_calls: summaryResponse.value?.ttft_calls ?? 0,
  usage_missing_calls: summaryResponse.value?.usage_missing_calls ?? 0
}));
const hasMore = computed(() => response.value?.has_more ?? false);
const filteredTotal = computed(() => summaryResponse.value?.filtered_total ?? summary.value.total);
const rangeDescription = computed(() => {
  if (selectedRange.value === "custom" && (customFrom.value || customTo.value)) {
    return `${customFrom.value || "起点"} ~ ${customTo.value || "今天"}`;
  }
  const labels: Record<AssistantEventRange, string> = {
    today: "今日",
    "1h": "最近 1 小时",
    "12h": "最近 12 小时",
    "24h": "最近 24 小时",
    "7d": "最近 7 天",
    "30d": "最近 30 天",
    "90d": "最近 90 天",
    "365d": "近一年",
    custom: "自定义范围",
    all: "全部时间"
  };
  return labels[selectedRange.value] ?? "当前范围";
});
const selectedResultLabel = computed(() => resultOptions.find((item) => item.value === selectedResult.value)?.label ?? "全部");
const resultCountText = computed(() => {
  const prefix = selectedResult.value === "all" ? "已显示" : selectedResultLabel.value;
  return summaryResponse.value ? `${prefix} ${formatNumber(events.value.length)} / ${formatNumber(filteredTotal.value)}` : `${prefix} ${formatNumber(events.value.length)}`;
});
const emptyStateTitle = computed(() => selectedResult.value === "all" ? "当前范围没有事件" : `当前范围没有${selectedResultLabel.value}事件`);
// 按状态拆开的计数（已回复 / 未回复 / 等待处理 / 异常 / 通知）在上面的筛选标签里
// 已经逐项列出，而且点了还能筛。这里只补标签给不出的东西：统计范围和回复率。
const eventBreakdown = computed(() => {
  const messageTotal = summary.value.total - summary.value.notices;
  if (messageTotal <= 0) return `${rangeDescription.value} · 暂无处理记录`;
  const rate = Math.round((summary.value.replied / messageTotal) * 100);
  const parts = [rangeDescription.value, `回复率 ${rate}%`];
  if (summary.value.processing > 0) parts.push(`${formatNumber(summary.value.processing)} 条处理中`);
  if (summary.value.pending > 0) parts.push(`${formatNumber(summary.value.pending)} 条等待处理`);
  return parts.join(" · ");
});
const tokenBreakdown = computed(() => {
  // 命中率剔除发送前审核和回复触发判断：它们请求短、几乎不复用前缀，混进来会把
  // 主回复这些长请求的命中率拉低。各用途的命中率在仪表盘的「按使用方式」明细里。
  const cached = cacheHitRate(summary.value.cache_rate_cached_input_tokens, summary.value.cache_rate_input_tokens);
  // 缓存命中率原本独占一张卡，但它的分母就是这里的「输入」，拆成两张只是把同一个
  // 数字写两遍。挂在输入后面，命中多少一眼就能对上。
  const input = cached === null
    ? `输入 ${formatNumber(summary.value.input_tokens)}`
    : `输入 ${formatNumber(summary.value.input_tokens)}（缓存命中 ${Math.round(cached * 100)}%${cacheRateNote(summary.value.cache_rate_input_tokens, summary.value.input_tokens)}）`;
  const missing = summary.value.usage_missing_calls > 0 ? `，其中 ${formatNumber(summary.value.usage_missing_calls)} 次上游未报用量` : "";
  return `${input} / 输出 ${formatNumber(summary.value.output_tokens)} · ${formatNumber(summary.value.llm_calls)} 次调用${missing}`;
});

// 速率算的是输出 token / 模型墙钟耗时。这里不叫 TTFT——回复链路走的是非流式
// Generate，整份回复一次到达，没有「首 token」这个时刻可测。
const throughputText = computed(() => {
  if (summary.value.output_tokens_per_second <= 0) return "—";
  return `${summary.value.output_tokens_per_second.toFixed(1)} tok/s`;
});

const throughputFoot = computed(() => {
  if (summary.value.llm_duration_ms <= 0) {
    // 判的是「没有耗时数据」，不是「没有调用」。调用次数就在旁边那张卡上，
    // 这里再说一句「没有模型调用」会自相矛盾。
    return summary.value.llm_calls > 0 ? "暂无耗时样本" : "当前范围没有模型调用";
  }
  // 输出 token 总量在上一张卡里，这里不再重复，只留速率本身的分母和 TTFT。
  const base = `模型耗时 ${formatDurationMS(summary.value.llm_duration_ms)}`;
  // TTFT 只有开了流式、且底层没退化成非流式时才有样本；没样本就不提，
  // 免得显示成「首 token 0ms」这种看着正常实际是缺数据的东西。
  if (summary.value.ttft_calls > 0) {
    return `${base} · 首 token ${formatDurationMS(summary.value.avg_ttft_ms)}`;
  }
  return base;
});

// 毫秒转成人读得懂的长度。跨度可能从几百毫秒到几小时（一个范围的累计耗时）。
function formatDurationMS(ms: number): string {
  if (ms <= 0) return "0s";
  if (ms < 1000) return `${Math.round(ms)}ms`;
  const seconds = ms / 1000;
  if (seconds < 60) return `${seconds.toFixed(1)}s`;
  const minutes = Math.floor(seconds / 60);
  if (minutes < 60) return `${minutes}m${Math.round(seconds % 60)}s`;
  return `${Math.floor(minutes / 60)}h${minutes % 60}m`;
}

// 命中的部分本来就算在输入 token 里，不是额外的量，所以分母是输入而不是总量。
// 供应商按缓存命中打折计价，这个比例直接对应省下来的钱。
function cacheHitRate(cached: number, input: number): number | null {
  if (input <= 0) return null;
  return Math.min(1, cached / input);
}

// 有审核或触发判断的调用被剔除时才注明口径，不然每行都多一截字。
function cacheRateNote(rateInput: number, input: number): string {
  return rateInput < input ? "，不含审核和触发判断" : "";
}

// 按主回复、回复判断、发送前审核分开看命中率：主回复续接后能到九成以上，审核和
// 判断几乎不命中，合在一起只剩一个说明不了问题的平均数。
function eventPurposeCacheText(event: AssistantEventDetail): string {
  const groups = groupCacheByPurpose(event.purposes ?? []);
  if (groups.length === 0) return "";
  return groups
    .map((item) => `${item.label} ${cacheUtilization(item.cached_input_tokens, item.input_tokens)}${item.calls > 1 ? `（${item.calls} 次）` : ""}`)
    .join(" · ");
}

// 老数据没有分用途的 total_tokens，只列名字和次数。
function eventPurposeTokensText(event: AssistantEventDetail): string {
  return eventPurposeTokens(event.purposes ?? [])
    .map((item) => `${item.label}${item.total_tokens ? ` ${formatNumber(item.total_tokens)}` : ""}${item.calls > 1 ? `（${item.calls} 次）` : ""}`)
    .join(" · ");
}

function eventCacheHitText(event: AssistantEventDetail): string {
  if (!event.cached_input_tokens) return "";
  const rateInput = event.cache_rate_input_tokens ?? event.input_tokens ?? 0;
  const rate = cacheHitRate(event.cache_rate_cached_input_tokens ?? event.cached_input_tokens, rateInput);
  if (rate === null) return `缓存命中 ${formatNumber(event.cached_input_tokens)}`;
  return `缓存命中 ${formatNumber(event.cached_input_tokens)}（${Math.round(rate * 100)}%${cacheRateNote(rateInput, event.input_tokens || 0)}）`;
}

function platformLabel(platform: string): string {
  return simulationPlatforms[simulationPlatform(platform)] || platform;
}

function imageKey(event: AssistantEventDetail, imageIndex: number): string {
  return `${event.id}:${imageIndex}`;
}

function eventImageURL(event: AssistantEventDetail, imageIndex: number): string {
  return `/api/assistant/events/${encodeURIComponent(event.id)}/images/${imageIndex}`;
}

function eventImageThumbnailURL(event: AssistantEventDetail, imageIndex: number): string {
  return `${eventImageURL(event, imageIndex)}?thumbnail=1`;
}

function imageSummary(summary?: string): string {
  return (summary ?? "").replace(/^\[|\]$/g, "").trim();
}

function imageAlt(imageIndex: number, summary?: string): string {
  const label = imageSummary(summary);
  return label ? `图片 ${imageIndex}：${label}` : `消息图片 ${imageIndex}`;
}

function imageAriaLabel(imageIndex: number, summary?: string): string {
  return `${imageAlt(imageIndex, summary)}，点击查看原图`;
}

function openImage(event: AssistantEventDetail, imageIndex: number, summary?: string): void {
  activeImage.value = { url: eventImageURL(event, imageIndex), alt: imageAlt(imageIndex, summary) };
}

// 机器人这一轮发出去的图（表情包、插件直发的图）。序号从 1 开始，和接口一致。
// 演示模式没有后端，<img> 又绕过 fetch 拦截，出站图换成按事件生成的示意图。
function eventOutboundImageURL(event: AssistantEventDetail, index: number): string {
  if (demoImages) return demoStickerImage(demoImageSeed(`${event.id}:${index}`));
  return `/api/assistant/events/${encodeURIComponent(event.id)}/outbound-images/${index}`;
}

function eventOutboundImageThumbnailURL(event: AssistantEventDetail, index: number): string {
  const url = eventOutboundImageURL(event, index);
  return demoImages ? url : `${url}?thumbnail=1`;
}

function demoImageSeed(value: string): string {
  let seed = 0;
  for (const char of value) seed = (seed * 31 + char.charCodeAt(0)) >>> 0;
  return seed.toString(16).padStart(8, "0");
}

function outboundImageKey(event: AssistantEventDetail, index: number): string {
  return `${event.id}:out:${index}`;
}

function outboundImageAlt(index: number, label?: string): string {
  return label ? `发出的图片 ${index}：${label}` : `发出的图片 ${index}`;
}

function openOutboundImage(event: AssistantEventDetail, index: number, label?: string): void {
  activeImage.value = { url: eventOutboundImageURL(event, index), alt: outboundImageAlt(index, label) };
}

function markOutboundImageFailed(event: AssistantEventDetail, index: number): void {
  failedImages.value = { ...failedImages.value, [outboundImageKey(event, index)]: true };
}

function closeImage(): void {
  activeImage.value = null;
}

function onImageKeydown(event: KeyboardEvent): void {
  if (event.key === "Escape" && activeImage.value) closeImage();
}

function markImageFailed(event: AssistantEventDetail, imageIndex: number): void {
  failedImages.value = { ...failedImages.value, [imageKey(event, imageIndex)]: true };
}

function resultOptionCount(result: AssistantEventResultFilter): number {
  if (result === "all") return summary.value.total;
  if (result === "replied") return summary.value.replied;
  if (result === "not_replied") return summary.value.not_replied;
  if (result === "processing") return summary.value.processing;
  if (result === "pending") return summary.value.pending;
  if (result === "notice") return summary.value.notices;
  return summary.value.errors;
}

function isNoticeEvent(event: AssistantEventDetail): boolean {
  return event.decision === "notice" || event.kind === "notice";
}

function isRecallEvent(event: AssistantEventDetail): boolean {
  return event.sub_type === "group_recall" || event.sub_type === "friend_recall";
}

function eventHasTelegramProbeRecall(event: AssistantEventDetail): boolean {
  return Boolean(event.recalls?.some((recall) => recall.operator_role === "telegram_recall_probe"));
}

// 身份取值现在是平台无关的 group_*（后端 GroupRole）。老库里的事件仍存着各平台
// 的原始说法，所以两套键都要认，否则历史记录会退化成显示英文原文。
const groupRoleLabels: Record<string, string> = {
  group_owner: "群主",
  group_admin: "管理员",
  group_member: "群成员",
  owner: "群主",
  admin: "管理员",
  member: "群成员",
  creator: "群主",
  administrator: "管理员"
};

function recallRoleLabel(role?: string): string {
  const key = (role ?? "").trim();
  const labels: Record<string, string> = {
    ...groupRoleLabels,
    bot: "机器人",
    history_backfill: "断线回补",
    telegram_recall_probe: "Telegram 按需探测"
  };
  return labels[key] ?? key;
}

function eventAnchorID(event: AssistantEventDetail): string {
  return `event-${event.id}`;
}

function outboundIDs(event: AssistantEventDetail): string[] {
  return (event.outbound_message_id ?? "").split(",").map((id) => id.trim()).filter(Boolean);
}

// 被引用的消息如果就在已加载的列表里，找出它那一行：可能是群友的入站消息，也可能
// 是机器人自己发出去的某句回复（挂在触发它的那条事件上）。
const quoteTargets = computed(() => {
  const byMessage = new Map<string, AssistantEventDetail>();
  for (const event of visibleEvents.value) {
    if (event.message_id && !isNoticeEvent(event)) byMessage.set(recallKey(event.group_id, event.message_id), event);
    for (const id of outboundIDs(event)) byMessage.set(recallKey(event.group_id, `out:${id}`), event);
  }
  return byMessage;
});

function quoteTarget(event: AssistantEventDetail): AssistantEventDetail | undefined {
  const id = event.quote?.message_id;
  if (!id) return undefined;
  const target = quoteTargets.value.get(recallKey(event.group_id, id)) ?? quoteTargets.value.get(recallKey(event.group_id, `out:${id}`));
  return target && target.id !== event.id ? target : undefined;
}

function quoteRepliesToBot(event: AssistantEventDetail): boolean {
  const id = event.quote?.message_id;
  return Boolean(id && quoteTarget(event) && outboundIDs(quoteTarget(event)!).includes(id));
}

function quoteSender(event: AssistantEventDetail): string {
  const quote = event.quote;
  if (!quote) return "";
  if (quoteRepliesToBot(event)) return "回复机器人";
  const name = quote.sender_name?.trim() || quote.user_id?.trim();
  return name ? `回复 ${name}` : "回复一条消息";
}

const flashedEventID = ref("");
let flashTimer: ReturnType<typeof setTimeout> | undefined;

function jumpToQuote(event: AssistantEventDetail): void {
  const target = quoteTarget(event);
  if (!target) return;
  document.getElementById(eventAnchorID(target))?.scrollIntoView({ behavior: "smooth", block: "center" });
  flashedEventID.value = target.id;
  clearTimeout(flashTimer);
  flashTimer = setTimeout(() => { flashedEventID.value = ""; }, 1600);
}

function recallKey(groupID?: string, messageID?: string): string {
  return `${groupID ?? ""}\u0000${messageID ?? ""}`;
}

function replyRecallText(event: AssistantEventDetail, recall: AssistantEventRecall): string {
  const outbound = outboundIDs(event);
  const position = outbound.length > 1 && outbound.includes(recall.message_id)
    ? `（共 ${outbound.length} 条消息中的第 ${outbound.indexOf(recall.message_id) + 1} 条）`
    : "";
  if (recall.operator_role === "telegram_recall_probe") return `Telegram 按需探测确认这条回复当前已不可访问${position}；实际删除时间、操作者和原因未知`;
  if (recall.operator_role === "history_backfill") return `断线回补确认这条回复已撤回${position}，平台历史接口未提供实际操作者`;
  if (recall.self_recall) return `机器人自己撤回了这条回复${position}`;
  const identity = [recall.operator_name?.trim(), recall.operator_id].filter(Boolean).join(" · ") || "未知操作者";
  const role = recallRoleLabel(recall.operator_role);
  return `${identity}${role ? `（${role}）` : ""} 撤回了这条回复${position}`;
}

// 撤回的消息号就是这条事件自己的，撤的是收到的这条消息，不是机器人的回复。
function isMessageRecall(event: AssistantEventDetail, recall: AssistantEventRecall): boolean {
  return Boolean(event.message_id) && recall.message_id === event.message_id;
}

function recallHeadline(event: AssistantEventDetail, recall: AssistantEventRecall): string {
  const target = isMessageRecall(event, recall) ? "消息" : "回复";
  return recall.operator_role === "telegram_recall_probe" ? `${target}已不可访问` : `${target}已撤回`;
}

function messageRecallText(event: AssistantEventDetail, recall: AssistantEventRecall): string {
  if (recall.operator_role === "telegram_recall_probe") return "Telegram 按需探测确认这条消息当前已不可访问；实际删除时间、操作者和原因未知";
  if (recall.operator_role === "history_backfill") return "断线回补确认这条消息已撤回，平台历史接口未提供实际操作者";
  if (recall.self_recall) return "发送者撤回了这条消息";
  const identity = [recall.operator_name?.trim(), recall.operator_id].filter(Boolean).join(" · ") || "未知操作者";
  const role = recallRoleLabel(recall.operator_role);
  return `${identity}${role ? `（${role}）` : ""} 撤回了这条消息`;
}

function recallActorText(event: AssistantEventDetail): string {
  if (event.operator_role === "telegram_recall_probe") return "Telegram 按需探测确认消息当前已不可访问；实际删除时间、操作者和原因未知";
  if (event.operator_role === "history_backfill") return "断线回补确认消息已撤回，平台历史接口未提供实际操作者";
  const selfRecall = event.operator_id && event.operator_id === event.user_id;
  const name = event.operator_name?.trim() || (selfRecall ? event.sender_name?.trim() : "");
  const identity = [name, event.operator_id].filter(Boolean).join(" · ") || "未知操作者";
  const role = recallRoleLabel(event.operator_role);
  if (selfRecall) return `${identity} 撤回了自己的消息`;
  return `${identity}${role ? `（${role}）` : ""} 撤回了 ${event.sender_name?.trim() || event.user_id || "一名成员"} 的消息`;
}

function localDayStart(value: string): Date | null {
  const [year, month, day] = value.split("-").map(Number);
  return year && month && day ? new Date(year, month - 1, day) : null;
}

function formatLocalDateInput(iso: string): string {
  const date = new Date(iso);
  if (Number.isNaN(date.getTime())) return "";
  return `${date.getFullYear()}-${String(date.getMonth() + 1).padStart(2, "0")}-${String(date.getDate()).padStart(2, "0")}`;
}

function activeCustomBounds(): { since?: string; until?: string } | undefined {
  if (selectedRange.value !== "custom") return undefined;
  if (exactSince.value || exactUntil.value) {
    return { since: exactSince.value || undefined, until: exactUntil.value || undefined };
  }
  const from = localDayStart(customFrom.value);
  const to = localDayStart(customTo.value);
  if (to) to.setDate(to.getDate() + 1);
  if (!from && !to) return undefined;
  return { since: from?.toISOString(), until: to?.toISOString() };
}

function onCustomDateChange(): void {
  exactSince.value = "";
  exactUntil.value = "";
  events.value = [];
  response.value = null;
  void load(true);
}

async function scrollToPendingFlashEvent(): Promise<void> {
  const id = pendingFlashEventID.value;
  if (!id) return;
  await nextTick();
  const el = document.getElementById(`event-${id}`);
  if (el) {
    pendingFlashEventID.value = "";
    el.scrollIntoView({ behavior: "smooth", block: "center" });
    flashedEventID.value = id;
    clearTimeout(flashTimer);
    flashTimer = setTimeout(() => {
      flashedEventID.value = "";
    }, 2400);
  }
}

async function load(reset: boolean): Promise<void> {
  const generation = reset ? ++loadGeneration : loadGeneration;
  const requestedPage = reset ? 1 : page.value;
  const requestedRange = selectedRange.value;
  const requestedBounds = activeCustomBounds();
  const requestedResult = selectedResult.value;
  const requestedGroup = selectedGroup.value;
  const requestedSearch = searchTerm.value;
  const requestedProfile = botScope.value;
  if (reset) {
    eventsAbort?.abort();
    eventsAbort = new AbortController();
    // 已有列表时静默刷新，切页回来不再闪回骨架屏。
    loading.value = events.value.length === 0;
    page.value = 1;
    pendingLiveEvents.value = false;
    summaryResponse.value = null;
    summaryLoading.value = true;
    if (observedID.value) closeObservation();
    traceLoaded.value = {};
    traceOpen.value = {};
    subtaskTraceOpen.value = {};
  } else {
    loadingMore.value = true;
  }
  const signal = eventsAbort?.signal;
  try {
    const next = await getAssistantEvents(
      requestedRange,
      requestedResult,
      requestedPage,
      EVENT_PAGE_SIZE,
      requestedGroup.startsWith(USER_PREFIX) ? "" : requestedGroup.replace(GROUP_PREFIX, ""),
      requestedProfile,
      requestedGroup.startsWith(USER_PREFIX) ? requestedGroup.slice(USER_PREFIX.length) : "",
      requestedSearch,
      "list",
      signal,
      requestedBounds
    );
    if (generation !== loadGeneration) return;
    response.value = next;
    if (reset) {
      void getAssistantEvents(
        requestedRange,
        requestedResult,
        1,
        EVENT_PAGE_SIZE,
        requestedGroup.startsWith(USER_PREFIX) ? "" : requestedGroup.replace(GROUP_PREFIX, ""),
        requestedProfile,
        requestedGroup.startsWith(USER_PREFIX) ? requestedGroup.slice(USER_PREFIX.length) : "",
        requestedSearch,
        "summary",
        signal,
        requestedBounds
      )
        .then((stats) => { if (generation === loadGeneration) summaryResponse.value = stats; })
        .catch((error) => { if (generation === loadGeneration) toastError(error instanceof Error ? error.message : "统计加载失败"); })
        .finally(() => { if (generation === loadGeneration) summaryLoading.value = false; });
    }
    if (reset) {
      events.value = next.events;
      lastLoadedAt = Date.now();
    } else {
      const seen = new Set(events.value.map((item) => item.id));
      events.value = [...events.value, ...next.events.filter((item) => !seen.has(item.id))];
    }
    page.value = next.has_more ? next.page + 1 : next.page;
    void scrollToPendingFlashEvent();
  } catch (error) {
    if (generation === loadGeneration) {
      summaryLoading.value = false;
      toastError(error instanceof Error ? error.message : "事件加载失败");
    }
  } finally {
    if (generation === loadGeneration) {
      loading.value = false;
      loadingMore.value = false;
    }
  }
}

function selectRange(value: AssistantEventRange): void {
  if (value === "custom") {
    if (!customFrom.value && !customTo.value && !exactSince.value && !exactUntil.value) {
      const now = new Date();
      const weekAgo = new Date(now.getTime() - 6 * 86_400_000);
      customFrom.value = formatLocalDateInput(weekAgo.toISOString());
      customTo.value = formatLocalDateInput(now.toISOString());
    }
    datePickerSignal.value++;
  }
  if (selectedRange.value === value) return;
  selectedRange.value = value;
  if (value !== "custom") {
    exactSince.value = "";
    exactUntil.value = "";
  }
  events.value = [];
  response.value = null;
  void load(true);
}

function onSelectExtraRange(value: string): void {
  if (!value) return;
  selectRange(value as AssistantEventRange);
}

function selectResult(value: AssistantEventResultFilter): void {
  if (selectedResult.value === value) return;
  selectedResult.value = value;
  events.value = [];
  response.value = null;
  void load(true);
}

function applySearch(): void {
  const next = searchDraft.value.trim();
  if (next === searchTerm.value) return;
  searchTerm.value = next;
  events.value = [];
  response.value = null;
  void load(true);
}

function selectGroup(value: string): void {
  if (selectedGroup.value === value) return;
  selectedGroup.value = value;
  events.value = [];
  response.value = null;
  void load(true);
}

// 群选项跟着时间范围走，只列这段时间里真有事件的群：机器人可能进了几十个群，
// 绝大多数一条事件都没有，全列出来反而找不到要看的那个。
// 会话筛选器同时列群和私聊。值带前缀区分二者：私聊没有群号，后端也要按不同
// 字段筛，混在一起会把「群 123」和「用户 123」当成同一个会话。
const GROUP_PREFIX = "g:";
const USER_PREFIX = "u:";

const groupOptions = computed(() => {
  const options: AppSelectOption[] = [{ value: "", label: "全部会话" }];
  // 群聊和私聊分开列：两类会话的编号体系不一样，混在一条长列表里很难扫。
  for (const group of summaryResponse.value?.groups ?? []) {
    options.push({ ...groupOption(group.group_id, group.events, group.group_name, group.avatar_url), group: "群聊" });
  }
  for (const chat of summaryResponse.value?.private_chats ?? []) {
    options.push({ ...privateChatOption(chat.user_id, chat.events, chat.user_name, chat.avatar_url), group: "私聊" });
  }
  // 选中的会话这一轮可能已经没有事件了（换了更短的时间范围），选项要留着，
  // 否则下拉框显示空白、也没法切回去。
  if (selectedGroup.value && !options.some((option) => option.value === selectedGroup.value)) {
    const id = selectedSessionID.value;
    options.push(selectedGroup.value.startsWith(USER_PREFIX) ? privateChatOption(id, 0) : groupOption(id, 0));
  }
  return options;
});

// selectedSessionID 去掉前缀，拿到真正的群号或账号。
const selectedSessionID = computed(() => {
  const value = selectedGroup.value;
  if (value.startsWith(GROUP_PREFIX)) return value.slice(GROUP_PREFIX.length);
  if (value.startsWith(USER_PREFIX)) return value.slice(USER_PREFIX.length);
  return value;
});

// 头像取不回来（号码注销、外网被挡）时退回首字母占位，不要留一个碎图标。
const failedAvatars = ref<Record<string, boolean>>({});

function markAvatarFailed(event: AssistantEventDetail): void {
  failedAvatars.value = { ...failedAvatars.value, [event.id]: true };
}

function senderDisplayName(event: AssistantEventDetail): string {
  return (event.sender_name ?? "").trim() || (event.user_id ?? "").trim() || "未知发送者";
}

function senderInitial(event: AssistantEventDetail): string {
  return [...senderDisplayName(event)][0] ?? "?";
}

// 昵称那段整体挂一个悬浮：昵称可能被省略号截断，账号也未必都摆在外面。
function senderTitle(event: AssistantEventDetail): string {
  const identity = displayChatIdentity(event.sender_name, event.user_id);
  return identity || senderDisplayName(event);
}

// 群名单独显示，群号退到悬浮里：一行里群号和账号两串数字挨着，眼睛分不开它们，
// 而群号本身很少是要扫的目标。
function groupShortName(event: AssistantEventDetail): string {
  const id = (event.group_id ?? "").trim();
  const full = displayEventGroup(id, event.group_name);
  const suffix = `（${compactID(id)}）`;
  const name = full.endsWith(suffix) ? full.slice(0, -suffix.length) : full;
  return name.trim() || `群 ${compactID(id)}`;
}

// 同一天的日期没必要每行重复，只在换天的地方插一条分隔。
function showDateSeparator(index: number): boolean {
  if (index === 0) return true;
  return dateKey(visibleEvents.value[index].at) !== dateKey(visibleEvents.value[index - 1].at);
}

function dateKey(iso: string): string {
  const date = new Date(iso);
  return Number.isNaN(date.getTime()) ? iso : date.toDateString();
}

function displayEventGroup(groupID?: string, eventName?: string): string {
  const id = (groupID ?? "").trim();
  const option = groupOptions.value.find((item) => item.value === id);
  const name = (eventName ?? (option?.label.startsWith("群 ") ? "" : option?.label) ?? "").trim();
  return name ? `${name}（${compactID(id)}）` : `群 ${compactID(id)}`;
}

// 群名当主标题、群号退到副行：一串纯数字认不出是哪个群，而名字可能重复或为空，
// 所以号码不能省，只是不该占主位。
function groupOption(groupID: string, events: number, name?: string, avatar?: string): AppSelectOption {
  const label = (name ?? "").trim();
  return {
    value: GROUP_PREFIX + groupID,
    label: label || `群 ${compactID(groupID)}`,
    hint: label ? `${compactID(groupID)} · ${formatNumber(events)} 条` : `${formatNumber(events)} 条`,
    avatar
  };
}

function privateChatOption(userID: string, events: number, name?: string, avatar?: string): AppSelectOption {
  const label = (name ?? "").trim();
  return {
    value: USER_PREFIX + userID,
    label: label || `私聊 ${compactID(userID)}`,
    hint: label ? `${compactID(userID)} · ${formatNumber(events)} 条` : `${formatNumber(events)} 条`,
    avatar
  };
}

// 回补是「会产生后果」的动作：它真的去拉 24 小时历史并补处理，所以先问一句。
// 页头动作位由 RecordsView 提供；拿不到就说明这一档被单独用在别处，按钮留在原地不渲染。
const actionsHost = inject(recordsActionsHost, ref<HTMLElement | null>(null));
const backfilling = ref(false);
// 只在运行时起着、而且确实有 OneBot 通道时才给这个按钮：别的平台没有这条补拉的路。
const canBackfill = computed(() => {
  const status = stream.status;
  if (!status?.running) return false;
  const channels = status.channels ?? (status.channel ? [status.channel] : []);
  return channels.some((channel) => (channel.platform ?? "").startsWith("onebot"));
});
async function triggerBackfill(): Promise<void> {
  const ok = await askConfirm({
    title: "回补最近 24 小时消息",
    message: "将重新拉取各会话最近 24 小时的历史并补入错过的消息。已处理过的消息会自动去重，但从未处理过的旧消息可能触发回复。",
    confirmLabel: "开始回补"
  });
  if (!ok) return;
  backfilling.value = true;
  try {
    await requestBotBackfill();
    toastSuccess("回补已触发，进度见系统日志（backfill_completed 表示完成）");
  } catch (error) {
    toastError(error instanceof Error ? error.message : "回补触发失败");
  } finally {
    backfilling.value = false;
  }
}

// 重试就是把原消息放回队列：卡片先显示成「等待处理」，处理完 SSE 会推新结果，刷新一下就能看到。
const retrying = ref<Record<string, boolean>>({});
async function retryEvent(event: AssistantEventDetail): Promise<void> {
  retrying.value = { ...retrying.value, [event.id]: true };
  try {
    await retryAssistantEvent(event.id);
    toastSuccess("已重新排队处理");
    await load(false);
  } catch (error) {
    toastError(error instanceof Error ? error.message : "重试失败");
  } finally {
    retrying.value = { ...retrying.value, [event.id]: false };
  }
}

const retryingAll = ref(false);
const failedCount = computed(() => summary.value.errors);
async function retryAllFailed(): Promise<void> {
  const ok = await askConfirm({
    title: "重试失败的消息",
    message: "将把最近 24 小时处理失败的消息重新处理一遍：每个会话只取最近几条（默认 1，可在机器人设置的「回补 / 重试条数」调整），可能一次触发多条回复。",
    confirmLabel: "开始重试"
  });
  if (!ok) return;
  retryingAll.value = true;
  try {
    const result = await retryFailedAssistantEvents(botScope.value);
    toastSuccess(result.requeued > 0 ? `已重新排队 ${result.requeued} 条消息` : "没有可重试的失败消息");
    // load(false) 是「加载更多」，只会往后翻页，已在列表里的失败卡片不会更新；批量重试影响整页，得从头刷。
    await load(true);
  } catch (error) {
    toastError(error instanceof Error ? error.message : "重试失败");
  } finally {
    retryingAll.value = false;
  }
}

function openContextSettings(): void {
  contextOpen.value = false;
  navigate("bot", botScope.value ? { profile: botScope.value, tab: "capability" } : { tab: "capability" });
}

const contextBudget = computed(() => response.value?.context_budget ?? null);
// 和常驻内容一样跟着概览那次请求走，列表翻页时不重算。
const recentRequests = computed(() => summaryResponse.value?.recent_requests ?? response.value?.recent_requests ?? null);

function formatPercentValue(value: number): string {
  return `${(Math.round(value * 10) / 10).toFixed(1)}%`;
}

// 每一层在整条窗口里占的宽度。留白单独算，它是「没有分配出去」的部分。
// 常驻内容跟着概览那次请求走（服务端缓存 15 秒），不跟列表：翻页重算一遍不值当，
// 后端也因此只在非列表模式下附带它。
const residentContext = computed(() => summaryResponse.value?.resident_context ?? response.value?.resident_context ?? null);

// 展开状态按块记，翻页和刷新之间保持不变：排查串味时常常盯着同一块反复看。
// 上下文占比默认收起：它是偶尔查一次的东西，摊开在列表上面每次都要滚过去。
const contextOpen = ref(false);
// 入口那一行只报一个数，报「每轮底价」——它才是看的人真正想盯的那个。
const contextTriggerSummary = computed(() => {
  if (residentContext.value) return `每轮底价 ${formatNumber(residentContext.value.total_tokens)} token`;
  if (contextBudget.value) return `各层合计 ${formatNumber(contextBudget.value.allocated)} token`;
  return "";
});

const expandedResidentBlocks = ref(new Set<string>());

function toggleResidentBlock(key: string) {
  const next = new Set(expandedResidentBlocks.value);
  if (next.has(key)) next.delete(key);
  else next.add(key);
  expandedResidentBlocks.value = next;
}

// 选了群就报群号；没选群时预算那半边不出现，常驻那半边按私聊场景算，标题要说清楚。
const contextScopeLabel = computed(() => {
  const group = contextBudget.value?.group_id?.trim() || residentContext.value?.group_id?.trim();
  return group ? ` · 群 ${group}` : " · 未选群（私聊场景）";
});

const contextBudgetSegments = computed(() => {
  const budget = contextBudget.value;
  if (!budget || budget.context_window <= 0) return [];
  return budget.layers.map((layer) => ({
    ...layer,
    percent: (layer.tokens / budget.context_window) * 100
  }));
});

const contextBudgetHeadroomPercent = computed(() => {
  const budget = contextBudget.value;
  if (!budget || budget.context_window <= 0) return 0;
  return (budget.headroom / budget.context_window) * 100;
});

function contextBudgetLayerFoot(layer: AssistantContextBudgetLayer): string {
  return layer.capped_by_ceiling ? `上限 ${formatNumber(layer.ceiling)}` : `窗口 ${layer.share_percent}%`;
}

function eventKindLabel(kind: string): string {
  const labels: Record<string, string> = { private: "私聊", group: "群聊", notice: "通知", meta: "元事件" };
  return labels[kind] ?? kind;
}

// 与 recallRoleLabel 共用一份映射，别再各写一套。

// 群等级：优先显示平台给的等级名（「冒泡」「潜水」这类），没有就显示数字等级。
// 回复门槛按等级卡人，排查「这条为什么没回」时要能直接看到当时的等级。
function senderLevelLabel(event: AssistantEventDetail): string {
  const label = event.sender_level_label?.trim();
  if (label) return `Lv.${label}`;
  if (typeof event.sender_level === "number" && event.sender_level > 0) return `Lv.${event.sender_level}`;
  return "";
}

function senderLevelTitle(event: AssistantEventDetail): string {
  const parts: string[] = [];
  if (typeof event.sender_level === "number" && event.sender_level > 0) parts.push(`群等级 ${event.sender_level}`);
  const label = event.sender_level_label?.trim();
  if (label) parts.push(label);
  const role = event.sender_role?.trim();
  if (role) parts.push(groupRoleLabels[role] ?? role);
  return parts.join(" · ");
}

function isProcessingEvent(event: AssistantEventDetail): boolean {
  return event.decision === "processing" || (event.status === "processing" && event.decision === "pending");
}

// 还在排队等机器人处理：入站队列里没轮到，或者挂进接话评分等待批还没评。好友/入群申请那类
// 「等待处理」是在等主人，outcome 不为空，不算。
function isQueuedEvent(event: AssistantEventDetail): boolean {
  if (event.decision !== "pending" || isProcessingEvent(event)) return false;
  return !event.outcome || event.outcome === "merged_into_backlog_turn";
}

// 排队和处理中都是机器人这边还在动，状态标签和图标转圈。
function isInFlightEvent(event: AssistantEventDetail): boolean {
  return isProcessingEvent(event) || isQueuedEvent(event);
}

function decisionLabel(event: AssistantEventDetail): string {
  if (isNoticeEvent(event)) return "已记录";
  if (event.outcome === "merged_into_reply" || event.outcome === "steered_into_turn") return "已并入";
  if (event.decision === "replied" || event.handled) return "已回复";
  if (isProcessingEvent(event)) return "处理中";
  if (event.decision === "pending") return "等待处理";
  if (event.decision === "error") return "处理异常";
  return "未回复";
}

function decisionClass(event: AssistantEventDetail): string {
  if (isNoticeEvent(event)) return "quiet";
  if (event.outcome === "merged_into_reply" || event.outcome === "steered_into_turn") return "ok";
  if (event.decision === "replied" || event.handled) return "ok";
  if (isProcessingEvent(event) || event.decision === "pending") return "warn";
  if (event.decision === "error") return "err";
  return "quiet";
}

function decisionIcon(event: AssistantEventDetail): Component {
  if (event.outcome === "merged_into_reply" || event.outcome === "steered_into_turn") return MessageCircleReply;
  if (event.decision === "replied" || event.handled) return CheckCircle2;
  if (isInFlightEvent(event)) return LoaderCircle;
  if (event.decision === "pending") return TimerReset;
  if (event.decision === "error") return TriangleAlert;
  return MessageCircleOff;
}

// 结论已经写在 badge 上了，这行只说「原因」就够，省下的宽度留给原因本身。
function decisionReasonLabel(event: AssistantEventDetail): string {
  if (event.outcome === "merged_into_reply" || event.outcome === "steered_into_turn") return "状态";
  if (isProcessingEvent(event) || event.decision === "pending") return "状态";
  return "原因";
}

function fallbackDecisionReason(event: AssistantEventDetail): string {
  if (isProcessingEvent(event)) return "机器人正在处理这条消息";
  if (event.decision === "pending") return "消息仍在排队等待机器人处理";
  if (event.decision === "error") return event.error?.trim() || "消息处理发生异常，但没有保存更详细的错误";
  if (event.decision === "replied" || event.handled) return "消息已通过回复路由并完成回答";
  if (event.outcome) return `消息未回复，处理结果为 ${event.outcome}`;
  return "消息未命中回复规则，旧记录没有保存更详细的判断原因";
}

function subtaskPhaseLabel(task: AssistantEventSubtask): string {
  switch (task.phase) {
    case "queued":
      return "排队中";
    case "running":
      return "进行中";
    case "completed":
      return "已完成";
    case "failed":
      return "失败";
    case "partial":
      return "部分完成";
    case "cancelled":
      return "已取消";
    case "timed_out":
      return "已超时";
    default:
      return task.phase || "进行中";
  }
}

function subtaskTraceEmptyMessage(event: AssistantEventDetail, task: AssistantEventSubtask): string {
  if (task.phase === "queued") {
    return "子任务排队中，开始执行并完成请求后会显示调试记录。";
  }
  if (task.phase === "running") {
    return "子任务正在执行中，等待模型返回后会显示调试记录。";
  }
  return traceEmptyReason.value[event.id] || "此子任务暂无调试记录。需在任务执行前开启调试记录；旧记录无法补回。";
}

function subtaskClass(task: AssistantEventSubtask): string {
  if (task.phase === "failed" || task.error) return "err";
  if (task.phase === "completed") return "ok";
  return "warn";
}

function subtaskProgress(task: AssistantEventSubtask): string {
  if (!task.total || task.total <= 1) return "";
  return `${task.completed || 0}/${task.total}`;
}

// 未完成的主任务和子任务共享每秒刷新的时钟，只在页面有进行中条目时启动，避免闲置空转。
const liveNow = ref(Date.now());
let elapsedTimer: ReturnType<typeof setInterval> | null = null;
const hasInFlightEvents = computed(() =>
  visibleEvents.value.some(
    (event) =>
      event.decision === "pending" ||
      isProcessingEvent(event) ||
      (event.subtasks ?? []).some((task) => !task.finished_at)
  )
);

function syncElapsedTimer(): void {
  if (hasInFlightEvents.value) {
    if (elapsedTimer !== null) return;
    liveNow.value = Date.now();
    elapsedTimer = setInterval(() => {
      liveNow.value = Date.now();
    }, 1000);
    return;
  }
  if (elapsedTimer !== null) {
    clearInterval(elapsedTimer);
    elapsedTimer = null;
  }
}

function stopElapsedTimer(): void {
  if (elapsedTimer !== null) {
    clearInterval(elapsedTimer);
    elapsedTimer = null;
  }
}

watch(hasInFlightEvents, () => syncElapsedTimer(), { immediate: true });

// 进行中的主任务按「已经跑了多久」显示，与下方子任务保持同一口径，卡住时一眼看得出来。
function pendingElapsedText(event: AssistantEventDetail): string {
  if ((!isProcessingEvent(event) && event.decision !== "pending") || event.duration_ms) return "";
  const started = Date.parse(event.at);
  if (Number.isNaN(started)) return "";
  const elapsed = Math.max(0, liveNow.value - started);
  return `已运行 ${formatDuration(elapsed)}`;
}

// 未完成的任务按「已经跑了多久」显示：卡住的任务正是要在这里一眼看出来的。
function subtaskDuration(task: AssistantEventSubtask): string {
  const started = Date.parse(task.started_at);
  if (Number.isNaN(started)) return "";
  const end = task.finished_at ? Date.parse(task.finished_at) : liveNow.value;
  if (Number.isNaN(end) || end < started) return "";
  const elapsed = end - started;
  const text = formatDuration(elapsed);
  return task.finished_at ? text : `已运行 ${text}`;
}

// 纯文字回复时不显示这一行——「本轮发出：1 条消息」没有信息量。只有发过媒体或
// 转发卡片时才补，那些恰恰是回复正文说不出来的部分。
function deliverySummary(event: AssistantEventDetail): string {
  const delivery = event.delivery;
  if (!delivery) return "";
  const hasMedia = Boolean(delivery.images || delivery.videos || delivery.audios || delivery.forward_cards);
  if (!hasMedia) return "";
  return `本轮发出：${deliveryParts(delivery).join("、")}`;
}

function deliveryParts(delivery?: AssistantEventDelivery): string[] {
  if (!delivery) return [];
  const parts: string[] = [];
  if (delivery.forward_cards) {
    const nodes = delivery.forward_nodes ? `（${delivery.forward_nodes} 条）` : "";
    parts.push(`${delivery.forward_cards} 张转发卡片${nodes}`);
  }
  if (delivery.messages) parts.push(`${delivery.messages} 条消息`);
  if (delivery.images) parts.push(`${delivery.images} 张图片`);
  if (delivery.videos) parts.push(`${delivery.videos} 个视频`);
  if (delivery.audios) parts.push(`${delivery.audios} 条语音`);
  return parts;
}

function replyResultText(event: AssistantEventDetail): string {
  // 回复本来就是回这条消息的，开头那个引用标记只是重复。
  if (event.reply?.trim()) return displayMessageText(event.reply).replace(/^\[回复\]\s*/, "");
  if (event.error?.trim()) return `机器人已发送错误说明：${displayMessageText(event.error)}`;
  // 以前这里一律写「未保存回复正文」。发媒体不发文字是正常情况，说成没保存是误导。
  const parts = deliveryParts(event.delivery);
  if (parts.length) return `本轮没有文字回复，只发了${parts.join("、")}`;
  return "已完成回复，但该历史记录未保存回复正文";
}

// 确认接收的是这条消息所在的平台，不一定是 OneBot；平台未知时只说「平台」。
function deliveryPlatformName(event: AssistantEventDetail): string {
  return event.platform ? platformLabel(event.platform) : "平台";
}

function deliveryLabel(event: AssistantEventDetail): string {
  const stage = event.delivery_stage;
  const labels: Record<string, string> = {
    generated: "回复已生成",
    send_attempted: "已发起发送，等待确认",
    acknowledged: `${deliveryPlatformName(event)} 已确认接收`,
    echo_persisted: "已收到回推",
    failed: "发送失败"
  };
  return labels[stage ?? ""] ?? `发送阶段：${stage}`;
}

function deliveryDetail(event: AssistantEventDetail): string {
  if (event.delivery_stage === "echo_persisted") return "接入端已把机器人发出的这条消息推回来，确认已送达";
  if (event.delivery_stage === "acknowledged") return event.outbound_message_id ? `已收到 ACK，消息 ID ${event.outbound_message_id}` : `已收到 ${deliveryPlatformName(event)} API ACK`;
  if (event.delivery_stage === "send_attempted") return "请求已经写入发送链路，但尚无可核验 ACK";
  if (event.delivery_stage === "generated") return "模型或插件已生成回复，尚未发起发送";
  return event.delivery_error?.trim() || "发送链路未完成";
}

// 送达成功是常态：只留一行浅色说明。它的补充文案没有额外信息，出站消息 ID
// 下方的技术信息里已经有了；未完成和失败才值得占一整块卡片提醒。
function deliverySettled(event: AssistantEventDetail): boolean {
  return event.delivery_stage === "acknowledged" || event.delivery_stage === "echo_persisted";
}

function deliveryClass(event: AssistantEventDetail): string {
  if (event.delivery_stage === "acknowledged" || event.delivery_stage === "echo_persisted") return "ok";
  if (event.delivery_stage === "failed") return "err";
  return "warn";
}

function deliveryIcon(event: AssistantEventDetail): Component {
  if (event.delivery_stage === "acknowledged" || event.delivery_stage === "echo_persisted") return CheckCircle2;
  if (event.delivery_stage === "failed") return TriangleAlert;
  return Send;
}

function formatDate(iso: string): string {
  const date = new Date(iso);
  if (Number.isNaN(date.getTime())) return "—";
  return date.toLocaleDateString("zh-CN", { month: "2-digit", day: "2-digit" });
}

function formatDuration(durationMS: number): string {
  if (durationMS < 1000) return `${durationMS}ms`;
  return `${(durationMS / 1000).toFixed(1)}s`;
}

function toggleMemories(eventID: string): void {
  memoriesOpen.value = { ...memoriesOpen.value, [eventID]: !memoriesOpen.value[eventID] };
}

function toggleTemporaryMemories(eventID: string): void {
  temporaryMemoriesOpen.value = { ...temporaryMemoriesOpen.value, [eventID]: !temporaryMemoriesOpen.value[eventID] };
}

// 收起时给一行提要，让人不展开也知道这轮召回的大致是什么。
function memoryPeek(memories: AssistantEventMemory[]): string {
  const titles = memories
    .map((memory) => (memory.topic || memory.entity || "").trim())
    .filter((title) => title !== "");
  if (titles.length === 0) return "";
  const shown = titles.slice(0, 3).join("、");
  return titles.length > 3 ? `${shown} 等` : shown;
}

function subtaskTraceSteps(eventID: string, taskID: string): AppLogEntry[] {
  return (traceSteps.value[eventID] ?? []).filter((step) => traceMetadata(step).subtask_id === taskID);
}

async function toggleSubtaskTrace(event: AssistantEventDetail, task: AssistantEventSubtask): Promise<void> {
  const open = !subtaskTraceOpen.value[task.task_id];
  subtaskTraceOpen.value = { ...subtaskTraceOpen.value, [task.task_id]: open };
  if (open) await fetchTrace(event);
}

async function toggleTrace(event: AssistantEventDetail): Promise<void> {
  if (traceOpen.value[event.id]) {
    traceOpen.value = { ...traceOpen.value, [event.id]: false };
    return;
  }
  traceOpen.value = { ...traceOpen.value, [event.id]: true };
  // 还在处理的消息，调用链每跑一步都在变长，收起再展开得重新读，不能拿第一次的缓存。
  if (traceLoaded.value[event.id] && event.decision !== "pending" && !isProcessingEvent(event)) return;
  await fetchTrace(event, !traceLoaded.value[event.id]);
}

const traceRequests = new Map<string, symbol>();
// showLoading 为 false 时不切「正在读取」：处理完自动重读时，已经摊开的调用链原地换内容，不闪一下空白。
async function fetchTrace(event: AssistantEventDetail, showLoading = true): Promise<void> {
  const request = Symbol();
  traceRequests.set(event.id, request);
  if (showLoading) traceLoading.value = { ...traceLoading.value, [event.id]: true };
  try {
    const result = await getAssistantEventTrace(event.id);
    if (traceRequests.get(event.id) !== request) return;
    if (observedID.value === event.id) observationError.value = "";
    const current = events.value.find(item => item.id === event.id) ?? event;
    current.memories = result.memories ?? [];
    current.temporary_memories = result.temporary_memories ?? [];
    traceSteps.value = { ...traceSteps.value, [event.id]: result.steps ?? [] };
    traceEmptyReason.value = { ...traceEmptyReason.value, [event.id]: result.empty_reason ?? "" };
    traceLoaded.value = { ...traceLoaded.value, [event.id]: true };
  } catch (error) {
    if (traceRequests.get(event.id) !== request) return;
    const reason = error instanceof Error ? error.message : "调试调用链加载失败";
    if (observedID.value === event.id) observationError.value = reason;
    else {
      if (showLoading) traceOpen.value = { ...traceOpen.value, [event.id]: false };
      toastError(reason);
    }
  } finally {
    if (traceRequests.get(event.id) === request) {
      traceRequests.delete(event.id);
      traceLoading.value = { ...traceLoading.value, [event.id]: false };
    }
  }
}

// 主对话模型已经单独列出来了；只有还用到别的模型、或者同一模型调了多次时才值得再列一遍。
function eventOtherModelsText(event: AssistantEventDetail): string {
  const models = event.models ?? [];
  const replyModels = event.reply_models ?? [];
  if (models.length === 0) return "";
  if (models.every((item) => replyModels.includes(item.model) && item.calls === 1)) return "";
  return models.map((item) => (item.calls > 1 ? `${item.model} ×${item.calls}` : item.model)).join("、");
}

function traceMetadata(step: AppLogEntry): Record<string, unknown> {
  return step.metadata ?? {};
}

// 调试记录里有两类条目自己不带新信息，单独占一步只会把列表拉长：
//
//   - 「Agent 启动」只有一份可用工具清单（带完整说明，一百来个工具时上万字）。并进它
//     后面那一步，只列工具名；每个工具的说明在模型请求上下文里本来就有。
//   - 「工具调用开始」和「工具调用完成」说的是同一次调用，参数两边都记了。有完成记录
//     时只留完成那一条；还没完成（或中途失败没写完成）的才显示开始。
//
// agentStartTools 记下并进来的工具名，按接收它的那一步的 id 取。
const agentStartTools = new Map<string, string[]>();

function visibleTraceSteps(steps: AppLogEntry[]): AppLogEntry[] {
  const completed = new Set<string>();
  for (const step of steps) {
    const metadata = traceMetadata(step);
    if (metadata.phase === "agent_tool_completed") completed.add(traceToolCallKey(step));
  }
  const out: AppLogEntry[] = [];
  let pendingStart: AppLogEntry | null = null;
  for (const step of steps) {
    const metadata = traceMetadata(step);
    if (metadata.phase === "agent_started") {
      // 连着两次启动（重试）时，前一次没有后续可并，照原样留下。
      if (pendingStart) out.push(pendingStart);
      pendingStart = step;
      continue;
    }
    if (metadata.phase === "agent_tool_started" && completed.has(traceToolCallKey(step))) continue;
    if (pendingStart) {
      agentStartTools.set(step.id, toolNamesOf(traceMetadata(pendingStart).available_tools));
      pendingStart = null;
    }
    out.push(step);
  }
  // 启动之后什么都没记下来（刚开始跑，或一启动就断了）：这一条就是全部信息，留着。
  if (pendingStart) out.push(pendingStart);
  return out;
}

function traceToolCallKey(step: AppLogEntry): string {
  const metadata = traceMetadata(step);
  return [metadata.subtask_id ?? "", metadata.model_turn ?? "", metadata.tool_call ?? "", metadata.tool ?? ""].join("|");
}

function toolNamesOf(value: unknown): string[] {
  if (!Array.isArray(value)) return [];
  return value
    .map((item) => (typeof item === "string" ? item : String((item as Record<string, unknown> | null)?.name ?? "")))
    .filter((name) => name !== "");
}

// traceToolNames 是这一步要显示的可用工具名：并进来的 Agent 启动清单，或它自己带的。
function traceToolNames(step: AppLogEntry): string[] {
  return agentStartTools.get(step.id) ?? toolNamesOf(traceMetadata(step).available_tools);
}

function tracePhaseLabel(step: AppLogEntry): string {
  const phase = String(traceMetadata(step).phase ?? "");
  const labels: Record<string, string> = {
    model_request: "模型请求",
    agent_started: "Agent 启动",
    agent_tool_started: "工具调用（未完成）",
    agent_tool_completed: "工具调用",
    agent_protocol_repair: "Agent 协议修正",
    agent_completed: "Agent 完成",
    agent_failed: "Agent 失败",
    image_task_failed: "图片任务失败"
  };
  return labels[phase] ?? step.message;
}

function traceSummary(step: AppLogEntry): string {
  const metadata = traceMetadata(step);
  if (step.action === "cross_group_context") {
    const parts = [String(metadata.search_range ?? "历史检索")];
    if (metadata.skip_reason) parts.push(String(metadata.skip_reason));
    parts.push(`文字候选 ${Number(metadata.keyword_candidates ?? 0)}`, `语义候选 ${Number(metadata.semantic_candidates ?? 0)}`, `补入历史 ${Number(metadata.selected ?? 0)}`);
    if (metadata.keyword_status) parts.push(`文字：${String(metadata.keyword_status)}`);
    if (metadata.semantic_status) parts.push(`语义：${String(metadata.semantic_status)}`);
    const dropped = metadata.dropped as Record<string, unknown> | undefined;
    const labels: Record<string, string> = { same_group: "同群或身份不完整", outbound: "机器人发言", platform: "平台不符", topic: "相关性不足", text: "无可用文本", membership: "成员校验未通过", limit: "条数限制", time: "时间无效" };
    if (dropped) for (const [key, label] of Object.entries(labels)) {
      if (Number(dropped[key]) > 0) parts.push(`${label} ${Number(dropped[key])}`);
    }
    return parts.join(" · ");
  }
  if (metadata.phase === "image_task_failed") {
    // 原因和建议原文在下面「发进聊天的提示」里，这里只放分类、出处和是否发出。
    const parts = [`分类：${String(metadata.category ?? "unknown")}`];
    if (metadata.provider_label) parts.push(String(metadata.provider_label));
    parts.push(metadata.notice_sent ? "已在聊天里说明" : "未发进聊天");
    return parts.join(" · ");
  }
  const parts: string[] = [];
  if (metadata.purpose) parts.push(`用途：${String(metadata.purpose)}`);
  if (metadata.provider) parts.push(`提供商：${String(metadata.provider)}`);
  if (metadata.model) parts.push(`模型：${String(metadata.model)}`);
  if (metadata.tool) parts.push(`工具：${String(metadata.tool)}`);
  const searchAPIs = traceSearchProviders(step)
    .filter((item) => item.attempts > 0)
    .map((item) => item.name);
  if (searchAPIs.length) parts.push(`搜索 API：${searchAPIs.join("、")}`);
  if (metadata.finish_reason) parts.push(`结束原因：${String(metadata.finish_reason)}`);
  return parts.join(" · ");
}

interface TraceSearchProvider {
  name: string;
  type: string;
  status: string;
  outcome: string;
  reason: string;
  attempts: number;
}

// 联网搜索的工具元数据里记着每个搜索 API 的状态和逐次尝试，见 web_search_observability.go。
function traceSearchProviders(step: AppLogEntry): TraceSearchProvider[] {
  const toolMetadata = traceMetadata(step).tool_metadata as Record<string, unknown> | undefined;
  const providers = toolMetadata?.providers;
  if (!Array.isArray(providers)) return [];
  return providers.map((raw) => {
    const item = (raw ?? {}) as Record<string, unknown>;
    return {
      name: String(item.provider ?? "未知"),
      type: String(item.type ?? ""),
      status: String(item.status ?? ""),
      outcome: String(item.outcome ?? ""),
      reason: String(item.reason ?? ""),
      attempts: Number(item.attempts ?? 0)
    };
  });
}

const searchStatusLabels: Record<string, string> = {
  attempted: "已调用",
  skipped: "跳过",
  not_executed: "未调用",
  ok: "成功",
  success: "成功",
  no_results: "无结果",
  insufficient_evidence: "证据不足",
  provider_error: "接口出错",
  timeout: "超时",
  budget_exhausted: "预算用完"
};

function searchStatusLabel(value: string): string {
  return searchStatusLabels[value] ?? value;
}

function traceSearchAPIs(step: AppLogEntry): string {
  const providers = traceSearchProviders(step);
  if (!providers.length) return "";
  const toolMetadata = (traceMetadata(step).tool_metadata ?? {}) as Record<string, unknown>;
  const attempts = Array.isArray(toolMetadata.attempts) ? (toolMetadata.attempts as Record<string, unknown>[]) : [];
  const lines = providers.map((provider) => {
    const parts = [`${provider.name}${provider.type ? `（${provider.type}）` : ""}`, searchStatusLabel(provider.outcome || provider.status)];
    if (provider.attempts > 0) parts.push(`调用 ${provider.attempts} 次`);
    const own = attempts.filter((item) => String(item.provider ?? "") === provider.name);
    const results = own.reduce((sum, item) => sum + Number(item.result_count ?? 0), 0);
    if (own.length) parts.push(`结果 ${results} 条`);
    const durations = own.map((item) => Number(item.duration_ms ?? 0)).filter((value) => value > 0);
    if (durations.length) parts.push(`最长 ${formatDuration(Math.max(...durations))}`);
    const errors = [...new Set(own.map((item) => String(item.error_code ?? "")).filter(Boolean))];
    if (errors.length) parts.push(`错误：${errors.map(searchStatusLabel).join("、")}`);
    if (provider.reason) parts.push(provider.reason);
    return parts.filter(Boolean).join(" · ");
  });
  const summary = [toolMetadata.status, toolMetadata.stop_reason].filter(Boolean).map((value) => searchStatusLabel(String(value)));
  if (summary.length) lines.push(`整体：${summary.join(" · ")}`);
  return lines.join("\n");
}

function traceJSON(step: AppLogEntry, key: string): string {
  const value = traceMetadata(step)[key];
  if (value === undefined || value === null) return "";
  if (Array.isArray(value) && value.length === 0) return "";
  if (typeof value === "object" && !Array.isArray(value) && Object.keys(value as Record<string, unknown>).length === 0) return "";
  try {
    return JSON.stringify(value, null, 2);
  } catch {
    return String(value);
  }
}

function traceText(step: AppLogEntry, key: string): string {
  const value = traceMetadata(step)[key];
  return value === undefined || value === null ? "" : String(value);
}

function traceDuration(step: AppLogEntry): string {
  const value = Number(traceMetadata(step).duration_ms ?? 0);
  return value > 0 ? formatDuration(value) : "";
}

function showLatestEvents(): void {
  pendingLiveEvents.value = false;
  window.scrollTo(0, 0);
  void load(true);
}

// 新事件不自动插进列表（正在读的内容别往下跳），但列表里已有的那条得跟上：处理结果
// 出来时（bot_event）按消息号把这一条原地重拉；中途调用链每多一步（event_progress）
// 只重拉展开着的调用链，收起的卡片看不到步骤，不拉。推送本身只拿来定位，token、
// 模型、步骤这些都不在里面。「有新事件」只在当前筛选下真有列表里没有的事件时才亮，
// 见 checkForNewEvents。
function listedEventsFor(ref: LiveEventRef): AssistantEventDetail[] {
  return events.value.filter((event) => isSameLiveEvent(event, ref));
}

function traceExpanded(event: AssistantEventDetail): boolean {
  return Boolean(observedID.value === event.id || traceOpen.value[event.id] || event.subtasks?.some((task) => subtaskTraceOpen.value[task.task_id]));
}

const liveSync = createLiveEventSync({
  delayMs: LIVE_EVENT_SYNC_DELAY_MS,
  isListed: (ref) => listedEventsFor(ref).length > 0,
  isExpanded: (ref) => listedEventsFor(ref).some(traceExpanded),
  refresh: (ref) => void refreshListedEvent(ref),
  refreshTrace: (ref) => {
    for (const event of listedEventsFor(ref)) if (traceExpanded(event)) void fetchTrace(event, false);
  },
  checkForNew: () => void checkForNewEvents()
});
const stopLiveEvents = onLiveEvent((ref, source) => liveSync.push(ref, source));

async function refreshListedEvent(ref: LiveEventRef): Promise<void> {
  const messageID = ref.message_id?.trim();
  if (!messageID) return;
  const generation = loadGeneration;
  let fresh: AssistantEventsResponse;
  try {
    fresh = await getAssistantEvents(selectedRange.value, "all", 1, 20, "", botScope.value, "", messageID, "list", undefined, activeCustomBounds());
  } catch {
    return; // 静默补刷，失败了手动刷新还在
  }
  if (generation !== loadGeneration) return;
  let updatedAny = false;
  for (const item of fresh.events) {
    const index = events.value.findIndex((event) => event.id === item.id);
    if (index < 0) continue;
    updatedAny = true;
    const previous = events.value[index];
    events.value[index] = { ...item, memories: item.memories ?? previous.memories, temporary_memories: item.temporary_memories ?? previous.temporary_memories };
    if (traceExpanded(events.value[index])) {
      void fetchTrace(events.value[index], false);
    } else {
      traceLoaded.value = { ...traceLoaded.value, [item.id]: false };
    }
  }
  if (updatedAny) {
    // 卡片从「等待处理 / 排队等接话判断」落定后，顶部状态计数和 Token 合计同步跟上。
    void getAssistantEvents(
      selectedRange.value,
      selectedResult.value,
      1,
      EVENT_PAGE_SIZE,
      selectedGroup.value.startsWith(USER_PREFIX) ? "" : selectedGroup.value.replace(GROUP_PREFIX, ""),
      botScope.value,
      selectedGroup.value.startsWith(USER_PREFIX) ? selectedGroup.value.slice(USER_PREFIX.length) : "",
      searchTerm.value,
      "summary",
      undefined,
      activeCustomBounds()
    )
      .then((stats) => { if (generation === loadGeneration) summaryResponse.value = stats; })
      .catch(() => {});
  }
}

// 推送说的事件列表里没有，可能是别的群、别的机器人，或被结果、搜索筛掉的：按当前筛选
// 取最新一条核实，它不在列表里才亮按钮。
async function checkForNewEvents(): Promise<void> {
  if (pendingLiveEvents.value || loading.value) return;
  const generation = loadGeneration;
  const group = selectedGroup.value;
  let latest: AssistantEventsResponse;
  try {
    latest = await getAssistantEvents(selectedRange.value, selectedResult.value, 1, 1,
      group.startsWith(USER_PREFIX) ? "" : group.replace(GROUP_PREFIX, ""), botScope.value,
      group.startsWith(USER_PREFIX) ? group.slice(USER_PREFIX.length) : "", searchTerm.value, "list");
  } catch {
    return;
  }
  if (generation !== loadGeneration) return;
  if (hasUnlistedNewest(latest.events[0], events.value.map((event) => event.id))) pendingLiveEvents.value = true;
}

// 支持从总览页带着筛选条件深链跳转（result、range、from/to、since/until、group、user、q、event）。
function seedQueryFromLocation(): boolean {
  const params = viewQuery();
  if (params.size === 0) return false;
  let changed = false;
  const nextResult = params.get("result");
  if (nextResult && validEventResults.has(nextResult as AssistantEventResultFilter)) {
    selectedResult.value = nextResult as AssistantEventResultFilter;
    changed = true;
  }
  const paramSince = params.get("since") ?? "";
  const paramUntil = params.get("until") ?? "";
  const paramFrom = params.get("from") ?? "";
  const paramTo = params.get("to") ?? "";
  const nextRange = params.get("range");
  if (paramSince || paramUntil) {
    selectedRange.value = "custom";
    exactSince.value = paramSince;
    exactUntil.value = paramUntil;
    customFrom.value = paramFrom || (paramSince ? formatLocalDateInput(paramSince) : "");
    customTo.value = paramTo || (paramUntil ? formatLocalDateInput(new Date(new Date(paramUntil).getTime() - 1).toISOString()) : "");
    changed = true;
  } else if (paramFrom || paramTo) {
    selectedRange.value = "custom";
    exactSince.value = "";
    exactUntil.value = "";
    customFrom.value = paramFrom;
    customTo.value = paramTo;
    changed = true;
  } else if (nextRange && validEventRanges.has(nextRange as AssistantEventRange)) {
    selectedRange.value = nextRange as AssistantEventRange;
    exactSince.value = "";
    exactUntil.value = "";
    changed = true;
  }
  const paramGroup = (params.get("group") ?? "").trim();
  const paramUser = (params.get("user") ?? "").trim();
  if (paramGroup) {
    selectedGroup.value = paramGroup.startsWith(GROUP_PREFIX) ? paramGroup : GROUP_PREFIX + paramGroup;
    changed = true;
  } else if (paramUser) {
    selectedGroup.value = paramUser.startsWith(USER_PREFIX) ? paramUser : USER_PREFIX + paramUser;
    changed = true;
  } else if (params.has("group") || params.has("user")) {
    selectedGroup.value = "";
    changed = true;
  }
  if (params.has("q")) {
    const keyword = (params.get("q") ?? "").trim();
    searchDraft.value = keyword;
    searchTerm.value = keyword;
    changed = true;
  }
  if (params.has("event")) {
    pendingFlashEventID.value = (params.get("event") ?? "").trim();
    changed = true;
  }
  return changed;
}

onMounted(() => {
  document.addEventListener("keydown", onImageKeydown);
  seedQueryFromLocation();
  void load(true);
});
onActivated(() => {
  syncElapsedTimer();
  const seeded = seedQueryFromLocation();
  if (seeded) {
    events.value = [];
    response.value = null;
    void load(true);
    return;
  }
  if (loading.value && loadGeneration > 0) return;
  const stale = Date.now() - lastLoadedAt >= REACTIVATE_REFRESH_INTERVAL_MS;
  if (events.value.length === 0 || !summaryResponse.value || pendingLiveEvents.value || stale) {
    void load(true);
  }
});
onDeactivated(() => {
  closeObservation();
  stopElapsedTimer();
  // Ignore requests started before leaving this cached view.
  loadGeneration++;
  eventsAbort?.abort();
  loading.value = false;
  loadingMore.value = false;
});
onBeforeUnmount(() => {
  stopElapsedTimer();
  stopLiveEvents();
  liveSync.dispose();
  loadGeneration++;
  eventsAbort?.abort();
  document.removeEventListener("keydown", onImageKeydown);
  clearTimeout(flashTimer);
});
</script>

<style scoped>
/* 筛选压成一条工具栏：原来三行各带一个文字标签，光筛选就吃掉 130px，
   首屏留给事件本身的高度还不到四分之一。控件形态本身已经说明了它筛的是什么，
   标签只留图标，语义交给 aria-label。 */
.event-filter-band {
  display: flex;
  flex-direction: column;
  gap: 8px;
  min-width: 0;
}

.event-filter-lead {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 8px 10px;
  min-width: 0;
}

/* 搜索图标画进输入框里。之前每个控件前面都挂一个裸图标，它们不属于任何一个
   控件的边框，浮在背景上显得突兀；时间和会话两处的图标直接去掉——一排时间
   按钮和一个写着「全部会话」的下拉，本来就不需要再标注。 */
.event-search {
  position: relative;
  width: 100%;
  min-width: 0;
  max-width: 320px;
  margin-top: 2px;
}

.event-search-icon {
  position: absolute;
  top: 50%;
  left: 9px;
  color: var(--muted);
  transform: translateY(-50%);
  pointer-events: none;
}

.event-search-input {
  width: 100%;
  min-width: 0;
  height: 30px;
  padding: 0 10px 0 28px;
  font-size: 12px;
}

/* 这几个数字是参考值，卡片给它们的分量太重了：一张卡就要一百多像素高，
   而首屏本来该留给下面的事件列表。压成一行文字，需要时扫一眼就够。 */
.event-stats-line {
  display: flex;
  flex-wrap: wrap;
  align-items: baseline;
  margin: 0;
  gap: 4px 18px;
  font-size: 12px;
  line-height: 1.6;
}

.event-stats-line > span {
  display: inline-flex;
  align-items: baseline;
  gap: 5px;
  min-width: 0;
}

.event-stats-line svg {
  align-self: center;
  flex: none;
  color: var(--muted);
}

.event-stats-line .event-token-skeleton {
  flex: 0 1 480px;
  align-items: flex-start;
}

.event-detail-reply.event-reply-skeleton {
  border-left-color: var(--border-strong);
}

.event-stats-line strong {
  font-size: 14px;
  font-variant-numeric: tabular-nums;
}

.event-group-filter {
  min-width: 180px;
  /* 不封顶的话它会一路撑开，三个控件正好占满一行，刷新只能掉到下一行。 */
  max-width: 240px;
  max-width: 320px;
}

/* 各层是同一份窗口切出来的有序片段，不是互不相干的分类，所以用主题色的一条
   明度梯度，而不是几种色相：既表达了「同一个整体」，也不会跟四套可选主题色
   里的任何一种撞车。留白用中性色，它不属于任何一层。新层在梯度末尾续一档即可。 */
.budget-bar {
  display: flex;
  width: 100%;
  height: 22px;
  border-radius: 999px;
  overflow: hidden;
  background: var(--surface-2);
}

.budget-slice {
  display: block;
  height: 100%;
  /* 大窗口下常驻记忆只占 0.5%，不给最小宽度就是一条看不见的缝。 */
  min-width: 3px;
}

.budget-slice-recent_history {
  background: var(--accent);
}

.budget-slice-session_thread {
  background: color-mix(in srgb, var(--accent) 68%, var(--surface-2));
}

.budget-slice-retrieved_memory {
  background: color-mix(in srgb, var(--accent) 46%, var(--surface-2));
}

.budget-slice-core_memory {
  background: color-mix(in srgb, var(--accent) 30%, var(--surface-2));
}

.budget-slice-wallet {
  background: color-mix(in srgb, var(--accent) 22%, var(--surface-2));
}

/* 人设、固定规则、世界书和 Agent 的工具与 Skill 不在比例条的分层里（系统提示和
   工具定义落在留白那段；世界书有自己的配额），给中性点，免得看的人以为比例条上能
   找到它们。 */
.budget-dot.budget-slice-soul,
.budget-dot.budget-slice-persona,
.budget-dot.budget-slice-prompt_rules,
.budget-dot.budget-slice-world_book,
.budget-dot.budget-slice-agent_protocol,
.budget-dot.budget-slice-agent_tools,
.budget-dot.budget-slice-skills {
  background: color-mix(in srgb, var(--muted) 55%, var(--surface-2));
}

.budget-slice-headroom {
  background: transparent;
  min-width: 0;
}

/* 上下文占比整块收成一行入口：比例条、图例和常驻原文加起来能占掉一屏，
   而它是偶尔查一次的东西，摊在事件列表上面等于每次进这一页都要滚过去。 */
.context-budget-trigger {
  display: flex;
  align-items: center;
  gap: 8px;
  width: 100%;
  padding: 10px 12px;
  border: 1px solid var(--border);
  border-radius: var(--radius-md);
  background: var(--surface);
  color: inherit;
  font: inherit;
  font-size: 12.5px;
  text-align: left;
  cursor: pointer;
}

.context-budget-trigger:hover {
  border-color: color-mix(in srgb, var(--accent) 40%, var(--border));
}

.context-budget-trigger-label {
  font-weight: 600;
}

.context-budget-trigger-value {
  color: var(--muted);
}

.context-budget-trigger-caret {
  margin-left: auto;
  color: var(--muted);
  flex: none;
}

.context-budget-intro {
  display: block;
  margin: 0 0 14px;
  font-size: 12px;
  line-height: 1.6;
}

/* 常驻内容是「摆原文」，不是统计：默认收起，点开才占版面，否则一段几千字的
   人设会把弹窗撑成一条长卷。它和比例条同窗，所以先用一条分隔线隔开。 */
.resident-section {
  margin-top: 16px;
  padding-top: 14px;
  border-top: 1px solid var(--border);
}

.resident-title {
  margin: 0;
  font-size: 13px;
  font-weight: 600;
}

.resident-intro {
  margin: 4px 0 10px;
  font-size: 12px;
  line-height: 1.5;
}

.resident-list {
  display: flex;
  flex-direction: column;
  gap: 10px;
  margin: 0;
  padding: 0;
  list-style: none;
}

.resident-item {
  border: 1px solid var(--border);
  border-radius: 10px;
  padding: 8px 10px;
}

.resident-head {
  display: flex;
  align-items: center;
  gap: 8px;
  width: 100%;
  padding: 0;
  border: none;
  background: none;
  color: inherit;
  font: inherit;
  text-align: left;
  cursor: pointer;
}

.resident-caret {
  flex: none;
  transition: transform 120ms ease;
}

.resident-caret.open {
  transform: rotate(180deg);
}

.resident-label {
  font-weight: 600;
}

.resident-tokens {
  margin-left: auto;
}

.resident-budget {
  font-size: 12px;
}

.resident-note {
  margin: 6px 0 0;
  font-size: 12px;
  line-height: 1.5;
}

.resident-body {
  margin: 8px 0 0;
  padding: 10px;
  border-radius: 8px;
  background: var(--surface-2);
  font-size: 12px;
  line-height: 1.6;
  white-space: pre-wrap;
  word-break: break-word;
  /* 人设正文几千字，给它一个自己的滚动区，别把页面拉成长条。 */
  max-height: 320px;
  overflow: auto;
}

.budget-legend {
  display: grid;
  grid-template-columns: repeat(auto-fit, minmax(190px, 1fr));
  gap: 10px 18px;
  margin: 14px 0 0;
  padding: 0;
  list-style: none;
}

.budget-legend li {
  display: grid;
  grid-template-columns: 10px auto 1fr;
  align-items: baseline;
  gap: 4px 8px;
}

.budget-dot {
  /* 常驻内容那几行是 flex 行，不写死就会被长标题压扁成一条缝。 */
  flex: none;
  width: 10px;
  height: 10px;
  border-radius: 3px;
  align-self: center;
}

.budget-dot.budget-slice-headroom {
  background: var(--surface-2);
}

.budget-legend-label {
  color: var(--text-secondary);
  font-size: 13px;
}

.budget-legend-value {
  justify-self: end;
  font-size: 13px;
}

.budget-legend-foot {
  grid-column: 2 / -1;
  color: var(--muted);
  font-size: 12px;
}

/* 实际请求这几行没有色点，按两列排：标签和数值一行，说明另起一行。 */
.budget-legend.request-stats li {
  grid-template-columns: 1fr auto;
}

.budget-legend.request-stats .budget-legend-foot {
  grid-column: 1 / -1;
}

.event-range,
.event-result-filter {
  max-width: 100%;
  overflow-x: auto;
}

.event-range button {
  min-width: 52px;
  white-space: nowrap;
}

.event-extra-range {
  width: 124px;
  min-width: 116px;
}

.event-extra-range.is-selected :deep(.app-select-trigger) {
  border-color: var(--accent);
  color: var(--accent-strong);
  background: var(--accent-soft);
}

.event-result-filter button {
  display: inline-flex;
  align-items: center;
  gap: 7px;
  white-space: nowrap;
}

.event-filter-count {
  color: var(--muted);
  font-family: var(--font-mono);
  font-size: 11px;
}

.event-result-filter button.active .event-filter-count {
  color: var(--text-secondary);
}

.event-detail-card {
  overflow: visible;
}

.event-detail-card > .card-header {
  position: sticky;
  top: var(--topbar-height);
  z-index: 8;
  margin: 0;
  padding: 16px 20px 12px;
  border-bottom: 1px solid var(--border);
  background: var(--surface);
}

.event-result-count {
  font-size: 12px;
}

.event-detail-list {
  padding: 0 28px;
}

.event-detail-row {
  display: grid;
  grid-template-columns: 92px minmax(0, 1fr);
  gap: 24px;
  padding: 22px 0;
  border-bottom: 1px solid var(--border);
}

.event-detail-row:last-child {
  border-bottom: 0;
}

.event-detail-time {
  display: flex;
  flex-direction: column;
  gap: 4px;
  color: var(--muted);
  font-variant-numeric: tabular-nums;
}

.event-detail-time strong {
  color: var(--text);
  font-family: var(--font-mono);
  font-size: 13px;
}

.event-detail-time span {
  font-size: 12px;
}

.event-detail-main {
  min-width: 0;
}

.event-detail-meta,
.event-detail-reply {
  margin-top: 14px;
  padding-left: 14px;
  border-left: 3px solid var(--accent);
}

.event-detail-reply > p {
  line-height: 1.65;
}

.event-technical {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px 12px;
}

/* 消息 ID、模型名等可能是一长串不带断点的字符（QQ 官方的 ROBOT1.0_… 上百字符），
   不让单项折行就会把整张卡片乃至页面撑出横向滚动。 */
.event-technical > span {
  min-width: 0;
  max-width: 100%;
  overflow-wrap: anywhere;
}

/* token 数偏少时要显眼一点，不然会被当成「这些调用没花钱」。 */
.event-technical .usage-missing {
  color: var(--warn);
}

.event-sender-row {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px;
  margin-top: 8px;
}

/* 发送者是排错时最先要认的东西，整块连在一起，别被 flex 的 gap 拆散。 */
.event-sender {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  min-width: 0;
  max-width: 320px;
}

.event-avatar {
  width: 20px;
  height: 20px;
  flex: 0 0 auto;
  border-radius: 50%;
  object-fit: cover;
  background: var(--bg-raised);
}

.event-avatar-fallback {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  border: 1px solid var(--border);
  color: var(--muted);
  font-size: 10.5px;
  line-height: 1;
}

.event-sender-name {
  color: var(--text);
  font-weight: 500;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.event-sender-id {
  flex: 0 0 auto;
  color: var(--muted);
  font-size: 11.5px;
}

.event-meta-sep {
  color: var(--border-strong);
}

.event-meta-group {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  max-width: 220px;
}

/* 一屏里基本都是同一天，日期每行重复只是噪声，换天时给一条就够。 */
.event-date-separator {
  position: sticky;
  top: 0;
  z-index: 1;
  padding: 10px 0 6px;
  background: var(--surface);
  color: var(--muted);
  font-size: 12px;
  font-variant-numeric: tabular-nums;
}

.event-debug-trace {
  margin-top: 4px;
}

.event-actions {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 8px;
}

.event-action,
.event-debug-toggle {
  min-height: 32px;
  padding: 5px 12px;
  font-size: 12.5px;
  line-height: 18px;
}

.event-debug-toggle {
  background: var(--surface-2);
}

.event-action:focus-visible,
.event-debug-toggle:focus-visible {
  outline: 2px solid var(--accent);
  outline-offset: 2px;
}

.event-debug-toggle:disabled {
  cursor: wait;
  opacity: 0.65;
}

.event-action svg,
.event-debug-toggle svg {
  width: 15px;
  height: 15px;
  flex-shrink: 0;
  transition: transform 160ms ease;
}

.observation-summary { display: grid; gap: 7px; min-width: 0; }
.observation-summary p { margin: 0; white-space: pre-wrap; max-height: 145px; overflow: auto; }
.observed-reply { padding: 10px 12px; background: var(--surface-2); border-radius: 8px; }

.trace-chevron-open {
  transform: rotate(180deg);
}

.debug-trace-panel {
  margin-top: 4px;
}

.debug-trace-empty {
  padding: 18px 0;
  font-size: 12px;
}

.debug-trace-list {
  margin: 0;
  padding: 0;
  list-style: none;
}

.debug-trace-step {
  padding: 16px 0;
  border-bottom: 1px solid var(--border);
}

.debug-trace-step:last-child {
  border-bottom: 0;
}

.debug-step-header {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px 12px;
  font-size: 12px;
}

.debug-step-index {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 24px;
  height: 24px;
  border: 1px solid var(--border-strong);
  border-radius: 4px;
  color: var(--muted);
}

.debug-step-summary {
  margin: 8px 0 0 36px;
  color: var(--muted);
  font-size: 12px;
}

.debug-payload {
  margin: 12px 0 0 36px;
}

.debug-payload > span {
  display: block;
  margin-bottom: 6px;
  color: var(--muted);
  font-size: 11px;
}

.debug-payload pre {
  max-height: 520px;
  margin: 0;
  padding: 12px;
  overflow: auto;
  border: 1px solid var(--border);
  border-radius: 4px;
  background: var(--surface-2);
  color: var(--text);
  font-family: var(--font-mono);
  font-size: 11px;
  line-height: 1.55;
  white-space: pre-wrap;
  overflow-wrap: anywhere;
}

.debug-tools > summary {
  cursor: pointer;
  color: var(--muted);
  font-size: 12px;
}

.debug-tools > p {
  margin: 6px 0 0;
  font-size: 12px;
  line-height: 1.7;
  word-break: break-all;
}

.debug-payload.err pre {
  border-color: color-mix(in srgb, var(--err) 36%, var(--border));
}

.event-detail-message,
.event-detail-reply p,
.event-decision p {
  margin: 0;
  overflow-wrap: anywhere;
  white-space: pre-wrap;
}

.event-detail-message {
  margin-top: 12px;
  color: var(--text);
  line-height: 1.65;
}

.event-quote {
  display: flex;
  align-items: flex-start;
  gap: 8px;
  width: 100%;
  margin-top: 12px;
  padding: 8px 12px;
  border: 0;
  border-left: 3px solid var(--border-strong);
  border-radius: 0 var(--radius-md) var(--radius-md) 0;
  background: var(--surface-2);
  color: var(--text-secondary);
  font: inherit;
  font-size: 13px;
  line-height: 1.55;
  text-align: left;
}

.event-quote.linked {
  cursor: pointer;
}

.event-quote.linked:hover {
  border-left-color: var(--accent);
}

.event-quote-icon {
  flex: none;
  margin-top: 4px;
  color: var(--muted);
}

.event-quote-body {
  min-width: 0;
}

.event-quote-body strong {
  display: block;
  color: var(--text);
  font-size: 12px;
  font-weight: 600;
}

.event-quote-text {
  display: -webkit-box;
  overflow: hidden;
  -webkit-box-orient: vertical;
  -webkit-line-clamp: 2;
  overflow-wrap: anywhere;
}

.event-quote + .event-detail-message {
  margin-top: 8px;
}

.event-detail-row.flash {
  animation: event-flash 1.6s ease-out;
}

@keyframes event-flash {
  from { background: color-mix(in srgb, var(--accent) 14%, transparent); }
  to { background: transparent; }
}

.event-recall-summary {
  margin-top: 12px;
  padding: 10px 12px;
  border-left: 3px solid var(--warn);
  background: var(--surface-2);
}

.event-recall-summary strong,
.event-recall-summary span {
  display: block;
  font-size: 12px;
}

.event-recall-summary p {
  margin: 4px 0;
  color: var(--text);
  line-height: 1.55;
}

.event-image-grid {
  display: flex;
  flex-wrap: wrap;
  gap: 10px;
  margin-top: 12px;
}

.event-memories {
  margin-top: 12px;
  padding: 10px 12px;
  border: 1px solid var(--border);
  border-radius: 6px;
  background: color-mix(in srgb, var(--surface-2) 72%, transparent);
}

.event-memories > strong {
  display: block;
  margin-bottom: 8px;
  font-size: 12px;
  color: var(--muted);
}

/* 收起时整块只占一行；展开后才让出空间给条目。 */
.event-memory-toggle {
  display: flex;
  align-items: center;
  gap: 6px;
  width: 100%;
  padding: 0;
  border: 0;
  background: none;
  color: var(--muted);
  font: inherit;
  font-size: 12px;
  text-align: left;
  cursor: pointer;
}

.event-memory-toggle:hover {
  color: var(--text);
}

.event-memory-peek {
  overflow: hidden;
  flex: 1;
  min-width: 0;
  font-size: 11px;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.event-memory-list {
  display: grid;
  margin-top: 8px;
  gap: 6px;
}

.event-memory-item {
  padding: 7px 9px;
  border-left: 3px solid var(--accent);
  border-radius: 4px;
  background: var(--surface-1);
}

.event-memory-head,
.event-memory-meta {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px 10px;
}

.event-memory-head strong {
  font-size: 13px;
}

.event-memory-item p {
  margin: 5px 0 4px;
  line-height: 1.5;
  white-space: pre-wrap;
  overflow-wrap: anywhere;
}

.event-memory-item pre {
  margin: 7px 0 6px;
  padding: 8px;
  overflow: auto;
  border-radius: 4px;
  background: var(--surface-2);
  font: inherit;
  font-size: 12px;
  line-height: 1.55;
  white-space: pre-wrap;
  overflow-wrap: anywhere;
}

.event-memories.temporary .event-memory-item {
  border-left-color: var(--warn);
}

.event-memory-meta {
  font-size: 11px;
}

.event-image-preview {
  display: grid;
  width: 96px;
  flex: 0 0 96px;
  aspect-ratio: 1;
  padding: 0;
  place-items: center;
  overflow: hidden;
  border: 1px solid var(--border);
  border-radius: 6px;
  background: var(--surface-2);
  color: var(--muted);
  cursor: zoom-in;
  transition: border-color 150ms ease, background 150ms ease;
}

.event-image-preview:hover {
  border-color: var(--border-strong);
  background: var(--surface);
}

.event-image-preview:focus-visible {
  outline: 2px solid var(--accent);
  outline-offset: 2px;
}

.event-image-preview img {
  display: block;
  width: 100%;
  height: 100%;
  object-fit: contain;
}

.event-image-preview.unavailable {
  cursor: default;
}

.event-image-preview.unavailable:hover {
  border-color: var(--border);
  background: var(--surface-2);
}

.event-image-unavailable {
  display: inline-flex;
  flex-direction: column;
  align-items: center;
  gap: 8px;
  font-size: 12px;
}

.event-image-lightbox {
  position: fixed;
  inset: 0;
  z-index: 220;
  display: grid;
  place-items: center;
  padding: 20px;
  background: rgba(10, 8, 11, 0.82);
  backdrop-filter: blur(4px);
}

.event-image-lightbox-dialog {
  display: flex;
  width: min(1120px, 100%);
  max-height: calc(100dvh - 40px);
  flex-direction: column;
  overflow: hidden;
  border: 1px solid var(--border-strong);
  border-radius: 6px;
  background: var(--surface);
  box-shadow: var(--shadow-lg);
}

.event-image-lightbox-header {
  display: flex;
  min-height: 48px;
  align-items: center;
  gap: 12px;
  padding: 8px 10px 8px 16px;
  border-bottom: 1px solid var(--border);
}

.event-image-lightbox-header > span {
  min-width: 0;
  flex: 1;
  overflow: hidden;
  color: var(--muted);
  font-size: 12px;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.event-image-lightbox-body {
  display: grid;
  min-height: 0;
  place-items: center;
  overflow: auto;
  padding: 16px;
  background: #0b090c;
}

.event-image-lightbox-body img {
  display: block;
  max-width: 100%;
  max-height: calc(100dvh - 120px);
  object-fit: contain;
}

.event-decision {
  display: grid;
  grid-template-columns: 18px minmax(0, 1fr);
  gap: 10px;
  margin-top: 14px;
  padding: 12px 14px;
  border-left: 3px solid var(--border-strong);
  background: var(--surface-2);
}

.event-decision-heading,
.event-reply-heading {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px 12px;
}

.event-decision-heading {
  margin-bottom: 4px;
}

.event-decision-heading strong {
  margin-bottom: 0;
}

.event-decision-elapsed {
  font-size: 12px;
}

.event-delivery-inline {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  color: var(--muted);
  font-size: 12px;
}

.event-delivery-inline.ok > svg { color: var(--ok); }

.event-delivery {
  display: grid;
  grid-template-columns: 18px minmax(0, 1fr);
  gap: 10px;
  align-items: start;
  margin-top: 10px;
  padding: 10px 12px;
  border: 1px solid var(--border);
  border-radius: 6px;
  color: var(--muted);
}

.event-subtasks {
  margin-top: 10px;
  padding: 8px 12px;
  border: 1px solid var(--border);
  border-radius: 6px;
}

.event-subtasks > strong {
  display: block;
  margin-bottom: 4px;
  font-size: 12px;
  color: var(--muted);
}

.event-subtasks > ul {
  margin: 0;
  padding: 0;
  list-style: none;
  display: grid;
  gap: 6px;
}

.event-subtasks > ul > li {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 4px 8px;
  font-size: 13px;
}

.event-subtasks > ul > li > p {
  flex-basis: 100%;
  margin: 0;
  font-size: 12px;
}

.subtask-name {
  font-weight: 500;
}

.subtask-debug-action {
  flex-basis: 100%;
}

.subtask-debug-panel {
  flex-basis: 100%;
  min-width: 0;
}

.event-delivery.quiet {
  margin-top: 8px;
  padding: 0;
  border: 0;
  grid-template-columns: 16px minmax(0, 1fr);
  gap: 8px;
  align-items: center;
}

.event-delivery.quiet strong {
  color: var(--muted);
  font-size: 12px;
  font-weight: 500;
}

.event-delivery.ok { color: var(--ok); }
.event-delivery.warn { color: var(--warn); }
.event-delivery.err { color: var(--err); }
.event-delivery p { margin: 3px 0 0; color: var(--text-secondary); }

.event-decision.ok {
  border-left-color: var(--ok);
}

.event-decision.warn {
  border-left-color: var(--warn);
}

.event-decision.err {
  border-left-color: var(--err);
}

.event-decision strong,
.event-detail-reply strong {
  display: block;
  margin-bottom: 4px;
  font-size: 12px;
}

.event-decision p,
.event-detail-reply p {
  color: var(--muted);
  font-size: 13px;
  line-height: 1.55;
}



.event-technical {
  margin-top: 8px;
  font-size: 11px;
}

.event-loading,
.event-load-more {
  display: flex;
  align-items: center;
  justify-content: center;
  gap: 8px;
  padding: 30px;
  color: var(--muted);
}

.event-load-more {
  border-top: 1px solid var(--border);
  padding: 18px;
}

@media (max-width: 720px) {
  .event-filter-row {
    align-items: flex-start;
    flex-direction: column;
    gap: 7px;
  }

  .event-range,
  .event-result-filter {
    width: 100%;
  }

  .event-range button {
    flex: 1 0 auto;
  }

  /* 每行 3 个、刚好两行。之前是 6 列再让按钮跨 2/3 列，那套值是按 5 个
     筛选项算的；现在有 6 个，会排成 3 + 2 + 1 的错落三行。 */
  .event-result-filter {
    display: grid;
    grid-template-columns: repeat(3, minmax(0, 1fr));
    overflow: visible;
  }

  .event-result-filter button {
    justify-content: center;
    min-width: 0;
    padding-inline: 7px;
  }

  .event-detail-list {
    padding: 0 18px;
  }

  .event-detail-row {
    grid-template-columns: minmax(0, 1fr);
    gap: 10px;
  }

  .event-detail-time {
    flex-direction: row;
    align-items: baseline;
  }

  .event-image-grid {
    gap: 8px;
  }

  .event-image-preview {
    width: 84px;
    flex-basis: 84px;
  }

  .event-image-lightbox {
    padding: 10px;
  }

  .event-image-lightbox-dialog {
    max-height: calc(100dvh - 20px);
  }

  .event-image-lightbox-body {
    padding: 8px;
  }

  .debug-step-summary,
  .debug-payload {
    margin-left: 0;
  }
}
</style>
