package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/SuInk/diana/model/applog"
	"strings"
)

type participationRating struct {
	Score  *float64 `json:"score"`
	Reason string   `json:"reason"`
	Target string   `json:"target,omitempty"`
}

// participationRelevance 是「是不是明确在跟机器人说话」的判断：只有是或否。
type participationRelevance struct {
	Directed *bool `json:"directed"`
	// ExpectsReply 是对方在不在等机器人回应。评分只管没 @、没引用、没点名的消息，里面判成在跟
	// 机器人说话的，多半是顺着它的话吐槽、感叹。2026-12-24 线上它插了一句，群友接着抱怨的每条
	// 都必回，闲聊分低、理由写着「再说容易重复」也照回。没填按在等处理。
	ExpectsReply *bool  `json:"expects_reply,omitempty"`
	Reason       string `json:"reason"`
}

func (v participationRelevance) directed() bool { return v.Directed != nil && *v.Directed }

// mustReply 报告这条是不是一定要接：在跟机器人说话，而且在等它回应。
func (v participationRelevance) mustReply() bool {
	return v.directed() && (v.ExpectsReply == nil || *v.ExpectsReply)
}

// verdictText 是写进日志和事件页的那句结论。
func (v participationRelevance) verdictText() string {
	switch {
	case !v.directed():
		return "在跟机器人说话：否"
	case !v.mustReply():
		return "在跟机器人说话：是（没在等回应，按闲聊分决定）"
	}
	return "在跟机器人说话：是"
}

// participationRatings 是模型对当前消息的接话判断。
//
// 「在不在跟机器人说话」不打分：它问的是「是不是明确在跟机器人说话」，答案只有是或否，给它一个
// 0~1 的分数，模型就会在 0.45 和 0.55 之间摇摆，程序再拿门槛去切，同一类消息这次回
// 下次不回。只有闲聊是真正有松紧的，保留分数和档位。
type participationRatings struct {
	Relevance participationRelevance `json:"relevance"`
	ChatIn    participationRating    `json:"chat_in"`
	// Burst 是合并评分时对 [burst=k] 那几条逐条的判断，键是 k（见 proactiveReplyTranscript）。
	Burst map[int]participationRelevance `json:"-"`
}

// parseParticipationRatings 宽松解析接话评分。线上 7.8% 的评分被整条丢弃，原因是模型
// 在一个合法 JSON 对象后面多吐了几个字符，或者输出被截断在最后一个右花括号之前。这里
// 允许代码围栏、前后多余文字和未知字段，并在三项评分都已写完时补齐缺失的右花括号；
// 分数必须落在 0 到 1、原因不得为空的校验保持不变，修不回来的输出仍算解析失败。
func parseParticipationRatings(raw string) (participationRatings, error) {
	var p participationRatings
	text, err := participationRatingsJSON(raw)
	if err != nil {
		return p, err
	}
	if err := json.Unmarshal([]byte(text), &p); err != nil {
		return p, err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(text), &fields); err == nil {
		if strings.TrimSpace(p.ChatIn.Target) == "" {
			if rawTarget, ok := fields["chat_in_target"]; ok {
				var target string
				if json.Unmarshal(rawTarget, &target) == nil {
					p.ChatIn.Target = strings.TrimSpace(target)
				}
			}
		}
		for key, value := range fields {
			var k int
			if _, err := fmt.Sscanf(key, "burst_%d", &k); err != nil || k <= 0 || key != fmt.Sprintf("burst_%d", k) {
				continue
			}
			var verdict participationRelevance
			if json.Unmarshal(value, &verdict) == nil && verdict.Directed != nil {
				if p.Burst == nil {
					p.Burst = map[int]participationRelevance{}
				}
				p.Burst[k] = verdict
			}
		}
	}
	p.ChatIn.Target = strings.TrimSpace(p.ChatIn.Target)
	if p.Relevance.Directed == nil || strings.TrimSpace(p.Relevance.Reason) == "" {
		return p, fmt.Errorf("relevance needs directed true/false and a reason")
	}
	if v := p.ChatIn; v.Score == nil || *v.Score < 0 || *v.Score > 1 || strings.TrimSpace(v.Reason) == "" {
		return p, fmt.Errorf("chat_in needs a score from 0 to 1 and a reason")
	}
	return p, nil
}

// requireBurst 要求 burst="1" 到 burst="n" 每条都有判断。缺一条就按格式无效处理、重问一次：
// 合并评分省的是调用，不能拿漏判来换。
func (p participationRatings) requireBurst(n int) error {
	for k := 1; k <= n; k++ {
		if v, ok := p.Burst[k]; !ok || v.Directed == nil {
			return fmt.Errorf("burst_%d needs directed true/false", k)
		}
	}
	return nil
}

// participationRatingsJSON 取出输出里第一个配平的顶层 JSON 对象，忽略它后面的任何字符。
// 对象始终没有闭合时按截断处理：三项评分都已出现才补齐右花括号，否则判为解析失败。
func participationRatingsJSON(raw string) (string, error) {
	text := strings.TrimSpace(stripJSONCodeFence(strings.TrimSpace(raw)))
	start := strings.IndexByte(text, '{')
	if start < 0 {
		return "", fmt.Errorf("rating output has no JSON object")
	}
	// 清噪从第一个左花括号开始，不从整段开始：对象前面可能有模型自己写的说明文字，
	// 里面的半角引号会把字符串状态带偏；从对象开头起才确定是 JSON 语法。
	text = participationRatingsSanitize(text[start:])
	depth, inString, escaped := 0, false, false
	for i := 0; i < len(text); i++ {
		c := text[i]
		switch {
		case escaped:
			escaped = false
		case inString && c == '\\':
			escaped = true
		case inString && c == '"':
			inString = false
		case inString:
		case c == '"':
			inString = true
		case c == '{':
			depth++
		case c == '}':
			if depth--; depth == 0 {
				return text[:i+1], nil
			}
		}
	}
	if inString || depth <= 0 {
		return "", fmt.Errorf("rating output is not a complete JSON object")
	}
	if participationRatingsLookComplete(text) {
		return text + strings.Repeat("}", depth), nil
	}
	return "", fmt.Errorf("rating output was truncated before both ratings")
}

