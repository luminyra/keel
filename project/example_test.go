package project_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/luminyra/keel/project"
)

func Example() {
	dir, _ := os.MkdirTemp("", "project")
	defer os.RemoveAll(dir)
	_ = os.Mkdir(filepath.Join(dir, ".git"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, "AGENTS.md"), []byte("Run go test ./... before you finish."), 0o644)
	_ = os.MkdirAll(filepath.Join(dir, ".keel", "skills", "release"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, ".keel", "skills", "release", "SKILL.md"),
		[]byte("---\nname: release\ndescription: Tag and publish a release.\n---\n1. Update CHANGELOG.md.\n"), 0o644)

	docs, _ := project.Instructions(dir, project.InstructionOptions{Global: []string{}})
	skills, _ := project.Skills(dir, project.SkillOptions{Global: []string{}})
	prompt := project.SystemPrompt(project.PromptOptions{Dir: dir, Docs: docs, Skills: skills})

	fmt.Println(strings.Contains(prompt, "Run go test ./... before you finish."))
	fmt.Println(strings.Contains(prompt, "- release: Tag and publish a release."))
	fmt.Println(project.SkillTool(skills).Spec().Name)
	// Output:
	// true
	// true
	// Skill
}
