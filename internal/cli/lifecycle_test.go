package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/argon-oss/garnet/internal/routing"
	"github.com/argon-oss/garnet/internal/tasks"
)

func TestAddCommand(t *testing.T) {
	f := newFixture(t)
	obj := f.ok("add", "Wire event handler props", "--project", "glyph", "--area", "glyph/input",
		"--agent", "deepseek", "--priority", "P1", "--size", "M", "--tag", "input", "--tag", "dom,renderer",
		"--depends", "1,2", "--context", "Why we do this.", "--context", "Constraints.", "--accept", "typecheck green")
	task := obj["task"].(map[string]any)
	if task["id"].(float64) != 6 || task["state"] != "inbox" || task["title"] != "Wire event handler props" {
		t.Fatalf("task = %v", task)
	}
	if obj["path"] != "tasks/0006-wire-event-handler-props.json" {
		t.Fatalf("path = %v", obj["path"])
	}
	rel := "tasks/0006-wire-event-handler-props.json"
	raw, err := os.ReadFile(filepath.Join(f.dir, rel))
	if err != nil {
		t.Fatal(err)
	}
	// Canonical bytes: identical to re-encoding the stored document.
	stored, err := tasks.Decode(raw, rel)
	if err != nil {
		t.Fatalf("stored file is not valid: %v", err)
	}
	want, _ := tasks.Encode(stored)
	if string(raw) != string(want) || !strings.HasSuffix(string(raw), "}\n") {
		t.Fatalf("file is not canonical:\n%s", raw)
	}
	// Stored fields.
	if stored.Context != "Why we do this.\n\nConstraints." {
		t.Fatalf("context = %q", stored.Context)
	}
	if got := strings.Join(stored.Tags, ","); got != "input,dom,renderer" {
		t.Fatalf("tags = %s", got)
	}
	if len(stored.DependsOn) != 2 || stored.DependsOn[0] != 1 || stored.DependsOn[1] != 2 {
		t.Fatalf("dependsOn = %v", stored.DependsOn)
	}
	if stored.Created != "2026-12-28" || stored.Updated != "2026-12-28" || stored.ClaimedBy != nil {
		t.Fatalf("dates/claim = %+v", stored)
	}
	// Commit message and trailers.
	subject, body := f.log1()
	if subject != `task 6: add "Wire event handler props"` {
		t.Fatalf("subject = %q", subject)
	}
	for _, w := range []string{"Task: 6", "Agent: human", "State: inbox"} {
		if !strings.Contains(body, w) {
			t.Fatalf("trailers missing %q:\n%s", w, body)
		}
	}
	if st := git(t, f.dir, "status", "--porcelain"); st != "" {
		t.Fatalf("store dirty after add: %s", st)
	}
	// Id allocation continues from the new maximum.
	obj2 := f.ok("add", "Second task", "--project", "glyph")
	if obj2["task"].(map[string]any)["id"].(float64) != 7 {
		t.Fatalf("second id = %v", obj2["task"].(map[string]any)["id"])
	}
}

func TestAddCommandUsageErrors(t *testing.T) {
	f := newFixture(t)
	before := f.commitCount()
	f.usage("add")
	f.usage("add", "   ")
	f.usage("add", "Title without project")
	f.usage("add", "Bad priority", "--project", "glyph", "--priority", "P9")
	f.usage("add", "Bad size", "--project", "glyph", "--size", "XL")
	f.usage("add", "Bad dep", "--project", "glyph", "--depends", "1,x")
	f.fail(tasks.CodeNotFound, "add", "Missing dep", "--project", "glyph", "--depends", "99")
	f.usage("add", "Title", "--project", "glyph", "--bogus")
	f.usage("add", "Title", "--project")
	if f.commitCount() != before {
		t.Fatal("usage errors must not commit")
	}
	// Default project from routing.json.
	writeStoreFile(t, f.dir, "routing.json", strings.Replace(testRouting, `"sync_every": 5`, `"sync_every": 5, "default_project": "glyph"`, 1))
	git(t, f.dir, "commit", "-qam", "seed: default project")
	obj := f.ok("add", "Uses default project")
	if obj["task"].(map[string]any)["project"] != "glyph" {
		t.Fatalf("project = %v", obj["task"].(map[string]any)["project"])
	}
}

func TestAddDependencyValidationAndIDLimit(t *testing.T) {
	f := newFixture(t)
	// Self-dependency: the next id is 6, so --depends 6 is the task itself.
	f.fail(tasks.CodeInvalidTask, "add", "Self", "--project", "glyph", "--depends", "6")
	// Missing dependency stays not_found.
	f.fail(tasks.CodeNotFound, "add", "Missing", "--project", "glyph", "--depends", "99")
	// A cycle among existing tasks is rejected when a new task joins it: make
	// 3 depend on 4 and 4 depend on 3 on disk, then add a task depending on 3.
	for id, dep := range map[int]int{3: 4, 4: 3} {
		rel := "tasks/" + zeroPad4(id) + "-cycle.json"
		f.writeTask(id, rel, []int{dep})
	}
	git(t, f.dir, "add", "-A")
	git(t, f.dir, "commit", "-q", "-m", "seed: cycle")
	obj := f.fail(tasks.CodeInvalidTask, "add", "Joins cycle", "--project", "glyph", "--depends", "3")
	if !strings.Contains(obj["error"].(string), "cycle") {
		t.Fatalf("error = %v", obj["error"])
	}
	// An acyclic chain (6 -> 1 -> nothing) is accepted.
	f.ok("add", "Valid dep", "--project", "glyph", "--depends", "1")

	// An idea id cannot be a dependency.
	f2 := newFixture(t)
	idea := &tasks.Task{Schema: 1, ID: 7, Title: "An idea", Kind: tasks.KindIdea, State: tasks.StateInbox, Created: "2026-12-20", Updated: "2026-12-20"}
	writeStoreFile(t, f2.dir, "ideas/0007-idea.json", taskJSON(t, idea))
	git(t, f2.dir, "add", "ideas/0007-idea.json")
	git(t, f2.dir, "commit", "-q", "-m", "seed: idea")
	obj = f2.fail(tasks.CodeInvalidTask, "add", "Depends on idea", "--project", "glyph", "--depends", "7")
	if !strings.Contains(obj["error"].(string), "idea") {
		t.Fatalf("error = %v", obj["error"])
	}
	if before := f2.commitCount(); f2.stateOf(5) != "inbox" {
		t.Fatalf("unexpected state after refused add: %s (commits %s)", f2.stateOf(5), before)
	}
	// ready re-validates the dependencies of the promoted task.
	f3 := newFixture(t)
	git(t, f3.dir, "rm", "-q", "tasks/0005-an-inbox-idea.json")
	self := &tasks.Task{
		Schema: 1, ID: 5, Title: "Inbox self dependency", Kind: tasks.KindTask, State: tasks.StateInbox,
		Project: "glyph", DependsOn: []int{5}, Created: "2026-12-20", Updated: "2026-12-20",
	}
	writeStoreFile(t, f3.dir, "tasks/0005-self.json", taskJSON(t, self))
	git(t, f3.dir, "add", "tasks/0005-self.json")
	git(t, f3.dir, "commit", "-q", "-m", "seed: self dep")
	obj = f3.fail(tasks.CodeInvalidTask, "ready", "5", "--area", "glyph/input", "--agent", "deepseek", "--accept", "ok")
	if !strings.Contains(obj["error"].(string), "cannot depend on itself") {
		t.Fatalf("error = %v", obj["error"])
	}
	if f3.stateOf(5) != "inbox" {
		t.Fatalf("state after refused ready = %s", f3.stateOf(5))
	}
}

