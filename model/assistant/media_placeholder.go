package assistant

import (
	"encoding/base64"
	"encoding/json"
	"encoding/xml"
	"html"
	"regexp"
	"strconv"
	"strings"

	"github.com/SuInk/diana/model/agent"
)

// 收消息时写进模型上下文的媒体占位统一用 XML 标签，和 OneBot 已有的 <image message_id=…/>、
// <sticker> 一个写法。方括号写法（[图片]、[表情:乐]）跟正常文字撞车——B 站简介自带
// [视频]、群友会打 [doge]——模型也分不清哪些是平台占位、哪些是人写的字，会照抄进回复。
// 标签则可以在发送出口一刀切掉（见 sanitizeOutgoingPlaceholders）。
const (
	mediaTagImage     = "<image/>"
	mediaTagVideo     = "<video/>"
	mediaTagAnimation = "<animation/>"
	mediaTagVoice     = "<voice/>"
	mediaTagAudio     = "<audio/>"
	mediaTagFile      = "<file/>"
	mediaTagForward   = "<forward/>"
	mediaTagFace      = "<face/>"
)

// legacyMediaPlaceholders 是改成标签之前存进历史的方括号写法，存量记录里还有，判断
// 「这条只有媒体」和清洗时要和新标签一起认。
var legacyMediaPlaceholders = map[string]string{
	mediaTagImage: "[图片]",
	mediaTagVideo: "[视频]",
	mediaTagFile:  "[文件]",
	mediaTagVoice: "[语音]",
}

func xmlAttrEscape(value string) string {
	var builder strings.Builder
	_ = xml.EscapeText(&builder, []byte(value))
	return strings.ReplaceAll(builder.String(), `"`, "&#34;")
}

func mediaTagWithAttr(tag, attr, value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return "<" + tag + "/>"
	}
	return "<" + tag + " " + attr + `="` + xmlAttrEscape(value) + `"/>`
}

func mediaFileTag(name string) string   { return mediaTagWithAttr("file", "name", name) }
func mediaAudioTag(title string) string { return mediaTagWithAttr("audio", "title", title) }
func mediaForwardTag(id string) string  { return mediaTagWithAttr("forward", "id", id) }

// mediaVoiceTag 写一条语音：有转写时文字放进标签里 <voice>转写</voice>，没有时 <voice/>。
func mediaVoiceTag(transcript string) string {
	return mediaTagWithBody("voice", "", transcript)
}

// xmlBodyEscape 只转义正文里会破坏标签结构的三个字符，引号和换行照原样留着，
// 读的人（模型、文字审核）看到的还是原话。
func xmlBodyEscape(text string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(text)
}

// mediaTagWithBody 写 <tag attrs>正文</tag>；正文为空时写成自闭合 <tag attrs/>。
// attrs 已经是拼好的属性串（以空格开头），可以为空。
func mediaTagWithBody(tag, attrs, body string) string {
	body = strings.TrimSpace(body)
	if body == "" {
		return "<" + tag + attrs + "/>"
	}
	return "<" + tag + attrs + ">" + xmlBodyEscape(body) + "</" + tag + ">"
}

func xmlAttr(name, value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return ""
	}
	return " " + name + `="` + xmlAttrEscape(value) + `"`
}

// mediaCountTag 写 n 个同类媒体：一个是 <image/>，多个是 <image count="2"/>。
func mediaCountTag(tag string, count int) string {
	if count <= 1 {
		return "<" + tag + "/>"
	}
	return "<" + tag + ` count="` + strconv.Itoa(count) + `"/>`
}

// mediaTranscribedTag 写带语音转写的视频或文件段：转写放进标签正文，自动识别的说明和
// 截断秒数写成属性，例如 <video note="自动识别可能有错字" truncated_seconds="300">…</video>。
func mediaTranscribedTag(tag, attrs string, segment MessageSegment) string {
	transcript := strings.Join(strings.Fields(segment.Data[videoSTTTranscriptKey]), " ")
	if transcript == "" {
		return "<" + tag + attrs + "/>"
	}
	attrs += xmlAttr("transcript_note", "视频语音转写，自动识别可能有错字")
	attrs += xmlAttr("truncated_seconds", segment.Data[videoSTTTruncatedKey])
	return mediaTagWithBody(tag, attrs, transcript)
}

