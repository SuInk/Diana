// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package storage

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/SuInk/diana/model/assistant"
	"github.com/google/uuid"
)

// SaveManualMemory 和自动提取共用版本链、来源表和容量限制。手动设置允许缩短或
// 清除有效期，因此即便正文没变，也不能走自动提取的“重复确认、只延长”分支。
func (s *SQLiteStore) SaveManualMemory(ctx context.Context, w assistant.ManualMemoryWrite) (assistant.StructuredMemoryItem, error) {
	var zero assistant.StructuredMemoryItem
	tx, err := s.beginWriteTx(ctx, "SaveManualMemory")
	if err != nil {
		return zero, err
	}
	defer observeTransaction("SaveManualMemory")()
	defer tx.Rollback()
	now := time.Now().UTC().Truncate(time.Second)
	if err := w.Validate(now); err != nil {
		return zero, err
	}
	group, private := memoryProfileSessionPrefixes(w.ProfileID)
	addr := w.Address
	profilePrefix := strings.TrimSuffix(group, "group:")
	session, groupID, messageID := private+w.SubjectUserID, "", ""
	if event := w.Event; event != nil {
		if strings.TrimSpace(event.ContextNamespace) != w.ProfileID {
			return zero, assistant.ErrMemoryRevision
		}
		session, groupID = event.SessionKeyHint(), event.GroupID
		messageID = strings.TrimSpace(event.MessageID)
		if (addr.Scope == "group" && addr.Target != groupID) || (addr.Scope == "session" && profilePrefix+addr.Target != session) {
			return zero, assistant.ErrMemoryRevision
		}
	} else {
		if w.ProfileID == "" {
			return zero, assistant.ErrMemoryRevision
		}
		switch addr.Scope {
		case "global", "persona":
			session = addr.Key(w.ProfileID)
		case "group":
			groupID = addr.Target
			session = group + groupID
		case "session":
			session = profilePrefix + addr.Target
			if id, ok := strings.CutPrefix(addr.Target, "group:"); ok {
				groupID = id
			}
		}
		if w.SubjectUserID != "" && (w.ID == "" || addr.Scope == "") {
			err := tx.QueryRowContext(ctx, "SELECT COALESCE(display_name,'') FROM user_profiles WHERE bot_profile_id=? AND user_id=?", w.ProfileID, w.SubjectUserID).Scan(&w.SubjectName)
			if errors.Is(err, sql.ErrNoRows) {
				return zero, assistant.ErrMemoryRevision
			}
			if err != nil {
				return zero, err
			}
		}
	}
	key := session
	if addr.Scope != "" {
		key = addr.Key(w.ProfileID)
	}
	// 同一轮重试相同的新增，不要产生两条记录。
	if w.ID == "" && messageID != "" {
		old, found, err := scanMemoryRow(tx.QueryRowContext(ctx, structuredMemorySelect+`
WHERE scope_key=? AND subject_user_id=? AND topic=? AND content=? AND kind=? AND status='active'
  AND id IN (SELECT memory_id FROM memory_sources WHERE source_session=? AND source_message_id=? AND source_type='manual')
  AND (expires_at IS NULL OR expires_at > ?)`, key, w.SubjectUserID, w.Topic, w.Content, w.Kind, session, messageID, now.Unix()))
		if err != nil || found {
			return old, err
		}
	}
	id := uuid.NewString()
	item := assistant.StructuredMemoryItem{
		ID: id, Key: "manual." + id, Version: 1, Status: assistant.MemoryStatusActive,
		ScopeKey: key, SourceSession: session, SourceGroupID: groupID, Visibility: assistant.MemoryVisibilitySession,
		SubjectUserID: w.SubjectUserID, SubjectName: w.SubjectName, Kind: w.Kind, Topic: w.Topic, Content: w.Content,
		SourceType: assistant.MemorySourceExplicit, Confidence: 1, Importance: 0.85,
		CreatedAt: now, UpdatedAt: now, LastVerifiedAt: now, SourceEventTime: now,
		ExpiresAt: w.ExpiresAt.UTC().Truncate(time.Second),
	}
	if addr.Scope == "user" {
		item.Visibility = assistant.MemoryVisibilityUser
	}
	if addr.Scope == "global" || addr.Scope == "persona" {
		item.SourceGroupID = ""
		item.SourceSession = key
	}
	if w.ID != "" {
		old, found, err := findMemoryByID(ctx, tx, w.ID)
		if err != nil {
			return zero, err
		}
		if !found || old.SubjectUserID != w.SubjectUserID || old.Status != assistant.MemoryStatusActive ||
			(!old.ExpiresAt.IsZero() && !old.ExpiresAt.After(now)) ||
			!memoryInProfile(old, w.ProfileID) ||
			(addr.Scope != "" && old.ScopeKey != key) ||
			old.Kind == assistant.MemoryKindThread || old.Kind == assistant.MemoryKindSummary {
			return zero, assistant.ErrMemoryRevision
		}
		item.ScopeKey, item.Visibility, item.Sensitive = old.ScopeKey, old.Visibility, old.Sensitive
		item.SourceSession, item.SourceGroupID = old.SourceSession, old.SourceGroupID
		item.SubjectName, item.Importance = old.SubjectName, old.Importance
		item.Key, item.Version, item.SupersedesID = old.Key, old.Version+1, old.ID
		if _, err := tx.ExecContext(ctx, "UPDATE memory_items SET status='superseded', updated_at=? WHERE id=? AND status='active'", now.Unix(), old.ID); err != nil {
			return zero, err
		}
	} else if addr.Scope == "" && w.Event == nil && w.Visibility == assistant.MemoryVisibilityUser {
		item.Visibility = assistant.MemoryVisibilityUser
		item.ScopeKey = w.ProfileID + ":user:" + w.SubjectUserID
	}
	// 控制台没有原消息，不能把附近的私聊误当作来源。跨会话修订也不能把当前
	// 会话的原话带回旧会话。原始证据仍跟随上一版保留。
	if messageID == "" || item.SourceSession != session {
		messageID = "manual:" + id
	}
	item.SourceMessageID = messageID
	if err := insertMemoryItem(ctx, tx, item); err != nil {
		return zero, err
	}
	request := assistant.MemoryWriteRequest{Session: session, GroupID: groupID, SourceMessageID: messageID}
	if w.Event != nil && w.Event.MessageID != "" {
		request.SourceMessageID = w.Event.MessageID
	}
	if err := insertMemorySource(ctx, tx, id, request, assistant.MemoryCandidate{SourceType: "manual"}, now, now); err != nil {
		return zero, err
	}
	if err := enforceMemoryCapacity(ctx, tx, memoryScope{scopeKey: item.ScopeKey, subjectUserID: item.SubjectUserID}, []string{id}, now); err != nil {
		return zero, err
	}
	if err := tx.Commit(); err != nil {
		return zero, err
	}
	return item, nil
}

