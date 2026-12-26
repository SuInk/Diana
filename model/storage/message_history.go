// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/SuInk/diana/model/assistant"

	"github.com/google/uuid"
)

const (
	defaultMessageHistoryLimit = 20
	// Prompt history candidates are loaded from a token-derived limit. Keep this
	// ceiling high enough for large windows containing many short chat messages;
	// the assistant still applies its token budget before constructing a prompt.
	maxMessageHistoryLimit = 4096
)

var _ assistant.MessageSearchExtraRevisionStore = (*SQLiteStore)(nil)
var _ assistant.MessageHistoryRevisionStore = (*SQLiteStore)(nil)

// AppendMessageEvent persists an inbound message event for later context recovery.
func (s *SQLiteStore) AppendMessageEvent(ctx context.Context, session string, event assistant.MessageEvent) error {
	_, _, err := s.AppendMessageEventRevision(ctx, session, event)
	return err
}

// AppendMessageEventRevision persists event and returns the revision that is
// current after the guarded upsert. written=false means a newer edit was
// already durable and rejected this worker's older snapshot.
func (s *SQLiteStore) AppendMessageEventRevision(ctx context.Context, session string, event assistant.MessageEvent) (assistant.MessageEvent, bool, error) {
	defer s.observeStorage(ctx, "AppendMessageEvent", "write")()
	if s == nil || s.db == nil {
		return event, false, nil
	}
	session = strings.TrimSpace(session)
	if session == "" {
		return event, false, nil
	}
	payload, err := json.Marshal(event)
	if err != nil {
		return assistant.MessageEvent{}, false, err
	}
	eventTime := event.Time
	if eventTime <= 0 {
		eventTime = time.Now().Unix()
	}
	text := strings.TrimSpace(assistant.PlainText(event.Segments))
	if text == "" {
		text = strings.TrimSpace(event.RawMessage)
	}
	tx, err := s.beginWriteTx(ctx, "AppendMessageEvent")
	if err != nil {
		return assistant.MessageEvent{}, false, fmt.Errorf("begin message history append: %w", err)
	}
	defer observeTransaction("AppendMessageEvent")()
	defer func() { _ = tx.Rollback() }()
	id, err := resolveMessageEventID(ctx, tx, session, event)
	if err != nil {
		return assistant.MessageEvent{}, false, err
	}
	writeResult, err := tx.ExecContext(ctx, `
INSERT INTO message_events (id, session, kind, profile_id, group_id, user_id, message_id, sender_name, event_time, text, payload, created_at, context_generation)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, `+contextGenerationForEventSQL+`)
ON CONFLICT(id) DO UPDATE SET
  kind=excluded.kind,
  profile_id=excluded.profile_id,
  group_id=excluded.group_id,
  user_id=excluded.user_id,
  message_id=excluded.message_id,
  sender_name=excluded.sender_name,
  event_time=CASE
    WHEN COALESCE(json_extract(excluded.payload, '$.edited'), 0) = 1 THEN message_events.event_time
    ELSE excluded.event_time
  END,
  text=excluded.text,
  payload=excluded.payload,
  created_at=CASE
    WHEN COALESCE(json_extract(excluded.payload, '$.edited'), 0) = 1 THEN message_events.created_at
    ELSE excluded.created_at
  END
WHERE
  (
    COALESCE(json_extract(excluded.payload, '$.edited'), 0) = 0
    AND COALESCE(json_extract(message_events.payload, '$.edited'), 0) = 0
  )
  OR
  (
    COALESCE(json_extract(excluded.payload, '$.edited'), 0) = 1
    AND (
      COALESCE(json_extract(message_events.payload, '$.edited'), 0) = 0
      OR (
        COALESCE(json_extract(excluded.payload, '$.telegram_update_id'), 0) > 0
        AND COALESCE(json_extract(message_events.payload, '$.telegram_update_id'), 0) > 0
        AND json_extract(excluded.payload, '$.telegram_update_id') = json_extract(message_events.payload, '$.telegram_update_id')
      )
      OR (
        COALESCE(json_extract(excluded.payload, '$.edit_time'), 0) > 0
        AND COALESCE(json_extract(message_events.payload, '$.edit_time'), 0) = 0
      )
      OR (
        COALESCE(json_extract(excluded.payload, '$.edit_time'), 0) > 0
        AND COALESCE(json_extract(message_events.payload, '$.edit_time'), 0) > 0
        AND json_extract(excluded.payload, '$.edit_time') > json_extract(message_events.payload, '$.edit_time')
      )
      OR (
        COALESCE(json_extract(excluded.payload, '$.edit_time'), 0) = COALESCE(json_extract(message_events.payload, '$.edit_time'), 0)
        AND (
          COALESCE(json_extract(message_events.payload, '$.telegram_update_id'), 0) = 0
          OR (
            COALESCE(json_extract(excluded.payload, '$.telegram_update_id'), 0) > 0
            AND COALESCE(json_extract(message_events.payload, '$.telegram_update_id'), 0) > 0
            AND json_extract(excluded.payload, '$.telegram_update_id') >= json_extract(message_events.payload, '$.telegram_update_id')
          )
        )
      )
    )
  )
`, id, session, string(event.Kind), strings.TrimSpace(event.ProfileID), event.GroupID, event.UserID, event.MessageID, event.SenderName, eventTime, text, string(payload), time.Now().UTC().Format(time.RFC3339Nano), eventTime, session)
	if err != nil {
		return assistant.MessageEvent{}, false, err
	}
	written, err := writeResult.RowsAffected()
	if err != nil {
		return assistant.MessageEvent{}, false, err
	}
	if written == 0 {
		// An already claimed worker can finish preprocessing an older snapshot
		// after a Telegram edit has updated the row. Keep the current payload and
		// every derived index on the newer revision.
		var currentPayload string
		if err := tx.QueryRowContext(ctx, `SELECT payload FROM message_events WHERE id = ?`, id).Scan(&currentPayload); err != nil {
			return assistant.MessageEvent{}, false, fmt.Errorf("load current message revision: %w", err)
		}
		var current assistant.MessageEvent
		if err := json.Unmarshal([]byte(currentPayload), &current); err != nil {
			return assistant.MessageEvent{}, false, fmt.Errorf("decode current message revision: %w", err)
		}
		return current, false, nil
	}
	// 检索 token 要在 Go 侧切分，触发器做不到，所以写入后同步一次索引。
	// 同一条消息重复入库时 search_extra 保持原值（图片描述是后到的，不能被覆盖掉）。
	var extra sql.NullString
	if err := tx.QueryRowContext(ctx, `SELECT search_extra FROM message_events WHERE id = ?`, id).Scan(&extra); err != nil {
		return assistant.MessageEvent{}, false, fmt.Errorf("load message search extra: %w", err)
	}
	if err := s.indexMessageHistoryRowTx(tx, id, event.SenderName, event.UserID, text, strings.TrimSpace(extra.String)); err != nil {
		return assistant.MessageEvent{}, false, fmt.Errorf("index message history: %w", err)
	}
	if err := recordMessageSpeakerTx(ctx, tx, session, event, eventTime); err != nil {
		return assistant.MessageEvent{}, false, fmt.Errorf("record message speaker: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return assistant.MessageEvent{}, false, fmt.Errorf("commit message history append: %w", err)
	}
	if err := s.indexStickerAssets(ctx, session, event); err != nil {
		return assistant.MessageEvent{}, false, fmt.Errorf("index sticker assets: %w", err)
	}
	return event, true, nil
}

// SaveMessageSearchExtra 记录一条消息「正文之外还能被搜到的文本」，目前是图片
// 描述。描述由后台视觉调用异步生成，消息早就落库了，所以只能事后补写；写完立刻
// 重建这一行的检索索引，否则新描述要等下次消息更新才进得去。
func (s *SQLiteStore) SaveMessageSearchExtra(ctx context.Context, session, messageID, extra string) error {
	defer s.observeStorage(ctx, "SaveMessageSearchExtra", "write")()
	if s == nil || s.db == nil {
		return nil
	}
	session, messageID = strings.TrimSpace(session), strings.TrimSpace(messageID)
	extra = strings.TrimSpace(extra)
	if session == "" || messageID == "" || extra == "" {
		return nil
	}
	var (
		id     string
		sender sql.NullString
		userID sql.NullString
		text   sql.NullString
	)
	err := s.eventReader().QueryRowContext(ctx, `
SELECT id, sender_name, user_id, text
FROM message_events
WHERE session = ? AND message_id = ?
ORDER BY event_time DESC, created_at DESC
LIMIT 1
`, session, messageID).Scan(&id, &sender, &userID, &text)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return fmt.Errorf("load message for search extra: %w", err)
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE message_events SET search_extra = ? WHERE id = ?`, extra, id); err != nil {
		return fmt.Errorf("save message search extra: %w", err)
	}
	s.indexMessageHistoryRow(id, sender.String, userID.String, text.String, extra)
	return nil
}

// SaveMessageSearchExtraIfMediaCurrent is the revision-aware form used by
// background image-description jobs. The media comparison and write share one
// transaction, so an edit cannot replace/remove the image between the check and
// the search_extra update. The current payload is returned for semantic indexing
// because its caption may have changed while the image stayed the same.
func (s *SQLiteStore) SaveMessageSearchExtraIfMediaCurrent(ctx context.Context, session string, expected assistant.MessageEvent, extra string) (assistant.MessageEvent, bool, error) {
	defer s.observeStorage(ctx, "SaveMessageSearchExtraIfMediaCurrent", "write")()
	if s == nil || s.db == nil {
		return assistant.MessageEvent{}, false, nil
	}
	session = strings.TrimSpace(session)
	messageID := strings.TrimSpace(expected.MessageID)
	extra = strings.TrimSpace(extra)
	expectedRevision := assistant.MessageSearchMediaRevision(expected)
	if session == "" || messageID == "" || extra == "" || expectedRevision == "" {
		return assistant.MessageEvent{}, false, nil
	}
	tx, err := s.beginWriteTx(ctx, "SaveMessageSearchExtraIfMediaCurrent")
	if err != nil {
		return assistant.MessageEvent{}, false, fmt.Errorf("begin message search extra update: %w", err)
	}
	defer observeTransaction("SaveMessageSearchExtraIfMediaCurrent")()
	defer func() { _ = tx.Rollback() }()

	var (
		id      string
		sender  sql.NullString
		userID  sql.NullString
		text    sql.NullString
		payload string
	)
	err = tx.QueryRowContext(ctx, `
SELECT id, sender_name, user_id, text, payload
FROM message_events
WHERE session = ? AND message_id = ?
ORDER BY event_time DESC, created_at DESC
LIMIT 1
`, session, messageID).Scan(&id, &sender, &userID, &text, &payload)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return assistant.MessageEvent{}, false, nil
		}
		return assistant.MessageEvent{}, false, fmt.Errorf("load message for revision-aware search extra: %w", err)
	}
	var current assistant.MessageEvent
	if err := json.Unmarshal([]byte(payload), &current); err != nil {
		return assistant.MessageEvent{}, false, fmt.Errorf("decode message for revision-aware search extra: %w", err)
	}
	if assistant.MessageSearchMediaRevision(current) != expectedRevision {
		return current, false, nil
	}
	if _, err := tx.ExecContext(ctx, `UPDATE message_events SET search_extra = ? WHERE id = ?`, extra, id); err != nil {
		return assistant.MessageEvent{}, false, fmt.Errorf("save revision-aware message search extra: %w", err)
	}
	if err := s.indexMessageHistoryRowTx(tx, id, sender.String, userID.String, text.String, extra); err != nil {
		return assistant.MessageEvent{}, false, fmt.Errorf("index revision-aware message search extra: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return assistant.MessageEvent{}, false, fmt.Errorf("commit revision-aware message search extra: %w", err)
	}
	return current, true, nil
}

// ListRecentMessageEvents returns recent message events in chronological order.
func (s *SQLiteStore) ListRecentMessageEvents(ctx context.Context, session string, limit int) ([]assistant.MessageEvent, error) {
	return s.listRecentMessageEvents(ctx, session, limit, false)
}

// ListContextMessageEvents excludes history from before the last context reset.
// Explicit history tools keep using ListRecentMessageEvents.
func (s *SQLiteStore) ListContextMessageEvents(ctx context.Context, session string, limit int) ([]assistant.MessageEvent, error) {
	return s.listRecentMessageEvents(ctx, session, limit, true)
}

func (s *SQLiteStore) listRecentMessageEvents(ctx context.Context, session string, limit int, contextOnly bool) ([]assistant.MessageEvent, error) {
	defer s.observeStorage(ctx, "ListRecentMessageEvents", "read")()
	if s == nil || s.db == nil {
		return nil, nil
	}
	session = strings.TrimSpace(session)
	if session == "" {
		return nil, nil
	}
	limit = normalizeMessageHistoryLimit(limit)
	rows, err := s.eventReader().QueryContext(ctx, `
SELECT payload
FROM message_events
WHERE session = ? AND kind != ?
  AND (? = 0 OR context_generation = COALESCE((SELECT generation FROM session_contexts WHERE session = ?), 0))
ORDER BY event_time DESC, created_at DESC, id DESC
LIMIT ?
`, session, string(assistant.EventKindNotice), contextOnly, session, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	reversed := make([]assistant.MessageEvent, 0, limit)
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var event assistant.MessageEvent
		if err := json.Unmarshal([]byte(raw), &event); err != nil {
			return nil, fmt.Errorf("decode message event: %w", err)
		}
		reversed = append(reversed, event)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i, j := 0, len(reversed)-1; i < j; i, j = i+1, j-1 {
		reversed[i], reversed[j] = reversed[j], reversed[i]
	}
	return reversed, nil
}

// ListRecentStickerEvents provides the sticker plugin's bounded, read-only history view.
// Shared mode stays inside one context namespace or bot profile. It needs no sticker-specific
// table because image segments are already durable.
func (s *SQLiteStore) ListRecentStickerEvents(ctx context.Context, query assistant.StickerHistoryQuery) ([]assistant.MessageEvent, error) {
	if s == nil || s.db == nil {
		return nil, nil
	}
	query.Session = strings.TrimSpace(query.Session)
	query.ContextNamespace = strings.TrimSpace(query.ContextNamespace)
	query.ProfileID = strings.TrimSpace(query.ProfileID)
	limit := normalizeMessageHistoryLimit(query.Limit)
	current, err := s.queryRecentStickerEvents(ctx, "session = ?", []any{query.Session}, limit)
	if err != nil || (!query.ShareGroups && !query.SharePrivate) {
		return current, err
	}

	boundary := ""
	args := make([]any, 0, 4)
	switch {
	case query.ContextNamespace != "":
		boundary = "session LIKE ? ESCAPE '\\'"
		args = append(args, escapeMessageHistoryLike(query.ContextNamespace+":")+"%")
	case query.ProfileID != "":
		boundary = "profile_id = ?"
		args = append(args, query.ProfileID)
	default:
		return current, nil
	}
	args = append(args, query.Session)
	scopes := make([]string, 0, 2)
	if query.ShareGroups {
		scopes = append(scopes, "kind = ?")
		args = append(args, string(assistant.EventKindGroup))
	}
	if query.SharePrivate {
		scopes = append(scopes, "kind = ?")
		args = append(args, string(assistant.EventKindPrivate))
	}
	shared, err := s.queryRecentStickerEvents(ctx, boundary+" AND session != ? AND ("+strings.Join(scopes, " OR ")+")", args, limit)
	if err != nil {
		return nil, err
	}
	return append(current, shared...), nil
}

func (s *SQLiteStore) queryRecentStickerEvents(ctx context.Context, where string, args []any, limit int) ([]assistant.MessageEvent, error) {
	defer s.observeStorage(ctx, "queryRecentStickerEvents", "read")()
	args = append(args, string(assistant.EventKindNotice), limit)
	rows, err := s.eventReader().QueryContext(ctx, `
SELECT payload
FROM message_events
WHERE `+where+` AND kind != ?
ORDER BY event_time DESC, created_at DESC, id DESC
LIMIT ?
`, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	events := make([]assistant.MessageEvent, 0, limit)
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var event assistant.MessageEvent
		if err := json.Unmarshal([]byte(raw), &event); err != nil {
			return nil, fmt.Errorf("decode sticker message event: %w", err)
		}
		events = append(events, event)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for left, right := 0, len(events)-1; left < right; left, right = left+1, right-1 {
		events[left], events[right] = events[right], events[left]
	}
	return events, nil
}

// RecentMessageWindowStart 用会话时间覆盖索引定位第 limit 条消息。同秒消息保留在
// 同一侧，未向量化的消息也占一条。向量检索、按账号补查和前后文共用这个下界。
func (s *SQLiteStore) RecentMessageWindowStart(ctx context.Context, session string, from, through int64, limit int) (int64, error) {
	if limit <= 0 {
		return from, nil
	}
	var cutoff int64
	err := s.eventReader().QueryRowContext(ctx, `
SELECT event_time FROM message_events
WHERE session = ? AND event_time BETWEEN ? AND ?
ORDER BY event_time DESC LIMIT 1 OFFSET ?`, session, from, through, limit-1).Scan(&cutoff)
	if errors.Is(err, sql.ErrNoRows) {
		return from, nil
	}
	return cutoff, err
}

// ListMessageEventsBetween returns the complete persisted timeline inside a
// semantic time window. Callers are responsible for ranking a bounded set of
// candidates before sending anything to an LLM.
func (s *SQLiteStore) ListMessageEventsBetween(ctx context.Context, session string, fromTime, throughTime int64) ([]assistant.MessageEvent, error) {
	defer s.observeStorage(ctx, "ListMessageEventsBetween", "read")()
	if s == nil || s.db == nil {
		return nil, nil
	}
	session = strings.TrimSpace(session)
	if session == "" {
		return nil, nil
	}
	if fromTime < 0 {
		fromTime = 0
	}
	if throughTime <= 0 {
		throughTime = time.Now().Unix()
	}
	if fromTime > throughTime {
		fromTime, throughTime = throughTime, fromTime
	}
	rows, err := s.eventReader().QueryContext(ctx, `
SELECT payload
FROM message_events
WHERE session = ?
  AND kind != ?
  AND event_time BETWEEN ? AND ?
ORDER BY event_time ASC, created_at ASC, id ASC
`, session, string(assistant.EventKindNotice), fromTime, throughTime)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	events := make([]assistant.MessageEvent, 0)
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var event assistant.MessageEvent
		if err := json.Unmarshal([]byte(raw), &event); err != nil {
			return nil, fmt.Errorf("decode message event: %w", err)
		}
		events = append(events, event)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return events, nil
}

// SearchMessageEvents performs a bounded database-side search over durable
// history. Cross-session searches are restricted to an explicit session prefix
// supplied by the runtime, so records from another bot namespace cannot leak in.
func (s *SQLiteStore) SearchMessageEvents(ctx context.Context, query assistant.MessageHistorySearchQuery) ([]assistant.MessageEvent, int, error) {
	defer s.observeStorage(ctx, "SearchMessageEvents", "read")()
	if s == nil || s.db == nil {
		return nil, 0, nil
	}
	query.Session = strings.TrimSpace(query.Session)
	query.SessionPrefix = strings.TrimSpace(query.SessionPrefix)
	query.Text = strings.TrimSpace(query.Text)
	senders := make([]string, 0, len(query.SenderUserIDs))
	for _, id := range query.SenderUserIDs {
		if id = strings.TrimSpace(id); id != "" {
			senders = append(senders, id)
		}
	}
	if (query.Text == "" && len(senders) == 0) || (!query.CrossSession && query.Session == "") || (query.CrossSession && query.SessionPrefix == "") {
		return nil, 0, nil
	}
	if query.FromTime < 0 {
		query.FromTime = 0
	}
	if query.ThroughTime <= 0 {
		query.ThroughTime = time.Now().Unix()
	}
	if query.FromTime > query.ThroughTime {
		query.FromTime, query.ThroughTime = query.ThroughTime, query.FromTime
	}
	limit := normalizeMessageHistoryLimit(query.Limit)

	searchable := `LOWER(COALESCE(sender_name, '') || CHAR(10) || COALESCE(user_id, '') || CHAR(10) || COALESCE(message_id, '') || CHAR(10) || COALESCE(group_id, '') || CHAR(10) || COALESCE(text, '') || CHAR(10) || COALESCE(search_extra, '') || CHAR(10) || payload)`
	where := `kind != ? AND event_time BETWEEN ? AND ?`
	args := []any{string(assistant.EventKindNotice), query.FromTime, query.ThroughTime}
	if query.CrossSession {
		// 跨对话检索除了前缀下的群（主人另加私聊前缀），还包括当前对话本身：私聊不在
		// 群前缀下，以前跨群检索反而搜不到这个私聊里说过的话。
		prefixes := crossSessionPrefixes(query.SessionPrefix, query.ExtraSessionPrefixes)
		parts := make([]string, 0, len(prefixes)+1)
		for _, prefix := range prefixes {
			parts = append(parts, `session LIKE ? ESCAPE '\'`)
			args = append(args, escapeMessageHistoryLike(prefix)+"%")
		}
		if query.Session != "" && !hasAnySessionPrefix(query.Session, prefixes) {
			parts = append(parts, `session = ?`)
			args = append(args, query.Session)
		}
		where += ` AND (` + strings.Join(parts, ` OR `) + `)`
		if sessions := nonEmptySessions(query.Sessions); len(sessions) > 0 {
			where += ` AND session IN (` + placeholders(len(sessions)) + `)`
			for _, session := range sessions {
				args = append(args, session)
			}
		}
	} else {
		where += ` AND session = ?`
		args = append(args, query.Session)
	}
	if strings.TrimSpace(query.ExcludeSession) != "" {
		where += ` AND session != ?`
		args = append(args, strings.TrimSpace(query.ExcludeSession))
	}
	if len(senders) > 0 {
		where += ` AND user_id IN (?` + strings.Repeat(`, ?`, len(senders)-1) + `)`
		for _, id := range senders {
			args = append(args, id)
		}
	}
	// 只按发言人查、不带关键词：直接按时间翻这些人的消息，走 user_id+event_time 索引。
	if query.Text == "" {
		return s.listMessageEventsWhere(ctx, where, args, limit, query.Sort, query.Offset)
	}
	terms := historySearchTerms(query)
	// 多个词按时间排序时，只按时间排会让只提到其中一个常见词的消息把真正同时
	// 提到几个词的那条埋没：「DeepSeek harness」按 OR 命中五百多条，逐页翻时间线
	// 翻不到。这里先按命中了几个词分档，档内仍按时间，总数和翻页口径不变。
	var words []string
	if query.Sort == "oldest" || query.Sort == "newest" {
		words = historySearchWords(query.Text, terms)
	}
	if s.historyFTS {
		if events, total, ok, err := s.searchMessageEventsFTS(ctx, where, args, terms, words, limit, query.Sort, query.Offset); ok {
			return events, total, err
		}
	}
	matchParts := make([]string, 0, len(terms))
	for _, term := range terms {
		matchParts = append(matchParts, searchable+` LIKE ? ESCAPE '\'`)
		args = append(args, "%"+escapeMessageHistoryLike(term)+"%")
	}
	where += ` AND (` + strings.Join(matchParts, ` OR `) + `)`

	// 总数和各分档词的命中量一次扫完，命中量用来给同档消息按词的稀有程度排。
	countSQL := `SELECT COUNT(*)`
	countArgs := make([]any, 0, len(words)+len(args))
	for _, word := range words {
		countSQL += `, COALESCE(SUM(CASE WHEN ` + searchable + ` LIKE ? ESCAPE '\' THEN 1 ELSE 0 END), 0)`
		countArgs = append(countArgs, "%"+escapeMessageHistoryLike(word)+"%")
	}
	countArgs = append(countArgs, args...)
	var total int
	wordHits := make([]int, len(words))
	dest := []any{&total}
	for index := range wordHits {
		dest = append(dest, &wordHits[index])
	}
	if err := s.eventReader().QueryRowContext(ctx, countSQL+` FROM message_events WHERE `+where, countArgs...).Scan(dest...); err != nil {
		return nil, 0, err
	}
	scoreParts := make([]string, 0, len(terms))
	scoreArgs := make([]any, 0, len(terms))
	for index, term := range terms {
		weight := 1
		if index == 0 {
			weight = 8
		}
		scoreParts = append(scoreParts, fmt.Sprintf(`CASE WHEN %s LIKE ? ESCAPE '\' THEN %d ELSE 0 END`, searchable, weight))
		scoreArgs = append(scoreArgs, "%"+escapeMessageHistoryLike(term)+"%")
	}
	rowArgs := append(append([]any(nil), args...), scoreArgs...)
	order := `(` + strings.Join(scoreParts, ` + `) + `) DESC, event_time DESC, created_at DESC, id DESC`
	if query.Sort == "oldest" || query.Sort == "newest" {
		order = historyChronologicalOrder(query.Sort, "")
		rowArgs = append([]any(nil), args...)
		if len(words) > 0 {
			weights := historyTierRarityWeights(wordHits)
			tierParts := make([]string, 0, len(words))
			rarityParts := make([]string, 0, len(words))
			var rarityArgs []any
			for index, word := range words {
				like := "%" + escapeMessageHistoryLike(word) + "%"
				tierParts = append(tierParts, `CASE WHEN `+searchable+` LIKE ? ESCAPE '\' THEN 1 ELSE 0 END`)
				rarityParts = append(rarityParts, fmt.Sprintf(`CASE WHEN %s LIKE ? ESCAPE '\' THEN %d ELSE 0 END`, searchable, weights[index]))
				rowArgs = append(rowArgs, like)
				rarityArgs = append(rarityArgs, like)
			}
			rowArgs = append(rowArgs, rarityArgs...)
			order = `(` + strings.Join(tierParts, ` + `) + `) DESC, (` + strings.Join(rarityParts, ` + `) + `) DESC, ` + order
		}
	}
	rowArgs = append(rowArgs, limit, max(0, query.Offset))
	rows, err := s.eventReader().QueryContext(ctx, `
SELECT payload
FROM message_events
WHERE `+where+`
ORDER BY `+order+`
LIMIT ? OFFSET ?`, rowArgs...)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = rows.Close() }()
	events := make([]assistant.MessageEvent, 0, min(limit, total))
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, 0, err
		}
		var event assistant.MessageEvent
		if err := json.Unmarshal([]byte(raw), &event); err != nil {
			return nil, 0, fmt.Errorf("decode message event: %w", err)
		}
		events = append(events, event)
	}
	return events, total, rows.Err()
}

