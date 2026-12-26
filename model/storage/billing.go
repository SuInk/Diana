// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package storage

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/SuInk/diana/model/billing"
)

// 计费的持久化：设置存 app_state 的一个键；用量按日汇总进 llm_cost_daily，每次调用
// upsert 一行。汇总表不随调用日志的保留期清理，长周期的费用统计靠它。
const billingSchema = `
CREATE TABLE IF NOT EXISTS llm_cost_daily (
  day TEXT NOT NULL,
  profile_id TEXT NOT NULL DEFAULT '',
  platform TEXT NOT NULL DEFAULT '',
  group_id TEXT NOT NULL DEFAULT '',
  purpose TEXT NOT NULL DEFAULT '',
  model TEXT NOT NULL DEFAULT '',
  provider_id TEXT NOT NULL DEFAULT '',
  provider_name TEXT NOT NULL DEFAULT '',
  calls INTEGER NOT NULL DEFAULT 0,
  input_tokens INTEGER NOT NULL DEFAULT 0,
  output_tokens INTEGER NOT NULL DEFAULT 0,
  cached_input_tokens INTEGER NOT NULL DEFAULT 0,
  cost_micros INTEGER NOT NULL DEFAULT 0,
  unpriced_calls INTEGER NOT NULL DEFAULT 0,
  plan_calls INTEGER NOT NULL DEFAULT 0,
  plan_reference_micros INTEGER NOT NULL DEFAULT 0,
  plan_unrated_calls INTEGER NOT NULL DEFAULT 0,
  cached_micros INTEGER NOT NULL DEFAULT 0,
  uncached_micros INTEGER NOT NULL DEFAULT 0,
  output_micros INTEGER NOT NULL DEFAULT 0,
  per_call_micros INTEGER NOT NULL DEFAULT 0,
  updated_at INTEGER NOT NULL,
  PRIMARY KEY (day, profile_id, platform, group_id, purpose, model, provider_id)
);
CREATE INDEX IF NOT EXISTS idx_llm_cost_daily_group ON llm_cost_daily (group_id, day);
`

const billingSettingsKey = "billing_settings"

func (s *SQLiteStore) migrateBilling() error {
	if _, err := s.db.Exec(billingSchema); err != nil {
		return fmt.Errorf("create billing schema: %w", err)
	}
	// v0.9.19 建的表没有套餐三列，补上（升级兼容，2027-06 后可删）。
	// 旧账本只记总价，没有当时的分项，新增四列保留零值，不用现价改写历史。
	for _, column := range []string{
		"plan_calls", "plan_reference_micros", "plan_unrated_calls",
		"cached_micros", "uncached_micros", "output_micros", "per_call_micros",
	} {
		exists, err := s.hasColumn("llm_cost_daily", column)
		if err != nil {
			return fmt.Errorf("migrate billing schema: %w", err)
		}
		if exists {
			continue
		}
		if _, err := s.db.Exec(`ALTER TABLE llm_cost_daily ADD COLUMN ` + column + ` INTEGER NOT NULL DEFAULT 0`); err != nil {
			return fmt.Errorf("migrate billing schema: %w", err)
		}
	}
	return nil
}

// BillingSettings 读计费设置；没保存过返回默认值。
func (s *SQLiteStore) BillingSettings(ctx context.Context) (billing.Settings, error) {
	settings := billing.DefaultSettings()
	if s == nil || s.db == nil {
		return settings, fmt.Errorf("billing storage unavailable")
	}
	if _, err := s.loadJSON(ctx, billingSettingsKey, &settings); err != nil {
		return billing.DefaultSettings(), err
	}
	// 存进去之前已经校验过；这里再走一遍只为补上新加字段的默认值。
	if normalized, err := settings.Normalize(); err == nil {
		settings = normalized
	}
	return settings, nil
}

// SaveBillingSettings 校验后保存计费设置。
func (s *SQLiteStore) SaveBillingSettings(ctx context.Context, settings billing.Settings) error {
	defer s.observeStorage(ctx, "SaveBillingSettings", "write")()
	if s == nil || s.db == nil {
		return fmt.Errorf("billing storage unavailable")
	}
	normalized, err := settings.Normalize()
	if err != nil {
		return err
	}
	return s.saveJSON(ctx, billingSettingsKey, normalized)
}

