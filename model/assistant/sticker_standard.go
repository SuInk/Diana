// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"log"
	"strings"
	"time"
)

// 表情包库是从群聊里收来的，什么都有：成人梗、粗口、实拍糊图。关键词再对得上，不合主人
// 要的样子也不该发。表情包插件开了「按标准筛表情包」时，标注表情包的那次看图调用顺带按
// 主人写的标准（提示词 media.sticker.standard）判一句合不合，不另开调用；判过不合的之后
// 不再拿给模型挑。
//
// 判定跟着标注走、不在发送路上：以前发图前同步判，先甩图的 3 秒准备时限里一超时就丢图；
// 后来试过后台按人设单独判，每张图都要带上整份人设再看一次图，太费额度。开关之前收的旧图
// 没判过，照常给；拿给模型看时每次在后台补标几张，补标就是重做一次标注。
//
// 判定结果借用 sticker_persona_fit 表存，键是标准全文的指纹：主人改了标准，旧判定自然作废。

// StickerPersonaFitStore 缓存按标准的判定。没判过的图不在 StickerPersonaFit 的结果里。
type StickerPersonaFitStore interface {
	StickerPersonaFit(ctx context.Context, personaKey string, hashes []string) (map[string]bool, error)
	SaveStickerPersonaFit(ctx context.Context, personaKey, contentSHA256 string, fit bool, reason string) error
}

var promptStickerStandardSpec = registerPrompt(PromptSpec{
	Key:     "media.sticker.standard",
	Group:   PromptGroupMedia,
	Title:   "表情包标注 · 发送标准",
	Usage:   "表情包插件开了按标准筛表情包时，标注表情包的那次看图调用顺带按这条标准判断合不合，不合的之后不再拿给模型挑。写想要什么样的图、不要什么样的图；改了之后旧判定作废，表情包被拿给模型看时陆续重判。",
	Default: "画面清晰、不粗糙（不是拉伸变形、模糊或压缩严重的糊图），内容不低俗、不色情、不血腥。",
})

// stickerStandardVersion 是判定方式。变了就换，旧判定随指纹一起作废。
const stickerStandardVersion = "annotate-v1"

// stickerStandardBackfillLimit 是每次拿给模型看时，最多在后台补标几张还没判过的旧图。
const stickerStandardBackfillLimit = 3

// stickerStandardMarkers 是标注里判定那一段的开头。
var stickerStandardMarkers = []string{"合标准：", "合标准:"}

func (r *Runtime) stickerPersonaFitStore() StickerPersonaFitStore {
	r.mu.RLock()
	store := r.messageStore
	r.mu.RUnlock()
	fitStore, _ := store.(StickerPersonaFitStore)
	return fitStore
}

// stickerStandardKey 是标准全文和判定方式的指纹。
func stickerStandardKey(cfg BotConfig) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(cfg.prompt(promptStickerStandardSpec)) + "\x00" + stickerStandardVersion))
	return hex.EncodeToString(sum[:8])
}

func (r *Runtime) stickerStandardEnabled(event MessageEvent) bool {
	_, settings, enabled := r.pluginWithSettingsForEvent(stickerPluginID, event)
	return enabled && settings.Bool(stickerSettingStandardFilter, false)
}

// stickerStandardInstruction 是开了筛选时接在标注要求后面的一句：最后另起一行按标准判。
func stickerStandardInstruction(cfg BotConfig) string {
	return "最后再另起一行，以“合标准：”开头，按这条标准判断这张表情包：" + strings.TrimSpace(cfg.prompt(promptStickerStandardSpec)) +
		"合标准就写“是”，不合写“否：一句原因”。"
}

// splitStickerStandard 从标注里取出“合标准：”那一段并删掉，剩下的照常拆简介、分类和标签。
// 标注会被压成一行，判定段到下一个“分类：”“标签：”或结尾为止。found 为 false 表示模型没写。
func splitStickerStandard(text string) (rest string, fit bool, reason string, found bool) {
	marker, at := "", -1
	for _, candidate := range stickerStandardMarkers {
		if index := strings.LastIndex(text, candidate); index > at {
			marker, at = candidate, index
		}
	}
	if at < 0 {
		return text, false, "", false
	}
	tail := text[at+len(marker):]
	end := len(tail)
	for _, next := range []string{"分类：", "分类:", "标签：", "标签:"} {
		if index := strings.Index(tail, next); index >= 0 && index < end {
			end = index
		}
	}
	fit, reason = parseStickerStandardVerdict(tail[:end])
	rest = strings.TrimSpace(strings.TrimSpace(text[:at]) + " " + strings.TrimSpace(tail[end:]))
	return rest, fit, reason, true
}

