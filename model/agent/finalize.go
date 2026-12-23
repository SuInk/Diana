// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/SuInk/diana/internal/secretmask"
	"github.com/SuInk/diana/model/llm"
)

// finalizeToolName 是模型说话的唯一出口。一步里只有 send 时这几条就是本轮的
// 回复，本轮结束；和别的工具同一步发来时不发，模型看过工具结果再 send。一轮只在
// 做完以后说一次，不再有中途发言（见 docs/reply-send.md）。silent=true、正文
// 留空就是这一轮不说话。
//
// 以前说话分成 say（中途一句）和 agent_finalize（收尾，带 silent/silent_reason）。
// 10-27 用 gpt-6.1-sol 回放 36 条生产首步：把收尾改成「纯文本即结束、只有静默才调
// agent_finalize」时静默从 3 翻到 6——提示词把「静默」单独摆出来，模型一调收尾工具
// 就倾向于选它；合成一个 send、空正文即静默后是 2 对 1，工具调用 11 对 14。
//
// 合并时一并删掉了 silent/silent_reason，「不说话」只剩留空 text 这一步。上线后
// 模型自选静默从 0.9% 涨到 8%～10%，几乎全是主动接话；把 silent 和一句理由加回来，
// 回放里同一批线上静默样本从 16～19/21 降到 10/23，正常回复的样本没有一条转成静默。
// 当时续接历史还把上一轮的回复记成普通发言，11-07 起改回 send 调用，见 transcriptAfter。
const finalizeToolName = "send"

// legacyFinalizeToolName 是改名前的收尾工具，只用来认出老历史和文本里的信封。
const legacyFinalizeToolName = "agent_finalize"

// legacyInterimToolName 是并进 send 之前的中途发言工具，只用来认出老历史里的调用。
//
// 11-07 试过把它拆回来（send 去掉 continue、say 常驻）：线上原本有回复的闲聊静默从
// 9/84 涨到 25/84，「在画了」空口承诺也回来了。11-20 起把中途发言整个去掉。
const legacyInterimToolName = "say"

// FinalizeToolName 供调用方引用：CoreTools 只填它，就是「除收尾外全部按需加载」。
const FinalizeToolName = finalizeToolName

// historyReplyResult 是历史发言调用的工具结果，和续接记录里真实 send 的结果一致。
const historyReplyResult = "已发送"

// executeMidTurnSend 执行一次中途 send（同一步伴随其他工具，或在 codemode 脚本内调用）。
// 仅当 Config.MidTurnSend 非空时启用；单独只调 send 仍走终结收尾路径。
func (r *Runner) executeMidTurnSend(ctx context.Context, args map[string]any, sentCount *int) (record Step, ok bool) {
	started := time.Now()
	record = Step{Tool: finalizeToolName, Input: args}
	defer func() { record.DurationMS = time.Since(started).Milliseconds() }()
	reject := func(reason string) (Step, bool) {
		record.Error = secretmask.Text(reason)
		record.Skipped = true
		return record, false
	}
	if r == nil || r.cfg.MidTurnSend == nil {
		return reject("这次 send 没有发出：同一步还有其他工具。看过结果后再 send。")
	}
	if silent, _ := args["silent"].(bool); silent {
		return reject("这次中途 send 设为 silent=true，未发送。")
	}
	action := finalizeAction([]llm.ToolCall{{Name: finalizeToolName, Arguments: args}}, "")
	fields := r.finalizeFieldValues(action)
	if fields["rich"] != "" {
		return reject("这次没有发出。请在其他工具完成后单独调用 send(rich=...)。")
	}
	files := r.finalizeFileValues(action)
	text := strings.TrimSpace(action.Content)
	if r.cfg.PlainTextReplyMode && strings.ContainsAny(text, "<{") {
		defs := r.ToolDefinitions()
		if ContainsToolMarkup(text, defs) {
			text = stripProgressCalls(text, defs)
			if text == "" || ContainsToolMarkup(text, defs) {
				return reject("中途消息含有工具调用，未发送。")
			}
		}
	}
	if text == "" && !r.deliversFinalizeField(fields) && len(files) == 0 {
		return reject("这次中途 send 正文和可投递字段都为空，未发送。")
	}
	var sent []string
	ack, err := r.cfg.MidTurnSend(ctx, MidTurnSendInput{
		ReportSentText: func(chunk string) {
			if text := strings.TrimSpace(chunk); text != "" {
				sent = append(sent, text)
			}
		},
		Text:           text,
		FinalizeFields: fields,
		FinalizeFiles:  files,
	})
	if err != nil {
		return reject("中途 send 失败：" + err.Error())
	}
	if sentCount != nil {
		*sentCount++
	}
	if strings.TrimSpace(ack) == "" {
		ack = historyReplyResult
	}
	record.Output = ack
	record.SentText = secretmask.Text(strings.Join(sent, "\n"))
	return record, true
}

