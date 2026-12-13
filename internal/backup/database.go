// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package backup

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	_ "modernc.org/sqlite"
)

// A non-nil roots map means this is a private restore candidate. Never run
// migrations or rewrite paths on the live database during export.
func inspectDatabase(ctx context.Context, path string, roots map[string]string) (int64, error) {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return 0, err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	var count int64
	if err = db.QueryRowContext(ctx, "SELECT count(*) FROM message_events").Scan(&count); err != nil {
		return 0, fmt.Errorf("无法读取聊天记录：%w", err)
	}
	if roots == nil {
		return count, nil
	}
	var check string
	if err = db.QueryRowContext(ctx, "PRAGMA quick_check(1)").Scan(&check); err != nil || check != "ok" {
		return 0, errors.New("SQLite 完整性检查失败")
	}
	var auth int
	if err = db.QueryRowContext(ctx, "SELECT count(*) FROM app_state WHERE key='webui_auth' AND length(json_extract(value,'$.password_hash'))>0").Scan(&auth); err != nil || auth != 1 {
		return 0, errors.New("备份缺少管理员登录信息")
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, "DELETE FROM app_state WHERE key='webui_sessions'"); err != nil {
		return 0, err
	}
	for _, field := range []struct{ table, column string }{
		{"message_events", "payload"}, {"inbound_events", "payload"}, {"inbound_events", "delivery_json"},
		{"memory_jobs", "payload"}, {"image_model_records", "payload"}, {"app_state", "value"},
	} {
		if err = rebasePayloads(ctx, tx, field.table, field.column, roots); err != nil {
			return 0, err
		}
	}
	for old, next := range roots {
		if old == next {
			continue
		}
		// Paths here are bare strings, unlike the JSON in event payloads.
		if _, err = tx.ExecContext(ctx, `UPDATE sticker_assets SET cached_file=? || replace(substr(cached_file,length(?)+1),char(92),'/')
   WHERE instr(replace(cached_file,char(92),'/'),? || '/')=1`, next, old, old); err != nil {
			return 0, err
		}
	}
	return count, tx.Commit()
}

// Inspect only records containing managed paths. Preserve arbitrary text, unknown
// fields and numeric IDs (including IDs too large to represent as float64).
func rebasePayloads(ctx context.Context, tx *sql.Tx, table, column string, roots map[string]string) error {
	var filters []string
	var args []any
	for old, next := range roots {
		if old == next {
			continue
		}
		for _, prefix := range []string{old + "/", strings.ReplaceAll(old+"/", "/", "\\")} {
			b, _ := json.Marshal(prefix)
			filters = append(filters, "instr("+column+",?)>0")
			args = append(args, string(b[1:len(b)-1]))
		}
	}
	if len(filters) == 0 {
		return nil
	}
	where := "(" + strings.Join(filters, " OR ") + ")"
	if table == "app_state" {
		where += " AND key GLOB 'local_room_messages:*'"
	}
	rows, err := tx.QueryContext(ctx, "SELECT rowid,"+column+" FROM "+table+" WHERE "+where, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var raw string
		if err = rows.Scan(&id, &raw); err != nil {
			return err
		}
		var v any
		dec := json.NewDecoder(strings.NewReader(raw))
		dec.UseNumber()
		if err = dec.Decode(&v); err != nil {
			return err
		}
		if !rebase(v, roots) {
			continue
		}
		b, err := json.Marshal(v)
		if err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, "UPDATE "+table+" SET "+column+"=? WHERE rowid=?", string(b), id); err != nil {
			return err
		}
	}
	return rows.Err()
}

func rebase(value any, roots map[string]string) bool {
	changed := false
	switch obj := value.(type) {
	case []any:
		for _, v := range obj {
			changed = rebase(v, roots) || changed
		}
	case map[string]any:
		for k, v := range obj {
			switch k {
			case "images":
				if images, ok := v.([]any); ok {
					for i, image := range images {
						if path, ok := rebasePath(image, roots); ok {
							images[i] = path
							changed = true
						}
					}
				}
			case "cached_file", "path", "file", "file_path", "filePath", "source_path", "sourcePath", "url", "image_url", "src", "local_path", "source":
				if path, ok := rebasePath(v, roots); ok {
					obj[k] = path
					changed = true
				}
			}
			changed = rebase(v, roots) || changed
		}
	}
	return changed
}

func rebasePath(v any, roots map[string]string) (string, bool) {
	text, ok := v.(string)
	if !ok {
		return "", false
	}
	path, uri := strings.CutPrefix(text, "file://")
	path = strings.ReplaceAll(path, "\\", "/")
	for old, next := range roots {
		rest, ok := strings.CutPrefix(path, old+"/")
		if !ok || old == next || !filepath.IsLocal(filepath.FromSlash(rest)) {
			continue
		}
		result := filepath.Join(next, filepath.FromSlash(rest))
		if uri {
			result = "file://" + result
		}
		return result, true
	}
	return "", false
}
