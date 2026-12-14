// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/SuInk/diana/model/llm"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/SuInk/diana/internal/codemode"
	"github.com/SuInk/diana/internal/secretmask"
)

const CodeModeToolName = "codemode"
const codeModeToolName = CodeModeToolName

// codeModeChildResultBytes bounds one child result handed to a script. Scripts get
// the full masked result, not the model-facing truncation: that cut lands mid-JSON
// and appends a note, so the script received a string instead of an object
// (production llm_usage: 163K chars cut to 20K, Object.keys returned character
// indices and blew the 32 KiB output cap). Headroom stays under the 1 MiB frame.
const codeModeChildResultBytes = 512 * 1024

// codeModeChildOutputBudget 是脚本里子调用的分页上限（字），替代给模型的
// ToolOutputMaxChars。照 Pi：嵌套调用拿工具的完整结构化结果，不受单次结果上限，
// 由脚本自己筛字段、数条数后再输出；以前子调用也按 2 万字分页，chat_history 一页
// 只装 50 条，脚本按天读一周时每天只拿到零点后几分钟。按每字最多 4 字节折算，再给
// 工具在正文外拼的说明和元数据留两成，保证分页后仍在 codeModeChildResultBytes 以内。
const codeModeChildOutputBudget = codeModeChildResultBytes / 5

// CodeModeParallelTool 标记无状态、纯只读的工具允许在 codemode 脚本内（如 Promise.all）并发执行。
type CodeModeParallelTool interface {
	CodeModeParallel() bool
}

type codeModeChildContextKey struct{}

func isCodeModeChild(ctx context.Context) bool {
	v, _ := ctx.Value(codeModeChildContextKey{}).(bool)
	return v
}

type codeModeTool struct {
	runtime codemode.Runtime
}

type codeModeReadSnapshot struct {
	output  string
	created time.Time
}

func (r *Runner) rememberCodeModeRead(key string, action llmAction, output string) {
	if action.Tool != browserRenderToolName {
		return
	}
	pages := browserRenderPages(output)
	if len(pages) == 0 || len(pages) != len(browserRenderURLs(action.Input)) {
		return
	}
	for _, page := range pages {
		if page.SourceStage != "page_read" || page.Title == "" || page.Text == "" {
			return
		}
	}
	if r.codeModeReads == nil {
		r.codeModeReads = map[string]codeModeReadSnapshot{}
	}
	bytes := len(output)
	for name, entry := range r.codeModeReads {
		if time.Since(entry.created) > 2*time.Minute {
			delete(r.codeModeReads, name)
			continue
		}
		if name != key {
			bytes += len(entry.output)
		}
	}
	if bytes > 512*1024 || len(r.codeModeReads) >= 32 {
		return
	}
	r.codeModeReads[key] = codeModeReadSnapshot{output: output, created: time.Now()}
}

func newCodeModeTool() (*codeModeTool, error) {
	runtime, err := codemode.Prepare()
	if err != nil {
		return nil, err
	}
	return &codeModeTool{runtime: runtime}, nil
}

func (*codeModeTool) Name() string { return codeModeToolName }
func (*codeModeTool) Description() string {
	return "异步 JS 编排：多步、循环或筛选大结果时用；单次直接调原工具。await tools.<名>({参数}) 照签名填参；返回已解析 JSON（带 => 直取字段，未标先 return Object.keys(r)），只 return 所需字段。store/load 存状态；web_search、chat_history 等只读工具可 Promise.all 并发，读多个网页可用 browser 的 read 和 urls；有 send 时可 await tools.send({messages,reaction,sticker}) 中途先发。无 Node/联网。"
}
func (*codeModeTool) InputSchema() map[string]any {
	return map[string]any{"type": "object", "properties": map[string]any{"code": map[string]any{"type": "string", "description": "异步 JavaScript 函数体；只 return 需要的字段，不要返回整个工具结果。"}, "fresh": map[string]any{"type": "boolean", "description": "跳过本次请求两分钟内成功网页结果的缓存。"}, "max_output_tokens": map[string]any{"type": "integer", "minimum": 1, "description": "结果给你的上限，默认 10000 token；超出时只给首尾"}}, "required": []string{"code"}, "additionalProperties": false}
}

// codeModeFreeformHint 只在按原始文本发时接在描述后面：函数调用形态用 fresh 参数。
const codeModeFreeformHint = "输入就是脚本原文，不加代码块围栏；可选第一行 // @options: {\"max_output_tokens\":10000,\"fresh\":true}：结果默认给 1 万 token，超出只给首尾；fresh 绕过网页缓存。"