// HistoryReplyMessages 把机器人以前发出去的一句话写成 send 调用加「已发送」结果，
// 供调用方拼历史用；id 在同一份请求里要唯一且逐轮稳定。为什么不写成 assistant
// 纯文本见 llm.HistoryReplyCallIDPrefix。
func HistoryReplyMessages(id, text string) []llm.Message {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil
	}
	var parts []string
	for _, part := range strings.Split(text, "<diana-message/>") {
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			parts = append(parts, trimmed)
		}
	}
	if len(parts) == 0 {
		return nil
	}
	callID := llm.HistoryReplyCallIDPrefix + id
	return []llm.Message{
		{Role: llm.RoleAssistant, ToolCalls: []llm.ToolCall{{ID: callID, Name: finalizeToolName, Arguments: map[string]any{"messages": parts}}}},
		{Role: llm.RoleTool, ToolCallID: callID, ToolName: finalizeToolName, Content: historyReplyResult},
	}
}

// plainTextNotSentPrompt 是 Config.PlainTextNotSent 退回纯文本时接在后面的话。11-07
// 回放那条「在画了」的生产请求：退回这句后 12/12 真去调了 image；14 条闲聊里退回后
// 20/24 改用 send 发出。
const plainTextNotSentPrompt = "这段普通文本没有发出去，对方什么也没看到。只有 send 会把话发给对方；要用工具就直接调用（按需工具用 tools_execute）。"

// plainTextActionPrompt 是没开 PlainTextNotSent 的调用方（子任务、JSON 动作协议）收到
// 空文本或整段括号动作时退回的话（#1189 只写了「[搜索 WePlay 2026 参展商名单]」）。
const plainTextActionPrompt = "这段普通文本没有执行任何操作。要做的事直接调用工具；做完用 send 发出答复，不支持原生工具调用时用 tool 或 final JSON。不要重复已经成功执行的操作。"

// plainTextNotSentReason 是退回后仍写空的纯文本、按静默结束时记下的原因。
const plainTextNotSentReason = "退回一次后仍只写了普通文本，没有调用 send，没有发出"

// errEmptyFinalize 标记协议修复重试耗尽后，模型收尾时仍未给出任何正文的失败。
// 上层按运行失败处理：事件中心记 failed，不再发送「没有生成有效回复」类兜底文案。
var errEmptyFinalize = errors.New("empty_finalize: 模型收尾时未提供任何正文")

// sendTargetKeys 是 send 指向别的会话的参数。带了其中任一个，这次 send 就不是本轮的
// 回复：它像普通工具一样执行（交给 Config.SendTargetTool），结果回给模型，本轮接着走。
var sendTargetKeys = []string{"group_id", "user_id", "profile_id"}

// sendCallTargeted 报告一次 send 是否发往别的会话。
func sendCallTargeted(args map[string]any) bool {
	for _, key := range sendTargetKeys {
		switch value := args[key].(type) {
		case string:
			if strings.TrimSpace(value) != "" {
				return true
			}
		case nil:
		default:
			if strings.TrimSpace(fmt.Sprint(value)) != "" {
				return true
			}
		}
	}
	return false
}

// isReplySend 报告这次调用是不是对当前会话说话的 send（本轮回复或中途发言）。
func isReplySend(call llm.ToolCall) bool {
	return call.Name == finalizeToolName && !sendCallTargeted(call.Arguments)
}

// findFinalizeCall 在一轮里挑出收尾调用。供应商可能把它和别的调用一起发回来，
// 位置不保证在最前；只看第一个就会漏掉整轮正文，退到后面的兜底文案上。
func findFinalizeCall(calls []llm.ToolCall) (llm.ToolCall, bool) {
	for _, call := range calls {
		if isReplySend(call) {
			return call, true
		}
	}
	return llm.ToolCall{}, false
}

