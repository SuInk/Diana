// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"os"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/SuInk/diana/model/agent"
	"github.com/SuInk/diana/model/llm"
)

const (
	dianaStickerToolName      = "sticker"
	stickerDescriptionWorkers = 3
	// 发过的表情包降低再被选中的「欲望」，思路照 vector_meme（core/retriever.py）：
	// 最近发过的大幅降权，刚发过的再降一截，发得多的持续小幅降权。它在 0～1 的相似度上
	// 做减法，这里的关键词得分没有上限，改成乘法。
	stickerRecentSendCount   = 10   // 本会话最近这么多次发过的算「最近发过」（它用 20，Diana 各会话发得少、小群库存才十几张）
	stickerRecentSendFactor  = 0.35 // 最近发过（含和它算同一张的）
	stickerJustSentSeconds   = 600
	stickerJustSentFactor    = 0.5  // 10 分钟内刚发过，再乘一次
	stickerUsagePenaltyStep  = 0.05 // 本会话每发过一次降 5%
	stickerUsagePenaltyFloor = 0.7  // 最多降到 70%
	// 表情包默认跨群共享后，同一张图可能刚在别的群发过。群友常常同在几个群里，照样算重复：
	// 刚发过时降到 50%，之后按半衰期回升，一天后基本不再影响。
	stickerElsewhereSentFactor   = 0.5
	stickerElsewhereHalfLifeSecs = 6 * 3600
	// 命中的候选先取「返回数量 × 这个倍数」进池子，再按分数加权抽，排名靠前的更容易被抽中。
	stickerMatchedPoolFactor = 2
	stickerSendRateWindow    = time.Hour
	// 本会话这么久内自己发过的不再拿给模型，按短 ID 也发不出去。以前只拦最近 10 条消息里
	// 自己发过的，热闹的群一分钟就滑出去了：2026-12-10 一个群 5 分钟里同一张发了三次。
	stickerNoRepeatWindow = 3 * time.Hour
	// 自动配图时最多试几张命中的：没按多帧标注过的要当场重看，重看后对不上就换下一张。
	stickerPrepareAttempts = 3
)

type dianaStickerTool struct {
	runtime      *Runtime
	event        MessageEvent
	settings     SettingValues
	searchMu     sync.Mutex
	searched     map[string]stickerCandidate
	previewParts []llm.ContentPart
	// sentThisTurn 是这一轮已经发出（或正在发）的张数；工具实例每轮新建。
	sentThisTurn int
}

var _ agent.ToolResultPartsTool = (*dianaStickerTool)(nil)

// StickerHistoryQuery is the storage boundary for the optional cross-conversation library.
// Shared reads remain inside one profile/namespace and never expose source identifiers.
type StickerHistoryQuery struct {
	Session          string
	ContextNamespace string
	ProfileID        string
	ShareGroups      bool
	SharePrivate     bool
	Limit            int
}

type StickerHistoryStore interface {
	ListRecentStickerEvents(context.Context, StickerHistoryQuery) ([]MessageEvent, error)
}

type stickerCandidate struct {
	ID          string
	Summary     string
	Description string
	Tags        []string
	Tagged      bool
	// Category 是画风大类；CategoryKnown 表示判过（判不出来也算），没判过的后台补。
	Category      string
	CategoryKnown bool
	FromAssets    bool
	Path          string
	Hash          string
	// SendPath 是 QQ 官方机器人上实际发出去的文件（大图缩过的那张，见 stickerSendPath），空就发 Path。
	SendPath string
	// StickerFileID 是平台原贴纸 ID（Telegram file_id），只对 StickerProfileID 那台机器人有效。
	StickerFileID    string
	StickerProfileID string
	MessageID        string
	EventTime        int64
	LastSentAt       int64
	SentCount        int
	// ElsewhereLastSentAt 是机器人最近一次在别的会话里发这张图的时间。
	ElsewhereLastSentAt int64
	// RecentlySent 是这张或和它算同一张的图刚在本会话发过，见 rankStickerCandidates。
	RecentlySent  bool
	Score         float64
	SourceEvent   MessageEvent
	SharedGroup   bool
	SharedPrivate bool
	// Imported 表示是控制台导入的，不来自哪个会话。
	Imported bool
}

type stickerSearchItem struct {
	ID           string   `json:"id"`
	Name         string   `json:"name"`
	Tags         []string `json:"tags,omitempty"`
	Category     string   `json:"category,omitempty"`
	Description  string   `json:"description,omitempty"`
	PreviewImage int      `json:"preview_image,omitempty"`
	Matched      bool     `json:"matched"`
	MessageID    string   `json:"-"`
	Scope        string   `json:"scope"`
}

type stickerToolResult struct {
	OK         bool                `json:"ok"`
	Action     string              `json:"action"`
	Message    string              `json:"message"`
	Query      string              `json:"query,omitempty"`
	Candidates []stickerSearchItem `json:"candidates,omitempty"`
	// search 的命中统计：TotalMatched 是这次关键词命中的全部候选数（不是本页条数），
	// RemainingMatched 是本轮还没给过的命中候选数，HasMore 时传 more=true 接着看。
	TotalMatched     *int               `json:"total_matched,omitempty"`
	RemainingMatched int                `json:"remaining_matched,omitempty"`
	HasMore          bool               `json:"has_more,omitempty"`
	Sent             *stickerSearchItem `json:"sent,omitempty"`
}

func newDianaStickerTool(runtime *Runtime, event MessageEvent, settings SettingValues) *dianaStickerTool {
	return &dianaStickerTool{runtime: runtime, event: event, settings: settings, searched: map[string]stickerCandidate{}}
}

func (t *dianaStickerTool) Name() string { return dianaStickerToolName }

// Description 的开头要自己说清什么时候用：按需工具目录每行只留前 120 字，
// 「接梗」「安慰」「被要表情包时必用」由 TestStickerCatalogLineKeepsWhenToUse 守着。
// 后面几条是早期事故：模型把普通历史图片当表情包发、把候选内部 id 念给用户、
// 发完说「还要上传」；matched=false 的随机补位曾被硬发出去。
func (t *dianaStickerTool) Description() string {
	return `中途立刻发一张表情包（不结束本轮）。接梗、调侃、吐槽、安慰、撒娇、庆祝等带情绪的接话适合时单发或配短话；被要表情包时必用。` +
		`近期群友贴纸里的短 ID（如 s_k3f9a）可直接 operation="send" 传 sticker_id 零延迟中途直发；需要搜图时先 search 再 send 原样传回 sticker_id；matched=false 只是随机补位，都不合适就不发。` +
		`不把普通历史图片当表情包，不向用户提候选 id；返回 limited 时这轮改用文字。`
}

func (t *dianaStickerTool) InputSchema() map[string]any {
	return withOwnerTargetParams(toolObjectSchema([]string{"operation"}, map[string]any{
		"operation":  toolEnumParam("search 只返回候选；send 立刻发送一张（不结束本轮）", "search", "send"),
		"query":      toolStringParam("2～6 个空格分隔的短关键词（情绪、动作、场景、同义词），不写整句；留空随机"),
		"more":       toolBoolParam("search 时 true 只给本轮还没给过的候选；结果 has_more 时用同样的 query 加 more=true 接着看剩下的命中"),
		"sticker_id": toolStringParam("【近期群友贴纸】里的短 ID（如 s_k3f9a，免 search 直接发），或本轮 search 返回过的候选 id"),
	}))
}

