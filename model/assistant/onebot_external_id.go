// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import "strings"

// OneBot v11 外部标识扩展（独立于标准协议字段）。
//
// 当桥接端把非数字 ID 平台（如微信、其他 IM）映射到 OneBot v11 的整数 user_id /
// group_id 时，可以通过这组可选扩展字段附带外部平台的原始标识，供控制台展示：
//   - external_user_id：用户侧外部标识（例如微信号、原始账号 ID 等）
//   - external_group_id：群侧外部标识（例如原始群 ID）
//
// 这些字段仅用于展示，不参与账号与会话标识、权限、主人判断、记忆归属或发消息参数，
// 也不写入 SenderUsername；接入端不提供时所有行为与标准 OneBot v11 完全一致。
const (
	OneBotExtKeyExternalUserID  = "external_user_id"
	OneBotExtKeyExternalGroupID = "external_group_id"
)

// oneBotExternalIDs 嵌入在 oneBotEnvelope 中，与标准 OneBot v11 字段分离。
type oneBotExternalIDs struct {
	ExternalUserID  any `json:"external_user_id,omitempty"`
	ExternalGroupID any `json:"external_group_id,omitempty"`
}

func (e oneBotExternalIDs) resolveUserID(internalUserID string) string {
	return normalizeExternalID(stringifyID(e.ExternalUserID), internalUserID)
}

func (e oneBotExternalIDs) resolveGroupID(internalGroupID string) string {
	return normalizeExternalID(stringifyID(e.ExternalGroupID), internalGroupID)
}

// ExternalUserIDFromData 从 OneBot API 响应（如 get_friend_list、get_stranger_info、
// get_group_member_list）中提取可选的外部用户标识扩展字段。
func ExternalUserIDFromData(data map[string]any, internalUserID string) string {
	if len(data) == 0 {
		return ""
	}
	return normalizeExternalID(stringFromAny(data[OneBotExtKeyExternalUserID]), internalUserID)
}

// ExternalGroupIDFromData 从 OneBot API 响应（如 get_group_list、get_group_info）中
// 提取可选的外部群标识扩展字段。
func ExternalGroupIDFromData(data map[string]any, internalGroupID string) string {
	if len(data) == 0 {
		return ""
	}
	return normalizeExternalID(stringFromAny(data[OneBotExtKeyExternalGroupID]), internalGroupID)
}

// normalizeExternalID 清洗外部展示标识；与内部 ID 相同或为空时返回空串，避免重复展示。
func normalizeExternalID(externalID, internalID string) string {
	externalID = strings.TrimSpace(externalID)
	if externalID == "" || externalID == strings.TrimSpace(internalID) {
		return ""
	}
	return externalID
}