// onlySendCalls 报告这一步是不是只调了 send：是就收尾；和别的工具同一步的 send 不发。
func onlySendCalls(calls []llm.ToolCall) bool {
	for _, call := range calls {
		if !isReplySend(call) {
			return false
		}
	}
	return len(calls) > 0
}

// SendMessages 取出一次 send 调用要发出的消息数组；优先读 messages 数组，老历史或
// 兼容调用里的 text / content 字符串也认。
func SendMessages(call llm.ToolCall) []string {
	if silent, _ := call.Arguments["silent"].(bool); silent {
		return nil
	}
	if raw, ok := call.Arguments["messages"]; ok {
		if parts := stringSliceArgument(raw); len(parts) > 0 {
			return parts
		}
	}
	for _, key := range []string{"text", "content"} {
		if text, ok := call.Arguments[key].(string); ok && strings.TrimSpace(text) != "" {
			return []string{strings.TrimSpace(text)}
		}
	}
	return nil
}

func stringSliceArgument(raw any) []string {
	switch typed := raw.(type) {
	case []string:
		var out []string
		for _, item := range typed {
			if trimmed := strings.TrimSpace(item); trimmed != "" {
				out = append(out, trimmed)
			}
		}
		return out
	case []any:
		var out []string
		for _, item := range typed {
			if text, ok := item.(string); ok {
				if trimmed := strings.TrimSpace(text); trimmed != "" {
					out = append(out, trimmed)
				}
			}
		}
		return out
	default:
		return nil
	}
}

// sendText 取出一次 send 调用的正文；多条消息用 <diana-message/> 连接。
func sendText(call llm.ToolCall) string {
	return strings.Join(SendMessages(call), "<diana-message/>")
}

// finalizeToolDefinition 构造本轮的 send 工具。messages 必填：每个元素直接对应一条
// 气泡，由模型自己决定是否分条，发送层不再按换行或标点猜分条；部分供应商在调用工具的
// 同一轮里不会输出普通文本，正文若允许留在信封之外，就会出现完全为空的收尾（见
// errEmptyFinalize）。Runner 解码时仍接受写在调用之外的正文以及旧 text/content 字段作为兼容。
//
// 参数说明里压成短句的几条都是事故规则：「勿写成 JSON」防整个信封被当正文发出（见
// finalizeEnvelopeFromText）；「工具调用旁的正文不会发出」防模型以为已说过而吞掉回复
// （#912）；「拒绝要说出来」防把拒答伪装成不说话（8c693bbd）。
func finalizeToolDefinition(imagePending bool, extra ...FinalizeField) llm.ToolDefinition {
	properties := map[string]any{
		"messages":      toolStringArrayParam("要发出的消息数组：每个元素原样发成一条独立气泡，元素内换行保留在同一条里（不自动拆条）；只发一条就放 1 个元素，静默时留空数组 []。按会话要求附链接，勿写 JSON，拒绝要说出来"),
		"silent":        toolBoolParam("true 则本轮不发消息、messages 留空数组 []。仅无话可说、已道别或当前消息不是对你说的时用，拒绝要说出来"),
		"silent_reason": toolStringParam("不回复的原因，只进日志"),
	}
	required := []string{"messages"}
	// Runtime guards enforce conditional requirements without mutating schemas.
	properties["task_state"] = toolEnumParam("图片任务 queued 后必须填 pending", imageTaskPendingState)
	for _, field := range extra {
		if _, builtin := finalizeBuiltinFields[field.Name]; builtin || field.Name == "" {
			continue
		}
		properties[field.Name] = toolEnumParam(field.Description, field.Enum...)
	}
	return llm.ToolDefinition{
		Name:        finalizeToolName,
		Description: "发消息给对方。不带目标参数时这就是本轮回复，发完本轮结束、只发这一次；按气泡把内容放进 messages 数组（每项一条消息，项内换行不拆），一次写全、勿只发开场一句。要查、要做的先调工具再 send；同一步有其他工具时 send 不会发，调用旁的正文不会发出。",
		Parameters:  toolObjectSchema(required, properties),
		// 畸形的收尾是唯一一种必然要花掉一整轮修复的协议错误，值得在解码层约束。
		Strict: true,
	}
}

