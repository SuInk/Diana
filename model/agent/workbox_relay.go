// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package agent

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
)

// 工作区命令的 GitHub 中继。
//
// 令牌不进容器：同一个群的人共用一个 uid 和 HOME，放进环境变量或配置文件，别人留下的
// 后台进程、改过的 .bashrc 都能拿走。容器防火墙又拦着宿主机，命令连不回 Diana。
// 所以每条命令开一个桥接进程，借这次 docker exec 的 stdin/stdout 和宿主机说话：
//
//   - gh 读 GH_CONFIG_DIR 里的 http_unix_socket，把明文 HTTP 发到范围目录 0700 里的
//     unix socket（go-gh 的 newUnixDomainSocketRoundTripper 连 TLS 也走这个 socket，
//     不做握手）；
//   - git 的 https://github.com/ 改写到 127.0.0.1 上的临时端口，路径前缀是只有这次
//     命令知道的密钥。回环是整个容器共用的，别的范围连得上端口，但拿不到密钥。
//
// 两路连接都在 stdout 上分帧送到宿主机，交给 relay 处理：由它核对发言者的授权、
// 换上真正的令牌再发往 GitHub。命令跑完桥接进程就退出，令牌始终只在宿主机上。

// BoxRelayKind 是中继连接从哪一路来的。
type BoxRelayKind string

const (
	BoxRelayGH  BoxRelayKind = "gh"
	BoxRelayGit BoxRelayKind = "git"
)

type boxRelayKindKey struct{}

// BoxRelayKindFrom 取中继请求来自 gh 还是 git。
func BoxRelayKindFrom(ctx context.Context) BoxRelayKind {
	kind, _ := ctx.Value(boxRelayKindKey{}).(BoxRelayKind)
	return kind
}

// WithBoxRelayKind 给请求标上来源，测试中继处理器时用。
func WithBoxRelayKind(ctx context.Context, kind BoxRelayKind) context.Context {
	return context.WithValue(ctx, boxRelayKindKey{}, kind)
}

// ExecWithRelay 和 Exec 一样跑命令，同时把 gh/git 访问 GitHub 的请求交给 relay。
func (b *WorkBox) ExecWithRelay(ctx context.Context, command string, timeout time.Duration, relay http.Handler) (BoxExecResult, error) {
	return b.exec(ctx, command, timeout, relay)
}

// RunBoxCommandWithRelay 是带 GitHub 中继的 RunBoxCommandForBot。
func RunBoxCommandWithRelay(ctx context.Context, b *WorkBox, command string, timeout time.Duration, botID string, relay http.Handler) (string, error) {
	return runBoxCommand(ctx, b, command, timeout, botID, relay)
}

const (
	boxRelayOpen  = 1
	boxRelayData  = 2
	boxRelayClose = 3
	// 单帧上限：桥接进程每次最多读 64 KiB。
	boxRelayMaxFrame = 1 << 20
)

// boxRelayBridge 是容器里的桥接进程，作为 python3 -c 的程序。argv[1] 是范围目录里
// 这次命令的文件前缀。stdin 第一行是宿主机给的密钥，之后都是帧。
const boxRelayBridge = `import os, socket, struct, sys, threading
base = sys.argv[1]
inp, out = sys.stdin.buffer, sys.stdout.buffer
secret = inp.readline().strip().decode()
lock, conns, nxt = threading.Lock(), {}, [0]
def send(cid, kind, data=b""):
    with lock:
        out.write(struct.pack(">IBI", cid, kind, len(data)) + data); out.flush()
def pump(cid, c, tag):
    send(cid, 1, tag)
    try:
        while True:
            d = c.recv(65536)
            if not d: break
            send(cid, 2, d)
    except OSError: pass
    send(cid, 3)
def serve(srv, tag):
    while True:
        c, _ = srv.accept()
        with lock:
            nxt[0] += 1; cid = nxt[0]; conns[cid] = c
        threading.Thread(target=pump, args=(cid, c, tag), daemon=True).start()
gh = base + ".gh"
os.makedirs(gh, mode=0o700, exist_ok=True)
sock = base + ".sock"
try: os.unlink(sock)
except OSError: pass
u = socket.socket(socket.AF_UNIX); u.bind(sock); os.chmod(sock, 0o600); u.listen(16)
t = socket.socket(); t.bind(("127.0.0.1", 0)); t.listen(16)
with open(os.path.join(gh, "config.yml"), "w") as f:
    f.write("version: 1\nhttp_unix_socket: " + sock + "\ngit_protocol: https\nprompt: disabled\n")
threading.Thread(target=serve, args=(u, b"gh"), daemon=True).start()
threading.Thread(target=serve, args=(t, b"git"), daemon=True).start()
tmp = base + ".port.tmp"
with open(tmp, "w") as f: f.write("%d %s\n" % (t.getsockname()[1], secret))
os.replace(tmp, base + ".port")
def readn(n):
    b = b""
    while len(b) < n:
        d = inp.read(n - len(b))
        if not d: os._exit(0)
        b += d
    return b
while True:
    cid, kind, n = struct.unpack(">IBI", readn(9))
    data = readn(n) if n else b""
    with lock: c = conns.get(cid)
    if c is None: continue
    try:
        if kind == 2: c.sendall(data)
        elif kind == 3:
            with lock: conns.pop(cid, None)
            c.shutdown(socket.SHUT_RDWR); c.close()
    except OSError: pass
`