// mediaFaceTag 写一个表情：<face id="317" name="乐"/>，做法照 chatluna-character
// （src/utils/messages.ts 入站写 id 和 name，src/utils/elements.ts 出站按 id 还原）。收发用
// 同一个标签，模型照抄回来时发送出口能按 id 换回真表情。QQ 官方的名字自带方括号（[乐]），
// 去掉外层那一对；faceType 只有 QQ 官方有，还原它的表情标签要用；取不到的属性不写。
func mediaFaceTag(id, faceType, name string) string {
	name = strings.TrimSpace(name)
	if strings.HasPrefix(name, "[") && strings.HasSuffix(name, "]") {
		name = strings.TrimSpace(name[1 : len(name)-1])
	}
	if strings.TrimSpace(id) == "" {
		faceType = "" // 没有 id 时 type 还原不出任何东西，不写。
	}
	return "<face" + xmlAttr("id", id) + xmlAttr("type", faceType) + xmlAttr("name", name) + "/>"
}

var mediaTagPatterns = func() map[string]*regexp.Regexp {
	out := map[string]*regexp.Regexp{}
	for _, tag := range []string{mediaTagImage, mediaTagVideo, mediaTagAnimation, mediaTagVoice, mediaTagAudio, mediaTagFile, mediaTagForward, mediaTagFace} {
		name := strings.TrimSuffix(strings.TrimPrefix(tag, "<"), "/>")
		out[tag] = regexp.MustCompile(`(?s)<` + name + `(?:\s[^<>]*)?/>|<` + name + `(?:\s[^<>]*)?>.*?</` + name + `>`)
	}
	return out
}()

// stripMediaPlaceholders 去掉文本里指定种类的占位，新标签（含带属性的）和旧方括号写法都去。
func stripMediaPlaceholders(text string, tags ...string) string {
	for _, tag := range tags {
		if pattern := mediaTagPatterns[tag]; pattern != nil && strings.Contains(text, strings.TrimSuffix(tag, "/>")) {
			text = pattern.ReplaceAllString(text, "")
		}
		if legacy := legacyMediaPlaceholders[tag]; legacy != "" {
			text = strings.ReplaceAll(text, legacy, "")
		}
	}
	return text
}

// stripAllMediaTags 去掉所有入站媒体标签（不含旧方括号写法）。
func stripAllMediaTags(text string) string {
	if !strings.Contains(text, "<") {
		return text
	}
	for _, pattern := range mediaTagPatterns {
		text = pattern.ReplaceAllString(text, "")
	}
	return text
}

// mediaPlaceholderOnly 报告文本去掉指定占位后是否什么都不剩。
func mediaPlaceholderOnly(text string, tags ...string) bool {
	return strings.TrimSpace(stripMediaPlaceholders(text, tags...)) == ""
}

var (
	// outgoingFaceTagPattern 匹配模型写出的 <face …/>（也认 <face …>317</face> 这种把 id 写在
	// 正文里的写法），第一个分组是属性串，第二个是正文。
	outgoingFaceTagPattern  = regexp.MustCompile(`<face(\s[^<>]*?)?\s*/>|<face(?:\s[^<>]*)?>[^<>]*</face>`)
	outgoingFaceFullPattern = regexp.MustCompile(`^<face(\s[^<>]*?)?\s*(?:/>|>([^<>]*)</face>)$`)
	faceAttrPattern         = regexp.MustCompile(`(\w+)\s*=\s*["']([^"']*)["']`)
	// outgoingMediaTagPattern 匹配入站用的媒体标签：模型照抄回来时它们没有任何含义。
	outgoingMediaTagPattern = regexp.MustCompile(`(?s)<(video|animation|voice|audio|file|forward|card|call)(?:\s[^<>]*)?/>|<(video|animation|voice|audio|file|forward|card|call)(?:\s[^<>]*)?>.*?</(?:video|animation|voice|audio|file|forward|card|call)>`)
	// outgoingEmptyStickerPattern 匹配空的 <sticker></sticker>（Issue #2000：工具标签写歪后被当正文发出）。
	outgoingEmptyStickerPattern = regexp.MustCompile(`<sticker(?:\s[^<>]*)?>\s*</sticker>|<sticker\s*/>`)
	// outgoingImageToolTagPattern 匹配写歪的图片工具标签：<image operation=… prompt=…>…</image>，
	// 或只有开头的 <image operation=…>。带 message_id 的入站图片标签同样不该发出去。
	outgoingImageToolTagPattern = regexp.MustCompile(`(?s)<image(?:\s[^<>]*)?>.*?</image>|<image(?:\s[^<>]*)?/?>`)
	// outgoingMediaNoteLinePattern 匹配历史里媒体描述那种整行标注：「图片1摘要=…」「视频关键帧2摘要=…」
	// 「语音1转写=…」「文件1摘要=…」，以及旧写法「表情包1=你自己发的表情包…」。这些行挂在发言者
	// 那行下面，机器人自己那行也有，模型照着自己的历史接话会原样抄出来（2026-12-22 线上）。
	// 只认行首的「类别+序号+=」，正文里提到「图片1」的普通句子不动。
	outgoingMediaNoteLinePattern = regexp.MustCompile(`(?m)^[ \t]*(?:图片|视频关键帧|表情包|语音|文件)[0-9]+(?:摘要|转写)?=.*(?:\n|$)`)
)

