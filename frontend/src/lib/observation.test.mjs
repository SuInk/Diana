// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

import test from "node:test";
import assert from "node:assert/strict";
import { appendActions, debugSteps, inboundMessage, memoryPeek, newSimulation, nextSimulationMember, observationSteps, replyStages, replayOptions, simulationDraft, simulationPlatform, simulationPlatforms, textMessages, traceSearchAPIs, traceSummary } from "./observation.ts";

test("草稿只保留文字，工具历史降为文本，编辑不影响原轨迹", () => {
  const request = { messages: [
    { role: "system", content: "规则" },
    { role: "user", parts: [{ type: "text", text: "正文" }, { type: "image", image_url: "file:///x" }] },
    { role: "assistant", tool_calls: [{ name: "send" }] },
    { role: "tool", content: "结果" }
  ] };
  const draft = textMessages(request);
  assert.equal(draft[1].content, "正文");
  assert.match(draft[2].content, /send/);
  assert.equal(draft[3].role, "user");
  assert.doesNotMatch(JSON.stringify(draft), /file:|tool_calls/);
  draft[0].content = "修改";
  assert.equal(request.messages[0].content, "规则");
});

test("只提供启用的文本模型，保留手填默认值并尊重能力覆盖", () => {
  const options = replayOptions([
    { id: "chat", model: "disabled", models: [{ id: "disabled", disabled: true }, { id: "image", output_modalities: ["image"] },
      { id: "custom", output_modalities: ["image"], capabilities_override: { output_modalities: ["text"] } }] },
    { id: "manual", model: "legacy" }, { id: "embedding", group: "embedding", model: "vector" }
  ]);
  assert.deepEqual(options.map(o => o.model), ["custom", "legacy"]);
});

test("并行步骤按开始时间排列，图片请求不能作为文本回放", () => {
  const rows = observationSteps([
    { created_at: "2026-01-01T00:00:01Z", metadata: { phase: "model_request", request: { prompt: "image" } } },
    { created_at: "2026-01-01T00:00:02Z", metadata: { phase: "model_request", duration_ms: 2000,
      request: { messages: [{ role: "user", content: "hi" }] }, response: { text: "reply", usage: { input_tokens: 6, output_tokens: 4 } } } }
  ]);
  assert.equal(rows[0].tokens, 10);
  assert.equal(rows[0].width, 100);
  assert.equal(rows[0].replayable, true);
  assert.equal(rows[1].width, 0);
  assert.equal(rows[1].replayable, false);
});

test("模拟引用和表情留在当前会话，动作按返回的消息编号渲染", () => {
  const rooms = newSimulation();
  rooms.group.messages.push({ id: 10001, reactions: [] });
  appendActions(rooms.group.messages, [
    { action: "set_msg_emoji_like", params: { message_id: 10001, emoji_id: "76" } },
    { action: "send_group_msg", params: { message: [
      { type: "reply", data: { id: "10001" } }, { type: "text", data: { text: "收到" } }
    ] }, result: { data: { message_id: 10002 } } }
  ]);
  assert.deepEqual(rooms.group.messages[0].reactions, ["76"]);
  assert.equal(rooms.group.messages[1].reply, "10001");
  assert.equal(rooms.group.messages[1].text, "收到");
  assert.equal(rooms.private.messages.length + rooms.trace.messages.length, 0);
});

test("投递里程碑按相对时间排序，不把缺失的阶段当成零耗时", () => {
  assert.deepEqual(replyStages({ first_sent_ms: 2320, agent_started_ms: 0, audit_done_ms: null, unknown: 3 }), [
    { name: "Agent 启动", ms: 0 }, { name: "首条发出", ms: 2320 }
  ]);
});

test("完成事件按结束时刻显示，不会排在启动之前", () => {
  const steps = observationSteps([
    { created_at: "2026-01-01T00:00:01Z", metadata: { phase: "agent_started" } },
    { created_at: "2026-01-01T00:00:02Z", metadata: { phase: "agent_completed", duration_ms: 1100 } }
  ]);
  assert.equal(steps[1].meta.phase, "agent_completed");
});

test("模拟私聊上报不含群号，群聊上报保留测试身份和文本段", () => {
  const group = inboundMessage(10001, "20002", "小鱼", "你好", false);
  assert.equal(group.group_id, 90001);
  assert.equal(group.sender.user_id, 20002);
  assert.equal(group.message[0].data.text, "你好");
  assert.equal("group_id" in inboundMessage(10001, "20001", "青禾", "你好", true), false);
});

