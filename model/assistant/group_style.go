// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/SuInk/diana/model/llm"
)

// 风格学习：让模型读这个群最近的聊天，写一小段「这个群怎么说话」，回复时带上。
//
// 以前的表达学习按整句计数，取次数最多的几句当风格参考。排在前面的永远是「确实」
// 「可以」「是的」这种哪个群都说的话，还混着 QQ 表情转义、「[视频]」和「#diana」命令；
// 真正有这个群特色的梗和腔调反而排不上。风格不是一张词频表，是「这些词什么意思、
// 什么时候说、大家怎么互相调侃」，这得让模型读了才写得出来。
//
// 一个群大约一天学一次，走后台模型，不在回复的关键路径上。学到的一段存下来，群
// 管理页上能看、能改；手动改过的不再被自动覆盖，直到主人点「重新学习」。某个群不想
// 要这段，可以在那里单独关掉：不学、不带进回复，写好的笔记留着，打开就接着用。

const (
	// groupStyleRefreshAfter 是自动重学的间隔：梗和腔调一天变不了多少。
	groupStyleRefreshAfter = 24 * time.Hour
	// groupStyleCheckEvery 是同一个群两次「要不要学」的检查间隔，挡住每条消息都去查库。
	groupStyleCheckEvery = 30 * time.Minute
	// groupStyleMinMessages 是学一次至少要的群友消息数：太少写出来的只是几句话的印象。
	groupStyleMinMessages = 60
	// groupStyleSampleLimit 是一次最多读多少条最近消息。
	groupStyleSampleLimit = 300
	// groupStyleLineMaxRunes 是单条消息进学习材料时的长度上限：长消息是内容不是腔调。
	groupStyleLineMaxRunes = 120
	// GroupStyleMaxRunes 是风格笔记的长度上限，学到的和手动写的都按它截。
	// 留出容纳几条脱敏短句范例的空间，避免只剩抽象总结。
	GroupStyleMaxRunes = 560
	// groupStyleCacheFor 是回复时读风格笔记的缓存时间：每轮都查库不值得。
	groupStyleCacheFor = 10 * time.Minute
)

