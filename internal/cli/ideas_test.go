package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/argon-oss/garnet/internal/tasks"
)

// seedIdea writes ideas/NNNN-slug.json in the fixture and commits it.
func seedIdea(f *fixture, id int, title string) {
	f.t.Helper()
	idea := &tasks.Task{
		Schema: 1, ID: id, Title: title, Kind: tasks.KindIdea, State: tasks.StateInbox,
		Tags: []string{"design"}, Context: "context for " + title,
		Created: "2026-12-20", Updated: "2026-12-20",
	}
	rel := "ideas/" + zeroPad4(id) + "-" + slugForTest(title) + ".json"
	writeStoreFile(f.t, f.dir, rel, taskJSON(f.t, idea))
	git(f.t, f.dir, "add", rel)
	git(f.t, f.dir, "commit", "-q", "-m", "seed: idea")
}

func TestCancelIdeaInPlace(t *testing.T) {
	f := newFixture(t)
	seedIdea(f, 7, "Design system")
	before := f.commitCount()
	obj := f.ok("cancel", "7", "--reason", "implemented as task 2")
	task := obj["task"].(map[string]any)
	if task["state"] != "cancelled" || task["kind"] != "idea" {
		t.Fatalf("cancelled idea = %v", task)
	}
	subject, body := f.log1()
	wantSubject := "task 7: cancel by human (was inbox): implemented as task 2"
	if subject != wantSubject {
		t.Fatalf("subject = %q, want %q", subject, wantSubject)
	}
	for _, want := range []string{"Task: 7", "Agent: human", "State: cancelled", "Reason: implemented as task 2"} {
		if !strings.Contains(body, want) {
			t.Fatalf("body missing %q:\n%s", want, body)
		}
	}
	// The file stays in ideas/ and nothing new appears under tasks/.
	if _, err := os.Stat(filepath.Join(f.dir, "ideas/0007-design-system.json")); err != nil {
		t.Fatalf("idea file moved or removed: %v", err)
	}
	if st := git(t, f.dir, "show", "--name-only", "--format=", "HEAD"); st != "ideas/0007-design-system.json" {
		t.Fatalf("changed files = %q", st)
	}
	if f.commitCount() == before {
		t.Fatal("cancel must commit")
	}
	// log 7 shows the cancel commit for the idea.
	entries := f.ok("log", "7")["entries"].([]any)
	if len(entries) != 1 {
		t.Fatalf("log 7 entries = %v", entries)
	}
	e := entries[0].(map[string]any)
	if e["task"].(float64) != 7 || e["state"] != "cancelled" || e["reason"] != "implemented as task 2" {
		t.Fatalf("log 7 entry = %v", e)
	}
	// A cancelled idea cannot be cancelled again.
	f.fail(tasks.CodeWrongState, "cancel", "7", "--reason", "again")
	// show sees the cancelled idea after the mutation.
	if got := f.mustShow("7"); got["state"] != "cancelled" || got["kind"] != "idea" {
		t.Fatalf("show 7 after cancel = %v", got)
	}
}

