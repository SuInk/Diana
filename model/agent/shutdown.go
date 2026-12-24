// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package agent

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// ErrShutdown 是服务关停（重启、更新、退出）时取消 context 用的原因。
//
// 用户 /stop、超时这类取消要把正在跑的东西收干净；关停不一样：这一轮已经写了检查点，
// 下次启动接着跑，工作区容器里还在跑的命令不能杀，留给续跑的那一轮接上它的日志。
// 下游用 ShuttingDown 区分这两种取消。
var ErrShutdown = errors.New("diana is shutting down")

// ShuttingDown 报告 ctx 是不是因为服务关停被取消的。
func ShuttingDown(ctx context.Context) bool {
	return ctx != nil && ctx.Err() != nil && errors.Is(context.Cause(ctx), ErrShutdown)
}

// ShutdownInterruptedToolError 是被服务关停打断的工具调用交给模型的结果开头。续跑时
// 靠它认出哪一步要换成工作区命令的真结果，见 ReplaceInterruptedToolResult。
const ShutdownInterruptedToolError = "服务重启打断了这次调用，没有拿到结果。"

func shutdownInterruptedToolError(err error) string {
	var detached *BoxRunDetachedError
	if errors.As(err, &detached) {
		return ShutdownInterruptedToolError + "命令还在工作区里运行，输出写在 " + detached.OutputPath
	}
	return ShutdownInterruptedToolError
}

// ToolObservationText 拼出和运行中同样格式的工具结果消息（不带剩余预算）。
func ToolObservationText(tool, output string, success bool) string {
	if !success {
		output = toolExecutionErrorForModel(tool, output)
	}
	return toolObservationMessage(tool, output, success, -1)
}

// InterruptedToolResultIndex 找一份执行过的工具交换里第一条 tool 被关停打断的结果，
// 没有返回 -1。
//
// 运行中拼的结果正文都以「工具 <名字> 执行」开头：原生工具调用是 tool 消息，经
// tools_execute 间接调用时 ToolName 是 tools_execute，JSON 动作协议是一条 user 消息，
// 正文开头都一样，按它认。
func InterruptedToolResultIndex(executed *ExecutedTools, tool string) int {
	if executed == nil {
		return -1
	}
	prefix := fmt.Sprintf("工具 %s 执行", tool)
	for index, message := range executed.Messages {
		if strings.HasPrefix(message.Content, prefix) && strings.Contains(message.Content, ShutdownInterruptedToolError) {
			return index
		}
	}
	return -1
}

// ReplaceInterruptedToolResult 把第一条 tool 被关停打断的结果换成 content，对应的步骤
// 换成 step。找到返回 true。
func ReplaceInterruptedToolResult(executed *ExecutedTools, tool, content string, step Step) bool {
	index := InterruptedToolResultIndex(executed, tool)
	if index < 0 {
		return false
	}
	executed.Messages[index].Content = content
	executed.Messages[index].ToolError = step.Error != ""
	for i := range executed.Steps {
		if executed.Steps[i].Tool == tool && executed.Steps[i].Interrupted {
			step.Index = executed.Steps[i].Index
			executed.Steps[i] = step
			break
		}
	}
	return true
}

// InterruptToolResult 把提到 marker（比如任务 ID）的那条工具结果改成被关停打断，对应的
// 步骤一起改。用在结果当时是真的、重启后不再成立的调用上。找到返回 true。
func InterruptToolResult(executed *ExecutedTools, marker string) bool {
	if executed == nil || marker == "" {
		return false
	}
	found := false
	for index := range executed.Messages {
		message := &executed.Messages[index]
		if len(message.ToolCalls) > 0 || !strings.Contains(message.Content, marker) {
			continue
		}
		rest, ok := strings.CutPrefix(message.Content, "工具 ")
		if !ok {
			continue
		}
		tool, _, ok := strings.Cut(rest, " 执行")
		if !ok {
			continue
		}
		message.Content = ToolObservationText(tool, ShutdownInterruptedToolError, false)
		message.ToolError = true
		found = true
	}
	for index := range executed.Steps {
		step := &executed.Steps[index]
		if strings.Contains(step.Output, marker) {
			step.Output, step.Error, step.Interrupted = "", ShutdownInterruptedToolError, true
		}
	}
	return found
}