// outgoingFace 把一个 <face> 标签换成平台的真表情：带 id 时 OneBot 写 face 段，QQ 官方还原成
// 它的表情标签；没有 id、id 不是数字或在其他平台上，删掉。
func outgoingFace(tag, platform string) string {
	match := outgoingFaceFullPattern.FindStringSubmatch(tag)
	if match == nil {
		return ""
	}
	attrs := map[string]string{}
	for _, attr := range faceAttrPattern.FindAllStringSubmatch(match[1], -1) {
		attrs[strings.ToLower(attr[1])] = strings.TrimSpace(html.UnescapeString(attr[2]))
	}
	id := firstNonEmpty(attrs["id"], strings.TrimSpace(match[2]))
	if !qqFaceIDValid.MatchString(id) {
		return ""
	}
	switch platform {
	case PlatformOneBotV11:
		return "[CQ:face,id=" + id + "]"
	case PlatformQQOfficial:
		faceType := attrs["type"]
		if !qqFaceIDValid.MatchString(faceType) || faceType == "6" {
			faceType = "1"
		}
		tag := `<faceType=` + faceType + `,faceId="` + id + `"`
		if name := attrs["name"]; name != "" {
			payload, _ := json.Marshal(map[string]string{"text": "[" + name + "]"})
			tag += `,ext="` + base64.StdEncoding.EncodeToString(payload) + `"`
		}
		return tag + ">"
	}
	return ""
}

var qqFaceIDValid = regexp.MustCompile(`^\d{1,6}$`)

// sanitizeOutgoingPlaceholders 去掉回复里照抄的入站占位标签。QQ（OneBot、QQ 官方）上带 id
// 的 <face> 换成真表情（见 outgoingFace），其余平台和没有 id 的直接删。普通方括号文字不动。
func sanitizeOutgoingPlaceholders(text, platform string) string {
	original := text
	if strings.Contains(text, "=") {
		text = outgoingMediaNoteLinePattern.ReplaceAllString(text, "")
	}
	if !strings.Contains(text, "<") {
		if text == original {
			return text
		}
		return collapseSanitizedLines(text)
	}
	text = agent.StripThinkBlocks(text)
	text = outgoingFaceTagPattern.ReplaceAllStringFunc(text, func(tag string) string {
		return outgoingFace(tag, platform)
	})
	text = outgoingEmptyStickerPattern.ReplaceAllString(text, "")
	text = outgoingImageToolTagPattern.ReplaceAllString(text, "")
	text = outgoingMediaTagPattern.ReplaceAllString(text, "")
	if text == original {
		return text
	}
	return collapseSanitizedLines(text)
}

