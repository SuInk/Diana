package webui

import (
	"context"
	"github.com/SuInk/diana/model/agent"
	"github.com/gin-gonic/gin"
	"net/http"
	"strings"
	"time"
)

type extensionAdminRuntime interface {
	AdministerExtensions(context.Context, agent.ExtensionAdminRequest) (any, error)
}

func (h *BotHandler) extensions(c *gin.Context) {
	r, ok := h.runtime.(extensionAdminRuntime)
	if !ok {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "扩展管理不可用"})
		return
	}
	req := agent.ExtensionAdminRequest{Operation: "list", ProfileID: c.Query("profile")}
	if c.Request.Method == http.MethodPost {
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 16<<20)
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "扩展请求格式错误或过大"})
			return
		}
	}
	if req.ProfileID == "" && h.profiles != nil {
		for _, profile := range h.profiles.Profiles().Profiles {
			if id := strings.TrimSpace(profile.ID); id != "" {
				req.ProfileIDs = append(req.ProfileIDs, id)
			}
		}
	}
	timeout := 45 * time.Second
	if req.Kind == "mcp" && (req.Operation == "test" || req.Operation == "enabled" || req.Operation == "save") {
		// stdio 首次拉包（如 npx / uvx）允许配置最高 300s 的 startup_timeout_sec；
		// 具体单次连接上限仍由 probeMCPServer 按该服务的 startup_timeout_sec 严格截断。
		timeout = 320 * time.Second
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), timeout)
	defer cancel()
	result, err := r.AdministerExtensions(ctx, req)
	if err != nil {
		h.writeError(c, http.StatusBadRequest, "extensions_"+req.Operation, err, req.Name, map[string]any{"kind": req.Kind, "profile_id": req.ProfileID})
		return
	}
	// 只有真的改了东西才记操作日志。原来按「不是 read 和 list」判断，presets、
	// preset_verify 这类纯查询也被记成「扩展管理操作已完成」，翻审计记录时分不出
	// 谁改过扩展。分类收在 agent.ExtensionOperationMutatesState 一处。
	if c.Request.Method == http.MethodPost && agent.ExtensionRequestMutatesState(req) {
		recordRequestOperation(c, h.logs, "extensions_"+req.Operation, "扩展管理操作已完成", req.Name, map[string]any{"kind": req.Kind, "profile_id": req.ProfileID})
	}
	// 看明文不改状态，但凭据被谁在什么时候看过值得留痕。日志里只记是哪条服务，不记值。
	if c.Request.Method == http.MethodPost && req.Operation == "reveal" {
		recordRequestOperation(c, h.logs, "extensions_reveal", "已查看 MCP 凭据明文", req.Name, map[string]any{"kind": req.Kind})
	}
	if result == nil {
		result = gin.H{"ok": true}
	}
	c.JSON(http.StatusOK, result)
}
