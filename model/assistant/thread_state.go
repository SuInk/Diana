// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/SuInk/diana/internal/secretmask"
)

const (
	dianaThreadStateToolName       = "thread_state"
	defaultThreadStateTTL          = 30 * time.Minute
	minimumThreadStateTTL          = time.Minute
	maximumThreadStateTTL          = 24 * time.Hour
	maximumThreadStatePayloadBytes = 8 * 1024
	maximumActiveThreadStates      = 4
	threadStateInlineStatusBytes   = 3 * 1024
	// threadStateLockedKeysField 是 state 里记录「锁定字段」的保留键。锁定的字段在任务结束
	// 前不能被改写：线上一局群聊猜谜，谜底存进了发起者的个人范围，别人来问时读不到，
	// 模型就重新出题并一路改写谜底，前后答案自相矛盾。
	threadStateLockedKeysField = "_locked_keys"
	privateThreadStateMarker   = "【临时线程状态，仅用于完成当前多轮任务；scope=user 仅属于当前发言者，scope=session 由当前会话参与者共享；不得复述、泄露或当作长期记忆；当前消息与任务无关时不要使用或提及】"
)

var ErrThreadStateVersionConflict = errors.New("thread state version conflict")

type ThreadStateScope string

const (
	ThreadStateScopeUser    ThreadStateScope = "user"
	ThreadStateScopeSession ThreadStateScope = "session"
)

type ThreadStateStatus string

const (
	ThreadStateActive    ThreadStateStatus = "active"
	ThreadStateCompleted ThreadStateStatus = "completed"
	ThreadStateCancelled ThreadStateStatus = "cancelled"
	ThreadStateExpired   ThreadStateStatus = "expired"
)

// ThreadState 是 Diana 自己创建、只在一个多轮任务内有效的临时状态。
// user 作用域用于私有猜谜、计划和表单；session 作用域用于多人棋局等共同任务。
// 它不是用户画像或长期记忆，任务结束后必须清理。
type ThreadState struct {
	ID              string            `json:"id"`
	ProfileID       string            `json:"profile_id,omitempty"`
	Session         string            `json:"session"`
	UserID          string            `json:"user_id"`
	Scope           ThreadStateScope  `json:"scope"`
	TaskKind        string            `json:"task_kind"`
	State           json.RawMessage   `json:"state"`
	Version         int               `json:"version"`
	Status          ThreadStateStatus `json:"status"`
	SourceMessageID string            `json:"source_message_id,omitempty"`
	CreatedAt       time.Time         `json:"created_at"`
	UpdatedAt       time.Time         `json:"updated_at"`
	ExpiresAt       time.Time         `json:"expires_at"`
}

type ThreadStatePutRequest struct {
	ProfileID       string
	Session         string
	UserID          string
	Scope           ThreadStateScope
	TaskKind        string
	State           json.RawMessage
	ExpectedVersion int
	SourceMessageID string
	Now             time.Time
	ExpiresAt       time.Time
}

type ThreadStateEndRequest struct {
	ProfileID       string
	Session         string
	UserID          string
	Scope           ThreadStateScope
	TaskKind        string
	ExpectedVersion int
	Status          ThreadStateStatus
	Now             time.Time
}

type ThreadStateStore interface {
	PutThreadState(context.Context, ThreadStatePutRequest) (ThreadState, error)
	ListActiveThreadStates(ctx context.Context, profileID, session, userID string, now time.Time, limit int) ([]ThreadState, error)
	EndThreadState(context.Context, ThreadStateEndRequest) (ThreadState, error)
}

func (r *Runtime) SetThreadStateStore(store ThreadStateStore) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.threadStates = store
}

func (r *Runtime) threadStateStore() ThreadStateStore {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.threadStates
}

func (r *Runtime) privateThreadStateContext(ctx context.Context, event MessageEvent) string {
	text, _ := r.privateThreadStateContextDetailed(ctx, event)
	return text
}

