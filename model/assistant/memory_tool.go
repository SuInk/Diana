// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/SuInk/diana/model/agent"
)

const dianaMemoryToolName = "memory"

type dianaMemoryTool struct {
	runtime *Runtime
	event   MessageEvent
}

func (t *dianaMemoryTool) Name() string { return dianaMemoryToolName }
func (t *dianaMemoryTool) Description() string {
	return "主动记录有长期价值的事实、偏好、经历和明确要求。区分用户、群、会话、人设、全局，选最小必要范围，隐私不要共享，玩笑、传闻不记。先查重，新增用 create，纠正或改期限用 update，成功后再说已记住。普通人只改自己，管理员按权限操作。search 可按关键词、时间范围（from_time/days/hours）、类型（kind=summary 等）查索引并支持 order=newest，read 读全文和证据，forget 删掉记错或过时的记忆。记忆可能过时，不能替代 chat_history 读完整原始聊天。"
}
func (t *dianaMemoryTool) InputSchema() map[string]any {
	return toolObjectSchema([]string{"operation"}, map[string]any{
		"operation":      toolEnumParam("search 查索引；read 读单条全文；create 新增；update 修改；forget 删掉一条记错或过时的记忆", "search", "read", "create", "update", "forget"),
		"query":          toolStringParam("关键词，≤512 字符；给了时间范围、kind 或 order=newest/oldest 时可省略"),
		"from_time":      toolStringParam(`起始时间（按记忆来源时间筛选），Unix 秒或 "2006-01-02 15:04" / "2006-01-02"`),
		"through_time":   toolStringParam("结束时间，格式同 from_time"),
		"hours":          toolIntParam("只看最近多少小时记下的记忆", 1, 24*365),
		"days":           toolIntParam("只看最近多少天记下的记忆", 1, 365),
		"topic":          toolStringParam("create 必填，主题最多 80 字。update 省略保留原值"),
		"content":        toolStringParam("create 必填，独立可读的记忆正文，最多 320 字。update 省略保留原值"),
		"scope":          toolEnumParam("create 选择范围。user 公开称呼和偏好，跟随账号，在群中也可能被其他人提起；group 本群共同约定；session 仅当前会话，/new 后失效；persona 当前人设自身；global 当前机器人所有聊天。双方开启跨平台记忆时，全局和同人设记忆也会共享，其他平台的记录只读。省略则只记当前聊天中发言者的事。群共享需群管理权限，人设、全局需机器人管理权限。search 可按范围筛选，update 不转移范围", "global", "persona", "group", "user", "session"),
		"target_user_id": toolStringParam("create 默认当前发言者，管理员代记时填目标账号。update 依原记忆归属"),
		"expires_at":     toolStringParam("create/update 到期时间，填带时区的 RFC3339 或本地时间 2006-01-02 15:04；填 never 取消期限。省略时新增不限期，修改保留原期限"),
		"retention_days": toolIntParam("从现在起保留多少天，和 expires_at 二选一", 1, 3650),
		"kind":           toolEnumParam("搜索或写入的记忆类型，新增默认 fact，摘要仅可搜索：summary 主题/时间线摘要、fact 事实、preference 偏好、episode 情景、instruction 长期要求", "summary", "fact", "preference", "episode", "instruction"),
		"order":          toolEnumParam("排序：有 query 默认 relevance，按时间或类型查默认 newest", "relevance", "newest", "oldest"),
		"id":             toolStringParam("read、update、forget 必填：search 返回的记忆 ID"),
		"reason":         toolStringParam("forget 必填：哪里记错了、怎么核实的，≤200 字符"),
		"limit":          toolCountParam("search 条数，默认 8，不设上限；超出单次结果上限时按整条分页", 1),
		"cursor":         toolStringParam("search 续读：原样填上一页的 next_cursor，query 等其他参数不变"),
	})
}

type memoryToolItem struct {
	Scope           string    `json:"scope"`
	ExpiresAt       time.Time `json:"expires_at,omitzero"`
	ID              string    `json:"id"`
	Kind            string    `json:"kind,omitempty"`
	Topic           string    `json:"topic"`
	Subject         string    `json:"subject,omitempty"`
	Recorded        string    `json:"recorded"`
	Entity          string    `json:"entity,omitempty"`
	Content         string    `json:"content,omitempty"`
	Evidence        string    `json:"evidence,omitempty"`
	Origin          string    `json:"origin"`
	Version         int       `json:"version"`
	UpdatedAt       time.Time `json:"updated_at"`
	SourceMessageID string    `json:"source_message_id,omitempty"`
	Reason          string    `json:"reason,omitempty"`
}