func (t *dianaStickerTool) ToolResultParts(_ string) []llm.ContentPart {
	if t == nil {
		return nil
	}
	t.searchMu.Lock()
	defer t.searchMu.Unlock()
	if len(t.previewParts) == 0 {
		return nil
	}
	return append([]llm.ContentPart(nil), t.previewParts...)
}

func (t *dianaStickerTool) setPreviewParts(parts []llm.ContentPart) {
	t.searchMu.Lock()
	t.previewParts = parts
	t.searchMu.Unlock()
}

func (t *dianaStickerTool) Run(ctx context.Context, input map[string]any) (string, error) {
	if t == nil || t.runtime == nil {
		return "", fmt.Errorf("sticker tool: runtime is not configured")
	}
	ctx, deliveryErr := t.runtime.ownerDeliveryContext(ctx, t.event, input)
	if deliveryErr != nil {
		return "", deliveryErr
	}
	t.setPreviewParts(nil)
	operation := strings.ToLower(strings.TrimSpace(configToolString(input, "operation")))
	query := strings.TrimSpace(configToolString(input, "query"))
	stickerID := strings.TrimSpace(configToolString(input, "sticker_id"))

	switch operation {
	case "search":
		if reason := t.sendLimitReason(time.Now()); reason != "" {
			return marshalStickerResult(stickerToolResult{OK: true, Action: "limited", Message: reason, Query: query})
		}
		candidates, err := t.candidates(ctx, query)
		if err != nil {
			return "", err
		}
		// 每页条数用插件设置的候选返回数量：候选要同步补简介、后台打标签，
		// 一页给太多会卡到超时、费用暴涨。要更多就 more=true 翻页，不设总数上限。
		limit := t.settings.Int(stickerSettingSearchResults, 8)
		shownBefore := t.shownCandidateIDs()
		totalMatched := 0
		unshownMatched := map[string]bool{}
		for _, candidate := range candidates {
			if candidate.Score > 0 {
				totalMatched++
				if !shownBefore[candidate.ID] {
					unshownMatched[candidate.ID] = true
				}
			}
		}
		if toolInputBool(input, "more") {
			candidates = slices.DeleteFunc(candidates, func(candidate stickerCandidate) bool { return shownBefore[candidate.ID] })
		}
		now := time.Now().Unix()
		picked, matched := selectStickerCandidates(candidates, limit, now, secureRandomIndex)
		t.enrichCandidateDescriptions(ctx, picked)
		items := stickerSearchItems(picked)
		var candidateParts [][]llm.ContentPart
		candidateParts = make([][]llm.ContentPart, len(items))
		previewCount := 0
		for index := range picked {
			if previewCount >= stickerVisualPickLimit {
				break
			}
			urls, previewErr := stickerPreviewDataURLs(picked[index].Path)
			if previewErr != nil || len(urls) == 0 {
				continue
			}
			parts := make([]llm.ContentPart, 0, len(urls))
			for _, u := range urls {
				parts = append(parts, llm.ContentPart{Type: llm.ContentPartImageURL, ImageURL: u, Detail: "auto"})
			}
			candidateParts[index] = parts
			previewCount += len(parts)
			items[index].PreviewImage = previewCount
			if len(parts) > 1 {
				items[index].PreviewImage = previewCount - len(parts) + 1
			}
		}
		// 候选多到装不下单次结果上限时整条留到下一页：只记下真正给出去的那几张。
		body, err := marshalToolResultPage(ctx, len(items), 0, 0, func(n int, _ toolResultPage) any {
			remaining := len(unshownMatched)
			for _, candidate := range picked[:n] {
				if unshownMatched[candidate.ID] {
					remaining--
				}
			}
			return stickerSearchResult(query, items[:n], min(n, matched), totalMatched, remaining)
		})
		if err != nil {
			return "", err
		}
		var shown struct {
			Candidates []json.RawMessage `json:"candidates"`
		}
		if err := json.Unmarshal([]byte(body), &shown); err != nil {
			return "", err
		}
		given := picked[:len(shown.Candidates)]
		if len(candidateParts) > 0 {
			var attached []llm.ContentPart
			for index := 0; index < len(shown.Candidates) && index < len(candidateParts); index++ {
				attached = append(attached, candidateParts[index]...)
			}
			t.setPreviewParts(attached)
		}
		t.rememberSearchCandidates(given)
		// 只给真正给出去的那几张打标签、补判标准。
		t.tagCandidatesInBackground(ctx, given)
		t.runtime.backfillStickerStandard(t.event, t.settings, stickerStandardSubjects(given))
		return body, nil
	case "send":
		var selected *stickerCandidate
		if stickerID != "" {
			if candidate, ok := t.searchedCandidate(stickerID); ok {
				selected = &candidate
			} else if shortID, ok := parseStickerShortID(stickerID); ok {
				cand, err := t.prepareByShortID(ctx, shortID)
				if err != nil {
					return "", err
				}
				selected = cand
			}
			if selected == nil {
				return marshalStickerResult(stickerToolResult{Action: "not_sent", Message: "这个 sticker_id 不属于本轮搜索候选或近期群友贴纸（或近期刚发过）；请重新 search。", Query: query})
			}
		} else if shortID, ok := parseStickerShortID(query); ok {
			cand, err := t.prepareByShortID(ctx, shortID)
			if err != nil {
				return "", err
			}
			if cand == nil {
				return marshalStickerResult(stickerToolResult{Action: "not_sent", Message: "这个短 ID 未命中或近期刚发过；请用关键词 search。", Query: query})
			}
			selected = cand
		} else {
			candidates, err := t.candidates(ctx, query)
			if err != nil {
				return "", err
			}
			picked, matched := selectStickerCandidates(candidates, 1, time.Now().Unix(), secureRandomIndex)
			if len(picked) == 0 || (query != "" && matched == 0) {
				return marshalStickerResult(stickerToolResult{Action: "not_sent", Message: "没有足够匹配的候选；请先 search 查看标签和简介，再传 sticker_id。本轮不发送表情，也不要向用户解释内部图库或搜索状态。", Query: query})
			}
			selected = &picked[0]
		}
		if reason, err := t.deliver(ctx, *selected); err != nil {
			return "", err
		} else if reason != "" {
			return marshalStickerResult(stickerToolResult{Action: "limited", Message: reason, Query: query})
		}
		item := stickerSearchItems([]stickerCandidate{*selected})[0]
		return marshalStickerResult(stickerToolResult{OK: true, Action: "sent", Message: "表情包已经发出去了，在聊天里排在你收尾的文字前面：收尾别再写来啦、接好、给你这类预告，要说就接一句承接它的话，没什么要补的就 send silent=true。", Query: query, Sent: &item})
	default:
		return "", fmt.Errorf("operation 必须是 search 或 send")
	}
}

