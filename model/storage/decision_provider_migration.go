// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package storage

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// 「OpenAI Decisions 判断模型」「Gemini Decisions 判断模型」两个接入类型并进了各自的
// 原生类型：判断类请求按模型能力自动改走 Decisions 接口（见 model/llm/decision_routing.go）。
// 这里把已保存的旧渠道改过去，地址去掉旧类型要求的 /decisions 后缀，其余字段原样保留。
// 升级兼容代码，2026-12 加入，保留 6 个月。
var retiredDecisionProviders = map[string]string{
	"openai_decisions": "openai_responses",
	"gemini_decisions": "gemini",
}

var retiredDecisionProtocols = map[string]string{
	"openai-decisions": "openai-responses",
	"gemini-decisions": "gemini",
}

func (s *SQLiteStore) migrateDecisionProviders() error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	steps := []struct {
		key  string
		list string
		edit func(map[string]any) bool
	}{
		{llmProfilesKey, "profiles", migrateDecisionProfile},
		{llmRegistryKey, "providers", migrateDecisionRegistryProvider},
	}
	for _, step := range steps {
		var raw string
		err := tx.QueryRow(`SELECT value FROM app_state WHERE key = ? AND value LIKE '%decisions%'`, step.key).Scan(&raw)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return err
		}
		updated, changed, err := rewriteDecisionList(raw, step.list, step.edit)
		if err != nil {
			return fmt.Errorf("migrate %s decision providers: %w", step.key, err)
		}
		if !changed {
			continue
		}
		if _, err := tx.Exec(`UPDATE app_state SET value = ?, updated_at = CURRENT_TIMESTAMP WHERE key = ?`, updated, step.key); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// rewriteDecisionList 只改列表里命中的条目；数字按原样保留（UseNumber），不认识的
// 结构直接跳过，不因为一份坏数据挡住启动。
func rewriteDecisionList(raw, list string, edit func(map[string]any) bool) (string, bool, error) {
	decoder := json.NewDecoder(bytes.NewReader([]byte(raw)))
	decoder.UseNumber()
	var document map[string]any
	if err := decoder.Decode(&document); err != nil {
		return "", false, nil
	}
	items, _ := document[list].([]any)
	changed := false
	for _, item := range items {
		if entry, ok := item.(map[string]any); ok && edit(entry) {
			changed = true
		}
	}
	if !changed {
		return raw, false, nil
	}
	encoded, err := json.Marshal(document)
	if err != nil {
		return "", false, err
	}
	return string(encoded), true, nil
}

func migrateDecisionProfile(profile map[string]any) bool {
	config, ok := profile["config"].(map[string]any)
	if !ok {
		return false
	}
	provider, _ := config["provider"].(string)
	replacement, ok := retiredDecisionProviders[strings.TrimSpace(provider)]
	if !ok {
		return false
	}
	config["provider"] = replacement
	if base, ok := config["base_url"].(string); ok {
		config["base_url"] = trimDecisionsSuffix(base)
	}
	return true
}

func migrateDecisionRegistryProvider(provider map[string]any) bool {
	protocol, _ := provider["protocol"].(string)
	replacement, ok := retiredDecisionProtocols[strings.TrimSpace(protocol)]
	if !ok {
		return false
	}
	provider["protocol"] = replacement
	if base, ok := provider["baseUrl"].(string); ok {
		provider["baseUrl"] = trimDecisionsSuffix(base)
	}
	return true
}

// trimDecisionsSuffix 去掉旧类型允许填的 /decisions 结尾：…/v1/decisions 留下 …/v1，
// …/v1beta/decisions 留下 …/v1beta，原生 Gemini 客户端自己会再去掉 /v1beta。
func trimDecisionsSuffix(base string) string {
	trimmed := strings.TrimRight(strings.TrimSpace(base), "/")
	if strings.HasSuffix(strings.ToLower(trimmed), "/decisions") {
		return strings.TrimRight(trimmed[:len(trimmed)-len("/decisions")], "/")
	}
	return base
}
