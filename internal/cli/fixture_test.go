package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/argon-oss/garnet/internal/tasks"
)

const (
	testName  = "Garnet CLI Test"
	testEmail = "garnet-cli@example.invalid"
)

var clock = time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	if dir != "" {
		args = append([]string{"-C", dir}, args...)
	}
	cmd := exec.Command("git", args...)
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME="+testName, "GIT_AUTHOR_EMAIL="+testEmail,
		"GIT_COMMITTER_NAME="+testName, "GIT_COMMITTER_EMAIL="+testEmail,
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// fixture is a temporary store repository plus a Service wired to it.
type fixture struct {
	t     *testing.T
	dir   string
	now   time.Time
	svc   *Service
	out   bytes.Buffer
	err   bytes.Buffer
	extra []string // arguments prepended to every Run (for --json)
}

const testRouting = `{
  "schema": 1,
  "defaults": {"lease_minutes": 60, "sync_every": 5},
  "agents": {
    "savant": {"model": "vendor/savant", "role": "review"},
    "muse": {"model": "vendor/muse", "role": "implementation"},
    "deepseek": {"model": "vendor/deepseek", "role": "architecture"},
    "tencent": {"model": "vendor/tencent", "role": "frontend"}
  },
  "rules": [
    {"name": "savant-review", "when": {"tagsAny": ["savant"]}, "agent": "savant", "budget": {"toolCalls": 80, "minutes": 45}},
    {"name": "review", "when": {"tagsAny": ["review"]}, "agent": "muse", "budget": {"toolCalls": 60, "minutes": 30}},
    {"name": "hard", "when": {"priorityAny": ["P0"], "areasAny": ["glyph/input", "glyph/session"], "sizeAny": ["M", "L"]}, "agent": "deepseek", "budget": {"toolCalls": 120, "minutes": 60}},
    {"name": "conformance", "when": {"areasAny": ["glyph/text"]}, "agent": "muse", "budget": {"toolCalls": 120, "minutes": 60}},
    {"name": "frontend", "when": {"areasAny": ["site", "docs"]}, "agent": "tencent", "budget": {"toolCalls": 40, "minutes": 20}},
    {"name": "small", "when": {"sizeAny": ["S"]}, "agent": "tencent", "budget": {"toolCalls": 30, "minutes": 20}}
  ]
}`

func taskJSON(t *testing.T, task *tasks.Task) string {
	t.Helper()
	data, err := tasks.Encode(task)
	if err != nil {
		t.Fatalf("Encode: %v", err)
	}
	return string(data)
}

func writeStoreFile(t *testing.T, dir, rel, content string) {
	t.Helper()
	abs := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(abs, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// newFixture creates a store with five tasks:
//
//	1 claimed by muse (lease 10:30..11:30)
//	2 ready, P2, glyph/other, L, agent muse: no rule matches, explicit agent
//	3 ready, P1, glyph/text, M, depends on 2: routes to muse via "conformance"
//	4 ready, P0, glyph/input, M: routes to deepseek via "hard"
//	5 inbox (no area/agent/priority/size)
//
// routing.json is written as testRouting.
func newFixture(t *testing.T) *fixture {
	t.Helper()
	dir := t.TempDir()
	git(t, dir, "init", "-q", "-b", "main")
	f := &fixture{t: t, dir: dir, now: clock}
	writeStoreFile(t, dir, ".gitignore", ".git/garnet/\n.git/garnet.lock\n")
	writeStoreFile(t, dir, "routing.json", testRouting)

	mk := func(id int, title string, state tasks.State, area, size, prio string, tags []string, deps []int) *tasks.Task {
		task := &tasks.Task{
			Schema: 1, ID: id, Title: title, Kind: tasks.KindTask, State: state,
			Project: "glyph", Area: area, Agent: "deepseek", Priority: prio, Size: size,
			Tags: tags, DependsOn: deps, Created: "2026-12-20", Updated: "2026-12-20",
			Context: "context for " + title, Acceptance: []string{"tests green"},
		}
		return task
	}
	t1 := mk(1, "Bidi conformance", tasks.StateClaimed, "glyph/text", "M", "P1", []string{"bidi"}, nil)
	t1.ClaimedBy = tasks.CloneString("muse")
	t1.ClaimedAt = tasks.CloneString("2026-12-28T10:00:00Z")
	t1.LeaseUntil = tasks.CloneString("2026-12-28T11:00:00Z")
	// Task 2 has an explicit recommended agent (muse) and matches no rule: it
	// is routed to that agent without a rule or budget.
	t2 := mk(2, "Explicit agent work", tasks.StateReady, "glyph/other", "L", "P2", nil, nil)
	t2.Agent = "muse"
	t3 := mk(3, "Add components and hooks", tasks.StateReady, "glyph/text", "M", "P1", []string{"components"}, []int{2})
	t4 := mk(4, "P0 input fix", tasks.StateReady, "glyph/input", "M", "P0", []string{"input"}, nil)
	t5 := mk(5, "An inbox idea", tasks.StateInbox, "", "", "", nil, nil)
	t5.Agent = ""
	for _, task := range []*tasks.Task{t1, t2, t3, t4, t5} {
		writeStoreFile(t, dir, "tasks/"+zeroPad4(task.ID)+"-"+slugForTest(task.Title)+".json", taskJSON(t, task))
	}
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "-q", "-m", "seed: store")
	f.svc = f.newService()
	return f
}

func zeroPad4(n int) string {
	s := ""
	for i := 0; i < 4; i++ {
		s = string(rune('0'+n%10)) + s
		n /= 10
	}
	return s
}

func slugForTest(title string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(title) {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			b.WriteRune(r)
		} else if b.Len() > 0 && !strings.HasSuffix(b.String(), "-") {
			b.WriteByte('-')
		}
	}
	return strings.Trim(b.String(), "-")
}

