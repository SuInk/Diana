// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"
)

// 主人在一台机器人上读归属自己的全部机器人会话，都走聊天记录工具：
//
//   - operation=sessions 按时间倒序列出名下各机器人活跃过的群与私聊（附机器人列表）；
//   - 带 profile_id 时，around/recent/range/search/ids 读那台机器人的群或私聊。
//
// 只给主人。别的机器人那边的聊天记录对这边的群友来说就是别人家的聊天，谁都能问就成了
// 窃听。以前这些在单独的 cross_platform 工具里，要先 tool_search 才能用，目录那一行
// 又被截断看不出能读记录，主人问起别的平台的群友时模型只在本机器人里搜，搜不到就说
// 「那边同步不到」（生产 2026-12-07）。
const (
	defaultOwnedBotSessionCap = 30
	maxOwnedBotSessionCap     = 100
)

type historySessionLister interface {
	ListHistorySessions(ctx context.Context) ([]HistorySession, error)
}

type ownedBotInfo struct {
	ProfileID string `json:"profile_id"`
	Name      string `json:"name,omitempty"`
	Platform  string `json:"platform"`
	Account   string `json:"account,omitempty"`
	Connected bool   `json:"connected"`
	Current   bool   `json:"current,omitempty"`
	// Owned 为假的机器人属于别的主人，只列出来让人知道它存在，读写都会被拒。
	Owned bool `json:"owned"`
}

type ownedBotSessionSpeaker struct {
	Sender       string `json:"sender"`
	SenderUserID string `json:"sender_user_id,omitempty"`
	MessageCount int    `json:"message_count"`
}

type ownedBotSession struct {
	ProfileID          string                   `json:"profile_id"`
	BotName            string                   `json:"bot_name,omitempty"`
	Platform           string                   `json:"platform"`
	Kind               string                   `json:"kind"`
	GroupID            string                   `json:"group_id,omitempty"`
	GroupName          string                   `json:"group_name,omitempty"`
	UserID             string                   `json:"user_id,omitempty"`
	PeerName           string                   `json:"peer_name,omitempty"`
	LastEventTime      int64                    `json:"last_event_time"`
	LastLocalTime      string                   `json:"last_local_time"`
	WindowMessageCount int                      `json:"window_message_count,omitempty"`
	BotReplied         bool                     `json:"bot_replied,omitempty"`
	ActiveSenders      []ownedBotSessionSpeaker `json:"active_senders,omitempty"`
	LastSender         string                   `json:"last_sender,omitempty"`
	LastSenderUserID   string                   `json:"last_sender_user_id,omitempty"`
	LastSenderRole     string                   `json:"last_sender_role,omitempty"`
	LastText           string                   `json:"last_text,omitempty"`
}

func (t *dianaChatHistoryTool) ownedBotList() []ownedBotInfo {
	profiles := t.runtime.runnableProfiles()
	bots := make([]ownedBotInfo, 0, len(profiles))
	for _, cfg := range profiles {
		bot := ownedBotInfo{
			ProfileID: cfg.ID,
			Name:      strings.TrimSpace(cfg.Name),
			Platform:  NormalizePlatformID(cfg.Platform),
			Account:   strings.TrimSpace(cfg.BotAccount),
			Current:   cfg.ID == strings.TrimSpace(t.event.ProfileID),
			Owned:     t.runtime.requesterOwnsProfile(t.event, cfg),
		}
		if status, ok := t.runtime.profileChannelStatus(cfg); ok {
			bot.Connected = status.Connected
			bot.Account = firstNonEmpty(strings.TrimSpace(status.SelfID), bot.Account)
		}
		bots = append(bots, bot)
	}
	return bots
}