// finalizeToolDefinitionForConfig 按 Runner 配置构造本轮 send 定义（可选带 files）。
// 在 PlainTextAllowSendTool（极简聊天模式）下关闭 Strict 并去掉 silent/silent_reason/task_state，
// 避免 OpenAI Responses 严格模式强迫模型每次填满 null/false/[] 空字段，同时明确普通最终回复直接
// 输出纯文本、不要用 send 重复发正文。
func finalizeToolDefinitionForConfig(cfg Config, imagePending bool) llm.ToolDefinition {
	def := finalizeToolDefinition(imagePending, cfg.FinalizeFields...)
	if cfg.PlainTextAllowSendTool {
		def.Strict = false
		props, _ := def.Parameters["properties"].(map[string]any)
		if props != nil {
			delete(props, "silent")
			delete(props, "silent_reason")
			delete(props, "task_state")
			props["messages"] = toolStringArrayParam("调工具时中途发的消息（可多条）；只发表情包或表情回应时省略。")
		}
		delete(def.Parameters, "required")
		if props["rich"] != nil {
			def.Description = "发送最终的 Telegram 详细回答（rich），保留完整排版，避免长文拆条。也可发送进度、文件、表情包或表情回应。"
		} else if cfg.MidTurnSend != nil {
			def.Description = "可选：只用于调工具时的中途消息、表情包、表情回应或文件。普通的最终回复直接输出纯文本。"
		} else {
			def.Description = "可选：只用于表情包、表情回应或文件。普通的最终回复直接输出纯文本。"
		}
	}
	if !cfg.FinalizeFilesEnabled {
		return def
	}
	props, _ := def.Parameters["properties"].(map[string]any)
	if props == nil {
		return def
	}
	def.Description += "已知工作区成品路径且只要原样发送时，直接用 send(files)；几百行的代码、文章、配置用 files 的 content 打包成文件，不塞进 messages。发送前自动检查文件、权限、大小和类型，无需先运行命令确认。"
	props["files"] = map[string]any{
		"type":        "array",
		"description": "按工作区路径、聊天消息 ID 或公网直链发送最多 10 个文件或图片，或用 content、paths、draft_id 加 filename 打包成文件，每项单独一条。图片 as=photo，原文件 as=document；相关文件先打包",
		"items": map[string]any{
			"type":                 "object",
			"additionalProperties": false,
			"properties": map[string]any{
				"path":            toolStringParam("工作区相对路径；每项只填 path、message_id、url、content、paths、draft_id 之一"),
				"message_id":      toolStringParam("聊天记录里带图片或文件的消息 ID，直接发出那条里的原件"),
				"url":             toolStringParam("公开的 HTTP(S) 图片或文件直链，下载后直接发出，不用先存工作区"),
				"headers":         DownloadHeadersParam(),
				"media_index":     map[string]any{"type": "integer", "minimum": 1, "maximum": 64, "description": "仅与 message_id 同用，第几个图片或文件，从 1 起，只有一个可省略"},
				"as":              toolEnumParam("auto（默认）/photo/document；markdown 把 message_id 指的聊天文本附件转成 .md", "auto", "photo", "document", "markdown"),
				"content":         toolStringParam("完整文件内容（UTF-8 文本），打包成 filename 发出"),
				"paths":           toolStringArrayParam("几个工作区文本文件按顺序接成一个，以 filename 发出"),
				"draft_id":        toolStringParam("本轮工具返回的正文版本，替代 content"),
				"filename":        toolStringParam("content、paths、draft_id 必填：带扩展名、不含目录的文件名，如 main.go；文章和长文本默认 .md"),
				"preview":         toolBoolParam("先发一张渲染预览图（SVG、Mermaid、Markdown、HTML、代码），不填按设置；草稿默认不附"),
				"from_group_id":   toolStringParam("仅主人：附件来源（不是发送目标）。message_id 在别的群时填那个群，照抄检索结果"),
				"from_profile_id": toolStringParam("仅主人：附件来源（不是发送目标）。message_id 在名下另一台机器人那边时填它的机器人 ID"),
				"from_user_id":    toolStringParam("仅主人：附件来源（不是发送目标）。message_id 在某人的私聊里时填那个账号"),
			},
		},
	}
	return def
}