func TestShowIdeaAndListKinds(t *testing.T) {
	f := newFixture(t)
	seedIdea(f, 6, "Idea six")
	// JSON output carries the full document and its path.
	obj := f.ok("show", "6")
	if obj["path"] != "ideas/0006-idea-six.json" {
		t.Fatalf("show idea path = %v", obj["path"])
	}
	if task := obj["task"].(map[string]any); task["kind"] != "idea" || task["title"] != "Idea six" || task["state"] != "inbox" {
		t.Fatalf("show idea = %v", task)
	}
	// Table output names the kind, state, title and path.
	code, out, _ := f.run("show", "6")
	if code != 0 || !strings.Contains(out, "idea 6 (inbox, Idea six)") || !strings.Contains(out, "ideas/0006-idea-six.json") || !strings.Contains(out, "context for Idea six") {
		t.Fatalf("show table:\n%s", out)
	}
	// show on a nonexistent id is not_found.
	f.fail(tasks.CodeNotFound, "show", "99")
	// list without --kind lists tasks and ideas (5 tasks + 1 idea).
	if got := len(f.ok("list")["tasks"].([]any)); got != 6 {
		t.Fatalf("list all = %d, want 6", got)
	}
	// --kind idea lists only the idea.
	obj = f.ok("list", "--kind", "idea")
	ideas := obj["tasks"].([]any)
	if len(ideas) != 1 || ideas[0].(map[string]any)["id"].(float64) != 6 || obj["count"].(float64) != 1 {
		t.Fatalf("list --kind idea = %v", obj)
	}
	// --kind task lists only tasks.
	if got := len(f.ok("list", "--kind", "task")["tasks"].([]any)); got != 5 {
		t.Fatalf("list --kind task = %d, want 5", got)
	}
	// Table keeps the existing columns; ideas have empty PRI/SIZE/AREA/AGENT.
	code, out, _ = f.run("list", "--kind", "idea")
	if code != 0 {
		t.Fatalf("list --kind idea table exit %d", code)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 2 || !strings.HasPrefix(lines[0], "ID") || !strings.Contains(lines[0], "PRI") || !strings.Contains(lines[0], "TITLE") {
		t.Fatalf("list table:\n%s", out)
	}
	if fields := strings.Fields(lines[1]); len(fields) < 4 || fields[0] != "0006" || fields[1] != "inbox" || !strings.HasSuffix(lines[1], "Idea six") {
		t.Fatalf("idea row = %q", lines[1])
	}
	// Invalid kind is a usage error.
	f.usage("list", "--kind", "bug")
	// An idea misplaced in tasks/ fails list and show with invalid_task.
	writeStoreFile(t, f.dir, "tasks/0008-misplaced.json", taskJSON(t, &tasks.Task{
		Schema: 1, ID: 8, Title: "Misplaced", Kind: tasks.KindIdea, State: tasks.StateInbox,
		Created: "2026-12-20", Updated: "2026-12-20",
	}))
	git(t, f.dir, "add", "tasks/0008-misplaced.json")
	git(t, f.dir, "commit", "-q", "-m", "seed: misplaced idea")
	f.fail(tasks.CodeInvalidTask, "list")
	f.fail(tasks.CodeInvalidTask, "show", "8")
}

func TestIdeaIDCollisionsAndLocation(t *testing.T) {
	// An id present in both tasks/ and ideas/ is invalid_task naming both.
	f := newFixture(t)
	writeStoreFile(t, f.dir, "ideas/0002-dup.json", taskJSON(t, &tasks.Task{
		Schema: 1, ID: 2, Title: "Duplicate", Kind: tasks.KindIdea, State: tasks.StateInbox,
		Created: "2026-12-20", Updated: "2026-12-20",
	}))
	git(t, f.dir, "add", "ideas/0002-dup.json")
	git(t, f.dir, "commit", "-q", "-m", "seed: duplicate id")
	for _, args := range [][]string{{"show", "2"}, {"cancel", "2", "--reason", "x"}} {
		obj := f.fail(tasks.CodeInvalidTask, args...)
		msg := obj["error"].(string)
		if !strings.Contains(msg, "tasks/0002-explicit-agent-work.json") || !strings.Contains(msg, "ideas/0002-dup.json") {
			t.Fatalf("%v error = %q", args, msg)
		}
	}
	// A task under ideas/ is invalid_task.
	f2 := newFixture(t)
	writeStoreFile(t, f2.dir, "ideas/0007-task.json", taskJSON(t, &tasks.Task{
		Schema: 1, ID: 7, Title: "Task in ideas", Kind: tasks.KindTask, State: tasks.StateInbox,
		Project: "glyph", Created: "2026-12-20", Updated: "2026-12-20",
	}))
	git(t, f2.dir, "add", "ideas/0007-task.json")
	git(t, f2.dir, "commit", "-q", "-m", "seed: task in ideas")
	obj := f2.fail(tasks.CodeInvalidTask, "show", "7")
	if !strings.Contains(obj["error"].(string), "ideas/0007-task.json") {
		t.Fatalf("task in ideas error = %v", obj["error"])
	}
}

func TestIdeaLifecycleRefusedAndDependency(t *testing.T) {
	f := newFixture(t)
	seedIdea(f, 7, "Idea seven")
	// The task lifecycle commands refuse an idea.
	f.fail(tasks.CodeWrongState, "claim", "7", "--agent", "muse")
	f.fail(tasks.CodeWrongState, "ready", "7", "--area", "glyph/input", "--agent", "deepseek", "--accept", "ok")
	f.fail(tasks.CodeWrongState, "renew", "7", "--agent", "muse")
	f.fail(tasks.CodeWrongState, "release", "7", "--agent", "muse")
	f.fail(tasks.CodeWrongState, "reclaim", "7")
	f.fail(tasks.CodeWrongState, "block", "7", "--agent", "muse", "waiting")
	f.fail(tasks.CodeWrongState, "unblock", "7", "--agent", "muse")
	f.fail(tasks.CodeWrongState, "review", "7", "--agent", "muse")
	f.fail(tasks.CodeWrongState, "done", "7", "--agent", "muse")
	// An idea in ideas/ is not a task dependency.
	obj := f.fail(tasks.CodeInvalidTask, "add", "Needs an idea", "--project", "glyph", "--depends", "7")
	if msg := obj["error"].(string); !strings.Contains(msg, "dependency 7 is an idea, not a task") {
		t.Fatalf("dependency error = %q", msg)
	}
	// The new task id skips the idea id 7.
	created := f.ok("add", "Next after idea", "--project", "glyph")
	if id := created["task"].(map[string]any)["id"].(float64); id != 8 {
		t.Fatalf("new task id = %v, want 8", id)
	}
	// next never selects ideas.
	next := f.ok("next")
	if next["task"] == nil || next["task"].(map[string]any)["kind"] != "task" {
		t.Fatalf("next = %v", next)
	}
}