func (f *fixture) newService() *Service {
	return &Service{
		Now:    func() time.Time { return f.now },
		Stdout: &f.out,
		Stderr: &f.err,
	}
}

// run executes garnet with --store pointing at the fixture and returns the
// exit code, stdout and stderr.
func (f *fixture) run(args ...string) (int, string, string) {
	f.t.Helper()
	f.out.Reset()
	f.err.Reset()
	full := append([]string{"--store", f.dir}, f.extra...)
	full = append(full, args...)
	code := f.newService().Run(full)
	return code, f.out.String(), f.err.String()
}

// runJSON executes garnet in --json mode and decodes the response object.
func (f *fixture) runJSON(args ...string) (int, map[string]any, string) {
	f.t.Helper()
	f.extra = []string{"--json"}
	defer func() { f.extra = nil }()
	code, out, errOut := f.run(args...)
	var obj map[string]any
	if out != "" {
		if err := json.Unmarshal([]byte(out), &obj); err != nil {
			f.t.Fatalf("invalid JSON from %v: %v\n%s", args, err, out)
		}
	}
	return code, obj, errOut
}

// ok asserts a successful JSON command and returns the response.
func (f *fixture) ok(args ...string) map[string]any {
	f.t.Helper()
	code, obj, stderr := f.runJSON(args...)
	if code != 0 {
		f.t.Fatalf("%v: exit %d, response %v, stderr %q", args, code, obj, stderr)
	}
	if obj["ok"] != true {
		f.t.Fatalf("%v: ok != true: %v", args, obj)
	}
	return obj
}

// fail asserts a domain refusal (exit 1) with the given code.
func (f *fixture) fail(code tasks.Code, args ...string) map[string]any {
	f.t.Helper()
	exit, obj, stderr := f.runJSON(args...)
	if exit != 1 {
		f.t.Fatalf("%v: exit = %d, want 1; response %v stderr %q", args, exit, obj, stderr)
	}
	if obj["ok"] != false || obj["code"] != string(code) {
		f.t.Fatalf("%v: response = %v, want code %s", args, obj, code)
	}
	if msg, _ := obj["error"].(string); msg == "" {
		f.t.Fatalf("%v: error message missing: %v", args, obj)
	}
	return obj
}

// usage asserts a usage error (exit 2).
func (f *fixture) usage(args ...string) {
	f.t.Helper()
	exit, obj, stderr := f.runJSON(args...)
	if exit != 2 {
		f.t.Fatalf("%v: exit = %d, want 2; response %v stderr %q", args, exit, obj, stderr)
	}
	if obj["ok"] != false || obj["code"] != "usage" {
		f.t.Fatalf("%v: response = %v, want usage", args, obj)
	}
	// Table mode must exit 2 as well.
	if code, _, _ := f.run(args...); code != 2 {
		f.t.Fatalf("%v: table mode exit = %d, want 2", args, code)
	}
}

func (f *fixture) log1() (subject, body string) {
	return git(f.t, f.dir, "log", "-1", "--format=%s"), git(f.t, f.dir, "log", "-1", "--format=%b")
}

func (f *fixture) commitCount() string {
	return git(f.t, f.dir, "rev-list", "--count", "HEAD")
}

func (f *fixture) stateOf(id int) string {
	f.t.Helper()
	code, obj, _ := f.runJSON("show", itoa(id))
	if code != 0 {
		f.t.Fatalf("show %d: exit %d %v", id, code, obj)
	}
	task := obj["task"].(map[string]any)
	return task["state"].(string)
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}
