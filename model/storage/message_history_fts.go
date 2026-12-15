// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package storage

import (
	"context"
	"database/sql"
	"errors"
	"regexp"
	"strings"
	"unicode"
)

// 历史检索原先是 LIKE '%词%' 的 OR 拼接：前置通配符用不上任何索引，跨会话检索
// 只能全表扫；排序是「第一个词权重 8、其余各 1」的相加，既没有 IDF 也没有文档
// 长度归一化，「怎么样」这类高频词一命中就排前面。
//
// 改用 FTS5 倒排索引 + BM25。
//
// 分词方式是自己切二元组，不用 FTS5 自带的 trigram：trigram 按三字符切，查不了
// 2 字词，而中文里「凤爪」「好吃」「转发」这类太常见，丢掉召回会明显变差。实测
// 若把短词用 LIKE 补进同一条 SQL，全表扫又回来了，比原来还慢一个数量级。
//
// 二元组方案把「虎皮凤爪很好吃」存成 token 序列「虎皮 皮凤 凤爪 爪很 很好 好吃」，
// 查询时把词同样切成二元组做短语匹配：「虎皮凤爪」→ 短语「虎皮 皮凤 凤爪」，
// 「凤爪」→ 单 token「凤爪」。两种长度都能走索引，不必再退回扫描。
//
// 索引内容只取发言者、账号和正文。payload 是整条事件的 JSON，进索引既让库体积
// 翻几倍，又会把元数据当正文搜出来。
//
// FTS5 在个别构建里可能不可用，建表失败时保留原来的 LIKE 路径，检索降级但不中断。

const messageHistoryFTSTable = "message_events_fts"

// 正文里的控制标记不是给人搜的内容，进索引只会制造超高频词：
//
//   - <quote id='ID'/> 是引用标记（2026-12-16 前入库的是 <diana-quote id="ID"/>），生产上
//     32 万条消息里 6.9 万条带着它，切出来的「diana」「quote」让搜任何含 diana 的词都
//     命中 11.6 万行。跨群检索要逐行回表判会话，冷缓存下实测 3.3 秒，撞上 3 秒的检索超时。
//   - [CQ:image,...url=https://multimedia.nt.qq.com.cn/...] 把图片 URL 和 fileid
//     切成「https」「multimedia」「qq」「com」，1.5 万行都带。图片能搜的是识图描述，
//     那在 search_extra 里。
//
// @ 段留下对方昵称和号码，按名字、账号还能搜到「谁 @ 了谁」；标签名 at、name 不进索引。
//
// 旧写法 <diana-quote/>、<diana-at/> 是 2026-12-16 前入库的，兼容到 2027-06-16 删掉
// （见 model/assistant/legacy_chat_markers.go）。
var (
	historyReplyMarkerPattern = regexp.MustCompile(`<quote id='[^']*'/>|<diana-quote id="[^"]*"/>|\[diana-reply:[^\]]*\]`)
	historyAtTagPattern       = regexp.MustCompile(`<at(?:\s+name='([^'<>]*)')?>([^<>]*)</at>|<diana-at id="([^"]*)"/>`)
	historyCQAtPattern        = regexp.MustCompile(`\[CQ:at,qq=([^,\]]*)[^\]]*\]`)
	historyCQPattern          = regexp.MustCompile(`\[CQ:[^\]]*\]`)
)

// messageHistoryIndexText 去掉正文里的引用标记和 CQ 码，只留可读内容。
func messageHistoryIndexText(text string) string {
	if !strings.ContainsAny(text, "[<") {
		return text
	}
	text = historyReplyMarkerPattern.ReplaceAllString(text, " ")
	text = historyAtTagPattern.ReplaceAllString(text, " $1 $2$3 ")
	text = historyCQAtPattern.ReplaceAllString(text, " $1 ")
	return historyCQPattern.ReplaceAllString(text, " ")
}

// messageHistoryRowTokens 是一条消息写进索引的 token。查询词不走这里：用户就是想
// 搜「CQ」也不该被剥掉。
func messageHistoryRowTokens(sender, userID, text, extra string) string {
	return messageHistoryIndexTokens(sender, userID, messageHistoryIndexText(text), extra)
}

