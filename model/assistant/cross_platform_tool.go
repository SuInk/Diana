// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
)

// cross_platform 让主人在一台机器人上读写归属自己的全部机器人会话：列出实例里在跑的
// 机器人、按时间倒序汇总活跃过的群与私聊、看某台机器人在哪些群、读那边群或私聊的记录、
// 往那边的群或私聊发一条。
//
// 只给主人。别的机器人那边的群聊记录对这边的群友来说就是别人家的聊天，谁都能问
// 就成了窃听；发消息同理。读写都复用现有的链路：读走 chat_history 的同一套实现，
// 发走 cross_session_message 的投递（准入、屏蔽、限流、好友托管全都照旧）。
const (
	dianaCrossPlatformToolName     = "cross_platform"
	defaultCrossPlatformSessionCap = 30
	maxCrossPlatformSessionCap     = 100
)

type historySessionLister interface {
	ListHistorySessions(ctx context.Context) ([]HistorySession, error)
}

type dianaCrossPlatformTool struct {
	runtime *Runtime
	event   MessageEvent
}

func newDianaCrossPlatformTool(runtime *Runtime, event MessageEvent) *dianaCrossPlatformTool {
	return &dianaCrossPlatformTool{runtime: runtime, event: event}
}

func (t *dianaCrossPlatformTool) Name() string { return dianaCrossPlatformToolName }

func (t *dianaCrossPlatformTool) Description() string {
	return "跨机器人、跨平台读写会话，仅主人：bots 列出在跑机器人，sessions 按时间倒序列出归属你的机器人（默认全部，含当前台）活跃过的群与私聊及发言人，" +
		"groups 看某台机器人在哪些群，recent/search 读指定群或私聊记录（消息在 items，本地时间在 local_time），" +
		"send 往别的会话发消息。profile_id 取自 bots，group_id/user_id 取自 groups 或 sessions。"
}

func (t *dianaCrossPlatformTool) InputSchema() map[string]any {
	return toolObjectSchema([]string{"operation"}, map[string]any{
		"operation":      toolEnumParam("bots 列机器人；sessions 列活跃群与私聊；groups 列群；recent 最近记录；search 搜记录；send 发消息", "bots", "sessions", "groups", "recent", "search", "send"),
		"profile_id":     toolStringParam("目标机器人 ID（取自 bots）；sessions 不填则汇总归属你的全部在跑机器人"),
		"kind":           toolEnumParam("sessions：筛选会话类型，默认 all（同时含群聊和私聊）", "all", "group", "private"),
		"group_id":       toolStringParam("目标群 ID，与 user_id 二选一"),
		"user_id":        toolStringParam("目标私聊账号，与 group_id 二选一"),
		"query":          toolStringParam("search：关键词；设了发送者或时间范围时可省略"),
		"sender_user_id": toolStringParam("search：只看这个账号发的消息"),
		"sender_name":    toolStringParam("search：按昵称或 @用户名筛选发言者"),
		"from_time":      toolStringParam("sessions/recent/search：起始时间（本地 YYYY-MM-DD HH:MM:SS、YYYY-MM-DD 或 Unix 秒）"),
		"through_time":   toolStringParam("sessions/recent/search：结束时间（同 from_time），默认当前时刻"),
		"hours":          toolIntParam("sessions/recent/search：只看最近多少小时", 1, maximumChatHistorySearchHours),
		"days":           toolIntParam("sessions/recent/search：只看最近多少天", 1, 365),
		"order":          toolEnumParam("search：排序，默认 newest", "newest", "oldest", "relevance"),
		"cursor":         toolStringParam("search：续查游标，原样传回上一页的 next_cursor"),
		"limit":          toolCountParam("sessions 默认 30；recent/search 默认 "+itoa(defaultChatHistoryRecentLimit)+"；groups 默认装得下多少给多少", 1),
		"offset":         toolCountParam("sessions/groups：从第几条起（0 开始），续读填 next_offset", 0),
		"message":        toolStringParam("send：完整正文，≤" + itoa(crossSessionMaxRunes) + " 字；分条用 <diana-message/>；只转附件时可留空"),
		"forward_media":  toolBoolParam("send：把当前消息和它引用的消息里的图片、视频、语音、文件一并发过去"),
	})
}