func TestBlockReasonRequiredWithReasonFirst(t *testing.T) {
	f := newFixture(t)
	f.usage("block", "--agent", "muse", "1")
	f.usage("block", "--agent", "muse", "   ", "1")
	f.usage("block", "onlyid")
	f.usage("block", "two", "words")
}

// writeTask writes a ready task document with the given id, path and
// dependency list, updating the fixture file for id if it exists.
func (f *fixture) writeTask(id int, rel string, depends []int) {
	f.t.Helper()
	task := &tasks.Task{
		Schema: 1, ID: id, Title: "Task " + itoa(id), Kind: tasks.KindTask, State: tasks.StateReady,
		Project: "glyph", Area: "glyph/text", Agent: "muse", Priority: "P1", Size: "M",
		DependsOn: depends, Created: "2026-12-20", Updated: "2026-12-20", Acceptance: []string{"ok"},
	}
	writeStoreFile(f.t, f.dir, rel, taskJSON(f.t, task))
}

func TestAddRejectsIDOverflowCLI(t *testing.T) {
	f := newFixture(t)
	writeStoreFile(t, f.dir, "tasks/9999-big.json", taskJSON(t, &tasks.Task{
		Schema: 1, ID: 9999, Title: "Big", Kind: tasks.KindTask, State: tasks.StateInbox,
		Project: "glyph", Created: "2026-12-20", Updated: "2026-12-20",
	}))
	git(t, f.dir, "add", "tasks/9999-big.json")
	git(t, f.dir, "commit", "-q", "-m", "seed: max id")
	before := f.commitCount()
	obj := f.fail(tasks.CodeInvalidTask, "add", "One too many", "--project", "glyph")
	if !strings.Contains(obj["error"].(string), "9999") {
		t.Fatalf("error = %v", obj["error"])
	}
	if f.commitCount() != before {
		t.Fatal("refused add must not commit")
	}
	if st := git(t, f.dir, "status", "--porcelain"); st != "" {
		t.Fatalf("store dirty after refused add: %q", st)
	}
	// The store is still readable.
	if got := len(f.ok("list")["tasks"].([]any)); got != 6 {
		t.Fatalf("list count after refused add = %d, want 6", got)
	}
}

func TestReadyTrimsAndValidatesStrings(t *testing.T) {
	f := newFixture(t)
	before := f.commitCount()
	// Blank agent/area/acceptance are usage errors, not ready tasks.
	f.usage("ready", "5", "--agent", "  ")
	f.usage("ready", "5", "--accept", "   ")
	f.usage("ready", "5", "--area", "  ", "--agent", "deepseek", "--accept", "ok")
	f.usage("ready", "5", "--priority", "  ")
	f.usage("ready", "5", "--size", "  ")
	if f.commitCount() != before {
		t.Fatal("usage errors must not commit")
	}
	// Padded values are trimmed and padded duplicate acceptance items deduped.
	obj := f.ok("ready", "5", "--area", "  glyph/input  ", "--agent", "  deepseek ", "--priority", " P2 ", "--size", " S ",
		"--accept", "  first item  ", "--accept", "first item", "--accept", " second ", "--accept", "  first item")
	task := obj["task"].(map[string]any)
	if task["area"] != "glyph/input" || task["agent"] != "deepseek" || task["priority"] != "P2" || task["size"] != "S" {
		t.Fatalf("promoted fields = %v", task)
	}
	acc := task["acceptance"].([]any)
	if len(acc) != 2 || acc[0] != "first item" || acc[1] != "second" {
		t.Fatalf("acceptance = %v", acc)
	}
	// A blank flag value that would only trim to empty on a field that is
	// already set is still refused (routing agent must never be whitespace).
	f2 := newFixture(t)
	f2.usage("ready", "5", "--area", "glyph/input", "--agent", "  ", "--accept", "ok")
	// next must not treat a whitespace agent as routed: nothing from task 5.
	if f2.stateOf(5) != "inbox" {
		t.Fatalf("state = %s", f2.stateOf(5))
	}
}

func TestAddTrimsRequiredStrings(t *testing.T) {
	f := newFixture(t)
	before := f.commitCount()
	f.usage("add", "Title", "--project", "  ")
	f.usage("add", "Title", "--project", "glyph", "--area", "  ")
	f.usage("add", "Title", "--project", "glyph", "--agent", "  ")
	f.usage("add", "Title", "--project", "glyph", "--priority", "  ")
	f.usage("add", "Title", "--project", "glyph", "--size", "  ")
	f.usage("add", "Title", "--project", "glyph", "--accept", "  ")
	f.usage("add", "Title", "--project", "glyph", "--tag", "  ")
	f.usage("add", "Title", "--project", "glyph", "--context", "  ")
	if f.commitCount() != before {
		t.Fatal("usage errors must not commit")
	}
	obj := f.ok("add", "  Padded   title  ", "--project", " glyph ", "--area", " glyph/input ", "--agent", " deepseek ",
		"--priority", " P1 ", "--size", " M ", "--accept", "  green tests ", "--accept", "green tests", "--tag", " input ")
	task := obj["task"].(map[string]any)
	if task["title"] != "Padded title" || task["project"] != "glyph" || task["area"] != "glyph/input" || task["agent"] != "deepseek" || task["priority"] != "P1" || task["size"] != "M" {
		t.Fatalf("stored task = %v", task)
	}
	acc := task["acceptance"].([]any)
	if len(acc) != 1 || acc[0] != "green tests" {
		t.Fatalf("acceptance = %v", acc)
	}
	if tags := task["tags"].([]any); len(tags) != 1 || tags[0] != "input" {
		t.Fatalf("tags = %v", tags)
	}
}

func TestAddWithoutRoutingFileWorks(t *testing.T) {
	f := newFixture(t)
	if err := os.Remove(filepath.Join(f.dir, "routing.json")); err != nil {
		t.Fatal(err)
	}
	git(t, f.dir, "commit", "-qam", "seed: drop routing")
	obj := f.ok("add", "No routing file", "--project", "glyph", "--size", "S")
	if obj["task"].(map[string]any)["id"].(float64) != 6 {
		t.Fatalf("id = %v", obj["task"].(map[string]any)["id"])
	}
}

func TestAddSlugCollisions(t *testing.T) {
	f := newFixture(t)
	a := f.ok("add", "Fix the build", "--project", "glyph")
	b := f.ok("add", "Fix   the BUILD!", "--project", "glyph")
	if a["path"] != "tasks/0006-fix-the-build.json" || b["path"] != "tasks/0007-fix-the-build.json" {
		t.Fatalf("paths = %v, %v", a["path"], b["path"])
	}
	// Long titles are truncated to ~40 characters at a word boundary.
	c := f.ok("add", "Bring bidi (UAX #9) to 100% conformance and unfiltered fixtures", "--project", "glyph")
	if c["path"] != "tasks/0008-bring-bidi-uax-9-to-100-conformance-and.json" {
		t.Fatalf("long path = %v", c["path"])
	}
	// Symbols only -> "untitled".
	d := f.ok("add", "!!!", "--project", "glyph")
	if d["path"] != "tasks/0009-untitled.json" {
		t.Fatalf("symbol path = %v", d["path"])
	}
}