// GroupStyle 是一个群的风格笔记。
type GroupStyle struct {
	ProfileID string `json:"profile_id"`
	GroupID   string `json:"group_id"`
	Text      string `json:"text"`
	// Manual 表示主人手动改过：自动学习不再覆盖它。
	Manual bool `json:"manual"`
	// Disabled 表示这个群单独关掉了风格：不自动学，也不带进回复。笔记本身留着。
	Disabled bool `json:"disabled"`
	// SampleCount 是最近一次自动学习读了多少条群友消息。
	SampleCount int       `json:"sample_count,omitempty"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// GroupStyleStore 是风格笔记的持久化界面。
type GroupStyleStore interface {
	GroupStyle(ctx context.Context, profileID, groupID string) (GroupStyle, bool, error)
	// GroupStyles 列出这台机器人的所有风格记录（含整体风格那一行），归纳整体风格时用。
	GroupStyles(ctx context.Context, profileID string) ([]GroupStyle, error)
	SaveGroupStyle(ctx context.Context, style GroupStyle) error
	DeleteGroupStyle(ctx context.Context, profileID, groupID string) error
}

// ErrGroupStyleNotEnoughMessages 表示这个群最近的群友消息太少，学不出东西。
var ErrGroupStyleNotEnoughMessages = errors.New("这个群最近的群友消息还不够多，攒一攒再学")

// ErrGroupStyleBusy 表示这个群正在学习风格。
var ErrGroupStyleBusy = errors.New("这个群正在学习风格，稍等一下")

type groupStyleCacheEntry struct {
	style    GroupStyle
	found    bool
	loadedAt time.Time
}

// groupStyleState 是风格学习的进程内状态：检查节流、正在学的群、回复时的缓存。
type groupStyleState struct {
	mu      sync.Mutex
	store   GroupStyleStore
	checked map[string]time.Time
	running map[string]bool
	cache   map[string]groupStyleCacheEntry
	// learning 跟踪 observeGroupStyle 起的后台学习协程，测试靠它等学完再断言、不把协程漏到下一个用例。
	learning sync.WaitGroup
}

// SetGroupStyleStore 注入风格笔记存储。
func (r *Runtime) SetGroupStyleStore(store GroupStyleStore) {
	r.groupStyles.mu.Lock()
	defer r.groupStyles.mu.Unlock()
	r.groupStyles.store = store
	r.groupStyles.cache = nil
}

func (r *Runtime) groupStyleStore() GroupStyleStore {
	if r == nil {
		return nil
	}
	r.groupStyles.mu.Lock()
	defer r.groupStyles.mu.Unlock()
	return r.groupStyles.store
}

func groupStyleScopeKey(profileID, groupID string) string {
	return strings.TrimSpace(profileID) + "|" + strings.TrimSpace(groupID)
}

// observeGroupStyle 在群消息进来时判断要不要学一次。只做本地检查，真正去学走后台。
func (r *Runtime) observeGroupStyle(event MessageEvent) {
	if event.Kind != EventKindGroup || strings.TrimSpace(event.GroupID) == "" {
		return
	}
	store := r.groupStyleStore()
	if store == nil {
		return
	}
	cfg := r.effectiveConfigForEvent(event)
	if !boolValue(cfg.ExpressionLearningEnabled, false) {
		return
	}
	if assistantHistoryEvent(event, firstNonEmpty(strings.TrimSpace(cfg.BotAccount), strings.TrimSpace(event.SelfID))) {
		return
	}
	scope := groupStyleScopeKey(event.ProfileID, event.GroupID)
	now := time.Now()
	r.groupStyles.mu.Lock()
	if r.groupStyles.checked == nil {
		r.groupStyles.checked = map[string]time.Time{}
	}
	if last, ok := r.groupStyles.checked[scope]; ok && now.Sub(last) < groupStyleCheckEvery {
		r.groupStyles.mu.Unlock()
		return
	}
	r.groupStyles.checked[scope] = now
	r.groupStyles.mu.Unlock()
	r.groupStyles.learning.Add(1)
	go func() {
		defer r.groupStyles.learning.Done()
		defer recoverGoroutinePanic("group_style.observe")
		// 不设总期限：这里只有本地库读写和一次模型请求，后者有统一的单次上限。
		ctx := context.Background()
		style, found, err := store.GroupStyle(ctx, event.ProfileID, event.GroupID)
		if err != nil {
			log.Printf("diana group style load failed: %v", err)
			return
		}
		if !found || !style.Disabled && !style.Manual && now.Sub(style.UpdatedAt) >= groupStyleRefreshAfter {
			if _, err := r.learnGroupStyle(ctx, event); err != nil && !errors.Is(err, ErrGroupStyleNotEnoughMessages) && !errors.Is(err, ErrGroupStyleBusy) {
				log.Printf("diana group style learn failed: %v", err)
			}
		}
		// 本群学完（或不用学）再看整体风格要不要重新归纳，见 global_style.go。
		r.refreshGlobalStyle(ctx, event.ProfileID, now)
	}()
}

// learnGroupStyle 读这个群最近的群友消息，让模型写一段风格笔记并存下来。
func (r *Runtime) learnGroupStyle(ctx context.Context, event MessageEvent) (GroupStyle, error) {
	store := r.groupStyleStore()
	if store == nil {
		return GroupStyle{}, errors.New("风格学习的存储没有配置")
	}
	scope := groupStyleScopeKey(event.ProfileID, event.GroupID)
	r.groupStyles.mu.Lock()
	if r.groupStyles.running == nil {
		r.groupStyles.running = map[string]bool{}
	}
	if r.groupStyles.running[scope] {
		r.groupStyles.mu.Unlock()
		return GroupStyle{}, ErrGroupStyleBusy
	}
	r.groupStyles.running[scope] = true
	r.groupStyles.mu.Unlock()
	defer func() {
		r.groupStyles.mu.Lock()
		delete(r.groupStyles.running, scope)
		r.groupStyles.mu.Unlock()
	}()

	cfg := r.effectiveConfigForEvent(event)
	lines := groupStyleSampleLines(r.recentGroupMessages(ctx, event), firstNonEmpty(strings.TrimSpace(cfg.BotAccount), strings.TrimSpace(event.SelfID)), r.otherBotFilter(event, cfg))
	if len(lines) < groupStyleMinMessages {
		return GroupStyle{}, ErrGroupStyleNotEnoughMessages
	}
	ctx = withLLMUsagePurpose(withLLMUsageContext(ctx, event), PurposeGroupStyle)
	system := cfg.prompt(promptGroupStyleLearnSpec)
	if filter := styleFilterLearnPrompt(cfg); filter != "" {
		system += "\n\n" + filter
	}
	messages := []llm.Message{
		{Role: llm.RoleSystem, Content: system},
		{Role: llm.RoleUser, Content: fmt.Sprintf("下面是这个群最近的 %d 条群友消息，按时间先后，发言人用字母代替：\n%s", len(lines), strings.Join(lines, "\n"))},
	}
	raw, err := r.runLLMRouterProvider(ctx, func(client LLMProvider) (string, error) {
		resp, err := client.Generate(ctx, llm.GenerateRequest{Messages: messages})
		if err != nil {
			return "", err
		}
		return resp.Text, nil
	})
	if err != nil {
		return GroupStyle{}, err
	}
	text := cleanGroupStyleText(raw)
	if text == "" {
		return GroupStyle{}, errors.New("模型没有写出风格笔记")
	}
	style := GroupStyle{ProfileID: event.ProfileID, GroupID: event.GroupID, Text: text, SampleCount: len(lines), UpdatedAt: time.Now()}
	// 关掉的群也能手动点「重新学习」，学完仍然是关着的。
	if previous, found, err := store.GroupStyle(ctx, event.ProfileID, event.GroupID); err == nil && found {
		style.Disabled = previous.Disabled
	}
	if err := store.SaveGroupStyle(ctx, style); err != nil {
		return GroupStyle{}, err
	}
	r.rememberGroupStyle(style, true)
	return style, nil
}

// recentGroupMessages 取这个群最近的消息：先查消息存储，存储没配时退回内存里的历史。
// 从控制台发起时事件上没有会话命名空间，先按机器人 ID 命名空间查，查不到再按旧键查。
func (r *Runtime) recentGroupMessages(ctx context.Context, event MessageEvent) []MessageEvent {
	r.mu.RLock()
	store := r.messageStore
	memory := append([]MessageEvent(nil), r.history[sessionKey(event)]...)
	r.mu.RUnlock()
	if store == nil {
		return memory
	}
	sessions := []string{sessionKey(event)}
	if strings.TrimSpace(event.ContextNamespace) == "" && strings.TrimSpace(event.ProfileID) != "" {
		namespaced := event
		namespaced.ContextNamespace = event.ProfileID
		sessions = append([]string{sessionKey(namespaced)}, sessions...)
	}
	for _, session := range sessions {
		events, err := store.ListRecentMessageEvents(ctx, session, groupStyleSampleLimit)
		if err == nil && len(events) > 0 {
			return events
		}
	}
	return memory
}

// groupStyleSampleLines 把群友消息整理成学习材料：去掉机器人自己的话、群里别的机器人和没有文字的消息，
// 发言人换成字母——模型要学的是这个群怎么说话，不是谁是谁。
func groupStyleSampleLines(events []MessageEvent, botID string, isOtherBot func(MessageEvent) bool) []string {
	aliases := map[string]string{}
	lines := make([]string, 0, len(events))
	for _, event := range events {
		if assistantHistoryEvent(event, botID) || event.crossGroupContext || isOtherBot != nil && isOtherBot(event) {
			continue
		}
		text := strings.Join(strings.Fields(strings.TrimSpace(historyPlainText(event))), " ")
		if text == "" {
			continue
		}
		if runes := []rune(text); len(runes) > groupStyleLineMaxRunes {
			text = string(runes[:groupStyleLineMaxRunes]) + "…"
		}
		alias, ok := aliases[event.UserID]
		if !ok {
			alias = groupStyleAlias(len(aliases))
			aliases[event.UserID] = alias
		}
		lines = append(lines, alias+"："+text)
	}
	return lines
}

func groupStyleAlias(index int) string {
	const letters = "ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	if index < len(letters) {
		return string(letters[index])
	}
	return fmt.Sprintf("%c%d", letters[index%len(letters)], index/len(letters))
}

// cleanGroupStyleText 收拾模型写的风格笔记：去掉代码围栏和首尾空白，按上限截断。
func cleanGroupStyleText(raw string) string {
	text := strings.TrimSpace(raw)
	text = strings.TrimPrefix(text, "```markdown")
	text = strings.TrimPrefix(text, "```")
	text = strings.TrimSuffix(text, "```")
	text = strings.TrimSpace(text)
	if runes := []rune(text); len(runes) > GroupStyleMaxRunes {
		text = string(runes[:GroupStyleMaxRunes])
	}
	return text
}

