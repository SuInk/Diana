// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"sort"
	"strings"
	"time"
)

const (
	stickerShortIDPrefix       = "s_"
	stickerShortIDLen          = 5
	stickerCatalogMaxEntries   = 24
	stickerCatalogGistMaxRunes = 56
	stickerCatalogTTL          = 6 * time.Hour
	stickerRecentNoRepeat      = 10
	stickerPeerWindowMsgs      = 8
	stickerPeerMaxEntries      = 6
)

type stickerCatalogCacheEntry struct {
	text string
	// hashes 是目录里列出的贴纸，短 ID 撞名时优先认它们，见 prepareByShortID。
	hashes    map[string]bool
	expiresAt time.Time
}

// stickerShortID 是给模型看的贴纸 ID：s_ 加图片 SHA-256 压成的 5 位 base36，和隐私代理的
// u_/m_/g_ 别名同一种长短（shortBase36Hash）。贴纸哈希本身不涉隐私，不加盐，同一张图在
// 哪个会话都是同一个 ID，目录换会话也不影响前缀缓存。
//
// 6046 万的空间对几千张的图库会偶尔撞名，命中时按「这一轮给模型看过的」消歧。
func stickerShortID(hash string) string {
	hash = strings.ToLower(strings.TrimSpace(hash))
	if !validSHA256(hash) {
		return ""
	}
	var sum [32]byte
	if _, err := hex.Decode(sum[:], []byte(hash)); err != nil {
		return ""
	}
	return stickerShortIDPrefix + shortBase36Hash(sum)
}

// parseStickerShortID 识别模型直接填写的贴纸短 ID（如 s_k3f9a），返回规范化后的 ID。
func parseStickerShortID(query string) (string, bool) {
	q := strings.ToLower(strings.TrimSpace(query))
	body, ok := strings.CutPrefix(q, stickerShortIDPrefix)
	if !ok || len(body) != stickerShortIDLen {
		return "", false
	}
	for i := 0; i < len(body); i++ {
		c := body[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'z')) {
			return "", false
		}
	}
	return q, true
}

func stickerBriefLine(hash string, tags []string, desc, summary string) string {
	shortID := stickerShortID(hash)
	if shortID == "" {
		return ""
	}
	var tagPart string
	if len(tags) > 0 {
		limit := min(5, len(tags))
		clean := make([]string, 0, limit)
		for _, tag := range tags[:limit] {
			if s := strings.TrimSpace(tag); s != "" {
				clean = append(clean, s)
			}
		}
		tagPart = strings.Join(clean, "/")
	}
	gist := strings.TrimSpace(firstNonEmpty(desc, summary))
	gist = strings.ReplaceAll(gist, "\n", " ")
	gist = truncateRunesPlain(gist, stickerCatalogGistMaxRunes)
	switch {
	case tagPart != "" && gist != "":
		return "- " + shortID + ": " + tagPart + " — " + gist
	case tagPart != "":
		return "- " + shortID + ": " + tagPart
	case gist != "":
		return "- " + shortID + ": " + gist
	default:
		return ""
	}
}

// stickerCatalogPrompt 是完整 Agent 路径的贴纸目录：短 ID 填进 send.sticker。
func (r *Runtime) stickerCatalogPrompt(event MessageEvent, cfg BotConfig) string {
	return stickerCatalogSection("以下短 ID 可在完全贴合本轮语气与立场时填进 send.sticker（或中途调 sticker(operation=\"send\", sticker_id=\"s_...\") 直发）；目录无贴切项时改填 2～6 个短关键词搜全库，勿硬凑目录 ID（禁止编造目录外 ID；自己最近刚发过的同一张不再连发）：", r.stickerCatalogEntries(event, cfg))
}

// chatGatewayStickerCatalogPrompt 是极简主聊天的贴纸目录：短 ID 写进正文的 <sticker> 标签。
func (r *Runtime) chatGatewayStickerCatalogPrompt(event MessageEvent, cfg BotConfig) string {
	entries := r.stickerCatalogEntries(event, cfg)
	if entries == "" {
		return ""
	}
	// 主聊天的尾部各段用 XML 标签分隔。
	return "<sticker_catalog>\n想配表情包时，挑下面贴合这句语气的一张，在回复里写 <sticker>短ID</sticker>（如 <sticker>s_k3f9a</sticker>）；目录里没有贴切的就写 2～6 个关键词搜全库，发之前会把搜到的候选和画面给你挑；不要编造目录外的短 ID：\n" + entries + "\n</sticker_catalog>"
}