func TestListCommand(t *testing.T) {
	f := newFixture(t)
	obj := f.ok("list")
	got := obj["tasks"].([]any)
	if len(got) != 5 || obj["count"].(float64) != 5 {
		t.Fatalf("list = %v", got)
	}
	first := got[0].(map[string]any)
	if first["id"].(float64) != 1 || first["state"] != "claimed" {
		t.Fatalf("first = %v", first)
	}
	// Filter by state, project and agent.
	if got := f.ok("list", "--state", "ready")["tasks"].([]any); len(got) != 3 {
		t.Fatalf("ready count = %d", len(got))
	}
	// agent muse: task 2 recommends muse, task 1 is claimed by muse.
	if got := f.ok("list", "--agent", "muse")["tasks"].([]any); len(got) != 2 {
		t.Fatalf("agent muse count = %d", len(got))
	}
	// Recommended agent: tasks 1, 3 and 4 name deepseek; 2 names muse; 5 none.
	if got := f.ok("list", "--agent", "deepseek")["tasks"].([]any); len(got) != 3 {
		t.Fatalf("agent deepseek count = %d", len(got))
	}
	// Claimed-by matches too: task 4 recommends deepseek but is claimed by tencent.
	f.ok("claim", "4", "--agent", "tencent", "--force")
	if got := f.ok("list", "--agent", "tencent")["tasks"].([]any); len(got) != 1 {
		t.Fatalf("agent tencent count = %d", len(got))
	}
	if got := f.ok("list", "--project", "other")["tasks"].([]any); len(got) != 0 {
		t.Fatalf("other project count = %d", len(got))
	}
	if got := f.ok("list", "--state", "ready", "--agent", "muse")["tasks"].([]any); len(got) != 1 {
		t.Fatalf("combined filter count = %d", len(got))
	}
	f.usage("list", "--state", "bogus")
	f.usage("list", "extra")
	// Table mode.
	code, out, _ := f.run("list", "--state", "ready")
	if code != 0 || !strings.Contains(out, "ID") || !strings.Contains(out, "STATE") || !strings.Contains(out, "Add components and hooks") {
		t.Fatalf("table output:\n%s", out)
	}
}

func TestListNeverMutatesAndReportsInvalidFiles(t *testing.T) {
	f := newFixture(t)
	before := f.commitCount()
	// An unrelated modified tracked file does not block reads.
	writeStoreFile(t, f.dir, "routing.json", testRouting+"\n")
	if code, _, _ := f.run("list"); code != 0 {
		t.Fatalf("list should ignore unrelated modified files, got exit %d", code)
	}
	if f.commitCount() != before {
		t.Fatal("list must not commit")
	}
	// An invalid task file is a hard error naming the file.
	writeStoreFile(t, f.dir, "tasks/0009-broken.json", `{"schema":1,"id":9,"title":"x","kind":"task","state":"inbox","bogus":1}`)
	code, obj, _ := f.runJSON("list")
	if code != 1 || obj["code"] != "invalid_task" {
		t.Fatalf("list with invalid file: exit=%d obj=%v", code, obj)
	}
	if !strings.Contains(obj["error"].(string), "invalid task file") || !strings.Contains(obj["error"].(string), "0009-broken.json") {
		t.Fatalf("error = %v", obj["error"])
	}
	// Table mode reports the file on stderr too.
	code, _, errOut := f.run("list")
	if code != 1 || !strings.Contains(errOut, "0009-broken.json") || !strings.Contains(errOut, "invalid task file") {
		t.Fatalf("table list: exit=%d stderr=%q", code, errOut)
	}
	// show on the invalid file also fails with invalid_task naming it.
	code, obj, _ = f.runJSON("show", "9")
	if code != 1 || obj["code"] != "invalid_task" || !strings.Contains(obj["error"].(string), "0009-broken.json") {
		t.Fatalf("show invalid: %d %v", code, obj)
	}
}

func TestShowCommand(t *testing.T) {
	f := newFixture(t)
	code, out, _ := f.run("show", "3")
	if code != 0 || !strings.Contains(out, "task 3 (ready, Add components and hooks)") || !strings.Contains(out, "depends:  2") || !strings.Contains(out, "acceptance:") {
		t.Fatalf("show table:\n%s", out)
	}
	// --json returns the envelope with the full task document, equal to the
	// document stored on disk.
	obj := f.ok("show", "3")
	raw, _ := os.ReadFile(filepath.Join(f.dir, "tasks/0003-add-components-and-hooks.json"))
	want, _ := tasks.Encode(tasks.Prepare(mustTask(t, raw)))
	_ = want
	var gotAny, wantAny any
	gotBytes, _ := json.Marshal(obj["task"])
	wantBytes, _ := json.Marshal(mustTaskJSON(t, raw))
	json.Unmarshal(gotBytes, &gotAny)
	json.Unmarshal(wantBytes, &wantAny)
	if !reflect.DeepEqual(gotAny, wantAny) {
		t.Fatalf("show --json task differs from stored document:\n%s\n---\n%s", gotBytes, wantBytes)
	}
	// The task returned by decode/encode keeps the canonical field order.
	canonical, _ := tasks.Encode(mustTask(t, raw))
	if string(canonical) != string(raw) {
		t.Fatalf("stored fixture is not canonical:\n%s\n---\n%s", canonical, raw)
	}
	_ = want
	f.fail(tasks.CodeNotFound, "show", "99")
	f.usage("show", "1", "2")
	f.usage("show")
	f.usage("show", "zero")
	// Leading zeros are accepted.
	if code, _, _ := f.run("show", "0003"); code != 0 {
		t.Fatalf("show 0003 exit %d", code)
	}
	// Table mode on a missing task prints the error on stderr, nothing on stdout.
	code, out, errOut := f.run("show", "99")
	if code != 1 || out != "" || !strings.Contains(errOut, "task 99 not found") {
		t.Fatalf("show missing: exit=%d out=%q err=%q", code, out, errOut)
	}
}

