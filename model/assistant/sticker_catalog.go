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
	stickerShortIDPrefix       = "st_"
	stickerShortIDHexLen       = 8
	stickerCatalogMaxEntries   = 24
	stickerCatalogGistMaxRunes = 56
	stickerCatalogTTL          = 6 * time.Hour
	stickerRecentNoRepeat      = 10
	stickerPeerWindowMsgs      = 8
	stickerPeerMaxEntries      = 6
)

type stickerCatalogCacheEntry struct {
	text      string
	expiresAt time.Time
}

func stickerShortID(hash string) string {
	hash = strings.ToLower(strings.TrimSpace(hash))
	if len(hash) < stickerShortIDHexLen {
		return ""
	}
	return stickerShortIDPrefix + hash[:stickerShortIDHexLen]
}

// parseStickerShortID 识别模型在 send.sticker 里直接填写的贴纸短 ID（如 st_a22a6d3c）。
func parseStickerShortID(query string) (string, bool) {
	q := strings.ToLower(strings.TrimSpace(query))
	if !strings.HasPrefix(q, stickerShortIDPrefix) {
		return "", false
	}
	hexPart := strings.TrimPrefix(q, stickerShortIDPrefix)
	if len(hexPart) < stickerShortIDHexLen || len(hexPart) > 64 {
		return "", false
	}
	for i := 0; i < len(hexPart); i++ {
		c := hexPart[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return "", false
		}
	}
	return hexPart, true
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

// stickerCatalogPrompt 按会话冻结一份精简的可用贴纸目录（放进尾部按【可用贴纸目录】标题去重，6 小时不变以保前缀缓存且刷新时不触发 head_changed）。
// 主模型直接看得到情绪与短 ID，在 send.sticker 填 st_xxxxxxxx 即可零延迟精准发图。
func (r *Runtime) stickerCatalogPrompt(event MessageEvent, cfg BotConfig) string {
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
	var fitVerdicts map[string]bool
	if fitStore := r.stickerPersonaFitStore(); fitStore != nil {
		hashes := make([]string, 0, len(assets))
		for _, a := range assets {
			if h := strings.ToLower(strings.TrimSpace(a.ContentSHA256)); validSHA256(h) {
				hashes = append(hashes, h)
			}
		}
		if len(hashes) > 0 {
			if verdicts, fitErr := fitStore.StickerPersonaFit(ctx, stickerPersonaKey(cfg), hashes); fitErr == nil {
				fitVerdicts = verdicts
			}
		}
	}
	// 优先本会话、已通过人设审核（fit=true）、已标注（Tagged=true）且本地缓存可读；
	// 已经判定不合人设（fit=false）的直接剔除，不放进目录。
	var localFit, localOther, remoteFit, remoteOther []StickerAsset
	for _, a := range assets {
		hash := strings.ToLower(strings.TrimSpace(a.ContentSHA256))
		if !a.Tagged || !validSHA256(hash) {
			continue
		}
		if fit, judged := fitVerdicts[hash]; judged && !fit {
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
		approved := fitVerdicts[hash]
		switch {
		case a.Session == session && approved:
			localFit = append(localFit, a)
		case a.Session == session:
			localOther = append(localOther, a)
		case approved:
			remoteFit = append(remoteFit, a)
		default:
			remoteOther = append(remoteOther, a)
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
	sortBySessionKey(localFit)
	sortBySessionKey(localOther)
	sortBySessionKey(remoteFit)
	sortBySessionKey(remoteOther)
	ordered := make([]StickerAsset, 0, len(localFit)+len(localOther)+len(remoteFit)+len(remoteOther))
	ordered = append(ordered, localFit...)
	ordered = append(ordered, localOther...)
	ordered = append(ordered, remoteFit...)
	ordered = append(ordered, remoteOther...)
	if len(ordered) == 0 {
		return ""
	}

	lines := make([]string, 0, stickerCatalogMaxEntries)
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
			line := stickerBriefLine(hash, a.Tags, firstNonEmpty(a.Gist, a.Description), a.Summary)
			if line == "" {
				continue
			}
			seenHash[hash] = true
			if primaryTag != "" {
				seenPrimaryTag[primaryTag]++
			}
			lines = append(lines, line)
		}
	}
	text := ""
	if len(lines) > 0 {
		text = "【可用贴纸目录】以下短 ID 可在完全贴合本轮语气与立场时填进 send.sticker（或中途调 sticker(operation=\"send\", sticker_id=\"st_...\") 直发）；目录无贴切项时改填 2～6 个短关键词搜全库，勿硬凑目录 ID（禁止编造目录外 ID；自己最近刚发过的同一张不再连发）：\n" + strings.Join(lines, "\n")
	}

	r.stickerCatalogMu.Lock()
	if r.stickerCatalogCache == nil {
		r.stickerCatalogCache = map[string]stickerCatalogCacheEntry{}
	}
	r.stickerCatalogCache[session] = stickerCatalogCacheEntry{text: text, expiresAt: now.Add(stickerCatalogTTL)}
	r.stickerCatalogMu.Unlock()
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

// prepareByShortID 按模型直接指定的短 ID（st_xxxxxxxx）零延迟命中资产库贴纸，跳过模型选图与人设二审。
func (t *dianaStickerTool) prepareByShortID(ctx context.Context, hexPrefix string) (*stickerCandidate, error) {
	if ctx.Err() != nil || hexPrefix == "" || t.sendLimitReason(time.Now()) != "" {
		return nil, ctx.Err()
	}
	botID := firstNonEmpty(strings.TrimSpace(t.runtime.effectiveConfigForEvent(t.event).BotAccount), strings.TrimSpace(t.event.SelfID))
	recent := t.runtime.recentBotStickerHashes(t.event, botID, stickerRecentNoRepeat)
	candidates, err := t.candidates(ctx, "")
	if err != nil {
		return nil, err
	}
	for i := range candidates {
		cand := candidates[i]
		if !strings.HasPrefix(strings.ToLower(cand.Hash), hexPrefix) {
			continue
		}
		if recent[strings.ToLower(cand.Hash)] {
			return nil, nil
		}
		return &cand, nil
	}
	return nil, nil
}
