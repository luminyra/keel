package main

import (
	"bufio"
	"bytes"
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const learnedJSON = `{"memories":[{"scope":"project","kind":"decision","key":"database","text":"The project uses PostgreSQL."},` +
	`{"scope":"project","kind":"lesson","key":"slow-tests","text":"Run the tests with -short first."}]}`

func (e *env) config(s string) {
	if err := os.WriteFile(filepath.Join(e.home, "config.toml"), []byte(s), 0o600); err != nil {
		e.t.Fatal(err)
	}
}

func body(m map[string]any) string { return fmt.Sprint(m["messages"]) }

func TestMemoryAcrossRuns(t *testing.T) {
	e := newEnv(t, turn{text: "noted"}, turn{text: learnedJSON})
	e.config("[memory]\nmode = \"auto\"\nmodel = \"claude-haiku-5-5\"\n")
	code, _, errs := e.run("", "-p", "we use PostgreSQL here")
	if code != 0 || !strings.Contains(errs, "remembered project/database; to review with /memories: project/slow-tests") {
		t.Fatal(code, errs)
	}
	if r := e.fake.requests(); len(r) != 2 || r[1]["model"] != "claude-haiku-5-5" {
		t.Fatal(r)
	}
	if st, err := os.Stat(filepath.Join(e.home, "memory.db")); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatal(st, err)
	}

	e.fake.push(turn{text: "PostgreSQL"}, turn{text: `{"memories":[]}`})
	in := strings.Join([]string{"/memories accept 1", "/memories", "/memories accept 1", "/memories history database", "/memories skill slow-tests",
		"/memories skill database", "/memories bogus", "/memories forget nothing", "which database do we use?", "/memories forget database", "/memories", "/exit"}, "\n") + "\n"
	code, out, errs := e.run(in)
	if code != 0 {
		t.Fatal(code, errs)
	}
	for _, want := range []string{"give the number of a pending memory", "project/database (decision)  The project uses PostgreSQL.", "1. project/slow-tests (lesson, new)",
		"· accepted project/slow-tests", "from session/", "only a lesson becomes a skill", "usage: /memories", "no such memory", "· forgot project/database"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in:\n%s", want, out)
		}
	}
	if _, err := os.Stat(filepath.Join(e.dir, ".keel", "skills", "slow-tests", "SKILL.md")); err != nil {
		t.Error(err)
	}
	if !strings.Contains(body(e.fake.requests()[2]), "[project/database v1, decision, ") {
		t.Error("the model was not told:", body(e.fake.requests()[2]))
	}
}

func TestMemoryHandoff(t *testing.T) {
	e := newEnv(t, turn{calls: [][2]string{{"WriteHandoff", `{"goal":"Ship billing","next":["backfill"]}`}}}, turn{text: "written"}, turn{text: "hello"})
	code, out, errs := e.run("/handoff mention the backfill\n/new\nhi\n", "--memory", "manual")
	if code != 0 {
		t.Fatal(code, out, errs)
	}
	r := e.fake.requests()
	if len(r) != 3 || !strings.Contains(body(r[0]), "WriteHandoff tool. Do no other work. mention the backfill") || !strings.Contains(body(r[2]), "Ship billing") {
		t.Fatal(r)
	}
}

func TestMemoryOff(t *testing.T) {
	e := newEnv(t, turn{text: "ok"})
	_, out, _ := e.run("hi\n/memories\n/handoff\n")
	if strings.Count(out, "memory is off") != 2 || len(e.fake.requests()) != 1 {
		t.Fatal(out)
	}
	if _, err := os.Stat(filepath.Join(e.home, "memory.db")); err == nil {
		t.Fatal("made a database")
	}
	for config, want := range map[string]string{
		"mode = \"on\"":                                 "unknown memory mode",
		"mode = \"auto\"\nmodel = \"nobody/x\"":         "memory.model",
		"mode = \"auto\"\nembeddings = \"x\"":           "provider/model",
		"mode = \"auto\"\nembeddings = \"anthropic/x\"": "no OpenAI-compatible",
		"mode = \"auto\"\nembeddings = \"nobody/x\"":    "unknown provider",
		"mode = \"auto\"\nembeddings = \"openai/x\"":    "OPENAI_API_KEY",
		"mode = \"auto\"\nfile = \"/dev/null/x\"":       "/dev/null",
	} {
		e.config("[memory]\n" + config + "\n")
		if code, _, errs := e.run("", "-p", "hi"); code != exitFailed || !strings.Contains(errs, want) {
			t.Error(config, code, errs)
		}
	}
}