// memorySearchCursor 是 search 的键集游标：上一页最后一条的排序键（得分或来源时间）与 id，
// 加上排序用的时间点、时间窗边界和检索参数指纹。续读时用同一个时间点与窗口重排，只给
// 严格排在这一条后面的，翻页之间有新记忆写入、旧记忆回写 last_verified_at 也不会跳条或重复。
type memorySearchCursor struct {
	Version   int     `json:"v"`
	Now       int64   `json:"t"`
	Score     float64 `json:"s,omitempty"`
	EventTime int64   `json:"et,omitempty"`
	From      int64   `json:"f,omitempty"`
	Through   int64   `json:"th,omitempty"`
	ID        string  `json:"i"`
	Scope     string  `json:"q"`
}

func memorySearchScope(event MessageEvent, text, kind, order, fromRaw, throughRaw string, days, hours int) string {
	key := strings.Join([]string{
		sessionKey(event), text, kind, order, fromRaw, throughRaw,
		fmt.Sprintf("%d", days), fmt.Sprintf("%d", hours),
	}, "\x00")
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:8])
}

func memoryItemEventUnix(item StructuredMemoryItem) int64 {
	if !item.SourceEventTime.IsZero() {
		return item.SourceEventTime.Unix()
	}
	if !item.CreatedAt.IsZero() {
		return item.CreatedAt.Unix()
	}
	if !item.UpdatedAt.IsZero() {
		return item.UpdatedAt.Unix()
	}
	return 0
}

func memoryToolRanksBefore(order string, left, right StructuredMemoryItem) bool {
	switch order {
	case "newest":
		lt, rt := memoryItemEventUnix(left), memoryItemEventUnix(right)
		if lt != rt {
			return lt > rt
		}
		return left.ID < right.ID
	case "oldest":
		lt, rt := memoryItemEventUnix(left), memoryItemEventUnix(right)
		if lt != rt {
			return lt < rt
		}
		return left.ID < right.ID
	default:
		return memoryRanksBefore(left, right)
	}
}

func resolveMemorySearchTimeWindow(input map[string]any, loc *time.Location, refUnix int64) (fromTime, throughTime int64, hasRange bool, err error) {
	fromRaw := strings.TrimSpace(configToolString(input, "from_time"))
	throughRaw := strings.TrimSpace(configToolString(input, "through_time"))
	if fromRaw != "" {
		v, _, ok := chatHistoryTimeValue(input, "from_time", loc)
		if !ok {
			return 0, 0, false, fmt.Errorf("from_time 格式无效，请使用 Unix 秒或 \"2006-01-02 15:04\" / \"2006-01-02\"")
		}
		fromTime = v
		hasRange = true
	}
	if throughRaw != "" {
		v, dateOnly, ok := chatHistoryTimeValue(input, "through_time", loc)
		if !ok {
			return 0, 0, false, fmt.Errorf("through_time 格式无效，请使用 Unix 秒或 \"2006-01-02 15:04\" / \"2006-01-02\"")
		}
		if dateOnly {
			v += int64(24*time.Hour/time.Second) - 1
		}
		throughTime = v
		hasRange = true
	}
	days := intFromAny(input["days"])
	hours := intFromAny(input["hours"])
	if fromRaw == "" && (days > 0 || hours > 0) {
		anchor := throughTime
		if anchor <= 0 {
			anchor = refUnix
		}
		if days > 0 {
			days = min(days, maximumChatHistorySearchHours/24)
			fromTime = anchor - int64(time.Duration(days)*24*time.Hour/time.Second)
		} else {
			hours = min(hours, maximumChatHistorySearchHours)
			fromTime = anchor - int64(time.Duration(hours)*time.Hour/time.Second)
		}
		if fromTime < 0 {
			fromTime = 0
		}
		hasRange = true
	}
	if fromTime > 0 && throughTime > 0 && fromTime > throughTime {
		return 0, 0, false, fmt.Errorf("起始时间不得晚于结束时间")
	}
	return fromTime, throughTime, hasRange, nil
}