func TestNextOrderingDependenciesAndRouting(t *testing.T) {
	f := newFixture(t)
	// Task 4 is P0 and routed to deepseek; it wins over P1 task 3 and the
	// unrouted task 2.
	obj := f.ok("next")
	task := obj["task"].(map[string]any)
	if task["id"].(float64) != 4 {
		t.Fatalf("next = %v", task["id"])
	}
	routingObj := obj["routing"].(map[string]any)
	if routingObj["agent"] != "deepseek" || routingObj["rule"] != "hard" || routingObj["model"] != "vendor/deepseek" || routingObj["routed"] != true {
		t.Fatalf("routing = %v", routingObj)
	}
	budget := routingObj["budget"].(map[string]any)
	if budget["toolCalls"].(float64) != 120 || budget["minutes"].(float64) != 60 {
		t.Fatalf("budget = %v", budget)
	}
	// No unrouted candidates in this fixture (task 2 has an explicit agent).
	if len(obj["unrouted"].([]any)) != 0 {
		t.Fatalf("unrouted = %v", obj["unrouted"])
	}
	// Task 3 depends on task 2 and is skipped with a reason.
	deps := obj["depsUnmet"].([]any)
	if len(deps) != 1 || deps[0].(map[string]any)["id"].(float64) != 3 {
		t.Fatalf("depsUnmet = %v", obj["depsUnmet"])
	}
	// Filter by agent: deepseek -> task 4.
	obj = f.ok("next", "--agent", "deepseek")
	if obj["task"].(map[string]any)["id"].(float64) != 4 {
		t.Fatalf("agent deepseek next = %v", obj["task"].(map[string]any)["id"])
	}
	// muse -> task 2 (explicit agent, no rule), while task 3 (route muse via
	// conformance) is still waiting on its dependency.
	obj = f.ok("next", "--agent", "muse")
	if obj["task"].(map[string]any)["id"].(float64) != 2 {
		t.Fatalf("agent muse next = %v", obj["task"])
	}
	routingObj = obj["routing"].(map[string]any)
	if routingObj["agent"] != "muse" || routingObj["rule"] != "" || routingObj["explicit"] != true || routingObj["model"] != "vendor/muse" {
		t.Fatalf("explicit routing = %v", routingObj)
	}
	// tencent has nothing to do.
	obj = f.ok("next", "--agent", "tencent")
	if obj["task"] != nil {
		t.Fatalf("agent tencent next = %v", obj["task"])
	}
	// Project filter excludes everything not in the project.
	obj = f.ok("next", "--project", "other")
	if obj["task"] != nil {
		t.Fatalf("other project next = %v", obj["task"])
	}
	// Table output names the task, agent, model and budget.
	code, out, _ := f.run("next")
	if code != 0 || !strings.Contains(out, "task 4: P0 input fix") || !strings.Contains(out, "route:    deepseek (rule hard)") || !strings.Contains(out, "budget:   120 tool calls, 60 minutes") {
		t.Fatalf("next table:\n%s", out)
	}
	f.usage("next", "extra")
}

func TestNextExplicitAgentIsRouted(t *testing.T) {
	f := newFixture(t)
	// With task 4 removed, the first routed candidate is task 2: no rule
	// matches but the task names its recommended agent explicitly.
	if err := os.Remove(filepath.Join(f.dir, "tasks/0004-p0-input-fix.json")); err != nil {
		t.Fatal(err)
	}
	git(t, f.dir, "commit", "-qam", "seed: drop 4")
	code, out, errOut := f.run("next")
	if code != 0 || errOut != "" {
		t.Fatalf("exit=%d stderr=%q", code, errOut)
	}
	if !strings.Contains(out, "task 2: Explicit agent work") || !strings.Contains(out, "route:    muse (explicit agent)") || !strings.Contains(out, "model:    vendor/muse") {
		t.Fatalf("next table:\n%s", out)
	}
	// It is not handed to a different agent.
	obj := f.ok("next", "--agent", "deepseek")
	if obj["task"] != nil {
		t.Fatalf("deepseek should get nothing, got %v", obj["task"])
	}
}

// TestSelectNextSkipsUnrouted covers tasks with no routing rule and no
// explicit agent: they are listed as unrouted and never handed out, while a
// later routable task is returned.
func TestSelectNextSkipsUnrouted(t *testing.T) {
	policy, err := routing.Decode([]byte(testRouting))
	if err != nil {
		t.Fatalf("Decode: %v", err)
	}
	mk := func(id int, prio string, deps []int, agent string) *tasks.Task {
		return &tasks.Task{Schema: 1, ID: id, Title: "t", Kind: tasks.KindTask, State: tasks.StateReady, Project: "glyph", Area: "glyph/other", Size: "L", Priority: prio, DependsOn: deps, Agent: agent, Acceptance: []string{"ok"}}
	}
	unrouted := mk(1, "P0", nil, "")
	unroutedExplicit := mk(2, "P1", nil, "muse")
	routed := mk(3, "P2", nil, "deepseek")
	routed.Area = "glyph/input"
	routed.Priority = "P0"
	routed.Size = "M"
	blocked := mk(4, "P0", []int{99}, "")
	all := []*tasks.Task{unrouted, unroutedExplicit, routed, blocked}
	res := SelectNext(all, policy, "", "", func(id int) bool { return false })
	if res.Task == nil || res.Task.ID != 3 {
		t.Fatalf("selected = %+v, want task 3", res.Task)
	}
	if res.Routing.Agent != "deepseek" || res.Routing.Rule != "hard" || res.Routing.Model != "vendor/deepseek" {
		t.Fatalf("routing = %+v", res.Routing)
	}
	if len(res.Unrouted) != 1 || res.Unrouted[0].ID != 1 {
		t.Fatalf("unrouted = %+v, want [1]", res.Unrouted)
	}
	if len(res.DepsUnmet) != 1 || res.DepsUnmet[0].ID != 4 {
		t.Fatalf("depsUnmet = %+v, want [4]", res.DepsUnmet)
	}
	// An agent filter that matches nothing returns no task.
	if res := SelectNext(all, policy, "", "tencent", func(int) bool { return false }); res.Task != nil {
		t.Fatalf("tencent should get nothing, got %+v", res.Task)
	}
	// Without a policy, only tasks with an explicit agent are routable at all:
	// the explicit one runs, the rule-routed one (no explicit agent when the
	// policy is absent) is unrouted.
	var nilPolicy *routing.Policy
	res = SelectNext([]*tasks.Task{unrouted, unroutedExplicit}, nilPolicy, "", "", func(int) bool { return false })
	if res.Task == nil || res.Task.ID != 2 || res.Routing.Agent != "muse" || !res.Routing.Explicit {
		t.Fatalf("nil policy selected %+v (%+v)", res.Task, res.Routing)
	}
	if len(res.Unrouted) != 1 || res.Unrouted[0].ID != 1 {
		t.Fatalf("nil policy unrouted = %+v", res.Unrouted)
	}
}

// TestNextFailsOnInvalidTaskFile: next reads every task strictly, so a task
// file that breaks the schema is a hard error naming the file rather than a
// silently skipped candidate.
func TestNextFailsOnInvalidTaskFile(t *testing.T) {
	f := newFixture(t)
	raw, _ := os.ReadFile(filepath.Join(f.dir, "tasks/0002-explicit-agent-work.json"))
	raw = []byte(strings.Replace(string(raw), `  "agent": "muse",`+"\n", "", 1))
	writeStoreFile(t, f.dir, "tasks/0002-explicit-agent-work.json", string(raw))
	git(t, f.dir, "add", "-A")
	git(t, f.dir, "commit", "-q", "-m", "test: remove explicit agent")
	code, obj, _ := f.runJSON("next")
	if code != 1 || obj["code"] != "invalid_task" || !strings.Contains(obj["error"].(string), "0002-explicit-agent-work.json") {
		t.Fatalf("next with invalid file: exit=%d obj=%v", code, obj)
	}
	code, _, errOut := f.run("next")
	if code != 1 || !strings.Contains(errOut, "invalid task file") || !strings.Contains(errOut, "0002-explicit-agent-work.json") {
		t.Fatalf("table next: exit=%d stderr=%q", code, errOut)
	}
}

