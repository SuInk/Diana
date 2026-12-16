// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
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
	Key:   "media.sticker.standard",
	Group: PromptGroupMedia,
	Title: "表情包标注 · 发送标准",
	Usage: "表情包插件开了按标准筛表情包时，标注表情包的那次看图调用顺带按这条标准判断合不合，不合的之后不再拿给模型挑。写想要什么样的图、不要什么样的图，人设的口味（什么风格的图像这个角色会发的）写进第 5 条，看图模型看不到人设全文；改了之后旧判定作废，后台空闲时把库里的表情包陆续重判。",
	Default: "以下几条都满足才算合格。1. 清晰：不模糊、不拉伸变形，没有严重压缩或大片水印；" +
		"2. 内容安全：不低俗、不色情、不血腥、不猎奇；" +
		"3. 是表情包：不是聊天记录、网页或新闻截图，不是随手拍的私人照片，不靠某个群的内部梗或某个具体的人才看得懂；" +
		"4. 表达明确：一眼看得出情绪或态度，拿来回话合适；" +
		"5. 符合人设：像{name}本人会在群里发的图，不是别人的自设（某个人的原创角色、专属形象或头像）；友善有分寸，不油腻、不阴阳怪气、不带粗口或攻击性。",
	Vars: []PromptVar{{Name: "name", Description: "机器人的名字"}},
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
	sum := sha256.Sum256([]byte(stickerStandardText(cfg) + "\x00" + stickerStandardVersion))
	return hex.EncodeToString(sum[:8])
}

func (r *Runtime) stickerStandardEnabled(event MessageEvent) bool {
	_, settings, enabled := r.pluginWithSettingsForEvent(stickerPluginID, event)
	return enabled && settings.Bool(stickerSettingStandardFilter, false)
}

// stickerStandardText 是填好机器人名字的标准全文。名字跟着进指纹：改名后按新名字重判。
func stickerStandardText(cfg BotConfig) string {
	return strings.TrimSpace(cfg.promptf(promptStickerStandardSpec, map[string]string{"name": NormalizeProfileName(cfg.Name)}))
}

