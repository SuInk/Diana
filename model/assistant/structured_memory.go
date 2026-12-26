// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"strings"
	"time"
)

type MemoryKind string

const (
	MemoryKindFact        MemoryKind = "fact"
	MemoryKindPreference  MemoryKind = "preference"
	MemoryKindEpisode     MemoryKind = "episode"
	MemoryKindInstruction MemoryKind = "instruction"
	MemoryKindSummary     MemoryKind = "summary"
	// MemoryKindThread 是每个会话唯一的「当前进行状态」便签：正在聊什么、推进
	// 到哪、做了什么决定、还悬着什么。它和 summary 的分工是「进行中 vs 已归档」。
	//
	// 结构化记忆答得了「关于这个人我知道哪些事实」，答不了「我们刚才聊到哪一步」——
	// 离散事实点里没有叙事线索。历史被裁掉之后这条线就断了，thread 补的正是它。
	// 因此它不参加相关性检索：跟当前消息像不像无关，每轮都注入。
	MemoryKindThread MemoryKind = "thread"
)

// ThreadMemoryKey 返回某个会话的线程便签 key。每个会话恒定一条，靠 supersedes_id
// 滚动更新，不按日期或主题分裂。
func ThreadMemoryKey(session string) string {
	return "thread." + strings.TrimSpace(session)
}

type MemoryCandidateAction string

const (
	MemoryActionUpsert MemoryCandidateAction = "upsert"
	MemoryActionForget MemoryCandidateAction = "forget"
)

type MemorySourceType string

const (
	MemorySourceExplicit MemorySourceType = "explicit"
	MemorySourceInferred MemorySourceType = "inferred"
	MemorySourceSummary  MemorySourceType = "summary"
)

type MemoryVisibility string

const (
	// MemoryVisibilitySession keeps a memory inside the private chat or group
	// in which it was learned.
	MemoryVisibilitySession MemoryVisibility = "session"
	// MemoryVisibilityUser allows a non-sensitive, explicit memory about the
	// current speaker to follow that speaker across conversations.
	MemoryVisibilityUser MemoryVisibility = "user"
)

type MemoryStatus string

const (
	MemoryStatusActive     MemoryStatus = "active"
	MemoryStatusSuperseded MemoryStatus = "superseded"
	MemoryStatusForgotten  MemoryStatus = "forgotten"
)

// MemoryCandidate is proposed by the LLM memory gate. Storage still validates
// scope, confidence, versioning, and provenance before it becomes canonical.
type MemoryCandidate struct {
	Action        MemoryCandidateAction `json:"action"`
	Key           string                `json:"key"`
	Kind          MemoryKind            `json:"kind"`
	Topic         string                `json:"topic"`
	Entity        string                `json:"entity,omitempty"`
	Content       string                `json:"content,omitempty"`
	Evidence      string                `json:"evidence,omitempty"`
	SourceType    MemorySourceType      `json:"source_type"`
	Confidence    float64               `json:"confidence"`
	Importance    float64               `json:"importance"`
	Visibility    MemoryVisibility      `json:"visibility"`
	Sensitive     bool                  `json:"sensitive"`
	RetentionDays int                   `json:"retention_days,omitempty"`
	// SourceIndex 指向 current_batch 里的下标：攒批门控时一次调用覆盖多条消息，
	// 候选要能各自回指到真正支撑它的那条，出处和时间才不会张冠李戴。
	// 用指针是为了区分「模型没标」和「模型标了 0」：前者归到最新那条，后者是
	// 真的指向批次里第一条。
	SourceIndex *int `json:"source_index,omitempty"`
	// ObsoleteKeys 是这条合并后该淘汰的旧键，只由做梦的合并操作填写。存储层在同一个
	// 事务里先写新记忆，写成了才让它们失效；新记忆没写成，旧的一条都不动。
	ObsoleteKeys []string `json:"-"`
}

