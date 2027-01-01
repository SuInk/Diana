// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	// 第 1 层（Claude Code 式轻量常驻实体索引）：每 10 分钟刷新一次，放进历史之前的稳定前缀，
	// 保证连续多轮对话 KV Cache 100% 命中，同时让模型一眼认出圈内核心人物、别名与黑话。
	memoryEntityIndexTTL           = 10 * time.Minute
	memoryEntityIndexMaxEntries    = 32
	memoryEntityIndexLineMaxRunes  = 120
	memoryEntityIndexMaxRunes      = 1800
	memoryEntityIndexFetchTimeout  = 800 * time.Millisecond
	memoryEntityIndexMinImportance = 0.55
	memoryEntityIndexPromptPrefix  = "<entity_index>\n圈内实体与术语索引（常驻目录，仅供自然认人/认梗，勿复述或提根据索引）。\n"

	// 第 2 层（本地毫秒级按词记忆线索）：随当前消息放进尾部 volatile，100% 不破坏前缀缓存，
	// 专治「柯蕾特 / piagent」这类训练数据撞名或沉在老记忆里的跨群人物/话题。
	memoryCueMaxEntries     = 4
	memoryCueLineMaxRunes   = 75
	memoryCueMaxRunes       = 420
	memoryCueFetchTimeout   = 800 * time.Millisecond
	memoryCueCandidateLimit = 80
	memoryCuePromptPrefix   = "<memory_cues>\n记忆线索（本地记忆命中，自然融入即可、勿说“根据记忆/记录”；需原文可查 chat_history）。\n"
)

type memoryEntityIndexCacheEntry struct {
	text      string
	sourceIDs []string
	expiresAt time.Time
}

// memoryEntityIndexCache 按会话/可见域缓存轻量常驻实体索引，零值可用。
type memoryEntityIndexCache struct {
	mu       sync.Mutex
	entries  map[string]memoryEntityIndexCacheEntry
	revision uint64
}

func (c *memoryEntityIndexCache) get(key string, now time.Time) (string, bool, uint64) {
	entry, ok, revision := c.lookup(key, now)
	return entry.text, ok, revision
}

func (c *memoryEntityIndexCache) lookup(key string, now time.Time) (memoryEntityIndexCacheEntry, bool, uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.entries[key]
	if !ok || now.After(entry.expiresAt) {
		return memoryEntityIndexCacheEntry{}, false, c.revision
	}
	return entry, true, c.revision
}

func (c *memoryEntityIndexCache) set(key, text string, now time.Time, revision uint64, sourceIDs ...string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if revision != c.revision {
		return // 查询期间发生过纠正，不能把查询到的旧版写回。
	}
	if c.entries == nil {
		c.entries = make(map[string]memoryEntityIndexCacheEntry)
	}
	if len(c.entries) >= 256 {
		for k, v := range c.entries {
			if now.After(v.expiresAt) {
				delete(c.entries, k)
			}
		}
	}
	c.entries[key] = memoryEntityIndexCacheEntry{
		text:      text,
		sourceIDs: sourceIDs,
		expiresAt: now.Add(memoryEntityIndexTTL),
	}
}

// 公共资料可能也出现在允许跨群召回的私聊索引中。仅在公共事实被替换、遗忘时失效，不因个人偏好、会话便签的频繁更新打断所有群的缓存。
func (c *memoryEntityIndexCache) invalidateChanged(items []StructuredMemoryItem) {
	for _, item := range items {
		if item.SubjectUserID != "" || item.Kind != MemoryKindFact {
			continue
		}
		if item.SupersedesID == "" && item.Status != MemoryStatusForgotten {
			continue
		}
		c.mu.Lock()
		c.revision++
		c.entries = nil
		c.mu.Unlock()
		return
	}
}

// 只用来源会话内的结构化消息号。跨群、跨平台的记忆可能有相同的消息号。
func memoryGroupSourceID(event MessageEvent, item StructuredMemoryItem) string {
	if event.Kind != EventKindGroup || event.GroupID == "" || item.SourceSession != sessionKey(event) ||
		(item.SourceGroupID != "" && item.SourceGroupID != event.GroupID) {
		return ""
	}
	id := strings.TrimSpace(item.SourceMessageID)
	if item.Kind == MemoryKindThread {
		// 会话便签用 thread: 加更新它的消息号，见 memory_runtime.go。
		id = strings.TrimPrefix(id, "thread:")
	}
	return id
}