func TestNextDependsOnSatisfiedWhenDependencyDone(t *testing.T) {
	f := newFixture(t)
	// Complete task 2 via cancel? No: only done counts. Drive task 2 through
	// the full lifecycle: claim, review, done.
	if code, _, _ := f.run("claim", "2", "--agent", "deepseek", "--force"); code != 0 {
		// Task 2 is unrouted; --force silences nothing but claim still works.
		t.Fatalf("claim 2 exit %d", code)
	}
	f.ok("review", "2", "--agent", "deepseek")
	f.ok("done", "2", "--agent", "savant")
	// Now task 3 (depends on 2) is workable for muse.
	obj := f.ok("next", "--agent", "muse")
	if obj["task"].(map[string]any)["id"].(float64) != 3 {
		t.Fatalf("next for muse = %v", obj["task"])
	}
	// Task 4 (P0) still comes first without an agent filter.
	obj = f.ok("next")
	if obj["task"].(map[string]any)["id"].(float64) != 4 {
		t.Fatalf("next = %v", obj["task"].(map[string]any)["id"])
	}
}

func TestNextOrderingCreatedThenID(t *testing.T) {
	f := newFixture(t)
	// Tasks 3 and 4 removed; add two P1 tasks of the same priority with
	// different created dates and ids.
	for _, p := range []string{"tasks/0003-add-components-and-hooks.json", "tasks/0004-p0-input-fix.json", "tasks/0001-bidi-conformance.json", "tasks/0002-explicit-agent-work.json"} {
		os.Remove(filepath.Join(f.dir, p))
	}
	git(t, f.dir, "add", "-A")
	git(t, f.dir, "commit", "-q", "-m", "seed: simplify")
	mk := func(id int, title, created, prio string) {
		task := &tasks.Task{
			Schema: 1, ID: id, Title: title, Kind: tasks.KindTask, State: tasks.StateReady,
			Project: "glyph", Area: "glyph/text", Agent: "muse", Priority: prio, Size: "M",
			Created: created, Updated: created, Acceptance: []string{"ok"},
		}
		writeStoreFile(t, f.dir, "tasks/"+zeroPad4(id)+"-"+slugForTest(title)+".json", taskJSON(t, task))
	}
	mk(10, "Later created P1", "2026-12-25", "P1")
	mk(11, "Earlier created P1", "2026-12-21", "P1")
	mk(12, "Same date higher id P0", "2026-12-26", "P0")
	mk(13, "Same date lower id P0", "2026-12-26", "P0")
	mk(14, "No priority", "2026-12-01", "")
	git(t, f.dir, "add", "-A")
	git(t, f.dir, "commit", "-q", "-m", "seed: ordering")
	order := []int{12, 13, 11, 10, 14}
	seen := map[int]bool{}
	for _, want := range order {
		obj := f.ok("next")
		id := int(obj["task"].(map[string]any)["id"].(float64))
		if id != want {
			t.Fatalf("next returned %d, want %d (seen %v)", id, want, seen)
		}
		seen[id] = true
		// Remove the task so the next call moves on.
		git(t, f.dir, "rm", "-q", "tasks/"+zeroPad4(id)+"-*.json")
		git(t, f.dir, "commit", "-q", "-m", "test: pop")
	}
}

func TestClaimHappyPathAndIdempotency(t *testing.T) {
	f := newFixture(t)
	before := f.commitCount()
	obj := f.ok("claim", "4", "--agent", "deepseek", "--lease", "30m")
	task := obj["task"].(map[string]any)
	if task["state"] != "claimed" || task["claimedBy"] != "deepseek" || task["claimedAt"] != "2026-12-28T10:00:00Z" || task["leaseUntil"] != "2026-12-28T10:30:00Z" || task["updated"] != "2026-12-28" {
		t.Fatalf("claimed task = %v", task)
	}
	if obj["alreadyClaimed"] != false || obj["leaseUntil"] != "2026-12-28T10:30:00Z" {
		t.Fatalf("response = %v", obj)
	}
	if got := f.commitCount(); got != increment(before) {
		t.Fatalf("commit count = %s, want %s", got, increment(before))
	}
	subject, body := f.log1()
	if subject != "task 4: claim by deepseek (lease 2026-12-28T10:30:00Z)" {
		t.Fatalf("subject = %q", subject)
	}
	for _, w := range []string{"Task: 4", "Agent: deepseek", "State: claimed"} {
		if !strings.Contains(body, w) {
			t.Fatalf("trailers missing %q:\n%s", w, body)
		}
	}
	if st := git(t, f.dir, "status", "--porcelain"); st != "" {
		t.Fatalf("dirty after claim: %q", st)
	}

	// Same agent, lease still valid: idempotent success without a commit.
	f.now = clock.Add(10 * time.Minute)
	commits := f.commitCount()
	obj = f.ok("claim", "4", "--agent", "deepseek")
	if obj["alreadyClaimed"] != true {
		t.Fatalf("alreadyClaimed = %v", obj["alreadyClaimed"])
	}
	if got := obj["task"].(map[string]any)["leaseUntil"]; got != "2026-12-28T10:30:00Z" {
		t.Fatalf("idempotent re-claim changed leaseUntil to %v", got)
	}
	if f.commitCount() != commits {
		t.Fatal("idempotent re-claim must not commit")
	}
	// Another agent is refused with lease_held while the lease is active.
	f.fail(tasks.CodeLeaseHeld, "claim", "4", "--agent", "muse")
	// After expiry the same agent is still refused; only reclaim frees it.
	f.now = clock.Add(31 * time.Minute)
	f.fail(tasks.CodeLeaseHeld, "claim", "4", "--agent", "deepseek")
	f.fail(tasks.CodeLeaseHeld, "claim", "4", "--agent", "muse")
	if f.stateOf(4) != "claimed" {
		t.Fatal("expired lease must not change state without reclaim")
	}
}

func increment(n string) string {
	i := 0
	for _, r := range n {
		i = i*10 + int(r-'0')
	}
	return itoa(i + 1)
}

func TestClaimRefusalsAndWarnings(t *testing.T) {
	f := newFixture(t)
	// Task 5 is inbox -> wrong_state.
	f.fail(tasks.CodeWrongState, "claim", "5", "--agent", "muse")
	// Task 1 is claimed by muse -> lease_held for anyone else.
	f.fail(tasks.CodeLeaseHeld, "claim", "1", "--agent", "deepseek")
	// Task 3 depends on task 2 (ready, not done) -> depends_unmet.
	f.fail(tasks.CodeDependsUnmet, "claim", "3", "--agent", "muse")
	// Missing task -> not_found.
	f.fail(tasks.CodeNotFound, "claim", "99", "--agent", "muse")
	// Usage errors: missing id, missing agent, bad lease.
	f.usage("claim")
	f.usage("claim", "4")
	f.usage("claim", "4", "--agent", "")
	f.usage("claim", "4", "--agent", "muse", "--lease", "0m")
	f.usage("claim", "4", "--agent", "muse", "--lease", "soon")
	f.usage("claim", "4", "--agent", "muse", "--lease", "-5m")
	f.usage("claim", "4", "--agent", "muse", "--lease")

	// Routing warning: task 4 routes to deepseek; claiming as tencent warns on
	// stderr but succeeds in table mode.
	code, _, errOut := f.run("claim", "4", "--agent", "tencent")
	if code != 0 || !strings.Contains(errOut, "warning: task 4 is routed to deepseek") {
		t.Fatalf("claim warning: exit=%d stderr=%q", code, errOut)
	}
	// If the agent matches the route there is no warning.
	code, _, errOut = f.run("claim", "4", "--agent", "tencent")
	if code != 0 || errOut != "" {
		t.Fatalf("idempotent re-claim by same agent: exit=%d stderr=%q", code, errOut)
	}
	// --force silences the warning on a fresh task.
	f.ok("release", "4", "--agent", "tencent")
	code, _, errOut = f.run("claim", "4", "--agent", "muse", "--force")
	if code != 0 || errOut != "" {
		t.Fatalf("--force claim: exit=%d stderr=%q", code, errOut)
	}
}