// finalizeBuiltinFields 是信封自带的字段；调用方追加的字段不能和它们重名。text、content、
// silent、silent_reason 是改名前或兼容字段，老历史和文本信封里还会出现。
var finalizeBuiltinFields = map[string]struct{}{"messages": {}, "text": {}, "content": {}, "task_state": {}, "silent": {}, "silent_reason": {}, "claims": {}, "files": {}}

// FinalizeFilesFromInput 读出一次 send 调用里的 files 列表，供发往别的会话的投递工具用。
func FinalizeFilesFromInput(input map[string]any) []FinalizeFile {
	return parseFinalizeFiles(input["files"])
}

func parseFinalizeFiles(raw any) []FinalizeFile {
	items, ok := raw.([]any)
	if !ok || len(items) == 0 {
		return nil
	}
	var out []FinalizeFile
	for _, item := range items {
		switch typed := item.(type) {
		case string:
			if path := strings.TrimSpace(typed); isHTTPLink(path) {
				out = append(out, FinalizeFile{URL: path})
			} else if path != "" {
				out = append(out, FinalizeFile{Path: path})
			}
		case map[string]any:
			path, _ := typed["path"].(string)
			path = strings.TrimSpace(path)
			link, _ := typed["url"].(string)
			link = strings.TrimSpace(link)
			// 直链填进 path 的按 url 取，不当成工作区里不存在的文件。
			if link == "" && isHTTPLink(path) {
				path, link = "", path
			}
			var messageID string
			switch id := typed["message_id"].(type) {
			case string:
				messageID = strings.TrimSpace(id)
			case float64:
				messageID = strconv.FormatInt(int64(id), 10)
			}
			if path != "" {
				messageID = ""
			}
			content, _ := typed["content"].(string)
			draftID, _ := typed["draft_id"].(string)
			filename, _ := typed["filename"].(string)
			var paths []string
			if list, ok := typed["paths"].([]any); ok {
				for _, entry := range list {
					if text, ok := entry.(string); ok && strings.TrimSpace(text) != "" {
						paths = append(paths, strings.TrimSpace(text))
					}
				}
			}
			var preview *bool
			if flag, ok := typed["preview"].(bool); ok {
				preview = &flag
			}
			fromGroup, _ := typed["from_group_id"].(string)
			fromProfile, _ := typed["from_profile_id"].(string)
			fromUser, _ := typed["from_user_id"].(string)
			file := FinalizeFile{Path: path, MessageID: messageID, URL: link, Content: content, Paths: paths, DraftID: strings.TrimSpace(draftID), Filename: strings.TrimSpace(filename), Preview: preview,
				FromGroupID: strings.TrimSpace(fromGroup), FromProfileID: strings.TrimSpace(fromProfile), FromUserID: strings.TrimSpace(fromUser)}
			if !file.HasSource() {
				continue
			}
			if link != "" {
				file.Headers = DownloadHeadersFromInput(typed["headers"])
			}
			as, _ := typed["as"].(string)
			as = strings.ToLower(strings.TrimSpace(as))
			if as != "photo" && as != "document" && as != "auto" && as != "markdown" {
				as = ""
			}
			index := 0
			if messageID != "" {
				switch n := typed["media_index"].(type) {
				case float64:
					index = int(n)
				case int:
					index = n
				}
				if index < 1 {
					index = 0
				}
			}
			file.MediaIndex, file.As = index, as
			out = append(out, file)
		}
	}
	return out
}

// rich 是可选的另一种正文。只接受调用方声明过的字段，正文照常经过查询检查和收尾审核。
func (r *Runner) finalSendAction(calls []llm.ToolCall, text string) (llmAction, error) {
	action := finalizeAction(calls, text)
	body := action.Fields["rich"]
	if body == "" || !slices.ContainsFunc(r.cfg.FinalizeFields, func(field FinalizeField) bool { return field.Name == "rich" }) {
		return action, nil
	}
	if len(calls) != 1 || len(SendMessages(calls[0])) > 0 {
		return llmAction{}, errors.New("这次没有发出。请只调用一次 send，rich 与 messages 只填一个。")
	}
	for _, field := range r.cfg.FinalizeFields {
		if field.Name == "rich" && field.MaxRunes > 0 {
			if size := utf8.RuneCountInString(body); size > field.MaxRunes {
				return llmAction{}, fmt.Errorf("这次没有发出：rich 有 %d 字，超过单条 %d 字上限。删减后重新调用一次 send。", size, field.MaxRunes)
			}
		}
	}
	action.Content, action.Silent, action.emptySend = body, false, false
	return action, nil
}