// stickerSearchResult 组装 search 的结果。matched 是本页命中关键词的条数，totalMatched 是
// 这组关键词的全部命中数，remaining 是本页之后仍然本轮没给过的命中候选数。
func stickerSearchResult(query string, items []stickerSearchItem, matched, totalMatched, remaining int) stickerToolResult {
	remaining = max(0, remaining)
	result := stickerToolResult{OK: true, Action: "searched", Query: query, Candidates: items, RemainingMatched: remaining, HasMore: remaining > 0}
	if query != "" {
		result.TotalMatched = &totalMatched
	}
	switch {
	case len(items) == 0:
		result.Message = "本轮没有可用候选；继续正常回应，不要向用户提及内部图库、索引、搜索或工具状态，也不要声称已经发送。"
	case matched == 0 && query != "":
		result.Message = fmt.Sprintf("没有关键词命中，以下 %d 个是随机候选；有贴合当前语境的再发，都不合适就不发，也可以换一组关键词再搜。", len(items))
	case matched < len(items):
		result.Message = fmt.Sprintf("本页 %d 个命中候选，另有 %d 个随机补位（matched=false）；请按当前语境结合名称、标签和简介选择。", matched, len(items)-matched)
	default:
		result.Message = fmt.Sprintf("本页 %d 个候选；请按当前语境结合名称、标签和简介选择。", len(items))
	}
	if query != "" {
		result.Message += fmt.Sprintf("这组关键词共命中 %d 个", totalMatched)
		if remaining > 0 {
			result.Message += fmt.Sprintf("，还有 %d 个命中的本轮没给：同样的 query 加 more=true 再 search 接着看，本轮给过的 sticker_id 仍然能发。", remaining)
		} else {
			result.Message += "，命中的都给过了。"
		}
	}
	for _, item := range items {
		if item.PreviewImage > 0 {
			result.Message += "已附上候选预览图（对应 preview_image 序号，动图为带编号分镜），请看清画面与图中文字再选。"
			break
		}
	}
	return result
}

// shownCandidateIDs 是本轮 search 已经给过的候选 id。
func (t *dianaStickerTool) shownCandidateIDs() map[string]bool {
	t.searchMu.Lock()
	defer t.searchMu.Unlock()
	ids := make(map[string]bool, len(t.searched))
	for id := range t.searched {
		ids[id] = true
	}
	return ids
}

// deliver 发出一张选好的表情包：校验缓存文件、占发送名额、发送、记账。到了发送上限时
// 返回给 Agent 的说明（不是错误）；确定失败退回名额，已提交但结果未知则保留名额。
func (t *dianaStickerTool) deliver(ctx context.Context, selected stickerCandidate) (string, error) {
	if _, err := os.Stat(selected.Path); err != nil {
		return "", fmt.Errorf("表情包缓存文件不可用: %w", err)
	}
	if selected.Hash != "" && !stickerFileMatchesHash(selected.Path, selected.Hash) {
		return "", fmt.Errorf("表情包缓存内容校验失败")
	}
	release, reason := t.reserveSend(time.Now())
	if reason != "" {
		return reason, nil
	}
	dest := ownerDeliveryEvent(ctx, t.event)
	platform := t.runtime.currentPlatform(dest)
	if platform == PlatformQQOfficial && t.settings.Bool(stickerSettingQQOfficialShrink, true) {
		selected.SendPath = stickerSendPath(selected.Path, selected.Hash, t.settings.Int(stickerSettingQQOfficialLongEdge, stickerSendDefaultLongEdge))
	}
	if err := t.runtime.sendOutgoing(ctx, dest, routeOutgoingToEvent(dest, stickerOutgoingMessage(platform, dest.ProfileID, selected))); err != nil {
		if !errors.Is(err, ErrOutboundOutcomeUnknown) && !errors.Is(err, errOutboundOutcomeUnconfirmed) {
			release()
		}
		return "", fmt.Errorf("发送表情包失败: %w", err)
	}
	t.recordSent(ctx, selected)
	return "", nil
}

// stickerOutgoingMessage 在 QQ 上按表情包发：图片消息段带 sub_type=1 和 summary，
// 对方看到的是小尺寸的表情、能直接添加到表情，而不是一张大图。收到的表情包就是这个
// 形状（SnowLuma/NapCat 都这样上报），发送时两个字段同样生效。其他平台照旧按图片发；
// Telegram 上同一台机器人收到过的贴纸另带原贴纸 ID，通道按它原样转发（见 StickerFileIDs）。
func stickerOutgoingMessage(platform, profileID string, selected stickerCandidate) OutgoingMessage {
	name := firstNonEmpty(selected.Summary, "动画表情")
	if IsOneBotPlatform(platform) {
		return OutgoingMessage{Segments: []MessageSegment{{Type: "image", Data: map[string]string{
			// 不带 cached_file：组装 OneBot 消息时它会盖掉 file，把发送前换好的分享地址又换回
			// 宿主机路径。带上哈希：这条消息进聊天记录后还会被认成表情包，按哈希才能认出是同一张。
			"file": selected.Path, "sub_type": "1", "summary": "[" + name + "]",
			imageContentSHA256Key: selected.Hash,
		}}}}
	}
	label := "表情包"
	if described := firstNonEmpty(selected.Summary, truncateRunes(selected.Description, 60)); described != "" {
		label += "：" + described
	}
	msg := OutgoingMessage{ImageURLs: []string{selected.Path}, ImageLabels: []string{label}}
	if send := strings.TrimSpace(selected.SendPath); send != "" && send != selected.Path {
		msg.ImageURLs = []string{send}
		msg.StickerOriginalFiles = map[string]string{send: selected.Path}
	}
	if platform == PlatformTelegram && selected.StickerFileID != "" && selected.StickerProfileID == profileID {
		msg.StickerFileIDs = map[string]string{selected.Path: selected.StickerFileID}
	}
	return msg
}

// sendBestMatch 按收尾时模型填的关键词直接配一张：只在有关键词命中时发，随机补位的
// 候选不发——这时没有模型再看一眼，宁可不发也别配错。发了返回 true。
func (t *dianaStickerTool) sendBestMatch(ctx context.Context, query string) (bool, error) {
	candidate, err := t.prepareBestMatch(ctx, query)
	if err != nil || candidate == nil {
		return false, err
	}
	reason, err := t.deliver(ctx, *candidate)
	return err == nil && reason == "", err
}

