// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/SuInk/diana/internal/secretmask"
	"github.com/SuInk/diana/model/applog"
)

func (r *Runtime) prepareResolverVideoDelivery(videoURLs []string) resolverVideoDelivery {
	delivery := resolverVideoDelivery{
		Direct:  make([]string, 0, len(videoURLs)),
		Uploads: make([]resolverVideoUpload, 0, 1),
	}
	for _, videoURL := range videoURLs {
		path := localMediaPath(videoURL)
		if path == "" {
			delivery.Direct = append(delivery.Direct, videoURL)
			continue
		}
		upload, ok := resolverVideoUploadFromPath(path)
		if !ok {
			delivery.Direct = append(delivery.Direct, videoURL)
			continue
		}
		if sharedURL, ok := r.shareLocalMedia(path); ok {
			delivery.Direct = append(delivery.Direct, sharedURL)
			delivery.SharedUploads = append(delivery.SharedUploads, upload)
			continue
		}
		delivery.Uploads = append(delivery.Uploads, upload)
	}
	return delivery
}

func (r *Runtime) prepareForwardResolverVideoDelivery(messages []OutgoingMessage) ([]OutgoingMessage, []resolverVideoUpload, []resolverVideoUpload) {
	forwardMessages := make([]OutgoingMessage, 0, len(messages))
	uploads := make([]resolverVideoUpload, 0)
	sharedUploads := make([]resolverVideoUpload, 0)
	for _, msg := range messages {
		delivery := r.prepareResolverVideoDelivery(msg.VideoURLs)
		msg.VideoURLs = delivery.Direct
		if !outgoingMessageEmpty(msg) {
			forwardMessages = append(forwardMessages, msg)
		}
		uploads = append(uploads, delivery.Uploads...)
		sharedUploads = append(sharedUploads, delivery.SharedUploads...)
	}
	return forwardMessages, uploads, sharedUploads
}

func (r *Runtime) deliveryEvidence(event MessageEvent, messageIDs []string) ([]string, bool, error) {
	if len(messageIDs) > 0 {
		return messageIDs, true, nil
	}
	return messageIDs, r.outboundResultAcknowledged(event, nil), nil
}

