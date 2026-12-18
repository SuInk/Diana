package assistant

import (
	"encoding/json"
	"html"
	"regexp"
	"strings"
)

// 「聊天记录」卡片和 forward 段是同一个东西的两种写法：QQ 转发一整段聊天记录、
// 或者在合并转发里再套一层时，OneBot 实现常常不给 forward 段，而是原样给出
// com.tencent.multimsg 的 json 卡片（老客户端是 serviceID=35 的 xml 卡片），转发
// id 藏在卡片里的 resid / m_resid 上。只认 forward 段的话，这类转发顶层、引用、
// 套娃都展不开，模型只看到「[卡片] [聊天记录]」。
//
// 所有判断「这个段是不是一条转发、id 是什么」的地方都走 segmentForwardID，
// 不再各自只认 Type == "forward"。

var xmlCardResidPattern = regexp.MustCompile(`(?i)\bm_resid\s*=\s*"([^"]+)"`)

// segmentForwardID 返回消息段指向的合并转发 id；不是转发返回空串。
func segmentForwardID(segment MessageSegment) string {
	switch segment.Type {
	case "forward":
		return strings.TrimSpace(firstNonEmpty(segment.Data["id"], segment.Data["resid"], segment.Data["forward_id"]))
	case "json", "xml":
		return cardForwardID(segment.Type, segment.Data["data"])
	}
	return ""
}

// cardForwardID 从 json/xml 卡片的原始内容里取出合并转发 id。
func cardForwardID(kind, raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	switch kind {
	case "json":
		var card struct {
			App  string         `json:"app"`
			Meta map[string]any `json:"meta"`
		}
		if err := json.Unmarshal([]byte(raw), &card); err != nil {
			// CQ 码里的卡片是转义过的。
			if err := json.Unmarshal([]byte(html.UnescapeString(raw)), &card); err != nil {
				return ""
			}
		}
		// resid 只在聊天记录卡片里出现；不卡 app 名，各客户端版本的 app 名不完全一样。
		return findCardResid(card.Meta, 0)
	case "xml":
		if match := xmlCardResidPattern.FindStringSubmatch(raw); match != nil {
			return strings.TrimSpace(html.UnescapeString(match[1]))
		}
	}
	return ""
}

func findCardResid(value any, depth int) string {
	if depth > 4 {
		return ""
	}
	switch item := value.(type) {
	case map[string]any:
		if id := strings.TrimSpace(stringFromAny(item["resid"])); id != "" {
			return id
		}
		for _, nested := range item {
			if id := findCardResid(nested, depth+1); id != "" {
				return id
			}
		}
	case []any:
		for _, nested := range item {
			if id := findCardResid(nested, depth+1); id != "" {
				return id
			}
		}
	}
	return ""
}

// rawSegmentForwardID 是 segmentForwardID 的原始 map 版本，给 get_forward_msg
// 返回的未解析消息段用。卡片内容有的实现给字符串，有的直接给对象。
func rawSegmentForwardID(item map[string]any) string {
	kind := strings.ToLower(stringFromAny(item["type"]))
	if kind != "json" && kind != "xml" {
		return ""
	}
	data, _ := item["data"].(map[string]any)
	if data == nil {
		return ""
	}
	switch payload := data["data"].(type) {
	case string:
		return cardForwardID(kind, payload)
	case map[string]any:
		if kind != "json" {
			return ""
		}
		encoded, err := json.Marshal(payload)
		if err != nil {
			return ""
		}
		return cardForwardID(kind, string(encoded))
	}
	return ""
}
