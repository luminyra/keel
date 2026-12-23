package project

import (
	"context"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/luminyra/keel"
)

// Skill is a skill read from a SKILL.md file.
type Skill struct {
	// Name is the skill's name, from the frontmatter or else the name of
	// its directory.
	Name        string
	Description string
	// WhenToUse further describes when the model should load the skill.
	WhenToUse string
	// AllowedTools lists the tools the skill expects, as permission rules
	// such as "Bash(git status *)".
	AllowedTools []string
	// DisableModelInvocation keeps the skill out of the system prompt and
	// the Skill tool; only a person can invoke it.
	DisableModelInvocation bool
	// Dir is the skill's directory and Path its SKILL.md file.
	Dir  string
	Path string
	// Body is the text after the frontmatter.
	Body string
	// Extra holds the other frontmatter keys, with list values joined by
	// commas.
	Extra map[string]string
}

// SkillOptions tune [Skills]. The zero value uses the defaults.
type SkillOptions struct {
	// Project are the directories skills are read from in the project,
	// relative to its root. Nil is .keel/skills and .claude/skills.
	Project []string
	// Global are the user's own directories. Nil is ~/.keel/skills and
	// ~/.claude/skills. An empty, non-nil slice reads none.
	Global []string
	// Markers are the names whose presence marks the project root, as in
	// [InstructionOptions].
	Markers []string
	// Skip, when not nil, leaves out the SKILL.md files it reports true
	// for. Give it [keel.Policy.ReadDenied].
	Skip func(path string) bool
	// AllowImports are files and directories outside the project that its
	// skills may be links to, each absolute or beneath ~/, as in
	// [InstructionOptions]. By default a SKILL.md of the project must be in
	// the project, by where the path really leads: whatever file it is, the
	// model gets its text. The user's own directories may have links to
	// anywhere, unless they are in the project.
	//
	// AllowImports must come from the user, not from the project.
	AllowImports []string
	// Refused, when not nil, is called once for each file that is left out
	// for want of an entry in AllowImports.
	Refused func(path string)
}

// The defaults of [SkillOptions].
var (
	DefaultProjectSkills = []string{".keel/skills", ".claude/skills"}
	DefaultGlobalSkills  = []string{"~/.keel/skills", "~/.claude/skills"}
)

// Skills returns the skills for the working directory dir: those of the
// project, then the user's own. Each is a subdirectory with a SKILL.md
// file. When two have the same name, the first wins. Missing directories
// are skipped. A skill that cannot be read is skipped and reported in the
// error, which joins all such problems; the other skills are still
// returned.
func Skills(dir string, o SkillOptions) ([]Skill, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	root := Root(dir, orDefault(o.Markers, DefaultMarkers))
	src, err := newSource(root, o.AllowImports, o.Skip, func(p, _ string) {
		if o.Refused != nil {
			o.Refused(p)
		}
	})
	if err != nil {
		return nil, err
	}
	var out []Skill
	var errs []error
	seen := map[string]bool{}
	read := func(dir string, free bool) {
		des, err := os.ReadDir(dir)
		if err != nil {
			if !errors.Is(err, fs.ErrNotExist) {
				errs = append(errs, err)
			}
			return
		}
		for _, de := range des {
			p := filepath.Join(dir, de.Name(), "SKILL.md")
			if !isFile(p) {
				continue
			}
			data, _, ok, err := src.read(p, "", free)
			var sk Skill
			if err == nil && ok {
				sk, err = parseSkill(p, data)
			}
			if err != nil {
				errs = append(errs, err)
			}
			if err != nil || !ok || seen[sk.Name] {
				continue
			}
			seen[sk.Name] = true
			out = append(out, sk)
		}
	}
	for _, d := range orDefault(o.Project, DefaultProjectSkills) {
		read(filepath.Join(root, d), false)
	}
	home, err := os.UserHomeDir()
	for _, d := range orDefault(o.Global, DefaultGlobalSkills) {
		if rest, ok := strings.CutPrefix(d, "~/"); ok {
			if err != nil {
				continue
			}
			d = filepath.Join(home, rest)
		}
		if d, err := filepath.Abs(d); err == nil {
			read(d, true)
		}
	}
	return out, errors.Join(errs...)
}

// ReadSkill reads one SKILL.md file, wherever its path leads. For those a
// repository may bring, use [Skills].
func ReadSkill(path string) (Skill, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Skill{}, err
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return Skill{}, err
	}
	return parseSkill(abs, data)
}

