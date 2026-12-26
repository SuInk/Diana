// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/SuInk/diana/model/billing"
	"github.com/SuInk/diana/model/llm"
)

// BackfillResult 是一次补齐的结果。
type BackfillResult struct {
	// FilledDays 是从调用日志补上的天数。
	FilledDays int `json:"filled_days"`
	// RepricedRows 是原先整行未定价、现在能定价（新填了覆盖价，或认出是包月套餐）而
	// 重算的汇总行数。
	RepricedRows int `json:"repriced_rows"`
}

// BackfillBillingDaily 补齐区间里的账：先用调用日志补汇总表里缺的日子（计费上线以前的
// 调用只记了 token，按现在的单价折算），再重算整行都没定上价的汇总行。已经有记录的
// 日子不从日志重补，定过价的行不重算，所以反复点不会重复计数。
func (s *SQLiteStore) BackfillBillingDaily(ctx context.Context, pricer billing.Pricer, since, until time.Time) (BackfillResult, error) {
	defer s.observeStorage(ctx, "BackfillBillingDaily", "write")()
	if s == nil || s.db == nil {
		return BackfillResult{}, fmt.Errorf("billing storage unavailable")
	}
	pricer.Plan = memoizedPlan(pricer.Plan)
	filled, err := s.fillMissingBillingDays(ctx, pricer, since, until)
	if err != nil {
		return BackfillResult{FilledDays: filled}, err
	}
	repriced, err := s.repriceUnpricedBillingRows(ctx, pricer, since, until)
	return BackfillResult{FilledDays: filled, RepricedRows: repriced}, err
}

// memoizedPlan 让一次补齐里同一供应商、同一模型只认一次套餐：认套餐要遍历配置档和目录。
func memoizedPlan(plan billing.PlanFunc) billing.PlanFunc {
	if plan == nil {
		return nil
	}
	type result struct {
		model llm.PlanModel
		ok    bool
	}
	cache := map[[2]string]result{}
	return func(providerID, model string) (llm.PlanModel, bool) {
		key := [2]string{providerID, strings.ToLower(model)}
		if hit, ok := cache[key]; ok {
			return hit.model, hit.ok
		}
		planModel, ok := plan(providerID, model)
		cache[key] = result{planModel, ok}
		return planModel, ok
	}
}

func (s *SQLiteStore) fillMissingBillingDays(ctx context.Context, pricer billing.Pricer, since, until time.Time) (int, error) {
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
	if err := dayRows.Err(); err != nil {
		dayRows.Close()
		return 0, err
	}
	dayRows.Close()
	totals, err := s.billingLogBuckets(ctx, pricer, "", since, until, func(at time.Time) time.Time {
		local := at.Local()
		if existing[local.Format(billing.DayLayout)] {
			return time.Time{}
		}
		return time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, local.Location())
	})
	if err != nil {
		return 0, err
	}
	filled := map[string]bool{}
	for _, row := range totals {
		if err := s.AddBillingDaily(ctx, row.DailyRow); err != nil {
			return len(filled), err
		}
		filled[row.Day] = true
	}
	return len(filled), nil
}

// BillingLogBucket 按调用时间和计费维度汇总，Start 是这一段的起点。
type BillingLogBucket struct {
	Start time.Time
	billing.DailyRow
}

// BillingHourly 按 [since, until) 内的调用日志统计，从 since 起每小时一段，不写日账本。
func (s *SQLiteStore) BillingHourly(ctx context.Context, pricer billing.Pricer, profileID string, since, until time.Time) ([]BillingLogBucket, error) {
	defer s.observeStorage(ctx, "BillingHourly", "read")()
	if s == nil || s.db == nil {
		return nil, fmt.Errorf("billing storage unavailable")
	}
	pricer.Plan = memoizedPlan(pricer.Plan)
	return s.billingLogBuckets(ctx, pricer, profileID, since, until, func(at time.Time) time.Time {
		return since.Add(at.Sub(since).Truncate(time.Hour))
	})
}