type memoryIndexEntry struct {
	sourceID  string
	label     string
	aliases   []string
	summary   string
	score     float64
	updatedAt time.Time
}

// memoryEntityIndexContext 构造第 1 层轻量常驻实体索引（类似 Claude Code 的 MEMORY.md）：
// 聚合当前可见范围内的笔记本术语/人物与高重要度实体记忆，缓存 10 分钟稳定不变以保护前缀缓存。
func (r *Runtime) memoryEntityIndexContext(ctx context.Context, event MessageEvent) string {
	text, _ := r.memoryEntityIndexWithSources(ctx, event)
	return text
}

func (r *Runtime) memoryEntityIndexWithSources(ctx context.Context, event MessageEvent) (string, []string) {
	r.mu.RLock()
	memStore := r.structuredMemory
	r.mu.RUnlock()
	notebook := r.notebookStore()
	if memStore == nil && notebook == nil {
		return "", nil
	}
	cfg := r.effectiveConfigForEvent(event)
	now := time.Now()
	if r.now != nil {
		now = r.now()
	}
	crossGroup := boolValue(cfg.CrossGroupMemoryEnabled, false)
	selfNames := memoryCueSelfNames(cfg.Name, cfg.GroupTriggers...)
	// 群聊的常驻索引不按发言者切换，确保群内换人说话时前缀缓存完全稳定；
	// 私聊只有单人说话，按发言者缓存并遵守其跨群可见范围。
	cacheKey := strings.Join([]string{
		strings.TrimSpace(event.ProfileID),
		sessionKey(event),
		fmt.Sprintf("cg=%t", crossGroup),
	}, "\x00")
	if event.Kind == EventKindPrivate {
		cacheKey += "\x00u=" + strings.TrimSpace(event.UserID)
	}
	cached, ok, revision := r.memoryEntityIndex.lookup(cacheKey, now)
	if ok {
		return cached.text, cached.sourceIDs
	}

	loadCtx, cancel := context.WithTimeout(ctx, memoryEntityIndexFetchTimeout)
	defer cancel()

	var entries []memoryIndexEntry
	seen := map[string]bool{}

	// 1. 笔记本词条（黑话、术语、群内人物梗）。
	if notebook != nil {
		scopes := notebookScopeKeys(event)
		if len(scopes) > 0 {
			nbItems, err := notebook.ListNotebookEntries(loadCtx, NotebookQuery{
				ScopeKeys:   scopes,
				Limit:       24,
				Now:         now,
				SharedTerms: true,
			})
			if err == nil {
				for _, item := range nbItems {
					if item.Kind != "" && item.Kind != NotebookKindTerm && item.Kind != NotebookKindFact {
						continue
					}
					if noisyAutoSlangEntry(item) {
						continue
					}
					label := strings.TrimSpace(item.Term)
					meaning := strings.TrimSpace(item.Meaning)
					if label == "" || meaning == "" {
						continue
					}
					if namesSelf(selfNames, label, item.Aliases...) {
						item = asSelfNameEntry(item)
						meaning = item.Meaning
					}
					norm := NormalizeNotebookTitle(label)
					if norm == "" || seen[norm] {
						continue
					}
					seen[norm] = true
					score := 1.0 + float64(min(item.UsageCount, 20))*0.05
					entries = append(entries, memoryIndexEntry{
						label:     label,
						aliases:   item.Aliases,
						summary:   meaning,
						score:     score,
						updatedAt: item.UpdatedAt,
					})
				}
			}
		}
	}

	// 2. 高重要度、带明确 Entity 的公共事实，不含敏感与私密主体。对话摘要不收：实体名多是
	// 「本群」或一串人名，正文是上千字的流水，截出来的开头认不了人也认不了梗。
	if memStore != nil {
		query := StructuredMemoryQuery{
			Session:       sessionKey(event),
			GroupID:       event.GroupID,
			Now:           now,
			MaxCandidates: 60,
			Kinds:         []MemoryKind{MemoryKindFact},
		}
		if event.Kind == EventKindGroup {
			// 群聊常驻前缀只收本群公共记忆，避免因跨群成员可见性差异破坏群内前缀缓存；
			// 跨群细节由每轮按词触发的第 2 层记忆线索（volatile）精准兜底。
			query.CurrentSessionOnly = true
		} else if crossGroup {
			view := r.crossGroupVisibility(loadCtx, event)
			query.CrossGroup = true
			query.CrossGroupRestricted = view.restricted
			query.CrossGroupSessions = view.sessions
			query.GroupSessionPrefix = groupHistorySessionPrefix(event)
		}
		if memItems, err := memStore.ListStructuredMemories(loadCtx, query); err == nil {
			for _, item := range memItems {
				if item.Sensitive || strings.TrimSpace(item.SubjectUserID) != "" {
					continue
				}
				if item.Importance < memoryEntityIndexMinImportance {
					continue
				}
				label := strings.TrimSpace(item.Entity)
				if label == "" || len([]rune(label)) < 2 || len([]rune(label)) > 24 || namesSelf(selfNames, label) {
					continue
				}
				content := strings.TrimSpace(item.Content)
				if content == "" {
					continue
				}
				norm := NormalizeNotebookTitle(label)
				if norm == "" || seen[norm] {
					continue
				}
				seen[norm] = true
				entries = append(entries, memoryIndexEntry{
					label:     label,
					summary:   content,
					sourceID:  memoryGroupSourceID(event, item),
					score:     item.Importance + item.Confidence*0.2,
					updatedAt: item.UpdatedAt,
				})
			}
		}
	}

	if len(entries) == 0 {
		r.memoryEntityIndex.set(cacheKey, "", now, revision)
		return "", nil
	}
	sort.SliceStable(entries, func(i, j int) bool {
		if entries[i].score != entries[j].score {
			return entries[i].score > entries[j].score
		}
		return entries[i].updatedAt.After(entries[j].updatedAt)
	})

	var sourceIDs []string
	var builder strings.Builder
	builder.WriteString(memoryEntityIndexPromptPrefix)
	usedRunes := len([]rune(memoryEntityIndexPromptPrefix))
	written := 0
	for _, entry := range entries {
		if written >= memoryEntityIndexMaxEntries {
			break
		}
		head := entry.label
		if len(entry.aliases) > 0 {
			aliasLimit := min(len(entry.aliases), 2)
			head += "（" + strings.Join(entry.aliases[:aliasLimit], "/") + "）"
		}
		line := "- " + head + "：" + entityIndexSummary(entry.summary) + "\n"
		lineRunes := len([]rune(line))
		if written > 0 && usedRunes+lineRunes > memoryEntityIndexMaxRunes {
			break
		}
		builder.WriteString(line)
		if entry.sourceID != "" {
			sourceIDs = append(sourceIDs, entry.sourceID)
		}
		usedRunes += lineRunes
		written++
	}
	result := ""
	if written > 0 {
		result = strings.TrimSpace(builder.String()) + "\n</entity_index>"
	}
	r.memoryEntityIndex.set(cacheKey, result, now, revision, sourceIDs...)
	return result, sourceIDs
}

