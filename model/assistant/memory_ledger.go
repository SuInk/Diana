// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"time"
)

const (
	MemoryLedgerStageWindow = "window"
	MemoryLedgerStageDream  = "dream"

	MemoryLedgerStatusApplied = "applied"
	MemoryLedgerStatusNoop    = "noop"
	MemoryLedgerStatusFailed  = "failed"

	MemoryLedgerChatGroup   = "group"
	MemoryLedgerChatPrivate = "private"
)

// MemoryLedgerParticipant 记录一次后台合批或做梦涉及的发言者。
type MemoryLedgerParticipant struct {
	UserID     string `json:"user_id"`
	SenderName string `json:"sender_name,omitempty"`
}

// MemoryLedgerMemoryChange 记录单条结构化记忆在本次任务中的变更。
// Action 取值：added / updated / merged / corrected / forgotten / public_wiki / summary / thread。
type MemoryLedgerMemoryChange struct {
	Action          string `json:"action"`
	Key             string `json:"key"`
	Kind            string `json:"kind,omitempty"`
	SubjectUserID   string `json:"subject_user_id,omitempty"`
	SubjectName     string `json:"subject_name,omitempty"`
	Entity          string `json:"entity,omitempty"`
	Topic           string `json:"topic,omitempty"`
	Content         string `json:"content,omitempty"`
	PreviousContent string `json:"previous_content,omitempty"`
	Reason          string `json:"reason,omitempty"`
}

// MemoryLedgerPortraitChange 记录本次任务落库的一条人员画像变更。
type MemoryLedgerPortraitChange struct {
	UserID     string `json:"user_id"`
	SenderName string `json:"sender_name,omitempty"`
	Field      string `json:"field"`
	Label      string `json:"label"`
	Value      string `json:"value"`
	Source     string `json:"source,omitempty"`
}

// MemoryLedgerFavorabilityChange 记录本次任务落库的一条好感度变化。
type MemoryLedgerFavorabilityChange struct {
	UserID      string `json:"user_id"`
	SenderName  string `json:"sender_name,omitempty"`
	BeforeScore int    `json:"before_score"`
	AfterScore  int    `json:"after_score"`
	Delta       int    `json:"delta"`
	Reason      string `json:"reason,omitempty"`
}

// MemoryLedgerRecord 是后台短窗合批与做梦深整的持久化账本行。
type MemoryLedgerRecord struct {
	ID                      int64                            `json:"id"`
	BotProfileID            string                           `json:"bot_profile_id,omitempty"`
	Session                 string                           `json:"session"`
	ChatKind                string                           `json:"chat_kind"`
	GroupID                 string                           `json:"group_id,omitempty"`
	Stage                   string                           `json:"stage"`
	Manual                  bool                             `json:"manual,omitempty"`
	Status                  string                           `json:"status"`
	TriggerReason           string                           `json:"trigger_reason,omitempty"`
	MessageCount            int                              `json:"message_count"`
	WindowStart             time.Time                        `json:"window_start,omitempty"`
	WindowEnd               time.Time                        `json:"window_end,omitempty"`
	Participants            []MemoryLedgerParticipant        `json:"participants"`
	MemoryChanges           []MemoryLedgerMemoryChange       `json:"memory_changes"`
	MemoryChangeCount       int                              `json:"memory_change_count"`
	PortraitChanges         []MemoryLedgerPortraitChange     `json:"portrait_changes"`
	PortraitChangeCount     int                              `json:"portrait_change_count"`
	FavorabilityChanges     []MemoryLedgerFavorabilityChange `json:"favorability_changes"`
	FavorabilityChangeCount int                              `json:"favorability_change_count"`
	MoodDelta               int                              `json:"mood_delta,omitempty"`
	StyleUpdated            bool                             `json:"style_updated,omitempty"`
	StylePreview            string                           `json:"style_preview,omitempty"`
	Model                   string                           `json:"model,omitempty"`
	InputTokens             int64                            `json:"input_tokens"`
	CachedInputTokens       int64                            `json:"cached_input_tokens"`
	OutputTokens            int64                            `json:"output_tokens"`
	TotalTokens             int64                            `json:"total_tokens"`
	DurationMS              int64                            `json:"duration_ms"`
	SummaryNote             string                           `json:"summary_note,omitempty"`
	Error                   string                           `json:"error,omitempty"`
	CreatedAt               time.Time                        `json:"created_at"`
}

// MemoryLedgerFilter 控制控制台账本的筛选与翻页。
type MemoryLedgerFilter struct {
	BotProfileID string
	Stage        string
	// Session 只看这一个会话（精确匹配）。
	Session          string
	Statuses         []string
	ChatKind         string
	GroupID          string
	Person           string
	Query            string
	Model            string
	Since            time.Time
	ManualOnly       bool
	HasMemoryChanges bool
	HasStyleUpdate   bool
	BeforeID         int64
	Limit            int
}

// MemoryLedgerSummary 汇总筛选范围内的短窗与做梦开销和产出。
type MemoryLedgerSummary struct {
	TotalRuns           int   `json:"total_runs"`
	WindowRuns          int   `json:"window_runs"`
	DreamRuns           int   `json:"dream_runs"`
	AppliedRuns         int   `json:"applied_runs"`
	FailedRuns          int   `json:"failed_runs"`
	MemoryChanges       int   `json:"memory_changes"`
	PortraitChanges     int   `json:"portrait_changes"`
	FavorabilityChanges int   `json:"favorability_changes"`
	StyleUpdates        int   `json:"style_updates"`
	InputTokens         int64 `json:"input_tokens"`
	CachedInputTokens   int64 `json:"cached_input_tokens"`
	OutputTokens        int64 `json:"output_tokens"`
	TotalTokens         int64 `json:"total_tokens"`
}

// MemoryLedgerStore 是 StructuredMemoryStore 的可选扩展能力，记录并查询整理账本。
type MemoryLedgerStore interface {
	RecordMemoryLedger(ctx context.Context, record MemoryLedgerRecord) (MemoryLedgerRecord, error)
	ListMemoryLedger(ctx context.Context, filter MemoryLedgerFilter) ([]MemoryLedgerRecord, error)
	SummarizeMemoryLedger(ctx context.Context, filter MemoryLedgerFilter) (MemoryLedgerSummary, error)
	LatestDream(ctx context.Context, botProfileID, session string) (DreamCursor, bool, error)
}

// DreamCursor 是某会话最近一次没失败的做梦：什么时候做的（自动做梦冷却看它），
// 以及当时整理到了哪条消息（WindowEnd，下一次从这里往后接着整理）。
type DreamCursor struct {
	At        time.Time
	WindowEnd time.Time
}

// SessionDreamCursor 是某个会话最近一次没失败的做梦。
type SessionDreamCursor struct {
	ProfileID string
	Session   string
	DreamCursor
}

// DreamCursorLister 列出每个会话最近一次没失败的做梦。启动时用它把重启前积下、
// 还没整理的会话补进做梦巡检名单：巡检名单只在内存里，原先要等重启后又来够消息
// 才认得这个会话。
type DreamCursorLister interface {
	ListDreamCursors(ctx context.Context) ([]SessionDreamCursor, error)
}