// messageHistoryIndexTokens 把文本切成用空格分隔的检索 token。
// CJK 连续段切二元组，ASCII 连续段整体作为一个词。
func messageHistoryIndexTokens(parts ...string) string {
	tokens := make([]string, 0, 32)
	appendRun := func(runs []rune, cjk bool) {
		if len(runs) == 0 {
			return
		}
		if !cjk {
			tokens = append(tokens, strings.ToLower(string(runs)))
			return
		}
		if len(runs) == 1 {
			tokens = append(tokens, string(runs))
			return
		}
		for index := 0; index+2 <= len(runs); index++ {
			tokens = append(tokens, string(runs[index:index+2]))
		}
	}
	for _, part := range parts {
		var ascii, cjk []rune
		for _, value := range part {
			switch {
			case value <= unicode.MaxASCII && (unicode.IsLetter(value) || unicode.IsDigit(value)):
				appendRun(cjk, true)
				cjk = cjk[:0]
				ascii = append(ascii, value)
			case unicode.In(value, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul):
				appendRun(ascii, false)
				ascii = ascii[:0]
				cjk = append(cjk, value)
			default:
				appendRun(ascii, false)
				appendRun(cjk, true)
				ascii, cjk = ascii[:0], cjk[:0]
			}
		}
		appendRun(ascii, false)
		appendRun(cjk, true)
	}
	return strings.Join(tokens, " ")
}

// messageHistoryFTSQuery 把检索词拼成 FTS5 查询串。
// 每个词按同一套二元组切分后作为短语匹配，短语内 token 必须连续出现，
// 因此「虎皮凤爪」不会被「凤爪虎皮」这种乱序命中。
func messageHistoryFTSQuery(terms []string) string {
	phrases := make([]string, 0, len(terms))
	seen := make(map[string]struct{}, len(terms))
	for _, term := range terms {
		tokens := messageHistoryIndexTokens(strings.TrimSpace(term))
		if tokens == "" {
			continue
		}
		if _, ok := seen[tokens]; ok {
			continue
		}
		seen[tokens] = struct{}{}
		// token 里不会有双引号（切分时非字母数字一律作为分隔符丢弃），
		// 这里仍然转义一次，避免将来改分词规则时留下注入面。
		//
		// 末尾加 * 做前缀匹配：ASCII 连续段整体存成一个 token，不加前缀的话搜
		// 「diana」命中不了「dianabot」、搜「deploy」命中不了「deployment」，
		// 而原来的 LIKE 是能命中的。CJK 侧 token 长度固定为二元组，前缀匹配
		// 退化成精确匹配，不会放宽召回。
		phrases = append(phrases, `"`+strings.ReplaceAll(tokens, `"`, `""`)+`"*`)
	}
	if len(phrases) == 0 {
		return ""
	}
	return strings.Join(phrases, " OR ")
}