// prepareBestMatch 只选图和审核，不发送，也不占用发送额度。
func (t *dianaStickerTool) prepareBestMatch(ctx context.Context, query string) (*stickerCandidate, error) {
	query = strings.TrimSpace(query)
	if ctx.Err() != nil || query == "" || t.sendLimitReason(time.Now()) != "" {
		return nil, ctx.Err()
	}
	if shortID, ok := parseStickerShortID(query); ok {
		return t.prepareByShortID(ctx, shortID)
	}
	candidates, err := t.candidates(ctx, query)
	if err != nil {
		return nil, err
	}
	picked, matched := selectStickerCandidates(candidates, stickerPrepareAttempts, time.Now().Unix(), secureRandomIndex)
	// 关键词命中的几张里还没按标准判过的，在后台补判，下次不合的就不再命中。
	t.runtime.backfillStickerStandard(t.event, t.settings, stickerStandardSubjects(picked[:matched]))
	for _, candidate := range picked[:matched] {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		// 还没按当前方式标注过的（多是以前只看了第一帧的 GIF），发之前先当场重看一遍，
		// 重看后关键词对不上就换下一张：线上就有第一帧像睡觉、整段不是的动图被当成晚安图发出去。
		if candidate.FromAssets && !candidate.Tagged && t.runtime.stickerTagStore() != nil {
			if !t.annotateNow(ctx, &candidate) || !stickerMatchesQuery(candidate, query) {
				continue
			}
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return &candidate, nil
	}
	return nil, ctx.Err()
}

// annotateNow 当场给一张候选重做表情包标注（动图按多帧分镜看），更新候选并存下标签。
func (t *dianaStickerTool) annotateNow(ctx context.Context, candidate *stickerCandidate) bool {
	annotation, err := t.runtime.describeStickerImage(ctx, t.event, candidate.Path, candidate.Hash)
	if err != nil {
		log.Printf("diana sticker annotate failed: %v", err)
		return false
	}
	gist, tags, category := parseStickerAnnotation(annotation)
	candidate.Description = compactRecallImageDescription(gist)
	candidate.Tags = tags
	candidate.Category = category
	candidate.Tagged = true
	candidate.CategoryKnown = true
	t.runtime.saveStickerReannotation(*candidate, candidate.Description, tags, category)
	return true
}

// saveStickerReannotation 存下重做的表情包标注。动图还要顺手覆盖聊天摘要用的图片描述：
// 那份描述按哈希只生成一次，多帧识图（gif_storyboard.go）之前生成的只看了第一帧，
// 以前只重做标签、不动描述，聊天里照旧把一张趴在床上摇晃的动图说成「侧卧睡觉」，
// 群友纠正「并非睡觉」后下一轮还在坚持（2026-12-06 线上）。静态图的描述不动。
func (r *Runtime) saveStickerReannotation(candidate stickerCandidate, gist string, tags []string, category string) {
	r.saveStickerTags(candidate.Hash, gist, tags, category)
	if !animatedGIFFile(candidate.Path) {
		return
	}
	r.saveRecallImageDescription(&recallImageTarget{
		contentSHA256:     candidate.Hash,
		description:       gist,
		descriptionSource: "vision",
		sourceMessageIDs:  []string{candidate.MessageID},
	}, candidate.SourceEvent)
}

// stickerMatchesQuery 看重新标注后的候选还能不能对上任何一个关键词。
func stickerMatchesQuery(candidate stickerCandidate, query string) bool {
	text := strings.ToLower(candidate.Summary + "\n" + strings.Join(candidate.Tags, "\n") + "\n" + candidate.Description)
	for _, term := range stickerQueryTerms(query) {
		if strings.Contains(text, term) {
			return true
		}
	}
	return false
}

// rememberSearchCandidates 记下本轮 search 给出去的候选，send 只认这些 id。
// 本轮多次 search（含 more=true 续读）给过的都留着。
func (t *dianaStickerTool) rememberSearchCandidates(candidates []stickerCandidate) {
	t.searchMu.Lock()
	defer t.searchMu.Unlock()
	for _, candidate := range candidates {
		t.searched[candidate.ID] = candidate
	}
}

func (t *dianaStickerTool) searchedCandidate(id string) (stickerCandidate, bool) {
	t.searchMu.Lock()
	defer t.searchMu.Unlock()
	candidate, ok := t.searched[strings.TrimSpace(id)]
	return candidate, ok
}

// stickerSendLimiter 是按会话的滑动窗口计数。先占位再发送，发送失败退回占位，
// 并发的两轮不会一起越过上限。
type stickerSendLimiter struct {
	mu   sync.Mutex
	sent map[string][]time.Time
}

func (l *stickerSendLimiter) recentLocked(session string, now time.Time) []time.Time {
	kept := l.sent[session][:0]
	for _, at := range l.sent[session] {
		if now.Sub(at) < stickerSendRateWindow {
			kept = append(kept, at)
		}
	}
	if len(kept) == 0 {
		delete(l.sent, session)
		return nil
	}
	l.sent[session] = kept
	return kept
}

// full 报告会话是否已到上限，到了的话还要等多久才会空出一张。
func (l *stickerSendLimiter) full(session string, now time.Time, limit int) (bool, time.Duration) {
	if limit <= 0 {
		return false, 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	recent := l.recentLocked(session, now)
	if len(recent) < limit {
		return false, 0
	}
	return true, stickerSendRateWindow - now.Sub(recent[len(recent)-limit])
}

func (l *stickerSendLimiter) reserve(session string, now time.Time, limit int) (func(), bool) {
	if limit <= 0 {
		return func() {}, true
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.sent == nil {
		l.sent = map[string][]time.Time{}
	}
	if len(l.recentLocked(session, now)) >= limit {
		return nil, false
	}
	l.sent[session] = append(l.sent[session], now)
	return func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		times := l.sent[session]
		for index := len(times) - 1; index >= 0; index-- {
			if times[index].Equal(now) {
				l.sent[session] = append(times[:index], times[index+1:]...)
				return
			}
		}
	}, true
}

const stickerLimitedHint = "这轮用文字回应，不要向用户提及表情包上限、图库或工具状态。"

// sendLimitReason 在这一轮或这个会话已到发送上限时返回给 Agent 的说明，没到返回空串。
func (t *dianaStickerTool) sendLimitReason(now time.Time) string {
	t.searchMu.Lock()
	sent := t.sentThisTurn
	t.searchMu.Unlock()
	if turnLimit := t.settings.Int(stickerSettingTurnLimit, 1); sent >= turnLimit {
		return fmt.Sprintf("这一轮已经发了 %d 张表情包，到了单轮上限；%s", sent, stickerLimitedHint)
	}
	hourly := t.settings.Int(stickerSettingHourlyLimit, 0)
	if full, wait := t.runtime.stickerSends.full(sessionKey(t.event), now, hourly); full {
		return fmt.Sprintf("这个会话最近一小时已发 %d 张表情包，到了上限，约 %d 分钟后才能再发；%s", hourly, int(math.Ceil(wait.Minutes())), stickerLimitedHint)
	}
	return ""
}

// reserveSend 为一次发送占住单轮和每小时的名额；到上限时返回说明。发送失败要调用 release 退回。
func (t *dianaStickerTool) reserveSend(now time.Time) (func(), string) {
	t.searchMu.Lock()
	defer t.searchMu.Unlock()
	turnLimit := t.settings.Int(stickerSettingTurnLimit, 1)
	if t.sentThisTurn >= turnLimit {
		return nil, fmt.Sprintf("这一轮已经发了 %d 张表情包，到了单轮上限；%s", t.sentThisTurn, stickerLimitedHint)
	}
	hourly := t.settings.Int(stickerSettingHourlyLimit, 0)
	releaseSlot, ok := t.runtime.stickerSends.reserve(sessionKey(t.event), now, hourly)
	if !ok {
		_, wait := t.runtime.stickerSends.full(sessionKey(t.event), now, hourly)
		return nil, fmt.Sprintf("这个会话最近一小时已发 %d 张表情包，到了上限，约 %d 分钟后才能再发；%s", hourly, int(math.Ceil(wait.Minutes())), stickerLimitedHint)
	}
	t.sentThisTurn++
	return func() {
		releaseSlot()
		t.searchMu.Lock()
		t.sentThisTurn--
		t.searchMu.Unlock()
	}, ""
}

// recordSent 记下这次发送，下次检索时刚发过的往后排。记录失败不影响已经发出去的表情。
func (t *dianaStickerTool) recordSent(ctx context.Context, candidate stickerCandidate) {
	if candidate.Hash == "" {
		return
	}
	t.runtime.mu.RLock()
	store := t.runtime.messageStore
	t.runtime.mu.RUnlock()
	usage, ok := store.(StickerUsageStore)
	if !ok {
		return
	}
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	if err := usage.RecordStickerSent(saveCtx, sessionKey(t.event), candidate.Hash, time.Now().Unix()); err != nil {
		log.Printf("diana sticker usage record failed: %v", err)
	}
}

func stickerFileMatchesHash(path, expected string) bool {
	file, err := os.Open(path)
	if err != nil {
		return false
	}
	defer file.Close()
	digest := sha256.New()
	if _, err := io.Copy(digest, file); err != nil {
		return false
	}
	return strings.EqualFold(hex.EncodeToString(digest.Sum(nil)), strings.TrimSpace(expected))
}

func (t *dianaStickerTool) candidates(ctx context.Context, query string) ([]stickerCandidate, error) {
	limit := t.settings.Int(stickerSettingHistoryLimit, 1000)
	favoritesOnly := t.settings.Bool(stickerSettingFavoritesOnly, false)
	// 开着按标准筛时，判过合标准的图自动算收藏，它们散在各个会话里；只有手动收藏时别的会话用不上，不必去读。
	autoFavorites := favoritesOnly && t.settings.Bool(stickerSettingStandardFilter, false)
	readShared := !favoritesOnly || autoFavorites
	shareGroups := readShared && t.settings.Bool(stickerSettingCrossGroup, true)
	sharePrivate := readShared && t.settings.Bool(stickerSettingCrossPrivate, true)
	assetQuery := StickerHistoryQuery{
		Session:          sessionKey(t.event),
		ContextNamespace: strings.TrimSpace(t.event.ContextNamespace),
		ProfileID:        strings.TrimSpace(t.event.ProfileID),
		ShareGroups:      shareGroups,
		SharePrivate:     sharePrivate,
		Limit:            limit,
	}
	// 开着按标准筛时，顺手在后台把库里还没判过的补判完（已经在跑就不重复起）。
	t.runtime.startStickerStandardSweep(t.event, t.settings)
	t.runtime.mu.RLock()
	store := t.runtime.messageStore
	inMemory := append([]MessageEvent(nil), t.runtime.history[sessionKey(t.event)]...)
	t.runtime.mu.RUnlock()
	includeGeneric := t.settings.Bool(stickerSettingIncludeGeneric, true)
	var candidates []stickerCandidate
	if assetStore, ok := store.(StickerAssetStore); ok {
		assets, err := assetStore.ListStickerAssets(ctx, assetQuery)
		if err != nil {
			return nil, fmt.Errorf("读取表情包资产失败: %w", err)
		}
		if favoritesOnly {
			var judgedFit map[string]bool
			if autoFavorites {
				judgedFit = t.runtime.judgedFitStickers(ctx, t.event, stickerAssetHashes(assets))
			}
			assets = favoriteStickerAssets(assets, judgedFit)
		}
		candidates = stickerCandidatesFromAssets(assets, assetQuery.Session, includeGeneric)
	} else if !favoritesOnly {
		// 没有资产库就没有收藏，只发收藏时没东西可发。
		events := inMemory
		if store != nil {
			var loaded []MessageEvent
			var err error
			if stickerStore, ok := store.(StickerHistoryStore); ok {
				loaded, err = stickerStore.ListRecentStickerEvents(ctx, assetQuery)
			} else {
				loaded, err = store.ListRecentMessageEvents(ctx, assetQuery.Session, limit)
			}
			if err != nil {
				return nil, fmt.Errorf("读取表情包历史失败: %w", err)
			}
			events = loaded
		}
		if len(events) > limit {
			events = events[len(events)-limit:]
		}
		candidates = stickerCandidatesFromEvents(events, assetQuery.Session, includeGeneric)
		// 资产库一次查询就带出了简介；只有退回到聊天记录时才逐张回查。
		for index := range candidates {
			lines := t.runtime.historyImageCachedSegmentDescriptions(ctx, []MessageSegment{{Type: "image", Data: map[string]string{
				"cached_file":         candidates[index].Path,
				imageContentSHA256Key: candidates[index].Hash,
			}}})
			if len(lines) > 0 {
				candidates[index].Description = strings.TrimSpace(strings.TrimPrefix(lines[0], "图片1摘要="))
				if candidates[index].Description == "尚无缓存描述" {
					candidates[index].Description = ""
				}
			}
		}
	}
	now := time.Now()
	candidates = t.dropUnwantedStickers(ctx, candidates, now)
	rankStickerCandidates(candidates, query, now.Unix())
	return t.keepAllowedStyles(ctx, candidates), nil
}

// stickerStyleBackfillLimit 是只发部分画风时，一次检索最多在后台补判几张没判过画风的命中图。
const stickerStyleBackfillLimit = 3

// keepAllowedStyles 按“发送的画风”去掉别的画风。没判过画风的先不给；其中命中关键词、排在
// 前面的几张在后台补标注，下次就能按画风给出。
func (t *dianaStickerTool) keepAllowedStyles(ctx context.Context, candidates []stickerCandidate) []stickerCandidate {
	allowed := stickerStyleFilter(t.settings)
	if allowed == nil {
		return candidates
	}
	var backfill []stickerCandidate
	kept := candidates[:0]
	for _, candidate := range candidates {
		if candidate.FromAssets && !candidate.CategoryKnown && candidate.Score > 0 && len(backfill) < stickerStyleBackfillLimit {
			backfill = append(backfill, candidate)
		}
		if stickerStyleAllowed(allowed, candidate.Category) {
			kept = append(kept, candidate)
		}
	}
	t.tagCandidatesInBackground(ctx, backfill)
	return kept
}

// dropUnwantedStickers 去掉本会话 stickerNoRepeatWindow 内自己发过的，以及开了按标准筛选时
// 已经判过不合标准的。
func (t *dianaStickerTool) dropUnwantedStickers(ctx context.Context, candidates []stickerCandidate, now time.Time) []stickerCandidate {
	hashes := make([]string, 0, len(candidates))
	for _, candidate := range candidates {
		if candidate.Hash != "" {
			hashes = append(hashes, strings.ToLower(candidate.Hash))
		}
	}
	unfit := t.runtime.knownUnfitStickers(ctx, t.event, t.settings, hashes)
	kept := candidates[:0]
	for _, candidate := range candidates {
		if stickerSentWithin(candidate.LastSentAt, now) || unfit[strings.ToLower(candidate.Hash)] {
			continue
		}
		kept = append(kept, candidate)
	}
	return kept
}

// stickerSentWithin 判断本会话的上次发送是否还在 stickerNoRepeatWindow 内。
func stickerSentWithin(lastSentAt int64, now time.Time) bool {
	return lastSentAt > 0 && now.Sub(time.Unix(lastSentAt, 0)) < stickerNoRepeatWindow
}

// stickerStandardSubjects 把候选换成补判要用的内容。
func stickerStandardSubjects(candidates []stickerCandidate) []StickerStandardSubject {
	subjects := make([]StickerStandardSubject, 0, len(candidates))
	for _, candidate := range candidates {
		if candidate.Hash == "" {
			continue
		}
		subjects = append(subjects, StickerStandardSubject{Hash: strings.ToLower(candidate.Hash), Path: candidate.Path})
	}
	return subjects
}

// favoriteStickerAssets 只留收藏：控制台导入、/fav 收进来的，加上 judgedFit 里按当前标准判过合格的。
// 没判过的不算，等后台补判。同一张图也在当前会话里时两条都在，先过滤再去重，收藏那条才不会被挤掉。
func favoriteStickerAssets(assets []StickerAsset, judgedFit map[string]bool) []StickerAsset {
	kept := assets[:0]
	for _, asset := range assets {
		if asset.Kind == StickerImportKind || judgedFit[strings.ToLower(asset.ContentSHA256)] {
			kept = append(kept, asset)
		}
	}
	return kept
}

func stickerAssetHashes(assets []StickerAsset) []string {
	hashes := make([]string, 0, len(assets))
	for _, asset := range assets {
		if hash := strings.ToLower(strings.TrimSpace(asset.ContentSHA256)); hash != "" {
			hashes = append(hashes, hash)
		}
	}
	return hashes
}

func stickerCandidatesFromAssets(assets []StickerAsset, currentSession string, includeGeneric bool) []stickerCandidate {
	candidates := make([]stickerCandidate, 0, len(assets))
	seen := map[string]bool{}
	for _, asset := range assets {
		summary := normalizeStickerSummary(asset.Summary)
		if summary == "" {
			summary = "动画表情"
		}
		if !includeGeneric && summary == "动画表情" {
			continue
		}
		path := normalizedLocalImagePath(asset.Path)
		hash := strings.ToLower(strings.TrimSpace(asset.ContentSHA256))
		if path == "" || !validSHA256(hash) || seen[hash] {
			continue
		}
		seen[hash] = true
		source := MessageEvent{
			ProfileID: asset.ProfileID, ContextNamespace: asset.ContextNamespace, Kind: asset.Kind,
			GroupID: asset.GroupID, UserID: asset.UserID, MessageID: asset.MessageID, Time: asset.EventTime,
			Segments: []MessageSegment{{Type: "image", Data: map[string]string{
				"summary": asset.Summary, "cached_file": path, "cached_mime": asset.MIME, imageContentSHA256Key: hash,
			}}},
		}
		candidates = append(candidates, stickerCandidate{
			ID: stickerShortID(hash), Summary: summary, Path: path, Hash: hash, MessageID: asset.MessageID, EventTime: asset.EventTime,
			StickerFileID: strings.TrimSpace(asset.StickerFileID), StickerProfileID: asset.ProfileID,
			Description: strings.TrimSpace(firstNonEmpty(asset.Gist, asset.Description)),
			Tags:        asset.Tags, Tagged: asset.Tagged, Category: asset.Category, CategoryKnown: asset.CategoryKnown, FromAssets: true, LastSentAt: asset.LastSentAt, SentCount: asset.SentCount, ElsewhereLastSentAt: asset.ElsewhereLastSentAt,
			SourceEvent:   source,
			SharedGroup:   asset.Kind == EventKindGroup && asset.Session != currentSession,
			SharedPrivate: asset.Kind == EventKindPrivate && asset.Session != currentSession,
			Imported:      asset.Kind == StickerImportKind,
		})
	}
	return candidates
}

func stickerCandidatesFromEvents(events []MessageEvent, currentSession string, includeGeneric bool) []stickerCandidate {
	seen := map[string]bool{}
	candidates := make([]stickerCandidate, 0)
	for eventIndex := len(events) - 1; eventIndex >= 0; eventIndex-- {
		event := events[eventIndex]
		for segmentIndex, segment := range event.Segments {
			summary, ok := StickerSegmentLabel(segment)
			if !ok || (!includeGeneric && summary == "动画表情") {
				continue
			}
			path := normalizedLocalImagePath(segment.Data["cached_file"])
			if path == "" {
				continue
			}
			hash := strings.ToLower(strings.TrimSpace(segment.Data[imageContentSHA256Key]))
			if !validSHA256(hash) {
				hash = ""
			}
			key := hash
			if key == "" {
				key = path
			}
			if seen[key] {
				continue
			}
			seen[key] = true
			id := fmt.Sprintf("%s-%d", strings.TrimSpace(event.MessageID), segmentIndex+1)
			if hash != "" {
				id = stickerShortID(hash)
			}
			candidates = append(candidates, stickerCandidate{
				ID: id, Summary: summary, Path: path, Hash: hash, MessageID: event.MessageID, EventTime: event.Time,
				StickerFileID: strings.TrimSpace(segment.Data["sticker_file_id"]), StickerProfileID: event.ProfileID,
				SourceEvent:   event,
				SharedGroup:   event.Kind == EventKindGroup && sessionKey(event) != currentSession,
				SharedPrivate: event.Kind == EventKindPrivate && sessionKey(event) != currentSession,
			})
		}
	}
	return candidates
}

// stickerQueryTerms 把查询拆成关键词：空白和常见标点都算分隔。
func stickerQueryTerms(query string) []string {
	fields := strings.FieldsFunc(strings.ToLower(query), func(r rune) bool {
		return unicode.IsSpace(r) || (unicode.IsPunct(r) && r != '_' && r != '-') || strings.ContainsRune("、，。；：！？|/", r)
	})
	seen := map[string]bool{}
	terms := make([]string, 0, len(fields))
	for _, field := range fields {
		if field != "" && !seen[field] {
			seen[field] = true
			terms = append(terms, field)
		}
	}
	return terms
}

type stickerTerm struct {
	text   string
	weight float64
}

// rankStickerCandidates 按关键词打分：名称和标签命中权重高于简介，越少见的词分越高（IDF），
// 再叠加语义检索分。整句一个词都没命中时，把长词拆成两字片段低权重再试一次，兼容旧的整句查询。
// 机器人刚在本会话发过的往后排。
func rankStickerCandidates(candidates []stickerCandidate, query string, now int64) {
	type fields struct{ strong, weak string }
	docs := make([]fields, len(candidates))
	for index, candidate := range candidates {
		docs[index] = fields{
			strong: strings.ToLower(candidate.Summary + "\n" + strings.Join(candidate.Tags, "\n") + "\n" + candidate.Category),
			weak:   strings.ToLower(candidate.Description),
		}
	}
	documentFrequency := func(term string) int {
		count := 0
		for _, doc := range docs {
			if strings.Contains(doc.strong, term) || strings.Contains(doc.weak, term) {
				count++
			}
		}
		return count
	}
	var terms []stickerTerm
	for _, term := range stickerQueryTerms(query) {
		if documentFrequency(term) > 0 || len([]rune(term)) < 4 {
			terms = append(terms, stickerTerm{text: term, weight: 1})
			continue
		}
		runes := []rune(term)
		for start := 0; start+2 <= len(runes); start++ {
			terms = append(terms, stickerTerm{text: string(runes[start : start+2]), weight: 0.3})
		}
	}
	idf := make([]float64, len(terms))
	for index, term := range terms {
		idf[index] = math.Log(1 + float64(len(candidates))/float64(1+documentFrequency(term.text)))
	}
	markRecentlySentStickers(candidates)
	wholeQuery := strings.ToLower(strings.TrimSpace(query))
	for index := range candidates {
		score := 0.0
		fullHits := 0
		for termIndex, term := range terms {
			switch {
			case strings.Contains(docs[index].strong, term.text):
				score += 30 * term.weight * idf[termIndex]
				if term.weight >= 1 {
					fullHits++
				}
			case strings.Contains(docs[index].weak, term.text):
				score += 10 * term.weight * idf[termIndex]
				if term.weight >= 1 {
					fullHits++
				}
			}
		}
		if fullHits > 1 {
			score += 20 * float64(fullHits-1)
		}
		if wholeQuery != "" && strings.ToLower(candidates[index].Summary) == wholeQuery {
			score += 50
		}
		candidates[index].Score = score * stickerRepeatFactor(candidates[index], now)
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		if candidates[i].Score != candidates[j].Score {
			return candidates[i].Score > candidates[j].Score
		}
		return candidates[i].EventTime > candidates[j].EventTime
	})
}

// markRecentlySentStickers 标出本会话最近 stickerRecentSendCount 次发过的，以及和它们
// 算同一张（转存副本、同模板换字）的候选。
func markRecentlySentStickers(candidates []stickerCandidate) {
	var sentTimes []int64
	for _, candidate := range candidates {
		if candidate.LastSentAt > 0 {
			sentTimes = append(sentTimes, candidate.LastSentAt)
		}
	}
	if len(sentTimes) == 0 {
		return
	}
	sort.Slice(sentTimes, func(i, j int) bool { return sentTimes[i] > sentTimes[j] })
	cutoff := sentTimes[min(len(sentTimes), stickerRecentSendCount)-1]
	var sent []stickerSignature
	for index := range candidates {
		candidates[index].RecentlySent = candidates[index].LastSentAt > 0 && candidates[index].LastSentAt >= cutoff
		if candidates[index].RecentlySent {
			sent = append(sent, newStickerSignature(candidates[index]))
		}
	}
	for index := range candidates {
		if candidates[index].RecentlySent {
			continue
		}
		signature := newStickerSignature(candidates[index])
		for _, other := range sent {
			if signature.duplicates(other) {
				candidates[index].RecentlySent = true
				break
			}
		}
	}
}

// stickerRepeatFactor 是发过的表情包的降权系数，见 stickerRecentSendCount 那组常量。
func stickerRepeatFactor(candidate stickerCandidate, now int64) float64 {
	factor := 1.0
	if candidate.RecentlySent {
		factor *= stickerRecentSendFactor
	}
	if candidate.LastSentAt > 0 && now-candidate.LastSentAt < stickerJustSentSeconds {
		factor *= stickerJustSentFactor
	}
	if candidate.SentCount > 0 {
		factor *= math.Max(1-stickerUsagePenaltyStep*float64(candidate.SentCount), stickerUsagePenaltyFloor)
	}
	// 本会话发得更晚的话，上面几项已经管住了，不再叠别处的。
	if candidate.ElsewhereLastSentAt > candidate.LastSentAt {
		age := math.Max(float64(now-candidate.ElsewhereLastSentAt), 0)
		factor *= 1 - (1-stickerElsewhereSentFactor)*math.Exp2(-age/stickerElsewhereHalfLifeSecs)
	}
	return factor
}

// selectStickerCandidates 从已排序的候选里挑出最多 limit 个交给 Agent，返回其中命中关键词的个数。
// 命中的在前几名里按分数平方加权抽，免得每次都是同一批；不够的用没命中的随机补位，
// 没发过的先补，最近发过的最后才补。randomIndex(n) 返回 [0,n) 的随机数，测试可以替换。
func selectStickerCandidates(candidates []stickerCandidate, limit int, now int64, randomIndex func(int) int) ([]stickerCandidate, int) {
	if limit <= 0 || len(candidates) == 0 {
		return nil, 0
	}
	// 随机补位的顺序：没发过的、发过但不是最近的、最近发过的。
	var matched, unused, used, recent []stickerCandidate
	for _, candidate := range candidates {
		switch {
		case candidate.Score > 0:
			matched = append(matched, candidate)
		case candidate.RecentlySent:
			recent = append(recent, candidate)
		case candidate.SentCount > 0 || candidate.LastSentAt > 0:
			used = append(used, candidate)
		default:
			unused = append(unused, candidate)
		}
	}
	pool := matched
	if len(pool) > limit*stickerMatchedPoolFactor {
		pool = pool[:limit*stickerMatchedPoolFactor]
	}
	picked := make([]stickerCandidate, 0, limit)
	var signatures []stickerSignature
	// take 收下一张候选；和已经收下的算同一张时跳过，免得几个名额被同一张图的副本占满。
	take := func(candidate stickerCandidate) {
		signature := newStickerSignature(candidate)
		for _, other := range signatures {
			if signature.duplicates(other) {
				return
			}
		}
		signatures = append(signatures, signature)
		picked = append(picked, candidate)
	}
	pool = append([]stickerCandidate(nil), pool...)
	if len(pool) <= limit {
		for _, candidate := range pool {
			take(candidate)
		}
	} else {
		for len(picked) < limit && len(pool) > 0 {
			index := weightedStickerIndex(pool, randomIndex)
			take(pool[index])
			pool = append(pool[:index], pool[index+1:]...)
		}
		sort.SliceStable(picked, func(i, j int) bool { return picked[i].Score > picked[j].Score })
	}
	matchedCount := len(picked)
	for _, rest := range [][]stickerCandidate{unused, used, recent} {
		rest = append([]stickerCandidate(nil), rest...)
		for len(picked) < limit && len(rest) > 0 {
			index := randomIndex(len(rest))
			take(rest[index])
			rest = append(rest[:index], rest[index+1:]...)
		}
	}
	return picked, matchedCount
}

func weightedStickerIndex(pool []stickerCandidate, randomIndex func(int) int) int {
	const resolution = 1 << 20
	total := 0.0
	for _, candidate := range pool {
		total += candidate.Score * candidate.Score
	}
	if total <= 0 {
		return randomIndex(len(pool))
	}
	target := float64(randomIndex(resolution)) / resolution * total
	for index, candidate := range pool {
		target -= candidate.Score * candidate.Score
		if target < 0 {
			return index
		}
	}
	return len(pool) - 1
}

// parseStickerAnnotation 从表情包标注里拆出简介、「分类：」行的画风大类和末尾「标签：」行。
// compactRecallImageDescription 会把换行压成空格，所以按最后一个标记切分；没有标签行就整段当简介，
// 没有分类行（比如主人改过提示词）大类留空。
func parseStickerAnnotation(text string) (string, []string, string) {
	text, category := extractStickerCategory(strings.TrimSpace(text))
	marker, at := "", -1
	for _, candidate := range []string{"标签：", "标签:"} {
		if index := strings.LastIndex(text, candidate); index > at {
			marker, at = candidate, index
		}
	}
	if at < 0 {
		return text, nil, category
	}
	gist := strings.TrimSpace(text[:at])
	var tags []string
	seen := map[string]bool{}
	for _, tag := range strings.FieldsFunc(text[at+len(marker):], func(r rune) bool {
		return strings.ContainsRune("、，,;；/|\n", r)
	}) {
		tag = strings.Trim(strings.TrimSpace(tag), "。.「」\"'")
		if tag == "" || seen[tag] || len([]rune(tag)) > 20 {
			continue
		}
		seen[tag] = true
		tags = append(tags, tag)
		if len(tags) == 12 {
			break
		}
	}
	return gist, tags, category
}

// extractStickerCategory 取出「分类：xx」里的画风大类，并把这一段从标注里删掉。分类行可能在
// 标签行前面也可能在后面，值只取到第一个空白或标点为止。
func extractStickerCategory(text string) (string, string) {
	marker, at := "", -1
	for _, candidate := range []string{"分类：", "分类:"} {
		if index := strings.LastIndex(text, candidate); index > at {
			marker, at = candidate, index
		}
	}
	if at < 0 {
		return text, ""
	}
	rest := text[at+len(marker):]
	end := strings.IndexFunc(rest, func(r rune) bool {
		return unicode.IsSpace(r) || strings.ContainsRune("、，,;；/|。.", r)
	})
	if end < 0 {
		end = len(rest)
	}
	value := strings.Trim(rest[:end], "「」\"'")
	cleaned := strings.TrimSpace(strings.TrimSpace(text[:at]) + " " + strings.TrimSpace(strings.TrimLeft(rest[end:], "、，,;；/|。. ")))
	return cleaned, NormalizeStickerCategory(value)
}

func (r *Runtime) stickerTagStore() StickerTagStore {
	r.mu.RLock()
	store := r.messageStore
	r.mu.RUnlock()
	tagStore, _ := store.(StickerTagStore)
	return tagStore
}

func (r *Runtime) stickerGistStore() StickerGistStore {
	r.mu.RLock()
	store := r.messageStore
	r.mu.RUnlock()
	gistStore, _ := store.(StickerGistStore)
	return gistStore
}

// stickerGist 取这张表情包标注过的简介，取不到返回空。
func (r *Runtime) stickerGist(ctx context.Context, hash string) string {
	store := r.stickerGistStore()
	if store == nil || hash == "" {
		return ""
	}
	gist, found, err := store.GetStickerGist(ctx, hash)
	if err != nil {
		log.Printf("diana sticker gist load failed: %v", err)
		return ""
	}
	if !found {
		return ""
	}
	return gist
}

func (r *Runtime) saveStickerTags(hash, gist string, tags []string, category string) {
	store := r.stickerTagStore()
	if store == nil || hash == "" {
		return
	}
	saveCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := store.SaveStickerTags(saveCtx, StickerTagRecord{ContentSHA256: hash, Gist: gist, Tags: tags, Category: category, Version: stickerAnnotationVersion}); err != nil {
		log.Printf("diana sticker tags save failed: %v", err)
	}
}

// enrichCandidateDescriptions 只处理这次返回给 Agent 的那几张候选。收到的表情包在后台
// 识图队列里就标好了（见 historyImageJobTagsSticker），走到这里的多是这项改动之前收的、
// 当时没开插件的，或者后台识图失败、排队被挤掉的。有缓存描述的不花钱；缺的当场用表情包
// 标注补上，按图片哈希存下，以后检索不再调模型。
func (t *dianaStickerTool) enrichCandidateDescriptions(ctx context.Context, candidates []stickerCandidate) {
	if len(candidates) == 0 || t.runtime.recallImageDescriptionStore() == nil {
		return
	}
	jobs := make(chan int)
	workerCount := stickerDescriptionWorkers
	if workerCount > len(candidates) {
		workerCount = len(candidates)
	}
	var workers sync.WaitGroup
	for worker := 0; worker < workerCount; worker++ {
		workers.Add(1)
		go func() {
			defer recoverGoroutinePanic("sticker_tool.go:enrich")
			defer workers.Done()
			for index := range jobs {
				candidate := &candidates[index]
				if strings.TrimSpace(candidate.Description) != "" || candidate.Hash == "" {
					continue
				}
				annotation, err := t.runtime.describeStickerImage(ctx, t.event, candidate.Path, candidate.Hash)
				if err != nil {
					continue
				}
				gist, tags, category := parseStickerAnnotation(annotation)
				candidate.Description = compactRecallImageDescription(gist)
				candidate.Tags = tags
				candidate.Category = category
				candidate.Tagged = true
				candidate.CategoryKnown = true
				t.runtime.saveRecallImageDescription(&recallImageTarget{
					contentSHA256:     candidate.Hash,
					description:       candidate.Description,
					descriptionSource: "vision",
					sourceMessageIDs:  []string{candidate.MessageID},
				}, candidate.SourceEvent)
				t.runtime.saveStickerTags(candidate.Hash, candidate.Description, tags, category)
				t.runtime.refreshMessageImageSearchText(ctx, candidate.SourceEvent)
			}
		}()
	}
	for index := range candidates {
		if strings.TrimSpace(candidates[index].Description) == "" && candidates[index].Hash != "" {
			jobs <- index
		}
	}
	close(jobs)
	workers.Wait()
}

// tagCandidatesInBackground 给已有通用描述、但还没有表情包标签的候选补标签。新收的表情包
// 在后台识图时已经带上标签，这里补的是那之前按通用提示词描述过的存量。这一轮 Agent 先用
// 通用描述挑，不等识图；标好后下次检索就能按标签命中。
func (t *dianaStickerTool) tagCandidatesInBackground(ctx context.Context, candidates []stickerCandidate) {
	if t.runtime.stickerTagStore() == nil {
		return
	}
	var pending []stickerCandidate
	for _, candidate := range candidates {
		// 画风大类是后加的：之前标过的没有这一栏，也在这里补一次。
		if !candidate.FromAssets || (candidate.Tagged && candidate.CategoryKnown) || candidate.Hash == "" {
			continue
		}
		if _, running := t.runtime.stickerTagging.LoadOrStore(candidate.Hash, true); running {
			continue
		}
		pending = append(pending, candidate)
	}
	if len(pending) == 0 {
		return
	}
	// 脱离本轮回复的取消，不设总期限：每次识图请求有统一的单次上限。
	tagCtx := context.WithoutCancel(ctx)
	go func() {
		defer recoverGoroutinePanic("sticker_tool.go:tag")
		for _, candidate := range pending {
			annotation, err := t.runtime.describeStickerImage(tagCtx, t.event, candidate.Path, candidate.Hash)
			if err == nil {
				gist, tags, category := parseStickerAnnotation(annotation)
				t.runtime.saveStickerReannotation(candidate, compactRecallImageDescription(gist), tags, category)
			}
			t.runtime.stickerTagging.Delete(candidate.Hash)
		}
	}()
}

// pruneStickerLibrary 在收到带表情包的消息后，把这个会话的表情包库压回上限。
func (r *Runtime) pruneStickerLibrary(ctx context.Context, store MessageHistoryStore, event MessageEvent) {
	pruner, ok := store.(StickerLibraryPruner)
	if !ok || !eventHasSticker(event) {
		return
	}
	_, settings, enabled := r.pluginWithSettingsForEvent(stickerPluginID, event)
	if !enabled {
		return
	}
	capacity := settings.Int(stickerSettingLibraryLimit, stickerDefaultLibraryCapacity)
	if _, err := pruner.PruneStickerAssets(ctx, sessionKey(event), capacity); err != nil {
		log.Printf("diana sticker library prune failed: %v", err)
	}
	if profilePruner, ok := store.(StickerProfilePruner); ok {
		total := settings.Int(stickerSettingProfileLimit, stickerDefaultProfileCapacity)
		if _, err := profilePruner.PruneProfileStickerAssets(ctx, event.ProfileID, total); err != nil {
			log.Printf("diana sticker profile prune failed: %v", err)
		}
	}
	r.admitStickersByStandard(ctx, event, settings)
}

func normalizeStickerSummary(value string) string {
	value = strings.TrimSpace(value)
	value = strings.TrimPrefix(value, "[")
	value = strings.TrimSuffix(value, "]")
	return strings.TrimSpace(value)
}

func stickerSearchItems(candidates []stickerCandidate) []stickerSearchItem {
	items := make([]stickerSearchItem, 0, len(candidates))
	for _, candidate := range candidates {
		scope := "current_conversation"
		if candidate.SharedGroup {
			scope = "shared_group"
		} else if candidate.SharedPrivate {
			scope = "shared_private"
		} else if candidate.Imported {
			scope = "imported"
		}
		items = append(items, stickerSearchItem{
			ID: candidate.ID, Name: candidate.Summary, Tags: candidate.Tags, Category: candidate.Category,
			Description: candidate.Description, Matched: candidate.Score > 0,
			MessageID: candidate.MessageID, Scope: scope,
		})
	}
	return items
}

func marshalStickerResult(result stickerToolResult) (string, error) {
	body, err := json.Marshal(result)
	return string(body), err
}

func secureRandomIndex(length int) int {
	if length <= 1 {
		return 0
	}
	var raw [8]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return 0
	}
	return int(binary.LittleEndian.Uint64(raw[:]) % uint64(length))
}
