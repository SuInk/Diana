// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package netproxy

import (
	"encoding/binary"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/gorilla/websocket"
)

// 代理地址填 socks5h 时，websocket 拨号（QQ 官方机器人网关、语音合成）也要能走代理，
// 并且域名交给代理解析。gorilla/websocket 自带的代理实现不认 socks5h，以前直接报
// 「proxy: unknown scheme: socks5h」。
func TestWebSocketDialsThroughSocks5hProxy(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		_ = conn.WriteMessage(websocket.TextMessage, []byte("hello"))
	}))
	defer backend.Close()

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	requested := make(chan string, 1)
	go fakeSocks5(listener, strings.TrimPrefix(backend.URL, "http://"), requested)

	if err := configure(t, "socks5h://"+listener.Addr().String()); err != nil {
		t.Fatal(err)
	}
	dialer := *websocket.DefaultDialer
	dialer.Proxy = ForWebSocket
	conn, _, err := dialer.Dial("ws://gateway.example.test/ws", nil)
	if err != nil {
		t.Fatalf("dial through socks5h proxy: %v", err)
	}
	defer conn.Close()
	if _, data, err := conn.ReadMessage(); err != nil || string(data) != "hello" {
		t.Fatalf("read = %q, %v", data, err)
	}
	if host := <-requested; host != "gateway.example.test:80" {
		t.Fatalf("proxy should resolve the domain itself, got %q", host)
	}

	req, _ := http.NewRequest(http.MethodGet, "https://api.example.test/", nil)
	if plain, _ := For(req); plain == nil || plain.Scheme != "socks5h" {
		t.Fatalf("HTTP requests keep socks5h: %v", plain)
	}
}

// fakeSocks5 接一条无认证的 SOCKS5 CONNECT，记下请求的目标，再把连接转到 backend。
func fakeSocks5(listener net.Listener, backend string, requested chan<- string) {
	client, err := listener.Accept()
	if err != nil {
		return
	}
	defer client.Close()
	head := make([]byte, 2)
	if _, err := io.ReadFull(client, head); err != nil {
		return
	}
	if _, err := io.ReadFull(client, make([]byte, head[1])); err != nil {
		return
	}
	_, _ = client.Write([]byte{5, 0})
	req := make([]byte, 4)
	if _, err := io.ReadFull(client, req); err != nil {
		return
	}
	var host string
	switch req[3] {
	case 3:
		size := make([]byte, 1)
		_, _ = io.ReadFull(client, size)
		name := make([]byte, size[0])
		_, _ = io.ReadFull(client, name)
		host = string(name)
	case 1:
		ip := make([]byte, 4)
		_, _ = io.ReadFull(client, ip)
		host = net.IP(ip).String()
	default:
		return
	}
	port := make([]byte, 2)
	_, _ = io.ReadFull(client, port)
	requested <- net.JoinHostPort(host, strconv.Itoa(int(binary.BigEndian.Uint16(port))))
	upstream, err := net.Dial("tcp", backend)
	if err != nil {
		return
	}
	defer upstream.Close()
	_, _ = client.Write([]byte{5, 0, 0, 1, 0, 0, 0, 0, 0, 0})
	go func() { _, _ = io.Copy(upstream, client) }()
	_, _ = io.Copy(client, upstream)
}
