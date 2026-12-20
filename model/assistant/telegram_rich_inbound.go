package assistant

import (
	"encoding/json"
	"strconv"
	"strings"
	"unicode/utf16"
)

// UnmarshalJSON 在解码时把 rich_message 拍平进 Text/Entities。
//
// sendRichMessage 发出的消息没有 text，正文全在 rich_message.blocks 里。拍平放在
// 解码这一层，入站消息、编辑更新、被回复的消息和置顶读取就都看得到同一份正文，
// 不用在每个读 Text 的地方各补一遍。真有 text 的消息原样不动；caption 只属于
// 媒体消息，也不碰。
func (m *telegramMessage) UnmarshalJSON(data []byte) error {
	type plain telegramMessage
	var wire struct {
		plain
		RichMessage *telegramRichMessage `json:"rich_message,omitempty"`
	}
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	*m = telegramMessage(wire.plain)
	if strings.TrimSpace(m.Text) == "" && wire.RichMessage != nil {
		m.Text, m.Entities = telegramRichMessagePlainText(wire.RichMessage.Blocks)
	}
	return nil
}

// telegramRichMessage 是 Bot API 的 RichMessage。块和富文本有二十多种且会继续加，
// 按通用 JSON 走，不认识的类型尽量从 text/blocks 里取字，不整条丢。
type telegramRichMessage struct {
	Blocks []any `json:"blocks"`
}

// telegramRichMessagePlainText 把 RichBlock 列表写成接近 Markdown 的纯文本：模型、
// chat_history 和搜索都按文字读，标题、列表、表格、代码、引用和折叠块的结构
// 靠前缀保留下来。提及和 bot 命令另出 entities，偏移按 UTF-16 算，和 Telegram
// 原生 entities 一样交给提及识别。
func telegramRichMessagePlainText(blocks []any) (string, []telegramEntity) {
	w := &telegramRichTextWriter{lineStart: true}
	w.blocks(blocks, 0)
	text := strings.TrimRight(w.buf.String(), "\n ")
	units := len(utf16.Encode([]rune(text)))
	entities := w.entities[:0]
	for _, e := range w.entities {
		if e.Offset+e.Length <= units {
			entities = append(entities, e)
		}
	}
	return text, entities
}

type telegramRichTextWriter struct {
	buf       strings.Builder
	units     int
	prefix    []string
	lineStart bool
	entities  []telegramEntity
}

// write 在每行行首补上当前前缀（引用的「> 」、列表续行的缩进），
// 前缀和正文一起计入 UTF-16 偏移。
func (w *telegramRichTextWriter) write(s string) {
	for i, line := range strings.Split(s, "\n") {
		if i > 0 {
			w.raw("\n")
			w.lineStart = true
		}
		if line == "" {
			continue
		}
		if w.lineStart {
			w.raw(strings.Join(w.prefix, ""))
			w.lineStart = false
		}
		w.raw(line)
	}
}

func (w *telegramRichTextWriter) raw(s string) {
	w.buf.WriteString(s)
	w.units += len(utf16.Encode([]rune(s)))
}

// endBlock 让下一个块另起一行；块之间不空行，长报告读起来更紧凑。
func (w *telegramRichTextWriter) endBlock() {
	if !w.lineStart {
		w.write("\n")
	}
}

func (w *telegramRichTextWriter) blocks(blocks []any, depth int) {
	if depth > 32 {
		return
	}
	for _, raw := range blocks {
		w.block(raw, depth)
	}
}