// codeModeGrammar 照抄 Pi（packages/codemode/src/source.ts 的 CODEMODE_SOURCE_GRAMMAR）：
// 只约束可选的第一行选项，正文不限。约束不在语法本身，在于模型直接写脚本原文，
// 不必把整段 JS 转义进 JSON 字符串——11-07/08 强制回放里脚本语法错大多是转义、
// 漏括号这类，在 JSON 字符串里写代码时最容易出。
const codeModeGrammar = `start: options_source | plain_source
options_source: OPTIONS_LINE NEWLINE SOURCE
plain_source: SOURCE
OPTIONS_LINE: /[ \t]*\/\/ @options:[^\r\n]*/
NEWLINE: /\r?\n/
SOURCE: /[\s\S]+/`

// FreeformInput 让支持的上游把 codemode 当成原始文本输入的自定义工具：模型写的
// 文本就是 code；第一行可以写 `// @options: {"fresh":true}`。
func (*codeModeTool) FreeformInput() *llm.FreeformTool {
	return &llm.FreeformTool{Field: "code", Grammar: codeModeGrammar, Hint: codeModeFreeformHint}
}
func (*codeModeTool) Run(context.Context, map[string]any) (string, error) {
	return "", errors.New("codemode requires the Runner permission bridge")
}

// CodeModeScriptRequest configures a direct, zero-LLM codemode script run
// (used by the background job tool to execute deterministic long-running tool
// pipelines in the background without spending model turns).
type CodeModeScriptRequest struct {
	Code            string
	MaxCalls        int
	Timeout         time.Duration
	MaxOutputTokens int
	Fresh           bool
	TraceID         string
	Observer        RunObserver
	Hooks           RunHooks
}

// CodeModeScriptResult carries the formatted JSON output and recorded tool
// steps produced by RunCodeModeScript.
type CodeModeScriptResult struct {
	Output string
	Steps  []Step
}

// RunCodeModeScript executes a codemode JS script directly against registry
// without invoking any LLM. MidTurnSend is always disabled so background jobs
// cannot emit chat messages on their own; they return their result to the
// caller for handoff.
func RunCodeModeScript(ctx context.Context, cfg Config, registry *ToolRegistry, req CodeModeScriptRequest) (CodeModeScriptResult, error) {
	code := strings.TrimSpace(req.Code)
	if code == "" {
		return CodeModeScriptResult{}, errors.New("codemode: code is required")
	}
	if registry == nil {
		return CodeModeScriptResult{}, errors.New("codemode: tool registry is required")
	}
	tool, err := newCodeModeTool()
	if err != nil {
		return CodeModeScriptResult{}, err
	}
	cfg = cfg.WithDefaults()
	cfg.MidTurnSend = nil
	maxCalls := req.MaxCalls
	if maxCalls <= 0 {
		maxCalls = 64
	}
	if cfg.MaxSteps < maxCalls {
		cfg.MaxSteps = maxCalls
	}
	timeout := req.Timeout
	if timeout <= 0 {
		timeout = 120 * time.Second
	}
	runner := &Runner{cfg: cfg, registry: registry}
	input := map[string]any{"code": code}
	if req.Fresh {
		input["fresh"] = true
	}
	if req.MaxOutputTokens > 0 {
		input["max_output_tokens"] = req.MaxOutputTokens
	}
	var (
		toolCalls          int
		introspectionCalls int
		loadCalls          int
		midTurnSends       int
		lastSignature      string
		steps              []Step
	)
	hooks := &runHookState{hooks: req.Hooks}
	agentReq := Request{TraceID: req.TraceID, Observer: req.Observer, Hooks: req.Hooks}
	output, err := runner.runCodeModeWithOptions(
		ctx, tool, input, agentReq, hooks, req.TraceID, 1,
		&toolCalls, &introspectionCalls, &loadCalls, &midTurnSends, &lastSignature, &steps,
		maxCalls, timeout,
	)
	return CodeModeScriptResult{Output: output, Steps: steps}, err
}

