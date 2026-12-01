// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"

	"github.com/SuInk/diana/model/assistant"
)

func (s *SQLiteStore) migrateRestoredFeatures() error {
	_, err := s.db.Exec(`
CREATE TABLE IF NOT EXISTS message_events (
  id TEXT PRIMARY KEY,
  session TEXT NOT NULL,
  kind TEXT NOT NULL,
  profile_id TEXT,
  group_id TEXT,
  user_id TEXT,
  message_id TEXT,
  sender_name TEXT,
  event_time INTEGER NOT NULL,
  text TEXT,
  search_extra TEXT,
  payload TEXT NOT NULL,
  created_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS image_descriptions (
  content_sha256 TEXT PRIMARY KEY,
  description TEXT NOT NULL,
  source_session TEXT,
  source_message_id TEXT,
  source TEXT,
  version TEXT,
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS image_recognitions (
  cache_key TEXT PRIMARY KEY,
  content_sha256 TEXT NOT NULL,
  kind TEXT NOT NULL,
  backend TEXT NOT NULL,
  model TEXT,
  text TEXT NOT NULL,
  created_at INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS voice_blobs (
  audio_sha256 TEXT PRIMARY KEY,
  body BLOB NOT NULL,
  created_at INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS voice_transcripts (
  cache_key TEXT PRIMARY KEY,
  audio_sha256 TEXT NOT NULL,
  backend TEXT NOT NULL,
  model TEXT NOT NULL,
  language TEXT,
  transcript TEXT NOT NULL,
  duration_ms INTEGER,
  created_at INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS semantic_reference_cache (
  cache_key TEXT PRIMARY KEY,
  message_ids TEXT NOT NULL,
  confidence REAL NOT NULL,
  expires_at INTEGER NOT NULL,
  created_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_semantic_reference_cache_expiry
  ON semantic_reference_cache(expires_at);

CREATE TABLE IF NOT EXISTS user_profiles (
  bot_profile_id TEXT NOT NULL DEFAULT '',
  user_id TEXT NOT NULL,
  display_name TEXT,
  favorability INTEGER NOT NULL,
  message_count INTEGER NOT NULL,
  memories TEXT NOT NULL,
  portrait TEXT NOT NULL DEFAULT '',
  ai_judgment TEXT NOT NULL DEFAULT '',
  last_seen_at TEXT,
  updated_at TEXT NOT NULL,
  PRIMARY KEY (bot_profile_id, user_id)
);

CREATE TABLE IF NOT EXISTS user_favorability_changes (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  bot_profile_id TEXT NOT NULL DEFAULT '',
  user_id TEXT NOT NULL,
  delta INTEGER NOT NULL,
  before_score INTEGER NOT NULL,
  after_score INTEGER NOT NULL,
  source TEXT NOT NULL,
  reason TEXT,
  operator_id TEXT,
  group_id TEXT,
  message_id TEXT,
  created_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS memory_items (
  id TEXT PRIMARY KEY,
  scope_key TEXT NOT NULL,
  subject_user_id TEXT NOT NULL,
  subject_name TEXT,
  memory_key TEXT NOT NULL,
  kind TEXT NOT NULL CHECK (kind IN ('fact', 'preference', 'episode', 'instruction', 'summary', 'thread')),
  topic TEXT NOT NULL,
  entity TEXT,
  content TEXT NOT NULL,
  evidence TEXT,
  source_type TEXT NOT NULL CHECK (source_type IN ('explicit', 'inferred', 'summary')),
  source_session TEXT NOT NULL,
  source_group_id TEXT,
  source_message_id TEXT,
  source_event_time INTEGER NOT NULL,
  confidence REAL NOT NULL,
  importance REAL NOT NULL,
  visibility TEXT NOT NULL CHECK (visibility IN ('session', 'user')),
  sensitive INTEGER NOT NULL DEFAULT 0,
  expires_at INTEGER,
  last_verified_at INTEGER NOT NULL,
  version INTEGER NOT NULL DEFAULT 1,
  supersedes_id TEXT,
  status TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'superseded', 'forgotten')),
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL,
  FOREIGN KEY(supersedes_id) REFERENCES memory_items(id)
);

CREATE TABLE IF NOT EXISTS memory_sources (
  memory_id TEXT NOT NULL,
  source_session TEXT NOT NULL,
  source_group_id TEXT,
  source_message_id TEXT NOT NULL,
  source_event_time INTEGER NOT NULL,
  source_type TEXT NOT NULL,
  evidence TEXT,
  created_at INTEGER NOT NULL,
  PRIMARY KEY(memory_id, source_session, source_message_id),
  FOREIGN KEY(memory_id) REFERENCES memory_items(id) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS memory_jobs (
  id TEXT PRIMARY KEY,
  kind TEXT NOT NULL CHECK (kind IN ('event', 'summary', 'dream')),
  session TEXT NOT NULL,
  payload TEXT NOT NULL,
  status TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'processing', 'done')),
  attempts INTEGER NOT NULL DEFAULT 0 CHECK (attempts >= 0),
  available_at INTEGER NOT NULL,
  lease_owner TEXT,
  lease_until INTEGER,
  last_error TEXT,
  consecutive_timeouts INTEGER NOT NULL DEFAULT 0,
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL,
  completed_at INTEGER
);

CREATE TABLE IF NOT EXISTS thread_states (
  id TEXT PRIMARY KEY,
  profile_id TEXT NOT NULL,
  session TEXT NOT NULL,
  user_id TEXT NOT NULL,
  task_kind TEXT NOT NULL,
  state_json TEXT NOT NULL,
  version INTEGER NOT NULL DEFAULT 1 CHECK (version >= 1),
  status TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'completed', 'cancelled', 'expired')),
  source_message_id TEXT,
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL,
  expires_at INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS onebot_requests (
  id TEXT PRIMARY KEY,
  profile_id TEXT NOT NULL,
  platform TEXT NOT NULL,
  self_id TEXT,
  request_type TEXT NOT NULL CHECK (request_type IN ('friend', 'group')),
  sub_type TEXT,
  user_id TEXT,
  group_id TEXT,
  comment TEXT,
  flag TEXT NOT NULL,
  status TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'approved', 'rejected')),
  reason TEXT,
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL,
  decided_at INTEGER
);

CREATE TABLE IF NOT EXISTS pending_direct_messages (
  id TEXT PRIMARY KEY,
  profile_id TEXT NOT NULL,
  platform TEXT,
  user_id TEXT NOT NULL,
  source_session TEXT,
  message TEXT NOT NULL,
  created_at INTEGER NOT NULL,
  expires_at INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS outbound_delivery_steps (
  turn_id TEXT NOT NULL,
  step_key TEXT NOT NULL,
  message_id TEXT,
  delivered_at INTEGER NOT NULL,
  PRIMARY KEY (turn_id, step_key)
);

CREATE TABLE IF NOT EXISTS inbound_event_subtasks (
  event_id TEXT NOT NULL,
  task_id TEXT NOT NULL,
  kind TEXT NOT NULL,
  name TEXT NOT NULL,
  phase TEXT NOT NULL,
  completed INTEGER NOT NULL DEFAULT 0,
  total INTEGER NOT NULL DEFAULT 0,
  detail TEXT,
  error TEXT,
  started_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL,
  finished_at INTEGER,
  PRIMARY KEY (event_id, task_id)
);

CREATE INDEX IF NOT EXISTS idx_inbound_event_subtasks_event
  ON inbound_event_subtasks (event_id, started_at);

CREATE TABLE IF NOT EXISTS inbound_events (
  id TEXT PRIMARY KEY,
  session TEXT NOT NULL,
  kind TEXT NOT NULL,
  profile_id TEXT,
  group_id TEXT,
  user_id TEXT,
  message_id TEXT,
  event_time INTEGER NOT NULL,
  payload TEXT NOT NULL,
  priority INTEGER NOT NULL DEFAULT 0,
  status TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'processing', 'done')),
  attempts INTEGER NOT NULL DEFAULT 0 CHECK (attempts >= 0),
  available_at INTEGER NOT NULL,
  lease_owner TEXT,
  lease_until INTEGER,
  superseded_by TEXT,
  outcome TEXT,
  decision TEXT,
  decision_reason TEXT,
  reply_text TEXT,
  processing_error TEXT,
  duration_ms INTEGER,
  delivery_stage TEXT,
  outbound_message_id TEXT,
  reply_generated_at INTEGER,
  send_attempted_at INTEGER,
  send_acked_at INTEGER,
  self_echo_at INTEGER,
  delivery_error TEXT,
  -- 这一轮实际发出去的内容概览（几条消息、几张图、几个视频、有没有转发卡片）。
  -- reply_text 只是文本，发媒体不发文字时它是空的。
  delivery_json TEXT,
  last_error TEXT,
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL,
  completed_at INTEGER
);

CREATE TABLE IF NOT EXISTS repository_issue_drafts (
  id TEXT PRIMARY KEY,
  group_id TEXT NOT NULL,
  status TEXT NOT NULL CHECK (status IN ('pending', 'created', 'cancelled')),
  payload TEXT NOT NULL,
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_message_events_session_time ON message_events(session, event_time DESC, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_message_events_kind_group_time ON message_events(kind, group_id, event_time DESC, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_message_events_message_id ON message_events(message_id, kind);
CREATE INDEX IF NOT EXISTS idx_message_events_text ON message_events(text);
CREATE INDEX IF NOT EXISTS idx_message_events_user_time ON message_events(user_id, event_time DESC);
CREATE INDEX IF NOT EXISTS idx_image_descriptions_source_message ON image_descriptions(source_session, source_message_id);
CREATE INDEX IF NOT EXISTS idx_voice_transcripts_audio ON voice_transcripts(audio_sha256, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_image_recognitions_content ON image_recognitions(content_sha256, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_image_recognitions_created_at ON image_recognitions(created_at DESC);

-- Raw inline audio is only a durable queue payload. Once a transcript exists,
-- history and long-term memory use the text and source reference instead.
DELETE FROM voice_blobs
WHERE audio_sha256 IN (SELECT DISTINCT audio_sha256 FROM voice_transcripts);
CREATE INDEX IF NOT EXISTS idx_user_profiles_updated_at ON user_profiles(updated_at DESC);
CREATE INDEX IF NOT EXISTS idx_user_favorability_changes_user_id ON user_favorability_changes(user_id, id DESC);
CREATE UNIQUE INDEX IF NOT EXISTS idx_memory_items_active_key ON memory_items(scope_key, subject_user_id, memory_key) WHERE status = 'active';
CREATE INDEX IF NOT EXISTS idx_memory_items_subject_active ON memory_items(subject_user_id, status, importance DESC, confidence DESC, updated_at DESC);
CREATE INDEX IF NOT EXISTS idx_memory_items_scope_active ON memory_items(scope_key, status, importance DESC, confidence DESC, updated_at DESC);
CREATE INDEX IF NOT EXISTS idx_memory_sources_message ON memory_sources(source_session, source_message_id);
CREATE INDEX IF NOT EXISTS idx_memory_jobs_claim ON memory_jobs(status, available_at, created_at, id);
CREATE INDEX IF NOT EXISTS idx_memory_jobs_lease ON memory_jobs(status, lease_until);
CREATE UNIQUE INDEX IF NOT EXISTS idx_thread_states_active_scope ON thread_states(profile_id, session, user_id, task_kind) WHERE status = 'active';
CREATE INDEX IF NOT EXISTS idx_thread_states_active_expiry ON thread_states(status, expires_at, updated_at DESC);
CREATE INDEX IF NOT EXISTS idx_pending_direct_messages_target ON pending_direct_messages(profile_id, user_id, expires_at);
CREATE UNIQUE INDEX IF NOT EXISTS idx_onebot_requests_identity ON onebot_requests(profile_id, request_type, sub_type, flag);
CREATE INDEX IF NOT EXISTS idx_onebot_requests_profile_status_time ON onebot_requests(profile_id, status, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_inbound_events_claim_time ON inbound_events(status, available_at, event_time, created_at, id);
CREATE INDEX IF NOT EXISTS idx_inbound_events_lease ON inbound_events(status, lease_until);
CREATE INDEX IF NOT EXISTS idx_inbound_events_session_lease ON inbound_events(status, session, lease_until);
CREATE INDEX IF NOT EXISTS idx_inbound_events_session_time ON inbound_events(session, event_time, created_at, id);
CREATE INDEX IF NOT EXISTS idx_inbound_events_group_time ON inbound_events(group_id, event_time DESC);
CREATE INDEX IF NOT EXISTS idx_inbound_events_time ON inbound_events(event_time DESC, created_at DESC, id DESC);
CREATE INDEX IF NOT EXISTS idx_inbound_events_outbound_message ON inbound_events(outbound_message_id) WHERE outbound_message_id IS NOT NULL;
-- 总览页按时间窗统计回复量和耗时是按完成时间筛的，没有这个索引就得全表扫。
-- 只索引已完成的行：处理中的行 completed_at 是 NULL，从来不参与这类查询。
CREATE INDEX IF NOT EXISTS idx_inbound_events_completed_at ON inbound_events(completed_at) WHERE completed_at IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_inbound_events_priority_claim ON inbound_events(status, available_at, priority DESC, event_time, created_at, id);
CREATE INDEX IF NOT EXISTS idx_repository_issue_drafts_group_status_time ON repository_issue_drafts(group_id, status, created_at DESC);
`)
	if err != nil {
		return err
	}
	if err := s.addInboundEventProfileColumn(); err != nil {
		return err
	}
	if err := s.addInboundEventHandoffColumns(); err != nil {
		return err
	}
	if err := s.migrateUserProfilesToBotScope(); err != nil {
		return err
	}
	if err := s.migrateGroupConfigsToBotScope(); err != nil {
		return err
	}
	if err := s.dropBotProfilesActiveID(); err != nil {
		return err
	}
	if err := s.addMessageSearchExtraColumn(); err != nil {
		return err
	}
	if err := s.migrateSlang(); err != nil {
		return err
	}
	if err := s.migrateNotebook(); err != nil {
		return err
	}
	if err := s.migrateMessageReactions(); err != nil {
		return err
	}
	if err := s.migrateMessageSpeakers(); err != nil {
		return err
	}
	if err := s.migrateSelfNotes(); err != nil {
		return err
	}
	if err := s.migrateWallet(); err != nil {
		return err
	}
	if err := s.migrateRoom(); err != nil {
		return err
	}
	if err := s.migrateWalletProposals(); err != nil {
		return err
	}
	if err := s.migrateFeed(); err != nil {
		return err
	}
	if err := s.migrateNotebookGlobalScopeToBot(); err != nil {
		return err
	}
	if err := s.addMessageEventProfileColumn(); err != nil {
		return err
	}
	if err := s.addUserProfilePortraitColumn(); err != nil {
		return err
	}
	if err := s.addMemoryJobTimeoutColumn(); err != nil {
		return err
	}
	if err := s.backfillRecallNoticeAudits(); err != nil {
		return err
	}
	if err := s.addUserProfileAIJudgmentColumn(); err != nil {
		return err
	}
	return nil
}

