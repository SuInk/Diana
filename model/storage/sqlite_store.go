// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/SuInk/diana/model/assistant"
	"github.com/SuInk/diana/model/browserbox"
	"github.com/SuInk/diana/model/browserctl"
	"github.com/SuInk/diana/model/browsersource"
	"github.com/SuInk/diana/model/desktopctl"
	"github.com/SuInk/diana/model/llm"
	"github.com/SuInk/diana/model/updater"

	_ "modernc.org/sqlite"
)

const (
	defaultDatabasePath   = "data/diana.db"
	llmProfilesKey        = "llm_profiles"
	llmRegistryKey        = "llm_provider_registry"
	botProfilesKey        = "bot_profiles"
	botSeedProfileKey     = "bot_seed_profile"
	llmSeedProfileKey     = "llm_seed_profile"
	botPersonasKey        = "bot_personas"
	botReplyTonesKey      = "bot_reply_tones"
	botWorldBookKey       = "bot_world_book"
	botGroupConfigKey     = "bot_group_configs"
	pluginStateKey        = "plugin_states"
	remindersKey          = "reminders"
	updatePolicyKey       = "system_update_policy"
	replySuppressionsKey  = "bot_reply_suppressions"
	webuiAuthKey          = "webui_auth"
	webuiSessionsKey      = "webui_sessions"
	releaseCacheKey       = "system_release_cache"
	updateGitHubTokenKey  = "system_update_github_token"
	inboundRecoveryKey    = "bot_inbound_recovery_checkpoint"
	browserControlKey     = "browser_control"
	desktopControlKey     = "desktop_control"
	desktopControlJobsKey = "desktop_control_jobs"
	browserBoxKey         = "browser_box"
	browserSourceKey      = "browser_source"
	browserSandboxKey     = "browser_sandbox"
)

type SQLiteStore struct {
	db     *sql.DB
	readDB *sql.DB
	path   string
	// historyFTS 表示历史检索能否走 FTS5 倒排索引。个别构建里 FTS5 不可用，
	// 那时回退到 LIKE 检索：慢，但功能不中断。
	historyFTS bool
	// historyVectors 表示语义向量表是否可用。
	historyVectors bool
	// vectorCache 缓存单会话检索要比的量化向量，见 message_history_vector_cache.go。
	vectorCache  *messageVectorCache
	userMemoryMu sync.Mutex
	retryMu      sync.Mutex
	// debugTracePruned/debugTraceSinceOnce 服务于调试轨迹文件，见 debug_trace_files.go。
	debugTracePruned    atomic.Int64
	debugTraceSinceOnce sync.Once
	// mediaUsagePrunedDay 是生图计数表上一次清理过期记录的日期，见 media_generation_usage.go。
	mediaUsagePrunedDay atomic.Value
	// memoryEventJobDelay 覆盖事件记忆任务的攒批窗口，nil 表示沿用默认值。
	memoryEventJobDelay *time.Duration
	// walCancel/walDone 控制 WAL 回收巡检，见 wal_maintenance.go。
	walCancel context.CancelFunc
	walDone   chan struct{}
}

// SetMemoryEventJobDelay 覆盖事件记忆任务入队后的等待时间。0 表示入队即可领取，
// 测试用它去掉攒批窗口。只在启动时或测试里设置一次。
func (s *SQLiteStore) SetMemoryEventJobDelay(delay time.Duration) {
	if s == nil {
		return
	}
	if delay < 0 {
		delay = 0
	}
	s.memoryEventJobDelay = &delay
}

func (s *SQLiteStore) memoryEventDelay() time.Duration {
	if s == nil || s.memoryEventJobDelay == nil {
		return assistant.MemoryEventJobDelay
	}
	return *s.memoryEventJobDelay
}

// ResolveDatabasePath 返回 NewSQLiteStore 会打开的数据库文件绝对路径，供打开
// 数据库之前就要知道位置的启动步骤使用（例如迁移前备份）。内存库和 file: URI
// 没有对应的普通文件，返回空字符串。
func ResolveDatabasePath(path string) (string, error) {
	if path == "" {
		path = defaultDatabasePath
	}
	if path == ":memory:" || strings.HasPrefix(path, "file:") {
		return "", nil
	}
	absPath, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("resolve sqlite path: %w", err)
	}
	return absPath, nil
}

