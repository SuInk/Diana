// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/SuInk/diana/scripts"
)

func TestHandleCLILeavesServerArgumentsAlone(t *testing.T) {
	handled, err := handleCLI([]string{"--config", "config.yaml"})
	if err != nil || handled {
		t.Fatalf("handleCLI() = (%v, %v), want (false, nil)", handled, err)
	}
}

func TestHandleCLIRejectsUnknownUninstallOptionBeforeLookingForScript(t *testing.T) {
	handled, err := handleCLI([]string{"uninstall", "--everything"})
	if !handled || err == nil {
		t.Fatalf("handleCLI() = (%v, %v), want handled error", handled, err)
	}
}

func TestWindowsUninstallArgs(t *testing.T) {
	got := windowsUninstallArgs([]string{"--purge", "-y"})
	want := []string{"-Purge", "-Yes"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("windowsUninstallArgs() = %#v, want %#v", got, want)
	}
}

func TestUninstallScriptUsesEmbeddedCopyForOneClickInstallations(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	for _, tc := range []struct {
		goos, ext string
		want      []byte
		marker    string
	}{
		{"windows", ".ps1", scripts.UninstallPowerShell, "$InstallDir"},
		{"linux", ".sh", scripts.UninstallShell, "DIANA_INSTALL_DIR"},
		{"android", ".sh", scripts.UninstallShell, "DIANA_INSTALL_DIR"},
	} {
		root := t.TempDir()
		if _, _, err := uninstallScript(tc.goos, root); err == nil || !strings.Contains(err.Error(), "one-click installations") {
			t.Fatalf("%s: uninstallScript() without marker error = %v", tc.goos, err)
		}
		if err := os.WriteFile(filepath.Join(root, ".installed-version"), []byte("v0.9.1\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		script, staged, err := uninstallScript(tc.goos, root)
		if err != nil {
			t.Fatal(err)
		}
		got, err := os.ReadFile(script)
		_ = os.Remove(script)
		if err != nil {
			t.Fatal(err)
		}
		if !staged || filepath.Ext(script) != tc.ext || !bytes.Equal(got, tc.want) || !bytes.Contains(got, []byte(tc.marker)) {
			t.Fatalf("%s: staged uninstall script %s does not match the embedded one", tc.goos, script)
		}
	}
}

func TestUninstallScriptFallsBackToPackagedScriptForManualDeployments(t *testing.T) {
	root := t.TempDir()
	packaged := filepath.Join(root, "uninstall.sh")
	if err := os.WriteFile(packaged, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	script, staged, err := uninstallScript("darwin", root)
	if err != nil || staged || script != packaged {
		t.Fatalf("uninstallScript() = (%q, %v, %v), want packaged script", script, staged, err)
	}
	if _, _, err := uninstallScript("windows", root); err == nil {
		t.Fatal("windows must not run a script found beside a manually launched program")
	}
}

func TestUninstallCommandPassesInstallDirectory(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("PowerShell receives -InstallDir as an argument")
	}
	cmd := uninstallCommand("/tmp/diana-uninstall-1.sh", "/opt/diana", []string{"--yes"})
	if !reflect.DeepEqual(cmd.Args, []string{"/bin/sh", "/tmp/diana-uninstall-1.sh", "--yes"}) {
		t.Fatalf("args = %#v", cmd.Args)
	}
	if !slices.Contains(cmd.Env, "DIANA_INSTALL_DIR=/opt/diana") {
		t.Fatal("uninstall command must pass the install directory")
	}
}

func TestCLIHelpListsCommands(t *testing.T) {
	var output strings.Builder
	printCLIHelp(&output)
	for _, command := range []string{"logs", "passwd", "uninstall", "version", "help"} {
		if !strings.Contains(output.String(), command) {
			t.Fatalf("help output does not contain %q: %s", command, output.String())
		}
	}
}
