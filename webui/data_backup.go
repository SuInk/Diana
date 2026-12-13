// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package webui

import (
	"crypto/rand"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/SuInk/diana/internal/backup"
	"github.com/gin-gonic/gin"
)

const BackupUploadPath = "/api/system/backup/import"

type dataBackupHandler struct {
	store                      backup.Store
	logs                       AppLogWriter
	mu                         sync.Mutex
	session, download, preview string
	expiry                     *time.Timer
}

func RegisterDataBackup(router gin.IRouter, store backup.Store, logs AppLogWriter) {
	h := &dataBackupHandler{store: store, logs: logs}
	origin := http.NewCrossOriginProtection()
	group := router.Group("/api/system/backup", func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		if !c.GetBool("webui_admin") || origin.Check(c.Request) != nil {
			c.AbortWithStatus(http.StatusForbidden)
			return
		}
		if !h.mu.TryLock() {
			c.AbortWithStatusJSON(409, gin.H{"error": "备份任务正在进行，请稍后重试"})
			return
		}
		defer h.mu.Unlock()
		if err := store.Init(); err != nil {
			c.AbortWithStatusJSON(400, gin.H{"error": err.Error()})
			return
		}
		c.Next()
	})
	group.GET("", h.status)
	group.POST("/export", h.export)
	group.GET("/download", h.get)
	group.POST("/import", h.upload)
	group.POST("/confirm", h.confirm)
	group.POST("/cancel", h.cancel)
}

func (h *dataBackupHandler) status(c *gin.Context) {
	p, err := h.store.Pending()
	if err != nil {
		writeError(c, 500, err)
		return
	}
	c.JSON(200, gin.H{"pending": p})
}

func (h *dataBackupHandler) clear() error {
	if h.expiry != nil {
		h.expiry.Stop()
	}
	h.download, h.preview, h.session = "", "", ""
	return h.store.Cleanup()
}

// Bind each download or confirmation to the initiating admin session.
// A later request can replace a preview but cannot confirm it using the old ID.
func (h *dataBackupHandler) remember(c *gin.Context, id string) {
	token, _ := c.Cookie(authCookieName)
	h.session = hashToken(token)
	h.expiry = time.AfterFunc(30*time.Minute, func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		if id == h.preview || id == h.download {
			_ = h.clear()
		}
	})
}

func (h *dataBackupHandler) matches(c *gin.Context, id string) bool {
	token, _ := c.Cookie(authCookieName)
	return token != "" && id != "" && h.session == hashToken(token)
}

func (h *dataBackupHandler) export(c *gin.Context) {
	if err := h.clear(); err != nil {
		writeError(c, 500, err)
		return
	}
	path := filepath.Join(h.store.Dir(), "download.tar.gz")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		writeError(c, 500, err)
		return
	}
	summary, err := h.store.Export(c.Request.Context(), f)
	if err = errors.Join(err, f.Close()); err != nil {
		_ = os.Remove(path)
		writeError(c, 500, fmt.Errorf("导出失败：%w", err))
		return
	}
	h.download = rand.Text()
	h.remember(c, h.download)
	recordRequestOperation(c, h.logs, "system.backup.export", "已生成数据备份", "", nil)
	c.JSON(200, backup.Preview{Summary: summary, ID: h.download})
}

func (h *dataBackupHandler) get(c *gin.Context) {
	if !h.matches(c, h.download) || c.Query("id") != h.download {
		writeError(c, 404, errors.New("下载已过期，请重新导出"))
		return
	}
	c.FileAttachment(filepath.Join(h.store.Dir(), "download.tar.gz"), "diana-"+time.Now().Format("20060102-150405")+".tar.gz")
}

func (h *dataBackupHandler) upload(c *gin.Context) {
	// Stream directly into staging so large archives are not spooled twice.
	r, err := c.Request.MultipartReader()
	if err != nil {
		writeError(c, 400, errors.New("请选择备份文件"))
		return
	}
	part, err := r.NextPart()
	if err != nil || part.FormName() != "backup" {
		writeError(c, 400, errors.New("缺少备份文件"))
		return
	}
	if err = h.clear(); err != nil {
		writeError(c, 500, err)
		return
	}
	p, err := h.store.Prepare(c.Request.Context(), part)
	if err != nil {
		writeError(c, 400, fmt.Errorf("导入失败：%w", err))
		return
	}
	h.preview = p.ID
	h.remember(c, p.ID)
	c.JSON(200, p)
}

func (h *dataBackupHandler) confirm(c *gin.Context) {
	var body struct{ ID string }
	if c.ShouldBindJSON(&body) != nil || !h.matches(c, h.preview) || body.ID != h.preview {
		writeError(c, 409, errors.New("预览已失效，请重新导入"))
		return
	}
	if err := h.store.Confirm(body.ID); err != nil {
		writeError(c, 409, err)
		return
	}
	h.preview = ""
	h.expiry.Stop()
	recordRequestOperation(c, h.logs, "system.backup.confirm", "已安排下次启动时恢复备份", "", nil)
	h.status(c)
}

func (h *dataBackupHandler) cancel(c *gin.Context) {
	var body struct{ ID string }
	if c.ShouldBindJSON(&body) != nil || body.ID == "" {
		c.Status(400)
		return
	}
	if h.matches(c, h.preview) && body.ID == h.preview {
		if err := h.clear(); err != nil {
			writeError(c, 500, err)
			return
		}
	} else {
		p, err := h.store.Pending()
		if err != nil || p == nil || p.ID != body.ID {
			writeError(c, 409, errors.New("待恢复的备份已改变，请刷新页面"))
			return
		}
		if err = h.store.Cancel(); err != nil {
			writeError(c, 500, err)
			return
		}
		recordRequestOperation(c, h.logs, "system.backup.cancel", "已取消恢复备份", "", nil)
	}
	h.status(c)
}