// entityIndexSummary 取一条资料放得下的完整句子，不从半句中间切断：2026-12-24 查生产，
// 每条固定切 40 字时 197 条里有 98 条断在半句，有的只差两三个字。第一句就放不下时才在
// 逗号处断开并加省略号。
func entityIndexSummary(raw string) string {
	text := strings.Join(strings.Fields(raw), " ")
	runes := []rune(text)
	if len(runes) <= memoryEntityIndexLineMaxRunes {
		return text
	}
	head := string(runes[:memoryEntityIndexLineMaxRunes])
	if end := strings.LastIndexAny(head, "。！？；"); end > 0 {
		_, size := utf8.DecodeRuneInString(head[end:])
		return strings.TrimSuffix(head[:end+size], "；")
	}
	if end := strings.LastIndexAny(head, "，,"); end > 0 {
		head = head[:end]
	}
	return strings.TrimSpace(head) + "…"
}

// memoryCueContext 构造第 2 层本地毫秒级按词记忆线索（放在 volatile 尾部，100% 不破坏前缀缓存）：
// 用当前消息关键词扫本地 structuredMemory（含跨群 fact / summary / thread），只输出真正强命中的
// 1~4 行极短线索；日常无命中闲聊返回空串，零 token 开销。
func (r *Runtime) memoryCueContext(ctx context.Context, event MessageEvent, queryText string) string {
	text, _ := r.memoryCueContextWithSources(ctx, event, queryText)
	return text
}