func (r *Runtime) deliverChunks(ctx context.Context, event MessageEvent, chunks []string, cfg BotConfig, decoration outboundDecoration) ([]string, error) {
	// 这一轮机器人用 phone_call 打了电话：电话就是回应，文字不发到平台上（聊天页照常显示）。
	if !event.webChat && r.dialedThisTurn(event) {
		log.Printf("diana: call plugin: 这一轮拨了电话，不往平台发文字（%d 段）", len(chunks))
		return nil, nil
	}
	if subscriptionPushKindFromContext(ctx) == subscriptionPushRSSWatch && !decoration.LiteralText {
		chunks = rssWatchMediaChunks(chunks)
	}
	sentChunks := 0
	messageIDs := make([]string, 0, len(chunks))
	// 收尾填的按钮挂在最后一条文字上：按钮是给对方「接下来」用的，挂在第一条会被
	// 后面几条顶上去。独立语音挂不了按钮，那就不挂。
	lastTextChunk := -1
	for index, chunk := range chunks {
		if strings.TrimSpace(chunk) != "" && !isStandaloneRecordReply(chunk) {
			lastTextChunk = index
		}
	}
	progress, _ := deliveryProgressFromContext(ctx)
	for index, chunk := range chunks {
		if strings.TrimSpace(chunk) == "" {
			continue
		}
		// 订阅补投：上一轮已经送达的分段不再发。仍按已发计数，@ 和引用不会挪到后一段。
		chunkKey := ""
		if progress != nil {
			chunkKey = deliveryChunkKey(index, chunk)
			if progress.delivered(chunkKey) {
				sentChunks++
				continue
			}
		}
		typingIndicatorFromContext(ctx).resume()
		if sentChunks == 0 && event.Kind == EventKindGroup && !decoration.LiteralText &&
			NormalizePlatformID(firstNonEmpty(event.Platform, cfg.Platform)) == PlatformQQOfficial {
			chunk = qqOfficialDropLeadingSenderMention(chunk, event.UserID)
		}
		msg := OutgoingMessage{
			telegramRichReply: event.telegramRichReply,
			Text:              chunk,
			LiteralText:       decoration.LiteralText,
			NoPlainAtMentions: subscriptionPushKindFromContext(ctx) != "",
		}
		if len(decoration.mathPages) > 0 {
			msg.Text = chunk[:leadingAddressMarkersLength(chunk)]
			msg.ImageURLs = decoration.mathPages
		}
		if !decoration.LiteralText && !isStandaloneRecordReply(chunk) {
			msg.MarkdownStyle = finalizeQQExtrasFromContext(ctx).markdownStyle()
		}
		if index == lastTextChunk && !decoration.LiteralText {
			msg.Buttons, msg.ButtonFontSize = finalizeButtonsFromContext(ctx).take()
			var feedback bool
			msg.Suggestions, msg.Card, feedback = finalizeQQExtrasFromContext(ctx).takeLast()
			if event.Platform == PlatformQQOfficial {
				// 赞踩栏只有模型在收尾时要了才挂，而且只挂在单聊。
				msg.QQFeedback = feedback && event.Kind == EventKindPrivate
				msg.QQKeyboardTemplate = cfg.QQOfficialKeyboardTemplate
			}
		}
		releaseMedia := func() {}
		if subscriptionPushKindFromContext(ctx) == subscriptionPushRSSWatch && !msg.LiteralText {
			msg = rssWatchOutgoingImages(msg)
			if len(msg.VideoURLs) > 0 {
				if platform, _ := r.outboundPlatformForEvent(event); platform == PlatformTelegram {
					var prepareErr error
					msg, releaseMedia, prepareErr = rssWatchTelegramVideos(ctx, rssWatchTelegramVideoClient(), msg)
					if prepareErr != nil {
						return messageIDs, prepareErr
					}
				}
			}
		}
		if event.Kind == EventKindGroup {
			msg.GroupID = event.GroupID
			// 语音必须保持为独立 record 段；普通回复仍让第一条带 reply 元数据。
			if sentChunks == 0 && !isStandaloneRecordReply(chunk) {
				// auto 档不在这里补装饰件：模型已经在正文里自行写出引用标记和 @，
				// 运行时再补一遍就又变成每条都带。
				// 原消息已撤回时不挂引用：引用一条不存在的消息要么发送失败，
				// 要么在界面上渲染成怪东西。回复本身照常发出。
				// 同一个人追发并进这一轮时挂在最晚那条上，见 replyAnchorEvent。
				anchor := r.replyAnchorEvent(ctx, event)
				mode := replyReferenceMode(cfg)
				forceBacklogReference := mode == ReplyDecorationAuto && r.autoReferenceBackloggedReply(anchor)
				if mode == ReplyDecorationAuto {
					if modelReplyTo := finalizeReplyToFromContext(ctx).take(); modelReplyTo != "" {
						if targetID := r.resolveModelReplyTargetID(ctx, event, modelReplyTo); targetID != "" {
							msg.ReplyMessageID = targetID
						}
					}
				}
				if msg.ReplyMessageID == "" && decoration.ReplyToCurrent && (mode == ReplyDecorationOn || forceBacklogReference) && !r.inboundTriggerRecalled(anchor) {
					msg.ReplyMessageID = anchor.MessageID
				}
				if decoration.mentionEnabled(cfg) {
					msg.MentionUserID = decoration.MentionUserID
				}
			}
		} else {
			msg.UserID = event.UserID
		}
		if sentChunks == 0 && decoration.ReplyMessageID != "" {
			msg.ReplyMessageID = decoration.ReplyMessageID
		}
		sendCtx := ctx
		if sentChunks > 0 {
			// 聊天页和通话不发到平台：分段间隔防的风控、模拟打字装的样子都用不上。
			// 通话里更不能等，第二条要等一两秒才到，前面那句短的就得陪着干等。
			if !event.webChat {
				interval := chunkSendInterval(cfg, chunk)
				// 这一轮还没发完，等待期间重新点亮输入状态：空着的话，多条回复中间
				// 看上去就是「正在输入」断了。
				typingIndicatorFromContext(ctx).resume()
				select {
				case <-ctx.Done():
					releaseMedia()
					return messageIDs, ctx.Err()
				case <-time.After(interval):
				}
			}
			sendCtx = withContinuousOutboundDelivery(ctx)
		}
		result, err := r.sendOutgoingWithResult(withDeliveryProgressScope(sendCtx, chunkKey), event, msg)
		releaseMedia()
		if err != nil {
			return messageIDs, err
		}
		progress.record(chunkKey)
		if messageID := apiMessageID(result); messageID != "" {
			messageIDs = append(messageIDs, messageID)
		}
		sentChunks++
	}
	return messageIDs, nil
}