// addInboundEventProfileColumn 给事件表补上机器人维度。
//
// 事件本来就带 profile_id，但只躺在 payload 的 JSON 里，SQL 过滤不到：控制台想
// 「只看这台机器人的事件」就得把整段历史读出来在内存里筛。这里补一列，并从已有
// payload 里回填一次，老库升级后历史事件同样可以按机器人过滤。
func (s *SQLiteStore) addInboundEventProfileColumn() error {
	has, err := s.hasColumn("inbound_events", "profile_id")
	if err != nil || has {
		return err
	}
	if _, err := s.db.Exec(`ALTER TABLE inbound_events ADD COLUMN profile_id TEXT`); err != nil {
		return err
	}
	// json_extract 在 SQLite 3.38 之后随 JSON1 默认可用；万一这个构建里没有，
	// 回填失败不该挡住启动——新事件仍会写入正确的列。
	if _, err := s.db.Exec(`
UPDATE inbound_events
SET profile_id = TRIM(COALESCE(json_extract(payload, '$.profile_id'), ''))
WHERE COALESCE(profile_id, '') = ''
`); err != nil {
		log.Printf("storage: backfill inbound event profile_id skipped: %v", err)
	}
	if _, err := s.db.Exec(`CREATE INDEX IF NOT EXISTS idx_inbound_events_profile_time ON inbound_events(profile_id, event_time DESC)`); err != nil {
		return err
	}
	return nil
}

