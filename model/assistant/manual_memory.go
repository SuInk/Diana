// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode/utf8"
)

// ManualMemoryWrite 只允许改正文、主题、分类和到期时间。ID 指向上次读取的
// 生效版本，写入时换新 ID，过期页面或并发调用不能覆盖后来者。
type ManualMemoryWrite struct {
	Address                               MemoryAddress
	ProfileID, SubjectUserID, SubjectName string
	ID                                    string
	Kind                                  MemoryKind
	Topic, Content                        string
	ExpiresAt                             time.Time
	// 控制台新增默认只在本人私聊使用，可明确选择跟随账号。聊天新增按真实会话保存。
	Visibility MemoryVisibility
	Event      *MessageEvent
}

var ErrMemoryRevision = errors.New("记忆不存在、已过期或已被修改，请刷新后重试")

type ManualMemoryStore interface {
	SaveManualMemory(context.Context, ManualMemoryWrite) (StructuredMemoryItem, error)
}

func (w *ManualMemoryWrite) Validate(now time.Time) error {
	w.Topic = strings.TrimSpace(w.Topic)
	w.Content = strings.TrimSpace(w.Content)
	if w.Address.Scope != "" {
		if err := w.Address.Validate(); err != nil {
			return err
		}
		if w.Address.Scope == "user" {
			if w.SubjectUserID != w.Address.Target {
				return errors.New("账号与记忆目标不一致")
			}
		} else if w.SubjectUserID != "" {
			return errors.New("共享记忆不能绑定个人")
		}
	} else if (w.SubjectUserID == "" && w.ID == "") || strings.TrimSpace(w.SubjectUserID) != w.SubjectUserID {
		return errors.New("必须指定记忆所属账号")
	}
	if w.Topic == "" || utf8.RuneCountInString(w.Topic) > 80 {
		return errors.New("记忆主题不能为空且最多 80 字")
	}
	switch w.Kind {
	case MemoryKindFact, MemoryKindPreference, MemoryKindEpisode, MemoryKindInstruction:
	default:
		return errors.New("类型须为事实、偏好、情景或长期要求")
	}
	if w.Content == "" || utf8.RuneCountInString(w.Content) > 320 {
		return errors.New("记忆内容不能为空且最多 320 字")
	}
	if !w.ExpiresAt.IsZero() && (w.ExpiresAt.Unix() <= now.Unix() || w.ExpiresAt.UTC().Year() > 9999) {
		return errors.New("到期时间必须晚于当前时间")
	}
	return nil
}