func (t *dianaChatHistoryTool) ownedBotSessions(ctx context.Context, input map[string]any) (string, error) {
	kindFilter := strings.ToLower(strings.TrimSpace(configToolString(input, "kind")))
	switch kindFilter {
	case "", "all":
		kindFilter = "all"
	case "group", "private":
	default:
		return "", fmt.Errorf("kind 必须是 all、group 或 private")
	}

	targetProfiles := map[string]BotConfig{}
	if specified := strings.TrimSpace(configToolString(input, "profile_id")); specified != "" {
		target, err := t.runtime.ownedCrossBotTarget(t.event, specified, "", "")
		if err != nil {
			return "", err
		}
		targetProfiles[target.profile.ID] = target.profile
	} else {
		for _, cfg := range t.runtime.runnableProfiles() {
			if t.runtime.requesterOwnsProfile(t.event, cfg) {
				targetProfiles[cfg.ID] = cfg
			}
		}
	}
	if len(targetProfiles) == 0 {
		return marshalOwnedBotSessions(map[string]any{"bots": t.ownedBotList(), "session_count": 0, "sessions": []ownedBotSession{}})
	}

	loc := profileLocation(t.event.ProfileID)
	hasWindow := hasChatHistoryTimeValue(input, "from_time") || hasChatHistoryTimeValue(input, "through_time") || intFromAny(input["days"]) > 0 || intFromAny(input["hours"]) > 0
	var fromTime, throughTime int64
	if hasWindow {
		fromTime, throughTime = t.resolveWindow(input)
		if !hasChatHistoryTimeValue(input, "from_time") && intFromAny(input["days"]) <= 0 && intFromAny(input["hours"]) <= 0 {
			fromTime = 0
		}
		if fromTime > throughTime {
			return "", fmt.Errorf("起始时间不得晚于结束时间")
		}
	}

	rawSessions, err := t.runtime.collectKnownHistorySessions(ctx)
	if err != nil {
		return "", err
	}
	singleFallbackID := ""
	if allRunnable := t.runtime.runnableProfiles(); len(allRunnable) == 1 {
		if _, ok := targetProfiles[allRunnable[0].ID]; ok {
			singleFallbackID = allRunnable[0].ID
		}
	}

	type sessionKeyTuple struct {
		profileID string
		kind      EventKind
		targetID  string
	}
	merged := map[sessionKeyTuple]int64{}
	for _, item := range rawSessions {
		if item.ID == "" || (item.Kind != EventKindGroup && item.Kind != EventKindPrivate) {
			continue
		}
		if kindFilter != "all" && string(item.Kind) != kindFilter {
			continue
		}
		pid := strings.TrimSpace(item.ProfileID)
		if pid == "" {
			pid = singleFallbackID
		}
		if _, owned := targetProfiles[pid]; !owned {
			continue
		}
		if hasWindow && fromTime > 0 && item.LastEventTime > 0 && item.LastEventTime < fromTime {
			continue
		}
		key := sessionKeyTuple{profileID: pid, kind: item.Kind, targetID: strings.TrimSpace(item.ID)}
		if item.LastEventTime > merged[key] {
			merged[key] = item.LastEventTime
		}
	}

	type candidateSession struct {
		key      sessionKeyTuple
		lastTime int64
	}
	candidates := make([]candidateSession, 0, len(merged))
	for k, ts := range merged {
		candidates = append(candidates, candidateSession{key: k, lastTime: ts})
	}
	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].lastTime != candidates[j].lastTime {
			return candidates[i].lastTime > candidates[j].lastTime
		}
		if candidates[i].key.profileID != candidates[j].key.profileID {
			return candidates[i].key.profileID < candidates[j].key.profileID
		}
		return candidates[i].key.targetID < candidates[j].key.targetID
	})

	limit := defaultOwnedBotSessionCap
	if requested := intFromAny(input["limit"]); requested > 0 {
		limit = min(requested, maxOwnedBotSessionCap)
	}

	// 有时间窗口时，某会话最新一条可能晚于 through_time，需读取窗口内实际事件再过滤与重排；
	// 无时间窗口时候选已按全局最新时间排好，只富化当前页附近即可。
	inspectCap := len(candidates)
	if !hasWindow {
		offset := max(0, intFromAny(input["offset"]))
		inspectCap = min(len(candidates), offset+limit+1)
	}

	sessions := make([]ownedBotSession, 0, min(inspectCap, limit+1))
	for idx := 0; idx < inspectCap; idx++ {
		cand := candidates[idx]
		target, targetErr := t.runtime.crossBotEvent(cand.key.profileID, cand.key.kind, cand.key.targetID)
		if targetErr != nil {
			continue
		}
		entry, ok := t.summarizeOwnedBotSession(ctx, target, cand.lastTime, hasWindow, fromTime, throughTime)
		if !ok {
			continue
		}
		sessions = append(sessions, entry)
	}
	if hasWindow {
		sort.Slice(sessions, func(i, j int) bool {
			return sessions[i].LastEventTime > sessions[j].LastEventTime
		})
	}

	payload := map[string]any{
		"ok":            true,
		"action":        "sessions",
		"bots":          t.ownedBotList(),
		"session_count": len(sessions),
	}
	if hasWindow {
		end := throughTime
		if end <= 0 {
			end = time.Now().Unix()
		}
		payload["window"] = chatHistoryWindowLabel(fromTime, end, loc)
	}
	return marshalMapListPage(ctx, input, payload, "sessions", sessions)
}