// ensureMessageHistoryFTS 建立索引表并回填存量数据。
// 返回索引是否可用；不可用时调用方回退到 LIKE 检索。
func ensureMessageHistoryFTS(db *sql.DB) bool {
	if db == nil {
		return false
	}
	if _, err := db.Exec(`CREATE VIRTUAL TABLE IF NOT EXISTS ` + messageHistoryFTSTable +
		` USING fts5(search_text)`); err != nil {
		return false
	}
	// token 要在 Go 侧切，触发器做不到，因此写入同步放在 AppendMessageEvent 里。
	// 这里只补存量：升级到本版本时库里已有的历史都要进索引。
	//
	// 这一步每次启动都跑。原来一条查询同时找缺口、取正文，规划器只能整表扫
	// message_events——每行都带着整段 payload，2.7 GB 的库冷缓存要十几秒，平时
	// 缺的往往一条都没有。现在先只取 rowid 找缺口，这可以只扫一个索引（几十 MB）；
	// 真有缺的再按 rowid 分批回表取正文。
	missing, err := missingMessageHistoryFTSRows(db)
	if err != nil {
		return false
	}
	type pending struct {
		rowID  int64
		tokens string
	}
	batch := make([]pending, 0, len(missing))
	for start := 0; start < len(missing); start += messageHistoryFTSBackfillChunk {
		chunk := missing[start:min(start+messageHistoryFTSBackfillChunk, len(missing))]
		args := make([]any, len(chunk))
		for index, rowID := range chunk {
			args[index] = rowID
		}
		rows, err := db.Query(`SELECT rowid, COALESCE(sender_name, ''), COALESCE(user_id, ''), COALESCE(text, ''), COALESCE(search_extra, '')
FROM message_events WHERE rowid IN (`+placeholders(len(args))+`)`, args...)
		if err != nil {
			return false
		}
		for rows.Next() {
			var rowID int64
			var sender, userID, text, extra string
			if err := rows.Scan(&rowID, &sender, &userID, &text, &extra); err != nil {
				_ = rows.Close()
				return false
			}
			batch = append(batch, pending{rowID: rowID, tokens: messageHistoryRowTokens(sender, userID, text, extra)})
		}
		closeErr := rows.Close()
		if err := rows.Err(); err != nil || closeErr != nil {
			return false
		}
	}
	for _, item := range batch {
		if _, err := db.Exec(`INSERT INTO `+messageHistoryFTSTable+`(rowid, search_text) VALUES (?, ?)`,
			item.rowID, item.tokens); err != nil {
			return false
		}
	}
	return true
}

// messageHistoryFTSBackfillChunk 是补索引时每批回表取正文的行数。
const messageHistoryFTSBackfillChunk = 500