func (s *SQLiteStore) listMessageEventsWhere(ctx context.Context, where string, args []any, limit int, sort string, offset int) ([]assistant.MessageEvent, int, error) {
	var total int
	if err := s.eventReader().QueryRowContext(ctx, `SELECT COUNT(*) FROM message_events WHERE `+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	if sort != "oldest" {
		sort = "newest"
	}
	rows, err := s.eventReader().QueryContext(ctx, `SELECT payload FROM message_events WHERE `+where+` ORDER BY `+historyChronologicalOrder(sort, "")+` LIMIT ? OFFSET ?`,
		append(append([]any(nil), args...), limit, max(0, offset))...)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = rows.Close() }()
	events := make([]assistant.MessageEvent, 0, min(limit, total))
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, 0, err
		}
		var event assistant.MessageEvent
		if err := json.Unmarshal([]byte(raw), &event); err != nil {
			return nil, 0, fmt.Errorf("decode message event: %w", err)
		}
		events = append(events, event)
	}
	return events, total, rows.Err()
}

func historySearchTerms(query assistant.MessageHistorySearchQuery) []string {
	seen := make(map[string]struct{})
	terms := make([]string, 0, min(49, len(query.Terms)+1))
	add := func(term string) {
		term = strings.TrimSpace(strings.ToLower(term))
		if len([]rune(term)) < 2 {
			return
		}
		if _, ok := seen[term]; ok {
			return
		}
		seen[term] = struct{}{}
		terms = append(terms, term)
	}
	add(strings.Join(strings.Fields(query.Text), ""))
	for _, term := range query.Terms {
		add(term)
	}
	for _, term := range strings.Fields(query.Text) {
		add(term)
	}
	if len(terms) == 0 {
		terms = append(terms, strings.ToLower(strings.TrimSpace(query.Text)))
	}
	if len(terms) > 49 {
		terms = terms[:49]
	}
	return terms
}