// addUserProfilePortraitColumn 给人员画像表补上画像列。
//
// 老库里这张表只有好感度、互动次数和最近说过的话；画像（住在哪、做什么、什么
// 生活习惯）是新加的一栏。补列即可，不需要回填：画像只能从后续对话里攒，凭历史
// 消息硬猜等于给每个人编一份没人说过的资料。
func (s *SQLiteStore) addUserProfilePortraitColumn() error {
	has, err := s.hasColumn("user_profiles", "portrait")
	if err != nil || has {
		return err
	}
	_, err = s.db.Exec(`ALTER TABLE user_profiles ADD COLUMN portrait TEXT NOT NULL DEFAULT ''`)
	return err
}

// addMemoryJobTimeoutColumn 给记忆任务表补上连续超时计数。
//
// 老库补列即可，不回填：升级时还在排队的任务从 0 开始数，最多多试几次，仍受
// 总次数上限约束。
func (s *SQLiteStore) addMemoryJobTimeoutColumn() error {
	has, err := s.hasColumn("memory_jobs", "consecutive_timeouts")
	if err != nil || has {
		return err
	}
	_, err = s.db.Exec(`ALTER TABLE memory_jobs ADD COLUMN consecutive_timeouts INTEGER NOT NULL DEFAULT 0`)
	return err
}