// NewSQLiteStore 打开 SQLite 数据库并执行迁移。
func NewSQLiteStore(path string) (*SQLiteStore, error) {
	if path == "" {
		path = defaultDatabasePath
	}
	resolvedPath, err := ResolveDatabasePath(path)
	if err != nil {
		return nil, err
	}
	if resolvedPath != "" {
		path = resolvedPath
	}
	// 数据库目录可能不存在，先创建目录再打开 SQLite 文件。
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	if _, err := db.Exec(`
PRAGMA journal_mode = WAL;
PRAGMA busy_timeout = 5000;
PRAGMA foreign_keys = ON;
`); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("configure sqlite: %w", err)
	}
	store := &SQLiteStore{db: db, path: resolvedPath}
	if err := store.migrate(); err != nil {
		_ = db.Close()
		return nil, err
	}
	if err := store.openEventReader(); err != nil {
		_ = db.Close()
		return nil, err
	}
	store.startWALMaintenance()
	return store, nil
}

// Path returns the absolute path of the SQLite database opened by this store.
// The Release updater uses it after shutdown to create a consistent backup.
func (s *SQLiteStore) Path() string {
	if s == nil {
		return ""
	}
	return s.path
}

// Close 关闭 SQLite 数据库连接。
func (s *SQLiteStore) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	s.stopWALMaintenance()
	if s.vectorCache != nil {
		s.vectorCache.close()
	}
	var readErr error
	if s.readDB != nil {
		readErr = s.readDB.Close()
	}
	return errors.Join(readErr, s.db.Close())
}

// LoadLLMProfiles 读取提供商配置集。
func (s *SQLiteStore) LoadLLMProfiles(ctx context.Context) (llm.ProfileSet, bool, error) {
	var set llm.ProfileSet
	ok, err := s.loadJSON(ctx, llmProfilesKey, &set)
	// 思考强度改由机器人的用途插槽单独设置，旧版存在提供商上的值不再生效。
	for i := range set.Profiles {
		set.Profiles[i].Config.ReasoningEffort = ""
	}
	return set, ok, err
}

// SaveLLMProfiles 保存提供商配置集。
func (s *SQLiteStore) SaveLLMProfiles(ctx context.Context, set llm.ProfileSet) error {
	return s.saveJSON(ctx, llmProfilesKey, set)
}

// LoadLLMProviderRegistry reads the versioned provider/model document.
func (s *SQLiteStore) LoadLLMProviderRegistry(ctx context.Context) (llm.ProviderRegistryDocument, bool, error) {
	var document llm.ProviderRegistryDocument
	ok, err := s.loadJSON(ctx, llmRegistryKey, &document)
	return document, ok, err
}

// SaveLLMProviderRegistry persists the provider/model document.
func (s *SQLiteStore) SaveLLMProviderRegistry(ctx context.Context, document llm.ProviderRegistryDocument) error {
	return s.saveJSON(ctx, llmRegistryKey, document)
}

// LoadBotProfiles 读取 OneBot v11 机器人配置集。
func (s *SQLiteStore) LoadBotProfiles(ctx context.Context) (assistant.ProfileSet, bool, error) {
	var set assistant.ProfileSet
	ok, err := s.loadJSON(ctx, botProfilesKey, &set)
	return set, ok, err
}

// SaveBotProfiles 保存 OneBot v11 机器人配置集。
func (s *SQLiteStore) SaveBotProfiles(ctx context.Context, set assistant.ProfileSet) error {
	return s.saveJSON(ctx, botProfilesKey, set)
}