// historySearchWords 取查询里按空格分开的词，用来给按时间排序的结果按命中词数
// 分档。只有一个词时，若检索还带着从它拆出的子词（工具层的 Terms），也按这一个词
// 分档：「ai味」会拆出「ai」，两者 OR 起来按时间排，几千条只提到 ai 的新消息会把
// 真正说「AI 味」的那几条埋到翻不到的地方（11-20 生产上查「去ai味」的链接，命中
// 5945 条、前几页全是只带 ai 的）。没有子词的单个词分档没有意义，返回 nil。
func historySearchWords(text string, terms []string) []string {
	seen := make(map[string]struct{})
	var words []string
	for _, word := range strings.Fields(strings.ToLower(text)) {
		if len([]rune(word)) < 2 || messageHistoryIndexTokens(word) == "" {
			continue
		}
		if _, ok := seen[word]; ok {
			continue
		}
		seen[word] = struct{}{}
		words = append(words, word)
		if len(words) == maxHistorySearchTierWords {
			break
		}
	}
	if len(words) == 1 && len(terms) > 1 {
		return words
	}
	if len(words) < 2 {
		return nil
	}
	return words
}

// historyTierRarityWeights 按各分档词的命中量给权重：命中越少的词权重越高，最少的
// 那个得 len(hits)，命中量相同的词权重相同。分档先比命中了几个词，同档内再比这个
// 权重之和：「nhentai 链接」里只带「链接」的几百条截图摘要比只带 nhentai 的那十来
// 条更新，只按时间排时后者全被压到后几页（生产 2026-12-16 找群友 11/6 发过的本子，
// 翻了第一页就断定「没发过」）。
func historyTierRarityWeights(hits []int) []int {
	weights := make([]int, len(hits))
	for i, hit := range hits {
		weights[i] = len(hits)
		for _, other := range hits {
			if other < hit {
				weights[i]--
			}
		}
	}
	return weights
}