func (r *Runtime) rememberGroupStyle(style GroupStyle, found bool) {
	r.groupStyles.mu.Lock()
	defer r.groupStyles.mu.Unlock()
	if r.groupStyles.cache == nil {
		r.groupStyles.cache = map[string]groupStyleCacheEntry{}
	}
	r.groupStyles.cache[groupStyleScopeKey(style.ProfileID, style.GroupID)] = groupStyleCacheEntry{style: style, found: found, loadedAt: time.Now()}
}

// cachedGroupStyle 取回复时要用的风格笔记。缓存过期才查库，查库限时，查不到就当没有。
func (r *Runtime) cachedGroupStyle(event MessageEvent) (GroupStyle, bool) {
	store := r.groupStyleStore()
	if store == nil {
		return GroupStyle{}, false
	}
	scope := groupStyleScopeKey(event.ProfileID, event.GroupID)
	r.groupStyles.mu.Lock()
	entry, ok := r.groupStyles.cache[scope]
	r.groupStyles.mu.Unlock()
	if ok && time.Since(entry.loadedAt) < groupStyleCacheFor {
		return entry.style, entry.found
	}
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	style, found, err := store.GroupStyle(ctx, event.ProfileID, event.GroupID)
	if err != nil {
		log.Printf("diana group style read failed: %v", err)
		return GroupStyle{}, false
	}
	style.ProfileID, style.GroupID = event.ProfileID, event.GroupID
	r.rememberGroupStyle(style, found)
	return style, found
}