// finalizeAction 把一步里的 send 调用合成内部的 final 动作：messages 里的每个元素以及
// 同一步多次 send 各成一条消息，附加字段取第一次填写的值。正文为空且不是图片任务时就是这一轮不说话：silent=true
// 是正路；只留空 messages/text 没填 silent 的记为 emptySend，主循环会先让模型补正文或表态一次。调用里根本没有
// messages/text 键时用调用之外的文本——供应商在同一轮里既输出正文又调用工具时就是这个形态。
func finalizeAction(calls []llm.ToolCall, text string) llmAction {
	action := llmAction{Action: "final"}
	silentHint, textGiven := false, false
	var parts []string
	for _, call := range calls {
		if bodies := SendMessages(call); len(bodies) > 0 {
			parts = append(parts, bodies...)
		}
		if _, ok := call.Arguments["messages"]; ok {
			textGiven = true
		} else if _, ok := call.Arguments["text"].(string); ok {
			textGiven = true
		}
		if silent, _ := call.Arguments["silent"].(bool); silent {
			silentHint = true
			if action.SilentReason == "" {
				action.SilentReason, _ = call.Arguments["silent_reason"].(string)
				action.SilentReason = strings.TrimSpace(action.SilentReason)
			}
			// 显式静默优先于残留正文、表情包和 task_state，不让畸形参数触发发送。
			continue
		}
		if reason, _ := call.Arguments["silent_reason"].(string); action.SilentReason == "" {
			action.SilentReason = strings.TrimSpace(reason)
		}
		if files := parseFinalizeFiles(call.Arguments["files"]); len(files) > 0 {
			action.Files = append(action.Files, files...)
		}
		for key, value := range call.Arguments {
			value, isString := value.(string)
			value = strings.TrimSpace(value)
			if !isString || value == "" {
				continue
			}
			if key == "task_state" {
				if action.TaskState == "" {
					action.TaskState = value
				}
				continue
			}
			if _, builtin := finalizeBuiltinFields[key]; builtin {
				continue
			}
			if action.Fields == nil {
				action.Fields = map[string]string{}
			}
			if _, set := action.Fields[key]; !set {
				action.Fields[key] = value
			}
		}
	}
	action.Content = strings.Join(parts, "<diana-message/>")
	// 老协议的 silent=true 不捡信封之外的正文：模型同一轮里随手写的思考不是回复。
	// send 明确填了 text（哪怕是空串）也不捡：空 text 就是这一轮不说话，协议里也
	// 告诉了模型调用旁边的正文不会发出，捡回来会把它随手写的判断发进群里。
	if action.Content == "" && !silentHint && !textGiven {
		action.Content = strings.TrimSpace(text)
	}
	action.Silent = action.Content == "" && action.TaskState == ""
	action.emptySend = action.Silent && !silentHint
	return action
}

// ToolDefinitions 返回这一轮规划步发给模型的工具声明，供调用方估算工具定义占用的输入预算。
// Run 开始前按需目录还没建，这时照 Run 开始时的状态临时建一份，免得把按需工具也算成
// 常驻定义、高估预算。
func (r *Runner) ToolDefinitions() []llm.ToolDefinition {
	if r.loader == nil {
		probe := *r
		probe.loader = newDeferredToolLoader(r.registry, r.cfg.CoreTools, r.cfg.SharedTools, r.cfg.FeaturedTools)
		return probe.turnDefinitions(false)
	}
	return r.turnDefinitions(false)
}

// turnDefinitions is independent of loaded tools, claim IDs, sources and image state.
func (r *Runner) turnDefinitions(imagePending bool) []llm.ToolDefinition {
	definitions := r.buildTurnDefinitions(imagePending)
	rememberParameterNames(definitions)
	return definitions
}

func (r *Runner) buildTurnDefinitions(imagePending bool) []llm.ToolDefinition {
	definitions := r.registry.Definitions()
	if len(definitions) == 0 {
		return nil
	}
	definitions = r.loader.filter(definitions)
	if r.cfg.PlainTextReplyMode && !r.cfg.PlainTextAllowSendTool {
		return definitions
	}
	// send 由 Runner 解释，注册表同名项不能再给模型第二份相冲突的定义。
	definitions = slices.DeleteFunc(definitions, func(def llm.ToolDefinition) bool { return def.Name == finalizeToolName })
	return append(definitions, r.sendToolDefinition(imagePending))
}