// privateThreadStateContextDetailed 同时返回真正注入的状态条目，供管理员事件审计
// 展示。本地状态仍不会进入公开回复或普通操作日志。
func (r *Runtime) privateThreadStateContextDetailed(ctx context.Context, event MessageEvent) (string, []ThreadState) {
	store := r.threadStateStore()
	if store == nil || strings.TrimSpace(event.UserID) == "" {
		return "", nil
	}
	loadCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	items, err := store.ListActiveThreadStates(loadCtx, strings.TrimSpace(event.ProfileID), sessionKey(event), strings.TrimSpace(event.UserID), r.clock(), maximumActiveThreadStates)
	if err != nil {
		return "", nil
	}
	if len(items) == 0 {
		return "", nil
	}
	type privateState struct {
		ID        string           `json:"id"`
		Scope     ThreadStateScope `json:"scope"`
		TaskKind  string           `json:"task_kind"`
		State     json.RawMessage  `json:"state,omitempty"`
		Version   int              `json:"version"`
		ExpiresAt string           `json:"expires_at"`
		ReadVia   string           `json:"read_via,omitempty"`
	}
	payload := make([]privateState, 0, len(items))
	remaining := threadStateInlineStatusBytes
	for _, item := range items {
		entry := privateState{
			ID:        item.ID,
			Scope:     item.Scope,
			TaskKind:  item.TaskKind,
			Version:   item.Version,
			ExpiresAt: item.ExpiresAt.Format(time.RFC3339),
		}
		masked := secretmask.Known(string(item.State))
		masked = secretmask.QuotedCredentialPattern.ReplaceAllStringFunc(masked, func(field string) string {
			parts := secretmask.QuotedCredentialPattern.FindStringSubmatch(field)
			key := strings.ToLower(parts[2])
			// Game state uses secret_word for a hidden answer, not a credential.
			if key == "secret_word" || !secretmask.SensitiveName(key) {
				return field
			}
			return parts[1] + `"[REDACTED]"`
		})
		masked = secretmask.TokenPattern.ReplaceAllString(masked, "[REDACTED]")
		masked = secretmask.PrivateKeyPattern.ReplaceAllString(masked, "[REDACTED]")
		state := json.RawMessage(masked)
		if len(state) <= remaining && json.Valid(state) {
			entry.State = state
			remaining -= len(state)
		} else {
			entry.ReadVia = "用 thread_state 的 get 传入本条 scope 和 task_kind"
		}
		payload = append(payload, entry)
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return "", nil
	}
	return privateThreadStateMarker + "\n" + string(encoded), append([]ThreadState(nil), items...)
}

type dianaThreadStateTool struct {
	runtime *Runtime
	event   MessageEvent
}

func newDianaThreadStateTool(runtime *Runtime, event MessageEvent) *dianaThreadStateTool {
	return &dianaThreadStateTool{runtime: runtime, event: event}
}

func (*dianaThreadStateTool) Name() string { return dianaThreadStateToolName }

func (*dianaThreadStateTool) CollapseCatalogSignature() bool { return true }

func (*dianaThreadStateTool) CatalogDescription() string {
	return "保存、读取、结束自建多轮任务状态（猜谜、棋局、跨轮计划）；暗定谜底或跨轮中间态必须先 set 成功再说准备好了"
}

func (*dianaThreadStateTool) Description() string {
	// thread_state 在 replyFeaturedTools 里，目录写全文：「先 set 成功再说准备好了」
	// 要在模型想到加载它之前就看得到。
	return "保存、读取、结束 Diana 自建的多轮任务状态，不用长期记忆代替。" +
		"自己暗中选定目标（出谜底）、跨轮计划或临时中间状态，必须先 set 成功再说准备好了，不只记在思考里。" +
		"群里他人可能参与的任务（猜谜、棋局）用 scope=session，存完整规则、参与者、顺序和下一步，自出谜底用 locked_keys 锁住。" +
		"回答前先看注入的线程状态，没有就 get（可不传 task_kind）；读不到锁定谜底时如实说丢了，不要重新出题。结束用 complete，取消用 cancel。"
}