func TestClaimLeaseFlagAndDefaults(t *testing.T) {
	f := newFixture(t)
	// Default lease from routing defaults.lease_minutes = 60.
	obj := f.ok("claim", "4", "--agent", "deepseek")
	if obj["leaseUntil"] != "2026-12-28T11:00:00Z" {
		t.Fatalf("default lease = %v", obj["leaseUntil"])
	}
	f.ok("release", "4", "--agent", "deepseek")
	// Explicit lease forms: Go duration and bare minutes.
	obj = f.ok("claim", "4", "--agent", "deepseek", "--lease", "1h30m")
	if obj["leaseUntil"] != "2026-12-28T11:30:00Z" {
		t.Fatalf("1h30m lease = %v", obj["leaseUntil"])
	}
	f.ok("release", "4", "--agent", "deepseek")
	obj = f.ok("claim", "4", "--agent", "deepseek", "--lease", "90")
	if obj["leaseUntil"] != "2026-12-28T11:30:00Z" {
		t.Fatalf("bare minutes lease = %v", obj["leaseUntil"])
	}
	// An explicit shorter lease on task 4's next claim.
	f.ok("release", "4", "--agent", "deepseek")
	obj = f.ok("claim", "4", "--agent", "deepseek", "--lease=10m")
	if obj["leaseUntil"] != "2026-12-28T10:10:00Z" {
		t.Fatalf("inline lease = %v", obj["leaseUntil"])
	}
}

func TestLeaseDefaultsFallbackWithoutRoutingFile(t *testing.T) {
	f := newFixture(t)
	if err := os.Remove(filepath.Join(f.dir, "routing.json")); err != nil {
		t.Fatal(err)
	}
	git(t, f.dir, "commit", "-qam", "seed: drop routing")
	obj := f.ok("claim", "4", "--agent", "deepseek")
	if obj["leaseUntil"] != "2026-12-28T11:00:00Z" {
		t.Fatalf("fallback lease = %v", obj["leaseUntil"])
	}
}

func TestRenewCommand(t *testing.T) {
	f := newFixture(t)
	f.now = clock.Add(20 * time.Minute)
	obj := f.ok("renew", "1", "--agent", "muse")
	if obj["leaseUntil"] != "2026-12-28T11:20:00Z" {
		t.Fatalf("leaseUntil = %v", obj["leaseUntil"])
	}
	subject, body := f.log1()
	if subject != "task 1: renew by muse (lease 2026-12-28T11:20:00Z)" {
		t.Fatalf("subject = %q", subject)
	}
	if !strings.Contains(body, "State: claimed") || !strings.Contains(body, "Task: 1") {
		t.Fatalf("trailers:\n%s", body)
	}
	// ClaimedAt is unchanged.
	task := obj["task"].(map[string]any)
	if task["claimedAt"] != "2026-12-28T10:00:00Z" || task["claimedBy"] != "muse" {
		t.Fatalf("task = %v", task)
	}
	// Non-owner refused.
	f.fail(tasks.CodeNotOwner, "renew", "1", "--agent", "deepseek")
	// Not claimed refused.
	f.fail(tasks.CodeWrongState, "renew", "2", "--agent", "muse")
	// Expired lease: renew refused, reclaim is the way out.
	f.now = clock.Add(2 * time.Hour)
	f.fail(tasks.CodeLeaseHeld, "renew", "1", "--agent", "muse")
	// Custom lease.
	f.ok("reclaim", "1")
	f.ok("claim", "1", "--agent", "muse")
	obj = f.ok("renew", "1", "--agent", "muse", "--lease", "15m")
	if obj["leaseUntil"] != "2026-12-28T12:15:00Z" {
		t.Fatalf("custom renew lease = %v", obj["leaseUntil"])
	}
	f.usage("renew")
	f.usage("renew", "1")
	f.usage("renew", "1", "--agent", "muse", "--lease", "zero")
}

func TestReleaseCommand(t *testing.T) {
	f := newFixture(t)
	// Non-owner refused, including human without --force.
	f.fail(tasks.CodeNotOwner, "release", "1", "--agent", "deepseek")
	f.fail(tasks.CodeNotOwner, "release", "1", "--agent", "human")
	// Non-claimed refused.
	f.fail(tasks.CodeWrongState, "release", "2", "--agent", "muse")
	// Owner releases.
	obj := f.ok("release", "1", "--agent", "muse")
	task := obj["task"].(map[string]any)
	if task["state"] != "ready" || task["claimedBy"] != nil || task["claimedAt"] != nil || task["leaseUntil"] != nil {
		t.Fatalf("released task = %v", task)
	}
	subject, body := f.log1()
	if !strings.HasPrefix(subject, "task 1: release by muse") {
		t.Fatalf("subject = %q", subject)
	}
	if !strings.Contains(body, "State: ready") || !strings.Contains(body, "Agent: muse") {
		t.Fatalf("trailers:\n%s", body)
	}
	// Human with --force may release someone else's claim.
	f.ok("claim", "1", "--agent", "muse")
	f.fail(tasks.CodeNotOwner, "release", "1", "--agent", "deepseek", "--force")
	obj = f.ok("release", "1", "--agent", "human", "--force")
	if obj["task"].(map[string]any)["state"] != "ready" {
		t.Fatalf("force release = %v", obj["task"])
	}
	f.usage("release")
	f.usage("release", "1")
}

func TestReclaimCommand(t *testing.T) {
	f := newFixture(t)
	// Lease is active until 11:00 -> lease_active.
	f.fail(tasks.CodeLeaseActive, "reclaim", "1")
	f.fail(tasks.CodeLeaseActive, "reclaim", "1", "--agent", "deepseek")
	// Not claimed -> wrong_state.
	f.fail(tasks.CodeWrongState, "reclaim", "2")
	// Blocked tasks are not reclaimable even long after any lease.
	f.ok("block", "1", "--agent", "muse", "waiting on upstream")
	f.fail(tasks.CodeWrongState, "reclaim", "1")
	// Unblock, claim again at 10:05 with a 60m lease (expires 11:05), then
	// check the boundary: one second before expiry the lease is still active.
	f.ok("unblock", "1", "--agent", "muse")
	f.now = clock.Add(5 * time.Minute)
	f.ok("claim", "1", "--agent", "muse")
	f.now = clock.Add(64*time.Minute + 59*time.Second)
	f.fail(tasks.CodeLeaseActive, "reclaim", "1")
	f.now = clock.Add(65 * time.Minute)
	obj := f.ok("reclaim", "1")
	if obj["previous"] != "muse" || obj["task"].(map[string]any)["state"] != "ready" || obj["task"].(map[string]any)["claimedBy"] != nil {
		t.Fatalf("reclaim = %v", obj)
	}
	subject, body := f.log1()
	if subject != "task 1: reclaim by human (previous muse)" {
		t.Fatalf("subject = %q", subject)
	}
	if !strings.Contains(body, "Agent: human") || !strings.Contains(body, "State: ready") {
		t.Fatalf("trailers:\n%s", body)
	}
	// Explicit agent.
	f.ok("claim", "1", "--agent", "muse")
	f.now = f.now.Add(2 * time.Hour)
	obj = f.ok("reclaim", "1", "--agent", "deepseek")
	subject, _ = f.log1()
	if obj["previous"] != "muse" || subject != "task 1: reclaim by deepseek (previous muse)" {
		t.Fatalf("reclaim with agent: %q", subject)
	}
	// A different agent can now claim the task.
	f.ok("claim", "1", "--agent", "deepseek")
	f.usage("reclaim")
}