// missingMessageHistoryFTSRows 列出还没进检索索引的消息 rowid。
//
// 只选 rowid，规划器可以拿任意一个 message_events 索引做覆盖扫描（每个索引都
// 带 rowid），不必读正表的宽行。
func missingMessageHistoryFTSRows(db *sql.DB) ([]int64, error) {
	rows, err := db.Query(`SELECT e.rowid FROM message_events AS e
WHERE e.rowid NOT IN (SELECT rowid FROM ` + messageHistoryFTSTable + `)`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var missing []int64
	for rows.Next() {
		var rowID int64
		if err := rows.Scan(&rowID); err != nil {
			return nil, err
		}
		missing = append(missing, rowID)
	}
	return missing, rows.Err()
}

// indexMessageHistoryRow 让某条消息的索引与正表保持一致。
// AppendMessageEvent 走 upsert，同一条消息会被重复写入，所以先删后插。
func (s *SQLiteStore) indexMessageHistoryRow(id, sender, userID, text, extra string) {
	if !s.historyFTS {
		return
	}
	var rowID int64
	if err := s.db.QueryRow(`SELECT rowid FROM message_events WHERE id = ?`, id).Scan(&rowID); err != nil {
		return
	}
	if _, err := s.db.Exec(`DELETE FROM `+messageHistoryFTSTable+` WHERE rowid = ?`, rowID); err != nil {
		return
	}
	_, _ = s.db.Exec(`INSERT INTO `+messageHistoryFTSTable+`(rowid, search_text) VALUES (?, ?)`,
		rowID, messageHistoryRowTokens(sender, userID, text, extra))
}

// indexMessageHistoryRowTx updates the FTS row inside the caller's write
// transaction. Revision-checked asynchronous writes must keep the media check,
// search_extra update and FTS update atomic; otherwise a concurrent edit can
// interleave and leave stale description tokens searchable.
func (s *SQLiteStore) indexMessageHistoryRowTx(tx *sql.Tx, id, sender, userID, text, extra string) error {
	if !s.historyFTS {
		return nil
	}
	var rowID int64
	if err := tx.QueryRow(`SELECT rowid FROM message_events WHERE id = ?`, id).Scan(&rowID); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM `+messageHistoryFTSTable+` WHERE rowid = ?`, rowID); err != nil {
		return err
	}
	_, err := tx.Exec(`INSERT INTO `+messageHistoryFTSTable+`(rowid, search_text) VALUES (?, ?)`,
		rowID, messageHistoryRowTokens(sender, userID, text, extra))
	return err
}

// messageHistoryFTSCleanupKey 记录存量索引是否已经去掉控制标记。
const messageHistoryFTSCleanupKey = "message_history_fts_marker_cleanup"

// messageHistoryFTSCleanupMatch 找出旧规则下带着控制标记 token 的索引行。
const messageHistoryFTSCleanupMatch = `"diana reply" OR "cq"`

// messageHistoryFTSCleanupBatch 是每批重建的行数。一批一个写事务，期间业务写入要排
// 队，所以批要小；8 万多行按 2 秒一批也就几分钟。
const messageHistoryFTSCleanupBatch = 500

// messageHistoryFTSCleanupPending 报告存量索引是否还要重建。
func (s *SQLiteStore) messageHistoryFTSCleanupPending(ctx context.Context) bool {
	if !s.historyFTS {
		return false
	}
	var done bool
	ok, err := s.loadJSON(ctx, messageHistoryFTSCleanupKey, &done)
	return err == nil && (!ok || !done)
}

// cleanupMessageHistoryFTSBatch 按旧规则重建一批索引行，返回下一批的游标和是否已做完。
//
// 候选行直接用索引自己查（MATCH 走倒排表），不扫正表。按 rowid 推进游标：正文里真的
// 写着「diana reply」的消息重建后仍会命中，不推进就会原地打转。
func (s *SQLiteStore) cleanupMessageHistoryFTSBatch(ctx context.Context, after int64) (int64, bool, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT rowid FROM `+messageHistoryFTSTable+` WHERE `+messageHistoryFTSTable+` MATCH ? AND rowid > ? ORDER BY rowid LIMIT ?`,
		messageHistoryFTSCleanupMatch, after, messageHistoryFTSCleanupBatch)
	if err != nil {
		return after, false, err
	}
	var ids []any
	for rows.Next() {
		var rowID int64
		if err := rows.Scan(&rowID); err != nil {
			_ = rows.Close()
			return after, false, err
		}
		ids = append(ids, rowID)
	}
	closeErr := rows.Close()
	if err := rows.Err(); err != nil || closeErr != nil {
		return after, false, errors.Join(err, closeErr)
	}
	if len(ids) == 0 {
		return after, true, s.saveJSON(ctx, messageHistoryFTSCleanupKey, true)
	}
	next := ids[len(ids)-1].(int64)
	tx, err := s.beginWriteTx(ctx, "cleanupMessageHistoryFTS")
	if err != nil {
		return after, false, err
	}
	defer func() { _ = tx.Rollback() }()
	source, err := tx.QueryContext(ctx, `SELECT rowid, COALESCE(sender_name, ''), COALESCE(user_id, ''), COALESCE(text, ''), COALESCE(search_extra, '')
FROM message_events WHERE rowid IN (`+placeholders(len(ids))+`)`, ids...)
	if err != nil {
		return after, false, err
	}
	type pending struct {
		rowID  int64
		tokens string
	}
	batch := make([]pending, 0, len(ids))
	for source.Next() {
		var rowID int64
		var sender, userID, text, extra string
		if err := source.Scan(&rowID, &sender, &userID, &text, &extra); err != nil {
			_ = source.Close()
			return after, false, err
		}
		batch = append(batch, pending{rowID: rowID, tokens: messageHistoryRowTokens(sender, userID, text, extra)})
	}
	closeErr = source.Close()
	if err := source.Err(); err != nil || closeErr != nil {
		return after, false, errors.Join(err, closeErr)
	}
	for _, item := range batch {
		if _, err := tx.ExecContext(ctx, `UPDATE `+messageHistoryFTSTable+` SET search_text = ? WHERE rowid = ?`, item.tokens, item.rowID); err != nil {
			return after, false, err
		}
	}
	if err := tx.Commit(); err != nil {
		return after, false, err
	}
	return next, false, nil
}