func (*dianaThreadStateTool) InputSchema() map[string]any {
	return toolObjectSchema([]string{"operation"}, map[string]any{
		"operation":   toolEnumParam("set 创建或更新；complete 正常结束；cancel 取消", "set", "get", "complete", "cancel"),
		"task_kind":   toolStringParam("任务类型，如 guess.character，勿含答案；get 外必填"),
		"scope":       toolEnumParam("user 仅当前发言者（默认）；session 会话共享，勿放参与者的私密信息", string(ThreadStateScopeUser), string(ThreadStateScopeSession)),
		"locked_keys": toolStringArrayParam("set：锁定的 state 顶层字段，结束前不可改、不可解锁"),
		"state": map[string]any{
			"type":                 "object",
			"description":          "set 必填：目标、约束和进度，≤8 KiB",
			"additionalProperties": true,
		},
		"expected_version": toolIntParam("当前版本，防并发覆盖；首次创建省略，冲突就重新 get 再改", 1, 1_000_000),
		"ttl_seconds":      toolIntParam("闲置有效期秒数，默认 1800", int(minimumThreadStateTTL/time.Second), int(maximumThreadStateTTL/time.Second)),
	})
}

func (t *dianaThreadStateTool) Run(ctx context.Context, input map[string]any) (string, error) {
	if t == nil || t.runtime == nil || t.runtime.threadStateStore() == nil {
		return "", fmt.Errorf("diana thread state: store is not configured")
	}
	userID := strings.TrimSpace(t.event.UserID)
	if userID == "" {
		return "", fmt.Errorf("无法识别当前发言者，不能操作临时线程状态")
	}
	operation := strings.ToLower(strings.TrimSpace(configToolString(input, "operation")))
	rawTaskKind := strings.TrimSpace(configToolString(input, "task_kind"))
	rawScope := strings.TrimSpace(configToolString(input, "scope"))
	taskKind := ""
	if operation != "get" || rawTaskKind != "" {
		normalized, err := normalizeThreadStateTaskKind(rawTaskKind)
		if err != nil {
			return "", err
		}
		taskKind = normalized
	}
	scope, err := normalizeThreadStateScope(rawScope)
	if err != nil {
		return "", err
	}
	stateUserID := threadStateScopeUserID(scope, userID)
	expectedVersion := threadStateInputInt(input, "expected_version")
	now := t.runtime.clock()
	store := t.runtime.threadStateStore()
	switch operation {
	case "set":
		stateValue, ok := input["state"]
		if !ok || stateValue == nil {
			return "", fmt.Errorf("set 必须提供 state")
		}
		existing, err := t.activeThreadState(ctx, scope, taskKind, userID, now)
		if err != nil {
			return "", err
		}
		lockedKeys, _, code, message := repositoryIssueStringList(input, "locked_keys", 20)
		if code != "" {
			return "", fmt.Errorf("locked_keys 格式不对：%s", message)
		}
		state, err := applyThreadStateLocks(stateValue, existing, lockedKeys)
		if err != nil {
			return "", err
		}
		if len(state) == 0 || len(state) > maximumThreadStatePayloadBytes {
			return "", fmt.Errorf("state 大小必须在 1 到 %d 字节之间", maximumThreadStatePayloadBytes)
		}
		ttl := time.Duration(threadStateInputInt(input, "ttl_seconds")) * time.Second
		if ttl == 0 {
			ttl = defaultThreadStateTTL
		}
		if ttl < minimumThreadStateTTL || ttl > maximumThreadStateTTL {
			return "", fmt.Errorf("ttl_seconds 必须在 %d 到 %d 之间", int(minimumThreadStateTTL/time.Second), int(maximumThreadStateTTL/time.Second))
		}
		item, err := store.PutThreadState(ctx, ThreadStatePutRequest{
			ProfileID:       strings.TrimSpace(t.event.ProfileID),
			Session:         sessionKey(t.event),
			UserID:          stateUserID,
			Scope:           scope,
			TaskKind:        taskKind,
			State:           state,
			ExpectedVersion: expectedVersion,
			SourceMessageID: strings.TrimSpace(t.event.MessageID),
			Now:             now,
			ExpiresAt:       now.Add(ttl),
		})
		if err != nil {
			return "", err
		}
		return marshalThreadStateToolResult("set", []ThreadState{item})
	case "get":
		items, err := store.ListActiveThreadStates(ctx, strings.TrimSpace(t.event.ProfileID), sessionKey(t.event), userID, now, maximumActiveThreadStates)
		if err != nil {
			return "", err
		}
		// 不传 task_kind 或 scope 时不按它过滤。以前两者都必须精确命中，模型记不清之前
		// 存成了什么类型，只能一个个猜，猜不中就当作没有、重新出题。
		filtered := items[:0]
		for _, item := range items {
			if (taskKind == "" || item.TaskKind == taskKind) && (rawScope == "" || item.Scope == scope) {
				filtered = append(filtered, item)
			}
		}
		return marshalThreadStateToolResult("get", filtered)
	case "complete", "cancel":
		status := ThreadStateCompleted
		if operation == "cancel" {
			status = ThreadStateCancelled
		}
		// 存储层结束时会清空状态；先把结束前的最终状态读出来放进结果，事后能在调用链里核对。
		final, err := t.activeThreadState(ctx, scope, taskKind, userID, now)
		if err != nil {
			return "", err
		}
		item, err := store.EndThreadState(ctx, ThreadStateEndRequest{
			ProfileID:       strings.TrimSpace(t.event.ProfileID),
			Session:         sessionKey(t.event),
			UserID:          stateUserID,
			Scope:           scope,
			TaskKind:        taskKind,
			ExpectedVersion: expectedVersion,
			Status:          status,
			Now:             now,
		})
		if err != nil {
			return "", err
		}
		if final != nil && len(item.State) == 0 {
			item.State = append(json.RawMessage(nil), final.State...)
		}
		return marshalThreadStateToolResult(operation, []ThreadState{item})
	default:
		return "", fmt.Errorf("不支持的 operation %q", operation)
	}
}