// attachBoxRelay 接上 call 的 stdin/stdout，返回收尾函数：docker exec 结束后调用。
func attachBoxRelay(call *dockerCall, _ string, relay http.Handler) func() {
	secret := randomRelaySecret()
	// stdin 用系统管道：exec 直接把 fd 交给子进程，不起复制协程。换成 io.Pipe 的话，
	// cmd.Wait 要等那个协程读到 EOF，而它要等这里收尾时才关，docker exec 结束后就卡死。
	inReader, inWriter, err := os.Pipe()
	if err != nil {
		return func() {}
	}
	outReader, outWriter := io.Pipe()
	call.stdin = inReader
	call.stdout = outWriter
	mux := &boxRelayMux{
		w:      inWriter,
		conns:  map[uint32]*boxRelayConn{},
		accept: make(chan net.Conn),
		done:   make(chan struct{}),
	}
	// io.Pipe 要等 docker 开始读才写得进去，不能在这里同步写。
	go func() {
		defer recoverGoroutinePanic("box_relay_secret")
		_ = mux.writeRaw([]byte(secret + "\n"))
	}()
	server := &http.Server{
		Handler:           boxRelaySecretGate(secret, relay),
		ReadHeaderTimeout: 30 * time.Second,
		ConnContext: func(ctx context.Context, c net.Conn) context.Context {
			if rc, ok := c.(*boxRelayConn); ok {
				ctx = context.WithValue(ctx, boxRelayKindKey{}, rc.kind)
			}
			return ctx
		},
	}
	go func() {
		defer recoverGoroutinePanic("box_relay_serve")
		_ = server.Serve(mux)
	}()
	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		defer recoverGoroutinePanic("box_relay_read")
		mux.readLoop(bufio.NewReader(outReader))
		// 帧坏了提前退出时也要把 stdout 读空，否则 docker exec 的输出复制卡住，命令收不了尾。
		_, _ = io.Copy(io.Discard, outReader)
	}()
	return func() {
		_ = outWriter.Close()
		<-readDone
		_ = server.Close()
		_ = mux.Close()
		_ = inWriter.Close()
		_ = inReader.Close()
	}
}

func randomRelaySecret() string {
	var buf [24]byte
	if _, err := rand.Read(buf[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(buf[:])
}

// boxRelaySecretGate 只放行带着本次密钥的 git 请求，并把密钥前缀去掉。gh 那一路走
// 0700 目录里的 unix socket，本来就只有这个范围进得去。
func boxRelaySecretGate(secret string, next http.Handler) http.Handler {
	prefix := "/" + secret
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if BoxRelayKindFrom(r.Context()) == BoxRelayGit {
			rest, ok := strings.CutPrefix(r.URL.Path, prefix)
			if !ok || rest != "" && !strings.HasPrefix(rest, "/") {
				http.Error(w, "forbidden", http.StatusForbidden)
				return
			}
			r.URL.Path = rest
			r.URL.RawPath = ""
			r.Host = "github.com"
		}
		next.ServeHTTP(w, r)
	})
}

// boxRelayMux 把 stdout 上的帧拆成一条条虚拟连接，作为 http.Server 的 Listener。
type boxRelayMux struct {
	wmu    sync.Mutex
	w      io.Writer
	mu     sync.Mutex
	conns  map[uint32]*boxRelayConn
	accept chan net.Conn
	done   chan struct{}
	once   sync.Once
}

func (m *boxRelayMux) Accept() (net.Conn, error) {
	select {
	case c := <-m.accept:
		return c, nil
	case <-m.done:
		return nil, net.ErrClosed
	}
}

func (m *boxRelayMux) Close() error {
	m.once.Do(func() {
		close(m.done)
		m.mu.Lock()
		for _, c := range m.conns {
			c.remoteClosed()
		}
		m.mu.Unlock()
	})
	return nil
}

func (m *boxRelayMux) Addr() net.Addr { return boxRelayAddr{} }

func (m *boxRelayMux) writeRaw(data []byte) error {
	m.wmu.Lock()
	defer m.wmu.Unlock()
	_, err := m.w.Write(data)
	return err
}