// runCodeMode keeps child evidence in Steps, not in model tool messages. State
// transitions are serialized; only the existing read-only allowlist may overlap.
func (r *Runner) runCodeMode(ctx context.Context, tool *codeModeTool, input map[string]any, req Request, hooks *runHookState, traceID string, modelTurn int, toolCalls, introspectionCalls, loadCalls, midTurnSends *int, lastSignature *string, steps *[]Step) (string, error) {
	return r.runCodeModeWithOptions(ctx, tool, input, req, hooks, traceID, modelTurn, toolCalls, introspectionCalls, loadCalls, midTurnSends, lastSignature, steps, 32, 120*time.Second)
}

func (r *Runner) runCodeModeWithOptions(ctx context.Context, tool *codeModeTool, input map[string]any, req Request, hooks *runHookState, traceID string, modelTurn int, toolCalls, introspectionCalls, loadCalls, midTurnSends *int, lastSignature *string, steps *[]Step, maxCalls int, timeout time.Duration) (string, error) {
	if err := validateToolInput(tool.InputSchema(), input); err != nil {
		return "", err
	}
	names := r.registry.PresentedNames()
	// 脚本里 ALL_TOOLS 和「tools.X 不存在」的提示用得上签名：和按需目录同一份。
	descriptions := make(map[string]string, len(names)+2)
	parallelTools := []string{WebSearchToolName, browserRenderToolName}
	for _, name := range names {
		if child, ok := r.registry.Get(name); ok {
			descriptions[name] = name + toolSignature(child) + ": " + catalogLineDescription(child)
			if p, ok := child.(CodeModeParallelTool); ok && p.CodeModeParallel() && name != WebSearchToolName && name != browserRenderToolName {
				parallelTools = append(parallelTools, name)
			}
		}
	}
	// 旧名和成员名也能在脚本里调用；指向的工具能并发时，按旧名调也并发。
	aliases := r.registry.CallableAliases()
	for _, alias := range aliases {
		target, _ := r.registry.normalizeFamilyCall(alias, map[string]any{})
		if slices.Contains(parallelTools, target) {
			parallelTools = append(parallelTools, alias)
		}
	}
	if r.loader != nil {
		names = append(names, ToolsLoadToolName)
		descriptions[ToolsLoadToolName] = ToolsLoadToolName + schemaSignature(r.loader.InputSchema()) + ": " + r.loader.Description()
	}
	if r.cfg.MidTurnSend != nil {
		names = append(names, finalizeToolName)
		sendDef := finalizeToolDefinitionForConfig(r.cfg, false)
		// 脚本只能发中途消息，rich 留给最终回复。
		props, _ := sendDef.Parameters["properties"].(map[string]any)
		delete(props, "rich")
		descriptions[finalizeToolName] = finalizeToolName + schemaSignature(sendDef.Parameters) + ": 中途立即发送文字、贴表情或贴纸而不结束脚本或本轮"
	}
	var mu sync.Mutex
	stepsBefore := len(*steps)
	cacheHits := 0
	fresh, _ := input["fresh"].(bool)
	result, err := tool.runtime.Execute(ctx, codemode.Request{Code: input["code"].(string), Store: r.codeModeStore, Tools: names, Aliases: aliases, Descriptions: descriptions, ParallelTools: parallelTools, MaxCalls: maxCalls, Timeout: timeout}, func(callCtx context.Context, name string, raw json.RawMessage) (any, error) {
		mu.Lock()
		action := llmAction{Action: "tool", Tool: name}
		if err := json.Unmarshal(raw, &action.Input); err != nil {
			mu.Unlock()
			return nil, err
		}
		deny := func(err error) (any, error) {
			record := Step{Index: len(*steps) + 1, Tool: name, Input: action.Input, Error: secretmask.Text(err.Error()), Skipped: true}
			*steps = append(*steps, record)
			mu.Unlock()
			hooks.after(callCtx, record)
			return nil, errors.New(record.Error)
		}
		if err := callCtx.Err(); err != nil {
			return deny(err)
		}
		if name == finalizeToolName && r.cfg.MidTurnSend != nil {
			sendStarted := time.Now()
			// 保持在互斥锁外执行网络投递，但先检查上限并在成功后原子加计数。
			if midTurnSends != nil && *midTurnSends >= maxMidTurnSendsPerRun {
				return deny(errors.New("本轮中途发送次数已达上限，请完成剩余工作后在最后一步统一 send 收尾"))
			}
			mu.Unlock()
			var localCount int
			content, sentOK := r.executeMidTurnSend(callCtx, action.Input, &localCount)
			mu.Lock()
			if sentOK && midTurnSends != nil {
				*midTurnSends += localCount
			}
			record := Step{Index: len(*steps) + 1, Tool: finalizeToolName, Input: action.Input, DurationMS: time.Since(sendStarted).Milliseconds()}
			if !sentOK {
				record.Error = secretmask.Text(content)
				record.Skipped = true
				*steps = append(*steps, record)
				mu.Unlock()
				hooks.after(callCtx, record)
				return nil, errors.New(record.Error)
			}
			record.Output = content
			*steps = append(*steps, record)
			mu.Unlock()
			hooks.after(callCtx, record)
			return map[string]any{"ok": true, "message": content}, nil
		}
		if name == codeModeToolName || name == finalizeToolName || name == ToolsExecuteToolName {
			return deny(errors.New("nested dispatch and send are not available inside codemode"))
		}
		var err error
		action, err = r.dispatchAction(action)
		if err != nil {
			return deny(err)
		}
		child, ok := r.registry.Get(action.Tool)
		if !ok && r.loader != nil && action.Tool == ToolsLoadToolName {
			child, ok = r.loader, true
		}
		if !ok {
			return deny(fmt.Errorf("tool %q is not available", action.Tool))
		}
		if _, terminal := child.(TerminalResultTool); terminal {
			return deny(errors.New("terminal tools must run outside codemode"))
		}
		if provider, ok := child.(IsolatedReadTool); ok {
			child = provider.NewReadTool(true)
		} else if _, rich := child.(ToolResultPartsTool); rich && child.Name() != "read" {
			return deny(errors.New("rich-result tools must run outside codemode"))
		}
		if typed, ok := child.(ToolInputSchema); ok {
			action.Input = coerceToolInputArrays(typed.InputSchema(), action.Input)
			if err := validateToolInput(typed.InputSchema(), action.Input); err != nil {
				// 参数错了就把期望的形状一起给脚本，照 pi-codemode 的做法，免得模型再猜一轮。
				return deny(fmt.Errorf("%w；期望 tools.%s%s", err, action.Tool, toolSignature(child)))
			}
		}
		action.Input = resolveSearchRefs(action.Tool, action.Input, *steps)
		if err := r.registry.OperationDisabledError(action.Tool, action.Input); err != nil {
			return deny(err)
		}
		if kind := explicitUserRequestKind(child, action.Input); kind != "" && !ExtensionMutationAuthorized(currentUserRequestText(req), kind, action.Tool, action.Input) {
			code := extensionMutationConfirmationCode(kind, action.Tool, action.Input)
			return deny(errors.New(extensionMutationConfirmationPrompt(kind, action.Tool, code, action.Input)))
		}
		action.Input = minimalToolInput(action.Tool, action.Input)
		signature := toolCallSignature(action.Tool, action.Input)
		cacheKey := signature
		cached, cacheHit := r.codeModeReads[cacheKey]
		cacheHit = cacheHit && !fresh && action.Tool == browserRenderToolName && time.Since(cached.created) <= 2*time.Minute
		if fresh && action.Tool == browserRenderToolName {
			delete(r.codeModeReads, cacheKey)
		}
		if repeatable, ok := child.(RepeatableTool); ok && repeatable.RepeatableCalls() {
			signature = ""
		}
		if signature != "" && signature == *lastSignature && !cacheHit && !(fresh && action.Tool == browserRenderToolName) {
			return deny(errors.New("consecutive duplicate tool call skipped; use its previous result"))
		}
		if isIntrospectionCall(child, action.Input) {
			if *introspectionCalls >= maxIntrospectionCallsPerAgentRun {
				return deny(errors.New("introspection budget exhausted"))
			}
			*introspectionCalls++
		} else if action.Tool == ToolsLoadToolName {
			if *loadCalls >= maxToolLoadCallsPerAgentRun {
				return deny(errors.New("tool search budget exhausted"))
			}
			*loadCalls++
		} else {
			if r.remainingToolCalls(*toolCalls) == 0 {
				return deny(errors.New("tool budget exhausted"))
			}
			*toolCalls++
		}
		*lastSignature = signature
		ordinal := *toolCalls
		read := parallelRead{tool: child, action: action, outputBudget: codeModeChildOutputBudget}
		if cacheHit {
			read.cachedOutput = &cached.output
		}
		mu.Unlock()
		r.runParallelRead(context.WithValue(callCtx, codeModeChildContextKey{}, true), hooks, req.Observer, traceID, modelTurn, ordinal, &read)
		mu.Lock()
		read.record.Index = len(*steps) + 1
		*steps = append(*steps, read.record)
		if read.record.CacheHit {
			cacheHits++
		}
		if read.err == nil && !read.record.CacheHit {
			r.rememberCodeModeRead(cacheKey, action, read.rawOutput)
		}
		mu.Unlock()
		if read.err != nil {
			return nil, errors.New(read.record.Error)
		}
		output := read.rawOutput
		if len(output) > codeModeChildResultBytes {
			return nil, fmt.Errorf("%s returned %d bytes, over the %d-byte script limit; narrow the call with its paging, filter or scope parameters", action.Tool, len(output), codeModeChildResultBytes)
		}
		var value any
		if json.Unmarshal([]byte(output), &value) == nil {
			return value, nil
		}
		return output, nil
	})
	if err != nil {
		return "", err
	}
	if !result.OK {
		// 照 Pi：失败时说清楚出错前哪些工具已经跑过。不说的话模型常整段重写重跑，
		// 已经成功的查询再查一遍，写操作还会重复执行。
		ran := codeModeCallSummary((*steps)[stepsBefore:])
		if result.Error != nil {
			return "", fmt.Errorf("codemode %s: %s；%s", result.Error.Kind, result.Error.Message, ran)
		}
		return "", fmt.Errorf("codemode script failed；%s", ran)
	}
	r.codeModeStore = result.Store
	result.Store = nil
	result.Value = compactCodeModeValue(result.Value)
	output, err := marshalCodeModeJSON(struct {
		codemode.Result
		CacheHits int `json:"cache_hits,omitempty"`
	}{result, cacheHits})
	if err != nil {
		return "", err
	}
	return r.codeModeModelOutput(output, codeModeOutputBudget(input)), nil
}