// participationRatingsSanitize 丢掉 JSON 字符串之外那些语法上不可能出现的字符。
//
// 中转链路会在结构字符之间塞进零宽字符或整段乱码，线上抓到过 U+200C、古吉拉特语
// 音节和「】【。」，位置几乎总是压在最后一个右花括号上：要么把它顶掉，要么夹在
// 最后两个花括号之间。两种都让整条评分被判为格式无效，而模型给出的三项分数其实
// 是完整的。字符串内部一个字节都不动，reason 里的中文、标点和表情原样保留。
func participationRatingsSanitize(text string) string {
	var out strings.Builder
	out.Grow(len(text))
	inString, escaped := false, false
	for i := 0; i < len(text); i++ {
		c := text[i]
		switch {
		case escaped:
			escaped = false
		case inString && c == '\\':
			escaped = true
		case inString && c == '"':
			inString = false
		case inString:
		case c == '"':
			inString = true
		default:
			if !participationJSONSyntaxByte(c) {
				continue
			}
		}
		out.WriteByte(c)
	}
	return out.String()
}

// participationJSONSyntaxByte 报告某个字节能否出现在 JSON 字符串之外。
// 多字节字符的每个字节都不在这张表里，所以整字符会被一起丢掉。
func participationJSONSyntaxByte(c byte) bool {
	switch c {
	case '{', '}', '[', ']', ':', ',', ' ', '\t', '\n', '\r', '-', '.', 'E':
		return true
	}
	if c >= '0' && c <= '9' {
		return true
	}
	// true、false、null 用到的字母，'e' 同时也是指数记号。
	return strings.IndexByte("truefalsn", c) >= 0
}

// participationRatingsLookComplete 判断被截断的输出里三项评分是否都已经带上了分数字段。
func participationRatingsLookComplete(text string) bool {
	for _, key := range []string{`"relevance"`, `"directed"`, `"chat_in"`, `"score"`} {
		if !strings.Contains(text, key) {
			return false
		}
	}
	return true
}

func validParticipationLevel(s string) bool {
	switch s {
	case "off", "minimal", "low", "medium", "high", "extreme", "always":
		return true
	}
	return false
}

// chatLevel 返回闲聊档位；没存档位的旧配置按旧版欲望数值换算。
func (p ParticipationPreferences) chatLevel() string {
	c := p.ChatLevel
	if !validParticipationLevel(c) {
		c = string(p.replyLevel())
		if c == "max" {
			c = "always"
		}
		if !validParticipationLevel(c) {
			c = "low"
		}
	}
	// 「频繁参与」（≥0.10）已经去掉：评分口径里「不接」一栏就落在 0.05~0.25，这一档等于把
	// 判为不该插嘴的消息放行一半。旧配置和旧工具调用里存的 extreme 一律按「积极参与」算。
	if c == "extreme" {
		c = "high"
	}
	return c
}

// chatLevelThresholds 是四个评分档位的闲聊分门槛；off 从不放行，always 总是放行。
// high（积极参与）设为 0.18，只拦截明确叫停和明显无关的硬噪声，边缘与轻松话题放给主对话自行决定是否静默。
var chatLevelThresholds = map[string]float64{"minimal": 0.90, "low": 0.70, "medium": 0.50, "high": 0.18}

func ratingPasses(score float64, level string) bool {
	if level == "off" {
		return false
	}
	if level == "always" {
		return true
	}
	threshold, valid := chatLevelThresholds[level]
	if !valid {
		return false
	}
	return score > 0 && score >= threshold
}
func (p ParticipationPreferences) ratingsAllow(v participationRatings) (bool, bool) {
	if v.Relevance.Directed == nil || v.ChatIn.Score == nil {
		return false, false
	}
	must := v.Relevance.mustReply()
	// 没人在等机器人回应、闲聊又记 0，表示对方叫停或正在机械循环；always 也不越过它。
	if !must && *v.ChatIn.Score == 0 {
		return false, false
	}
	chat := ratingPasses(*v.ChatIn.Score, p.chatLevel())
	return must || chat, !must && chat
}

func (r *Runtime) recordParticipationRatings(ctx context.Context, event MessageEvent, v participationRatings, parsed, allowed, retried bool, cfg BotConfig, raw string) {
	w := r.appLogWriter()
	if w == nil {
		return
	}
	// custom_criteria 让「这次评分带没带管理员那段判据」可回溯：不记的话，补充判据
	// 改坏了导致的沉默和模型自己判成沉默，在事件中心里长得一模一样。
	_ = w.AppendLog(ctx, applog.Entry{Kind: applog.KindOperation, Level: applog.LevelInfo, Action: "proactive_reply_route", Message: "模型已完成接话评分", Actor: oneBotEventActor(event), Target: event.MessageID, Metadata: map[string]any{"group_id": event.GroupID, "ratings": v, "chat_level": cfg.participationPreferences().chatLevel(), "parsed": parsed, "allowed": allowed, "retried": retried, "custom_criteria": customRouterCriteria(cfg.ProactiveReplyExtraCriteria) != "", "reason": event.routingReason, "raw": truncateRunesFromStart(raw, 1000)}})
}