func TestBlockAndUnblockCommands(t *testing.T) {
	f := newFixture(t)
	// Reason is required: missing or blank exits 2 and does not commit.
	before := f.commitCount()
	f.usage("block", "1", "--agent", "muse")
	f.usage("block", "1", "--agent", "muse", "   ")
	f.usage("block", "1", "reason without agent")
	f.usage("block", "--agent", "muse", "reason without id")
	if f.commitCount() != before {
		t.Fatal("usage errors must not commit")
	}
	// Non-owner cannot block someone else's claim.
	f.fail(tasks.CodeNotOwner, "block", "1", "--agent", "deepseek", "not mine")
	// Owner blocks the claim; the task keeps its owner and clears the lease.
	code, _, errOut := f.run("block", "1", "--agent", "muse", "waiting on", "upstream parser")
	if code != 0 || errOut != "" {
		t.Fatalf("block: exit=%d stderr=%q", code, errOut)
	}
	taskState := f.mustShow("1")
	if taskState["state"] != "blocked" || taskState["claimedBy"] != "muse" || taskState["leaseUntil"] != nil {
		t.Fatalf("blocked task = %v", taskState)
	}
	subject, body := f.log1()
	if subject != "task 1: block by muse: waiting on upstream parser" {
		t.Fatalf("subject = %q", subject)
	}
	if !strings.Contains(body, "Reason: waiting on upstream parser") || !strings.Contains(body, "State: blocked") || !strings.Contains(body, "Agent: muse") {
		t.Fatalf("trailers:\n%s", body)
	}
	// Blocking a ready task from any agent leaves claimedBy null.
	obj := f.ok("block", "2", "--agent", "deepseek", "needs design")
	if obj["task"].(map[string]any)["claimedBy"] != nil {
		t.Fatalf("blocked ready task has owner: %v", obj["task"])
	}
	// The id may also come after the reason words: both orders are accepted.
	f.ok("unblock", "1", "--agent", "muse")
	obj = f.ok("block", "--agent", "muse", "waiting on", "upstream parser", "1")
	if obj["task"].(map[string]any)["state"] != "blocked" {
		t.Fatalf("reason-first block = %v", obj["task"])
	}
	subject, body = f.log1()
	if subject != "task 1: block by muse: waiting on upstream parser" || !strings.Contains(body, "Reason: waiting on upstream parser") {
		t.Fatalf("reason-first block commit: %q\n%s", subject, body)
	}
}

func TestBlockReadyAndHumanForce(t *testing.T) {
	f := newFixture(t)
	// Ready task: any agent may block it; claimedBy stays null.
	obj := f.ok("block", "2", "--agent", "tencent", "needs design", "--force")
	task := obj["task"].(map[string]any)
	if task["state"] != "blocked" || task["claimedBy"] != nil || task["leaseUntil"] != nil {
		t.Fatalf("blocked ready task = %v", task)
	}
	// Blocking a blocked/cancelled/done task is wrong_state.
	f.fail(tasks.CodeWrongState, "block", "2", "--agent", "tencent", "again")
	// Human with --force may block someone else's claim; non-human may not.
	f.fail(tasks.CodeNotOwner, "block", "1", "--agent", "deepseek", "--force", "nope")
	obj = f.ok("block", "1", "--agent", "human", "--force", "stalled")
	if obj["task"].(map[string]any)["claimedBy"] != "muse" {
		t.Fatalf("human force block lost owner: %v", obj["task"])
	}
	// Unblock: blocked -> ready, claim cleared.
	obj = f.ok("unblock", "1", "--agent", "muse")
	task = obj["task"].(map[string]any)
	if task["state"] != "ready" || task["claimedBy"] != nil || task["claimedAt"] != nil || task["leaseUntil"] != nil {
		t.Fatalf("unblocked task = %v", task)
	}
	subject, body := f.log1()
	if subject != "task 1: unblock by muse (was owned by muse)" {
		t.Fatalf("subject = %q", subject)
	}
	if !strings.Contains(body, "State: ready") {
		t.Fatalf("trailers:\n%s", body)
	}
	f.fail(tasks.CodeWrongState, "unblock", "1", "--agent", "muse")
	f.usage("unblock", "1")
	f.usage("unblock")
}

func mustTaskJSON(t *testing.T, raw []byte) *tasks.Task {
	t.Helper()
	return mustTask(t, raw)
}

func mustTask(t *testing.T, raw []byte) *tasks.Task {
	t.Helper()
	task, err := tasks.Decode(raw, "fixture")
	if err != nil {
		t.Fatalf("Decode: %v", err)
	}
	return task
}

// mustShow returns the stored task object for id.
func (f *fixture) mustShow(id string) map[string]any {
	f.t.Helper()
	f.extra = []string{"--json"}
	code, out, _ := f.run("show", id)
	f.extra = nil
	if code != 0 {
		f.t.Fatalf("show %s: exit %d", id, code)
	}
	var env map[string]any
	if err := json.Unmarshal([]byte(out), &env); err != nil {
		f.t.Fatalf("show %s: %v", id, err)
	}
	task, ok := env["task"].(map[string]any)
	if !ok {
		f.t.Fatalf("show %s: no task in %s", id, out)
	}
	return task
}

func TestReviewCommand(t *testing.T) {
	f := newFixture(t)
	// Non-owner refused.
	f.fail(tasks.CodeNotOwner, "review", "1", "--agent", "deepseek")
	// Not claimed refused.
	f.fail(tasks.CodeWrongState, "review", "2", "--agent", "muse")
	// Owner reviews with branch and worktree recorded.
	obj := f.ok("review", "1", "--agent", "muse", "--branch", "feat/bidi", "--worktree", "/tmp/wt-1")
	task := obj["task"].(map[string]any)
	if task["state"] != "review" || task["leaseUntil"] != nil || task["claimedBy"] != "muse" {
		t.Fatalf("reviewed task = %v", task)
	}
	art := task["artifacts"].(map[string]any)
	if art["branch"] != "feat/bidi" || art["worktree"] != "/tmp/wt-1" {
		t.Fatalf("artifacts = %v", art)
	}
	subject, body := f.log1()
	if subject != "task 1: review by muse" {
		t.Fatalf("subject = %q", subject)
	}
	if !strings.Contains(body, "State: review") || !strings.Contains(body, "Agent: muse") {
		t.Fatalf("trailers:\n%s", body)
	}
	// Without flags existing artifacts are preserved.
	g := f.ok("add", "Artifacts task", "--project", "glyph", "--area", "glyph/text", "--agent", "muse", "--priority", "P1", "--size", "M", "--accept", "ok")
	gid := int(g["task"].(map[string]any)["id"].(float64))
	f.ok("ready", itoa(gid), "--accept", "ok")
	f.ok("claim", itoa(gid), "--agent", "muse")
	obj = f.ok("review", itoa(gid), "--agent", "muse", "--branch", "feat/x")
	art = obj["task"].(map[string]any)["artifacts"].(map[string]any)
	if art["branch"] != "feat/x" || art["worktree"] != nil {
		t.Fatalf("partial artifacts = %v", art)
	}
	f.usage("review")
	f.usage("review", "1")
}