// compactCodeModeValue drops null object members before the value reaches model
// context. Scripts that return a tool response wholesale otherwise pay for fields
// like attempts:null and providers:null on every turn after.
func compactCodeModeValue(raw json.RawMessage) json.RawMessage {
	if !bytes.Contains(raw, []byte("null")) {
		return raw
	}
	compacted, err := dropJSONNulls(raw)
	if err != nil {
		return raw
	}
	return compacted
}

// dropJSONNulls walks raw values instead of decoding into maps so member order
// stays as the script wrote it. Array nulls are kept: they hold positions.
func dropJSONNulls(raw json.RawMessage) (json.RawMessage, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || (raw[0] != '{' && raw[0] != '[') {
		return raw, nil
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	if _, err := decoder.Token(); err != nil {
		return nil, err
	}
	var out bytes.Buffer
	out.WriteByte(raw[0])
	for count := 0; decoder.More(); {
		var key string
		if raw[0] == '{' {
			token, err := decoder.Token()
			if err != nil {
				return nil, err
			}
			key, _ = token.(string)
		}
		var item json.RawMessage
		if err := decoder.Decode(&item); err != nil {
			return nil, err
		}
		if raw[0] == '{' && string(item) == "null" {
			continue
		}
		item, err := dropJSONNulls(item)
		if err != nil {
			return nil, err
		}
		if count > 0 {
			out.WriteByte(',')
		}
		count++
		if raw[0] == '{' {
			encodedKey, err := marshalCodeModeJSON(key)
			if err != nil {
				return nil, err
			}
			out.WriteString(encodedKey)
			out.WriteByte(':')
		}
		out.Write(item)
	}
	out.WriteByte(raw[len(raw)-1])
	return out.Bytes(), nil
}

// marshalCodeModeJSON keeps <, > and & literal: json.Marshal turns each into a
// six-character \u escape, and page text is full of them.
func marshalCodeModeJSON(value any) (string, error) {
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return "", err
	}
	return strings.TrimSuffix(buffer.String(), "\n"), nil
}

// codeModeCallSummary 列出一段脚本里已经执行过的工具调用和成败，供脚本失败时告诉模型
// 哪些不用再做（照 Pi 的 "Tool calls made before the failure (they are not undone)"）。
func codeModeCallSummary(steps []Step) string {
	if len(steps) == 0 {
		return "出错前没有执行任何工具调用。"
	}
	parts := make([]string, 0, len(steps))
	for _, step := range steps {
		status := "成功"
		switch {
		case step.Skipped:
			status = "未执行"
		case step.Error != "":
			status = "失败"
		}
		parts = append(parts, step.Tool+"（"+status+"）")
	}
	return "出错前已执行的调用（不会撤销，成功的结果不必再查）：" + strings.Join(parts, "、") + "。"
}
