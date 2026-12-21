// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package agent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/SuInk/diana/internal/procgroup"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// mcpStdioTransport 用 IOTransport 驱动本地 stdio 子进程，同时做两层保护：
//  1. 许多社区 MCP 服务（npx、dotenv、调试版脚本）会在 stdout 打启动横幅或普通日志，
//     标准 CommandTransport 一旦读到非 JSON 行就判定帧损坏并断开；这里按行识别，只把
//     以 '{' 或 '[' 开头的 JSON-RPC 帧交给协议层，其余杂音转写入 stderr 缓冲留作排障；
//  2. 关闭或握手失败时先关 stdin 等待优雅退出，超时后整组强杀，清掉 npx/uvx 留下的孙进程。
type mcpStdioTransport struct {
	Command           *exec.Cmd
	Stderr            io.Writer
	TerminateDuration time.Duration

	mu       sync.Mutex
	conn     mcpsdk.Connection
	stdin    io.WriteCloser
	filtered *io.PipeReader
	waitDone chan struct{}
	waitOnce sync.Once
	closeErr error
}

func (t *mcpStdioTransport) Connect(ctx context.Context) (mcpsdk.Connection, error) {
	stdout, err := t.Command.StdoutPipe()
	if err != nil {
		return nil, err
	}
	stdin, err := t.Command.StdinPipe()
	if err != nil {
		return nil, err
	}
	if err := t.Command.Start(); err != nil {
		return nil, err
	}
	waitDone := make(chan struct{})
	go func() {
		defer recoverGoroutinePanic("mcp_stdio_wait")
		_ = t.Command.Wait()
		close(waitDone)
	}()

	pr, pw := io.Pipe()
	go func() {
		defer recoverGoroutinePanic("mcp_stdio_stdout_filter")
		pumpFilteredMCPStdout(stdout, pw, t.Stderr)
	}()

	t.mu.Lock()
	t.stdin = stdin
	t.filtered = pr
	t.waitDone = waitDone
	t.mu.Unlock()

	writer := &mcpStdioWriteCloser{
		WriteCloser: stdin,
		onClose:     t.terminateProcess,
	}
	conn, err := (&mcpsdk.IOTransport{Reader: pr, Writer: writer}).Connect(ctx)
	t.mu.Lock()
	t.conn = conn
	t.mu.Unlock()
	if err != nil {
		t.abandon()
		return nil, err
	}
	return conn, nil
}

func (t *mcpStdioTransport) terminateProcess() error {
	t.waitOnce.Do(func() {
		t.mu.Lock()
		stdin := t.stdin
		pr := t.filtered
		waitDone := t.waitDone
		t.mu.Unlock()

		if stdin != nil {
			_ = stdin.Close()
		}
		td := t.TerminateDuration
		if td <= 0 {
			td = 2 * time.Second
		}
		if waitDone != nil {
			timer := time.NewTimer(td)
			select {
			case <-waitDone:
				timer.Stop()
			case <-timer.C:
				_ = procgroup.Kill(t.Command)
				if pr != nil {
					_ = pr.Close()
				}
				select {
				case <-waitDone:
				case <-time.After(td):
				}
			}
		}
		// 即使父进程自己退了，也扫一遍进程组，收掉脱离了 stdin 的孙进程。
		if t.Command != nil {
			_ = procgroup.Kill(t.Command)
		}
		if pr != nil {
			_ = pr.Close()
		}
	})
	return t.closeErr
}

// abandon 在握手失败时立即整组强杀并回收连接。
func (t *mcpStdioTransport) abandon() {
	if t.Command != nil {
		_ = procgroup.Kill(t.Command)
	}
	t.mu.Lock()
	pr := t.filtered
	stdin := t.stdin
	conn := t.conn
	t.mu.Unlock()
	if pr != nil {
		_ = pr.Close()
	}
	if stdin != nil {
		_ = stdin.Close()
	}
	if conn != nil {
		_ = conn.Close()
	}
	_ = t.terminateProcess()
}