test("模拟起草保留原调用上下文和参数，触发消息只出现一次", () => {
  const messages = [{ sender: "青禾", id: 10001, text: "原始提问" }, { bot: true, text: "答复" }];
  const source = { messages: [{ role: "system", content: "原群人设" }, { role: "user", content: "原始提问" }], temperature: 0, max_output_tokens: 120 };
  const draft = simulationDraft(messages, "当前人设", source);
  assert.deepEqual(draft.messages.map(m => m.content), ["原群人设", "原始提问", "答复"]);
  assert.equal(draft.temperature, 0);
  assert.equal(draft.max_output_tokens, 120);
  assert.equal(simulationDraft(messages, "当前人设").messages[0].content, "当前人设");
});

test("Telegram 的模拟引用和表情使用平台动作，入站记录不带 QQ 协议字段", () => {
  const inbound = inboundMessage(10001, "20001", "青禾", "你好", false, "telegram");
  assert.equal(inbound.platform, "telegram");
  assert.equal("post_type" in inbound, false);
  const messages = [{ id: 10001, reactions: [] }];
  appendActions(messages, [
    { action: "setMessageReaction", params: { message_id: 10001 }, reaction: "👍" },
    { action: "sendMessage", params: { text: "你好" }, display_text: "你好", reply_id: "10001", result: { data: { message_id: 10002 } } }
  ], "小鱼");
  assert.deepEqual(messages[0].reactions, ["👍"]);
  assert.equal(messages[1].sender, "小鱼");
  assert.equal(messages[1].reply, "10001");
});

test("旧 OneBot 事件使用统一平台名，其他平台保留各自的入站格式", () => {
  for (const alias of ["onebot", "lagrange", "go-cqhttp"]) {
    assert.equal(simulationPlatform(alias), "onebot-v11");
  }
  for (const platform of Object.keys(simulationPlatforms)) {
    assert.equal(simulationPlatform(platform), platform);
    const inbound = inboundMessage(10001, "20001", "青禾", "你好", true, platform);
    assert.equal("group_id" in inbound, false);
    assert.equal("post_type" in inbound, platform === "onebot-v11");
  }
});

test("并行调用按开始时间排列，用实际调用耗时比对，不重复计算整轮耗时", () => {
  const rows = observationSteps([
    { created_at: "2026-01-01T00:00:01Z", level: "error", metadata: { phase: "agent_tool_completed", duration_ms: 500, tool: "search" } },
    { created_at: "2026-01-01T00:00:02Z", metadata: { phase: "model_request", duration_ms: 2000,
      response: { model: "chat", usage: { input_tokens: 6, output_tokens: 4 } } } },
    { created_at: "2026-01-01T00:00:03Z", metadata: { phase: "agent_completed", duration_ms: 3000 } }
  ]);
  assert.deepEqual(rows.map(row => row.width), [100, 25, 0]);
  assert.equal(rows[0].tokens, 10);
  assert.equal(rows[0].model, "chat");
  assert.equal(rows[1].title, "search");
  assert.equal(rows[1].failed, true);
});

test("没有耗时的步骤仍可显示，不生成虚假的时间条", () => {
  assert.deepEqual(observationSteps([]), []);
  assert.equal(observationSteps([{ metadata: { phase: "agent_started" } }])[0].width, 0);
});

test("工具开始与完成只合并同一任务的同一次调用，子任务可独立查看", () => {
  const tool = { tool: "web_search", model_turn: 1, tool_call: 2 };
  const steps = [
    { id: "start", metadata: { phase: "agent_started", available_tools: ["search", { name: "history" }] } },
    { id: "main", metadata: { phase: "agent_tool_started", ...tool } },
    { id: "child", metadata: { phase: "agent_tool_started", ...tool, subtask_id: "a" } },
    { id: "other", metadata: { phase: "agent_tool_started", ...tool, subtask_id: "b" } },
    { id: "done", metadata: { phase: "agent_tool_completed", ...tool, subtask_id: "a" } }
  ];
  const rows = observationSteps(steps);
  assert.deepEqual(rows.map(row => row.step.id), ["start", "main", "other", "done"]);
  assert.deepEqual(rows[0].tools, ["search", "history"]);
  assert.deepEqual(observationSteps(steps, "a").map(row => row.step.id), ["done"]);
  assert.deepEqual(observationSteps(steps, "absent"), []);
});

