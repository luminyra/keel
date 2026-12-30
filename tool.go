package keel

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"

	"github.com/luminyra/loom"
)

// Tool is a function the model may call.
type Tool interface {
	// Spec describes the tool to the model and to the permission policy.
	Spec() ToolSpec
	// Run executes one call. A returned error becomes an error result that
	// the model sees, so it can correct itself; it does not end the run.
	Run(ctx context.Context, call *Call) (Result, error)
}

// ToolSpec describes a [Tool].
type ToolSpec struct {
	// Name is the name the model calls, such as "Read". Permission rules
	// name tools by it.
	Name        string
	Description string
	// Schema is the JSON Schema of the arguments object.
	Schema jsontext.Value
	// ReadOnly declares that the tool changes nothing. Read-only calls of
	// one response run in parallel, are allowed without asking inside the
	// working directory, and are allowed in plan mode.
	ReadOnly bool
	// Idempotent declares that running a call twice has the effect of
	// running it once. After a crash, an idempotent call whose outcome was
	// lost runs again; any other is reported to the model as unknown.
	Idempotent bool
	// Edits declares a tool that writes files in the working directory,
	// which the accept-edits mode allows without asking. Deny and ask
	// rules for Edit with a path cover the paths it reports.
	Edits bool
}

// Scoper is implemented by tools whose calls touch things the permission
// policy can match: paths, commands or network domains.
type Scoper interface {
	// Scope reports what the call with args touches.
	Scope(call *Call) (Scope, error)
}

// Scope is what one tool call touches, for permission rules.
type Scope struct {
	// Paths are the files or directories, absolute and cleaned.
	Paths []string
	// Aliases are other paths, absolute and cleaned, that the files of Paths
	// go by, such as the one without links when the working directory is
	// reached through one. Deny and ask rules and the protection of .git and
	// .keel cover them like Paths. They only ever make a decision stricter:
	// allow rules, and whether a call stays in the working directory, go by
	// Paths alone. Rules follow links on the machine keel runs on by
	// themselves; a tool whose files are elsewhere names them here.
	Aliases []string
	// Reads are those of the Paths whose content a tool that is not
	// read-only uses or gives away: a file that an edit changes, moves or
	// deletes, with its Aliases. Deny and ask rules for Read cover them,
	// whatever the mode.
	Reads []string
	// Commands are the simple commands of a shell command line, split at
	// operators, each as written.
	Commands []string
	// Unclear reports that Commands may lack some that the line runs, as it
	// has syntax the tool does not follow. Allow rules with a pattern then
	// do not cover the call, nor does Safe, and if there are deny or ask
	// rules with a pattern for the tool, it needs approval in every mode.
	Unclear bool
	// Domains are the network hosts.
	Domains []string
	// Safe reports a call the tool knows to be harmless, such as a
	// read-only shell command, which needs no approval.
	Safe bool
	// Unsandboxed reports a call that asks to run outside the sandbox the
	// tool would otherwise use. Allow rules and modes do not cover it: it
	// needs a person's approval even in bypassPermissions mode, and is
	// denied in plan and dontAsk modes. Approving it once adds no rule.
	Unsandboxed bool
}

// all returns the Paths and the Aliases.
func (s Scope) all() []string {
	return append(s.Paths[:len(s.Paths):len(s.Paths)], s.Aliases...)
}

// Call is one tool call being executed.
type Call struct {
	ID   string
	Name string
	// Args is the JSON object of arguments, after hooks rewrote it.
	Args jsontext.Value
	// Session is the ID of the session the call belongs to.
	Session string
	// Dir is the agent's working directory.
	Dir string
	// State is scratch space shared by the tools of one session, such as
	// the set of files read. It lives in memory and is lost on restart.
	State *State
	// Progress reports intermediate output, which user interfaces show as
	// it arrives. It is never nil.
	Progress func(text string)

	session *Session
	run     *Run
	// For ReadRules: the policy's rules, and whether the tool only reads.
	rules    []Rule
	readOnly bool
}

// EndRun ends the run the call belongs to, for hooks and tools that find it
// must not go on. Calls that have not started are not run, those under way
// finish, and the model is not asked again. The run ends with
// [StatusAborted] and the first reason given as its Outcome.Error; the
// model does not see the reason. In a subagent it ends the parent's run
// too. Queued input waits for the next run.
func (c *Call) EndRun(reason string) {
	if c.run != nil {
		c.run.ended.CompareAndSwap(nil, &reason)
	}
}