func TestMemoryEmbeddings(t *testing.T) {
	var asked []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Input []string `json:"input"`
		}
		_ = json.UnmarshalRead(r.Body, &in, json.RejectUnknownMembers(false))
		asked = append(asked, r.URL.Path)
		var data []string
		for i := range in.Input {
			data = append(data, fmt.Sprintf(`{"index":%d,"embedding":[1,0]}`, i))
		}
		fmt.Fprintf(w, `{"data":[%s]}`, strings.Join(data, ","))
	}))
	defer srv.Close()
	e := newEnv(t, turn{calls: [][2]string{{"Remember", `{"key":"tea","kind":"fact","text":"Ann likes green tea."}`}}}, turn{text: "ok"}, turn{text: "tea"})
	e.vars["TEAM"] = "a"
	e.config("[memory]\nmode = \"manual\"\nembeddings = \"local/m\"\n[providers.local]\ndialect = \"openai\"\nbase_url = \"" + srv.URL + "\"\nheaders = { X-Team = \"${TEAM}\" }\n")
	if code, _, errs := e.run("", "-p", "remember the tea"); code != 0 {
		t.Fatal(errs)
	}
	if code, _, errs := e.run("", "-p", "something to drink?"); code != 0 {
		t.Fatal(errs)
	}
	if r := e.fake.requests(); !strings.Contains(body(r[2]), "Ann likes green tea.") || len(asked) == 0 || asked[0] != "/v1/embeddings" {
		t.Fatal(asked, body(r[2]))
	}
}

func TestMemoryRPC(t *testing.T) {
	e := newEnv(t, turn{text: "noted"}, turn{text: learnedJSON})
	in, inW := io.Pipe()
	outR, out := io.Pipe()
	done := make(chan int)
	go func() {
		var errs bytes.Buffer
		done <- run(t.Context(), e.sandboxed([]string{"rpc", "--cwd", e.dir, "--memory", "auto"}), in, out, &errs, e.getenv)
		out.Close()
	}()
	// Reads all the time: the pipes have no buffer, so a command sent while
	// keel writes would block both sides.
	output := make(chan string, 1000)
	go func() {
		defer close(output)
		sc := bufio.NewScanner(outR)
		sc.Buffer(nil, 1<<24)
		for sc.Scan() {
			output <- sc.Text()
		}
	}()
	// until reads lines up to the one that has all of want.
	until := func(want ...string) map[string]any {
		t.Helper()
	lines:
		for {
			var line string
			select {
			case l, ok := <-output:
				if !ok {
					t.Fatal("keel ended before a line with", want)
				}
				line = l
			case <-time.After(20 * time.Second):
				t.Fatal("no line with", want)
			}
			for _, w := range want {
				if !strings.Contains(line, w) {
					continue lines
				}
			}
			var m map[string]any
			if err := json.Unmarshal([]byte(line), &m); err != nil {
				t.Fatal(err)
			}
			return m
		}
	}
	send := func(format string, args ...any) { fmt.Fprintf(inW, format+"\n", args...) }
	send(`{"id":"1","type":"prompt","text":"we use PostgreSQL"}`)
	until(`"run.completed"`)
	send(`{"id":"2","type":"open"}`)
	until(`"type":"memory"`, `"stored":["project/database"]`)
	send(`{"id":"3","type":"memories"}`)
	data := until(`"id":"3"`)["data"].(map[string]any)
	pending := data["pending"].([]any)
	if len(data["facts"].([]any)) != 1 || len(pending) != 1 {
		t.Fatal(data)
	}
	source := pending[0].(map[string]any)["source"]
	send(`{"id":"4","type":"review_memory","scope":"project","source":%q,"version":3,"allow":true}`, source)
	until(`"id":"4"`, `"ok":false`)
	send(`{"id":"5","type":"review_memory","scope":"project","source":%q,"allow":true}`, source)
	until(`"id":"5"`, `"ok":true`)
	send(`{"id":"6","type":"review_memory","scope":"project","source":%q}`, source)
	until(`"id":"6"`, `"ok":false`)
	send(`{"id":"7","type":"forget_memory","scope":"project","key":"database"}`)
	until(`"id":"7"`, `"ok":true`)
	send(`{"id":"8","type":"forget_memory","scope":"project","key":"database"}`)
	until(`"id":"8"`, `"ok":false`)
	send(`{"id":"9","type":"memories"}`)
	if data := until(`"id":"9"`)["data"].(map[string]any); len(data["facts"].([]any)) != 1 || len(data["pending"].([]any)) != 0 {
		t.Fatal(data)
	}
	inW.Close()
	if code := <-done; code != 0 {
		t.Fatal(code)
	}
}