func TestReviewWithoutArtifacts(t *testing.T) {
	f := newFixture(t)
	g := f.ok("add", "No artifacts", "--project", "glyph", "--area", "glyph/text", "--agent", "muse", "--accept", "ok")
	f.ok("ready", "6", "--accept", "ok")
	f.ok("claim", "6", "--agent", "muse")
	obj := f.ok("review", "6", "--agent", "muse")
	if _, has := obj["task"].(map[string]any)["artifacts"]; has {
		t.Fatalf("artifacts must stay absent without flags: %v (added %v)", obj["task"], g["task"])
	}
}

func TestDoneCommand(t *testing.T) {
	f := newFixture(t)
	// Done from claimed is refused (must go through review).
	f.fail(tasks.CodeWrongState, "done", "1", "--agent", "savant")
	// Done from ready is refused.
	f.fail(tasks.CodeWrongState, "done", "4", "--agent", "savant")
	f.ok("review", "1", "--agent", "muse")
	f.now = time.Date(2026, 12, 29, 9, 0, 0, 0, time.UTC)
	// A different agent records completion: recommended, not enforced.
	obj := f.ok("done", "1", "--agent", "savant")
	task := obj["task"].(map[string]any)
	if task["state"] != "done" || task["doneAt"] != "2026-12-29" || task["updated"] != "2026-12-29" || task["claimedBy"] != "muse" || task["leaseUntil"] != nil {
		t.Fatalf("done task = %v", task)
	}
	subject, body := f.log1()
	if subject != "task 1: done by savant" {
		t.Fatalf("subject = %q", subject)
	}
	if !strings.Contains(body, "Agent: savant") || !strings.Contains(body, "State: done") {
		t.Fatalf("trailers:\n%s", body)
	}
	// Done is terminal for the lifecycle commands.
	f.fail(tasks.CodeWrongState, "done", "1", "--agent", "savant")
	f.fail(tasks.CodeWrongState, "claim", "1", "--agent", "muse")
	f.usage("done")
	f.usage("done", "1")
}

func TestCancelCommand(t *testing.T) {
	f := newFixture(t)
	// Missing or empty reason is a usage error.
	f.usage("cancel", "5")
	f.usage("cancel", "5", "--reason", "   ")
	f.usage("cancel", "5", "--reason")
	// Any non-terminal state can be cancelled.
	obj := f.ok("cancel", "5", "--reason", "duplicate of 3")
	task := obj["task"].(map[string]any)
	if task["state"] != "cancelled" {
		t.Fatalf("cancelled task = %v", task)
	}
	subject, body := f.log1()
	if !strings.HasPrefix(subject, "task 5: cancel by human (was inbox)") || !strings.Contains(subject, "duplicate of 3") {
		t.Fatalf("subject = %q", subject)
	}
	if !strings.Contains(body, "Reason: duplicate of 3") || !strings.Contains(body, "State: cancelled") || !strings.Contains(body, "Agent: human") {
		t.Fatalf("trailers:\n%s", body)
	}
	// Cancelling a claimed task clears the lease.
	f.ok("cancel", "1", "--reason", "not needed", "--agent", "muse")
	if task := f.mustShow("1"); task["state"] != "cancelled" || task["leaseUntil"] != nil {
		t.Fatalf("cancelled claimed task = %v", task)
	}
	// Terminal tasks cannot be cancelled again.
	f.fail(tasks.CodeWrongState, "cancel", "5", "--reason", "again")
	f.fail(tasks.CodeWrongState, "cancel", "1", "--reason", "again")
	// Positional reason also works.
	obj = f.ok("cancel", "4", "superseded by task 6")
	if obj["reason"] != "superseded by task 6" {
		t.Fatalf("reason = %v", obj["reason"])
	}
}

func TestReadyCommand(t *testing.T) {
	f := newFixture(t)
	// Incomplete triage is refused with wrong_state.
	f.fail(tasks.CodeWrongState, "ready", "5", "--area", "glyph/input")
	obj := f.ok("ready", "5", "--area", "glyph/input", "--agent", "deepseek", "--priority", "P2", "--size", "S", "--accept", "first", "--accept", "second")
	task := obj["task"].(map[string]any)
	if task["state"] != "ready" || task["area"] != "glyph/input" || task["agent"] != "deepseek" || task["priority"] != "P2" || task["size"] != "S" || len(task["acceptance"].([]any)) != 2 {
		t.Fatalf("promoted = %v", task)
	}
	subject, body := f.log1()
	if subject != "task 5: ready by deepseek" {
		t.Fatalf("subject = %q", subject)
	}
	if !strings.Contains(body, "State: ready") || !strings.Contains(body, "Agent: deepseek") {
		t.Fatalf("trailers:\n%s", body)
	}
	f.fail(tasks.CodeWrongState, "ready", "5", "--area", "glyph/input")
	f.usage("ready", "5", "--priority", "P7")
	f.usage("ready", "5", "--size", "XL")
	f.usage("ready")
}

func TestFullLifecycleThroughCLI(t *testing.T) {
	f := newFixture(t)
	f.ok("add", "New work", "--project", "glyph", "--area", "glyph/input", "--agent", "deepseek", "--priority", "P1", "--size", "M", "--accept", "green")
	f.ok("ready", "6", "--accept", "green")
	obj := f.ok("next", "--project", "glyph")
	if obj["task"].(map[string]any)["id"].(float64) != 4 {
		t.Fatalf("next picked %v", obj["task"].(map[string]any)["id"])
	}
	f.ok("claim", "6", "--agent", "deepseek", "--force")
	f.ok("renew", "6", "--agent", "deepseek", "--lease", "30m")
	f.ok("review", "6", "--agent", "deepseek", "--branch", "feat/new-work")
	f.ok("done", "6", "--agent", "savant")
	if f.stateOf(6) != "done" {
		t.Fatalf("state = %s", f.stateOf(6))
	}
	// History for the task: add, ready, claim, renew, review, done.
	entries := f.ok("log", "6")["entries"].([]any)
	var states []string
	for i := len(entries) - 1; i >= 0; i-- {
		states = append(states, entries[i].(map[string]any)["state"].(string))
	}
	want := "inbox,ready,claimed,claimed,review,done"
	if got := strings.Join(states, ","); got != want {
		t.Fatalf("state history = %s, want %s", got, want)
	}
	if st := git(t, f.dir, "status", "--porcelain"); st != "" {
		t.Fatalf("dirty store after lifecycle: %q", st)
	}
}