// ReplyPlainText 原样回复这条入站消息所在的会话（不做提及、表情等加工），
// 给登录回执这类拦截在对话逻辑之前的系统消息用。走的是普通回复通道，所以
// QQ 官方机器人会带上这条消息的 msg_id 当被动回复发，不需要主动消息额度。
func (r *Runtime) ReplyPlainText(ctx context.Context, event MessageEvent, text string) error {
	return r.sendOutgoing(ctx, event, OutgoingMessage{Text: text, LiteralText: true})
}

func (r *Runtime) sendOutgoing(ctx context.Context, event MessageEvent, msg OutgoingMessage) error {
	_, err := r.sendOutgoingWithResult(ctx, event, msg)
	return err
}

func (r *Runtime) sendOutgoingWithResult(ctx context.Context, event MessageEvent, msg OutgoingMessage) (map[string]any, error) {
	msg = routeOutgoingToEvent(event, msg)
	msg = maskOutgoingSecrets(msg)
	var audioErr error
	msg, audioErr = r.prepareChannelAudio(msg)
	if audioErr != nil {
		return nil, audioErr
	}
	msg = r.resolveOutgoingLocalImages(msg)
	if !msg.LiteralText {
		msg = r.applyOutgoingReplyMarker(ctx, event, msg)
		msg = r.normalizeOutgoingMentions(event, msg)
		msg = r.resolveOutgoingMentionNames(event, msg)
		// 纯文本平台的代码围栏留到这里才去：分条要靠它把代码整块留在一条里。
		if strings.Contains(msg.Text, "```") {
			// 平台按实际发出去的通道算：默认配置可能属于另一个平台（多通道时）。
			cfg := r.effectiveConfigForEvent(event)
			if platform, err := r.outboundPlatformForEvent(event); err == nil && platform != "" {
				cfg.Platform = platform
			}
			if markdownToPlainForConfig(cfg) {
				msg.Text = stripCodeFenceLines(msg.Text)
			}
		}
	}
	// 回复里照抄的入站占位（<face/>、<video/>、写歪的 <image …>…</image>、空 <sticker>）在
	// 所有平台的出口统一去掉；删完什么都不剩的这条不发。
	platform, _ := r.outboundPlatformForEvent(event)
	var dropped bool
	if msg, dropped = sanitizeOutgoingMessagePlaceholders(msg, platform); dropped {
		return nil, nil
	}
	if blockedErr := r.blockedGroupSendError(event); blockedErr != nil {
		return nil, blockedErr
	}
	if replySuppressionSendGuardEnabled(ctx) && !replySuppressionOutboundGateHeld(ctx) {
		var result map[string]any
		err := r.withReplySuppressionOutboundGate(ctx, event, func(sendCtx context.Context) error {
			var sendErr error
			result, sendErr = r.sendOutgoingWithResult(sendCtx, event, msg)
			return sendErr
		})
		return result, err
	}
	if r.channel == nil {
		return nil, fmt.Errorf("diana: channel is not configured")
	}
	if replySuppressionSendGuardEnabled(ctx) {
		if restriction, blocked := r.activeReplySuppression(event, time.Now()); blocked {
			r.recordReplySuppressionBlocked(event, restriction)
			return nil, errReplySuppressedBeforeSend
		}
	}
	// 图片审核放在抑制分支之后：那个分支会带着新 ctx 重进本函数一次，放在前面就会
	// 为同一组图跑两遍模型（和 sendForwardNodesWithResult 的文字审核同理）。
	msg = r.auditOutgoingImages(ctx, event, msg)
	if replyTriggerGateEnabled(ctx) && errors.Is(context.Cause(ctx), errSessionResetAborted) {
		return nil, errSessionResetAborted
	}
	if err := r.interruptedReplyError(ctx, event); err != nil {
		return nil, err
	}
	// 已经写到外部系统的这一轮不能丢：丢了用户就看不到「已经做完了」。
	if turnID, superseded := r.inboundTurnSuperseded(ctx, event); superseded && !hasExternalSideEffect(ctx) {
		r.recordInboundTurnSupersededBeforeSend(ctx, event, turnID)
		return nil, errInboundTurnSuperseded
	}
	if r.chatInPreempted(ctx, event) {
		return nil, errChatInPreemptedByOwnReply
	}
	action := "send_private_msg"
	if event.Kind == EventKindGroup {
		action = "send_group_msg"
	}
	// 同一条入站事件重跑时，已经成功送达的这一步不再发第二遍。
	stepKey, replayedMessageID, alreadyDelivered := r.claimOutboundStep(ctx, outgoingMessageFingerprint(msg))
	if alreadyDelivered {
		outboundTurnFromContext(ctx).recordSentMessageID(replayedMessageID)
		r.noteSenderTurnDelivered(ctx, event)
		return replayedOutboundResult(replayedMessageID), nil
	}
	r.recordInboundDelivery(outboundTurnID(ctx), event, OutboundDeliveryGenerated, "", "")
	r.recordInboundDelivery(outboundTurnID(ctx), event, OutboundDeliverySendAttempted, "", "")
	ctx = outboundMessageContext(ctx, msg)
	refreshMedia, releaseMedia, err := r.leaseOutgoingMedia(msg)
	if err != nil {
		r.recordInboundDelivery(outboundTurnID(ctx), event, OutboundDeliveryFailed, "", err.Error())
		return nil, err
	}
	defer releaseMedia()
	result, err := r.executeOutboundCall(ctx, event, action, func(callCtx context.Context) (map[string]any, error) {
		if err := refreshMedia(); err != nil {
			return nil, err
		}
		attempts := r.effectiveConfigForEvent(event).SendRetryAttempts
		if replySuppressionSendGuardEnabled(ctx) || event.Kind == EventKindGroup || r.outboundBackoffEnabled(event) {
			attempts = 1
		}
		return r.sendChannelWithRetry(callCtx, msg, attempts, event)
	})
	if err != nil {
		r.recordInboundDelivery(outboundTurnID(ctx), event, OutboundDeliveryFailed, "", err.Error())
		if errors.Is(err, errOutboundOutcomeUnconfirmed) {
			r.noteSenderTurnUnconfirmed(ctx, event)
		}
		return nil, err
	}
	messageID := apiMessageID(result)
	sentTime := apiMessageTime(result)
	echo, hasEcho := r.outboundEchoes.observed(event, messageID)
	if hasEcho && sentTime == 0 && echo.Time > 0 {
		sentTime = echo.Time
	}
	if sentTime > 0 {
		r.observePlatformTimestamp(event, sentTime)
	}
	if r.outboundResultAcknowledged(event, result) {
		r.recordInboundDelivery(outboundTurnID(ctx), event, OutboundDeliveryAcknowledged, messageID, "")
		// 回推常常比发送回执先到，那时还没有 outbound_message_id 可关联，self_echo_at
		// 就一直空着；回执记下之后补关联一次。
		if hasEcho {
			r.recordInboundSelfEcho(echo)
		} else {
			r.watchOutboundEcho(outboundTurnID(ctx), event, action, messageID)
		}
	}
	r.recordOutboundStep(ctx, stepKey, messageID)
	if !telegramMessageNeedsSteps(msg) {
		r.rememberImageModels(event, msg, messageID)
	}
	reportMidTurnText(ctx, msg.Text)
	r.recordSentMessage(ctx, msg)
	outboundTurnFromContext(ctx).recordSentMessageID(messageID)
	r.groupOwnSends.note(event, time.Now())
	if outboundContextRememberEnabled(ctx) {
		// 连发交接据此落定（见 sender_burst.go）。结果不明的发送经回推或历史确认送达后
		// 也走到这里（confirmOutboundOutcome 返回成功）；确认不了的是
		// errOutboundOutcomeUnconfirmed 另记为结果不明，不能通过补充消息重排而重发。
		r.noteSenderTurnDelivered(ctx, event)
		if !r.rememberTelegramPhotoResults(ctx, event, msg, result) {
			r.rememberOutgoingWithMessageIDAndTime(ctx, event, msg, messageID, sentTime)
		}
	} else {
		r.markConsumedControlMessageID(sessionKey(event), messageID)
	}
	return result, nil
}

