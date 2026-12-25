package memory

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/luminyra/amber"
)

// WriteSkill turns a remembered lesson into a skill that the project package
// loads: the file SKILL.md in a new directory of dir, such as .keel/skills,
// named after the key. It returns the file's path, and fails if the
// directory exists. Edit the file before relying on it.
func WriteSkill(dir string, e amber.Entry) (string, error) {
	if e.Kind != Lesson {
		return "", fmt.Errorf("memory: %s is a %s; only a lesson becomes a skill", e.Key, e.Kind)
	}
	name := strings.Trim(unsafeKey.ReplaceAllString(e.Key, "-"), "-")
	if name == "" {
		return "", fmt.Errorf("memory: %q cannot name a skill", e.Key)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	dir = filepath.Join(dir, name)
	if err := os.Mkdir(dir, 0o755); err != nil {
		return "", err
	}
	first, _, _ := strings.Cut(e.Text, "\n")
	description := strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(clip(oneLine(first), 200))
	path := filepath.Join(dir, "SKILL.md")
	return path, os.WriteFile(path, fmt.Appendf(nil, "---\nname: %s\ndescription: \"%s\"\n---\n\n%s\n", name, description, e.Text), 0o644)
}