// parseSkill returns the skill in the SKILL.md file at the absolute path.
func parseSkill(path string, data []byte) (Skill, error) {
	fm, body, err := splitFrontmatter(string(data))
	if err != nil {
		return Skill{}, fmt.Errorf("project: %s: %w", path, err)
	}
	fields, err := parseFrontmatter(fm)
	if err != nil {
		return Skill{}, fmt.Errorf("project: %s: %w", path, err)
	}
	sk := Skill{Dir: filepath.Dir(path), Path: path, Body: body, Extra: map[string]string{}}
	for k, v := range fields {
		switch k {
		case "name":
			sk.Name = v.scalar()
		case "description":
			sk.Description = v.scalar()
		case "when_to_use", "when-to-use":
			sk.WhenToUse = v.scalar()
		case "allowed-tools", "allowed_tools":
			if v.list != nil {
				sk.AllowedTools = v.list
			} else {
				sk.AllowedTools = splitTools(v.value)
			}
		case "disable-model-invocation", "disable_model_invocation":
			sk.DisableModelInvocation = strings.EqualFold(v.scalar(), "true")
		default:
			sk.Extra[k] = v.scalar()
		}
	}
	if sk.Name == "" {
		sk.Name = filepath.Base(sk.Dir)
	}
	return sk, nil
}

// splitFrontmatter separates a leading "---" block from the body. A file
// without one has empty frontmatter.
func splitFrontmatter(s string) (fm, body string, err error) {
	s = strings.TrimPrefix(s, "\ufeff")
	first, rest, _ := strings.Cut(s, "\n")
	if strings.TrimSpace(first) != "---" {
		return "", s, nil
	}
	var b strings.Builder
	for rest != "" {
		var line string
		line, rest, _ = strings.Cut(rest, "\n")
		if t := strings.TrimSpace(line); t == "---" || t == "..." {
			return b.String(), strings.TrimLeft(rest, "\r\n"), nil
		}
		b.WriteString(line)
		b.WriteByte('\n')
	}
	return "", "", errors.New("frontmatter is not closed with ---")
}

type fmValue struct {
	value string
	list  []string
}

func (v fmValue) scalar() string {
	if v.list != nil {
		return strings.Join(v.list, ", ")
	}
	return v.value
}

// parseFrontmatter reads the YAML subset skills use: "key: value" pairs
// with plain or quoted scalars, inline [a, b] lists, block "- item" lists,
// and "|" or ">" block scalars. Comments and blank lines are skipped, and
// so are nested mappings, such as a metadata block: their keys are not
// read.
func parseFrontmatter(fm string) (map[string]fmValue, error) {
	out := map[string]fmValue{}
	lines := strings.Split(strings.ReplaceAll(fm, "\r\n", "\n"), "\n")
	for i := 0; i < len(lines); i++ {
		line := lines[i]
		t := strings.TrimSpace(line)
		if t == "" || strings.HasPrefix(t, "#") {
			continue
		}
		if line[0] == ' ' || line[0] == '\t' {
			// A nested mapping or other structure this subset does not
			// model, such as metadata: {author, version}: skip it.
			continue
		}
		key, val, ok := strings.Cut(line, ":")
		if !ok {
			return nil, fmt.Errorf("frontmatter line %d: expected key: value", i+1)
		}
		key = strings.TrimSpace(key)
		val = strings.TrimSpace(val)
		switch {
		case val == "|" || val == ">" || val == "|-" || val == ">-":
			var block []string
			for i+1 < len(lines) && (strings.TrimSpace(lines[i+1]) == "" || isIndented(lines[i+1])) {
				i++
				block = append(block, strings.TrimSpace(lines[i]))
			}
			sep := "\n"
			if val[0] == '>' {
				sep = " "
			}
			out[key] = fmValue{value: strings.TrimSpace(strings.Join(block, sep))}
		case val == "":
			var list []string
			for i+1 < len(lines) && strings.HasPrefix(strings.TrimSpace(lines[i+1]), "- ") && isIndentedOrDash(lines[i+1]) {
				i++
				list = append(list, unquote(strings.TrimSpace(strings.TrimSpace(lines[i])[2:])))
			}
			if list != nil {
				out[key] = fmValue{list: list}
			} else {
				// A nested mapping: its indented lines are skipped.
				out[key] = fmValue{}
			}
		case strings.HasPrefix(val, "[") && strings.HasSuffix(val, "]"):
			list := []string{}
			for _, it := range splitOutside(val[1:len(val)-1], ',') {
				if it = unquote(strings.TrimSpace(it)); it != "" {
					list = append(list, it)
				}
			}
			out[key] = fmValue{list: list}
		default:
			out[key] = fmValue{value: unquote(stripComment(val))}
		}
	}
	return out, nil
}

func isIndented(l string) bool { return l != "" && (l[0] == ' ' || l[0] == '\t') }

