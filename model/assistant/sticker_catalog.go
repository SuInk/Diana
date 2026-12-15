// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"encoding/hex"
	"strings"
	"time"
)

const (
	stickerShortIDPrefix       = "s_"
	stickerShortIDLen          = 5
	stickerCatalogGistMaxRunes = 56
	stickerRecentNoRepeat      = 10
	stickerPeerWindowMsgs      = 8
	stickerPeerMaxEntries      = 6
)

// stickerShortID 是给模型看的贴纸 ID：s_ 加图片 SHA-256 压成的 5 位 base36，和隐私代理的
// u_/m_/g_ 别名同一种长短（shortBase36Hash）。贴纸哈希本身不涉隐私，不加盐，同一张图在
// 哪个会话都是同一个 ID。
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

// recentPeerStickersPrompt 列出最近几条群友消息里出现过的可复用贴纸，放在当前轮尾部，
// 让模型能顺手回敬群友刚发的贴纸。
func (r *Runtime) recentPeerStickersPrompt(event MessageEvent, cfg BotConfig) string {
	if r == nil || event.Kind != EventKindGroup {
		return ""
	}
	// 只发收藏时群友的图发不出去（直发也走候选过滤），不必列给模型。
	if _, settings, enabled := r.pluginWithSettingsForEvent(stickerPluginID, event); !enabled || settings.Bool(stickerSettingFavoritesOnly, false) {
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

// catalogStickerHashes 是上下文里给模型看过短 ID 的贴纸：近期群友贴纸。
func (r *Runtime) catalogStickerHashes(event MessageEvent) map[string]bool {
	shown := map[string]bool{}
	if r == nil {
		return shown
	}
	history := r.contextHistory(event)
	for _, item := range history[max(0, len(history)-stickerPeerWindowMsgs):] {
		for _, seg := range item.Segments {
			if _, ok := StickerSegmentLabel(seg); !ok {
				continue
			}
			if hash := strings.ToLower(strings.TrimSpace(seg.Data[imageContentSHA256Key])); validSHA256(hash) {
				shown[hash] = true
			}
		}
	}
	return shown
}

// stickerShortIDs 给畸形标签和正文里裸写的短 ID 兜底。
func stickerShortIDs(hashes map[string]bool) map[string]bool {
	ids := map[string]bool{}
	for hash := range hashes {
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
// （近期群友贴纸、search 候选），都没看过才按候选顺序取第一张。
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

// shownStickerHashes 是这一轮给模型看过短 ID 的贴纸：近期群友贴纸和 search 候选。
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