func (t *dianaChatHistoryTool) summarizeOwnedBotSession(ctx context.Context, target crossBotTarget, fallbackLastTime int64, hasWindow bool, fromTime, throughTime int64) (ownedBotSession, bool) {
	historyTool := newDianaChatHistoryTool(t.runtime, target.event)
	var events []MessageEvent
	if hasWindow {
		loaded, err := historyTool.timeline(ctx, fromTime, throughTime)
		if err != nil || len(loaded) == 0 {
			return ownedBotSession{}, false
		}
		events = loaded
	} else {
		recentRes, err := t.loadRecentOwnedBotEvents(ctx, target.event, 15)
		if err == nil {
			events = recentRes
		}
	}

	cfg := target.profile
	cfg.BotAccount = firstNonEmpty(cfg.BotAccount, target.event.SelfID)
	loc := profileLocation(cfg.ID)
	lastTime := fallbackLastTime
	if len(events) > 0 && events[len(events)-1].Time > 0 {
		lastTime = events[len(events)-1].Time
	}

	entry := ownedBotSession{
		ProfileID:     cfg.ID,
		BotName:       strings.TrimSpace(cfg.Name),
		Platform:      NormalizePlatformID(cfg.Platform),
		Kind:          string(target.event.Kind),
		LastEventTime: lastTime,
	}
	if lastTime > 0 {
		entry.LastLocalTime = time.Unix(lastTime, 0).In(loc).Format("2006-01-02 15:04:05 -07:00")
	}
	if target.event.Kind == EventKindGroup {
		entry.GroupID = target.event.GroupID
	} else {
		entry.UserID = target.event.UserID
	}

	type speakerCounter struct {
		name  string
		id    string
		count int
	}
	var speakerOrder []string
	speakers := map[string]*speakerCounter{}
	for _, ev := range events {
		if ev.Kind == EventKindNotice {
			continue
		}
		if entry.GroupName == "" && strings.TrimSpace(ev.GroupName) != "" {
			entry.GroupName = strings.TrimSpace(ev.GroupName)
		}
		item := chatHistoryItem(ev, cfg)
		if item.SenderRole == "bot" {
			if hasWindow {
				entry.BotReplied = true
			}
			continue
		}
		if entry.PeerName == "" && target.event.Kind == EventKindPrivate && strings.TrimSpace(item.Sender) != "" {
			entry.PeerName = strings.TrimSpace(item.Sender)
		}
		if hasWindow {
			entry.WindowMessageCount++
			key := firstNonEmpty(item.SenderUserID, item.Sender)
			if key != "" {
				sc, exists := speakers[key]
				if !exists {
					sc = &speakerCounter{name: item.Sender, id: item.SenderUserID}
					speakers[key] = sc
					speakerOrder = append(speakerOrder, key)
				} else if sc.name == "" && item.Sender != "" {
					sc.name = item.Sender
				}
				sc.count++
			}
		}
	}
	if hasWindow && len(speakerOrder) > 0 {
		entry.ActiveSenders = make([]ownedBotSessionSpeaker, 0, min(len(speakerOrder), 12))
		for _, key := range speakerOrder {
			if len(entry.ActiveSenders) >= 12 {
				break
			}
			sc := speakers[key]
			entry.ActiveSenders = append(entry.ActiveSenders, ownedBotSessionSpeaker{
				Sender:       sc.name,
				SenderUserID: sc.id,
				MessageCount: sc.count,
			})
		}
	}
	for idx := len(events) - 1; idx >= 0; idx-- {
		if events[idx].Kind == EventKindNotice {
			continue
		}
		lastItem := chatHistoryItem(events[idx], cfg)
		entry.LastSender = lastItem.Sender
		entry.LastSenderUserID = lastItem.SenderUserID
		entry.LastSenderRole = lastItem.SenderRole
		entry.LastText = truncateRunesPlain(strings.TrimSpace(lastItem.Text), 100)
		break
	}
	return entry, true
}