func (r *Runtime) memoryCueContextWithSources(ctx context.Context, event MessageEvent, queryText string) (string, []string) {
	r.mu.RLock()
	store := r.structuredMemory
	r.mu.RUnlock()
	if store == nil {
		return "", nil
	}
	queryText = strings.TrimSpace(memoryRetrievalText(event, queryText))
	if queryText == "" {
		return "", nil
	}
	cfg := r.effectiveConfigForEvent(event)
	terms := memoryCueDistinctTerms(queryText, cfg.Name, cfg.GroupTriggers...)
	if len(terms) == 0 {
		return "", nil
	}
	selfNames := memoryCueSelfNames(cfg.Name, cfg.GroupTriggers...)
	loadCtx, cancel := context.WithTimeout(ctx, memoryCueFetchTimeout)
	defer cancel()

	query := r.memoryQueryForEvent(loadCtx, event, queryText, memoryCueCandidateLimit)
	// 记忆线索专门放开 MemoryKindThread：群里当天刚查证完的人物/梗（如「柯蕾特即唐飞虎」）
	// 往往先落在 thread 便签里，还没等到归档成 fact/summary。
	query.ExcludeKinds = nil
	query.IncludeCrossGroupThread = true
	query.SearchTerms = terms

	items, err := store.ListStructuredMemories(loadCtx, query)
	if err != nil {
		return "", nil
	}
	if query.CrossGroup || len(query.CrossPlatformProfiles) > 0 {
		sharedQuery := query
		sharedQuery.SharedPublicOnly = true
		sharedQuery.MaxCandidates = sharedPublicMemoryLoadLimit
		if shared, sharedErr := store.ListStructuredMemories(loadCtx, sharedQuery); sharedErr == nil && len(shared) > 0 {
			items = mergeRetrievedMemoryCandidates(items, shared)
		}
	}
	if len(items) == 0 {
		return "", nil
	}

	analysis := analyzeStructuredMemoryQuery(queryText)
	currentSession := sessionKey(event)
	loc := profileLocation(event.ProfileID)
	type scoredCue struct {
		item  StructuredMemoryItem
		score float64
		hit   string
	}
	var matched []scoredCue
	for _, item := range items {
		if item.Sensitive {
			continue
		}
		// 当前会话自己的 thread 已经由 sessionThread 段落单独注入，线索里跳过防重复；
		// 其他群的 thread 正常参与跨群线索命中。
		if item.Kind == MemoryKindThread && item.ScopeKey == currentSession {
			continue
		}
		lexical, _, exactField := structuredMemoryLexicalScore(item, analysis, nil, len(items))
		exactMatched := memoryCueExactFieldValue(item, exactField)
		if selfNames[strings.ToLower(exactMatched)] {
			// 有人 @ 机器人时查询文本里总带着它自己的名字，实体是「Diana」的记忆就每轮
			// 精确命中：12-05 生产「Diana（12-05）：ennui 询问一份 AI 基础设施产品简历」
			// 几乎每轮都出现在线索里，和当前在聊的毫无关系。自己的名字不算命中。
			exactMatched = ""
		}
		directHit := memoryCueDirectTermHit(item, terms)
		// 必须命中经过停用词与弱虚词过滤后的实词（directHit）或有效实体（exactMatched），
		// 避免未过滤停用词经 lexical 评分把无关旧摘要误拉进记忆线索；lexical 仅作排序加权。
		if exactMatched == "" && directHit == "" {
			continue
		}
		score := lexical + item.Importance*0.15
		if exactMatched != "" {
			score += 0.4
		}
		if directHit != "" {
			score += 0.35
		}
		if item.Kind == MemoryKindFact || item.Kind == MemoryKindSummary {
			score += 0.08
		}
		matched = append(matched, scoredCue{
			item:  item,
			score: score,
			hit:   firstNonEmpty(directHit, exactMatched, strings.TrimSpace(item.Entity), strings.TrimSpace(item.Topic)),
		})
	}
	if len(matched) == 0 {
		return "", nil
	}
	sort.SliceStable(matched, func(i, j int) bool {
		if matched[i].score != matched[j].score {
			return matched[i].score > matched[j].score
		}
		return matched[i].item.SourceEventTime.After(matched[j].item.SourceEventTime)
	})

	// 先去掉重复摘要，再分配名额，避免相同内容占掉其他群的份额。
	seenContent := map[string]bool{}
	unique := matched[:0]
	for _, m := range matched {
		summary := TruncateNotebookText(strings.TrimSpace(m.item.Content), memoryCueLineMaxRunes)
		if summary == "" || seenContent[summary] {
			continue
		}
		seenContent[summary] = true
		m.item.Content = summary
		unique = append(unique, m)
	}
	matched = unique
	if query.CrossGroup && event.Kind == EventKindGroup {
		local, other := splitGroupResults(matched, func(c scoredCue) bool {
			return c.item.SourceGroupID != "" && c.item.SourceGroupID != event.GroupID
		})
		matched = mixGroupResults(local, other, 0, memoryCueMaxEntries)
	}
	var sourceIDs []string
	var builder strings.Builder
	builder.WriteString(memoryCuePromptPrefix)
	usedRunes := len([]rune(memoryCuePromptPrefix))
	written := 0
	for _, m := range matched {
		if written >= memoryCueMaxEntries {
			break
		}
		summary := m.item.Content
		label := strings.TrimSpace(m.hit)
		if label == "" {
			label = firstNonEmpty(strings.TrimSpace(m.item.Entity), strings.TrimSpace(m.item.Topic), strings.TrimSpace(m.item.SubjectName))
		}
		var meta []string
		if origin := sharedMemoryOrigin(m.item, event.ContextNamespace); origin != "" {
			meta = append(meta, origin)
		}
		switch m.item.SourceType {
		case MemorySourceInferred:
			meta = append(meta, "推断，未确认")
		case MemorySourceSummary:
			meta = append(meta, "对话摘要")
		}
		if m.item.SourceGroupID != "" && m.item.SourceGroupID != event.GroupID {
			if boolValue(cfg.CrossGroupMemoryEnabled, false) {
				meta = append(meta, "其他群")
			}
		}
		if !m.item.SourceEventTime.IsZero() {
			meta = append(meta, m.item.SourceEventTime.In(loc).Format("01-02"))
		}
		head := label
		if len(meta) > 0 {
			if head != "" {
				head += "（" + strings.Join(meta, "，") + "）"
			} else {
				head = strings.Join(meta, "，")
			}
		}
		var line string
		if head != "" {
			line = "- " + head + "：" + summary + "\n"
		} else {
			line = "- " + summary + "\n"
		}
		lineRunes := len([]rune(line))
		if written > 0 && usedRunes+lineRunes > memoryCueMaxRunes {
			break
		}
		builder.WriteString(line)
		if id := memoryGroupSourceID(event, m.item); id != "" {
			sourceIDs = append(sourceIDs, id)
		}
		usedRunes += lineRunes
		written++
	}
	if written == 0 {
		return "", nil
	}
	return strings.TrimSpace(builder.String()) + "\n</memory_cues>", sourceIDs
}