func (w *telegramRichTextWriter) block(raw any, depth int) {
	block, ok := raw.(map[string]any)
	if !ok {
		return
	}
	kind, _ := block["type"].(string)
	switch kind {
	case "heading":
		size := 1
		if value, ok := block["size"].(float64); ok && value >= 1 && value <= 6 {
			size = int(value)
		}
		w.write(strings.Repeat("#", size) + " ")
		w.inline(block["text"], depth)
	case "paragraph", "footer", "thinking":
		w.inline(block["text"], depth)
	case "pre":
		language, _ := block["language"].(string)
		w.write("```" + strings.TrimSpace(language) + "\n")
		w.inline(block["text"], depth)
		w.endBlock()
		w.write("```")
	case "divider":
		w.write("---")
	case "mathematical_expression":
		expression, _ := block["expression"].(string)
		w.write("$$" + expression + "$$")
	case "anchor":
		return
	case "blockquote", "expandable_blockquote":
		w.prefix = append(w.prefix, "> ")
		w.blocks(telegramRichList(block["blocks"]), depth+1)
		w.credit(block["credit"], depth)
		w.endBlock()
		w.prefix = w.prefix[:len(w.prefix)-1]
	case "pullquote":
		w.prefix = append(w.prefix, "> ")
		w.inline(block["text"], depth)
		w.endBlock()
		w.credit(block["credit"], depth)
		w.endBlock()
		w.prefix = w.prefix[:len(w.prefix)-1]
	case "list":
		w.list(telegramRichList(block["items"]), depth)
	case "table":
		w.table(block, depth)
	case "details":
		// 折叠块的内容在客户端默认收起，但它就是正文的一部分：摘要作标题行，
		// 内容缩进跟在下面，一起留给模型读。
		w.write("▸ ")
		w.inline(block["summary"], depth)
		w.endBlock()
		w.prefix = append(w.prefix, "  ")
		w.blocks(telegramRichList(block["blocks"]), depth+1)
		w.endBlock()
		w.prefix = w.prefix[:len(w.prefix)-1]
	case "collage", "slideshow":
		w.blocks(telegramRichList(block["blocks"]), depth+1)
		w.caption(block["caption"], depth)
	case "photo", "video", "animation", "audio", "voice_note", "document", "map":
		w.write(telegramRichMediaLabel(kind, block))
		if caption := w.captionText(block["caption"], depth); caption != "" {
			w.write(" " + caption)
		}
	case "buttons":
		var labels []string
		for _, button := range telegramRichList(block["buttons"]) {
			if entry, ok := button.(map[string]any); ok {
				if label := telegramRichInlineString(entry["text"]); label != "" {
					labels = append(labels, "["+label+"]")
				}
			}
		}
		w.write(strings.Join(labels, " "))
	default:
		// 以后新增的块类型：有字就照常写出来，有子块就递归。
		if text, ok := block["text"]; ok {
			w.inline(text, depth)
		}
		w.endBlock()
		w.blocks(telegramRichList(block["blocks"]), depth+1)
	}
	w.endBlock()
}

func (w *telegramRichTextWriter) list(items []any, depth int) {
	for i, raw := range items {
		item, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		marker := "- "
		if label, _ := item["label"].(string); strings.TrimSpace(label) != "" {
			marker = strings.TrimSpace(label) + " "
		} else if value, ok := item["value"].(float64); ok {
			marker = strconv.Itoa(int(value)) + ". "
		} else if _, ordered := item["type"].(string); ordered {
			marker = strconv.Itoa(i+1) + ". "
		}
		if checkbox, _ := item["has_checkbox"].(bool); checkbox {
			if checked, _ := item["is_checked"].(bool); checked {
				marker += "[x] "
			} else {
				marker += "[ ] "
			}
		}
		w.write(marker)
		// 列表项里的段落、子列表都缩进到标记之后，续行不会被看成下一项。
		w.prefix = append(w.prefix, strings.Repeat(" ", len([]rune(marker))))
		w.lineStart = false
		w.blocks(telegramRichList(item["blocks"]), depth+1)
		w.endBlock()
		w.prefix = w.prefix[:len(w.prefix)-1]
	}
}

func (w *telegramRichTextWriter) table(block map[string]any, depth int) {
	if caption, ok := block["caption"]; ok {
		w.inline(caption, depth)
		w.endBlock()
	}
	for _, rawRow := range telegramRichList(block["cells"]) {
		cells := telegramRichList(rawRow)
		if len(cells) == 0 {
			continue
		}
		w.write("|")
		header := false
		for _, rawCell := range cells {
			cell, _ := rawCell.(map[string]any)
			w.write(" ")
			if cell != nil {
				// 单元格里换行会打断这一行表格，压成空格。
				w.inlineSingleLine(cell["text"], depth)
				if value, _ := cell["is_header"].(bool); value {
					header = true
				}
			}
			w.write(" |")
		}
		w.endBlock()
		if header {
			w.write("|" + strings.Repeat(" --- |", len(cells)))
			w.endBlock()
		}
	}
}

func (w *telegramRichTextWriter) credit(raw any, depth int) {
	if raw == nil {
		return
	}
	w.endBlock()
	w.write("— ")
	w.inline(raw, depth)
}

func (w *telegramRichTextWriter) caption(raw any, depth int) {
	if text := w.captionText(raw, depth); text != "" {
		w.endBlock()
		w.write(text)
	}
}