// StructuredMemoryItem is a derived view over immutable message events.
// Superseded entries remain queryable in SQLite for audit and conflict repair.
type StructuredMemoryItem struct {
	ID               string           `json:"id"`
	ScopeKey         string           `json:"scope_key"`
	SubjectUserID    string           `json:"subject_user_id,omitempty"`
	SubjectName      string           `json:"subject_name,omitempty"`
	Key              string           `json:"key"`
	Kind             MemoryKind       `json:"kind"`
	Topic            string           `json:"topic"`
	Entity           string           `json:"entity,omitempty"`
	Content          string           `json:"content"`
	Evidence         string           `json:"evidence,omitempty"`
	SourceType       MemorySourceType `json:"source_type"`
	SourceSession    string           `json:"source_session"`
	SourceGroupID    string           `json:"source_group_id,omitempty"`
	SourceMessageID  string           `json:"source_message_id,omitempty"`
	SourceEventTime  time.Time        `json:"source_event_time,omitzero"`
	Confidence       float64          `json:"confidence"`
	Importance       float64          `json:"importance"`
	Visibility       MemoryVisibility `json:"visibility"`
	Sensitive        bool             `json:"sensitive"`
	ExpiresAt        time.Time        `json:"expires_at,omitzero"`
	LastVerifiedAt   time.Time        `json:"last_verified_at,omitzero"`
	Version          int              `json:"version"`
	SupersedesID     string           `json:"supersedes_id,omitempty"`
	Status           MemoryStatus     `json:"status"`
	CreatedAt        time.Time        `json:"created_at"`
	UpdatedAt        time.Time        `json:"updated_at"`
	RetrievalScore   float64          `json:"retrieval_score,omitempty"`
	RetrievalReason  string           `json:"retrieval_reason,omitempty"`
	AssociationScore float64          `json:"-"`
	AssociationLabel string           `json:"-"`
	CompactRecall    bool             `json:"-"`
	// LinkedSubject 表示这是当前发言者关联账号的个人记忆，排序时和本人的记忆同等对待。
	LinkedSubject bool `json:"-"`
	// MentionedSubject 表示这是当前消息点到的那个人的记忆，排序时提权。
	MentionedSubject bool `json:"-"`
}

type MemoryWriteRequest struct {
	SubjectUserID   string
	SubjectName     string
	Session         string
	EventKind       EventKind
	GroupID         string
	SourceMessageID string
	SourceEventTime time.Time
	Candidates      []MemoryCandidate
}

type StructuredMemoryQuery struct {
	PersonaID        string
	RecentSpeakerIDs []string
	IDs              []string
	RelatedEntities  []string
	RelatedTopics    []string
	SubjectUserID    string
	Session          string
	GroupID          string
	Text             string
	SearchTerms      []string
	Now              time.Time
	MaxCandidates    int
	// Unlimited 不设候选条数上限，MaxCandidates 被忽略。只给 memory 工具的检索翻页用：
	// 工具要报真实总数、翻得完全部命中；自动注入上下文仍按 MaxCandidates 取候选窗口。
	Unlimited bool
	Kinds     []MemoryKind
	// ExcludeKinds 剔除指定类型。回复提示词用它排掉 thread：那一层由专门的通道
	// 常驻注入，再被相关性检索捞一次就成了重复注入。
	ExcludeKinds            []MemoryKind
	CrossGroup              bool
	IncludeCrossGroupThread bool
	GroupSessionPrefix      string
	// CrossGroupRestricted 为 true 时，其他群的记忆只从 CrossGroupSessions 这几个会话里取
	// （当前发言者核实过也在的群，见 crossGroupVisibility）；列表为空就一条都不取。
	CrossGroupRestricted bool
	CrossGroupSessions   []string
	// Explicitly opted-in foreign profile namespaces. Only non-personal,
	// non-sensitive group memories may be selected through these prefixes.
	CrossPlatformGroupPrefixes []string
	// 仅用于全局和同一人设的明确范围键，不能据此读取对方的群聊、私聊或账号记忆。
	CrossPlatformProfiles []string
	// SharedPublicOnly reserves candidate space for related facts/summaries
	// outside the current conversation. Membership is applied through
	// CrossGroupRestricted/CrossGroupSessions, not here.
	SharedPublicOnly bool
	// CurrentSessionOnly 只保留当前会话作用域的记忆，连当前发言者自己的
	// visibility=user 记忆也一并排除。它与 CrossGroup 是两件事：后者控制的是
	// 其他群的会话记忆。回复提示词不要设这一项，否则长期记忆会整类失效。
	CurrentSessionOnly bool
	// LinkedSubjects 是和当前发言者同属一个人的其他账号。它们的 visibility=user
	// 记忆只按各自机器人的命名空间读出来，别的记忆一概不放开，见 identity_link_context.go。
	LinkedSubjects []StructuredMemorySubject
	// MentionedSubjectUserIDs 是当前消息点到的其他人（@、引用、正文里的昵称）。只给
	// 这些人的记忆在候选排序和打分里提权，不放开任何可见性。
	MentionedSubjectUserIDs []string
}

// StructuredMemorySubject 是一个账号的个人记忆所在：Namespace 是会话前缀
// （多机器人时是「机器人 ID:」，单机器人时为空），UserID 是账号。
type StructuredMemorySubject struct {
	Namespace string
	UserID    string
}