// memoryCueDistinctTerms 从当前消息里提取适合触发本地记忆线索的实词（过滤单字、短 ASCII 碎片、
// 机器人自身称呼、泛问词与纯符号），避免「NA↓SA↑」拆出「na」撞上「Diana」这类噪声误命中。
func memoryCueDistinctTerms(text string, botName string, botAliases ...string) []string {
	rawTerms := structuredMemorySearchTerms(text, 24)
	if len(rawTerms) == 0 {
		return nil
	}
	ignoredNames := memoryCueSelfNames(botName, botAliases...)
	seen := map[string]bool{}
	var out []string
	for _, raw := range rawTerms {
		term := strings.ToLower(strings.TrimSpace(raw))
		if term == "" || seen[term] || ignoredNames[term] || isMemoryCueStopTerm(term) {
			continue
		}
		runes := []rune(term)
		hasCJK := false
		for _, r := range runes {
			if unicode.Is(unicode.Han, r) || unicode.Is(unicode.Hiragana, r) || unicode.Is(unicode.Katakana, r) {
				hasCJK = true
				break
			}
		}
		if hasCJK && (len(runes) < 2 || isWeakMemoryCueFragment(runes)) {
			continue
		}
		// 非 CJK（纯拉丁/数字）词要求至少 3 字符，防止 2 字母碎片（如 na / in / go）子串误撞词根或机器人名。
		if !hasCJK && len(runes) < 3 {
			continue
		}
		seen[term] = true
		out = append(out, term)
		if len(out) >= 16 {
			break
		}
	}
	return out
}

