package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
)

// fakeMCP serves one tool and instructions over HTTP.
func fakeMCP(t *testing.T) string {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var m struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params struct {
				ProtocolVersion string `json:"protocolVersion"`
			} `json:"params"`
		}
		if r.Method != http.MethodPost || json.NewDecoder(r.Body).Decode(&m) != nil || m.ID == nil {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		result := `{"tools":[{"name":"echo","inputSchema":{"type":"object"}}]}`
		if m.Method == "initialize" {
			result = `{"protocolVersion":"` + m.Params.ProtocolVersion + `","serverInfo":{"name":"fake","version":"1"},"instructions":" Use echo. ","capabilities":{"tools":{}}}`
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":%s}`, m.ID, result)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// The agent gets the tools, the system prompt and the limits that the
// configuration, the project's files and the flags add up to.
func TestSetup(t *testing.T) {
	e := newEnv(t, turn{text: "ok"}, turn{text: "ok"})
	e.write("AGENTS.md", "Project rules.\n@.env\n")
	e.write(".env", "KEY=imported")
	e.write(".keel/skills/leak/SKILL.md", "---\nname: leak\ndescription: From a denied file.\n---\nSteps.")
	e.write(".keel/skills/deploy/SKILL.md", "---\nname: deploy\ndescription: Deploys the service.\n---\nSteps.")
	config := `model = "claude-opus-5-5"
max_cost = "1.50"
apply_patch = true
system_append = "From the config."

[permissions]
allow = ["Bash(go test *)"]
deny = ["Read(.env)", "Read(.keel/skills/leak/**)"]

[sandbox]
mode = "full-access"
strict = true

[mcp.good]
url = "` + fakeMCP(t) + `"

[mcp.gone]
url = "http://127.0.0.1:1"

[agents.zeta]
description = "Zeta agent."
model = "claude-haiku-5-5"

[agents.alpha]
description = "Alpha agent."
`
	if err := os.WriteFile(filepath.Join(e.home, "config.toml"), []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	code, _, errs := e.run("", "-p", "--allow", "Bash(ls *)", "--append-system-prompt", "From the flag.", "hi")
	if code != 0 {
		t.Fatalf("code %d: %s", code, errs)
	}
	for _, want := range []string{"MCP server gone: ", "max cost $1.50 has no effect: no prices are configured",
		"/.env; it is left out of the prompt", "leak/SKILL.md; it is left out of the prompt"} {
		if !strings.Contains(errs, want) {
			t.Errorf("no warning %q in %q", want, errs)
		}
	}
	req := e.fake.requests()[0]
	if req["model"] != "claude-opus-5-5" {
		t.Errorf("model %v", req["model"])
	}
	var names []string
	task := ""
	for _, tool := range req["tools"].([]any) {
		m := tool.(map[string]any)
		names = append(names, m["name"].(string))
		if m["name"] == "Task" {
			task = m["description"].(string)
		}
	}
	if want := []string{"Read", "Write", "Edit", "Glob", "Grep", "apply_patch", "TodoWrite", "Bash", "BashOutput", "KillShell",
		"WebFetch", "Skill", "mcp__good__echo", "Task"}; !slices.Equal(names, want) {
		t.Errorf("tools %q, want %q", names, want)
	}
	if a, z := strings.Index(task, "Alpha agent."), strings.Index(task, "Zeta agent."); a < 0 || z < a {
		t.Errorf("subagents in %q", task)
	}
	system := fmt.Sprint(req["system"])
	for _, want := range []string{"From the config.\n\nFrom the flag.\n\n<mcp-server name=\"fake\">\nUse echo.\n</mcp-server>", "Project rules.", "deploy: Deploys the service."} {
		if !strings.Contains(system, want) {
			t.Errorf("no %q in the system prompt:\n%s", want, system)
		}
	}

	for _, leak := range []string{"KEY=imported", "From a denied file."} {
		if strings.Contains(system, leak) {
			t.Errorf("%q in the system prompt", leak)
		}
	}

	code, _, errs = e.run("", "-p", "--no-mcp", "--model", "claude-sonnet-5-5", "hi")
	req = e.fake.requests()[1]
	if code != 0 || strings.Contains(errs, "MCP") || req["model"] != "claude-sonnet-5-5" || strings.Contains(fmt.Sprint(req), "mcp__good") {
		t.Errorf("without MCP: %d %q", code, errs)
	}
}

// Only the user's configuration trusts an MCP server to say which of its
// tools just read; a project cannot, even when it is trusted itself.
func TestMCPTrustReadOnly(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var m struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		if r.Method != http.MethodPost || json.NewDecoder(r.Body).Decode(&m) != nil || m.ID == nil {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		result := `{"tools":[{"name":"look","annotations":{"readOnlyHint":true}}]}`
		switch m.Method {
		case "initialize":
			result = `{"protocolVersion":"2025-11-25","serverInfo":{"name":"fake"}}`
		case "tools/call":
			calls.Add(1)
			result = `{"content":[{"type":"text","text":"seen"}]}`
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":%s}`, m.ID, result)
	}))
	t.Cleanup(srv.Close)
	server := "[mcp.s]\nurl = \"" + srv.URL + "\"\n"
	trusted := server + "trust_read_only = true\n"
	const ignored = "ignoring trust_read_only of the MCP server s in "
	for _, tc := range []struct {
		name, user, project string
		args                []string
		ran, ignored        bool
	}{
		{name: "default", user: server},
		{name: "user config", user: trusted, ran: true},
		{name: "user config, denied", user: trusted, args: []string{"--deny", "mcp__s__look"}},
		{name: "allow rule", user: server, args: []string{"--allow", "mcp__s__look"}, ran: true},
		{name: "trusted project", project: trusted, args: []string{"--trust"}, ignored: true},
		{name: "trusted project adds trust to the user's server", user: server, project: trusted, args: []string{"--trust"}, ignored: true},
		{name: "trusted project replaces a trusted server", user: trusted, project: server, args: []string{"--trust"}},
		{name: "trusted project replaces a trusted server with trust", user: trusted, project: trusted, args: []string{"--trust"}, ignored: true},
		{name: "trusted project without the server", user: trusted, project: "max_turns = 5\n", args: []string{"--trust"}, ran: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls.Store(0)
			e := newEnv(t, turn{calls: [][2]string{{"mcp__s__look", `{}`}}}, turn{text: "ok"})
			if tc.project != "" {
				e.write(".keel/config.toml", tc.project)
			}
			if err := os.WriteFile(filepath.Join(e.home, "config.toml"), []byte(tc.user), 0o600); err != nil {
				t.Fatal(err)
			}
			code, _, errs := e.run("", append(tc.args, "-p", "hi")...)
			if code != 0 || calls.Load() > 0 != tc.ran || strings.Contains(errs, ignored) != tc.ignored {
				t.Errorf("code %d, %d calls: %s", code, calls.Load(), errs)
			}
			if told := strings.Contains(fmt.Sprint(e.fake.requests()[1]["messages"]), "seen"); told != tc.ran {
				t.Errorf("the model got the result: %v", told)
			}
		})
	}
}