func (t *dianaChatHistoryTool) loadRecentOwnedBotEvents(ctx context.Context, targetEvent MessageEvent, limit int) ([]MessageEvent, error) {
	t.runtime.mu.RLock()
	store := t.runtime.messageStore
	memory := append([]MessageEvent(nil), t.runtime.history[sessionKey(targetEvent)]...)
	t.runtime.mu.RUnlock()
	if store != nil {
		loadCtx, cancel := context.WithTimeout(ctx, chatHistoryLookupTimeout)
		stored, err := store.ListRecentMessageEvents(loadCtx, sessionKey(targetEvent), limit)
		cancel()
		if err != nil {
			return memory, err
		}
		return mergeMessageHistory(memory, stored, limit), nil
	}
	if len(memory) > limit {
		return memory[len(memory)-limit:], nil
	}
	return memory, nil
}

func (r *Runtime) collectKnownHistorySessions(ctx context.Context) ([]HistorySession, error) {
	r.mu.RLock()
	inbound := r.inboundStore
	msgStore := r.messageStore
	memory := make(map[string][]MessageEvent, len(r.history))
	for k, evs := range r.history {
		if len(evs) > 0 {
			memory[k] = append([]MessageEvent(nil), evs...)
		}
	}
	r.mu.RUnlock()

	var out []HistorySession
	var lister historySessionLister
	if typed, ok := inbound.(historySessionLister); ok {
		lister = typed
	} else if typed, ok := msgStore.(historySessionLister); ok {
		lister = typed
	}
	if lister != nil {
		loadCtx, cancel := context.WithTimeout(ctx, chatHistorySearchTimeout)
		stored, err := lister.ListHistorySessions(loadCtx)
		cancel()
		if err != nil {
			return nil, fmt.Errorf("读取会话索引失败: %w", err)
		}
		out = append(out, stored...)
	}
	for _, evs := range memory {
		var latest MessageEvent
		for idx := len(evs) - 1; idx >= 0; idx-- {
			if evs[idx].Kind == EventKindGroup || evs[idx].Kind == EventKindPrivate {
				latest = evs[idx]
				break
			}
		}
		id := strings.TrimSpace(latest.GroupID)
		if latest.Kind == EventKindPrivate {
			id = strings.TrimSpace(latest.UserID)
		}
		if id == "" {
			continue
		}
		out = append(out, HistorySession{
			Kind:          latest.Kind,
			ID:            id,
			Platform:      latest.Platform,
			ProfileID:     firstNonEmpty(strings.TrimSpace(latest.ProfileID), strings.TrimSpace(latest.ContextNamespace)),
			LastEventTime: latest.Time,
		})
	}
	return out, nil
}