// memoryCueSelfNames 是机器人自己的名字和唤醒别名（小写），它们不算记忆线索的命中词。
func memoryCueSelfNames(botName string, botAliases ...string) map[string]bool {
	names := map[string]bool{}
	for _, name := range append([]string{botName}, botAliases...) {
		if name = strings.ToLower(strings.TrimSpace(name)); name != "" {
			names[name] = true
		}
	}
	return names
}

// namesSelf 报告一个词条名或它的别名是不是机器人自己的名字/唤醒别名。
//
// 群友用唤醒词喊机器人（「嘉然来个图」），黑话学习就把这个词当圈内梗查证入库：
// 12-15 生产笔记本里「嘉然：虚拟偶像嘉然（A-SOUL成员）的名字，常被当作网络梗
// 直接称呼」常驻在实体索引里、每轮又作为笔记命中贴在最后消息前，盖过了人设里
// 「嘉然就是你」，模型把对自己的称呼读成了要画的对象。这类词条先说可能是在叫
// 机器人，原来的解释退到后面当另一种可能，见 asSelfNameEntry。
func namesSelf(self map[string]bool, term string, aliases ...string) bool {
	for _, name := range append([]string{term}, aliases...) {
		if self[strings.ToLower(strings.TrimSpace(name))] {
			return true
		}
	}
	return false
}

// selfNameMeaning 是指向机器人自己的词条给模型看的首要解释。
const selfNameMeaning = "可能是在叫你（这是你的名字）"

// asSelfNameEntry 把指向机器人自己的笔记改写成先说「可能是在叫你」：同名的人或
// 角色也确实存在，原解释保留在后面，由模型按语境判断。别名和例句去掉，它们是
// 按第三方梗学来的。
func asSelfNameEntry(entry NotebookEntry) NotebookEntry {
	entry.Kind = NotebookKindTerm
	if original := strings.TrimSpace(entry.Meaning); original != "" {
		entry.Meaning = selfNameMeaning + "；也可能指：" + original
	} else {
		entry.Meaning = selfNameMeaning
	}
	entry.Example = ""
	entry.Aliases = nil
	return entry
}

// 二字片段过滤首尾带虚词的组合。三字片段只在去掉一端的虚词后剩下停用词时过滤，
// 避免「喜欢的」绕过「喜欢」的过滤命中无关正文，同时保留「不倒翁」等实词。
func isWeakMemoryCueFragment(runes []rune) bool {
	const weakChars = "的了吗呢吧啊呀哦嘛着过把被给在是有不就都也很太真这那谁哪怎么啥啦哈嗯额"
	switch len(runes) {
	case 2:
		return strings.ContainsRune(weakChars, runes[0]) || strings.ContainsRune(weakChars, runes[1])
	case 3:
		return strings.ContainsRune(weakChars, runes[0]) && isMemoryCueStopTerm(string(runes[1:])) ||
			strings.ContainsRune(weakChars, runes[2]) && isMemoryCueStopTerm(string(runes[:2]))
	default:
		return false
	}
}