// stickerCatalogSection 给完整 Agent 路径的目录条目套上标题和用法说明；标题固定为【可用贴纸目录】，续接按它去重。
func stickerCatalogSection(usage, entries string) string {
	if entries == "" {
		return ""
	}
	return "【可用贴纸目录】" + usage + "\n" + entries
}

// stickerCatalogEntries 按会话冻结一份精简的可用贴纸目录条目（放进尾部，续接按段标题去重，
// 6 小时不变以保前缀缓存且刷新时不触发 head_changed）。主模型直接看得到情绪与短 ID，
// 填 s_xxxxx 即可零延迟精准发图。
func (r *Runtime) stickerCatalogEntries(event MessageEvent, cfg BotConfig) string {
	if r == nil {
		return ""
	}
	_, settings, enabled := r.pluginWithSettingsForEvent(stickerPluginID, event)
	if !enabled {
		return ""
	}
	session := sessionKey(event)
	now := time.Now()
	r.stickerCatalogMu.Lock()
	if entry, ok := r.stickerCatalogCache[session]; ok && now.Before(entry.expiresAt) {
		r.stickerCatalogMu.Unlock()
		return entry.text
	}
	epoch := r.stickerCatalogEpoch
	r.stickerCatalogMu.Unlock()

	r.mu.RLock()
	store := r.messageStore
	r.mu.RUnlock()
	assetStore, ok := store.(StickerAssetStore)
	if !ok {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	assets, err := assetStore.ListStickerAssets(ctx, StickerHistoryQuery{
		Session:          session,
		ContextNamespace: strings.TrimSpace(event.ContextNamespace),
		ProfileID:        firstNonEmpty(strings.TrimSpace(event.ProfileID), strings.TrimSpace(cfg.ID)),
		ShareGroups:      settings.Bool(stickerSettingCrossGroup, true),
		SharePrivate:     settings.Bool(stickerSettingCrossPrivate, true),
		Limit:            300,
	})
	if err != nil || len(assets) == 0 {
		return ""
	}

	includeGeneric := settings.Bool(stickerSettingIncludeGeneric, true)
	hashes := make([]string, 0, len(assets))
	for _, a := range assets {
		hashes = append(hashes, strings.ToLower(strings.TrimSpace(a.ContentSHA256)))
	}
	unfit := r.knownUnfitStickers(ctx, event, settings, hashes)
	styles := stickerStyleFilter(settings)
	// 只收已标注（Tagged=true）且本地缓存可读的，本会话的排在前面。本会话最近自己发过的、
	// 判过不合标准的、不在“发送的画风”里的不收。
	var local, remote []StickerAsset
	for _, a := range assets {
		hash := strings.ToLower(strings.TrimSpace(a.ContentSHA256))
		if !a.Tagged || !validSHA256(hash) || stickerSentWithin(a.LastSentAt, now) || unfit[hash] || !stickerStyleAllowed(styles, a.Category) {
			continue
		}
		summary := normalizeStickerSummary(a.Summary)
		if !includeGeneric && (summary == "" || summary == "动画表情") {
			continue
		}
		path := normalizedLocalImagePath(a.Path)
		if path == "" {
			continue
		}
		if _, statErr := os.Stat(path); statErr != nil {
			continue
		}
		if a.Session == session {
			local = append(local, a)
		} else {
			remote = append(remote, a)
		}
	}
	orderKey := func(item StickerAsset) string {
		sum := sha256.Sum256([]byte(session + "\x00" + strings.ToLower(strings.TrimSpace(item.ContentSHA256))))
		return hex.EncodeToString(sum[:8])
	}
	sortBySessionKey := func(items []StickerAsset) {
		sort.Slice(items, func(i, j int) bool {
			return orderKey(items[i]) < orderKey(items[j])
		})
	}
	sortBySessionKey(local)
	sortBySessionKey(remote)
	ordered := make([]StickerAsset, 0, len(local)+len(remote))
	ordered = append(ordered, local...)
	ordered = append(ordered, remote...)
	if len(ordered) == 0 {
		return ""
	}

	lines := make([]string, 0, stickerCatalogMaxEntries)
	var listed []stickerStandardSubject
	seenHash := map[string]bool{}
	seenPrimaryTag := map[string]int{}
	for pass := 0; pass < 2 && len(lines) < stickerCatalogMaxEntries; pass++ {
		for _, a := range ordered {
			if len(lines) >= stickerCatalogMaxEntries {
				break
			}
			hash := strings.ToLower(strings.TrimSpace(a.ContentSHA256))
			if seenHash[hash] {
				continue
			}
			primaryTag := ""
			if len(a.Tags) > 0 {
				primaryTag = strings.TrimSpace(a.Tags[0])
			}
			// 第一遍控制同一主标签最多 2 张，确保情绪覆盖面广；不够再第二遍补齐。
			if pass == 0 && primaryTag != "" && seenPrimaryTag[primaryTag] >= 2 {
				continue
			}
			// 常驻目录只放短 ID 和关键词：画面描述每轮都占上下文，写 <sticker> 后挑候选时
			// 会再把画面给模型看（见 sticker_choice.go）。没打标签的才退回一句描述。
			gist, summary := firstNonEmpty(a.Gist, a.Description), a.Summary
			if len(a.Tags) > 0 {
				gist, summary = "", ""
			}
			line := stickerBriefLine(hash, a.Tags, gist, summary)
			if line == "" {
				continue
			}
			seenHash[hash] = true
			listed = append(listed, stickerStandardSubject{Hash: hash, Path: a.Path})
			if primaryTag != "" {
				seenPrimaryTag[primaryTag]++
			}
			lines = append(lines, line)
		}
	}
	text := strings.Join(lines, "\n")

	// 重建期间缓存被作废过（判出了不合标准的图），这份目录读到的判定可能已经过时：
	// 这一次照用，但不写回缓存，下次重新读。否则作废先于写回时，过时目录会顶着刚判
	// 不合的图再挂 stickerCatalogTTL。
	r.stickerCatalogMu.Lock()
	if r.stickerCatalogEpoch == epoch {
		if r.stickerCatalogCache == nil {
			r.stickerCatalogCache = map[string]stickerCatalogCacheEntry{}
		}
		r.stickerCatalogCache[session] = stickerCatalogCacheEntry{text: text, hashes: seenHash, expiresAt: now.Add(stickerCatalogTTL)}
	}
	r.stickerCatalogMu.Unlock()
	// 补判放在写回缓存之后：它在后台判出不合时会作废缓存，得作废到这份刚写回的。
	r.backfillStickerStandard(event, settings, listed)
	return text
}

// recentPeerStickersPrompt 列出最近几条群友消息里出现过的可复用贴纸，放在当前轮尾部，
// 让模型能顺手回敬群友刚发的贴纸。
func (r *Runtime) recentPeerStickersPrompt(event MessageEvent, cfg BotConfig) string {
	if r == nil || event.Kind != EventKindGroup {
		return ""
	}
	if _, _, enabled := r.pluginWithSettingsForEvent(stickerPluginID, event); !enabled {
		return ""
	}
	botID := firstNonEmpty(strings.TrimSpace(cfg.BotAccount), strings.TrimSpace(event.SelfID))
	history := r.contextHistory(event)
	if len(history) == 0 {
		return ""
	}
	start := max(0, len(history)-stickerPeerWindowMsgs)
	seen := map[string]bool{}
	var lines []string
	for i := len(history) - 1; i >= start && len(lines) < stickerPeerMaxEntries; i-- {
		item := history[i]
		if assistantHistoryEvent(item, botID) {
			continue
		}
		for _, seg := range item.Segments {
			summary, ok := StickerSegmentLabel(seg)
			if !ok {
				continue
			}
			hash := strings.ToLower(strings.TrimSpace(seg.Data[imageContentSHA256Key]))
			if !validSHA256(hash) || seen[hash] {
				continue
			}
			seen[hash] = true
			desc := strings.TrimSpace(seg.Data["description"])
			if desc == "" {
				desc = strings.TrimSpace(item.RawMessage)
			}
			line := stickerBriefLine(hash, nil, desc, summary)
			if line != "" {
				lines = append(lines, line)
			}
		}
	}
	if len(lines) == 0 {
		return ""
	}
	return "【近期群友贴纸】想顺手回敬或接梗时可直接把短 ID 填进 send.sticker：\n" + strings.Join(lines, "\n")
}

// catalogStickerHashes 是常驻上下文里给模型看过短 ID 的贴纸：会话目录和近期群友贴纸。
func (r *Runtime) catalogStickerHashes(event MessageEvent) map[string]bool {
	shown := map[string]bool{}
	if r == nil {
		return shown
	}
	session := sessionKey(event)
	r.stickerCatalogMu.Lock()
	for hash := range r.stickerCatalogCache[session].hashes {
		shown[hash] = true
	}
	r.stickerCatalogMu.Unlock()
	history := r.contextHistory(event)
	for _, item := range history[max(0, len(history)-stickerPeerWindowMsgs):] {
		for _, seg := range item.Segments {
			if hash := strings.ToLower(strings.TrimSpace(seg.Data[imageContentSHA256Key])); validSHA256(hash) {
				shown[hash] = true
			}
		}
	}
	return shown
}

// shownStickerShortIDs 把 catalogStickerHashes 换成短 ID，给正文里裸写短 ID 的兜底用。
func (r *Runtime) shownStickerShortIDs(event MessageEvent) map[string]bool {
	ids := map[string]bool{}
	for hash := range r.catalogStickerHashes(event) {
		if id := stickerShortID(hash); id != "" {
			ids[id] = true
		}
	}
	return ids
}

// recentBotStickerHashes 返回本会话最近 n 条消息里机器人自己发过的贴纸哈希集合，
// 防止自己复读同一张贴纸，但允许顺手回敬群友刚发的贴纸。
func (r *Runtime) recentBotStickerHashes(event MessageEvent, botID string, n int) map[string]bool {
	out := map[string]bool{}
	if r == nil || n <= 0 {
		return out
	}
	history := r.contextHistory(event)
	start := max(0, len(history)-n)
	for i := start; i < len(history); i++ {
		if !assistantHistoryEvent(history[i], botID) {
			continue
		}
		for _, seg := range history[i].Segments {
			hash := strings.ToLower(strings.TrimSpace(seg.Data[imageContentSHA256Key]))
			if validSHA256(hash) {
				out[hash] = true
			}
		}
	}
	return out
}

// prepareByShortID 按模型直接指定的短 ID（s_xxxxx）零延迟命中资产库贴纸，跳过模型选图。
// 短 ID 只有 5 位，几千张的图库里偶有两张同名：这时取这一轮真给模型看过的那张
// （目录、近期群友贴纸、search 候选），都没看过才按候选顺序取第一张。
func (t *dianaStickerTool) prepareByShortID(ctx context.Context, shortID string) (*stickerCandidate, error) {
	if ctx.Err() != nil || shortID == "" || t.sendLimitReason(time.Now()) != "" {
		return nil, ctx.Err()
	}
	candidates, err := t.candidates(ctx, "")
	if err != nil {
		return nil, err
	}
	var matches []stickerCandidate
	for _, cand := range candidates {
		if stickerShortID(cand.Hash) == shortID {
			matches = append(matches, cand)
		}
	}
	if len(matches) == 0 {
		return nil, nil
	}
	picked := matches[0]
	if len(matches) > 1 {
		shown := t.shownStickerHashes()
		for _, cand := range matches {
			if shown[strings.ToLower(cand.Hash)] {
				picked = cand
				break
			}
		}
	}
	botID := firstNonEmpty(strings.TrimSpace(t.runtime.effectiveConfigForEvent(t.event).BotAccount), strings.TrimSpace(t.event.SelfID))
	if t.runtime.recentBotStickerHashes(t.event, botID, stickerRecentNoRepeat)[strings.ToLower(picked.Hash)] {
		return nil, nil
	}
	return &picked, nil
}

// shownStickerHashes 是这一轮给模型看过短 ID 的贴纸：会话目录、近期群友贴纸和 search 候选。
func (t *dianaStickerTool) shownStickerHashes() map[string]bool {
	shown := t.runtime.catalogStickerHashes(t.event)
	t.searchMu.Lock()
	for _, cand := range t.searched {
		if cand.Hash != "" {
			shown[strings.ToLower(cand.Hash)] = true
		}
	}
	t.searchMu.Unlock()
	return shown
}
