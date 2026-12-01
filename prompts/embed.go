package prompts

import _ "embed"

//go:embed SOUL.md
var Soul string

//go:embed AGENTS.md
var Agents string

//go:embed TOOLS.md
var Tools string

//go:embed BACKGROUND_REVIEW.md
var BackgroundReview string

//go:embed BACKGROUND_MEMORY.md
var BackgroundMemory string

//go:embed BACKGROUND_SKILLS.md
var BackgroundSkills string

//go:embed skills/lili-agent/SKILL.md
var LiliSkill []byte