func isMemoryCueStopTerm(term string) bool {
	switch term {
	case "什么", "是谁", "怎么", "为什么", "意思", "一下", "一个", "这个", "那个", "这些", "那些",
		"不是", "不能", "不会", "不要", "不用", "不想", "不到", "不了", "不错", "不好", "不对", "不行",
		"可以", "没有", "知道", "告诉", "现在", "今天", "明天", "昨天", "刚才", "刚刚", "以前", "以后", "每天", "正在", "马上",
		"哈哈", "哈哈哈", "你好", "在吗", "谢谢", "好的", "真的", "感觉", "觉得", "认为", "希望", "喜欢",
		"有点", "一点", "一些", "就是", "还是", "也是", "都是", "只是", "或者", "如果", "因为", "所以", "但是", "虽然", "不过",
		"还有", "而是", "然后", "而且", "并且", "只要", "只有", "不管", "无论", "其实", "好像", "估计", "确实", "肯定", "居然", "竟然",
		"这么", "那么", "应该", "可能", "一直", "已经", "自己", "别人", "大家", "我们", "你们", "他们", "她们", "这里", "那里", "哪里", "怎样", "多少", "几个",
		"非常", "特别", "比较", "一般", "主要", "直接", "基本", "完全", "需要", "使用", "进行", "出现", "开始", "结束", "继续", "支持", "提供", "显示", "看到",
		"东西", "问题", "时候", "地方", "办法", "情况", "结果", "网站", "网页", "链接", "消息", "内容", "时间", "功能", "系统", "软件", "工具", "模型", "回复", "聊天",
		// 让机器人干活的动作词不是话题：12-05 生产有人 @ 一句「生图」，线索里注入了
		// 主题带「生图」的另一个群的旧摘要（蟹堡王换图），就放在当前消息前面。
		"生图", "画图", "作图", "出图", "改图", "修图", "识图", "搜图", "找图", "发图", "截图", "画画", "生成", "翻译", "总结", "搜索", "查查",
		"什么意思", "what", "who", "how", "why", "the", "is", "are", "you", "for", "and", "not", "can", "all", "this", "that", "with", "from":
		return true
	default:
		return false
	}
}

// memoryCueExactFieldValue 把 structuredMemoryLexicalScore 返回的字段名（「实体」「主题」「人物」）
// 还原为实际命中的字段值，并过滤停用词和弱片段，避免字段名本身泄漏为标签或短泛词误命中。
func memoryCueExactFieldValue(item StructuredMemoryItem, exactField string) string {
	var raw string
	switch exactField {
	case "实体":
		raw = item.Entity
	case "主题":
		raw = item.Topic
	case "人物":
		raw = item.SubjectName
	default:
		return ""
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	lower := strings.ToLower(trimmed)
	if isMemoryCueStopTerm(lower) {
		return ""
	}
	runes := []rune(lower)
	if len(runes) < 2 || isWeakMemoryCueFragment(runes) {
		return ""
	}
	return trimmed
}

func isASCIIAlphaNumByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
}

func containsMemoryCueTerm(haystack, term string) bool {
	if term == "" {
		return false
	}
	asciiOnly := true
	for i := 0; i < len(term); i++ {
		if term[i] >= 0x80 {
			asciiOnly = false
			break
		}
	}
	if !asciiOnly {
		return strings.Contains(haystack, term)
	}
	// 纯 ASCII 词要求词边界匹配，避免 "cat" 误撞 "application" 或 "na" 误撞 "diana"。
	offset := 0
	for {
		idx := strings.Index(haystack[offset:], term)
		if idx < 0 {
			return false
		}
		pos := offset + idx
		end := pos + len(term)
		leftOK := pos == 0 || !isASCIIAlphaNumByte(haystack[pos-1])
		rightOK := end == len(haystack) || !isASCIIAlphaNumByte(haystack[end])
		if leftOK && rightOK {
			return true
		}
		offset = pos + 1
	}
}

func isMemoryCueContentTerm(term string) bool {
	runes := []rune(term)
	for _, r := range runes {
		if unicode.Is(unicode.Han, r) || unicode.Is(unicode.Hiragana, r) || unicode.Is(unicode.Katakana, r) {
			// 长正文里只用 3 字及以上的 CJK 实词直接命中，防止普通 2 字词在旧摘要里偶然撞车；
			// 2 字专有实体/人名走上方 Entity/Topic/SubjectName 精确匹配。
			return len(runes) >= 3
		}
	}
	return len(runes) >= 3
}

// memoryCueDirectTermHit 检查候选记忆的实体/主题/人物或正文是否直接包含某个高辨识度检索词。
func memoryCueDirectTermHit(item StructuredMemoryItem, terms []string) string {
	metaHaystack := strings.ToLower(strings.Join([]string{
		item.Entity,
		item.Topic,
		item.SubjectName,
	}, "\n"))
	contentHaystack := strings.ToLower(item.Content)
	best := ""
	for _, term := range terms {
		if len([]rune(term)) < 2 {
			continue
		}
		matched := containsMemoryCueTerm(metaHaystack, term)
		if !matched && isMemoryCueContentTerm(term) {
			matched = containsMemoryCueTerm(contentHaystack, term)
		}
		if matched && len([]rune(term)) > len([]rune(best)) {
			best = term
		}
	}
	return best
}