// 日账本回填与小时统计共用同一套计价和归属规则。返回零时间会跳过该条日志。
func (s *SQLiteStore) billingLogBuckets(ctx context.Context, pricer billing.Pricer, profileID string, since, until time.Time, bucketStart func(time.Time) time.Time) ([]BillingLogBucket, error) {
	const seconds = "2006-01-02T15:04:05"
	query := `SELECT metadata, created_at FROM app_logs WHERE created_at >= ? AND created_at < ? AND action = 'llm_usage'`
	args := []any{since.UTC().Format(seconds), until.UTC().Add(time.Second).Format(seconds)}
	if profileID != "" {
		query += ` AND json_valid(metadata) AND trim(json_extract(metadata,'$.profile_id')) = ?`
		args = append(args, profileID)
	}
	rows, err := s.eventReader().QueryContext(ctx, query+" ORDER BY created_at ASC", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	type key struct {
		start                                              time.Time
		profile, platform, group, purpose, model, provider string
	}
	totals := map[key]*BillingLogBucket{}
	for rows.Next() {
		var metadata sql.NullString
		var timestamp string
		if err := rows.Scan(&metadata, &timestamp); err != nil {
			return nil, err
		}
		at, err := time.Parse(time.RFC3339Nano, timestamp)
		if err != nil || at.Before(since) || !at.Before(until) {
			continue
		}
		start := bucketStart(at)
		if start.IsZero() {
			continue
		}
		var meta struct {
			Profile        string          `json:"profile_id"`
			Platform       string          `json:"platform"`
			SessionKind    string          `json:"session_kind"`
			Group          string          `json:"group_id"`
			Purpose        string          `json:"purpose"`
			Model          string          `json:"model"`
			Provider       string          `json:"provider_id"`
			ProviderName   string          `json:"provider_name"`
			Input          int64           `json:"input_tokens"`
			Output         int64           `json:"output_tokens"`
			Cached         int64           `json:"cached_input_tokens"`
			Cost           *int64          `json:"cost_micros"`
			Price          json.RawMessage `json:"price"`
			Plan           string          `json:"cost_plan"`
			Reference      *int64          `json:"plan_reference_micros"`
			ReferencePrice json.RawMessage `json:"plan_reference_price"`
		}
		if metadata.Valid && strings.TrimSpace(metadata.String) != "" && json.Unmarshal([]byte(metadata.String), &meta) != nil {
			continue
		}
		group := ""
		if strings.TrimSpace(meta.SessionKind) == "group" {
			group = strings.TrimSpace(meta.Group)
		}
		model := strings.TrimSpace(meta.Model)
		k := key{start, strings.TrimSpace(meta.Profile), strings.TrimSpace(meta.Platform), group,
			strings.TrimSpace(meta.Purpose), model, strings.TrimSpace(meta.Provider)}
		row := totals[k]
		if row == nil {
			row = &BillingLogBucket{Start: start, DailyRow: billing.DailyRow{
				Day: start.Local().Format(billing.DayLayout), ProfileID: k.profile, Platform: k.platform,
				GroupID: group, Purpose: k.purpose, Model: model, ProviderID: k.provider,
			}}
			totals[k] = row
		}
		// 名字取这段时间最后一条日志里的，和实时记账「以最新名字为准」一致。
		if name := strings.TrimSpace(meta.ProviderName); name != "" {
			row.ProviderName = name
		}
		usage := billing.Usage{Input: meta.Input, Output: meta.Output, CachedInput: meta.Cached}
		row.Calls++
		row.InputTokens += usage.Input
		row.OutputTokens += usage.Output
		row.CachedInputTokens += usage.CachedInput
		// 记账时已经定过的照原样用，和实时记账一致；没定过的按现在的规则算。
		if meta.Cost != nil {
			cost := *meta.Cost
			row.CostMicros += cost
			row.CostParts.Add(logCostParts(meta.Price, usage, cost))
			continue
		}
		if strings.TrimSpace(meta.Plan) != "" {
			row.PlanCalls++
			if meta.Reference != nil {
				cost := *meta.Reference
				row.PlanReferenceMicros += cost
				row.CostParts.Add(logCostParts(meta.ReferencePrice, usage, cost))
			} else {
				row.PlanUnratedCalls++
			}
			continue
		}
		row.AddCharge(pricer.Charge(k.provider, model, usage), 1)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]BillingLogBucket, 0, len(totals))
	for _, row := range totals {
		out = append(out, *row)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Start.Before(out[j].Start) })
	return out, nil
}

