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

// forwardCardPreview 把聊天记录卡片渲染成「[聊天记录·来源] 预览行；… (共几条)」。
// 卡片的 meta.detail.news 里是客户端气泡上显示的前几条原文，只给 resid 不给预览
// 的卡片返回空串，交回普通卡片的渲染。
func forwardCardPreview(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	var card struct {
		Meta struct {
			Detail struct {
				News []struct {
					Text string `json:"text"`
				} `json:"news"`
				Resid   string `json:"resid"`
				Source  string `json:"source"`
				Summary string `json:"summary"`
			} `json:"detail"`
		} `json:"meta"`
	}
	if err := json.Unmarshal([]byte(raw), &card); err != nil {
		if err := json.Unmarshal([]byte(html.UnescapeString(raw)), &card); err != nil {
			return ""
		}
	}
	detail := card.Meta.Detail
	if strings.TrimSpace(detail.Resid) == "" {
		return ""
	}
	lines := make([]string, 0, len(detail.News))
	for _, item := range detail.News {
		if text := strings.Join(strings.Fields(item.Text), " "); text != "" {
			lines = append(lines, text)
		}
	}
	label := "[聊天记录"
	if source := strings.TrimSpace(detail.Source); source != "" {
		label += "·" + source
	}
	label += "]"
	if len(lines) > 0 {
		label += " " + strings.Join(lines, "；")
	}
	if summary := strings.TrimSpace(detail.Summary); summary != "" {
		label += "（" + summary + "）"
	}
	return label + " "
}

var (
	xmlMultiMsgPattern = regexp.MustCompile(`(?i)action\s*=\s*"viewMultiMsg"|serviceID\s*=\s*"35"`)
	xmlTitlePattern    = regexp.MustCompile(`(?is)<title[^>]*>(.*?)</title>`)
	xmlSummaryPattern  = regexp.MustCompile(`(?is)<summary[^>]*>(.*?)</summary>`)
)

// xmlForwardCardPreview 是老式 xml 聊天记录卡片（serviceID=35）的预览。合并转发
// 里再套的聊天记录常是这种卡片，m_resid 为空，get_forward_msg 取不到内层，卡片上
// 的几行预览就是全部能拿到的内容：第一个 title 是来源，后面几个是预览原文。
func xmlForwardCardPreview(raw string) string {
	if !xmlMultiMsgPattern.MatchString(raw) {
		return ""
	}
	var titles []string
	for _, match := range xmlTitlePattern.FindAllStringSubmatch(raw, 16) {
		if text := strings.Join(strings.Fields(html.UnescapeString(match[1])), " "); text != "" {
			titles = append(titles, text)
		}
	}
	label := "[聊天记录"
	if len(titles) > 0 {
		label += "·" + titles[0]
		titles = titles[1:]
	}
	label += "]"
	if len(titles) > 0 {
		label += " " + strings.Join(titles, "；")
	}
	if match := xmlSummaryPattern.FindStringSubmatch(raw); match != nil {
		if summary := strings.TrimSpace(html.UnescapeString(match[1])); summary != "" {
			label += "（" + summary + "）"
		}
	}
	return label + " "
}
