package agent

import "strings"

// legacyToolRenames 是 2026-12 工具短名化之前的叫法。工具注册表已经不认这些旧名，
// 但 .diana/extension-overrides.json 里按旧名写过的档位（resident:tool:read_file 之类）
// 还在磁盘上，读的时候换成新名，下次保存就以新名落盘。
//
// 升级兼容代码，2026-12 加入，按约定保留 6 个月。
var legacyToolRenames = map[string]string{
	"run_command": "bash",
	"box_reset":   "sh_reset",
	"read_file":   "read",
	"write_file":  "write",
	"edit_file":   "edit",
}

// renameLegacyToolKeys 把一台机器人覆盖表里带旧工具名的键换成新名。新旧两个键都在时
// 以新名那一条为准。
func renameLegacyToolKeys(values map[string]bool) {
	for key, value := range values {
		renamed, ok := renameLegacyToolKey(key)
		if !ok {
			continue
		}
		delete(values, key)
		if _, exists := values[renamed]; !exists {
			values[renamed] = value
		}
	}
}

func renameLegacyToolKey(key string) (string, bool) {
	prefix := ""
	rest := key
	for _, p := range []string{residentOverridePrefix, memberOverridePrefix} {
		if strings.HasPrefix(rest, p) {
			prefix, rest = p, strings.TrimPrefix(rest, p)
			break
		}
	}
	if !strings.HasPrefix(rest, toolResidentPrefix) {
		return "", false
	}
	renamed, ok := legacyToolRenames[strings.TrimPrefix(rest, toolResidentPrefix)]
	if !ok {
		return "", false
	}
	return prefix + toolResidentPrefix + renamed, true
}