// SeedProfile 记着从 config.yaml 播种出来的那一份配置档（机器人或模型提供商）的 ID。
//
// 配置集只有在 WebUI 保存过之后才落库，没保存过的部署每次启动都从 config.yaml
// 重新播种；档案 ID 如果也跟着每次重新生成，按 ID 记的数据（记忆、群配置、编码任务
// 归属、机器人的模型绑定）一重启就全对不上了。所以只把 ID 单独钉在库里，配置本身
// 照旧从 config.yaml 读，改了参数重启仍然生效。
type SeedProfile struct {
	ID string `json:"id"`
	// LegacyIDs 只有机器人用：修复之前这台种子机器人每次重启用过的旧 ID，只在第一次
	// 钉 ID 时从本库的历史里收集一次。它们都出自本实例自己的数据库，所以能确定是这台
	// 机器人的，可以用来认领按旧 ID 记下的编码任务。
	LegacyIDs []string `json:"legacy_ids,omitempty"`
}

// LoadBotSeedProfile 读取种子机器人的固定档案 ID。
func (s *SQLiteStore) LoadBotSeedProfile(ctx context.Context) (SeedProfile, bool, error) {
	var seed SeedProfile
	ok, err := s.loadJSON(ctx, botSeedProfileKey, &seed)
	return seed, ok, err
}

// SaveBotSeedProfile 保存种子机器人的固定档案 ID。
func (s *SQLiteStore) SaveBotSeedProfile(ctx context.Context, seed SeedProfile) error {
	return s.saveJSON(ctx, botSeedProfileKey, seed)
}

// LoadLLMSeedProfile 读取种子模型提供商配置档的固定 ID。
func (s *SQLiteStore) LoadLLMSeedProfile(ctx context.Context) (SeedProfile, bool, error) {
	var seed SeedProfile
	ok, err := s.loadJSON(ctx, llmSeedProfileKey, &seed)
	return seed, ok, err
}

// SaveLLMSeedProfile 保存种子模型提供商配置档的固定 ID。
func (s *SQLiteStore) SaveLLMSeedProfile(ctx context.Context, seed SeedProfile) error {
	return s.saveJSON(ctx, llmSeedProfileKey, seed)
}

