// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/SuInk/diana/model/agent"
)

type midTurnTextKey struct{}

// 只跟踪这一条中途 send 的正文。文件、贴纸和其他并发发送不用这个上下文。
func reportMidTurnText(ctx context.Context, text string) {
	if report, _ := ctx.Value(midTurnTextKey{}).(func(string)); report != nil {
		report(text)
	}
}

// makeMidTurnSendFunc 为主回复 Agent 提供中途发送能力（all-terminate 规则）：
// 同一步把 send 和其他工具并发调用，或在 codemode 脚本内 await tools.send({...}) 时，
// 立刻把进展文字、贴表情回应或贴纸发到当前会话而不结束本轮；单独只调 send 仍直接收尾。
func (r *Runtime) makeMidTurnSendFunc(ctx context.Context, cfg BotConfig, event MessageEvent, owner bool, parser *chatGatewayReplyParser) func(context.Context, agent.MidTurnSendInput) (string, error) {
	holder := finalizeReactionFromContext(ctx)
	images := imageAnnouncementSinkFrom(ctx)
	return func(callCtx context.Context, input agent.MidTurnSendInput) (string, error) {
		if r == nil {
			return "", fmt.Errorf("runtime 未初始化")
		}
		if err := callCtx.Err(); err != nil {
			return "", err
		}
		if holder != nil && r.groupStopDropsReply(event, holder.proactiveTriggered, time.Now()) != nil {
			return "", fmt.Errorf("本群已要求暂停发言")
		}
		if parser != nil {
			parsed, err := parser.parse(&agent.Response{Text: input.Text, FinalizeFields: input.FinalizeFields}, true)
			if err != nil {
				return "", err
			}
			input.Text, input.FinalizeFields = parsed.Text, parsed.FinalizeFields
		} else {
			input.Text = r.cleanOutgoingExpressions(event, input.Text)
		}
		reactionEmoji := strings.TrimSpace(input.FinalizeFields[reactionFinalizeFieldName])
		reactionTarget := strings.TrimSpace(input.FinalizeFields[reactionTargetFinalizeFieldName])
		replyToTarget := strings.TrimSpace(input.FinalizeFields[replyToFinalizeFieldName])
		stickerQuery := strings.TrimSpace(input.FinalizeFields[stickerFinalizeFieldName])
		stickerOrder := strings.TrimSpace(input.FinalizeFields[stickerOrderFieldName])
		rawText := strings.TrimSpace(input.Text)

		var preparedFiles preparedFinalizeFiles
		if len(input.FinalizeFiles) > 0 {
			var err error
			preparedFiles, err = r.prepareFinalizeFiles(callCtx, event, owner, input.FinalizeFiles)
			if err != nil {
				return "", err
			}
		}

		var preparedText string
		if rawText != "" {
			var err error
			preparedText, err = r.prepareGeneratedReply(callCtx, cfg, rawText, event)
			if err != nil {
				var silentErr *modelSilentFinishError
				if errors.As(err, &silentErr) {
					preparedText = ""
				} else {
					return "", err
				}
			}
			preparedText = strings.TrimSpace(preparedText)
		}
		if preparedText == "" && reactionEmoji == "" && stickerQuery == "" && preparedFiles.empty() {
			return "", fmt.Errorf("没有可发送的正文、表情回应、贴纸或文件")
		}

		delivered := false
		err := r.withReplySuppressionOutboundGate(callCtx, event, func(sendCtx context.Context) error {
			if reactionEmoji != "" {
				if res := r.deliverReaction(sendCtx, event, reactionEmoji, reactionTarget); res.sent {
					delivered = true
				}
			}
			stickerFirst := stickerReplyBefore(cfg.StickerReplyOrder, strings.EqualFold(stickerOrder, stickerOrderBefore))
			if stickerQuery != "" && stickerFirst {
				r.sendFinalizeSticker(sendCtx, event, stickerQuery, true)
				delivered = true
				stickerQuery = ""
			}
			if err := r.deliverReplyWithFiles(sendCtx, event, preparedFiles, func() error {
				if preparedText == "" {
					return nil
				}
				if err := sendCtx.Err(); err != nil {
					return err
				}
				textCtx := sendCtx
				if replyToTarget != "" {
					var midReplyTo *finalizeReplyTo
					textCtx, midReplyTo = withFinalizeReplyTo(sendCtx)
					midReplyTo.set(replyToTarget)
				}
				if input.ReportSentText != nil {
					textCtx = context.WithValue(textCtx, midTurnTextKey{}, input.ReportSentText)
				}
				if _, sendErr := r.sendGeneratedReplyWithMessageIDs(textCtx, event, preparedText); sendErr != nil {
					return sendErr
				}
				delivered = true
				r.recordSend(textCtx, event, false, preparedText)
				images.noteSpoken()
				return nil
			}); err != nil {
				return err
			}
			if !preparedFiles.empty() {
				delivered = true
			}
			if stickerQuery != "" {
				r.sendFinalizeSticker(sendCtx, event, stickerQuery, false)
				delivered = true
			}
			return nil
		})
		if err != nil {
			return "", err
		}
		if !delivered {
			return "", fmt.Errorf("未产生实际发送")
		}
		if holder != nil {
			holder.markMidTurn()
		}
		// 发送时暂停了「正在输入」，可这一轮还没完：模型接着想、接着调工具。不重新点亮的话，
		// 用户看到的是第一句发完就没了动静。整轮结束时照常停掉。
		typingIndicatorFromContext(callCtx).resume()
		return "已发送", nil
	}
}