func (c memorySearchCursor) encode() string {
	body, _ := json.Marshal(c)
	return base64.RawURLEncoding.EncodeToString(body)
}

func decodeMemorySearchCursor(token, scope string) (*memorySearchCursor, error) {
	token = strings.TrimSpace(token)
	if token == "" {
		return nil, nil
	}
	invalid := fmt.Errorf("cursor 无效：请原样传回上一页结果里的 next_cursor（query 等筛选和排序参数不能改），或不传 cursor 从头检索")
	if len(token) > 1024 {
		return nil, invalid
	}
	body, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil {
		return nil, invalid
	}
	var cursor memorySearchCursor
	if json.Unmarshal(body, &cursor) != nil || cursor.Version != 1 || cursor.ID == "" || cursor.Scope != scope {
		return nil, invalid
	}
	return &cursor, nil
}

func (t *dianaMemoryTool) Run(ctx context.Context, input map[string]any) (string, error) {
	if t == nil || t.runtime == nil {
		return "", fmt.Errorf("memory runtime unavailable")
	}
	r := t.runtime
	r.mu.RLock()
	store := r.structuredMemory
	r.mu.RUnlock()
	if store == nil {
		return "", fmt.Errorf("记忆存储未配置")
	}
	op := strings.TrimSpace(configToolString(input, "operation"))
	text := strings.TrimSpace(configToolString(input, "query"))
	kind := strings.ToLower(strings.TrimSpace(configToolString(input, "kind")))
	order := strings.ToLower(strings.TrimSpace(configToolString(input, "order")))
	fromRaw := strings.TrimSpace(configToolString(input, "from_time"))
	throughRaw := strings.TrimSpace(configToolString(input, "through_time"))
	days := intFromAny(input["days"])
	hours := intFromAny(input["hours"])
	var id string
	var cursor *memorySearchCursor
	var fromTime, throughTime int64
	var hasTimeRange bool
	scopeFilter := strings.TrimSpace(configToolString(input, "scope"))
	var scope string
	limit := chatHistoryCount(input, "limit", 8)
	switch op {
	case "search":
		if len([]rune(text)) > 512 {
			return "", fmt.Errorf("query 必须不超过 512 字符")
		}
		if kind != "" {
			switch MemoryKind(kind) {
			case MemoryKindSummary, MemoryKindFact, MemoryKindPreference, MemoryKindEpisode, MemoryKindInstruction:
			default:
				return "", fmt.Errorf("kind 必须为 summary、fact、preference、episode 或 instruction")
			}
		}
		if order == "" {
			if text != "" {
				order = "relevance"
			} else {
				order = "newest"
			}
		}
		switch order {
		case "relevance", "newest", "oldest":
		default:
			return "", fmt.Errorf("order 必须为 relevance、newest 或 oldest")
		}
		if order == "relevance" && text == "" {
			return "", fmt.Errorf("order=relevance 需要提供 query；不传 query 时请用 newest 或 oldest")
		}
		hasFilter := scopeFilter != "" || text != "" || kind != "" || fromRaw != "" || throughRaw != "" || days > 0 || hours > 0 || strings.TrimSpace(configToolString(input, "order")) != ""
		if !hasFilter {
			return "", fmt.Errorf("search 至少提供 query、时间范围（from_time/days/hours）、kind 或 order=newest/oldest 之一")
		}
		scope = memorySearchScope(t.event, text, kind, order, fromRaw, throughRaw, days, hours)
		if scopeFilter != "" {
			scope += "/" + scopeFilter
		}
		var err error
		if cursor, err = decodeMemorySearchCursor(configToolString(input, "cursor"), scope); err != nil {
			return "", err
		}
	case "read":
		id = strings.TrimSpace(configToolString(input, "id"))
		if id == "" || len(id) > 128 {
			return "", fmt.Errorf("无效的记忆 ID")
		}
		text = ""
		limit = 1
	case "create", "update":
		return t.save(ctx, store, input, op)
	case "forget":
		return t.forget(ctx, store, strings.TrimSpace(configToolString(input, "id")), strings.TrimSpace(configToolString(input, "reason")))
	default:
		return "", fmt.Errorf("operation 必须为 search、read、create、update 或 forget")
	}
	query := r.memoryQueryForEvent(ctx, t.event, text, 0)
	if op == "read" {
		query.IDs = []string{id}
		query.MaxCandidates = 1
	} else {
		// 检索不设候选上限：自动注入只取 structuredMemoryLoadLimit 条候选、排序后最多给
		// 二十几条，工具要报真实总数、翻得完全部命中。
		query.Unlimited = true
		// 排序时间点钉进游标，续读用同一个时间点重排。去掉单调时钟读数：首页要是带着它
		// 算龄期，和续读时从游标还原的纯墙钟时间会差出零点几纳秒，得分对不上游标。
		query.Now = time.Unix(0, query.Now.UnixNano())
		if cursor != nil {
			query.Now = time.Unix(0, cursor.Now)
		}
		refUnix := t.event.Time
		if refUnix <= 0 {
			refUnix = query.Now.Unix()
		}
		var err error
		fromTime, throughTime, hasTimeRange, err = resolveMemorySearchTimeWindow(input, profileLocation(t.event.ProfileID), refUnix)
		if err != nil {
			return "", err
		}
		if cursor != nil && hasTimeRange {
			fromTime, throughTime = cursor.From, cursor.Through
		}
		if kind != "" {
			query.Kinds = []MemoryKind{MemoryKind(kind)}
		}
	}
	loadCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	items, err := store.ListStructuredMemories(loadCtx, query)
	if err != nil {
		return "", err
	}
	if op == "search" {
		if query.CrossGroup || len(query.CrossPlatformProfiles) > 0 {
			shared := query
			shared.SharedPublicOnly = true
			if extra, err := store.ListStructuredMemories(loadCtx, shared); err == nil {
				items = mergeRetrievedMemoryCandidates(items, extra)
			}
		}
		markLinkedMemorySubjects(query, items)
		if text != "" {
			items = r.expandMemoryAssociations(loadCtx, store, query, t.event, items)
			markLinkedMemorySubjects(query, items)
			items = rankStructuredMemoriesWith(items, t.event, text, query.Now, toolMemoryRank)
		}
		if kind != "" || hasTimeRange || scopeFilter != "" {
			filtered := items[:0]
			for _, item := range items {
				if scopeFilter != "" && MemoryAddressOf(item).Scope != scopeFilter {
					continue
				}
				if kind != "" && item.Kind != MemoryKind(kind) {
					continue
				}
				if hasTimeRange {
					ts := memoryItemEventUnix(item)
					if ts <= 0 || (fromTime > 0 && ts < fromTime) || (throughTime > 0 && ts > throughTime) {
						continue
					}
				}
				filtered = append(filtered, item)
			}
			items = filtered
		}
		if order == "newest" || order == "oldest" {
			sort.SliceStable(items, func(left, right int) bool {
				return memoryToolRanksBefore(order, items[left], items[right])
			})
		}
	}
	total := len(items)
	if cursor != nil {
		prev := StructuredMemoryItem{ID: cursor.ID, RetrievalScore: cursor.Score}
		if cursor.EventTime > 0 {
			prev.SourceEventTime = time.Unix(cursor.EventTime, 0)
		}
		rest := items[:0]
		for _, item := range items {
			if memoryToolRanksBefore(order, prev, item) {
				rest = append(rest, item)
			}
		}
		items = rest
	}
	entries := make([]memoryToolItem, 0, len(items))
	for _, item := range items {
		origin := "当前会话"
		if item.SourceSession != query.Session {
			origin = "同一机器人其他会话"
			for _, prefix := range query.CrossPlatformGroupPrefixes {
				if strings.HasPrefix(item.SourceSession, prefix) {
					origin = "其他平台群公共记忆"
				}
			}
		}
		// 谁的、什么时候记下的：不给这两样，模型只能把「早上吃了布洛芬」安到当前发言者头上、当成今天。
		// search 也给全文，不再截成片段；read 另外带证据和来源消息。
		address := MemoryAddressOf(item)
		switch address.Scope {
		case "global":
			origin = "当前机器人全局"
		case "persona":
			origin = "当前人设"
		case "user":
			origin = "用户"
		}
		foreign := sharedMemoryOrigin(item, t.event.ContextNamespace)
		if foreign != "" {
			origin = foreign + "（只读）"
		}
		entry := memoryToolItem{Scope: address.Scope, ID: item.ID, ExpiresAt: item.ExpiresAt, Kind: string(item.Kind), Topic: item.Topic, Subject: firstNonEmpty(strings.TrimSpace(item.SubjectName), strings.TrimSpace(item.SubjectUserID)), Recorded: memoryRecordedLabel(item.SourceEventTime, item.CreatedAt, time.Now()), Entity: item.Entity, Content: item.Content, Origin: origin, Version: item.Version, UpdatedAt: item.UpdatedAt, Reason: item.RetrievalReason}
		if op == "read" && foreign == "" {
			entry.Evidence = item.Evidence
			if item.SourceSession == query.Session && !strings.HasPrefix(item.SourceMessageID, "manual:") {
				entry.SourceMessageID = item.SourceMessageID
			}
		}
		entries = append(entries, entry)
	}
	const guidance = "检索范围遵循当前记忆开关；空结果可能是不存在、已失效、被新版替代或不可访问。旧记忆不代表当前事实，必要时核对；recorded 是记下的日期，内容里的时间说法相对那一天；记忆可能不完整，不能替代 chat_history 读完整原始聊天。"
	budget := agent.ToolOutputBudget(ctx)
	if budget <= 0 {
		budget = agent.ToolOutputMaxChars
	}
	orderLabel := "按相关度排"
	switch order {
	case "newest":
		orderLabel = "按时间从新到旧排"
	case "oldest":
		orderLabel = "按时间从旧到新排"
	}
	return marshalToolResultPage(ctx, len(entries), 0, limit, func(n int, _ toolResultPage) any {
		page := toolCursorPage{ReturnedCount: n, RemainingCount: len(entries) - n}
		if page.HasMore = page.RemainingCount > 0 && n > 0 && op == "search"; page.HasMore {
			last := items[n-1]
			nextCursor := memorySearchCursor{
				Version: 1, Now: query.Now.UnixNano(), ID: last.ID, Scope: scope,
			}
			if order == "relevance" {
				nextCursor.Score = last.RetrievalScore
			} else {
				nextCursor.EventTime = memoryItemEventUnix(last)
			}
			if hasTimeRange {
				nextCursor.From = fromTime
				nextCursor.Through = throughTime
			}
			page.NextCursor = nextCursor.encode()
			reason := ""
			if want := min(limit, len(entries)); n < want {
				reason = fmt.Sprintf("单次结果上限 %d 字只装下 %d 条，", budget, n)
			}
			page.PageNote = fmt.Sprintf("共命中 %d 条，%s，本页 %d 条，%s还剩 %d 条没给：传 cursor=next_cursor、其他参数不变接着读；没读完之前不要断言没有。",
				total, orderLabel, n, reason, page.RemainingCount)
		}
		return struct {
			Items []memoryToolItem `json:"items"`
			Total int              `json:"total"`
			toolCursorPage
			Guidance string `json:"guidance"`
		}{Items: entries[:n], Total: total, toolCursorPage: page, Guidance: guidance}
	})
}