// RecentBotProfileIDs 列出本库消息记录里出现过的机器人档案 ID，最近用过的在前。
//
// 只看本库的消息和入站事件：这两张表只记本实例收到的消息，里面的 ID 一定是本实例
// 某台机器人的。空 ID 是多机器人之前的老数据，不算。
func (s *SQLiteStore) RecentBotProfileIDs(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT profile_id, MAX(event_time) AS last_seen FROM (
  SELECT profile_id, event_time FROM message_events WHERE COALESCE(profile_id, '') <> ''
  UNION ALL
  SELECT profile_id, event_time FROM inbound_events WHERE COALESCE(profile_id, '') <> ''
)
GROUP BY profile_id
ORDER BY last_seen DESC, profile_id`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var ids []string
	seen := map[string]bool{}
	for rows.Next() {
		var id string
		var lastSeen int64
		if err := rows.Scan(&id, &lastSeen); err != nil {
			return nil, err
		}
		if id = strings.TrimSpace(id); id != "" && !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	return ids, rows.Err()
}

// LoadBotPersonas 读取人设库。
func (s *SQLiteStore) LoadBotPersonas(ctx context.Context) (assistant.PersonaSet, bool, error) {
	var set assistant.PersonaSet
	ok, err := s.loadJSON(ctx, botPersonasKey, &set)
	return set, ok, err
}

// SaveBotPersonas 保存人设库。
func (s *SQLiteStore) SaveBotPersonas(ctx context.Context, set assistant.PersonaSet) error {
	return s.saveJSON(ctx, botPersonasKey, set)
}

// LoadBotReplyTones reads the named final-wording preference library.
func (s *SQLiteStore) LoadBotReplyTones(ctx context.Context) (assistant.ReplyToneSet, bool, error) {
	var set assistant.ReplyToneSet
	ok, err := s.loadJSON(ctx, botReplyTonesKey, &set)
	return set, ok, err
}

// SaveBotReplyTones saves the named final-wording preference library.
func (s *SQLiteStore) SaveBotReplyTones(ctx context.Context, set assistant.ReplyToneSet) error {
	return s.saveJSON(ctx, botReplyTonesKey, set)
}

// LoadWorldBook 读取世界书（世界观设定库）。
func (s *SQLiteStore) LoadWorldBook(ctx context.Context) (assistant.WorldBook, bool, error) {
	var tree assistant.WorldBook
	ok, err := s.loadJSON(ctx, botWorldBookKey, &tree)
	return tree, ok, err
}

// SaveWorldBook 保存世界书。
func (s *SQLiteStore) SaveWorldBook(ctx context.Context, tree assistant.WorldBook) error {
	return s.saveJSON(ctx, botWorldBookKey, tree)
}

// LoadBotGroupConfigs 读取 群级机器人配置。
func (s *SQLiteStore) LoadBotGroupConfigs(ctx context.Context) (assistant.GroupConfigSet, bool, error) {
	var set assistant.GroupConfigSet
	ok, err := s.loadJSON(ctx, botGroupConfigKey, &set)
	return set, ok, err
}

// SaveBotGroupConfigs 保存 群级机器人配置。
func (s *SQLiteStore) SaveBotGroupConfigs(ctx context.Context, set assistant.GroupConfigSet) error {
	return s.saveJSON(ctx, botGroupConfigKey, set)
}

// WebUIAuth 是 WebUI 管理密码的持久化记录。
type WebUIAuth struct {
	Username     string    `json:"username"`
	PasswordHash string    `json:"password_hash"`
	Salt         string    `json:"salt"`
	Iterations   int       `json:"iterations"`
	UpdatedAt    time.Time `json:"updated_at"`
}

// WebUISession 是一次已登录会话；只存 token 哈希，不落明文。
type WebUISession struct {
	ID         string    `json:"id,omitempty"`
	TokenHash  string    `json:"token_hash"`
	DeviceName string    `json:"device_name,omitempty"`
	UserAgent  string    `json:"user_agent,omitempty"`
	IPAddress  string    `json:"ip_address,omitempty"`
	CreatedAt  time.Time `json:"created_at,omitempty"`
	LastSeenAt time.Time `json:"last_seen_at,omitempty"`
	ExpiresAt  time.Time `json:"expires_at"`
}

// WebUISessionSet 是全部有效会话集合。
type WebUISessionSet struct {
	Sessions []WebUISession `json:"sessions"`
}

// LoadWebUIAuth 读取 WebUI 管理密码记录。
func (s *SQLiteStore) LoadWebUIAuth(ctx context.Context) (WebUIAuth, bool, error) {
	var auth WebUIAuth
	ok, err := s.loadJSON(ctx, webuiAuthKey, &auth)
	return auth, ok, err
}

// SaveWebUIAuth 保存 WebUI 管理密码记录。
func (s *SQLiteStore) SaveWebUIAuth(ctx context.Context, auth WebUIAuth) error {
	return s.saveJSON(ctx, webuiAuthKey, auth)
}

// LoadWebUISessions 读取 WebUI 登录会话集合。
func (s *SQLiteStore) LoadWebUISessions(ctx context.Context) (WebUISessionSet, bool, error) {
	var set WebUISessionSet
	ok, err := s.loadJSON(ctx, webuiSessionsKey, &set)
	return set, ok, err
}

// SaveWebUISessions 保存 WebUI 登录会话集合。
func (s *SQLiteStore) SaveWebUISessions(ctx context.Context, set WebUISessionSet) error {
	return s.saveJSON(ctx, webuiSessionsKey, set)
}

// LoadBrowserControl 读取浏览器控制的策略与令牌。
func (s *SQLiteStore) LoadBrowserControl(ctx context.Context) (browserctl.Document, bool, error) {
	var doc browserctl.Document
	ok, err := s.loadJSON(ctx, browserControlKey, &doc)
	return doc, ok, err
}

// SaveBrowserControl 保存浏览器控制的策略与令牌。令牌只存哈希，见 browserctl.Token。
func (s *SQLiteStore) SaveBrowserControl(ctx context.Context, doc browserctl.Document) error {
	return s.saveJSON(ctx, browserControlKey, doc)
}

// LoadDesktopControl 读取桌面控制的策略与令牌。
func (s *SQLiteStore) LoadDesktopControl(ctx context.Context) (desktopctl.Document, bool, error) {
	var doc desktopctl.Document
	ok, err := s.loadJSON(ctx, desktopControlKey, &doc)
	return doc, ok, err
}

// SaveDesktopControl 保存桌面控制的策略与令牌。
func (s *SQLiteStore) SaveDesktopControl(ctx context.Context, doc desktopctl.Document) error {
	return s.saveJSON(ctx, desktopControlKey, doc)
}

// LoadDesktopJobs 读取桌面控制持久任务。
func (s *SQLiteStore) LoadDesktopJobs(ctx context.Context) ([]desktopctl.Job, error) {
	var jobs []desktopctl.Job
	ok, err := s.loadJSON(ctx, desktopControlJobsKey, &jobs)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, nil
	}
	return jobs, nil
}

// SaveDesktopJobs 保存桌面控制持久任务。
func (s *SQLiteStore) SaveDesktopJobs(ctx context.Context, jobs []desktopctl.Job) error {
	if jobs == nil {
		jobs = []desktopctl.Job{}
	}
	return s.saveJSON(ctx, desktopControlJobsKey, jobs)
}

// LoadBrowserSource 读取浏览器来源的优先级。
func (s *SQLiteStore) LoadBrowserSource(ctx context.Context) (browsersource.Settings, bool, error) {
	var doc browsersource.Settings
	ok, err := s.loadJSON(ctx, browserSourceKey, &doc)
	return doc, ok, err
}

// SaveBrowserSource 保存浏览器来源的优先级。
func (s *SQLiteStore) SaveBrowserSource(ctx context.Context, doc browsersource.Settings) error {
	return s.saveJSON(ctx, browserSourceKey, doc)
}

// LoadBrowserSandbox 读取浏览器沙箱档位（sandbox / auto / off）。
func (s *SQLiteStore) LoadBrowserSandbox(ctx context.Context) (string, bool, error) {
	var doc struct {
		Mode string `json:"mode"`
	}
	ok, err := s.loadJSON(ctx, browserSandboxKey, &doc)
	return doc.Mode, ok, err
}

// SaveBrowserSandbox 保存浏览器沙箱档位。
func (s *SQLiteStore) SaveBrowserSandbox(ctx context.Context, mode string) error {
	return s.saveJSON(ctx, browserSandboxKey, map[string]string{"mode": mode})
}

// LoadBrowserBox 读取内置浏览器的配置。
func (s *SQLiteStore) LoadBrowserBox(ctx context.Context) (browserbox.Document, bool, error) {
	var doc browserbox.Document
	defer s.observeStorage(ctx, "loadBrowserBox", "read")()
	var raw string
	err := s.eventReader().QueryRowContext(ctx, `SELECT value FROM app_state WHERE key = ?`, browserBoxKey).Scan(&raw)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return doc, false, nil
		}
		return doc, false, err
	}
	if err := json.Unmarshal([]byte(raw), &doc); err != nil {
		return doc, false, fmt.Errorf("decode %s: %w", browserBoxKey, err)
	}
	// 旧版本没有保存 headful 字段。保留显式 false，同时让旧配置按项目约定
	// 迁移到有头浏览器，避免 WebUI 看似正常但搜索实际跑在无头 Chrome。
	var envelope struct {
		Settings map[string]json.RawMessage `json:"settings"`
	}
	if err := json.Unmarshal([]byte(raw), &envelope); err == nil {
		if _, exists := envelope.Settings["headful"]; !exists {
			doc.Settings.Headful = true
		}
	}
	return doc, true, nil
}

// SaveBrowserBox 保存内置浏览器的配置。登录态不在这里，它在 profile 目录里。
func (s *SQLiteStore) SaveBrowserBox(ctx context.Context, doc browserbox.Document) error {
	return s.saveJSON(ctx, browserBoxKey, doc)
}

// LoadPluginStates 读取插件状态。
func (s *SQLiteStore) LoadPluginStates(ctx context.Context) (map[string]assistant.PersistedPluginState, bool, error) {
	var states map[string]assistant.PersistedPluginState
	ok, err := s.loadJSON(ctx, pluginStateKey, &states)
	return states, ok, err
}

// SavePluginStates 保存插件状态。
func (s *SQLiteStore) SavePluginStates(ctx context.Context, states map[string]assistant.PersistedPluginState) error {
	return s.saveJSON(ctx, pluginStateKey, states)
}

// LoadReminders 读取提醒列表。
func (s *SQLiteStore) LoadReminders(ctx context.Context) ([]assistant.Reminder, bool, error) {
	var reminders []assistant.Reminder
	ok, err := s.loadJSON(ctx, remindersKey, &reminders)
	return reminders, ok, err
}

// SaveReminders 保存提醒列表。
func (s *SQLiteStore) SaveReminders(ctx context.Context, reminders []assistant.Reminder) error {
	return s.saveJSON(ctx, remindersKey, reminders)
}

// LoadUpdatePolicy loads the persistent OTA automation policy.
func (s *SQLiteStore) LoadUpdatePolicy(ctx context.Context) (updater.UpdatePolicy, bool, error) {
	var policy updater.UpdatePolicy
	ok, err := s.loadJSON(ctx, updatePolicyKey, &policy)
	return policy, ok, err
}

// SaveUpdatePolicy persists the OTA automation policy across restarts.
func (s *SQLiteStore) SaveUpdatePolicy(ctx context.Context, policy updater.UpdatePolicy) error {
	return s.saveJSON(ctx, updatePolicyKey, policy)
}

// LoadReleaseCache loads the persisted GitHub Release metadata cache.
func (s *SQLiteStore) LoadReleaseCache(ctx context.Context) ([]byte, bool, error) {
	var payload json.RawMessage
	ok, err := s.loadJSON(ctx, releaseCacheKey, &payload)
	return append([]byte(nil), payload...), ok, err
}

// SaveReleaseCache persists GitHub Release metadata and rate-limit reset state.
func (s *SQLiteStore) SaveReleaseCache(ctx context.Context, payload []byte) error {
	if !json.Valid(payload) {
		return errors.New("invalid system release cache JSON")
	}
	return s.saveJSON(ctx, releaseCacheKey, json.RawMessage(payload))
}

// LoadUpdateGitHubToken loads the optional token used only for GitHub update metadata requests.
func (s *SQLiteStore) LoadUpdateGitHubToken(ctx context.Context) (string, bool, error) {
	var token string
	ok, err := s.loadJSON(ctx, updateGitHubTokenKey, &token)
	return token, ok, err
}

// SaveUpdateGitHubToken persists the optional GitHub update token.
func (s *SQLiteStore) SaveUpdateGitHubToken(ctx context.Context, token string) error {
	return s.saveJSON(ctx, updateGitHubTokenKey, strings.TrimSpace(token))
}

// LoadInboundRecoveryCheckpoint returns the latest instant when the channel
// was known to be online. The coordinator uses it to size reconnect backfill.
func (s *SQLiteStore) LoadInboundRecoveryCheckpoint(ctx context.Context) (time.Time, bool, error) {
	var checkpoint time.Time
	ok, err := s.loadJSON(ctx, inboundRecoveryKey, &checkpoint)
	return checkpoint, ok, err
}

// SaveInboundRecoveryCheckpoint persists the online boundary across restarts.
func (s *SQLiteStore) SaveInboundRecoveryCheckpoint(ctx context.Context, connectedAt time.Time) error {
	return s.saveJSON(ctx, inboundRecoveryKey, connectedAt.UTC())
}

// migrate 创建或升级 SQLite 表结构。
func (s *SQLiteStore) migrate() error {
	// app_state 用 key-value JSON 保存配置类状态；app_logs 单独建表方便按时间倒序查询。
	_, err := s.db.Exec(`
CREATE TABLE IF NOT EXISTS app_state (
  key TEXT PRIMARY KEY,
  value TEXT NOT NULL,
  updated_at DATETIME DEFAULT CURRENT_TIMESTAMP
);

CREATE TABLE IF NOT EXISTS image_model_records (
  scope TEXT NOT NULL,
  message_id TEXT NOT NULL,
  payload TEXT NOT NULL,
  created_at INTEGER NOT NULL,
  PRIMARY KEY(scope, message_id)
);
CREATE INDEX IF NOT EXISTS image_model_records_recent ON image_model_records(scope, created_at DESC);

CREATE TABLE IF NOT EXISTS app_logs (
  id TEXT PRIMARY KEY,
  kind TEXT NOT NULL,
  level TEXT NOT NULL,
  action TEXT NOT NULL,
  message TEXT NOT NULL,
  detail TEXT,
  actor TEXT,
  target TEXT,
  metadata TEXT,
  created_at TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_app_logs_kind_created_at ON app_logs(kind, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_app_logs_created_at ON app_logs(created_at DESC);
CREATE INDEX IF NOT EXISTS idx_app_logs_action_created_at ON app_logs(action, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_app_logs_trace_target ON app_logs(kind, action, target, created_at ASC);
`)
	if err != nil {
		return err
	}
	if err := s.removeLLMOAuthState(); err != nil {
		return err
	}
	if err := s.migrateDecisionProviders(); err != nil {
		return err
	}
	if err := s.migrateRestoredFeatures(); err != nil {
		return err
	}
	if err := s.migrateContextHistory(); err != nil {
		return err
	}
	if err := s.migrateOutboundMessageMap(); err != nil {
		return err
	}
	if err := s.migrateGroupPromptSessions(); err != nil {
		return err
	}
	if err := s.migrateLogTimestampsToUTC(); err != nil {
		return err
	}
	if err := s.markLogActionNamesMigratedIfEmpty(); err != nil {
		return err
	}
	if err := s.migrateTelegramRichMessagesDefaultOn(); err != nil {
		return err
	}
	if err := s.migratePersonaHabits(); err != nil {
		return err
	}
	if err := s.migratePersonaReplyRules(); err != nil {
		return err
	}
	if err := s.ensureStickerAssets(); err != nil {
		return err
	}
	if err := s.migrateMemoryJobsDreamKind(); err != nil {
		return err
	}
	if err := s.migrateMemoryLedger(); err != nil {
		return err
	}
	if err := s.migrateAgentToolCalls(); err != nil {
		return err
	}
	if err := s.migrateIdentityBodyAccounts(); err != nil {
		return err
	}
	if err := s.migrateIdentityLinks(); err != nil {
		return err
	}
	if err := s.migrateGoalHistory(); err != nil {
		return err
	}
	if err := s.migrateMediaGenerationUsage(); err != nil {
		return err
	}
	if err := s.migrateAdminChat(); err != nil {
		return err
	}
	if err := s.migrateBilling(); err != nil {
		return err
	}
	s.ensureHotPathIndexes()
	s.historyFTS = ensureMessageHistoryFTS(s.db)
	s.historyVectors = ensureMessageHistoryVectors(s.db)
	if s.historyVectors {
		s.vectorCache = newMessageVectorCache()
	}
	return nil
}

// saveJSON 将指定 key 的结构体编码为 JSON 保存。
func (s *SQLiteStore) saveJSON(ctx context.Context, key string, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	// 同一个 key 反复覆盖，updated_at 用于后续排查配置最后一次写入时间。
	_, err = s.db.ExecContext(ctx, `
INSERT INTO app_state (key, value, updated_at)
VALUES (?, ?, CURRENT_TIMESTAMP)
ON CONFLICT(key) DO UPDATE SET value=excluded.value, updated_at=CURRENT_TIMESTAMP
`, key, string(data))
	return err
}

// loadJSON 读取指定 key 的 JSON 并解码。
func (s *SQLiteStore) loadJSON(ctx context.Context, key string, dest any) (bool, error) {
	defer s.observeStorage(ctx, "loadJSON", "read")()
	var raw string
	err := s.eventReader().QueryRowContext(ctx, `SELECT value FROM app_state WHERE key = ?`, key).Scan(&raw)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			// bool 返回值表示“没有保存过”，调用方据此使用 config.yaml 里的播种配置或内置默认值。
			return false, nil
		}
		return false, err
	}
	if err := json.Unmarshal([]byte(raw), dest); err != nil {
		return false, fmt.Errorf("decode %s: %w", key, err)
	}
	return true, nil
}
