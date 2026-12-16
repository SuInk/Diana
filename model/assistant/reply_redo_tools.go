// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"sync"

	"github.com/SuInk/diana/model/agent"
	"github.com/SuInk/diana/model/llm"
)

// 同一轮因为补充消息整轮重来时（见 replyAndRecordTurn 和 errDirectReplySupplemented），
// 上一版 Agent 执行过的工具原样交给下一版，下一版接着答、不用重查，见 agent.ExecutedTools。
// 只在一轮之内传：跨轮的事交给续接和历史，不走这里。

type replyRedoToolsContextKey struct{}

type replyRedoTools struct {
	mu       sync.Mutex
	executed *agent.ExecutedTools
}

func withReplyRedoTools(ctx context.Context) context.Context {
	return context.WithValue(ctx, replyRedoToolsContextKey{}, &replyRedoTools{})
}

func replyRedoToolsFromContext(ctx context.Context) *replyRedoTools {
	redo, _ := ctx.Value(replyRedoToolsContextKey{}).(*replyRedoTools)
	return redo
}

// previous 返回上一版执行过的工具；这是这一轮的第一版、或上一版一个工具都没调时为 nil。
func (redo *replyRedoTools) previous() *agent.ExecutedTools {
	if redo == nil {
		return nil
	}
	redo.mu.Lock()
	defer redo.mu.Unlock()
	return redo.executed
}

// remember 记下这一版执行过的工具，供这一轮再重来时用。
func (redo *replyRedoTools) remember(executed agent.ExecutedTools) {
	if redo == nil {
		return
	}
	redo.mu.Lock()
	defer redo.mu.Unlock()
	if len(executed.Messages) == 0 {
		redo.executed = nil
		return
	}
	redo.executed = &executed
}

// errRichReplyRejected 表示这一版的 send(rich) 被 Telegram 拒收、什么正文都没发出：
// 拒收原因已经记进重来用的工具记录，replyAndRecordTurn 带着它整轮重来一次。
var errRichReplyRejected = errors.New("diana: telegram rejected the rich reply")

// richRejectedRedo 把被拒收的 send(rich) 和 Telegram 的报错接在这一版执行过的工具后面，
// 下一版的模型看得到自己发了什么、为什么没发出去，改好再发；查过的工具不用重查。
func (redo *replyRedoTools) richRejectedRedo(markdown string, cause error) error {
	if redo == nil {
		return cause
	}
	redo.mu.Lock()
	defer redo.mu.Unlock()
	executed := agent.ExecutedTools{}
	if redo.executed != nil {
		executed = *redo.executed
	}
	callID := "rich_rejected_" + strconv.Itoa(len(executed.Messages))
	executed.Messages = append(append([]llm.Message(nil), executed.Messages...),
		llm.Message{Role: llm.RoleAssistant, ToolCalls: []llm.ToolCall{{ID: callID, Name: agent.FinalizeToolName, Arguments: map[string]any{"rich": markdown}}}},
		llm.Message{Role: llm.RoleTool, ToolCallID: callID, ToolName: agent.FinalizeToolName, Content: "这次没有发出：Telegram 拒收了这条富消息（" + cause.Error() + "）。按报错改好后重新调用一次 send(rich=...)。"},
	)
	redo.executed = &executed
	return fmt.Errorf("%w: %w", errRichReplyRejected, cause)
}