// forget 删掉一条记错或过时的记忆。
//
// 记忆出错时以前只有本人开口门控才会删，旁人指出记错了，机器人只能口头认错，下一轮
// 这条照旧注入、照旧被当成事实。现在核实属实后能直接删，但谁都能删就成了给别人抹
// 记忆的口子，所以按群管的规矩限人：本人、机器人主人和管理员，本群约定谁都能撤（和
// 门控一致），其余只有本群群主、群管理员能删本群记下的记忆，身份实时向平台查。
func (t *dianaMemoryTool) forget(ctx context.Context, store StructuredMemoryStore, id, reason string) (string, error) {
	if id == "" || len(id) > 128 {
		return "", fmt.Errorf("无效的记忆 ID")
	}
	if reason == "" || len([]rune(reason)) > 200 {
		return "", fmt.Errorf("reason 必须为 1 到 200 字符：写清哪里记错了、怎么核实的")
	}
	forgetter, ok := store.(StructuredMemoryForgetStore)
	if !ok {
		return "", fmt.Errorf("当前记忆存储不支持删除")
	}
	r := t.runtime
	query := r.memoryQueryForEvent(ctx, t.event, "", 0)
	query.IDs = []string{id}
	query.MaxCandidates = 1
	loadCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	items, err := store.ListStructuredMemories(loadCtx, query)
	if err != nil {
		return "", err
	}
	if len(items) == 0 || items[0].ID != id {
		return "", fmt.Errorf("没找到这条记忆：可能已失效，或不在当前会话能访问的范围")
	}
	if err := t.authorizeMemoryChange(ctx, items[0], query.Session); err != nil {
		return "", err
	}
	forgotten, err := forgetter.ForgetStructuredMemory(ctx, id)
	if err != nil {
		return "", err
	}
	if !forgotten {
		return "", fmt.Errorf("这条记忆已经不是生效状态")
	}
	items[0].Status = MemoryStatusForgotten
	r.memoryEntityIndex.invalidateChanged(items[:1])
	needles := []string{items[0].Content}
	if items[0].ID != "" {
		needles = append(needles, "[memory_id="+items[0].ID+"]")
	}
	r.transcriptTurns.forget(replySessionKey(t.event), needles...)
	body, _ := json.Marshal(map[string]any{"ok": true, "id": id, "content": items[0].Content, "note": "已删除，之后不会再注入；同一件事以后有人重新说起，仍可能被重新记下。"})
	return string(body), nil
}