func memoryInProfile(item assistant.StructuredMemoryItem, profile string) bool {
	if strings.HasPrefix(item.ScopeKey, "@memory/") {
		return strings.HasPrefix(item.ScopeKey, assistant.MemoryScopePrefix(profile))
	}
	group, private := memoryProfileSessionPrefixes(profile)
	return strings.HasPrefix(item.SourceSession, group) || strings.HasPrefix(item.SourceSession, private)
}

// ManagedMemories 供已登录的控制台使用，按机器人隔离，不受某个聊天参与者的可见范围影响。
// ID 模式用于修改或删除前核对归属，写入仍须匹配当前有效版本。
func (s *SQLiteStore) ManagedMemories(ctx context.Context, profile, scope, search, id string, offset int) ([]assistant.StructuredMemoryItem, error) {
	if profile == "" {
		return nil, assistant.ErrMemoryRevision
	}
	group, private := memoryProfileSessionPrefixes(profile)
	prefix := assistant.MemoryScopePrefix(profile)
	where := ` WHERE status='active' AND kind IN ('fact','preference','instruction','episode')
 AND (expires_at IS NULL OR expires_at=0 OR expires_at>?)
 AND (substr(scope_key,1,length(?))=? OR (scope_key NOT GLOB '@memory/*' AND
 (substr(source_session,1,length(?))=? OR substr(source_session,1,length(?))=?)))`
	args := []any{time.Now().Unix(), prefix, prefix, group, group, private, private}
	if id != "" {
		where += " AND id=?"
		args = append(args, id)
	}
	if scope != "" {
		where += ` AND (CASE WHEN scope_key GLOB '@memory/*' THEN substr(scope_key,length(?)+1,instr(substr(scope_key,length(?)+1),'/')-1)
    WHEN visibility='user' THEN 'user' WHEN substr(source_session,1,length(?))=? THEN 'group' ELSE 'session' END)=?`
		args = append(args, prefix, prefix, group, group, scope)
	}
	if q := strings.TrimSpace(search); q != "" {
		where += ` AND instr(lower(topic||char(10)||content||char(10)||coalesce(subject_name,'')||char(10)||subject_user_id||char(10)||coalesce(source_group_id,'')||char(10)||scope_key),lower(?))>0`
		args = append(args, q)
	}
	args = append(args, max(0, offset))
	rows, err := s.eventReader().QueryContext(ctx, structuredMemorySelect+where+" ORDER BY updated_at DESC,id DESC LIMIT 51 OFFSET ?", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]assistant.StructuredMemoryItem, 0)
	for rows.Next() {
		item, err := scanStructuredMemory(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}
