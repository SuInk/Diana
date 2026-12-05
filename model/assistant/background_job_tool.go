// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import "context"

const dianaBackgroundJobToolName = "job"

type dianaBackgroundJobTool struct {
	runtime *Runtime
	event   MessageEvent
	// run / handoff 留给测试替换脚本执行与主会话回流。
	run     backgroundJobRunner
	handoff backgroundHandoffRunner
}

func newDianaBackgroundJobTool(runtime *Runtime, event MessageEvent) *dianaBackgroundJobTool {
	return &dianaBackgroundJobTool{runtime: runtime, event: event}
}

func (t *dianaBackgroundJobTool) Name() string { return dianaBackgroundJobToolName }

func (t *dianaBackgroundJobTool) Description() string {
	return "后台运行耗时 codemode 异步 JS 脚本（不调模型、零推理开销、不阻塞群聊；最长 60 分钟、最多 128 次工具调用）。适合步骤已确定的批量拉取/文件命令流水线，也适合等外部状态（如等对面落子、等构建跑完）：循环查询，没到就 await tools.bash({command: \"sleep 20\"}) 再查，到了就 return 结果。内无 send/开任务工具；启动后先告诉发起人，跑完 return 的内容回流主会话，由主会话回复并发文件。查状态或取消用 task。"
}

func (t *dianaBackgroundJobTool) InputSchema() map[string]any {
	return toolObjectSchema([]string{"title", "code"}, map[string]any{
		"title": toolStringParam("简短标题（最多 80 字），用于状态展示和回流汇报"),
		"code":  toolStringParam("异步 JavaScript 函数体（与 codemode 相同写法：await tools.<名>({...})，最后 return 汇总结果，不要加代码块围栏）"),
	})
}

func (t *dianaBackgroundJobTool) Run(ctx context.Context, input map[string]any) (string, error) {
	id, err := t.runtime.startBackgroundJob(
		ctx,
		t.event,
		inputString(input, "title"),
		inputString(input, "code"),
		t.run,
		t.handoff,
	)
	if err != nil {
		return "", err
	}
	return marshalBackgroundTool(map[string]any{
		"id":     id,
		"status": "started",
		"next":   "先简短告诉发起人已在后台开跑，不要在本轮重做；跑完后结果会自动回流到当前会话",
	})
}