// captionText 只取说明文字，不出 entities：说明里的提及不用于判断是不是在叫机器人。
func (w *telegramRichTextWriter) captionText(raw any, depth int) string {
	caption, ok := raw.(map[string]any)
	if !ok {
		return ""
	}
	text := telegramRichInlineString(caption["text"])
	if credit := telegramRichInlineString(caption["credit"]); credit != "" {
		text = strings.TrimSpace(text + " — " + credit)
	}
	return text
}

func (w *telegramRichTextWriter) inlineSingleLine(raw any, depth int) {
	sub := &telegramRichTextWriter{lineStart: false}
	sub.inline(raw, depth)
	text := strings.Join(strings.Fields(strings.ReplaceAll(sub.buf.String(), "\n", " ")), " ")
	w.write(text)
}

func (w *telegramRichTextWriter) inline(raw any, depth int) {
	if depth > 64 {
		return
	}
	switch value := raw.(type) {
	case string:
		w.write(value)
	case []any:
		for _, part := range value {
			w.inline(part, depth+1)
		}
	case map[string]any:
		kind, _ := value["type"].(string)
		switch kind {
		case "custom_emoji":
			alt, _ := value["alternative_text"].(string)
			w.write(alt)
		case "mathematical_expression":
			expression, _ := value["expression"].(string)
			w.write("$" + expression + "$")
		case "anchor":
		case "button":
			if button, ok := value["button"].(map[string]any); ok {
				if label := telegramRichInlineString(button["text"]); label != "" {
					w.write("[" + label + "]")
				}
			}
		case "mention":
			username, _ := value["username"].(string)
			text := telegramRichInlineString(value["text"])
			if username = strings.TrimPrefix(strings.TrimSpace(username), "@"); username != "" &&
				!strings.EqualFold(strings.TrimPrefix(text, "@"), username) {
				text = "@" + username
			}
			w.entity("mention", text, nil)
		case "text_mention":
			var user *telegramUser
			if encoded, err := json.Marshal(value["user"]); err == nil {
				_ = json.Unmarshal(encoded, &user)
			}
			if user != nil && user.ID == 0 {
				user = nil
			}
			text := telegramRichInlineString(value["text"])
			if user == nil {
				w.write(text)
				return
			}
			w.entity("text_mention", text, user)
		case "bot_command":
			text := telegramRichInlineString(value["text"])
			if text == "" {
				text, _ = value["bot_command"].(string)
			}
			w.entity("bot_command", text, nil)
		case "url":
			url, _ := value["url"].(string)
			before := w.buf.Len()
			w.inline(value["text"], depth+1)
			shown := strings.TrimSpace(w.buf.String()[before:])
			// 链接文字常是「原文」「来源」这种词，网址本身才是信息；文字已经是网址时不重复。
			if url = strings.TrimSpace(url); url != "" && shown != url && !strings.Contains(shown, url) {
				w.write(" (" + url + ")")
			}
		default:
			w.inline(value["text"], depth+1)
		}
	}
}

func (w *telegramRichTextWriter) entity(kind, text string, user *telegramUser) {
	if text == "" || strings.Contains(text, "\n") {
		w.write(text)
		return
	}
	if w.lineStart {
		w.raw(strings.Join(w.prefix, ""))
		w.lineStart = false
	}
	offset := w.units
	w.raw(text)
	w.entities = append(w.entities, telegramEntity{Type: kind, Offset: offset, Length: w.units - offset, User: user})
}

// telegramRichInlineString 把一段 RichText 取成单行纯文字，按钮、说明这类场合用。
func telegramRichInlineString(raw any) string {
	w := &telegramRichTextWriter{}
	w.inline(raw, 0)
	return strings.Join(strings.Fields(w.buf.String()), " ")
}

func telegramRichList(raw any) []any {
	list, _ := raw.([]any)
	return list
}

func telegramRichMediaLabel(kind string, block map[string]any) string {
	switch kind {
	case "photo":
		return mediaTagImage
	case "video":
		return mediaTagVideo
	case "animation":
		return mediaTagAnimation
	case "audio":
		if audio, ok := block["audio"].(map[string]any); ok {
			title, _ := audio["title"].(string)
			if title = strings.TrimSpace(title); title != "" {
				return mediaAudioTag(title)
			}
		}
		return mediaTagAudio
	case "voice_note":
		return mediaTagVoice
	case "document":
		if document, ok := block["document"].(map[string]any); ok {
			name, _ := document["file_name"].(string)
			if name = strings.TrimSpace(name); name != "" {
				return mediaFileTag(name)
			}
		}
		return mediaTagFile
	default:
		return "[地图]"
	}
}
