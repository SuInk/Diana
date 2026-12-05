// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package browserbox

import (
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/SuInk/diana/internal/termux"
)

// 用系统自带的小程序代替 Chrome 跑同一套 Seatbelt 规则：程序目录换成 /bin，
// 逐项检查文件、网络和执行限制，每项都配一个放行的对照。
func TestOuterSandboxProfileConfinesProcess(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("这是 macOS 的 Seatbelt 测试；Linux 见 TestOuterSandboxBubblewrapConfinesProcess")
	}
	if _, err := exec.LookPath("sandbox-exec"); err != nil {
		t.Skip("没有 sandbox-exec")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	homeDir, err := os.MkdirTemp(home, ".diana-outer-sandbox-test-")
	if err != nil {
		t.Skipf("家目录不可写：%v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(homeDir) })
	homeSecret := filepath.Join(homeDir, "secret")
	writeFile(t, homeSecret, "home-secret")

	// 数据目录放在 t.TempDir()（macOS 上在 /var/folders 里），顺带证明临时目录的写权限
	// 不会把数据目录放出来。
	dataRoot := t.TempDir()
	dataSecret := filepath.Join(dataRoot, "config.json")
	writeFile(t, dataSecret, "data-secret")
	profileRoot := filepath.Join(dataRoot, "sandbox-browsers", "alice")
	tmpDir := t.TempDir()
	if err := os.MkdirAll(profileRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	ownFile := filepath.Join(profileRoot, "own")
	writeFile(t, ownFile, "own")

	proxy := listen(t)
	other := listen(t)
	setOuterLevelForTest(t, OuterSandboxSeatbelt)
	box, err := newOuterSandbox(dataRoot, profileRoot, "http://"+proxy)
	if err != nil {
		t.Fatal(err)
	}
	run := func(program string, args ...string) error {
		t.Helper()
		boxed, err := box.wrap(program, args, tmpDir, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer boxed.release()
		// wrap 会补 --no-sandbox，给 Chrome 用；这里的小程序不认，去掉。
		wrapped := boxed.args[:len(boxed.args)-1]
		return exec.Command(boxed.program, wrapped...).Run()
	}

	cases := []struct {
		name  string
		allow bool
		err   error
	}{
		{"读自己的目录", true, run("/bin/cat", ownFile)},
		{"写自己的目录", true, run("/bin/sh", "-c", "echo x > "+filepath.Join(profileRoot, "new"))},
		{"写自己的临时目录", true, run("/bin/sh", "-c", "echo x > "+filepath.Join(tmpDir, "new"))},
		{"读家目录", false, run("/bin/cat", homeSecret)},
		{"读 Diana 数据目录", false, run("/bin/cat", dataSecret)},
		{"写到数据目录外的系统位置", false, run("/bin/sh", "-c", "echo x > /private/tmp/diana-outer-sandbox-"+strconv.Itoa(os.Getpid()))},
		{"连代理", true, run("/bin/bash", "-c", "exec 3<>/dev/tcp/127.0.0.1/"+port(proxy))},
		{"连本机别的端口", false, run("/bin/bash", "-c", "exec 3<>/dev/tcp/127.0.0.1/"+port(other))},
		{"执行别的程序", false, run("/bin/sh", "-c", "/usr/bin/true")},
	}
	_ = os.Remove("/private/tmp/diana-outer-sandbox-" + strconv.Itoa(os.Getpid()))
	for _, c := range cases {
		if c.allow && c.err != nil {
			t.Errorf("%s：应当放行，却失败了：%v", c.name, c.err)
		}
		if !c.allow && c.err == nil {
			t.Errorf("%s：应当拦住，却成功了", c.name)
		}
	}
}

func TestOuterSandboxOnlyWrapsWhenConfigured(t *testing.T) {
	var none *outerSandbox
	boxed, err := none.wrap("/chrome", []string{"--a"}, t.TempDir(), nil)
	if err != nil || boxed.program != "/chrome" || strings.Join(boxed.args, " ") != "--a" {
		t.Fatalf("nil sandbox changed the launch: %q %q %v", boxed.program, boxed.args, err)
	}
	if got := boxed.cdpEndpoint("http://127.0.0.1:9"); got != "http://127.0.0.1:9" {
		t.Fatalf("nil sandbox rewrote the endpoint: %s", got)
	}
	// 最后一级只有 Chrome 自带的沙箱：不套外层，照常启动。
	setOuterLevelForTest(t, OuterSandboxNone)
	box, err := newOuterSandbox(t.TempDir(), t.TempDir(), "http://127.0.0.1:1")
	if box != nil || err != nil {
		t.Fatalf("none 档不该套外层：%v %v", box, err)
	}
	for _, tier := range []string{OuterSandboxSeatbelt, OuterSandboxBubblewrap, OuterSandboxLandlock, OuterSandboxLandlockFS} {
		setOuterLevelForTest(t, tier)
		box, err := newOuterSandbox(t.TempDir(), t.TempDir(), "http://127.0.0.1:1")
		if err != nil || box == nil || box.tier != tier {
			t.Fatalf("%s 档：%v %v", tier, box, err)
		}
		want := tier == OuterSandboxSeatbelt || tier == OuterSandboxBubblewrap
		if box.disablesChromeSandbox() != want {
			t.Fatalf("%s 档关 Chrome 沙箱 = %v", tier, !want)
		}
	}
}

// 真试跑一次：每个平台都得出一个层级，Windows 和 Termux 是 none，macOS 是 Seatbelt。
func TestOuterSandboxLevelProbesThisMachine(t *testing.T) {
	tier, reason := probeOuterSandbox()
	t.Logf("这台机器：%s（%s）", tier, reason)
	switch {
	case runtime.GOOS == "darwin":
		if tier != OuterSandboxSeatbelt {
			t.Fatalf("macOS 上应当是 Seatbelt，得到 %s（%s）", tier, reason)
		}
	case runtime.GOOS == "linux" && !termux.Detected():
		if tier == "" {
			t.Fatal("Linux 上没得出层级")
		}
		if want := os.Getenv("DIANA_EXPECT_OUTER_SANDBOX"); want != "" && tier != want {
			t.Fatalf("应当是 %s，得到 %s（%s）", want, tier, reason)
		}
	default:
		if tier != OuterSandboxNone {
			t.Fatalf("%s 上应当是 none，得到 %s", runtime.GOOS, tier)
		}
	}
}

func setOuterLevelForTest(t *testing.T, tier string) {
	t.Helper()
	previous := outerLevelOverride
	outerLevelOverride = func() string { return tier }
	t.Cleanup(func() { outerLevelOverride = previous })
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func listen(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			_ = conn.Close()
		}
	}()
	return listener.Addr().String()
}

func port(hostport string) string {
	_, p, _ := net.SplitHostPort(hostport)
	return p
}

// Termux 没有可用的系统沙箱，只用最后一级，浏览器照常起。
func TestOuterSandboxSkipsTermux(t *testing.T) {
	if runtime.GOOS == "darwin" {
		t.Skip("macOS 不会是 Termux")
	}
	t.Setenv("PREFIX", "/data/data/com.termux/files/usr")
	if tier, _ := probeOuterSandbox(); tier != OuterSandboxNone {
		t.Fatalf("Termux 上应当是 none，得到 %s", tier)
	}
}