// activeThreadState 读出当前发言者可见、作用域和类型都对得上的那条进行中状态。
func (t *dianaThreadStateTool) activeThreadState(ctx context.Context, scope ThreadStateScope, taskKind, userID string, now time.Time) (*ThreadState, error) {
	items, err := t.runtime.threadStateStore().ListActiveThreadStates(ctx, strings.TrimSpace(t.event.ProfileID), sessionKey(t.event), userID, now, maximumActiveThreadStates)
	if err != nil {
		return nil, err
	}
	for index := range items {
		if items[index].Scope == scope && items[index].TaskKind == taskKind {
			return &items[index], nil
		}
	}
	return nil, nil
}

// applyThreadStateLocks 把锁定规则套到这次 set 上：已锁定的字段不能改，省略了就沿用原值；
// 锁定只增不减。返回编码后的 state。
func applyThreadStateLocks(stateValue any, existing *ThreadState, requested []string) (json.RawMessage, error) {
	encoded, err := json.Marshal(stateValue)
	if err != nil {
		return nil, fmt.Errorf("编码私有状态: %w", err)
	}
	var next map[string]any
	if err := json.Unmarshal(encoded, &next); err != nil || next == nil {
		if len(requested) > 0 || existing != nil && len(threadStateLockedKeys(existing.State)) > 0 {
			return nil, fmt.Errorf("使用 locked_keys 时 state 必须是对象")
		}
		return encoded, nil
	}
	var previous map[string]any
	locked := []string{}
	if existing != nil {
		_ = json.Unmarshal(existing.State, &previous)
		locked = threadStateLockedKeys(existing.State)
	}
	seen := map[string]bool{}
	for _, key := range locked {
		seen[key] = true
	}
	for _, key := range locked {
		oldValue, hadValue := previous[key]
		newValue, hasValue := next[key]
		if !hasValue {
			if hadValue {
				next[key] = oldValue
			}
			continue
		}
		oldJSON, _ := json.Marshal(oldValue)
		newJSON, _ := json.Marshal(newValue)
		if hadValue && string(oldJSON) != string(newJSON) {
			return nil, fmt.Errorf("字段 %s 已锁定，本任务内不能修改（当前值保持不变）；如果确实要换，先 complete 或 cancel 结束这一局再重新 set", key)
		}
	}
	for _, key := range requested {
		key = strings.TrimSpace(key)
		if key == "" || key == threadStateLockedKeysField || seen[key] {
			continue
		}
		if _, ok := next[key]; !ok {
			return nil, fmt.Errorf("locked_keys 里的 %s 不在 state 里", key)
		}
		seen[key] = true
		locked = append(locked, key)
	}
	if len(locked) > 0 {
		next[threadStateLockedKeysField] = locked
	} else {
		delete(next, threadStateLockedKeysField)
	}
	return json.Marshal(next)
}

