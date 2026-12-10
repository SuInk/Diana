// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/SuInk/diana/model/billing"
)

// BackfillBillingDaily 用调用日志补齐按日汇总表里缺的日子：计费上线以前的调用只记了
// token，这里按现在的单价折算一遍。只补汇总表里完全没有记录的日子，已经有记录的
// 日子（含上线当天）一行不动，所以反复点也不会重复计数。返回补上的天数。
func (s *SQLiteStore) BackfillBillingDaily(ctx context.Context, pricer billing.Pricer, since, until time.Time) (int, error) {
	defer s.observeStorage(ctx, "BackfillBillingDaily", "write")()
	if s == nil || s.db == nil {
		return 0, fmt.Errorf("billing storage unavailable")
	}
	existing := map[string]bool{}
	dayRows, err := s.eventReader().QueryContext(ctx, `SELECT DISTINCT day FROM llm_cost_daily WHERE day >= ? AND day <= ?`,
		since.Local().Format(billing.DayLayout), until.Local().Format(billing.DayLayout))
	if err != nil {
		return 0, err
	}
	for dayRows.Next() {
		var day string
		if err := dayRows.Scan(&day); err != nil {
			dayRows.Close()
			return 0, err
		}
		existing[day] = true
	}
	dayRows.Close()
	const seconds = "2006-01-02T15:04:05"
	rows, err := s.eventReader().QueryContext(ctx, `SELECT metadata, created_at FROM app_logs WHERE created_at >= ? AND created_at < ? AND action = 'llm_usage'`,
		since.UTC().Format(seconds), until.UTC().Add(time.Second).Format(seconds))
	if err != nil {
		return 0, err
	}
	type key struct{ day, profile, platform, group, purpose, model, provider string }
	totals := map[key]*billing.DailyRow{}
	rates := map[string]billing.Rate{}
	priced := map[string]bool{}
	for rows.Next() {
		var metadata sql.NullString
		var timestamp string
		if err := rows.Scan(&metadata, &timestamp); err != nil {
			rows.Close()
			return 0, err
		}
		at, err := time.Parse(time.RFC3339Nano, timestamp)
		if err != nil || at.Before(since) || !at.Before(until) {
			continue
		}
		day := at.Local().Format(billing.DayLayout)
		if existing[day] {
			continue
		}
		var meta map[string]any
		if metadata.Valid && strings.TrimSpace(metadata.String) != "" {
			if json.Unmarshal([]byte(metadata.String), &meta) != nil {
				continue
			}
		}
		str := func(name string) string { v, _ := meta[name].(string); return strings.TrimSpace(v) }
		group := str("group_id")
		if str("session_kind") != "group" {
			group = ""
		}
		model := str("model")
		k := key{day, str("profile_id"), str("platform"), group, str("purpose"), model, str("provider_id")}
		row := totals[k]
		if row == nil {
			row = &billing.DailyRow{Day: day, ProfileID: k.profile, Platform: k.platform, GroupID: group, Purpose: k.purpose, Model: model, ProviderID: k.provider}
			totals[k] = row
		}
		// 名字取这一天最后一条日志里的，和实时记账「以最新名字为准」一致。
		if name := str("provider_name"); name != "" {
			row.ProviderName = name
		}
		usage := billing.Usage{Input: int64FromAny(meta["input_tokens"]), Output: int64FromAny(meta["output_tokens"]), CachedInput: int64FromAny(meta["cached_input_tokens"])}
		row.Calls++
		row.InputTokens += usage.Input
		row.OutputTokens += usage.Output
		row.CachedInputTokens += usage.CachedInput
		if _, ok := meta["cost_micros"]; ok {
			row.CostMicros += int64FromAny(meta["cost_micros"])
			continue
		}
		if _, seen := priced[model]; !seen {
			rates[model], priced[model] = pricer.RateFor(model)
		}
		if !priced[model] {
			row.UnpricedCalls++
			continue
		}
		cost, _ := rates[model].Cost(usage)
		row.CostMicros += cost
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, err
	}
	rows.Close()
	filled := map[string]bool{}
	for _, row := range totals {
		if err := s.AddBillingDaily(ctx, *row); err != nil {
			return len(filled), err
		}
		filled[row.Day] = true
	}
	return len(filled), nil
}