// configuredGroupIDs 列出控制台里归这台机器人的群配置。
func (r *Runtime) configuredGroupIDs(profileID string) []string {
	r.mu.RLock()
	lister, _ := r.groupConfigs.(groupConfigLister)
	r.mu.RUnlock()
	if lister == nil {
		return nil
	}
	var ids []string
	for _, groupCfg := range lister.Groups().Groups {
		if strings.TrimSpace(groupCfg.BotProfileID) == profileID {
			ids = append(ids, groupCfg.GroupID)
		}
	}
	return cleanStrings(ids)
}

// runOnOwnedBot 借本工具的实现读主人名下另一台机器人的会话：把「当前会话」换成目标
// 群或私聊，检索、分页、图片描述、身份标注都和本机一样。
func (t *dianaChatHistoryTool) runOnOwnedBot(ctx context.Context, operation string, ids []string, input map[string]any) (string, error) {
	switch operation {
	case "ids", "around", "context", "recent", "list", "range", "timeline", "between", "window", "search", "find":
	default:
		return "", fmt.Errorf("带 profile_id 读其他机器人只支持 ids、around、recent、range 和 search")
	}
	target, err := t.ownedHistoryTarget(ctx, input)
	if err != nil {
		return "", err
	}
	forwarded := make(map[string]any, len(input))
	for key, value := range input {
		switch key {
		case "profile_id", "group_id", "private_chat_user_id", "scope":
			continue
		}
		forwarded[key] = value
	}
	// 已定位到另一台机器人的单个会话，不能再套用群聊默认混排。
	forwarded["scope"] = "current"
	scoped := newDianaChatHistoryTool(t.runtime, target.event)
	result, err := scoped.runOperation(ctx, operation, ids, forwarded)
	if err != nil {
		return "", err
	}
	platform := NormalizePlatformID(target.profile.Platform)
	for index := range result.Items {
		result.Items[index].BotProfileID, result.Items[index].BotPlatform = target.profile.ID, platform
		if target.event.Kind == EventKindGroup && result.Items[index].GroupID == "" {
			result.Items[index].GroupID = target.event.GroupID
		}
		if target.event.Kind == EventKindPrivate {
			result.Items[index].PrivateChatUserID = target.event.UserID
		}
	}
	result.Message = strings.TrimSpace(result.Message + " 这是机器人 " + target.profile.ID + "（" + platform + "）那边的会话，不是当前会话。")
	return t.marshalResult(ctx, result)
}

func (t *dianaChatHistoryTool) ownedHistoryTarget(ctx context.Context, input map[string]any) (crossBotTarget, error) {
	groupID := strings.TrimSpace(configToolString(input, "group_id"))
	userID := strings.TrimSpace(configToolString(input, "private_chat_user_id"))
	profileID := strings.TrimSpace(configToolString(input, "profile_id"))
	switch {
	case groupID != "" && userID != "":
		return crossBotTarget{}, fmt.Errorf("group_id 和 private_chat_user_id 只能传一个")
	case groupID != "":
		return t.runtime.ownedCrossBotTarget(t.event, profileID, EventKindGroup, groupID)
	case userID != "":
		return t.runtime.ownedCrossBotTarget(t.event, profileID, EventKindPrivate, userID)
	default:
		// 真机回放里模型常只传 profile_id 就去搜，报错后再自己调 sessions 找群，白跑两步；
		// 这里直接把那台机器人的会话附在报错里，下一步就能带上 group_id 重试。
		listing, listErr := t.ownedBotSessions(ctx, map[string]any{"profile_id": profileID})
		if listErr != nil {
			return crossBotTarget{}, listErr
		}
		return crossBotTarget{}, fmt.Errorf("带 profile_id 时要用 group_id 或 private_chat_user_id 指明那台机器人的哪个会话（关键词跨会话找用 scope=all，不传 profile_id）。这台机器人的会话：%s", listing)
	}
}

func marshalOwnedBotSessions(payload map[string]any) (string, error) {
	payload["ok"], payload["action"] = true, "sessions"
	body, err := json.Marshal(payload)
	return string(body), err
}