func (m *boxRelayMux) writeFrame(id uint32, kind byte, data []byte) error {
	var head [9]byte
	binary.BigEndian.PutUint32(head[:4], id)
	head[4] = kind
	binary.BigEndian.PutUint32(head[5:], uint32(len(data)))
	m.wmu.Lock()
	defer m.wmu.Unlock()
	if _, err := m.w.Write(head[:]); err != nil {
		return err
	}
	if len(data) > 0 {
		_, err := m.w.Write(data)
		return err
	}
	return nil
}

func (m *boxRelayMux) readLoop(r *bufio.Reader) {
	defer m.Close()
	var head [9]byte
	for {
		if _, err := io.ReadFull(r, head[:]); err != nil {
			return
		}
		id := binary.BigEndian.Uint32(head[:4])
		kind := head[4]
		n := binary.BigEndian.Uint32(head[5:])
		if n > boxRelayMaxFrame {
			return
		}
		data := make([]byte, n)
		if _, err := io.ReadFull(r, data); err != nil {
			return
		}
		switch kind {
		case boxRelayOpen:
			relayKind := BoxRelayKind(data)
			if relayKind != BoxRelayGH && relayKind != BoxRelayGit {
				_ = m.writeFrame(id, boxRelayClose, nil)
				continue
			}
			c := newBoxRelayConn(m, id, relayKind)
			m.mu.Lock()
			m.conns[id] = c
			m.mu.Unlock()
			select {
			case m.accept <- c:
			case <-m.done:
				return
			}
		case boxRelayData:
			m.mu.Lock()
			c := m.conns[id]
			m.mu.Unlock()
			if c != nil {
				c.push(data)
			}
		case boxRelayClose:
			m.mu.Lock()
			c := m.conns[id]
			delete(m.conns, id)
			m.mu.Unlock()
			if c != nil {
				c.remoteClosed()
			}
		}
	}
}

type boxRelayAddr struct{}

func (boxRelayAddr) Network() string { return "diana-relay" }
func (boxRelayAddr) String() string  { return "box" }

// boxRelayConn 是一条虚拟连接。容器发来的数据先进队列，读的一方慢也不挡住别的连接。
type boxRelayConn struct {
	mux    *boxRelayMux
	id     uint32
	kind   BoxRelayKind
	mu     sync.Mutex
	cond   *sync.Cond
	buf    []byte
	eof    bool
	closed bool
}

func newBoxRelayConn(m *boxRelayMux, id uint32, kind BoxRelayKind) *boxRelayConn {
	c := &boxRelayConn{mux: m, id: id, kind: kind}
	c.cond = sync.NewCond(&c.mu)
	return c
}

func (c *boxRelayConn) push(data []byte) {
	c.mu.Lock()
	c.buf = append(c.buf, data...)
	c.mu.Unlock()
	c.cond.Broadcast()
}

func (c *boxRelayConn) remoteClosed() {
	c.mu.Lock()
	c.eof = true
	c.mu.Unlock()
	c.cond.Broadcast()
}

func (c *boxRelayConn) Read(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for len(c.buf) == 0 && !c.eof && !c.closed {
		c.cond.Wait()
	}
	if c.closed {
		return 0, net.ErrClosed
	}
	if len(c.buf) == 0 {
		return 0, io.EOF
	}
	n := copy(p, c.buf)
	c.buf = c.buf[n:]
	return n, nil
}

func (c *boxRelayConn) Write(p []byte) (int, error) {
	c.mu.Lock()
	closed := c.closed
	c.mu.Unlock()
	if closed {
		return 0, net.ErrClosed
	}
	written := 0
	for len(p) > 0 {
		chunk := p[:min(len(p), 64<<10)]
		if err := c.mux.writeFrame(c.id, boxRelayData, chunk); err != nil {
			return written, err
		}
		written += len(chunk)
		p = p[len(chunk):]
	}
	return written, nil
}

func (c *boxRelayConn) Close() error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil
	}
	c.closed = true
	c.mu.Unlock()
	c.cond.Broadcast()
	c.mux.mu.Lock()
	delete(c.mux.conns, c.id)
	c.mux.mu.Unlock()
	if err := c.mux.writeFrame(c.id, boxRelayClose, nil); err != nil && !errors.Is(err, io.ErrClosedPipe) {
		return err
	}
	return nil
}

func (c *boxRelayConn) LocalAddr() net.Addr              { return boxRelayAddr{} }
func (c *boxRelayConn) RemoteAddr() net.Addr             { return boxRelayAddr{} }
func (c *boxRelayConn) SetDeadline(time.Time) error      { return nil }
func (c *boxRelayConn) SetReadDeadline(time.Time) error  { return nil }
func (c *boxRelayConn) SetWriteDeadline(time.Time) error { return nil }