// watchOutboundEcho 在后台等一条已有回执的消息的回推，等不到就把投递阶段改成
// echo_missing。
//
// 接入端回了 message_id 只说明它收下了请求：实测一条约一千字的群回复拿到了
// message_id，QQ 却始终没推回来，群里也没有，后台照样显示「已确认接收」。
// 正常上报自身消息的账号，回推一两秒内就到；只认这类账号，没开上报的、
// Telegram 这类没有回推的平台都不判。
func (r *Runtime) watchOutboundEcho(turnID string, event MessageEvent, action, messageID string) {
	if strings.TrimSpace(messageID) == "" || r.currentPlatform(event) != PlatformOneBotV11 {
		return
	}
	// 用定时器而不是挂一个协程干等：回推在追踪器里留五分钟，到点再查一次就够了。
	echoWait, _ := r.outboundEchoes.timings()
	time.AfterFunc(echoWait, func() {
		if _, echoed := r.outboundEchoes.observed(event, messageID); echoed || !r.outboundEchoes.reportsEchoes(event) {
			return
		}
		detail := fmt.Sprintf("接入端返回了消息 ID %s，但 %s 内没有收到 QQ 回推", messageID, echoWait)
		r.recordInboundDelivery(turnID, event, OutboundDeliveryEchoMissing, "", detail)
		r.logOutboundOutcome(event, action, applog.LevelError, "outbound_echo_missing", "QQ 没有回推这条消息，可能没送达", detail,
			map[string]any{"outbound_message_id": messageID})
	})
}