type mcpStdioWriteCloser struct {
	io.WriteCloser
	once     sync.Once
	closeErr error
	onClose  func() error
}

func (w *mcpStdioWriteCloser) Close() error {
	w.once.Do(func() {
		_ = w.WriteCloser.Close()
		if w.onClose != nil {
			w.closeErr = w.onClose()
		}
	})
	return w.closeErr
}

// pumpFilteredMCPStdout 按行分流子进程 stdout：
// 去掉首尾空白与 BOM 后是合法 JSON 对象/数组（如 JSON-RPC 帧）的行原样送入协议层；
// 其余非 JSON 行（包括 [dotenv]、[INFO]、启动提示等以 '[' 开头的日志）转写入 stderrSink，不打断会话。
func pumpFilteredMCPStdout(src io.Reader, dst *io.PipeWriter, stderrSink io.Writer) {
	reader := bufio.NewReaderSize(src, 32<<10)
	const maxNoiseLineBytes = 16 << 10
	var lineBuf bytes.Buffer

	for {
		lineBuf.Reset()
		var readErr error
		for {
			chunk, err := reader.ReadSlice('\n')
			if len(chunk) > 0 {
				_, _ = lineBuf.Write(chunk)
			}
			if errors.Is(err, bufio.ErrBufferFull) {
				continue
			}
			readErr = err
			break
		}

		raw := lineBuf.Bytes()
		if len(raw) > 0 {
			trimmed := bytes.TrimSpace(raw)
			trimmed = bytes.TrimPrefix(trimmed, []byte{0xef, 0xbb, 0xbf})
			trimmed = bytes.TrimSpace(trimmed)
			if len(trimmed) > 0 {
				if (trimmed[0] == '{' || trimmed[0] == '[') && json.Valid(trimmed) {
					if raw[len(raw)-1] != '\n' {
						raw = append(raw, '\n')
					}
					if _, werr := dst.Write(raw); werr != nil {
						return
					}
				} else if stderrSink != nil {
					noise := raw
					if len(noise) > maxNoiseLineBytes {
						noise = append([]byte(nil), noise[:maxNoiseLineBytes]...)
					}
					if noise[len(noise)-1] != '\n' {
						noise = append(noise, '\n')
					}
					_, _ = stderrSink.Write(noise)
				}
			}
		}

		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				_ = dst.Close()
			} else {
				_ = dst.CloseWithError(readErr)
			}
			return
		}
	}
}

// resolveMCPStdioWorkDir 解析 stdio 子进程的工作目录：
// 显式配了 cwd 时支持 ~ 展开并相对 workDir 解析；未配 cwd 时，若 Agent 工作目录存在
// 则默认落进 Agent 工作目录，避免子进程跑在 Diana 安装目录里碰运行库或回显相对路径对不上。
func resolveMCPStdioWorkDir(rawCWD, workDir string, allowHomeExpand bool) string {
	cwd := strings.TrimSpace(rawCWD)
	if cwd != "" {
		if allowHomeExpand {
			cwd = expandMCPHomePath(cwd)
		}
		if !filepath.IsAbs(cwd) && strings.TrimSpace(workDir) != "" {
			cwd = filepath.Join(workDir, cwd)
		}
		return filepath.Clean(cwd)
	}
	workDir = strings.TrimSpace(workDir)
	if workDir == "" {
		return ""
	}
	if abs, err := filepath.Abs(workDir); err == nil {
		workDir = abs
	}
	if info, err := os.Stat(workDir); err == nil && info.IsDir() {
		return filepath.Clean(workDir)
	}
	return ""
}

// mcpFileRootURI 把本地绝对目录转成标准 file:// URI 供 MCP Roots 通告给本地 stdio 服务。
func mcpFileRootURI(dir string) string {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return ""
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return ""
	}
	slashed := filepath.ToSlash(abs)
	if runtime.GOOS == "windows" && !strings.HasPrefix(slashed, "/") {
		slashed = "/" + slashed
	}
	u := url.URL{Scheme: "file", Path: slashed}
	return u.String()
}