func isIndentedOrDash(l string) bool { return isIndented(l) || strings.HasPrefix(l, "- ") }

// stripComment removes a " #" comment from an unquoted scalar.
func stripComment(v string) string {
	if v == "" || v[0] == '"' || v[0] == '\'' {
		return v
	}
	if before, _, ok := strings.Cut(v, " #"); ok {
		return strings.TrimSpace(before)
	}
	return v
}

func unquote(v string) string {
	if len(v) >= 2 {
		switch {
		case v[0] == '"' && v[len(v)-1] == '"':
			r := strings.NewReplacer(`\"`, `"`, `\\`, `\`, `\n`, "\n", `\t`, "\t")
			return r.Replace(v[1 : len(v)-1])
		case v[0] == '\'' && v[len(v)-1] == '\'':
			return strings.ReplaceAll(v[1:len(v)-1], "''", "'")
		}
	}
	return v
}

// splitTools splits an allowed-tools string at commas, or at spaces when it
// has no commas, never inside parentheses.
func splitTools(s string) []string {
	sep := ','
	if !strings.Contains(s, ",") {
		sep = ' '
	}
	var out []string
	for _, it := range splitOutside(s, sep) {
		if it = strings.TrimSpace(it); it != "" {
			out = append(out, it)
		}
	}
	return out
}

// splitOutside splits s at sep where it is not inside parentheses or
// quotes.
func splitOutside(s string, sep rune) []string {
	var out []string
	depth, start := 0, 0
	var quote rune
	for i, r := range s {
		switch {
		case quote != 0:
			if r == quote {
				quote = 0
			}
		case r == '"' || r == '\'':
			quote = r
		case r == '(':
			depth++
		case r == ')':
			if depth > 0 {
				depth--
			}
		case r == sep && depth == 0:
			out = append(out, s[start:i])
			start = i + 1
		}
	}
	return append(out, s[start:])
}

// SkillTool returns the tool "Skill", which loads a skill's instructions
// into the conversation. The model calls it with the skill's name and
// optional arguments; the result is the SKILL.md body, with $ARGUMENTS
// replaced, and the skill's directory, so the model can read the files the
// skill refers to.
func SkillTool(skills []Skill) keel.Tool {
	var names []string
	for _, s := range skills {
		if !s.DisableModelInvocation {
			names = append(names, s.Name)
		}
	}
	slices.Sort(names)
	desc := "Load a skill: instructions for a specialized task, listed in the system prompt under <skills>. " +
		"Call it when the user's request matches a skill's description, before doing the task. " +
		"The result holds the skill's instructions and its directory, from which you can read the files it mentions."
	if len(names) > 0 {
		desc += " Available skills: " + strings.Join(names, ", ") + "."
	}
	schema := jsontext.Value(`{"type":"object","properties":{` +
		`"skill":{"type":"string","description":"The skill's name, such as \"pdf\"."},` +
		`"args":{"type":"string","description":"Optional arguments for the skill."}},` +
		`"required":["skill"],"additionalProperties":false}`)
	byName := map[string]Skill{}
	for _, s := range skills {
		byName[s.Name] = s
	}
	spec := keel.ToolSpec{Name: "Skill", Description: desc, Schema: schema, ReadOnly: true, Idempotent: true}
	type args struct {
		Skill string `json:"skill"`
		Args  string `json:"args,omitzero"`
	}
	return keel.Func(spec, func(_ context.Context, call *keel.Call, in args) (keel.Result, error) {
		name := strings.TrimPrefix(strings.TrimSpace(in.Skill), "/")
		sk, ok := byName[name]
		if !ok {
			return keel.Errorf("There is no skill named %q. Available skills: %s.", name, strings.Join(names, ", ")), nil
		}
		if sk.DisableModelInvocation {
			return keel.Errorf("The skill %q can only be invoked by the user.", name), nil
		}
		if rule := call.ReadRule(""); rule != nil {
			if r, _ := rule(sk.Path); r.Effect == keel.Deny {
				return keel.Errorf("The permission rules deny reading the skill %q.", name), nil
			}
		}
		body := sk.Body
		if strings.Contains(body, "$ARGUMENTS") {
			body = strings.ReplaceAll(body, "$ARGUMENTS", in.Args)
		} else if in.Args != "" {
			body = strings.TrimRight(body, "\n") + "\n\nARGUMENTS: " + in.Args + "\n"
		}
		text := fmt.Sprintf("Skill %q loaded. Its directory is %s; paths in it are relative to that directory.\n\n%s", sk.Name, sk.Dir, body)
		return keel.Result{
			Content: keel.Text(text).Content,
			Details: map[string]string{"skill": sk.Name, "path": sk.Path},
		}, nil
	})
}