func (r *Runtime) outboundResultAcknowledged(event MessageEvent, result map[string]any) bool {
	if len(result) > 0 {
		return true
	}
	r.mu.RLock()
	channel := r.channel
	r.mu.RUnlock()
	if multi, ok := channel.(*MultiChannel); ok {
		binding, err := multi.bindingFor(event.ProfileID, event.Platform)
		if err != nil {
			return false
		}
		_, ok := binding.Channel.(ResultChannel)
		return ok
	}
	_, ok := channel.(ResultChannel)
	return ok
}

// recordInboundDelivery 推进入站事件的投递审计。inboundEventID 是这一轮对应的
// 入站事件 id（队列里领到的那一条），知道的话存储层按主键定位，不扫表。
func (r *Runtime) recordInboundDelivery(inboundEventID string, event MessageEvent, stage OutboundDeliveryStage, outboundMessageID, detail string) {
	r.mu.RLock()
	store, _ := r.inboundStore.(InboundEventDeliveryAuditStore)
	r.mu.RUnlock()
	if store == nil || strings.TrimSpace(event.MessageID) == "" {
		return
	}
	auditCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	var err error
	if byID, ok := store.(InboundEventDeliveryByIDStore); ok && strings.TrimSpace(inboundEventID) != "" {
		err = byID.RecordInboundEventDeliveryByID(auditCtx, inboundEventID, event, stage, outboundMessageID, detail)
	} else {
		err = store.RecordInboundEventDelivery(auditCtx, event, stage, outboundMessageID, detail)
	}
	if err != nil {
		log.Printf("diana persist outbound delivery stage failed: %v", err)
	}
}

// outboundTurnID 是这一轮对应的入站事件 id；不在入站队列里处理时为空。
func outboundTurnID(ctx context.Context) string {
	if turn := outboundTurnFromContext(ctx); turn != nil {
		return turn.id
	}
	return ""
}

func repositoryWatchDeliveryTargets(item Reminder) []MessageEvent {
	targetValues := decodeReminderDeliveryTargets(item.NotificationTargetsJSON)
	if len(targetValues) == 0 {
		return []MessageEvent{reminderSourceEvent(item)}
	}
	targets := make([]MessageEvent, 0, len(targetValues))
	// 建订阅时已经去过重，但更早写下的订阅没经过这一步；同一个目标出现两次，
	// 一条动态就会原样发两遍。投递前再去一次，代价只有一个 map。
	seen := make(map[string]struct{}, len(targetValues))
	for _, target := range targetValues {
		event := MessageEvent{Kind: EventKindPrivate, Platform: target.Platform, ProfileID: target.ProfileID, ContextNamespace: target.ContextNamespace, UserID: target.UserID}
		if target.GroupID != "" {
			// UserID 保留：群目标的去重键只看群号（见 messageEventDeliveryKey），
			// 留着它不影响去重；群里推送不会 @ 它，见 deliverNoticeWithReply。
			event.Kind, event.GroupID = EventKindGroup, target.GroupID
		}
		key := messageEventDeliveryKey(event)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		targets = append(targets, event)
	}
	if len(targets) == 0 {
		return []MessageEvent{reminderSourceEvent(item)}
	}
	return targets
}

// messageEventDeliveryKey 把一个投递目标压成可比较的字符串。平台侧的 ID 大小写
// 不敏感（Telegram 用户名、QQ 号都不区分），统一小写再比。
func messageEventDeliveryKey(event MessageEvent) string {
	id := event.UserID
	if event.Kind == EventKindGroup {
		id = event.GroupID
	}
	return strings.ToLower(strings.Join([]string{event.Platform, event.ProfileID, event.ContextNamespace, string(event.Kind), id}, "|"))
}

