// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package billing

import "context"

// DayLayout 是按日汇总表里 day 列的格式（服务器本地日期）。
const DayLayout = "2006-01-02"

// DailyRow 是按日汇总表的一行：某天、某台机器人、某个群、某个用途、某个模型的合计。
// 统计页读这张表，不扫调用日志——日志会按保留期清理，月度和更长的统计等不起。
type DailyRow struct {
	Day       string `json:"day"`
	ProfileID string `json:"profile_id"`
	Platform  string `json:"platform"`
	GroupID   string `json:"group_id"`
	Purpose   string `json:"purpose"`
	Model     string `json:"model"`
	// ProviderID 是答出调用的供应商（配置档）ID，ProviderName 是记账时它的名字；
	// 直连、没经过供应商降级链的调用两者为空。
	ProviderID        string `json:"provider_id"`
	ProviderName      string `json:"provider_name"`
	Calls             int64  `json:"calls"`
	InputTokens       int64  `json:"input_tokens"`
	OutputTokens      int64  `json:"output_tokens"`
	CachedInputTokens int64  `json:"cached_input_tokens"`
	CostMicros        int64  `json:"cost_micros"`
	UnpricedCalls     int64  `json:"unpriced_calls"`
}

// SpendFilter 限定汇总的范围，空字段不限。
type SpendFilter struct {
	ProfileID string
	GroupID   string
}

// Store 是计费需要的持久化能力，由 SQLite 存储实现。
type Store interface {
	BillingSettings(ctx context.Context) (Settings, error)
	SaveBillingSettings(ctx context.Context, settings Settings) error
	AddBillingDaily(ctx context.Context, row DailyRow) error
	// BillingDaily 读 [fromDay, toDay] 两端都含的汇总行。
	BillingDaily(ctx context.Context, filter SpendFilter, fromDay, toDay string) ([]DailyRow, error)
}
