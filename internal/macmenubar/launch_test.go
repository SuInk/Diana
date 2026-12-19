// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package macmenubar

import "testing"

func testEnv(executable string, args []string, env map[string]string, existing ...string) Environment {
	files := map[string]bool{}
	for _, path := range existing {
		files[path] = true
	}
	return Environment{
		GOOS:       "darwin",
		Executable: executable,
		Args:       args,
		Getenv:     func(key string) string { return env[key] },
		Exists:     func(path string) bool { return files[path] },
	}
}

func TestDetectLaunch(t *testing.T) {
	const app = "/Applications/Diana.app/Contents/MacOS/diana"
	cases := []struct {
		name string
		env  Environment
		want LaunchMode
	}{
		{"finder double click", testEnv(app, nil, nil), LaunchMenuBar},
		{"old launch services argument", testEnv(app, []string{"-psn_0_12345"}, nil), LaunchMenuBar},
		{"subcommand from terminal", testEnv(app, []string{"passwd"}, nil), LaunchServer},
		{"explicit config", testEnv(app, []string{"--config", "x.yaml"}, nil), LaunchServer},
		{"launchd service", testEnv(app, nil, map[string]string{"DIANA_SERVICE_MANAGER": "launchd"}), LaunchServer},
		{"bare program", testEnv("/usr/local/bin/diana", nil, nil), LaunchServer},
		{"one-click install directory", testEnv("/opt/demo/.diana/Diana.app/Contents/MacOS/diana", nil, nil, "/opt/demo/.diana/.installed-version"), LaunchInstalledConsole},
	}
	for _, tc := range cases {
		if got := DetectLaunch(tc.env); got != tc.want {
			t.Errorf("%s: DetectLaunch = %v, want %v", tc.name, got, tc.want)
		}
	}
	linux := testEnv(app, nil, nil)
	linux.GOOS = "linux"
	if got := DetectLaunch(linux); got != LaunchServer {
		t.Errorf("linux: DetectLaunch = %v, want LaunchServer", got)
	}
}

func TestStandaloneBundle(t *testing.T) {
	if !StandaloneBundle(testEnv("/Applications/Diana.app/Contents/MacOS/diana", []string{"passwd"}, nil)) {
		t.Error("subcommands of a standalone Diana.app must use its data directory")
	}
	if StandaloneBundle(testEnv("/opt/demo/.diana/Diana.app/Contents/MacOS/diana", nil, nil, "/opt/demo/.diana/.installed-version")) {
		t.Error("the one-click install keeps its own data beside the bundle")
	}
	if StandaloneBundle(testEnv("/usr/local/bin/diana", nil, nil)) {
		t.Error("a bare program is not a bundle")
	}
}

func TestBundlePath(t *testing.T) {
	if got := BundlePath("/Applications/Diana.app/Contents/MacOS/diana"); got != "/Applications/Diana.app" {
		t.Fatalf("BundlePath = %q", got)
	}
	if got := BundlePath("/opt/diana/diana"); got != "" {
		t.Fatalf("BundlePath outside a bundle = %q", got)
	}
}