// hasColumn 判断表里有没有这一列，用于幂等地补列。
func (s *SQLiteStore) hasColumn(table, column string) (bool, error) {
	rows, err := s.db.Query(`SELECT name FROM pragma_table_info(?)`, table)
	if err != nil {
		return false, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return false, err
		}
		if strings.EqualFold(name, column) {
			return true, rows.Err()
		}
	}
	return false, rows.Err()
}

// migrateUserProfilesToBotScope 把人员画像和好感度改成按机器人各记一份。
//
// 一个人在 QQ 上和在 Telegram 上面对的是两台机器人、两种关系，共用一份好感度和
// 长期记忆会让「Telegram 上的它记得你在 QQ 说过什么」，那不是同一个角色。
//
// 已有数据归给迁移时的当前配置档：历史上通常只有一台在跑，这些记忆本来就是它攒
// 下来的。其余机器人从空白开始，而不是复制一份——复制等于凭空给每台都编造一段
// 它没经历过的关系。
func (s *SQLiteStore) migrateUserProfilesToBotScope() error {
	has, err := s.hasColumn("user_profiles", "bot_profile_id")
	if err != nil {
		return err
	}
	owner := s.currentBotProfileID()
	if !has {
		if err := s.rebuildUserProfilesWithBotScope(owner); err != nil {
			return err
		}
	}
	changesHas, err := s.hasColumn("user_favorability_changes", "bot_profile_id")
	if err != nil {
		return err
	}
	if !changesHas {
		if _, err := s.db.Exec(`ALTER TABLE user_favorability_changes ADD COLUMN bot_profile_id TEXT NOT NULL DEFAULT ''`); err != nil {
			return err
		}
		if _, err := s.db.Exec(`UPDATE user_favorability_changes SET bot_profile_id = ? WHERE COALESCE(bot_profile_id, '') = ''`, owner); err != nil {
			return err
		}
	}
	if _, err := s.db.Exec(`CREATE INDEX IF NOT EXISTS idx_user_favorability_changes_scope ON user_favorability_changes(bot_profile_id, user_id, id DESC)`); err != nil {
		return err
	}
	return nil
}