// 只按日志里随调用保存的单价拆分。缺价或与记录的总额对不上时保留未拆分金额。
func logCostParts(price json.RawMessage, usage billing.Usage, cost int64) billing.CostParts {
	var rate billing.Rate
	if cost <= 0 || len(price) == 0 || json.Unmarshal(price, &rate) != nil {
		return billing.CostParts{}
	}
	if expected, _ := rate.Cost(usage); expected != cost {
		return billing.CostParts{}
	}
	return rate.SplitCost(usage, cost)
}

// repriceUnpricedBillingRows 重算区间里整行未定价的汇总行。一行是同一天、同一供应商、
// 同一模型的合计，定价规则对整行一致，按合计 token 重算即可；只有部分调用未定价的行
// （当天中途才填的覆盖价）拆不开，不动。
func (s *SQLiteStore) repriceUnpricedBillingRows(ctx context.Context, pricer billing.Pricer, since, until time.Time) (int, error) {
	rows, err := s.eventReader().QueryContext(ctx, `SELECT day, profile_id, platform, group_id, purpose, model, provider_id,
calls, input_tokens, output_tokens, cached_input_tokens
FROM llm_cost_daily WHERE day >= ? AND day <= ? AND calls > 0 AND unpriced_calls = calls`,
		since.Local().Format(billing.DayLayout), until.Local().Format(billing.DayLayout))
	if err != nil {
		return 0, err
	}
	var pending []billing.DailyRow
	for rows.Next() {
		var row billing.DailyRow
		if err := rows.Scan(&row.Day, &row.ProfileID, &row.Platform, &row.GroupID, &row.Purpose, &row.Model, &row.ProviderID,
			&row.Calls, &row.InputTokens, &row.OutputTokens, &row.CachedInputTokens); err != nil {
			rows.Close()
			return 0, err
		}
		pending = append(pending, row)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, err
	}
	rows.Close()
	repriced := 0
	for _, row := range pending {
		usage := billing.Usage{Input: row.InputTokens, Output: row.OutputTokens, CachedInput: row.CachedInputTokens}
		charge := pricer.ChargeCalls(row.ProviderID, row.Model, usage, row.Calls)
		if charge.Unpriced {
			continue
		}
		var priced billing.DailyRow
		priced.AddCharge(charge, row.Calls)
		// 条件里再带一次 unpriced_calls = calls：读完到写之间有新调用记进来就不动这一行。
		result, err := s.db.ExecContext(ctx, `UPDATE llm_cost_daily SET cost_micros = ?, unpriced_calls = 0,
plan_calls = ?, plan_reference_micros = ?, plan_unrated_calls = ?,
cached_micros = ?, uncached_micros = ?, output_micros = ?, per_call_micros = ?, updated_at = ?
WHERE day = ? AND profile_id = ? AND platform = ? AND group_id = ? AND purpose = ? AND model = ? AND provider_id = ?
AND calls = ? AND unpriced_calls = calls`,
			priced.CostMicros, priced.PlanCalls, priced.PlanReferenceMicros, priced.PlanUnratedCalls,
			priced.CachedMicros, priced.UncachedMicros, priced.OutputMicros, priced.PerCallMicros, time.Now().Unix(),
			row.Day, row.ProfileID, row.Platform, row.GroupID, row.Purpose, row.Model, row.ProviderID, row.Calls)
		if err != nil {
			return repriced, err
		}
		if changed, _ := result.RowsAffected(); changed > 0 {
			repriced++
		}
	}
	return repriced, nil
}
