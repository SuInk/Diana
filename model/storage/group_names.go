// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package storage

import (
	"context"
	"strings"
)

// groupNameScanDepth 是每个群往回翻几条消息找群名。机器人自己发的、平台没带群名的
// 消息 payload 里没有 group_name，最近一条不一定有；翻几十条足够，又不至于扫全群。
const groupNameScanDepth = 50

// GroupNamesByID 从本地消息历史里取每个群最近一次出现的群名，查不到的不放进结果。
//
// 只读本地库、不调平台接口：注入记忆这类每轮都走的路径等不起 get_group_info。
func (s *SQLiteStore) GroupNamesByID(ctx context.Context, groupIDs []string) map[string]string {
	names := map[string]string{}
	seen := map[string]struct{}{}
	for _, raw := range groupIDs {
		groupID := strings.TrimSpace(raw)
		if groupID == "" {
			continue
		}
		if _, ok := seen[groupID]; ok {
			continue
		}
		seen[groupID] = struct{}{}
		var name string
		err := s.eventReader().QueryRowContext(ctx, `
SELECT COALESCE(trim(json_extract(payload, '$.group_name')), '') FROM (
  SELECT payload FROM message_events
  WHERE kind = 'group' AND group_id = ?
  ORDER BY event_time DESC, created_at DESC
  LIMIT ?
)
WHERE json_valid(payload) AND COALESCE(trim(json_extract(payload, '$.group_name')), '') != ''
LIMIT 1`, groupID, groupNameScanDepth).Scan(&name)
		if err != nil {
			continue
		}
		if name = strings.TrimSpace(name); name != "" {
			names[groupID] = name
		}
	}
	return names
}
