// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/SuInk/diana/model/agent"
)

// 工作区容器里的 run_command，照雨夹雪：主人、管理员、群成员用同一个工具、同一个容器，
// 隔离全交给容器（见 agent/workbox.go）。要动宿主机的事走 host_access。

const (
	boxCommandToolName = "bash"
	boxResetToolName   = "sh_reset"
)

// boxAvailable 判断这台机器能不能起 work box。测试里替换它，免得结果取决于跑测试的
// 机器有没有 Docker。
var boxAvailable = func() bool {
	ok, _ := agent.BoxStatus()
	return ok
}

// 工作区容器的三档开关。
const (
	BoxAccessOff   = "off"
	BoxAccessOwner = "owner"
	BoxAccessAll   = "all"
)

// DefaultBoxDiskLimitMB 是每个会话 /work 卷的默认上限，minBoxDiskLimitMB 是能设的最小值：
// 镜像里 pip/npm 缓存和一个中等仓库就要上百 MB，再小就什么都干不了。
const (
	DefaultBoxDiskLimitMB = agent.DefaultBoxDiskLimitBytes >> 20
	minBoxDiskLimitMB     = 100
)

// NormalizeBoxAccess 把配置值归一到三档；留空和不认识的值按「仅主人」，升级后主人
// 原来能用的 run_command 继续可用。
func NormalizeBoxAccess(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case BoxAccessOff:
		return BoxAccessOff
	case BoxAccessAll:
		return BoxAccessAll
	default:
		return BoxAccessOwner
	}
}

// boxExposed 决定这一轮挂不挂 run_command / box_reset：档位放行这位发言者、不在安全模式、
// box 可用。
func (r *Runtime) boxExposed(event MessageEvent, owner bool) bool {
	if r == nil {
		return false
	}
	cfg := r.effectiveConfigForEvent(event)
	switch NormalizeBoxAccess(cfg.AgentBoxAccess) {
	case BoxAccessAll:
	case BoxAccessOwner:
		if !owner {
			return false
		}
	default:
		return false
	}
	return !cfg.agentSafeMode() && boxAvailable()
}

// boxKey 决定这一轮用哪个 box：每个机器人的每个会话（群、私聊）各一个。
func (r *Runtime) boxKey(event MessageEvent) string {
	cfg := r.effectiveConfigForEvent(event)
	key, _ := json.Marshal([]string{firstNonEmpty(event.ProfileID, cfg.ID, cfg.BotAccount), r.currentPlatform(event), sessionKey(event)})
	return string(key)
}

func (r *Runtime) boxForEvent(event MessageEvent, owner bool) (*agent.WorkBox, error) {
	if !r.boxExposed(event, owner) {
		return nil, errors.New("工作区容器没有打开，或这台机器上 Docker 不可用")
	}
	workBox, err := workBoxFor(r.boxKey(event))
	if err != nil {
		return nil, err
	}
	workBox.SetDiskLimit(int64(r.effectiveConfigForEvent(event).WithDefaults().AgentBoxDiskLimitMB) << 20)
	return workBox, nil
}

type boxCommandTool struct {
	runtime *Runtime
	event   MessageEvent
	owner   bool
}

// WorkspaceShell 区分工作区 Bash 和只允许个别命令的宿主评测工具。
func (t *boxCommandTool) WorkspaceShell() {}

func (t *boxCommandTool) Name() string        { return boxCommandToolName }
func (t *boxCommandTool) Description() string { return agent.BoxCommandDescription }
func (t *boxCommandTool) CatalogDescription() string {
	return "在隔离工作区执行脚本（Python 临时包可用 uv run --with）。批处理、计算绘图、转码和复杂合成优先用 bash，成品可用 send(files) 直接发。直接用 rm 自动移入回收站"
}

func (t *boxCommandTool) InputSchema() map[string]any { return agent.BoxCommandSchema() }

func (t *boxCommandTool) Run(ctx context.Context, input map[string]any) (string, error) {
	command := configToolString(input, "command")
	// 工作区里的文件多半是别人发来的，不能为了识图、转链接之类的中间步骤变成公开链接。
	// 主人也一样：真要传，在消息里点名那个站就行。
	if host := agent.PublicUploadHost(command, firstNonEmpty(PlainText(t.event.Segments), rawMessagePlainText(t.event.RawMessage))); host != "" {
		log.Printf("diana agent: 没有执行往公共托管站传文件的命令: session=%s host=%s", sessionKey(t.event), host)
		return "", fmt.Errorf("命令没有执行：它会把工作区的文件传到公共托管站 %s，拿到链接的人都能看。发消息的人点名要传到哪个站才能传，换别的公共站也一样。看图用 search 的 image 或 read，把文件给对方用 send 的 files", host)
	}
	workBox, err := t.runtime.boxForEvent(t.event, t.owner)
	if err != nil {
		return "", err
	}
	botID := firstNonEmpty(t.event.ProfileID, t.runtime.effectiveConfigForEvent(t.event).ID)
	timeout := time.Duration(intFromAny(input["timeout"])) * time.Second
	var output string
	if relay := t.runtime.githubRelayForEvent(t.event, t.owner); relay != nil {
		output, err = agent.RunBoxCommandWithRelay(ctx, workBox, command, timeout, botID, relay)
	} else {
		output, err = agent.RunBoxCommandForBot(ctx, workBox, command, timeout, botID)
	}
	var detached *agent.BoxRunDetachedError
	if errors.As(err, &detached) {
		// 服务关停时命令没杀，登记进检查点，重启后续跑的那一轮接上它，见 turn_checkpoint.go。
		turnCheckpointFromContext(ctx).noteDetachedRun(detachedBoxRun{
			Tool:       t.Name(),
			BoxKey:     t.runtime.boxKey(t.event),
			BotID:      botID,
			Command:    command,
			RunID:      detached.RunID,
			OutputPath: detached.OutputPath,
			StartedAt:  detached.StartedAt,
			TimeoutMS:  detached.Timeout.Milliseconds(),
		})
	}
	return output, err
}