func (t *dianaMemoryTool) authorizeMemoryChange(ctx context.Context, item StructuredMemoryItem, session string) error {
	if sharedMemoryOrigin(item, t.event.ContextNamespace) != "" {
		return fmt.Errorf("跨平台共享的记忆只读，请在来源机器人上修改或删除")
	}
	speaker := strings.TrimSpace(t.event.UserID)
	if subject := strings.TrimSpace(item.SubjectUserID); subject != "" && subject == speaker {
		return nil
	}
	sameSession := strings.TrimSpace(item.SourceSession) == strings.TrimSpace(session)
	if policy := t.runtime.relationshipPolicy(ctx, t.event); policy.Owner || policy.Admin {
		return nil
	}
	denied := fmt.Errorf("当前发言者没有这个范围的写入权限。普通人只能改自己的记忆，群主和群管理员可代管本群记录，全局和人设限机器人管理账号")
	address := MemoryAddressOf(item)
	if address.Scope == "session" && strings.HasPrefix(item.ScopeKey, "@memory/") && t.event.Kind == EventKindPrivate && sameSession && item.SubjectUserID == "" {
		return nil
	}
	if address.Scope == "global" || address.Scope == "persona" || address.Scope == "user" {
		return denied
	}
	if !sameSession || t.event.Kind != EventKindGroup || strings.TrimSpace(t.event.GroupID) == "" {
		return denied
	}
	role, err := t.runtime.liveGroupRole(ctx, t.event, t.event.GroupID, speaker)
	if err != nil {
		return fmt.Errorf("无法确认你在本群的身份，暂不改动：%w", err)
	}
	if !GroupRoleCanConfigure(role) {
		return denied
	}
	return nil
}