// rebuildUserProfilesWithBotScope 重建表来换主键：SQLite 改不了已有表的主键，
// 只能新建、搬数据、换名。
func (s *SQLiteStore) rebuildUserProfilesWithBotScope(owner string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.Exec(`
CREATE TABLE IF NOT EXISTS user_profiles_scoped (
  bot_profile_id TEXT NOT NULL DEFAULT '',
  user_id TEXT NOT NULL,
  display_name TEXT,
  favorability INTEGER NOT NULL,
  message_count INTEGER NOT NULL,
  memories TEXT NOT NULL,
  portrait TEXT NOT NULL DEFAULT '',
  last_seen_at TEXT,
  updated_at TEXT NOT NULL,
  PRIMARY KEY (bot_profile_id, user_id)
)`); err != nil {
		return err
	}
	// 画像列不从老表里取：能走到这一步的库比画像还老，那一列根本不存在。新表
	// 直接建成当前形状，后面的 addUserProfilePortraitColumn 就是个空操作。
	if _, err := tx.Exec(`
INSERT OR REPLACE INTO user_profiles_scoped (bot_profile_id, user_id, display_name, favorability, message_count, memories, portrait, last_seen_at, updated_at)
SELECT ?, user_id, display_name, favorability, message_count, memories, '', last_seen_at, updated_at FROM user_profiles
`, owner); err != nil {
		return err
	}
	if _, err := tx.Exec(`DROP TABLE user_profiles`); err != nil {
		return err
	}
	if _, err := tx.Exec(`ALTER TABLE user_profiles_scoped RENAME TO user_profiles`); err != nil {
		return err
	}
	return tx.Commit()
}

