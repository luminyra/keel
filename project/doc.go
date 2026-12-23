// Package project turns a working directory into what an agent needs to
// know about it: the instruction files of the project (AGENTS.md and
// CLAUDE.md), the skills it can load, and a system prompt that combines
// them with a short description of the environment.
//
// # Instructions
//
// [Instructions] finds the project root, the nearest ancestor that holds a
// marker such as .git, and collects one instruction file per directory from
// the root down to the working directory: AGENTS.override.md, AGENTS.md or
// CLAUDE.md, whichever exists first, plus AGENTS.local.md and
// CLAUDE.local.md. A global file comes first: ~/.keel/AGENTS.md, or
// ~/.claude/CLAUDE.md when there is no keel one. Lines may import other
// files with @path; imports are followed up to four levels deep, outside
// code blocks, and each file is read once. [InstructionOptions].Skip leaves
// out files, such as those the permission rules deny. The total is capped at 32 KiB.
//
// # Skills
//
// A skill is a directory with a SKILL.md file whose frontmatter names and
// describes it, following the Agent Skills convention that Claude Code
// uses. [Skills] reads them from a list of directories; [DefaultSkillDirs]
// is .keel/skills and .claude/skills in the project, then the same in the
// home directory, so skills are shared with Claude Code. Only the names and
// descriptions go into the system prompt; the model loads a skill's body
// with the tool [SkillTool] returns when a task calls for it.
//
// # System prompt
//
// [SystemPrompt] assembles the base prompt, the environment, the
// instructions and the list of skills in a fixed order, so that the prompt
// stays the same between requests and providers can cache it. [Load] does
// all three steps for a directory.
package project