func (t *dianaCrossPlatformTool) OutputSchema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"ok":        map[string]any{"type": "boolean"},
			"operation": map[string]any{"type": "string"},
			"action":    map[string]any{"type": "string"},
			"message":   map[string]any{"type": "string"},
			"bots": map[string]any{
				"type": "array",
				"items": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"profile_id": map[string]any{"type": "string"},
						"name":       map[string]any{"type": "string"},
						"platform":   map[string]any{"type": "string"},
						"connected":  map[string]any{"type": "boolean"},
						"current":    map[string]any{"type": "boolean"},
						"owned":      map[string]any{"type": "boolean"},
					},
				},
			},
			"sessions": map[string]any{
				"type": "array",
				"items": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"profile_id":           map[string]any{"type": "string"},
						"platform":             map[string]any{"type": "string"},
						"kind":                 map[string]any{"type": "string"},
						"group_id":             map[string]any{"type": "string"},
						"group_name":           map[string]any{"type": "string"},
						"user_id":              map[string]any{"type": "string"},
						"peer_name":            map[string]any{"type": "string"},
						"last_local_time":      map[string]any{"type": "string"},
						"window_message_count": map[string]any{"type": "integer"},
						"bot_replied":          map[string]any{"type": "boolean"},
						"active_senders": map[string]any{
							"type": "array",
							"items": map[string]any{
								"type": "object",
								"properties": map[string]any{
									"sender":         map[string]any{"type": "string"},
									"sender_user_id": map[string]any{"type": "string"},
									"message_count":  map[string]any{"type": "integer"},
								},
							},
						},
						"last_sender": map[string]any{"type": "string"},
						"last_text":   map[string]any{"type": "string"},
					},
				},
			},
			"groups": map[string]any{
				"type": "array",
				"items": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"group_id":     map[string]any{"type": "string"},
						"group_name":   map[string]any{"type": "string"},
						"member_count": map[string]any{"type": "integer"},
					},
				},
			},
			"items": map[string]any{
				"type": "array",
				"items": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"message_id":     map[string]any{"type": "string"},
						"event_time":     map[string]any{"type": "integer"},
						"local_time":     map[string]any{"type": "string"},
						"sender":         map[string]any{"type": "string"},
						"sender_user_id": map[string]any{"type": "string"},
						"sender_role":    map[string]any{"type": "string"},
						"text":           map[string]any{"type": "string"},
					},
				},
			},
			"has_more":    map[string]any{"type": "boolean"},
			"next_cursor": map[string]any{"type": "string"},
			"next_offset": map[string]any{"type": "integer"},
		},
	}
}

// CanonicalOperation 是 Run 实际执行的操作，按操作拦截时用同一套换算。
func (*dianaCrossPlatformTool) CanonicalOperation(input map[string]any) string {
	return strings.ToLower(strings.TrimSpace(configToolString(input, "operation")))
}

type dianaCrossPlatformBot struct {
	ProfileID string `json:"profile_id"`
	Name      string `json:"name,omitempty"`
	Platform  string `json:"platform"`
	Account   string `json:"account,omitempty"`
	Connected bool   `json:"connected"`
	Current   bool   `json:"current,omitempty"`
	// Owned 为假的机器人属于别的主人，只列出来让人知道它存在，读写都会被拒。
	Owned bool `json:"owned"`
}

type dianaCrossPlatformSpeaker struct {
	Sender       string `json:"sender"`
	SenderUserID string `json:"sender_user_id,omitempty"`
	MessageCount int    `json:"message_count"`
}

type dianaCrossPlatformSession struct {
	ProfileID          string                      `json:"profile_id"`
	BotName            string                      `json:"bot_name,omitempty"`
	Platform           string                      `json:"platform"`
	Kind               string                      `json:"kind"`
	GroupID            string                      `json:"group_id,omitempty"`
	GroupName          string                      `json:"group_name,omitempty"`
	UserID             string                      `json:"user_id,omitempty"`
	PeerName           string                      `json:"peer_name,omitempty"`
	LastEventTime      int64                       `json:"last_event_time"`
	LastLocalTime      string                      `json:"last_local_time"`
	WindowMessageCount int                         `json:"window_message_count,omitempty"`
	BotReplied         bool                        `json:"bot_replied,omitempty"`
	ActiveSenders      []dianaCrossPlatformSpeaker `json:"active_senders,omitempty"`
	LastSender         string                      `json:"last_sender,omitempty"`
	LastSenderUserID   string                      `json:"last_sender_user_id,omitempty"`
	LastSenderRole     string                      `json:"last_sender_role,omitempty"`
	LastText           string                      `json:"last_text,omitempty"`
}