// parseStickerStandardVerdict 读判定：以“是”开头算合标准，其余（含“否”和答非所问）都不发。
func parseStickerStandardVerdict(raw string) (bool, string) {
	line := strings.Trim(strings.TrimSpace(raw), "“”「」\"'*` 。")
	if strings.HasPrefix(line, "是") {
		return true, ""
	}
	reason := strings.TrimSpace(strings.TrimLeft(strings.TrimPrefix(line, "否"), "：: ，,"))
	return false, truncateRunes(firstNonEmpty(reason, line), 80)
}

// saveStickerStandardVerdict 存下标注里顺带的判定。开着筛选但模型没写判定时按合标准存，
// 免得每次拿给模型看都重标一遍。判成不合的，把列着它的常驻目录缓存作废：目录缓存几个
// 小时，不作废的话模型还会照着目录挑它，到发送时才被拦下。
func (r *Runtime) saveStickerStandardVerdict(cfg BotConfig, hash string, fit bool, reason string) {
	store := r.stickerPersonaFitStore()
	hash = strings.ToLower(hash)
	if store == nil || hash == "" {
		return
	}
	saveCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := store.SaveStickerPersonaFit(saveCtx, stickerStandardKey(cfg), hash, fit, reason); err != nil {
		log.Printf("diana sticker standard save failed: %v", err)
		return
	}
	if fit {
		return
	}
	r.stickerCatalogMu.Lock()
	r.stickerCatalogEpoch++
	for session, entry := range r.stickerCatalogCache {
		if entry.hashes[hash] {
			delete(r.stickerCatalogCache, session)
		}
	}
	r.stickerCatalogMu.Unlock()
}

// stickerStandardSubject 是要补判的一张表情包。
type stickerStandardSubject struct {
	Hash string
	Path string
}

// knownUnfitStickers 返回这些表情包里判过不合标准的。只查缓存，不调模型；没开筛选时为空。
func (r *Runtime) knownUnfitStickers(ctx context.Context, event MessageEvent, settings SettingValues, hashes []string) map[string]bool {
	unfit := map[string]bool{}
	store := r.stickerPersonaFitStore()
	if !settings.Bool(stickerSettingStandardFilter, false) || store == nil || len(hashes) == 0 {
		return unfit
	}
	verdicts, err := store.StickerPersonaFit(ctx, stickerStandardKey(r.effectiveConfigForEvent(event)), hashes)
	if err != nil {
		return unfit
	}
	for hash, fit := range verdicts {
		if !fit {
			unfit[hash] = true
		}
	}
	return unfit
}

// backfillStickerStandard 在后台给拿给模型看的表情包里还没判过的几张重做标注，标注里顺带
// 判定；不等结果，没开筛选时什么都不做。每次最多补 stickerStandardBackfillLimit 张。
func (r *Runtime) backfillStickerStandard(event MessageEvent, settings SettingValues, subjects []stickerStandardSubject) {
	store := r.stickerPersonaFitStore()
	if !settings.Bool(stickerSettingStandardFilter, false) || store == nil || len(subjects) == 0 {
		return
	}
	key := stickerStandardKey(r.effectiveConfigForEvent(event))
	go func() {
		defer recoverGoroutinePanic("sticker_standard.go:backfill")
		hashes := make([]string, 0, len(subjects))
		for _, subject := range subjects {
			hashes = append(hashes, strings.ToLower(subject.Hash))
		}
		loadCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		judged, err := store.StickerPersonaFit(loadCtx, key, hashes)
		cancel()
		if err != nil {
			return
		}
		done := 0
		for _, subject := range subjects {
			hash := strings.ToLower(subject.Hash)
			if done >= stickerStandardBackfillLimit {
				return
			}
			if _, ok := judged[hash]; ok || hash == "" || subject.Path == "" {
				continue
			}
			if _, running := r.stickerTagging.LoadOrStore(hash, true); running {
				continue
			}
			done++
			annotation, err := r.describeStickerImage(context.Background(), event, subject.Path, hash)
			if err == nil {
				gist, tags, category := parseStickerAnnotation(annotation)
				r.saveStickerTags(hash, compactRecallImageDescription(gist), tags, category)
			}
			r.stickerTagging.Delete(hash)
		}
	}()
}
