// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package agent

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// 桥接进程不依赖容器：直接用本机 python3 跑，stdin/stdout 接到 attachBoxRelay 上，
// 和 docker exec 时一样。gh 走 unix socket，git 走回环端口加密钥。
func TestBoxRelayBridgeCarriesGHAndGitRequests(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not installed")
	}
	// unix socket 路径有长度上限（macOS 104 字节），t.TempDir 带着测试名太长。
	dir, err := os.MkdirTemp("", "relay")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	base := filepath.Join(dir, "run1")
	seen := make(chan string, 8)
	relay := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		seen <- fmt.Sprintf("%s %s %s %s %s", BoxRelayKindFrom(r.Context()), r.Method, r.Host, r.URL.RequestURI(), body)
		_, _ = io.WriteString(w, strings.Repeat("x", 200<<10))
	})
	var call dockerCall
	stop := attachBoxRelay(&call, "run1", relay)
	cmd := exec.Command(python, "-c", boxRelayBridge, base)
	cmd.Stdin = call.stdin
	cmd.Stdout = call.stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		stop()
	}()

	var port, secret string
	for deadline := time.Now().Add(10 * time.Second); ; {
		if data, err := os.ReadFile(base + ".port"); err == nil {
			if fields := strings.Fields(string(data)); len(fields) == 2 {
				port, secret = fields[0], fields[1]
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("bridge did not write its port")
		}
		time.Sleep(20 * time.Millisecond)
	}
	config, err := os.ReadFile(filepath.Join(base+".gh", "config.yml"))
	if err != nil || !strings.Contains(string(config), "http_unix_socket: "+base+".sock") {
		t.Fatalf("gh config = %q, %v", config, err)
	}
	if info, err := os.Stat(base + ".sock"); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("socket must be private: %v %v", info, err)
	}

	// gh 的做法：TLS 也拨到这个 socket，实际发的是明文 HTTP。
	gh := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", base+".sock")
	}}}
	for i := 0; i < 2; i++ {
		resp, err := gh.Post("http://api.github.com/repos/o/r/pulls", "application/json", strings.NewReader(`{"title":"t"}`))
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if len(body) != 200<<10 {
			t.Fatalf("response body length = %d", len(body))
		}
		if got := <-seen; got != `gh POST api.github.com /repos/o/r/pulls {"title":"t"}` {
			t.Fatalf("gh request = %q", got)
		}
	}

	resp, err := http.Get("http://127.0.0.1:" + port + "/" + secret + "/o/r.git/info/refs?service=git-upload-pack")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	if got := <-seen; got != "git GET github.com /o/r.git/info/refs?service=git-upload-pack " {
		t.Fatalf("git request = %q", got)
	}

	// 别的范围连得上回环端口，但不知道密钥。
	for _, path := range []string{"/o/r.git/info/refs", "/" + secret + "x/o/r.git/info/refs", "/" + secret[:10] + "/o/r"} {
		resp, err := http.Get("http://127.0.0.1:" + port + path)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("%s without the secret = %d", path, resp.StatusCode)
		}
	}
	select {
	case got := <-seen:
		t.Fatalf("a request without the secret reached the relay: %q", got)
	default:
	}
}

// 包装脚本里中继那一支：密钥不能出现在命令行参数里，命令拿到 gh/git 的环境变量。
func TestBoxExecScriptRelayBranchKeepsSecretOffArgv(t *testing.T) {
	for _, want := range []string{
		`read -r rp rs < "$rd/$1.port"`,
		`GIT_CONFIG_KEY_0="url.http://127.0.0.1:$rp/$rs/.insteadOf" GIT_CONFIG_VALUE_0=https://github.com/`,
		`GH_CONFIG_DIR="$rd/$1.gh"`,
		`python3 -c "${10}" "$rd/$1" <&3 &`,
	} {
		if !strings.Contains(boxExecScript, want) {
			t.Fatalf("boxExecScript lacks %q", want)
		}
	}
}