func (t *dianaMemoryTool) save(ctx context.Context, store StructuredMemoryStore, input map[string]any, op string) (string, error) {
	writer, ok := store.(ManualMemoryStore)
	if !ok {
		return "", fmt.Errorf("当前存储不支持手动写入长期记忆")
	}
	event := t.event
	if strings.TrimSpace(event.UserID) == "" || (event.Kind != EventKindGroup && event.Kind != EventKindPrivate) ||
		(event.Kind == EventKindGroup && event.GroupID == "") {
		return "", fmt.Errorf("缺少有效的发言者或会话")
	}
	str := func(k string) string { return strings.TrimSpace(configToolString(input, k)) }
	w := ManualMemoryWrite{ProfileID: strings.TrimSpace(event.ContextNamespace), SubjectUserID: event.UserID, SubjectName: event.SenderNameOrID(), Event: &event, Kind: MemoryKindFact, ID: str("id")}
	target := stripAccountIDMarkup(str("target_user_id"))
	var previousContent string
	if op == "update" {
		if w.ID == "" || len(w.ID) > 128 {
			return "", fmt.Errorf("请先搜索要修改的记忆 ID")
		}
		q := t.runtime.memoryQueryForEvent(ctx, event, "", 1)
		q.IDs = []string{w.ID}
		items, err := store.ListStructuredMemories(ctx, q)
		if err != nil {
			return "", err
		}
		if len(items) != 1 || items[0].ID != w.ID {
			return "", ErrMemoryRevision
		}
		old := items[0]
		if old.Kind == MemoryKindSummary || old.Kind == MemoryKindThread || (target != "" && target != old.SubjectUserID) {
			return "", fmt.Errorf("不能修改摘要、会话状态或记忆归属")
		}
		if err := t.authorizeMemoryChange(ctx, old, q.Session); err != nil {
			return "", err
		}
		if scope := str("scope"); scope != "" && scope != MemoryAddressOf(old).Scope {
			return "", fmt.Errorf("修改时不能变更记忆范围")
		}
		if strings.HasPrefix(old.ScopeKey, "@memory/") {
			w.Address = MemoryAddressOf(old)
		}
		w.SubjectUserID, w.SubjectName = old.SubjectUserID, old.SubjectName
		w.Topic, w.Content, w.Kind, w.ExpiresAt = old.Topic, old.Content, old.Kind, old.ExpiresAt
		previousContent = old.Content
		if str("topic") == "" && str("content") == "" && str("kind") == "" && str("expires_at") == "" && input["retention_days"] == nil {
			return "", fmt.Errorf("请提供要修改的内容或有效期")
		}
	} else {
		if w.ID != "" {
			return "", fmt.Errorf("新增记忆不填 id，修改已有记忆请用 update")
		}
		scope := str("scope")
		if scope != "" && scope != "user" {
			if target != "" {
				return "", fmt.Errorf("共享记忆不填 target_user_id")
			}
			w.SubjectUserID, w.SubjectName = "", ""
			w.Address.Scope = scope
			switch scope {
			case "global":
			case "persona":
				w.Address.Target = MemoryPersonaID(t.runtime.effectiveConfigForEvent(event).SystemPrompt)
			case "group":
				if event.Kind != EventKindGroup {
					return "", fmt.Errorf("只有群聊可以记本群约定")
				}
				w.Address.Target = event.GroupID
			case "session":
				w.Address.Target = "private:" + event.UserID
				if event.Kind == EventKindGroup {
					w.Address.Target = "group:" + event.GroupID
				}
			default:
				return "", fmt.Errorf("未知记忆范围")
			}
			if err := t.authorizeMemoryChange(ctx, StructuredMemoryItem{ScopeKey: w.Address.Key(w.ProfileID), SourceSession: sessionKey(event)}, sessionKey(event)); err != nil {
				return "", err
			}
		} else if target != "" && target != event.UserID {
			if err := t.authorizeMemoryChange(ctx, StructuredMemoryItem{SubjectUserID: target, Visibility: MemoryVisibility(scope), SourceSession: sessionKey(event)}, sessionKey(event)); err != nil {
				return "", err
			}
			w.SubjectUserID, w.SubjectName = target, ""
		}
		if scope == "user" {
			w.Address = MemoryAddress{Scope: "user", Target: w.SubjectUserID}
		}
	}
	if input["topic"] != nil {
		w.Topic = str("topic")
	}
	if input["content"] != nil {
		w.Content = str("content")
	}
	if str("kind") != "" {
		w.Kind = MemoryKind(str("kind"))
	}
	now := time.Now()
	if input["retention_days"] != nil {
		days := intFromAny(input["retention_days"])
		if n, ok := input["retention_days"].(float64); ok && n != float64(days) {
			return "", fmt.Errorf("retention_days 必须是整数天")
		}
		if days < 1 || days > 3650 || str("expires_at") != "" {
			return "", fmt.Errorf("retention_days 需为 1 到 3650 天，不能和 expires_at 同时填写")
		}
		w.ExpiresAt = now.Add(time.Duration(days) * 24 * time.Hour)
	} else if str("expires_at") == "never" {
		w.ExpiresAt = time.Time{}
	} else if input["expires_at"] != nil {
		seconds, _, ok := chatHistoryTimeValue(input, "expires_at", profileLocation(event.ProfileID))
		if !ok {
			return "", fmt.Errorf("expires_at 格式无效，请指定到期时间或 never")
		}
		w.ExpiresAt = time.Unix(seconds, 0)
	}
	if err := w.Validate(now); err != nil {
		return "", err
	}
	saved, err := writer.SaveManualMemory(ctx, w)
	if err != nil {
		return "", err
	}
	if w.ID != "" {
		t.runtime.transcriptTurns.forget(replySessionKey(event), previousContent, "[memory_id="+w.ID+"]")
	}
	out, err := json.Marshal(struct {
		OK        bool      `json:"ok"`
		ID        string    `json:"id"`
		ExpiresAt time.Time `json:"expires_at,omitzero"`
	}{true, saved.ID, saved.ExpiresAt})
	return string(out), err
}
