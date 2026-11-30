// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import "strings"

// handleOwnerCommand 处理主人专属的待决审批确认码（编码任务放行/拒绝、钱包购买确认）。
// 常规会话与运维控制命令已全部收敛至统一的斜杠指令集（见 slash_commands.go）。
func (r *Runtime) handleOwnerCommand(event MessageEvent, text string) (string, bool) {
	cfg := r.effectiveConfigForEvent(event)
	if !cfg.IsManagerEvent(event) {
		return "", false
	}
	command := strings.TrimSpace(text)
	if reply, handled := r.handleCodingApprovalReply(event, command); handled {
		return reply, true
	}
	if reply, handled := r.handleWalletApprovalReply(event, command); handled {
		return reply, true
	}
	return "", false
}

// wouldHandleOwnerCommand 报告这条消息会不会被 handleOwnerCommand 或本机斜杠指令接住，不产生副作用。
// 供连发交接（sender_burst.go）排除固定控制/确认消息。
func (r *Runtime) wouldHandleOwnerCommand(event MessageEvent, text string) bool {
	if r == nil {
		return false
	}
	if r.isSlashControlCommand(event, text) {
		return true
	}
	cfg := r.effectiveConfigForEvent(event)
	if !cfg.IsManagerEvent(event) {
		return false
	}
	command := strings.TrimSpace(r.cleanInput(event, text))
	return r.codingApprovalCodePending(event, command) || r.walletApprovalCodePending(event, command)
}

// codingApprovalCodePending 报告消息里有没有一个正在等待的编码任务确认码，只看不放行。
// 认码的规则和 handleCodingApprovalReply 一致。
func (r *Runtime) codingApprovalCodePending(event MessageEvent, text string) bool {
	if r == nil || r.codingJobRegistry == nil {
		return false
	}
	if code, _ := r.codingApprovalTextCode(event, text); code != "" {
		return true
	}
	lowered := strings.ToLower(text)
	for _, request := range r.codingJobs().pendingApprovals() {
		if !r.sameProfileAsEvent(request.ProfileID, event) {
			continue
		}
		allowCode, alwaysCode, denyCode := codingApprovalCodes(request)
		if strings.TrimSpace(request.Pattern) == "" {
			alwaysCode = ""
		}
		for _, code := range []string{allowCode, alwaysCode, denyCode} {
			if containsStandaloneCode(lowered, code) {
				return true
			}
		}
	}
	return false
}