test("展开搜索工具可见接口状态、结果条数和失败原因", () => {
  const step = { metadata: { tool_metadata: {
    providers: [{ provider: "source", status: "attempted", attempts: 2, outcome: "success" }],
    attempts: [{ provider: "source", duration_ms: 420, error_code: "timeout" }, { provider: "source", result_count: 3 }]
  } } };
  assert.match(traceSearchAPIs(step), /source.*成功.*调用 2 次.*结果 3 条.*最长 420 ms.*超时/);
  assert.equal(traceSearchAPIs({}), "");
});

test("观测保留跨群历史筛选原因和图片失败提示的投递状态", () => {
  assert.match(traceSummary({ action: "cross_group_context", metadata: { selected: 2, dropped: { membership: 1 } } }), /补入历史 2.*成员校验未通过 1/);
  assert.match(traceSummary({ metadata: { phase: "image_task_failed", category: "timeout", notice_sent: true } }), /timeout.*已在聊天里说明/);
});

test("后端共用调用链标题时按阶段命名，重试后不同调用链不互相折叠", () => {
  const steps = [
    { phase: "agent_started" }, { phase: "agent_protocol_repair" },
    { phase: "agent_tool_started", trace_id: "first", tool: "search" },
    { phase: "agent_tool_completed", trace_id: "second", tool: "search" },
    { phase: "agent_failed" }
  ].map(metadata => ({ message: "Agent 调用链更新", metadata }));
  const rows = observationSteps(steps);
  assert.deepEqual(rows.map(row => row.title), ["Agent 启动", "Agent 协议修正", "search", "search", "Agent 失败"]);
  assert.equal(rows.at(-1).failed, true);
});

test("原地调试合并启动清单，观测保留独立启动步骤、回放和完整响应", () => {
  const steps = [
    { id: "start", metadata: { phase: "agent_started", available_tools: [{ name: "search" }] } },
    { id: "sub", metadata: { phase: "agent_tool_completed", subtask_id: "child", tool: "lookup" } },
    { id: "reply", metadata: { phase: "model_request", model: "chat", purpose: "reply",
      request: { messages: [{ role: "user", content: "你好" }] }, response: { text: "收到" } } }
  ];
  const debug = debugSteps(steps);
  assert.deepEqual(debug.map(row => row.step.id), ["sub", "reply"]);
  assert.deepEqual(debug[0].tools, []);
  assert.deepEqual(debug[1].tools, ["search"]);
  assert.match(debug[1].summary, /模型：chat/);
  assert.match(debug[0].summary, /工具：lookup/);
  assert.deepEqual(debugSteps(steps, "child").map(row => row.step.id), ["sub"]);
  const observed = observationSteps(steps);
  assert.deepEqual(observed.map(row => row.step.id), ["start", "sub", "reply"]);
  assert.deepEqual(observed[0].tools, ["search"]);
  assert.equal(observed[2].replayable, true);
  assert.equal(observed[2].output, "收到");
  assert.deepEqual(observed[2].tools, []);
});

test("调试保留尚未结束的工具和未被后续步骤接收的启动清单", () => {
  const rows = debugSteps([
    { id: "running", metadata: { phase: "agent_tool_started", tool: "search" } },
    { id: "retry", metadata: { phase: "agent_started", available_tools: ["history"] } }
  ]);
  assert.equal(rows[0].title, "工具调用（未完成）");
  assert.deepEqual(rows[1].tools, ["history"]);
  assert.equal(memoryPeek([{ topic: "发布" }, { entity: "会话" }, { topic: "" }]), "发布、会话");
});

test("虚拟成员按号码补空位，名字不重复", () => {
  const state = newSimulation();
  assert.deepEqual(state.members, [{ id: "20001", name: "青禾" }, { id: "20002", name: "小鱼" }]);
  assert.equal(state.user, "20001");
  assert.deepEqual(nextSimulationMember([{ id: "20002", name: "小鱼" }]), { id: "20001", name: "青禾" });
  assert.deepEqual(nextSimulationMember(state.members), { id: "20003", name: "阿岚" });
});