func (t *dianaCrossPlatformTool) Run(ctx context.Context, input map[string]any) (string, error) {
	if t == nil || t.runtime == nil {
		return "", fmt.Errorf("跨平台：运行时不可用")
	}
	if !t.runtime.relationshipPolicy(ctx, t.event).Owner {
		return "", fmt.Errorf("跨机器人读写会话只有机器人主人能用")
	}
	switch operation := t.CanonicalOperation(input); operation {
	case "bots":
		return t.bots()
	case "sessions":
		return t.sessions(ctx, input)
	case "groups":
		return t.groups(ctx, input)
	case "recent", "search":
		return t.read(ctx, operation, input)
	case "send":
		return t.send(ctx, input)
	default:
		return "", fmt.Errorf("operation 必须是 bots、sessions、groups、recent、search 或 send")
	}
}

func (t *dianaCrossPlatformTool) bots() (string, error) {
	profiles := t.runtime.runnableProfiles()
	bots := make([]dianaCrossPlatformBot, 0, len(profiles))
	for _, cfg := range profiles {
		bot := dianaCrossPlatformBot{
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
	return marshalCrossPlatform("bots", map[string]any{"bots": bots})
}

func (t *dianaCrossPlatformTool) sessions(ctx context.Context, input map[string]any) (string, error) {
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
		return marshalCrossPlatform("sessions", map[string]any{"session_count": 0, "sessions": []dianaCrossPlatformSession{}})
	}

	loc := profileLocation(t.event.ProfileID)
	hasWindow := hasChatHistoryTimeValue(input, "from_time") || hasChatHistoryTimeValue(input, "through_time") || intFromAny(input["days"]) > 0 || intFromAny(input["hours"]) > 0
	var fromTime, throughTime int64
	if hasWindow {
		helper := newDianaChatHistoryTool(t.runtime, t.event)
		fromTime, throughTime = helper.resolveWindow(input)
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

	limit := defaultCrossPlatformSessionCap
	if requested := intFromAny(input["limit"]); requested > 0 {
		limit = min(requested, maxCrossPlatformSessionCap)
	}

	// 有时间窗口时，某会话最新一条可能晚于 through_time，需读取窗口内实际事件再过滤与重排；
	// 无时间窗口时候选已按全局最新时间排好，只富化当前页附近即可。
	inspectCap := len(candidates)
	if !hasWindow {
		offset := max(0, intFromAny(input["offset"]))
		inspectCap = min(len(candidates), offset+limit+1)
	}

	sessions := make([]dianaCrossPlatformSession, 0, min(inspectCap, limit+1))
	for idx := 0; idx < inspectCap; idx++ {
		cand := candidates[idx]
		target, targetErr := t.runtime.crossBotEvent(cand.key.profileID, cand.key.kind, cand.key.targetID)
		if targetErr != nil {
			continue
		}
		entry, ok := t.summarizeSession(ctx, target, cand.lastTime, hasWindow, fromTime, throughTime)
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
		"operation":     "sessions",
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

func (t *dianaCrossPlatformTool) summarizeSession(ctx context.Context, target crossBotTarget, fallbackLastTime int64, hasWindow bool, fromTime, throughTime int64) (dianaCrossPlatformSession, bool) {
	historyTool := newDianaChatHistoryTool(t.runtime, target.event)
	var events []MessageEvent
	if hasWindow {
		loaded, err := historyTool.timeline(ctx, fromTime, throughTime)
		if err != nil || len(loaded) == 0 {
			return dianaCrossPlatformSession{}, false
		}
		events = loaded
	} else {
		recentRes, err := t.loadRecentSessionEvents(ctx, target.event, 15)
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

	entry := dianaCrossPlatformSession{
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
		entry.ActiveSenders = make([]dianaCrossPlatformSpeaker, 0, min(len(speakerOrder), 12))
		for _, key := range speakerOrder {
			if len(entry.ActiveSenders) >= 12 {
				break
			}
			sc := speakers[key]
			entry.ActiveSenders = append(entry.ActiveSenders, dianaCrossPlatformSpeaker{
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

func (t *dianaCrossPlatformTool) loadRecentSessionEvents(ctx context.Context, targetEvent MessageEvent, limit int) ([]MessageEvent, error) {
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

// groups 列出一台机器人所在的群。OneBot 能实时拉群列表；别的平台没有这个接口，
// 只能列出控制台里有配置的群（机器人在群里说过话或被配置过才会有）。
func (t *dianaCrossPlatformTool) groups(ctx context.Context, input map[string]any) (string, error) {
	target, err := t.runtime.ownedCrossBotTarget(t.event, configToolString(input, "profile_id"), "", "")
	if err != nil {
		return "", err
	}
	cfg := target.profile
	var groups []dianaPlatformGroupItem
	source := "group_configs"
	if IsOneBotPlatform(cfg.Platform) {
		callCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
		data, callErr := t.runtime.callOneBotAPIForEvent(callCtx, MessageEvent{ProfileID: cfg.ID, Platform: cfg.Platform}, "get_group_list", map[string]any{"no_cache": true})
		cancel()
		if callErr != nil {
			return "", fmt.Errorf("拉取群列表失败：%w", callErr)
		}
		raw, ok := structuredGroupListItems(data)
		if !ok {
			return "", fmt.Errorf("群列表返回格式无法识别")
		}
		source = "onebot_group_list"
		for _, value := range raw {
			item, ok := value.(map[string]any)
			if !ok {
				continue
			}
			id := strings.TrimSpace(stringFromAny(item["group_id"]))
			if id == "" {
				continue
			}
			count, _ := strconv.Atoi(strings.TrimSpace(stringFromAny(item["member_count"])))
			groups = append(groups, dianaPlatformGroupItem{GroupID: id, GroupName: strings.TrimSpace(stringFromAny(item["group_name"])), MemberCount: count})
		}
	} else {
		for _, id := range t.runtime.configuredGroupIDs(cfg.ID) {
			groups = append(groups, dianaPlatformGroupItem{GroupID: id})
		}
	}
	payload := map[string]any{"profile_id": cfg.ID, "platform": NormalizePlatformID(cfg.Platform), "group_count": len(groups), "source": source}
	if source == "group_configs" {
		payload["note"] = "这个平台没有「列出已加入的群」接口，这里只有控制台里有配置的群，不是全部。"
	}
	// 不设条数上限，按整条分页。
	payload["ok"], payload["operation"] = true, "groups"
	return marshalMapListPage(ctx, input, payload, "groups", groups)
}

// target 解析 profile_id + group_id/user_id。
func (t *dianaCrossPlatformTool) target(input map[string]any) (crossBotTarget, error) {
	groupID := strings.TrimSpace(configToolString(input, "group_id"))
	userID := strings.TrimSpace(configToolString(input, "user_id"))
	switch {
	case groupID != "" && userID != "":
		return crossBotTarget{}, fmt.Errorf("group_id 和 user_id 只能填一个")
	case groupID != "":
		return t.runtime.ownedCrossBotTarget(t.event, configToolString(input, "profile_id"), EventKindGroup, groupID)
	case userID != "":
		return t.runtime.ownedCrossBotTarget(t.event, configToolString(input, "profile_id"), EventKindPrivate, userID)
	}
	return crossBotTarget{}, fmt.Errorf("需要 group_id 或 user_id 指明是哪个会话")
}

// read 借 chat_history 的实现读另一台机器人的会话：把工具的「当前会话」换成目标会话，
// 检索、分页、图片描述、身份标注都和本机一样。
func (t *dianaCrossPlatformTool) read(ctx context.Context, operation string, input map[string]any) (string, error) {
	target, err := t.target(input)
	if err != nil {
		return "", err
	}
	history := newDianaChatHistoryTool(t.runtime, target.event)
	forwarded := map[string]any{}
	// cursor 和时间范围都要转过去：search 结果给的 next_cursor 不转发就续不上，
	// 传了 from_time/hours/days 时 recent 自动走按条件检索，免得静默忽略时间窗。
	for _, key := range []string{"query", "sender_user_id", "sender_name", "from_time", "through_time", "hours", "days", "order", "limit", "cursor"} {
		if value, ok := input[key]; ok {
			forwarded[key] = value
		}
	}
	hasFilter := chatHistoryFiltered(forwarded)
	var result dianaChatHistoryResult
	if operation == "recent" && !hasFilter {
		result, err = history.recent(ctx, forwarded)
	} else {
		if operation == "search" && !hasFilter && configToolString(forwarded, "cursor") == "" {
			return "", fmt.Errorf("search 需要 query、sender_user_id、sender_name 或时间范围（from_time/hours/days）")
		}
		result, err = history.search(ctx, forwarded)
	}
	if err != nil {
		return "", err
	}
	result.Action = operation
	result.Message = strings.TrimSpace(result.Message + " 这是机器人 " + target.profile.ID + "（" + NormalizePlatformID(target.profile.Platform) + "）那边的会话，不是当前会话。")
	return marshalDianaChatHistoryResult(ctx, result)
}

// send 用 cross_session_message 的投递链路发到另一台机器人的会话。目的地的准入、
// 群开关、屏蔽名单按那台机器人的配置判，不因为是主人从别处要求就绕过。
func (t *dianaCrossPlatformTool) send(ctx context.Context, input map[string]any) (string, error) {
	target, err := t.target(input)
	if err != nil {
		return "", err
	}
	portable := NormalizePlatformID(target.profile.Platform) != NormalizePlatformID(t.event.Platform)
	message, media, err := crossSessionSendInput(input, t.event, portable)
	if err != nil {
		return "", err
	}
	event := target.event
	if sessionKey(event) == sessionKey(t.event) && event.ProfileID == t.event.ProfileID {
		return "", fmt.Errorf("这就是当前会话，直接把话说出来就行，不用这个工具")
	}
	cfg := t.runtime.effectiveConfigForEvent(event)
	label := ""
	if event.Kind == EventKindGroup {
		if !t.runtime.admitsGroupScope(cfg, event) {
			return "", fmt.Errorf("机器人 %s 在群 %s 没有准入或已被关掉，先在控制台打开再发", target.profile.ID, event.GroupID)
		}
		if missing, verified := t.runtime.groupMissingFromOneBot(event); verified && missing {
			return "", fmt.Errorf("机器人 %s 不在群 %s 里", target.profile.ID, event.GroupID)
		}
		label = NormalizePlatformID(target.profile.Platform) + " 群 " + event.GroupID
	} else {
		if selfID := strings.TrimSpace(event.SelfID); selfID != "" && event.UserID == selfID {
			return "", fmt.Errorf("不能给机器人自己发消息")
		}
		if !privateAdmissionAllowsConfig(cfg, event) {
			return "", fmt.Errorf("机器人 %s 的私聊准入没放行这个人，不能给他发私聊", target.profile.ID)
		}
		label = NormalizePlatformID(target.profile.Platform) + " 账号 " + event.UserID + " 的私聊"
	}
	outcome, err := t.runtime.sendCrossSessionMessage(ctx, t.event, crossSessionTarget{
		event: event,
		key:   "profile|" + target.profile.ID + "|" + strings.TrimPrefix(sessionKey(event), event.ContextNamespace+":"),
		label: label,
	}, crossSessionPayload{message: message, media: media})
	if err != nil {
		return "", err
	}
	markExternalSideEffect(ctx)
	result := dianaCrossSessionResult{
		OK: true, Delivered: !outcome.Pending, Pending: outcome.Pending,
		Target: label, Runes: len([]rune(message)), Media: media.count(),
		Message: "已经发到" + label + "了。在当前会话里只说一句交代，不要把正文复述出来，也不要再调一次这个工具。",
	}
	if outcome.Pending {
		result.Message = outcome.Note
	}
	body, err := json.Marshal(result)
	return string(body), err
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

func marshalCrossPlatform(operation string, extra map[string]any) (string, error) {
	payload := map[string]any{"ok": true, "operation": operation}
	for key, value := range extra {
		payload[key] = value
	}
	body, err := json.Marshal(payload)
	return string(body), err
}
