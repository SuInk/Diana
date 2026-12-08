package agent

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 工具短名化之前按旧名写进覆盖文件的档位，读出来要换成新名；新旧都在时以新名为准，
// 保存一次之后磁盘上也只剩新名。
func TestExtensionOverridesRenameLegacyToolNames(t *testing.T) {
	root := t.TempDir()
	path := extensionOverridePath(root)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	raw := `{"bot":{"residency:list":true,"resident:tool:read_file":true,"resident:tool:run_command":true,"resident:tool:bash":false,"members:tool:write_file":true,"mcp:demo":false}}`
	if err := os.WriteFile(path, []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}
	values, err := LoadExtensionOverrides(root, "bot")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{"residency:list": true, "resident:tool:read": true, "resident:tool:bash": false, "members:tool:write": true, "mcp:demo": false}
	if len(values) != len(want) {
		t.Fatalf("values = %v", values)
	}
	for key, value := range want {
		if got, ok := values[key]; !ok || got != value {
			t.Fatalf("%s = %v (present %v), all = %v", key, got, ok, values)
		}
	}
	if err := saveExtensionOverride(root, "bot", "mcp:other", true); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, legacy := range []string{"read_file", "run_command", "write_file"} {
		if strings.Contains(string(data), legacy) {
			t.Fatalf("legacy name %q still on disk: %s", legacy, data)
		}
	}
}