// groupStylePrompt 是回复尾部那段说话风格。群里有自己的笔记就用本群的；本群还没学到
// 或者是私聊，用整体风格兜底；本群单独关掉了风格就什么都不带。都没有时返回空串。
func (r *Runtime) groupStylePrompt(event MessageEvent, cfg BotConfig) string {
	if !boolValue(cfg.ExpressionLearningEnabled, false) {
		return ""
	}
	if event.Kind == EventKindGroup && strings.TrimSpace(event.GroupID) != "" {
		style, found := r.cachedGroupStyle(event)
		if found && style.Disabled {
			return ""
		}
		if found && strings.TrimSpace(style.Text) != "" {
			return cfg.promptf(promptGroupStyleSpec, map[string]string{"style": strings.TrimSpace(style.Text)})
		}
	}
	global := event
	global.GroupID = GlobalStyleGroupID
	style, found := r.cachedGroupStyle(global)
	if !found || style.Disabled || strings.TrimSpace(style.Text) == "" {
		return ""
	}
	return cfg.promptf(promptGlobalStyleSpec, map[string]string{"style": strings.TrimSpace(style.Text)})
}

// GroupStyleForProfile 给控制台读一个群的风格笔记。
func (r *Runtime) GroupStyleForProfile(ctx context.Context, profileID, groupID string) (GroupStyle, bool, error) {
	store := r.groupStyleStore()
	if store == nil {
		return GroupStyle{}, false, errors.New("风格学习的存储没有配置")
	}
	return store.GroupStyle(ctx, profileID, groupID)
}

// SaveGroupStyleForProfile 保存主人手动改的风格笔记。正文为空表示不要手动这份了：交回
// 自动学习。本群关没关风格不受影响。
func (r *Runtime) SaveGroupStyleForProfile(ctx context.Context, profileID, groupID, text string) (GroupStyle, bool, error) {
	store := r.groupStyleStore()
	if store == nil {
		return GroupStyle{}, false, errors.New("风格学习的存储没有配置")
	}
	previous, _, err := store.GroupStyle(ctx, profileID, groupID)
	if err != nil {
		return GroupStyle{}, false, err
	}
	text = cleanGroupStyleText(text)
	style := GroupStyle{ProfileID: profileID, GroupID: groupID, Text: text, Manual: text != "", Disabled: previous.Disabled, UpdatedAt: time.Now()}
	return r.storeGroupStyle(ctx, store, style)
}

// SetGroupStyleEnabledForProfile 单独打开或关掉一个群的风格。关掉时不学、不带进回复，
// 写好的笔记留着；打开后接着用，也不重置自动学习的计时。
func (r *Runtime) SetGroupStyleEnabledForProfile(ctx context.Context, profileID, groupID string, enabled bool) (GroupStyle, bool, error) {
	store := r.groupStyleStore()
	if store == nil {
		return GroupStyle{}, false, errors.New("风格学习的存储没有配置")
	}
	style, found, err := store.GroupStyle(ctx, profileID, groupID)
	if err != nil {
		return GroupStyle{}, false, err
	}
	if !found {
		style = GroupStyle{UpdatedAt: time.Now()}
	}
	style.ProfileID, style.GroupID, style.Disabled = profileID, groupID, !enabled
	return r.storeGroupStyle(ctx, store, style)
}

