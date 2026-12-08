package assistant

import (
	"github.com/SuInk/diana/model/agent"
	botprotocol "github.com/SuInk/diana/skills/bot-protocol"
)

func (r *Runtime) botProtocolBuiltinSkills(event MessageEvent) []agent.SkillMetadata {
	skills := r.platformInterfaceBuiltinSkills(event)
	return append(skills, agent.SkillMetadata{
		Name: "bot-protocol", Description: "群资料查询和平台操作交给协议工具，Diana 设置和脱敏诊断交给 bot_config。",
		ShortDescription: "平台群操作与 Diana 配置", Path: "builtin://bot-protocol/SKILL.md", Source: "builtin:bot-protocol", Content: botprotocol.Markdown(),
	})
}