// collapseSanitizedLines 收拢删掉标签或标注行后留下的空白：标签两侧常留下多余空格，
// 只收拢行内的；删空的行去掉，其余换行保留。
func collapseSanitizedLines(text string) string {
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		lines[i] = strings.TrimSpace(multiSpacePattern.ReplaceAllString(line, " "))
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

var multiSpacePattern = regexp.MustCompile(`[ \t]{2,}`)

// sanitizeOutgoingMessagePlaceholders 对整条出站消息做 sanitizeOutgoingPlaceholders，
// 返回的 dropped 为 true 表示原本有字、删完什么都不剩，这条不该再发。
func sanitizeOutgoingMessagePlaceholders(msg OutgoingMessage, platform string) (OutgoingMessage, bool) {
	hadText := strings.TrimSpace(msg.Text) != ""
	msg.Text = sanitizeOutgoingPlaceholders(msg.Text, platform)
	if len(msg.Segments) > 0 {
		segments := make([]MessageSegment, 0, len(msg.Segments))
		for _, segment := range msg.Segments {
			text, ok := segment.Data["text"]
			if segment.Type == "text" && ok {
				hadText = hadText || strings.TrimSpace(text) != ""
				cleaned := sanitizeOutgoingPlaceholders(text, platform)
				if strings.TrimSpace(cleaned) == "" && strings.TrimSpace(text) != "" {
					continue
				}
				if cleaned != text {
					data := make(map[string]string, len(segment.Data))
					for key, value := range segment.Data {
						data[key] = value
					}
					data["text"] = cleaned
					segment.Data = data
				}
			}
			segments = append(segments, segment)
		}
		msg.Segments = segments
	}
	// 整条只是一个不认识的标签包着一段话（模型换个壳写的独白），这条不当话发。
	if hadText && unknownMarkupOnly(msg.Text) && len(msg.Segments) == 0 {
		msg.Text = ""
	}
	dropped := hadText && outgoingMessageEmpty(msg) && msg.Card == nil && len(msg.Buttons) == 0
	return msg, dropped
}

// outgoingSingleElementPattern 匹配整条恰好是一个元素：<name …>纯文字</name>，里面不再有标签。
var outgoingSingleElementPattern = regexp.MustCompile(`(?s)^<([A-Za-z][A-Za-z0-9_:-]*)(?:\s[^<>]*)?>([^<>]*)</([A-Za-z][A-Za-z0-9_:-]*)>$`)

// outgoingKnownTags 是 Diana 自己的控制标签和入站占位，整条是它们时交给各自的逻辑处理。
var outgoingKnownTags = map[string]bool{
	"at": true, "quote": true, "sticker": true, "image": true, "face": true, "silent": true, "send": true,
}

// htmlVoidElements 是 HTML 里不能带内容的空元素：<meta>文字</meta> 在 HTML 里本身就不成立，
// 这次漏出去的 <meta name="think">…</meta> 就是这种。
var htmlVoidElements = map[string]bool{
	"area": true, "base": true, "br": true, "col": true, "embed": true, "hr": true, "img": true,
	"input": true, "link": true, "meta": true, "source": true, "track": true, "wbr": true,
}

// htmlContentElements 是常见的能带内容的 HTML 元素：整条发一个 <b>重点</b>、<div>…</div>
// 可能是真想发的 HTML，放行。
var htmlContentElements = map[string]bool{
	"a": true, "abbr": true, "article": true, "aside": true, "b": true, "blockquote": true, "body": true,
	"button": true, "caption": true, "code": true, "del": true, "details": true, "div": true, "em": true,
	"footer": true, "form": true, "h1": true, "h2": true, "h3": true, "h4": true, "h5": true, "h6": true,
	"head": true, "header": true, "html": true, "i": true, "kbd": true, "label": true, "li": true,
	"main": true, "mark": true, "nav": true, "ol": true, "option": true, "p": true, "pre": true,
	"q": true, "s": true, "samp": true, "script": true, "section": true, "select": true, "small": true,
	"span": true, "strong": true, "style": true, "sub": true, "summary": true, "sup": true, "table": true,
	"td": true, "textarea": true, "th": true, "title": true, "tr": true, "u": true, "ul": true, "var": true,
}

// unknownMarkupOnly 报告整条是不是只有一个不认识的标签包着纯文字：标签名既不是 Diana
// 的控制标签，也不是能带内容的 HTML 元素（HTML 空元素带了内容也算）。白名单思路，模型
// 换什么壳写独白（<think>、<note>、<meta name="think">）都不用再一个个补。代码块、
// 整页 HTML（<!doctype …>）、有嵌套标签的片段都不会命中。
func unknownMarkupOnly(text string) bool {
	match := outgoingSingleElementPattern.FindStringSubmatch(strings.TrimSpace(text))
	if match == nil || !strings.EqualFold(match[1], match[3]) || strings.TrimSpace(match[2]) == "" {
		return false
	}
	name := strings.ToLower(match[1])
	if outgoingKnownTags[name] || strings.HasPrefix(name, "diana-") {
		return false
	}
	return htmlVoidElements[name] || !htmlContentElements[name]
}