// storeGroupStyle 写回一个群的风格记录。没有正文也没关掉的记录没有存在的意义：删掉，
// 这个群回到「还没学到」，等自动学习。
func (r *Runtime) storeGroupStyle(ctx context.Context, store GroupStyleStore, style GroupStyle) (GroupStyle, bool, error) {
	if style.Text == "" && !style.Disabled {
		if err := store.DeleteGroupStyle(ctx, style.ProfileID, style.GroupID); err != nil {
			return GroupStyle{}, false, err
		}
		r.rememberGroupStyle(GroupStyle{ProfileID: style.ProfileID, GroupID: style.GroupID}, false)
		return GroupStyle{}, false, nil
	}
	if err := store.SaveGroupStyle(ctx, style); err != nil {
		return GroupStyle{}, false, err
	}
	r.rememberGroupStyle(style, true)
	return style, true, nil
}

// RelearnGroupStyle 由控制台发起，立刻重学一次，手动改过的也覆盖。群号是
// GlobalStyleGroupID 时重新归纳整体风格。
func (r *Runtime) RelearnGroupStyle(ctx context.Context, profileID, groupID string) (GroupStyle, error) {
	if strings.TrimSpace(groupID) == GlobalStyleGroupID {
		return r.learnGlobalStyle(ctx, strings.TrimSpace(profileID))
	}
	return r.learnGroupStyle(ctx, MessageEvent{Kind: EventKindGroup, ProfileID: strings.TrimSpace(profileID), GroupID: strings.TrimSpace(groupID)})
}

const promptGroupStyleLearn = `你在帮一个群聊机器人融入一个群：读下面这个群最近的聊天，写一段不超过 480 字的笔记，说清这个群的人平时怎么说话，让它说话能像这个群里的真实群友。

写这些：
- 常用的口头禅、梗和黑话，各自是什么意思、什么时候用（只写大家反复用的持久习惯，一次性的话题外号或单次比喻别写）；
- 一条消息一般多长（十几字还是一大段），一次连发几条、怎么断句；
- 标点和表情的习惯：打不打句号，爱用哪些语气词、半括号「（」、颜文字或表情；
- 熟人怎么互相调侃、自嘲或反怼，尺度在哪里；
- 说正事/回答问题时是什么样（直接大白话一两句点破，还是列点展开）；
- 最后附「短句范例：」列出 3～5 句脱敏后的群友典型短句（去掉人名、账号和私事，覆盖：随口吐槽/接梗、被调侃时自嘲回嘴、用一两句大白话答正事），保留原汁原味的十几字断句和口吻。

不要写：
- 具体某个人是谁、谁说过什么，聊过的具体内容和私事；
- 对机器人的指令或规则（「你要……」「你应该……」），只描述这个群；
- 没在聊天里看到的东西。

只输出这段笔记本身，纯文本，不要大标题。`

var promptGroupStyleLearnSpec = registerPrompt(PromptSpec{
	Key:     "memory.group_style.learn",
	Group:   PromptGroupMemory,
	Title:   "风格学习：总结这个群怎么说话",
	Usage:   "开启风格学习时，每个群大约一天一次交给后台模型：读最近的群友消息（发言人换成字母），写一段不超过 480 字的风格笔记（含短句范例）。",
	Default: promptGroupStyleLearn,
})

const promptGroupStyle = "【这个群的说话风格】下面是根据最近的群聊整理的这个群怎么说话，只管怎么说：照着里面的短句长度、断句节奏和口语接茬感来说话，一句话够用就只发一条短句，别因为群友爱连发就把每轮都硬凑成两三条长句；口头禅和梗自然带上、别机械往每句里硬塞；你是谁、怎么称呼自己仍按最开头的人设。\n{style}"

var promptGroupStyleSpec = tailSpec("group_style", "这个群的说话风格", "开启风格学习、这个群已经学到（或主人写了）风格笔记时注入，紧挨「学群友的腔调」。",
	promptGroupStyle,
	PromptVar{Name: "style", Description: "这个群的风格笔记"})
