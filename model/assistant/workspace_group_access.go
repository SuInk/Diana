package assistant

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"

	"github.com/SuInk/diana/model/agent"
)

func workspaceAccessHash(value []byte) string {
	sum := sha256.Sum256(value)
	return hex.EncodeToString(sum[:])
}

func (r *Runtime) workspaceGroupScope(event MessageEvent) string {
	if r == nil || event.Kind != EventKindGroup || strings.TrimSpace(event.GroupID) == "" {
		return ""
	}
	cfg := r.effectiveConfigForEvent(event)
	bot := firstNonEmpty(event.ProfileID, cfg.ID, cfg.BotAccount)
	if bot == "" {
		return ""
	}
	key, _ := json.Marshal([]string{bot, r.currentPlatform(event), event.GroupID})
	return workspaceAccessHash(key)
}

func workspaceGroupGrantPath(scope, rel string) string {
	return filepath.Join(agent.DianaStateDir(AgentWorkspaceDir()), "group-file-access", scope, workspaceAccessHash([]byte(rel))+".sha256")
}

// Grants bind the exact bytes saved in this group, not just a reusable filename.
// An overwrite by another session therefore cannot inherit an old group's access.
func (r *Runtime) grantWorkspaceGroupFile(event MessageEvent, rel string, data []byte) error {
	scope := r.workspaceGroupScope(event)
	if scope == "" {
		return nil
	}
	return writeAtomicMediaFile(workspaceGroupGrantPath(scope, rel), []byte(workspaceAccessHash(data)))
}

func (r *Runtime) workspaceGroupFileGrant(event MessageEvent, rel string) (string, error) {
	scope := r.workspaceGroupScope(event)
	if scope == "" {
		return "", fmt.Errorf("普通成员只能读取本群已保存的工作区文件；私聊或无群归属的文件不可用")
	}
	grant, err := os.ReadFile(workspaceGroupGrantPath(scope, rel))
	if err != nil || len(grant) != sha256.Size*2 {
		return "", fmt.Errorf("该文件没有本群的访问记录；请先用 save_to_workspace 从本群消息或公网链接保存，再使用返回的 path")
	}
	return string(grant), nil
}

// 本地扩展写宿主工作区，即使这一群的常规工作区在容器里。沿用保存文件时的
// 群授权，绑定机器人、平台、群、相对路径和实际内容，后续同群成员也可用。
func (r *Runtime) withGroupImageGrants(ctx context.Context, event MessageEvent) context.Context {
	if r.workspaceGroupScope(event) == "" {
		return ctx
	}
	return agent.WithWorkspaceImageObserver(ctx, func(rel string, data []byte) {
		if agent.WorkspaceFileProtected(r.agentWorkspaceConfig(event), rel) {
			return
		}
		if err := r.grantWorkspaceGroupFile(event, rel, data); err != nil {
			log.Printf("diana grant local tool image failed (message=%s): %v", event.MessageID, err)
		}
	})
}