// SendTargetTool 是 send 带 group_id / user_id / profile_id 时实际执行的工具（见
// Config.SendTargetTool）。它不进工具目录；SendTargetParams 的参数并进 send 的定义，
// 必须对所有发言者一样，免得 send 的定义按人分叉、打断前缀缓存。
type SendTargetTool interface {
	Tool
	SendTargetParams() map[string]any
}

// sendToolDefinition 是本轮给模型的 send 定义：登记了跨会话投递工具时带上它的目标参数。
func (r *Runner) sendToolDefinition(imagePending bool) llm.ToolDefinition {
	def := finalizeToolDefinitionForConfig(r.cfg, imagePending)
	name := strings.TrimSpace(r.cfg.SendTargetTool)
	if name == "" || r.registry == nil {
		return def
	}
	tool, ok := r.registry.Get(name)
	if !ok {
		return def
	}
	target, ok := tool.(SendTargetTool)
	if !ok {
		return def
	}
	props, _ := def.Parameters["properties"].(map[string]any)
	if props == nil {
		return def
	}
	for key, schema := range target.SendTargetParams() {
		if _, exists := props[key]; !exists {
			props[key] = schema
		}
	}
	def.Description += "带 group_id、user_id 或 profile_id 时发到那个会话，不算本轮回复：发完看结果，再在当前会话回一句。"
	return def
}

// finalizeEnvelopeFromText 把「正文位置上的收尾信封」当成收尾动作。
//
// 模型偶尔不走 function calling，而是直接把 {"content":...,"silent":false,...}
// 当普通文本输出。原来这段文本既不含 "action" 也不含 "tool"，looksLikeAgentAction
// 认不出来，于是整个信封被当作正文发给了用户——线上真出过：一条 QQ 消息显示成
// `{"content":"主人是然然最亲近的人呀。` 加半截 JSON。
//
// 判据要收紧到只认这一种形状：必须是 JSON 对象、必须有字符串 content，且除
// content 外的键全都属于信封字段（自带的、调用方声明的，或已经撤掉但模型还会照
// 历史写出来的）。多一个陌生键就不认，免得把用户要求输出的 JSON 当成信封吞掉正文。
// 线上 10-24 漏出去的那条带着 render、sticker、sticker_order，只认自带字段时正好漏掉。
func finalizeEnvelopeFromText(text string, declared ...FinalizeField) (llmAction, bool) {
	candidate := strings.TrimSpace(extractJSON(text))
	if !strings.HasPrefix(candidate, "{") {
		return llmAction{}, false
	}
	var fields map[string]json.RawMessage
	if err := decoderFromString(candidate).Decode(&fields); err != nil {
		return llmAction{}, false
	}
	hasBody := false
	if raw, ok := fields["messages"]; ok {
		var list []string
		if err := json.Unmarshal(raw, &list); err != nil {
			return llmAction{}, false
		}
		hasBody = true
	} else {
		raw, ok := fields["text"]
		if !ok {
			raw, ok = fields["content"]
		}
		if !ok {
			return llmAction{}, false
		}
		var content string
		if err := json.Unmarshal(raw, &content); err != nil {
			return llmAction{}, false
		}
		hasBody = true
	}
	if !hasBody {
		return llmAction{}, false
	}
	extras := 0
	for key := range fields {
		if !finalizeEnvelopeKey(key, declared) {
			return llmAction{}, false
		}
		if key != "content" && key != "text" && key != "messages" {
			extras++
		}
	}
	if extras == 0 {
		// 只有正文一个键时无从判断是信封还是用户要的 JSON，交给原路径。
		return llmAction{}, false
	}
	arguments := map[string]any{}
	if err := decoderFromString(candidate).Decode(&arguments); err != nil {
		return llmAction{}, false
	}
	return finalizeAction([]llm.ToolCall{{Name: finalizeToolName, Arguments: arguments}}, ""), true
}

