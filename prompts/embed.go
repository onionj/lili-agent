package prompts

import _ "embed"

//go:embed SOUL.md
var Soul string

//go:embed AGENTS.md
var Agents string

//go:embed TOOLS.md
var Tools string

//go:embed skills/lili-agent/SKILL.md
var LiliSkill []byte
