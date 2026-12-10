// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/SuInk/diana/model/agent"
)

// 主聊天里 <sticker>关键词</sticker> 以前是收尾后按关键词加权随机抽一张直接发，模型写正文时
// 不知道会发出去哪张。2026-12-06 线上：模型写了 <sticker>蓝发 小女孩 睡觉</sticker>，正文说
// 「群友刚才发的就是这张」，抽中的却是另一张戴帽子的蓝发 Q 版图。
// 现在写关键词的定稿先打回一次，把按关键词搜到的候选和画面交给模型，让它挑一个短 ID 重写
// （或者不发）；挑中的是目录短 ID，收尾时按 ID 精确发出。写目录短 ID 的不受影响。
const (
	stickerChoiceMaxCandidates = 5
	stickerChoiceSearchTimeout = 3 * time.Second
)

// stickerKeywordChoice 返回主聊天的 BeforeFinish：定稿里有关键词贴纸时，打回一次给出候选。
// 只打回一次；不能再续（强制收尾、重试用完）或者没搜到候选时照常放行，不让表情包卡住回复。
func (r *Runtime) stickerKeywordChoice(event MessageEvent) func(context.Context, agent.FinishCandidate) (agent.FinishDecision, error) {
	// QQ 官方私聊是流式消息，帧发出去就收不回来，重写会让对方看到两份正文。
	if r == nil || (NormalizePlatformID(event.Platform) == PlatformQQOfficial && event.Kind == EventKindPrivate) {
		return nil
	}
	offered := false
	return func(ctx context.Context, candidate agent.FinishCandidate) (agent.FinishDecision, error) {
		if offered || !candidate.CanContinue {
			return agent.FinishDecision{}, nil
		}
		_, found := extractChatGatewayExpressions(candidate.Text)
		query := strings.TrimSpace(found.sticker)
		if query == "" {
			return agent.FinishDecision{}, nil
		}
		if _, isID := parseStickerShortID(query); isID {
			return agent.FinishDecision{}, nil
		}
		lines := r.stickerChoiceLines(ctx, event, query)
		if len(lines) == 0 {
			return agent.FinishDecision{}, nil
		}
		offered = true
		return agent.FinishDecision{Feedback: stickerChoiceFeedback(query, lines)}, nil
	}
}

// stickerChoiceFeedback 是打回给模型的候选说明。
func stickerChoiceFeedback(query string, lines []string) string {
	return fmt.Sprintf("【表情包候选，由运行时生成】<sticker>%s</sticker> 是关键词，还没发出去，也不会替你随便抽一张。按它搜到这几张，破折号后面是图的实际画面：\n%s\n"+
		"挑一张真贴合的，把标签换成 <sticker>短ID</sticker>；都不贴合就去掉 <sticker> 标签。"+
		"上一版正文是没看到图时写的，按挑中的结果重写完整回复，别照抄。这些是图库里的表情包，不是聊天里谁刚发的原图，"+
		"别说它就是谁发过的那张；正文也别描述或预告这张图。", query, strings.Join(lines, "\n"))
}

// stickerChoiceLines 按关键词搜出可以给模型挑的候选，每张一行「- s_xxxxx: 标签 — 画面」。
// 只给已按当前方式标注过的：没标注的（多是只看过第一帧的旧动图）画面可能不对，后台补标注。
// 本会话最近自己发过的、开了按标准筛选时判过不合标准的不给，按短 ID 发时也会被拦下；给出去的
// 几张还没判过的在后台补标。
func (r *Runtime) stickerChoiceLines(ctx context.Context, event MessageEvent, query string) []string {
	_, settings, enabled := r.pluginWithSettingsForEvent(stickerPluginID, event)
	if !enabled {
		return nil
	}
	tool := newDianaStickerTool(r, event, settings)
	now := time.Now()
	if tool.sendLimitReason(now) != "" {
		return nil
	}
	searchCtx, cancel := context.WithTimeout(ctx, stickerChoiceSearchTimeout)
	defer cancel()
	candidates, err := tool.candidates(searchCtx, query)
	if err != nil {
		return nil
	}
	picked, matched := selectStickerCandidates(candidates, stickerChoiceMaxCandidates*2, now.Unix(), secureRandomIndex)
	botID := firstNonEmpty(strings.TrimSpace(r.effectiveConfigForEvent(event).BotAccount), strings.TrimSpace(event.SelfID))
	recent := r.recentBotStickerHashes(event, botID, stickerRecentNoRepeat)
	var lines []string
	var offered, untagged []stickerCandidate
	for _, candidate := range picked[:matched] {
		if len(lines) >= stickerChoiceMaxCandidates {
			break
		}
		if recent[strings.ToLower(candidate.Hash)] {
			continue
		}
		if candidate.FromAssets && !candidate.Tagged {
			untagged = append(untagged, candidate)
			continue
		}
		if line := stickerBriefLine(candidate.Hash, candidate.Tags, candidate.Description, candidate.Summary); line != "" {
			lines = append(lines, line)
			offered = append(offered, candidate)
		}
	}
	tool.tagCandidatesInBackground(ctx, untagged)
	r.backfillStickerStandard(event, settings, stickerStandardSubjects(offered))
	return lines
}