// migrateMemoryJobsDreamKind 为旧库的 memory_jobs.kind 放开 'dream' 枚举。
// 存量库的表定义里带 CHECK (kind IN ('event', 'summary'))，SQLite 改不了已有表的
// CHECK 约束，只能在检测到旧定义时原位重建表并保留全部待跑与已完成记录。
// 一次性升级迁移代码自加入起保留 6 个月。
func (s *SQLiteStore) migrateMemoryJobsDreamKind() error {
	var createSQL sql.NullString
	err := s.db.QueryRow(`SELECT sql FROM sqlite_master WHERE type = 'table' AND name = 'memory_jobs'`).Scan(&createSQL)
	if errors.Is(err, sql.ErrNoRows) || !createSQL.Valid {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect memory_jobs schema: %w", err)
	}
	if strings.Contains(createSQL.String, "'dream'") {
		return nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.Exec(`
CREATE TABLE IF NOT EXISTS memory_jobs_v2 (
  id TEXT PRIMARY KEY,
  kind TEXT NOT NULL CHECK (kind IN ('event', 'summary', 'dream')),
  session TEXT NOT NULL,
  payload TEXT NOT NULL,
  status TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'processing', 'done')),
  attempts INTEGER NOT NULL DEFAULT 0 CHECK (attempts >= 0),
  available_at INTEGER NOT NULL,
  lease_owner TEXT,
  lease_until INTEGER,
  last_error TEXT,
  consecutive_timeouts INTEGER NOT NULL DEFAULT 0,
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL,
  completed_at INTEGER
)`); err != nil {
		return err
	}
	if _, err := tx.Exec(`
INSERT INTO memory_jobs_v2 (
  id, kind, session, payload, status, attempts, available_at, lease_owner, lease_until,
  last_error, consecutive_timeouts, created_at, updated_at, completed_at
)
SELECT id, kind, session, payload, status, attempts, available_at, lease_owner, lease_until,
       last_error, COALESCE(consecutive_timeouts, 0), created_at, updated_at, completed_at
FROM memory_jobs`); err != nil {
		return err
	}
	if _, err := tx.Exec(`DROP TABLE memory_jobs`); err != nil {
		return err
	}
	if _, err := tx.Exec(`ALTER TABLE memory_jobs_v2 RENAME TO memory_jobs`); err != nil {
		return err
	}
	if _, err := tx.Exec(`CREATE INDEX IF NOT EXISTS idx_memory_jobs_claim ON memory_jobs(status, available_at, created_at, id)`); err != nil {
		return err
	}
	if _, err := tx.Exec(`CREATE INDEX IF NOT EXISTS idx_memory_jobs_lease ON memory_jobs(status, lease_until)`); err != nil {
		return err
	}
	return tx.Commit()
}

// currentBotProfileID 读老库里那台机器人的 ID，供迁移决定历史数据的归属。
// 读不到（全新库、或还没配过机器人）就归到空作用域，后续第一次写入会带上真实 ID。
func (s *SQLiteStore) currentBotProfileID() string {
	set, ok, err := s.LoadBotProfiles(context.Background())
	if err != nil || !ok {
		return ""
	}
	// 需要这次迁移的都是多机器人之前的老库，那时只有一台机器人，就是列表里第一台。
	if set = set.WithDefaults(); len(set.Profiles) > 0 {
		return strings.TrimSpace(set.Profiles[0].ID)
	}
	return ""
}

// dropBotProfilesActiveID 删掉机器人配置集里遗留的 active_id。
//
// 配置集以前记着「当前激活的机器人」，运行时和控制台都已不再有这个概念。这个键
// 留在库里没有任何作用，只会让人以为它还在生效，所以启动时直接删掉。只改这一个键，
// 其余内容原样写回；已经没有这个键时不写库。
func (s *SQLiteStore) dropBotProfilesActiveID() error {
	ctx := context.Background()
	var raw map[string]json.RawMessage
	ok, err := s.loadJSON(ctx, botProfilesKey, &raw)
	if err != nil || !ok {
		return err
	}
	if _, exists := raw["active_id"]; !exists {
		return nil
	}
	delete(raw, "active_id")
	return s.saveJSON(ctx, botProfilesKey, raw)
}

// migrateGroupConfigsToBotScope 给已有群配置补上机器人归属。
//
// 群配置存的是一整个 JSON，不是表，所以迁移就是读出来、填上、写回去。和人员画像
// 一样归给迁移时的当前配置档：这些触发词和回复策略本来就是那台机器人在用的。
func (s *SQLiteStore) migrateGroupConfigsToBotScope() error {
	ctx := context.Background()
	set, ok, err := s.LoadBotGroupConfigs(ctx)
	if err != nil || !ok || len(set.Groups) == 0 {
		return err
	}
	owner := s.currentBotProfileID()
	if owner == "" {
		// 还没配过机器人时不动：留着空归属，等第一台机器人建起来再说，
		// 免得把配置绑到一个不存在的 ID 上。
		return nil
	}
	changed := false
	for index := range set.Groups {
		if strings.TrimSpace(set.Groups[index].BotProfileID) == "" {
			set.Groups[index].BotProfileID = owner
			changed = true
		}
	}
	// 老控制台可能在专属记录之外又写出一条空作用域记录。补归属后按
	// (机器人, 群) 去重，保留更新时间最新的一份，确保用户最后一次保存真正生效。
	deduplicated := make([]assistant.GroupConfig, 0, len(set.Groups))
	positions := make(map[string]int, len(set.Groups))
	for _, cfg := range set.Groups {
		key := strings.TrimSpace(cfg.BotProfileID) + "\x00" + strings.TrimSpace(cfg.GroupID)
		if position, exists := positions[key]; exists {
			changed = true
			if !cfg.UpdatedAt.Before(deduplicated[position].UpdatedAt) {
				deduplicated[position] = cfg
			}
			continue
		}
		positions[key] = len(deduplicated)
		deduplicated = append(deduplicated, cfg)
	}
	set.Groups = deduplicated
	if !changed {
		return nil
	}
	return s.SaveBotGroupConfigs(ctx, set)
}

// addMessageSearchExtraColumn 给老库补上检索附加列。图片描述这类「消息发出来
// 之后才算出来的可检索文本」写在这里，不动 text 正文列。
func (s *SQLiteStore) addMessageSearchExtraColumn() error {
	rows, err := s.db.Query(`PRAGMA table_info(message_events)`)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var (
			cid                 int
			name, columnType    string
			notNull, primaryKey int
			defaultValue        sql.NullString
		)
		if err := rows.Scan(&cid, &name, &columnType, &notNull, &defaultValue, &primaryKey); err != nil {
			return err
		}
		if strings.EqualFold(name, "search_extra") {
			return rows.Err()
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	_, err = s.db.Exec(`ALTER TABLE message_events ADD COLUMN search_extra TEXT`)
	return err
}

// migrateNotebookGlobalScopeToBot 把那本所有机器人共用的全局笔记本搬给当前配置档。
//
// 同一个梗在两台机器人那里可以有不同的记法，共用一本会让它们互相改对方的释义。
// 和画像、群配置一样：已有条目归给迁移时的当前档，其余机器人从空本开始。
func (s *SQLiteStore) migrateNotebookGlobalScopeToBot() error {
	owner := s.currentBotProfileID()
	if owner == "" {
		return nil
	}
	target := assistant.NotebookScopeBotPrefix + owner
	// 目标作用域已经有条目时说明迁移跑过了，不重复搬。
	var existing int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM notebook_entries WHERE scope_key = ?`, target).Scan(&existing); err != nil {
		return err
	}
	if existing > 0 {
		return nil
	}
	if _, err := s.db.Exec(`UPDATE notebook_entries SET scope_key = ? WHERE scope_key = ?`, target, assistant.NotebookScopeGlobal); err != nil {
		return err
	}
	return nil
}

// addMessageEventProfileColumn 给消息表补上机器人维度，供总览按机器人统计。
// 和事件表同一套做法：补列、从 payload 回填一次、建索引。
func (s *SQLiteStore) addMessageEventProfileColumn() error {
	has, err := s.hasColumn("message_events", "profile_id")
	if err != nil || has {
		return err
	}
	if _, err := s.db.Exec(`ALTER TABLE message_events ADD COLUMN profile_id TEXT`); err != nil {
		return err
	}
	if _, err := s.db.Exec(`
UPDATE message_events
SET profile_id = TRIM(COALESCE(json_extract(payload, '$.profile_id'), ''))
WHERE COALESCE(profile_id, '') = ''
`); err != nil {
		log.Printf("storage: backfill message event profile_id skipped: %v", err)
	}
	if _, err := s.db.Exec(`CREATE INDEX IF NOT EXISTS idx_message_events_profile_time ON message_events(profile_id, event_time DESC)`); err != nil {
		return err
	}
	return nil
}

func (s *SQLiteStore) backfillRecallNoticeAudits() error {
	_, err := s.db.Exec(`
INSERT OR IGNORE INTO inbound_events (
  id, session, kind, group_id, user_id, message_id, event_time, payload,
  priority, status, attempts, available_at, outcome, decision, decision_reason,
  created_at, updated_at, completed_at
)
SELECT
  id, session, kind, group_id, user_id, message_id, event_time, payload,
  0, 'done', 0, event_time * 1000000000,
  'notice_' || json_extract(payload, '$.sub_type'), 'notice', '已记录平台通知',
  event_time * 1000000000, event_time * 1000000000, event_time * 1000000000
FROM message_events
WHERE kind = 'notice'
  AND json_extract(payload, '$.sub_type') IN ('group_recall', 'friend_recall')
`)
	if err != nil {
		return fmt.Errorf("backfill recall notice audits: %w", err)
	}
	return nil
}

func (s *SQLiteStore) LoadReplySuppressions(ctx context.Context) ([]assistant.ReplySuppression, bool, error) {
	var items []assistant.ReplySuppression
	ok, err := s.loadJSON(ctx, replySuppressionsKey, &items)
	return items, ok, err
}

func (s *SQLiteStore) SaveReplySuppressions(ctx context.Context, items []assistant.ReplySuppression) error {
	return s.saveJSON(ctx, replySuppressionsKey, items)
}