// maxHistorySearchTierWords 限制参与分档的词数，每个词在 FTS 路径上是一次独立的 MATCH。
const maxHistorySearchTierWords = 6

func escapeMessageHistoryLike(value string) string {
	replacer := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return replacer.Replace(value)
}

// FindMessageEventsBySessionPrefix 在 session 以 sessionPrefix 开头的会话里按消息编号查找，
// 每个会话最多返回一条（最新那条），按时间倒序，最多 limit 条。
func (s *SQLiteStore) FindMessageEventsBySessionPrefix(ctx context.Context, sessionPrefix string, messageID string, limit int) ([]assistant.SessionMessageEvent, error) {
	defer s.observeStorage(ctx, "FindMessageEventsBySessionPrefix", "read")()
	if s == nil || s.db == nil {
		return nil, nil
	}
	sessionPrefix = strings.TrimSpace(sessionPrefix)
	messageID = strings.TrimSpace(messageID)
	if sessionPrefix == "" || messageID == "" {
		return nil, nil
	}
	if limit <= 0 {
		limit = 5
	}
	rows, err := s.eventReader().QueryContext(ctx, `
SELECT session, payload
FROM message_events
WHERE message_id = ? AND kind != ? AND session LIKE ? ESCAPE '\'
ORDER BY event_time DESC, created_at DESC, id DESC
LIMIT ?
`, messageID, string(assistant.EventKindNotice), escapeMessageHistoryLike(sessionPrefix)+"%", limit*4)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	seen := map[string]bool{}
	var events []assistant.SessionMessageEvent
	for rows.Next() {
		var session, raw string
		if err := rows.Scan(&session, &raw); err != nil {
			return nil, err
		}
		if seen[session] {
			continue
		}
		var event assistant.MessageEvent
		if err := json.Unmarshal([]byte(raw), &event); err != nil {
			return nil, fmt.Errorf("decode message event: %w", err)
		}
		seen[session] = true
		events = append(events, assistant.SessionMessageEvent{Session: session, Event: event})
		if len(events) >= limit {
			break
		}
	}
	return events, rows.Err()
}