// AddBillingDaily 把一次调用累加进当天的汇总行。
func (s *SQLiteStore) AddBillingDaily(ctx context.Context, row billing.DailyRow) error {
	defer s.observeStorage(ctx, "AddBillingDaily", "write")()
	if s == nil || s.db == nil {
		return fmt.Errorf("billing storage unavailable")
	}
	if _, err := time.Parse(billing.DayLayout, row.Day); err != nil {
		return fmt.Errorf("invalid billing day %q", row.Day)
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO llm_cost_daily
(day, profile_id, platform, group_id, purpose, model, provider_id, provider_name, calls, input_tokens, output_tokens, cached_input_tokens, cost_micros, unpriced_calls,
 plan_calls, plan_reference_micros, plan_unrated_calls, cached_micros, uncached_micros, output_micros, per_call_micros, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(day, profile_id, platform, group_id, purpose, model, provider_id) DO UPDATE SET
  provider_name = CASE WHEN excluded.provider_name <> '' THEN excluded.provider_name ELSE llm_cost_daily.provider_name END,
  calls = llm_cost_daily.calls + excluded.calls,
  input_tokens = llm_cost_daily.input_tokens + excluded.input_tokens,
  output_tokens = llm_cost_daily.output_tokens + excluded.output_tokens,
  cached_input_tokens = llm_cost_daily.cached_input_tokens + excluded.cached_input_tokens,
  cost_micros = llm_cost_daily.cost_micros + excluded.cost_micros,
  unpriced_calls = llm_cost_daily.unpriced_calls + excluded.unpriced_calls,
  plan_calls = llm_cost_daily.plan_calls + excluded.plan_calls,
  plan_reference_micros = llm_cost_daily.plan_reference_micros + excluded.plan_reference_micros,
  plan_unrated_calls = llm_cost_daily.plan_unrated_calls + excluded.plan_unrated_calls,
  cached_micros = llm_cost_daily.cached_micros + excluded.cached_micros,
  uncached_micros = llm_cost_daily.uncached_micros + excluded.uncached_micros,
  output_micros = llm_cost_daily.output_micros + excluded.output_micros,
  per_call_micros = llm_cost_daily.per_call_micros + excluded.per_call_micros,
  updated_at = excluded.updated_at`,
		row.Day, strings.TrimSpace(row.ProfileID), strings.TrimSpace(row.Platform), strings.TrimSpace(row.GroupID),
		strings.TrimSpace(row.Purpose), strings.TrimSpace(row.Model), strings.TrimSpace(row.ProviderID), strings.TrimSpace(row.ProviderName),
		row.Calls, row.InputTokens, row.OutputTokens, row.CachedInputTokens, row.CostMicros, row.UnpricedCalls,
		row.PlanCalls, row.PlanReferenceMicros, row.PlanUnratedCalls,
		row.CachedMicros, row.UncachedMicros, row.OutputMicros, row.PerCallMicros, time.Now().Unix())
	return err
}

func billingFilterSQL(filter billing.SpendFilter) (string, []any) {
	var clause string
	var args []any
	if id := strings.TrimSpace(filter.ProfileID); id != "" {
		clause += ` AND profile_id = ?`
		args = append(args, id)
	}
	if id := strings.TrimSpace(filter.GroupID); id != "" {
		clause += ` AND group_id = ?`
		args = append(args, id)
	}
	return clause, args
}

// BillingDaily 读一段日期（两端都含）的汇总行，按日期升序。
func (s *SQLiteStore) BillingDaily(ctx context.Context, filter billing.SpendFilter, fromDay, toDay string) ([]billing.DailyRow, error) {
	defer s.observeStorage(ctx, "BillingDaily", "read")()
	if s == nil || s.db == nil {
		return nil, fmt.Errorf("billing storage unavailable")
	}
	clause, args := billingFilterSQL(filter)
	rows, err := s.eventReader().QueryContext(ctx, `SELECT day, profile_id, platform, group_id, purpose, model, provider_id, provider_name,
calls, input_tokens, output_tokens, cached_input_tokens, cost_micros, unpriced_calls, plan_calls, plan_reference_micros, plan_unrated_calls,
cached_micros, uncached_micros, output_micros, per_call_micros
FROM llm_cost_daily WHERE day >= ? AND day <= ?`+clause+` ORDER BY day, profile_id, group_id, purpose, model, provider_id`,
		append([]any{fromDay, toDay}, args...)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []billing.DailyRow{}
	for rows.Next() {
		var row billing.DailyRow
		if err := rows.Scan(&row.Day, &row.ProfileID, &row.Platform, &row.GroupID, &row.Purpose, &row.Model, &row.ProviderID, &row.ProviderName,
			&row.Calls, &row.InputTokens, &row.OutputTokens, &row.CachedInputTokens, &row.CostMicros, &row.UnpricedCalls,
			&row.PlanCalls, &row.PlanReferenceMicros, &row.PlanUnratedCalls,
			&row.CachedMicros, &row.UncachedMicros, &row.OutputMicros, &row.PerCallMicros); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

var _ billing.Store = (*SQLiteStore)(nil)