// FinalizeEnvelopeFromText 供出站兜底用：text 整段是收尾信封时返回信封里的正文和
// 是否静默。判据同 finalizeEnvelopeFromText，但要求整段就是 JSON：出站经过的是所有
// 回复，正文里引了一段信封形状的 JSON 时不能把前后的话吞掉。
func FinalizeEnvelopeFromText(text string, declared ...FinalizeField) (content string, silent bool, ok bool) {
	trimmed := strings.TrimSpace(text)
	if !strings.HasPrefix(trimmed, "{") || !strings.HasSuffix(trimmed, "}") {
		return "", false, false
	}
	action, ok := finalizeEnvelopeFromText(trimmed, declared...)
	if !ok {
		return "", false, false
	}
	return action.Content, action.Silent, true
}

// finalizeRetiredFields 是撤掉的收尾字段：render 不再提供，但旧历史里的信封还带着它。
var finalizeRetiredFields = map[string]struct{}{"render": {}}

func finalizeEnvelopeKey(key string, declared []FinalizeField) bool {
	if _, ok := finalizeBuiltinFields[key]; ok {
		return true
	}
	if _, ok := finalizeRetiredFields[key]; ok {
		return true
	}
	for _, field := range declared {
		if field.Name == key {
			return true
		}
	}
	return false
}

// SilentDirectiveFromText 认出模型把 send 的静默参数当正文写出来的形状，例如
// 「silent=true，这是在问 Mio 不是我（」。swe-2 在多机器人群里偶尔不调 send，直接
// 用纯文本写出 silent=true 和理由，原路径把它当最终回复发到了群里。整段以
// silent=true（或 silent: true）开头、后面紧跟标点或结束时按静默处理，其后的文字
// 作为理由，只进日志。true 后面（可隔空格）直接接文字的不算：那更像是在正文里讲这个参数。
func SilentDirectiveFromText(text string) (reason string, ok bool) {
	rest := strings.TrimSpace(text)
	if len(rest) < len("silent") || !strings.EqualFold(rest[:len("silent")], "silent") {
		return "", false
	}
	rest = strings.TrimLeft(rest[len("silent"):], " \t")
	switch {
	case strings.HasPrefix(rest, "="), strings.HasPrefix(rest, ":"):
		rest = rest[1:]
	case strings.HasPrefix(rest, "："):
		rest = rest[len("："):]
	default:
		return "", false
	}
	rest = strings.TrimLeft(rest, " \t")
	if len(rest) < len("true") || !strings.EqualFold(rest[:len("true")], "true") {
		return "", false
	}
	rest = strings.TrimLeft(rest[len("true"):], " \t")
	if rest == "" {
		return "", true
	}
	r, size := utf8.DecodeRuneInString(rest)
	if !strings.ContainsRune(silentDirectiveSeparators, r) {
		return "", false
	}
	return strings.TrimSpace(rest[size:]), true
}

const silentDirectiveSeparators = "，,。.：:；;、\n\r|-—（("

// plainTextFieldAction 认直出正文里写成标签的 send 字段：整条回复被 <rich>…</rich> 这类
// 标签包住、标签名是本次声明过的字段时，按 send(字段=内容) 处理。2026-12-22 Telegram 上
// 模型把长回复写成「<rich>…</rich>」直接输出，按普通正文走了换行分条，开闭标签各落在
// 首尾两条气泡里原样发出。按声明的字段名认，不按某个标签名补，字段增减不用再改这里。
func (r *Runner) plainTextFieldAction(text string) (llmAction, bool) {
	trimmed := strings.TrimSpace(text)
	if !strings.HasPrefix(trimmed, "<") {
		return llmAction{}, false
	}
	for _, field := range r.cfg.FinalizeFields {
		// sticker、react 是聊天允许的内联表达，正文里的标签由 assistant 的表达清理消费。
		if field.Name == "sticker" || field.Name == "react" {
			continue
		}
		open, closing := "<"+field.Name+">", "</"+field.Name+">"
		if len(trimmed) < len(open)+len(closing) || !strings.EqualFold(trimmed[:len(open)], open) || !strings.EqualFold(trimmed[len(trimmed)-len(closing):], closing) {
			continue
		}
		body := strings.TrimSpace(trimmed[len(open) : len(trimmed)-len(closing)])
		if body == "" || strings.Contains(strings.ToLower(body), strings.ToLower(open)) {
			continue
		}
		action, err := r.finalSendAction([]llm.ToolCall{{Name: finalizeToolName, Arguments: map[string]any{field.Name: body}}}, "")
		if err != nil || action.Fields[field.Name] == "" {
			continue
		}
		return action, true
	}
	return llmAction{}, false
}