func threadStateLockedKeys(state json.RawMessage) []string {
	var payload struct {
		Locked []string `json:"_locked_keys"`
	}
	if json.Unmarshal(state, &payload) != nil {
		return nil
	}
	return payload.Locked
}

func normalizeThreadStateScope(value string) (ThreadStateScope, error) {
	scope := ThreadStateScope(strings.ToLower(strings.TrimSpace(value)))
	if scope == "" {
		return ThreadStateScopeUser, nil
	}
	if scope != ThreadStateScopeUser && scope != ThreadStateScopeSession {
		return "", fmt.Errorf("scope 只能是 user 或 session")
	}
	return scope, nil
}

func threadStateScopeUserID(scope ThreadStateScope, userID string) string {
	if scope == ThreadStateScopeSession {
		return ""
	}
	return strings.TrimSpace(userID)
}

func normalizeThreadStateTaskKind(value string) (string, error) {
	value = strings.ToLower(strings.TrimSpace(value))
	if value == "" || len(value) > 64 {
		return "", fmt.Errorf("task_kind 长度必须在 1 到 64 之间")
	}
	for _, char := range value {
		if char >= 'a' && char <= 'z' || char >= '0' && char <= '9' || char == '.' || char == '-' || char == '_' {
			continue
		}
		return "", fmt.Errorf("task_kind 只能包含小写字母、数字、点、横线和下划线")
	}
	return value, nil
}

func threadStateInputInt(input map[string]any, key string) int {
	switch value := input[key].(type) {
	case int:
		return value
	case int64:
		return int(value)
	case float64:
		return int(value)
	case json.Number:
		parsed, _ := value.Int64()
		return int(parsed)
	}
	return 0
}

func marshalThreadStateToolResult(operation string, items []ThreadState) (string, error) {
	type view struct {
		ID       string           `json:"id"`
		Scope    ThreadStateScope `json:"scope"`
		TaskKind string           `json:"task_kind"`
		State    json.RawMessage  `json:"state,omitempty"`
		// FinalState 只在 complete/cancel 的结果里出现：结束前最后一版状态，供事后核对。
		FinalState json.RawMessage   `json:"final_state,omitempty"`
		Version    int               `json:"version"`
		Status     ThreadStateStatus `json:"status"`
		ExpiresAt  string            `json:"expires_at,omitempty"`
	}
	result := struct {
		OK        bool   `json:"ok"`
		Operation string `json:"operation"`
		Items     []view `json:"items"`
	}{OK: true, Operation: operation, Items: make([]view, 0, len(items))}
	for _, item := range items {
		state := append(json.RawMessage(nil), item.State...)
		var final json.RawMessage
		if item.Status != ThreadStateActive {
			final = state
			state = nil
		}
		result.Items = append(result.Items, view{
			ID: item.ID, Scope: item.Scope, TaskKind: item.TaskKind, State: state, FinalState: final, Version: item.Version,
			Status: item.Status, ExpiresAt: item.ExpiresAt.Format(time.RFC3339),
		})
	}
	encoded, err := json.Marshal(result)
	return string(encoded), err
}