// FindMessageEvent returns the persisted non-notice message with the given OneBot message ID.
func (s *SQLiteStore) FindMessageEvent(ctx context.Context, session string, messageID string) (assistant.MessageEvent, bool, error) {
	defer s.observeStorage(ctx, "FindMessageEvent", "read")()
	if s == nil || s.db == nil {
		return assistant.MessageEvent{}, false, nil
	}
	session = strings.TrimSpace(session)
	messageID = strings.TrimSpace(messageID)
	if session == "" || messageID == "" {
		return assistant.MessageEvent{}, false, nil
	}
	var raw string
	err := s.eventReader().QueryRowContext(ctx, `
SELECT payload
FROM message_events
WHERE session = ? AND message_id = ? AND kind != ?
ORDER BY event_time DESC, created_at DESC, id DESC
LIMIT 1
`, session, messageID, string(assistant.EventKindNotice)).Scan(&raw)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return assistant.MessageEvent{}, false, nil
		}
		return assistant.MessageEvent{}, false, err
	}
	var event assistant.MessageEvent
	if err := json.Unmarshal([]byte(raw), &event); err != nil {
		return assistant.MessageEvent{}, false, fmt.Errorf("decode message event: %w", err)
	}
	return event, true, nil
}

// ListGroupRecallEvents returns every persisted group recall, newest first.
func (s *SQLiteStore) ListGroupRecallEvents(ctx context.Context, groupID string) ([]assistant.MessageEvent, error) {
	defer s.observeStorage(ctx, "ListGroupRecallEvents", "read")()
	if s == nil || s.db == nil {
		return nil, nil
	}
	groupID = strings.TrimSpace(groupID)
	if groupID == "" {
		return nil, nil
	}
	rows, err := s.eventReader().QueryContext(ctx, `
SELECT recall.payload,
       (SELECT original.event_time
        FROM message_events AS original
        WHERE original.session = recall.session
          AND original.message_id = recall.message_id
          AND original.kind != ?
        ORDER BY original.event_time DESC, original.created_at DESC, original.id DESC
        LIMIT 1) AS original_time
FROM message_events AS recall
WHERE recall.kind = ? AND recall.group_id = ? AND json_extract(recall.payload, '$.sub_type') = 'group_recall'
ORDER BY recall.event_time DESC, recall.created_at DESC, recall.id DESC
`, string(assistant.EventKindNotice), string(assistant.EventKindNotice), groupID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	events := make([]assistant.MessageEvent, 0)
	for rows.Next() {
		var raw string
		var originalTime sql.NullInt64
		if err := rows.Scan(&raw, &originalTime); err != nil {
			return nil, err
		}
		var event assistant.MessageEvent
		if err := json.Unmarshal([]byte(raw), &event); err != nil {
			return nil, fmt.Errorf("decode recall event: %w", err)
		}
		if event.OriginalTime == 0 && originalTime.Valid {
			event.OriginalTime = originalTime.Int64
		}
		events = append(events, event)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return events, nil
}

func persistedMessageID(session string, event assistant.MessageEvent) string {
	if strings.TrimSpace(event.MessageID) != "" {
		if event.Kind == assistant.EventKindNotice {
			return session + ":notice:" + strings.TrimSpace(event.SubType) + ":" + strings.TrimSpace(event.MessageID)
		}
		return session + ":" + strings.TrimSpace(event.MessageID)
	}
	return session + ":" + uuid.NewString()
}

// messageEventIDQuerier 让 ID 判定既能跑在事务里也能跑在连接池上。
type messageEventIDQuerier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// resolveMessageEventID 给一条消息挑 message_events / inbound_events 用的 ID。
//
// 默认 ID 是「会话 + 平台消息号」，不含机器人账号。机器人换号以后（Telegram 换
// token、QQ 换号），新号的消息号会从头或重新分配，跟旧号同一会话里的老消息撞上：
// 以前入队时 INSERT OR IGNORE 被老行挡住，新消息被当成重复整条丢掉，还把老行的
// 内容覆盖了。所以默认 ID 已被另一个账号（或另一个平台）的消息占着时，改用带上
// 本条账号的 ID；同一条消息再来一次会算出同一个 ID，入队去重和后续写历史照常对得上。
func resolveMessageEventID(ctx context.Context, q messageEventIDQuerier, session string, event assistant.MessageEvent) (string, error) {
	id := persistedMessageID(session, event)
	if strings.TrimSpace(event.MessageID) == "" {
		return id, nil
	}
	tag := strings.TrimSpace(event.SelfID)
	if tag == "" {
		tag = strings.TrimSpace(event.Platform)
	}
	if tag == "" {
		// 本条不知道自己来自哪个账号，没法区分，沿用默认 ID。
		return id, nil
	}
	var payload string
	err := q.QueryRowContext(ctx, `SELECT payload FROM message_events WHERE id = ?`, id).Scan(&payload)
	if errors.Is(err, sql.ErrNoRows) {
		return id, nil
	}
	if err != nil {
		return "", fmt.Errorf("check message id owner: %w", err)
	}
	var stored assistant.MessageEvent
	if json.Unmarshal([]byte(payload), &stored) != nil || sameInboundTransport(event, stored) {
		return id, nil
	}
	return id + "@" + tag, nil
}

func normalizeMessageHistoryLimit(limit int) int {
	if limit <= 0 {
		return defaultMessageHistoryLimit
	}
	if limit > maxMessageHistoryLimit {
		return maxMessageHistoryLimit
	}
	return limit
}

// searchMessageEventsFTS 走 FTS5 倒排索引，按 BM25 相关度排序。
//
// trigram 分词器查不了短于 3 个字符的词，而中文 2 字词（凤爪、好吃）很常见，
// 全丢掉召回会明显变差。所以短词仍旧用 LIKE，与索引结果取并集：命中索引的
// 按 BM25 排前面，只靠短词命中的按时间排在后面。
//
// 第三个返回值为 false 表示这次用不了索引，调用方回退到原来的 LIKE 检索。
func (s *SQLiteStore) searchMessageEventsFTS(ctx context.Context, where string, args []any, terms, words []string, limit int, order string, offset int) ([]assistant.MessageEvent, int, bool, error) {
	defer s.observeStorage(ctx, "searchMessageEventsFTS", "read")()
	if order != "oldest" && order != "newest" {
		terms = s.pruneCommonHistoryTerms(ctx, terms)
	}
	match := messageHistoryFTSQuery(terms)
	if match == "" {
		return nil, 0, false, nil
	}
	scopedWhere := prefixMessageHistoryColumns(where)
	offset = max(0, offset)

	// 分档词各自单独 MATCH，只在按时间排序时用上；拼不出 token 的词跳过。
	var tierMatches []any
	var tierHits []int
	if order == "oldest" || order == "newest" {
		for _, word := range words {
			tierMatch := messageHistoryFTSQuery([]string{word})
			if tierMatch == "" {
				continue
			}
			// 命中量只读倒排表、不回表；封顶数到常见词上限，再多也是最常见的那档。
			hits := messageHistoryCommonTermLimit + 1
			_ = s.eventReader().QueryRowContext(ctx, `SELECT COUNT(*) FROM (SELECT 1 FROM `+messageHistoryFTSTable+` WHERE `+messageHistoryFTSTable+` MATCH ? LIMIT ?)`,
				tierMatch, messageHistoryCommonTermLimit+1).Scan(&hits)
			tierMatches = append(tierMatches, tierMatch)
			tierHits = append(tierHits, hits)
		}
	}
	pageSQL, countSQL := messageHistoryFTSStatements(scopedWhere, order, historyTierRarityWeights(tierHits))
	rowArgs := append([]any{match}, tierMatches...)
	rowArgs = append(rowArgs, args...)
	rowArgs = append(rowArgs, limit, offset)
	rows, err := s.eventReader().QueryContext(ctx, pageSQL, rowArgs...)
	if err != nil {
		// 索引出问题时不要让检索整个失败，交回 LIKE 那一路。
		return nil, 0, false, nil
	}
	defer func() { _ = rows.Close() }()
	events := make([]assistant.MessageEvent, 0, min(limit, 64))
	total := 0
	for rows.Next() {
		var payload string
		if err := rows.Scan(&payload, &total); err != nil {
			return nil, 0, true, err
		}
		var event assistant.MessageEvent
		if err := json.Unmarshal([]byte(payload), &event); err != nil {
			return nil, 0, true, fmt.Errorf("decode message event: %w", err)
		}
		events = append(events, event)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, true, err
	}
	if len(events) > 0 || offset == 0 {
		return events, total, true, nil
	}
	// 翻页翻过了末尾：这一页没有行，窗口函数的总数也就带不回来，只好单独数一次。
	countArgs := append([]any{match}, args...)
	if err := s.eventReader().QueryRowContext(ctx, countSQL, countArgs...).Scan(&total); err != nil {
		return nil, 0, false, nil
	}
	return events, total, true, nil
}

// messageHistoryCommonTermLimit 是按相关度检索时一个词最多允许命中的行数。
//
// 检索的代价几乎全在回表：每个候选都要读正表那一行判会话和时间，行里带着整段
// payload，冷缓存下是一次随机读。生产上「diana」一个词命中 11.6 万行（机器人自己
// 的发言者名 + 引用标记），跨群联想带上它冷查 13.9 秒，去掉后 0.44 秒、前 12 条
// 几乎不变——这么常见的词 BM25 本来就给不了多少分。其余常见词的命中量都在几千。
var messageHistoryCommonTermLimit = 10000

// pruneCommonHistoryTerms 去掉命中行数超过上限的词，只在按相关度排序时用。
//
// 数命中量只读倒排表、不回表，一个词几毫秒。全部都是常见词时原样返回：那是
// 用户真的在搜这个词，慢也得搜。按时间排序不剪：那里每个命中都要按时间排出来，
// 少一个词就少一批结果，总数也会变。
func (s *SQLiteStore) pruneCommonHistoryTerms(ctx context.Context, terms []string) []string {
	if len(terms) < 2 {
		return terms
	}
	kept := make([]string, 0, len(terms))
	for _, term := range terms {
		match := messageHistoryFTSQuery([]string{term})
		if match == "" {
			continue
		}
		var hits int
		err := s.eventReader().QueryRowContext(ctx, `SELECT COUNT(*) FROM (SELECT 1 FROM `+messageHistoryFTSTable+` WHERE `+messageHistoryFTSTable+` MATCH ? LIMIT ?)`,
			match, messageHistoryCommonTermLimit+1).Scan(&hits)
		if err != nil || hits <= messageHistoryCommonTermLimit {
			kept = append(kept, term)
		}
	}
	if len(kept) == 0 {
		return terms
	}
	return kept
}

// messageHistoryFTSStatements 拼出 FTS 检索的取页语句和（翻过末尾时用的）计数语句。
// 参数依次是 MATCH 串、where 的参数，取页语句末尾再加 LIMIT 和 OFFSET。
//
// tierWeights 非空时，取页语句在 MATCH 串之后还要依次接这么多个分档词的 MATCH 串：
// 按时间排序时先按命中了几个分档词降序，同档按命中词的稀有权重（见
// historyTierRarityWeights）降序，再按时间。计数语句不带分档。
func messageHistoryFTSStatements(scopedWhere, order string, tierWeights []int) (pageSQL, countSQL string) {
	// 按时间排序时用不到相关度，省掉逐条命中的 BM25 计算。
	chronological := order == "oldest" || order == "newest"
	score := `bm25(` + messageHistoryFTSTable + `)`
	pageOrder := "h.score ASC, " + historyFTSCandidateOrder("newest", "c.")
	outerOrder := "p.score ASC, " + historyFTSCandidateOrder("newest", "p.")
	if chronological {
		score = `0`
		pageOrder = historyFTSCandidateOrder(order, "c.")
		outerOrder = historyFTSCandidateOrder(order, "p.")
	}

	// MATCH 放进 CTE 只求值一次。写成逐行的相关子查询会让每个候选都重跑一遍
	// 全文检索，实测比原来的 LIKE 还慢一个数量级。
	//
	// hits 必须 MATERIALIZED。不加时规划器会把 CTE 展开进连接：同会话检索里它
	// 先按 (session, event_time) 索引扫这个会话的每一行，再对每一行用 rowid=?
	// 重跑一遍 MATCH 和 BM25。一个几万条消息的群，合成库上一次检索超过 20 秒，
	// 连低频词也要十几秒——生产上检索撞 2 秒超时、占满读池就是这么来的。物化后
	// MATCH 只跑一遍，结果进临时表再按 rowid 连接。
	hits := `WITH hits AS MATERIALIZED (SELECT rowid AS rid, ` + score + ` AS score
FROM ` + messageHistoryFTSTable + ` WHERE ` + messageHistoryFTSTable + ` MATCH ?)`

	// 分档词各自物化成一张 rowid 表，理由同 hits。
	tier, rarity := `0`, `0`
	var tierCTEs string
	if chronological && len(tierWeights) > 0 {
		tierParts := make([]string, 0, len(tierWeights))
		rarityParts := make([]string, 0, len(tierWeights))
		for index, weight := range tierWeights {
			name := fmt.Sprintf("w%d", index)
			tierCTEs += `,
` + name + ` AS MATERIALIZED (SELECT rowid AS rid FROM ` + messageHistoryFTSTable + ` WHERE ` + messageHistoryFTSTable + ` MATCH ?)`
			tierParts = append(tierParts, `(c.rid IN (SELECT rid FROM `+name+`))`)
			rarityParts = append(rarityParts, fmt.Sprintf(`%d * (c.rid IN (SELECT rid FROM %s))`, weight, name))
		}
		tier = `(` + strings.Join(tierParts, ` + `) + `)`
		rarity = `(` + strings.Join(rarityParts, ` + `) + `)`
		pageOrder = "tier DESC, rarity DESC, " + pageOrder
		outerOrder = "p.tier DESC, p.rarity DESC, " + outerOrder
	}

	// 候选只从索引里筛，不回正表。原先拿命中的 rowid 逐条回表判会话、时间和
	// kind，高频词要回几万次：生产上「diana」查一个群的全部历史冷读 3.7 秒、CPU
	// 只用 0.1 秒，全花在随机读宽行上，于是只能把时间窗缩到一天。现在：
	//   - 会话、时间、发言人都在 (session, event_time, created_at) 或
	//     (user_id, event_time) 索引里，rowid 前加一元 + 不让规划器拿它当驱动，
	//     只能顺着这些索引扫，命中与否用物化的 rowid 集合判；
	//   - kind 不在这些索引里，改成排除 notice 的 rowid 集合（全库几千条，走覆盖索引）；
	//   - 排序键只用索引里有的列，最后的并列按 rowid（插入顺序）。created_at 精确到
	//     微秒，实际几乎不会走到这一步。
	// 同一查询改完后 0.05 秒，跨群 0.1 秒，只有当前页的二十来行回表取 payload。
	where := scopedWhere
	var noticeCTE string
	if rest, ok := strings.CutPrefix(where, "e.kind != ? AND "); ok {
		noticeCTE = `,
notices AS MATERIALIZED (SELECT rowid AS rid FROM message_events WHERE kind = ?)`
		where = rest + ` AND +e.rowid NOT IN (SELECT rid FROM notices)`
	}
	candidates := `,
cand AS MATERIALIZED (
  SELECT e.rowid AS rid, e.event_time AS event_time, e.created_at AS created_at
  FROM message_events AS e
  WHERE ` + where + ` AND +e.rowid IN (SELECT rid FROM hits)
)`
	from := `FROM cand AS c JOIN hits AS h ON h.rid = c.rid`

	// 总数用窗口函数和当前页一起算，截出当前页之后再回表取 payload。
	pageSQL = hits + tierCTEs + noticeCTE + candidates + `,
page AS (
  SELECT c.rid AS rid, h.score AS score, ` + tier + ` AS tier, ` + rarity + ` AS rarity, c.event_time AS event_time, c.created_at AS created_at,
         COUNT(*) OVER () AS total
  ` + from + `
  ORDER BY ` + pageOrder + `
  LIMIT ? OFFSET ?
)
SELECT m.payload, p.total
FROM page AS p JOIN message_events AS m ON m.rowid = p.rid
ORDER BY ` + outerOrder
	countSQL = hits + noticeCTE + candidates + ` SELECT COUNT(*) FROM cand`
	return pageSQL, countSQL
}

// historyFTSCandidateOrder 是全文检索候选的时间顺序。和 historyChronologicalOrder
// 只差最后的并列键：id 不在索引里，用 rowid 代替。
func historyFTSCandidateOrder(order, prefix string) string {
	direction := " DESC"
	if order == "oldest" {
		direction = " ASC"
	}
	return prefix + "event_time" + direction + ", " + prefix + "created_at" + direction + ", " + prefix + "rid" + direction
}

func historyChronologicalOrder(order, prefix string) string {
	direction := " DESC"
	if order == "oldest" {
		direction = " ASC"
	}
	return prefix + "event_time" + direction + ", " + prefix + "created_at" + direction + ", " + prefix + "id" + direction
}

// prefixMessageHistoryColumns 给 where 子句里的列名加上 e. 前缀。
// 拼 where 的地方就在本文件里，列名固定是这几个，不接受外部输入。
func prefixMessageHistoryColumns(where string) string {
	for _, column := range []string{"kind", "event_time", "session", "sender_name", "user_id", "message_id", "group_id", "text", "payload"} {
		where = strings.ReplaceAll(where, "COALESCE("+column+",", "COALESCE(e."+column+",")
		where = strings.ReplaceAll(where, column+" ", "e."+column+" ")
	}
	return strings.ReplaceAll(where, "|| payload)", "|| e.payload)")
}

// crossSessionPrefixes 合并跨会话检索的会话前缀，去空去重，主前缀在前。
func crossSessionPrefixes(primary string, extra []string) []string {
	out := make([]string, 0, 1+len(extra))
	for _, prefix := range append([]string{primary}, extra...) {
		prefix = strings.TrimSpace(prefix)
		if prefix == "" || slices.Contains(out, prefix) {
			continue
		}
		out = append(out, prefix)
	}
	return out
}

func hasAnySessionPrefix(session string, prefixes []string) bool {
	for _, prefix := range prefixes {
		if strings.HasPrefix(session, prefix) {
			return true
		}
	}
	return false
}