type boxResetTool struct {
	runtime *Runtime
	event   MessageEvent
}

func (t *boxResetTool) Name() string { return boxResetToolName }
func (t *boxResetTool) Description() string {
	return "仅主人明确要求清理或清空时使用。scope=cache 停止本会话所有命令并清掉可重新下载的包缓存，scope=trash 永久清空回收站，两者都不动其他文件；不填或 all 停止所有命令，永久删除工作区全部文件（含 keep 和回收站）。群内共享，其他会话不受影响。"
}
func (t *boxResetTool) InputSchema() map[string]any {
	return toolObjectSchema(nil, map[string]any{
		"scope": toolEnumParam("清理范围，默认 all", "all", string(agent.BoxCleanCache), string(agent.BoxCleanTrash)),
	})
}

func (t *boxResetTool) Run(ctx context.Context, input map[string]any) (string, error) {
	if !t.runtime.effectiveConfigForEvent(t.event).IsOwnerEvent(t.event) {
		return "", errors.New("只有机器人主人可以清空本会话的工作区")
	}
	// 认不出的范围不能当成全清。
	scope := strings.ToLower(strings.TrimSpace(configToolString(input, "scope")))
	switch scope {
	case "", "all", string(agent.BoxCleanCache), string(agent.BoxCleanTrash):
	default:
		return "", errors.New("scope 只能是 all、cache 或 trash")
	}
	workBox, err := t.runtime.boxForEvent(t.event, true)
	if err != nil {
		return "", err
	}
	if scope != "" && scope != "all" {
		freed, err := workBox.Clean(ctx, agent.BoxCleanTarget(scope))
		if err != nil {
			return "", err
		}
		body, err := json.Marshal(map[string]any{"cleaned": scope, "freed": agent.FormatBoxBytes(freed), "freed_bytes": freed})
		return string(body), err
	}
	if err := workBox.Reset(ctx); err != nil {
		return "", err
	}
	return `{"reset":true}`, nil
}

// resetSessionBox 清空本会话的 box。Docker 不可用时没有 box 可清，直接返回。
func (r *Runtime) resetSessionBox(event MessageEvent) error {
	if !boxAvailable() {
		return nil
	}
	workBox, err := workBoxFor(r.boxKey(event))
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	return workBox.Reset(ctx)
}

// cleanSessionBox 只清本会话 box 的包缓存或回收站，返回腾出的字节数。
func (r *Runtime) cleanSessionBox(event MessageEvent, target agent.BoxCleanTarget) (int64, error) {
	if !boxAvailable() {
		return 0, errors.New("这台机器上工作区容器不可用")
	}
	workBox, err := workBoxFor(r.boxKey(event))
	if err != nil {
		return 0, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	return workBox.Clean(ctx, target)
}

// CleanupBoxWorkspaces 按保留时长清所有会话在工作区容器里的过期文件。
func CleanupBoxWorkspaces(ctx context.Context) (agent.BoxCleanupReport, error) {
	agent.SetBoxStateDir(agent.DianaStateDir(AgentWorkspaceDir()))
	return agent.CleanupBoxScopes(ctx, agent.DefaultWorkspaceCleanupPolicy)
}

// workBoxFor 返回 key 对应的会话范围。范围 uid 登记在工作目录的 .diana/ 里，第一次
// 用之前先把位置告诉 agent 包。
func workBoxFor(key string) (*agent.WorkBox, error) {
	agent.SetBoxStateDir(agent.DianaStateDir(AgentWorkspaceDir()))
	return agent.BoxFor(key)
}

// runBoxMaintenance 在有机器人打开工作区容器时预构建镜像；每分钟停掉空闲 15 分钟的共享
// 容器，并把旧版每会话一个的容器和卷并进共享工作区（搬完就不再检查）。
// Docker 不可用时这些都直接返回。
func runBoxMaintenance(ctx context.Context, configs []BotConfig) {
	enabled := false
	for _, cfg := range configs {
		cfg = cfg.WithDefaults()
		enabled = enabled || (cfg.Enabled && NormalizeBoxAccess(cfg.AgentBoxAccess) != BoxAccessOff && !cfg.agentSafeMode())
	}
	if enabled && boxAvailable() {
		if err := agent.PrewarmBoxImage(ctx); err != nil {
			log.Printf("diana agent: 工作区镜像预构建失败：%v", err)
		}
	}
	// 回收和迁移不看开关：开关后来才打开、或者关掉之前留下的容器，也按时处理。
	agent.SetBoxStateDir(agent.DianaStateDir(AgentWorkspaceDir()))
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	migrating := true
	for {
		now := time.Now()
		if migrating && boxAvailable() {
			migrating = agent.MigrateLegacyBoxes(ctx)
		}
		agent.StopIdleBoxes(ctx, now, agent.BoxIdleTimeout)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