// chunkOverflowAllowance 返回这个上限下实际允许超出多少。
// 「碎片」是相对分条长度而言的：上限本身只有几个字时（测试里会这么用），
// 固定容差会把一切都吞掉，所以再按上限的四分之一压一道。
func chunkOverflowAllowance(chunkSize int) int {
	if allowance := chunkSize / 4; allowance < chunkOrphanTolerance {
		return allowance
	}
	return chunkOrphanTolerance
}

// chunkTextByLength 是发言和通知共用的长度兜底切分：超过 chunkSize 就在 chunkSize
// 之内找一个体面的断点，空段直接丢掉。两条投递路径的分条规则不同（发言认空行，
// 通知不认），但「怎么切一段超长文本」必须只有一份实现——之前各写一遍，结果修
// 好了发言那边、通知那边还在从人名和链接中间硬切。
func chunkTextByLength(text string, chunkSize int) []string {
	if chunkSize <= 0 {
		if text = strings.TrimSpace(text); text != "" {
			return []string{text}
		}
		return nil
	}
	runes := []rune(strings.TrimSpace(text))
	var out []string
	// 只在明显超长时才切。分条长度是人格偏好，不是平台硬限制（那个是
	// notificationChunkSize，宽得多），为了守住它而多发一条碎片是本末倒置：
	// 162 字撞上 160 的上限，切出来是「…正规零售版5060」加一条「Ti」。
	//
	// 加了这道门槛之后，切出来的尾巴一定长于容差——循环进得来就说明总长超过
	// chunkSize+容差，而切点不会超过 chunkSize，余下的自然更长。所以碎片不只是
	// 这一次不出现，是不可能出现。
	allowance := chunkOverflowAllowance(chunkSize)
	for len(runes) > chunkSize+allowance {
		cut := replyChunkCut(runes, chunkSize)
		if trimmed := strings.TrimSpace(string(runes[:cut])); trimmed != "" {
			out = append(out, trimmed)
		}
		runes = runes[cut:]
	}
	if trimmed := strings.TrimSpace(string(runes)); trimmed != "" {
		out = append(out, trimmed)
	}
	return out
}

// replyChunkCut 给超长段落找一个体面的切分点：优先窗口内最后一个换行，退而
// 求其次找空白，都没有才按字数硬切。硬切会把排行榜这类逐行列表从人名中间
// 劈开，拆成「9. t」和「：0（初识）」两条消息。只在窗口后 2/3 内回退，免得
// 某行特别长时切出一堆碎条。
func replyChunkCut(runes []rune, chunkSize int) int {
	floor := chunkSize / 3
	// 从后往前找断点，同一优先级取最靠后的那个：换行 > 句末 > 分句 > 空白。
	//
	// 只找换行和空白是不够的——中文既没有词间空格，一段纯中文里这两样一个都没有，
	// 于是每次都退回硬切，把「所以不会」和「冒充自己亲身体验过」劈成两条。标点是
	// 中文里唯一的断点，必须认。
	var cuts [3]int
	for i := chunkSize; i > floor; i-- {
		rank := replyCutRank(runes[i-1])
		if rank > 0 && cuts[rank-1] == 0 {
			cuts[rank-1] = i
		}
	}
	for _, cut := range cuts {
		if cut > 0 {
			return cut
		}
	}
	return chunkSize
}

// maskOutgoingSecrets 是外发消息的最后一道：正文里出现已登记的凭据原文（API Key、
// 平台令牌、插件 Cookie……）就换成掩码。模型本不该拿到这些原文，这一道防的是
// 其他路子漏进来之后被原样发进群——群里的人不是主人，也没有 WebUI 的查看权限。
// 只认已登记的原文，不按形态猜：聊天里别人贴的链接、代码片段照常发。
func maskOutgoingSecrets(msg OutgoingMessage) OutgoingMessage {
	msg.Text = secretmask.Known(msg.Text)
	if len(msg.Segments) == 0 {
		return msg
	}
	segments := make([]MessageSegment, len(msg.Segments))
	for index, segment := range msg.Segments {
		segments[index] = segment
		text, ok := segment.Data["text"]
		if !ok {
			continue
		}
		if masked := secretmask.Known(text); masked != text {
			data := make(map[string]string, len(segment.Data))
			for key, value := range segment.Data {
				data[key] = value
			}
			data["text"] = masked
			segments[index].Data = data
		}
	}
	msg.Segments = segments
	return msg
}