type MemoryJobKind string

const (
	MemoryJobEvent   MemoryJobKind = "event"
	MemoryJobSummary MemoryJobKind = "summary"
	MemoryJobDream   MemoryJobKind = "dream"

	// MemoryWindowBatchMax 是单次短窗合批消息上限：会话积攒满这么多条待提取消息时
	// 立即触发合批，不再继续等静默窗口。
	MemoryWindowBatchMax = 25
)

type MemoryJobPayload struct {
	Kind          MemoryJobKind  `json:"kind"`
	ProfileID     string         `json:"profile_id,omitempty"`
	Session       string         `json:"session"`
	GroupID       string         `json:"group_id,omitempty"`
	TriggerReason string         `json:"trigger_reason,omitempty"`
	Manual        bool           `json:"manual,omitempty"`
	Nonce         string         `json:"nonce,omitempty"`
	Event         MessageEvent   `json:"event,omitempty"`
	Events        []MessageEvent `json:"events,omitempty"`
}

type MemoryJob struct {
	ID       string
	Payload  MemoryJobPayload
	Attempts int
	// LastError 是上一次失败留下的原始报错，放弃任务时写进日志详情。
	LastError string
	// ConsecutiveTimeouts 是到这次领取为止连续超时的次数，由 MemoryJobTimeoutRetrier
	// 维护；存储没实现它时恒为 0，只按 Attempts 放弃。
	ConsecutiveTimeouts int
}

// StructuredMemoryStore keeps extraction work durable and stores the derived
// memory view separately from user relationship profiles.
type StructuredMemoryStore interface {
	EnqueueMemoryJob(ctx context.Context, payload MemoryJobPayload) (id string, inserted bool, err error)
	ClaimNextMemoryJob(ctx context.Context, leaseOwner string, leaseUntil time.Time) (MemoryJob, bool, error)
	CompleteMemoryJob(ctx context.Context, id string, leaseOwner string) error
	RetryMemoryJob(ctx context.Context, id string, leaseOwner string, availableAt time.Time, lastError string) error
	ReleaseMemoryJobLeases(ctx context.Context, leaseOwner string) error
	ApplyMemoryCandidates(ctx context.Context, request MemoryWriteRequest) ([]StructuredMemoryItem, error)
	ListStructuredMemories(ctx context.Context, query StructuredMemoryQuery) ([]StructuredMemoryItem, error)
}

// MemoryJobBatchClaimer 是可选能力：一次领走同一会话、同一机器人的多条事件任务，
// 交给一次短窗合批调用统一处理。存储没实现它时退回一条一条领。
type MemoryJobBatchClaimer interface {
	ClaimMemoryJobBatch(ctx context.Context, leaseOwner string, leaseUntil time.Time, max int) ([]MemoryJob, error)
}

// MemoryJobDeferrer 是可选能力：上游整体不可用时把任务放回队列，但不耗它的重试
// 次数。存储没实现它时退回 RetryMemoryJob，照常计数。
type MemoryJobDeferrer interface {
	DeferMemoryJob(ctx context.Context, id string, leaseOwner string, availableAt time.Time, lastError string, refundCutoff time.Time) error
}

// MemoryJobTimeoutRetrier 是可选能力：超时失败时把任务放回队列并累加连续超时次数。
// RetryMemoryJob 负责把这个计数清零；DeferMemoryJob（上游整体不可用）不动它。
// 存储没实现它时退回 RetryMemoryJob，超时和其他失败一样只按总次数放弃。
type MemoryJobTimeoutRetrier interface {
	RetryTimedOutMemoryJob(ctx context.Context, id string, leaseOwner string, availableAt time.Time, lastError string) error
}

// StructuredMemoryTouchStore 是可选能力：把「这条记忆刚刚被检索命中」写回去。
//
// 单独成接口而不是并进 StructuredMemoryStore，是为了不强迫所有实现都提供触达
// 记录——没有它时软遗忘退化成纯按事件时间衰减，其余行为不变。
type StructuredMemoryTouchStore interface {
	TouchStructuredMemories(ctx context.Context, ids []string, at time.Time) error
}

// StructuredMemoryForgetStore 是可选能力：按 ID 让一条还生效的记忆失效，供 memory
// 工具的 forget 用。和门控的 forget 一样只改状态不删行，出处还查得到；返回 false
// 表示这条本来就不是生效状态。
type StructuredMemoryForgetStore interface {
	ForgetStructuredMemory(ctx context.Context, id string) (bool, error)
}
