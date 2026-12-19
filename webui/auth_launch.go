// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package webui

import (
	"crypto/rand"
	"encoding/hex"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
)

const (
	// AuthLaunchPath 是本机 Diana.app 打开控制台用的一次性登录地址。
	AuthLaunchPath = "/api/auth/launch"
	// authLaunchTTL 够浏览器从被唤起到发出请求，再长就没必要了。
	authLaunchTTL = time.Minute
	// authLaunchMaxPending 防止有人反复点菜单把表撑大；正常最多一两个。
	authLaunchMaxPending = 16
)

// LaunchLogin 给本机 Diana.app 的菜单栏签发一次性登录链接：点「打开控制台」直接进去，
// 不用让用户记那个随机生成的管理员密码。
//
// 令牌只在进程内存里，菜单栏和服务是同一个进程，不经过任何文件或命令行参数；
// 每个只能用一次、一分钟内有效，而且只认从本机回环地址来的请求。
type LaunchLogin struct {
	manager *AuthManager
	mu      sync.Mutex
	pending map[string]time.Time
	now     func() time.Time
}

// NewLaunchLogin 创建一次性登录链接的签发器。
func NewLaunchLogin(manager *AuthManager) *LaunchLogin {
	return &LaunchLogin{manager: manager, pending: map[string]time.Time{}, now: time.Now}
}

// Issue 签发一个新令牌。
func (l *LaunchLogin) Issue() (string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	token := hex.EncodeToString(raw)
	now := l.now()
	l.mu.Lock()
	defer l.mu.Unlock()
	for key, expires := range l.pending {
		if !now.Before(expires) {
			delete(l.pending, key)
		}
	}
	for key := range l.pending {
		if len(l.pending) < authLaunchMaxPending {
			break
		}
		delete(l.pending, key)
	}
	l.pending[hashToken(token)] = now.Add(authLaunchTTL)
	return token, nil
}

// consume 校验并作废令牌。
func (l *LaunchLogin) consume(token string) bool {
	if token == "" {
		return false
	}
	key := hashToken(token)
	l.mu.Lock()
	defer l.mu.Unlock()
	expires, ok := l.pending[key]
	delete(l.pending, key)
	return ok && l.now().Before(expires)
}

// Register 注册一次性登录地址。
func (l *LaunchLogin) Register(router gin.IRouter) {
	router.GET(AuthLaunchPath, l.launch)
}

func (l *LaunchLogin) launch(c *gin.Context) {
	// 令牌先作废再判断别的：不管这次成不成，同一个链接都不能再用第二次。
	valid := l.consume(c.Query("token"))
	if valid && requestFromLoopback(c.Request) {
		// 浏览器里已经登录着就不再签新会话，免得「登录设备」列表越点越长。
		if current, _ := c.Cookie(authCookieName); !l.manager.Authenticate(current) {
			metadata := authSessionMetadata(c)
			metadata.DeviceName = "Diana.app"
			if token, err := l.manager.IssueSessionWithMetadata(metadata); err == nil {
				authSetSessionCookie(c, token, int(authSessionTTL/time.Second))
			}
		}
	}
	// 失败也跳回首页：前端会显示登录页，用户还能用密码登录。
	c.Redirect(http.StatusFound, "/")
}

func requestFromLoopback(r *http.Request) bool {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return false
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