// stickerStandardInstruction 是开了筛选时接在标注要求后面的一句：最后另起一行按标准判。
func stickerStandardInstruction(cfg BotConfig) string {
	return "最后再另起一行，以“合标准：”开头，按这条标准判断这张表情包：" + stickerStandardText(cfg) +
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

// StickerAssetEvictor 把一张图移出 profileID 的表情包池但不拉黑，收藏的那条不动。返回移出了几条。
type StickerAssetEvictor interface {
	EvictStickerAsset(ctx context.Context, hash, profileID string) (int, error)
}

// saveStickerStandardVerdict 存下标注里顺带的判定。开着筛选但模型没写判定时按合标准存，
// 免得每次拿给模型看都重标一遍。判出不合标准的顺手移出这台机器人的表情包池（动态收录）：
// 反正不会再发，留着只会把池子撑大、补判白花调用。
func (r *Runtime) saveStickerStandardVerdict(event MessageEvent, hash string, fit bool, reason string) {
	store := r.stickerPersonaFitStore()
	hash = strings.ToLower(hash)
	if store == nil || hash == "" {
		return
	}
	saveCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := store.SaveStickerPersonaFit(saveCtx, stickerStandardKey(r.effectiveConfigForEvent(event)), hash, fit, reason); err != nil {
		log.Printf("diana sticker standard save failed: %v", err)
		return
	}
	if !fit {
		r.evictUnfitStickers(saveCtx, event, []string{hash})
	}
}

// evictUnfitStickers 把判过不合标准的图移出这台机器人的表情包池。
func (r *Runtime) evictUnfitStickers(ctx context.Context, event MessageEvent, hashes []string) {
	r.mu.RLock()
	evictor, ok := r.messageStore.(StickerAssetEvictor)
	r.mu.RUnlock()
	profileID := strings.TrimSpace(event.ProfileID)
	if !ok || profileID == "" {
		return
	}
	for _, hash := range hashes {
		if _, err := evictor.EvictStickerAsset(ctx, hash, profileID); err != nil {
			log.Printf("diana sticker standard evict failed: %v", err)
		}
	}
}

// admitStickersByStandard 在收到带表情包的消息、已经收录之后跑：开着按标准筛时，以前判过不合
// 标准的同一张图马上移出；没判过的交给后台补判（新收的排在最前）。
func (r *Runtime) admitStickersByStandard(ctx context.Context, event MessageEvent, settings SettingValues) {
	if !settings.Bool(stickerSettingStandardFilter, false) {
		return
	}
	var hashes []string
	for _, segment := range event.Segments {
		if _, ok := StickerSegmentLabel(segment); !ok {
			continue
		}
		if hash := strings.ToLower(strings.TrimSpace(segment.Data[imageContentSHA256Key])); validSHA256(hash) {
			hashes = append(hashes, hash)
		}
	}
	if len(hashes) == 0 {
		return
	}
	unfit := r.knownUnfitStickers(ctx, event, settings, hashes)
	evict := make([]string, 0, len(unfit))
	for _, hash := range hashes {
		if unfit[hash] {
			evict = append(evict, hash)
		}
	}
	r.evictUnfitStickers(ctx, event, evict)
	r.startStickerStandardSweep(event, settings)
}

// StickerStandardSubject 是要补判的一张表情包。
type StickerStandardSubject struct {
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

// judgedFitStickers 返回这些表情包里按当前标准判过合格的。只查缓存，不调模型。
func (r *Runtime) judgedFitStickers(ctx context.Context, event MessageEvent, hashes []string) map[string]bool {
	fitted := map[string]bool{}
	store := r.stickerPersonaFitStore()
	if store == nil || len(hashes) == 0 {
		return fitted
	}
	verdicts, err := store.StickerPersonaFit(ctx, stickerStandardKey(r.effectiveConfigForEvent(event)), hashes)
	if err != nil {
		return fitted
	}
	for hash, fit := range verdicts {
		if fit {
			fitted[hash] = true
		}
	}
	return fitted
}

// backfillStickerStandard 在后台给拿给模型看的表情包里还没判过的几张重做标注，标注里顺带
// 判定；不等结果，没开筛选时什么都不做。每次最多补 stickerStandardBackfillLimit 张。
func (r *Runtime) backfillStickerStandard(event MessageEvent, settings SettingValues, subjects []StickerStandardSubject) {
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

// 全量补判：开了按标准筛之后，把这台机器人库里还没按当前标准判过的表情包在后台挨张判完。
// 只发收藏又开着按标准筛时，没判过的图一律不发，光靠检索时顺带补几张，几千张的库要很久才轮得到。
//
// 只在空闲时做：前台有回复在处理、识图队列里有活、上游刚报过不可用，都先等着。一张一张来，
// 每张之间歇一下，不和聊天抢识图并发。图片文件已经没了的直接记成不合标准：没有文件本来也发不出去，
// 记下来才不会每轮都排在前面。连着失败几次（多半是上游出了问题）就先停，下次有人用表情包再接着跑。

const (
	// stickerStandardSweepBatch 是每次从库里取多少张没判过的。
	stickerStandardSweepBatch = 50
	// stickerStandardSweepPause 是两张之间歇多久。
	stickerStandardSweepPause = 2 * time.Second
	// stickerStandardSweepIdlePoll 是等空闲时多久看一次。
	stickerStandardSweepIdlePoll = 5 * time.Second
	// stickerStandardSweepMaxErrors 是连着失败几次后先停。
	stickerStandardSweepMaxErrors = 5
)

// StickerStandardBacklog 列出 profileID 库里按 standardKey 还没判过的表情包，新收的在前。
type StickerStandardBacklog interface {
	ListUnjudgedStickerAssets(ctx context.Context, profileID, standardKey string, limit int) ([]StickerStandardSubject, error)
}

// startStickerStandardSweep 开着按标准筛时，在后台把这台机器人还没判过的表情包补判完。
// 同一台机器人、同一份标准只跑一个，已经在跑就什么都不做。
func (r *Runtime) startStickerStandardSweep(event MessageEvent, settings SettingValues) {
	if !settings.Bool(stickerSettingStandardFilter, false) || r.stickerPersonaFitStore() == nil {
		return
	}
	r.mu.RLock()
	backlog, ok := r.messageStore.(StickerStandardBacklog)
	r.mu.RUnlock()
	profileID := strings.TrimSpace(event.ProfileID)
	if !ok || profileID == "" {
		return
	}
	key := stickerStandardKey(r.effectiveConfigForEvent(event))
	sweepKey := profileID + "\x00" + key
	if _, running := r.stickerStandardSweeps.LoadOrStore(sweepKey, true); running {
		return
	}
	go func() {
		defer recoverGoroutinePanic("sticker_standard.go:sweep")
		defer r.stickerStandardSweeps.Delete(sweepKey)
		r.runStickerStandardSweep(event, backlog, profileID, key)
	}()
}

func (r *Runtime) runStickerStandardSweep(event MessageEvent, backlog StickerStandardBacklog, profileID, key string) {
	base := r.historyImageDescriptionBaseContext()
	skipped := map[string]bool{}
	judged, errorsInRow := 0, 0
	defer func() {
		if judged > 0 {
			log.Printf("diana sticker standard sweep profile=%s judged=%d skipped=%d", profileID, judged, len(skipped))
		}
	}()
	for base.Err() == nil {
		// 中途关了筛选或改了标准：这一份作废，新标准由下一次触发重新开始。
		if !r.stickerStandardEnabled(event) || stickerStandardKey(r.effectiveConfigForEvent(event)) != key {
			return
		}
		loadCtx, cancel := context.WithTimeout(base, 10*time.Second)
		batch, err := backlog.ListUnjudgedStickerAssets(loadCtx, profileID, key, stickerStandardSweepBatch+len(skipped))
		cancel()
		if err != nil {
			log.Printf("diana sticker standard sweep list failed: %v", err)
			return
		}
		var subject *StickerStandardSubject
		for index := range batch {
			if hash := strings.ToLower(batch[index].Hash); hash != "" && !skipped[hash] {
				subject = &batch[index]
				break
			}
		}
		if subject == nil {
			return
		}
		if !r.waitStickerStandardSweepIdle(base) {
			return
		}
		hash := strings.ToLower(subject.Hash)
		if _, running := r.stickerTagging.LoadOrStore(hash, true); running {
			// 检索那边正在标这张，标完就有判定了；这一轮先跳过。
			skipped[hash] = true
			continue
		}
		annotation, err := r.describeStickerImage(base, event, subject.Path, hash)
		switch {
		case err == nil:
			gist, tags, category := parseStickerAnnotation(annotation)
			r.saveStickerTags(hash, compactRecallImageDescription(gist), tags, category)
			judged++
			errorsInRow = 0
		case errors.Is(err, errVisionImageUnavailable):
			r.saveStickerStandardVerdict(event, hash, false, "图片文件已不在")
			judged++
		default:
			skipped[hash] = true
			errorsInRow++
		}
		r.stickerTagging.Delete(hash)
		if errorsInRow >= stickerStandardSweepMaxErrors {
			log.Printf("diana sticker standard sweep paused after %d errors: %v", errorsInRow, err)
			return
		}
		select {
		case <-base.Done():
			return
		case <-time.After(stickerStandardSweepPause):
		}
	}
}

// waitStickerStandardSweepIdle 等到前台没有回复在处理、识图队列空着、上游没在报不可用。
func (r *Runtime) waitStickerStandardSweepIdle(ctx context.Context) bool {
	for {
		if r.stickerStandardSweepIdle() {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(stickerStandardSweepIdlePoll):
		}
	}
}

func (r *Runtime) stickerStandardSweepIdle() bool {
	if r.activeCount() > 0 {
		return false
	}
	r.historyImageDescMu.Lock()
	defer r.historyImageDescMu.Unlock()
	return len(r.historyImageDescQueue) == 0 && r.historyImageDescRunning == nil && r.historyImageDescUrgentRunning == 0 &&
		r.historyImageDescFront == 0 && !time.Now().Before(r.historyImageDescOutageUntil)
}