// Decode unmarshals the call's arguments into v, rejecting unknown members.
func (c *Call) Decode(v any) error {
	args := c.Args
	if len(args) == 0 {
		args = jsontext.Value("{}")
	}
	if err := json.Unmarshal(args, v, json.RejectUnknownMembers(true)); err != nil {
		return argsError(err, v)
	}
	if val, ok := v.(interface{ Validate() error }); ok {
		if err := val.Validate(); err != nil {
			return fmt.Errorf("invalid arguments: %w", err)
		}
	}
	return nil
}

// Result is the result of a tool call.
type Result struct {
	// Content is what the model sees: text and image parts.
	Content []loom.Part
	// IsError reports a failed call.
	IsError bool
	// Details is structured data for user interfaces and the session log,
	// marshaled to JSON. The model never sees it.
	Details any
}

// Text returns a result with one text part.
func Text(s string) Result { return Result{Content: []loom.Part{loom.Text(s)}} }

// Errorf returns an error result with a formatted message.
func Errorf(format string, args ...any) Result {
	return Result{Content: []loom.Part{loom.Text(fmt.Sprintf(format, args...))}, IsError: true}
}

// Func returns a tool that decodes its arguments into In, strictly, calls
// In's Validate method when it has one, and then runs fn.
func Func[In any](spec ToolSpec, fn func(ctx context.Context, call *Call, in In) (Result, error)) Tool {
	return &funcTool[In]{spec: spec, fn: fn}
}

type funcTool[In any] struct {
	spec ToolSpec
	fn   func(context.Context, *Call, In) (Result, error)
}

func (t *funcTool[In]) Spec() ToolSpec { return t.spec }

func (t *funcTool[In]) Run(ctx context.Context, call *Call) (Result, error) {
	var in In
	if err := call.Decode(&in); err != nil {
		return Result{}, err
	}
	return t.fn(ctx, call, in)
}

// State is concurrency-safe scratch space for the tools of one session.
type State struct{ m sync.Map }

// Load returns the value stored under key.
func (s *State) Load(key any) (any, bool) { return s.m.Load(key) }

// Store sets the value under key.
func (s *State) Store(key, value any) { s.m.Store(key, value) }

// LoadOrStore returns the value under key, storing value first when there
// is none.
func (s *State) LoadOrStore(key, value any) (actual any, loaded bool) {
	return s.m.LoadOrStore(key, value)
}

// argsError rewrites a decoding error in terms the model can act on: the
// argument at fault and the arguments the tool takes, never Go type names.
func argsError(err error, v any) error {
	serr, ok := errors.AsType[*json.SemanticError](err)
	if !ok {
		if _, ok := errors.AsType[*jsontext.SyntacticError](err); ok {
			return errors.New("invalid arguments: the arguments are not valid JSON")
		}
		return fmt.Errorf("invalid arguments: %w", err)
	}
	names := argNames(v)
	known := ""
	if len(names) > 0 {
		known = "; the arguments are: " + strings.Join(names, ", ")
	}
	name := serr.JSONPointer.LastToken()
	switch {
	case errors.Is(serr.Err, json.ErrUnknownName):
		return fmt.Errorf("invalid arguments: unknown argument %q%s", name, known)
	case serr.JSONPointer == "":
		return errors.New("invalid arguments: the arguments must be a JSON object" + known)
	case serr.JSONKind != 0 && serr.GoType != nil:
		return fmt.Errorf("invalid arguments: argument %q must be %s, not %s", string(serr.JSONPointer)[1:], kindName(serr.GoType), jsonKindName(serr.JSONKind))
	}
	return fmt.Errorf("invalid arguments: argument %q is invalid", string(serr.JSONPointer)[1:])
}

// argNames lists the JSON member names of the struct v points to.
func argNames(v any) []string {
	t := reflect.TypeOf(v)
	for t != nil && t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t == nil || t.Kind() != reflect.Struct {
		return nil
	}
	var names []string
	for f := range t.Fields() {
		if !f.IsExported() {
			continue
		}
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		switch name {
		case "-":
			continue
		case "":
			name = f.Name
		}
		names = append(names, name)
	}
	return names
}

func kindName(t reflect.Type) string {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	switch t.Kind() {
	case reflect.String:
		return "a string"
	case reflect.Bool:
		return "a boolean"
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return "an integer"
	case reflect.Float32, reflect.Float64:
		return "a number"
	case reflect.Slice, reflect.Array:
		return "an array"
	case reflect.Map, reflect.Struct:
		return "an object"
	}
	return "a valid value"
}

func jsonKindName(k jsontext.Kind) string {
	switch k {
	case 'n':
		return "null"
	case 'f', 't':
		return "a boolean"
	case '"':
		return "a string"
	case '0':
		return "a number"
	case '{':
		return "an object"
	case '[':
		return "an array"
	}
	return "something else"
}
