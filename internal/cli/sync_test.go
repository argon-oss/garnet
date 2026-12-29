package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/argon-oss/garnet/internal/tasks"
)

func jsonUnmarshal(s string, v any) error { return json.Unmarshal([]byte(s), v) }

// newCliFixtureWithOrigin adds a bare origin to the fixture store and pushes
// main to it.
func (f *fixture) withOrigin() string {
	f.t.Helper()
	bare := filepath.Join(f.t.TempDir(), "origin.git")
	if err := os.MkdirAll(bare, 0o755); err != nil {
		f.t.Fatal(err)
	}
	git(f.t, bare, "init", "-q", "--bare", "-b", "main")
	git(f.t, f.dir, "remote", "add", "origin", bare)
	git(f.t, f.dir, "push", "-q", "-u", "origin", "main")
	return bare
}

// commitEmpty makes a local commit in the fixture store without touching
// the tasks, simulating accumulated task commits for the ahead counter.
func (f *fixture) commitEmpty(msg string) {
	git(f.t, f.dir, "commit", "-q", "--allow-empty", "-m", msg)
}

func TestSyncDryRunAndThreshold(t *testing.T) {
	f := newFixture(t)
	bare := f.withOrigin()
	f.commitEmpty(`task 6: add "A"`)
	f.commitEmpty(`task 7: add "B"`)

	// Default threshold comes from routing defaults.sync_every = 5: two
	// commits ahead is below it.
	obj := f.ok("sync", "--dry-run")
	if obj["dryRun"] != true || obj["ahead"].(float64) != 2 || obj["behind"].(float64) != 0 || obj["every"].(float64) != 5 || obj["pushed"] != false || obj["pulled"] != false {
		t.Fatalf("dry-run = %v", obj)
	}
	actions := obj["actions"].([]any)
	if len(actions) != 1 || actions[0].(map[string]any)["action"] != "none" {
		t.Fatalf("actions = %v", actions)
	}
	// The explicit flag lowers the threshold: a push is planned, not done.
	obj = f.ok("sync", "--dry-run", "--sync-every", "2")
	actions = obj["actions"].([]any)
	if obj["every"].(float64) != 2 || len(actions) != 1 || actions[0].(map[string]any)["action"] != "push" || !strings.Contains(actions[0].(map[string]any)["detail"].(string), "git push origin main") {
		t.Fatalf("dry-run at threshold = %v", obj)
	}
	if got := git(t, bare, "rev-parse", "main"); got != git(t, f.dir, "rev-parse", "origin/main") {
		t.Fatal("dry-run must not push")
	}
	// Table output.
	code, out, _ := f.run("sync", "--dry-run", "--sync-every", "2")
	if code != 0 || !strings.Contains(out, "ahead 2, behind 0 of origin/main (threshold 2) (dry run)") || !strings.Contains(out, "push  git push origin main") {
		t.Fatalf("sync table:\n%s", out)
	}

	// Real sync below the threshold does nothing.
	obj = f.ok("sync")
	if obj["pushed"] != false || obj["pulled"] != false || obj["ahead"].(float64) != 2 {
		t.Fatalf("below threshold = %v", obj)
	}
	// --force pushes regardless.
	obj = f.ok("sync", "--force")
	if obj["pushed"] != true || obj["ahead"].(float64) != 0 {
		t.Fatalf("force = %v", obj)
	}
	if git(t, bare, "rev-parse", "main") != git(t, f.dir, "rev-parse", "HEAD") {
		t.Fatal("force push did not update origin/main")
	}
	// Two more commits reach the default threshold of 5? No: after the push
	// ahead is 0, so add five commits and let the default threshold push.
	for i := 0; i < 5; i++ {
		f.commitEmpty("task: batch")
	}
	obj = f.ok("sync")
	if obj["pushed"] != true || obj["every"].(float64) != 5 {
		t.Fatalf("at default threshold = %v", obj)
	}
	if git(t, bare, "log", "-1", "--format=%s", "main") != "task: batch" {
		t.Fatal("origin/main was not updated by the threshold push")
	}
}

func TestSyncRefusesDirtyStore(t *testing.T) {
	f := newFixture(t)
	f.withOrigin()
	before := f.commitCount()
	writeStoreFile(t, f.dir, "scratch.txt", "wip")
	f.fail(tasks.CodeStoreDirty, "sync")
	f.fail(tasks.CodeStoreDirty, "sync", "--force")
	// Dry-run also refuses a dirty store.
	code, obj, _ := f.runJSON("sync", "--dry-run")
	if code != 1 || obj["code"] != "store_dirty" || !strings.Contains(obj["error"].(string), "scratch.txt") {
		t.Fatalf("dirty dry-run: %d %v", code, obj)
	}
	if f.commitCount() != before {
		t.Fatal("sync must not commit")
	}
	f.usage("sync", "--sync-every", "0")
	f.usage("sync", "--sync-every", "abc")
	f.usage("sync", "--sync-every")
	f.usage("sync", "extra")
}

func TestSyncPullsRebaseThenPushes(t *testing.T) {
	f := newFixture(t)
	bare := f.withOrigin()
	other := filepath.Join(t.TempDir(), "other")
	git(t, "", "clone", "-q", bare, other)

	// The other clone pushes a new task.
	writeStoreFile(t, other, "tasks/0006-remote.json", taskJSON(t, &tasks.Task{
		Schema: 1, ID: 6, Title: "Remote task", Kind: tasks.KindTask, State: tasks.StateReady,
		Project: "glyph", Area: "glyph/text", Agent: "muse", Priority: "P1", Size: "M",
		Created: "2026-12-28", Updated: "2026-12-28", Acceptance: []string{"ok"},
	}))
	git(t, other, "add", "tasks/0006-remote.json")
	git(t, other, "commit", "-q", "-m", `task 6: add "Remote task"`)
	git(t, other, "push", "-q", "origin", "main")

	// The local clone has one local commit.
	f.commitEmpty("task 7: local")
	obj := f.ok("sync", "--dry-run", "--force")
	if obj["ahead"].(float64) != 1 || obj["behind"].(float64) != 1 || obj["pushed"] != false || obj["pulled"] != false {
		t.Fatalf("dry-run = %v", obj)
	}
	actions := obj["actions"].([]any)
	if len(actions) != 2 || actions[0].(map[string]any)["action"] != "pull" || actions[1].(map[string]any)["action"] != "push" {
		t.Fatalf("actions = %v", actions)
	}
	// Dry-run left the working tree and history alone.
	if _, err := os.Stat(filepath.Join(f.dir, "tasks/0006-remote.json")); !os.IsNotExist(err) {
		t.Fatalf("dry-run pulled the remote task: %v", err)
	}
	if git(t, f.dir, "log", "-1", "--format=%s") != "task 7: local" {
		t.Fatal("dry-run changed local HEAD")
	}

	obj = f.ok("sync", "--force")
	if obj["pulled"] != true || obj["pushed"] != true || obj["ahead"].(float64) != 0 || obj["behind"].(float64) != 0 {
		t.Fatalf("sync = %v", obj)
	}
	if _, err := os.Stat(filepath.Join(f.dir, "tasks/0006-remote.json")); err != nil {
		t.Fatalf("remote task not pulled: %v", err)
	}
	if git(t, f.dir, "log", "-1", "--format=%s") != "task 7: local" {
		t.Fatalf("local commit not on top after rebase: %q", git(t, f.dir, "log", "-1", "--format=%s"))
	}
	if git(t, bare, "rev-parse", "main") != git(t, f.dir, "rev-parse", "HEAD") {
		t.Fatal("push did not reach origin/main")
	}
	// The pulled task parses and lists.
	if got := f.ok("list", "--state", "ready")["tasks"].([]any); len(got) != 4 {
		t.Fatalf("ready count after pull = %d", len(got))
	}
}

func TestSyncConflictNeverForcePushes(t *testing.T) {
	f := newFixture(t)
	bare := f.withOrigin()
	other := filepath.Join(t.TempDir(), "other")
	git(t, "", "clone", "-q", bare, other)

	// The other clone blocks task 3 and pushes.
	otherSvc := &fixture{t: t, dir: other, now: clock}
	otherSvc.svc = otherSvc.newService()
	otherSvc.ok("block", "3", "--agent", "muse", "remote block")
	git(t, other, "push", "-q", "origin", "main")

	// The local clone cancels the same task, changing the same lines of the
	// file differently: the rebase cannot merge both edits.
	f.ok("cancel", "3", "--reason", "local cancel")
	localHead := git(t, f.dir, "rev-parse", "HEAD")
	bareTip := git(t, bare, "rev-parse", "main")

	// Trigger sync: it fetches, tries pull --rebase, hits a conflict, aborts
	// and reports sync_conflict. The bare origin is never force-pushed.
	obj := f.fail(tasks.CodeSyncConflict, "sync", "--force")
	if !strings.Contains(obj["error"].(string), "sync_conflict") && !strings.Contains(obj["error"].(string), "rebase") {
		t.Fatalf("error = %v", obj["error"])
	}
	if got := git(t, bare, "rev-parse", "main"); got != bareTip {
		t.Fatalf("origin main changed during failed sync: %s -> %s", bareTip, got)
	}
	if got := git(t, f.dir, "rev-parse", "HEAD"); got != localHead {
		t.Fatalf("local HEAD changed after aborted rebase: %s -> %s", localHead, got)
	}
	if st := git(t, f.dir, "status", "--porcelain"); st != "" {
		t.Fatalf("working tree left dirty after aborted rebase: %q", st)
	}
	// The clone is now behind by one and ahead by one; a human resolves it.
	code, obj, _ := f.runJSON("sync", "--dry-run")
	if code != 0 || obj["behind"].(float64) != 1 || obj["ahead"].(float64) != 1 {
		t.Fatalf("dry-run after conflict: %d %v", code, obj)
	}
}

func TestLogCommand(t *testing.T) {
	f := newFixture(t)
	// No commits with trailers yet: only the untrailed seed commit is filtered
	// out of the per-task query, while the full log lists it with empty
	// agent/state.
	obj := f.ok("log")
	if entries := obj["entries"].([]any); len(entries) != 1 {
		t.Fatalf("log = %v", obj["entries"])
	} else if e := entries[0].(map[string]any); e["subject"] != "seed: store" || e["agent"] != "" || e["state"] != "" {
		t.Fatalf("seed entry = %v", e)
	}
	if obj := f.ok("log", "4"); len(obj["entries"].([]any)) != 0 {
		t.Fatalf("log 4 before any change = %v", obj["entries"])
	}

	f.now = clock.Add(5 * time.Minute)
	f.ok("claim", "4", "--agent", "deepseek")
	f.ok("block", "4", "--agent", "deepseek", "needs design input")
	f.ok("unblock", "4", "--agent", "deepseek")
	f.ok("claim", "4", "--agent", "deepseek", "--force")
	f.ok("review", "4", "--agent", "deepseek", "--branch", "feat/input-fix")
	f.ok("done", "4", "--agent", "savant")

	obj = f.ok("log", "4")
	entries := obj["entries"].([]any)
	if len(entries) != 6 {
		t.Fatalf("log 4 count = %d: %v", len(entries), entries)
	}
	// Newest first.
	want := []struct{ state, agent, reason string }{
		{"done", "savant", ""},
		{"review", "deepseek", ""},
		{"claimed", "deepseek", ""},
		{"ready", "deepseek", ""}, // unblock
		{"blocked", "deepseek", "needs design input"},
		{"claimed", "deepseek", ""},
	}
	for i, w := range want {
		e := entries[i].(map[string]any)
		reason, _ := e["reason"].(string)
		if e["state"] != w.state || e["agent"] != w.agent || reason != w.reason {
			t.Fatalf("entry %d = %v, want %+v", i, e, w)
		}
		if e["task"].(float64) != 4 {
			t.Fatalf("entry %d task = %v", i, e["task"])
		}
		if sha, _ := e["sha"].(string); len(sha) < 7 || len(sha) > 12 {
			t.Fatalf("entry %d sha = %q", i, e["sha"])
		}
		if subject, _ := e["subject"].(string); !strings.HasPrefix(subject, "task 4: ") {
			t.Fatalf("entry %d subject = %q", i, e["subject"])
		}
	}
	// The full log includes the seed commit and all task commits (the routing
	// file was only in the seed commit).
	if all := f.ok("log")["entries"].([]any); len(all) != 7 {
		t.Fatalf("full log count = %d", len(all))
	}
	// Table mode prints one line per commit with the parsed trailers.
	code, out, _ := f.run("log", "4")
	if code != 0 {
		t.Fatalf("log exit %d", code)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 7 || !strings.HasPrefix(lines[0], "SHA") {
		t.Fatalf("log table lines:\n%s", out)
	}
	if !strings.Contains(lines[1], "task 4: done by savant") || !strings.Contains(lines[1], "savant") || !strings.Contains(lines[1], "done") {
		t.Fatalf("newest log line: %q", lines[1])
	}
	f.usage("log", "1", "2")
	f.usage("log", "abc")
}

func TestSyncRespectsStoreLock(t *testing.T) {
	f := newFixture(t)
	bare := f.withOrigin()
	f.commitEmpty("task 6: local")
	bareBefore := git(t, bare, "rev-parse", "main")

	// A fresh lock held by another process refuses a real sync without
	// touching origin or the lock.
	lockContent := "pid=4242\nagent=deepseek\ntime=2026-12-28T09:59:00Z\n"
	writeStoreFile(t, f.dir, ".git/garnet.lock", lockContent)
	obj := f.fail(tasks.CodeStoreLocked, "sync", "--force")
	if !strings.Contains(obj["error"].(string), "deepseek") || !strings.Contains(obj["error"].(string), "pid 4242") {
		t.Fatalf("lock error = %v", obj["error"])
	}
	if got := git(t, bare, "rev-parse", "main"); got != bareBefore {
		t.Fatalf("origin changed under a held lock: %s -> %s", bareBefore, got)
	}
	if got := git(t, f.dir, "log", "-1", "--format=%s"); got != "task 6: local" {
		t.Fatalf("local HEAD changed under a held lock: %q", got)
	}
	raw, err := os.ReadFile(filepath.Join(f.dir, ".git/garnet.lock"))
	if err != nil || string(raw) != lockContent {
		t.Fatalf("lock was modified: %q, %v", raw, err)
	}
	// Dry-run is read-only and proceeds despite the lock.
	obj = f.ok("sync", "--dry-run", "--force")
	if obj["pushed"] != false || obj["ahead"].(float64) != 1 || obj["behind"].(float64) != 0 {
		t.Fatalf("dry-run under lock = %v", obj)
	}
	if got := git(t, bare, "rev-parse", "main"); got != bareBefore {
		t.Fatal("dry-run pushed under lock")
	}

	// A stale lock is also a store_locked refusal until doctor --fix-lock.
	f.now = clock.Add(11 * time.Minute)
	obj = f.fail(tasks.CodeStoreLocked, "sync")
	if !strings.Contains(obj["error"].(string), "doctor --fix-lock") {
		t.Fatalf("stale lock error = %v", obj["error"])
	}
	if got := git(t, bare, "rev-parse", "main"); got != bareBefore {
		t.Fatal("stale lock did not stop sync")
	}
	if _, err := os.Stat(filepath.Join(f.dir, ".git/garnet.lock")); err != nil {
		t.Fatalf("sync removed the lock: %v", err)
	}
	f.ok("doctor", "--fix-lock")
	// With the lock gone, sync proceeds and leaves no lock behind.
	f.now = clock
	obj = f.ok("sync", "--force")
	if obj["pushed"] != true {
		t.Fatalf("sync after fix-lock = %v", obj)
	}
	if _, err := os.Stat(filepath.Join(f.dir, ".git/garnet.lock")); !os.IsNotExist(err) {
		t.Fatalf("sync leaked the lock: %v", err)
	}
	// A failing sync (conflict) also releases the lock.
	f.commitEmpty("task 7: local two")
	writeStoreFile(t, f.dir, "tasks/0006-remote.json", taskJSON(t, &tasks.Task{
		Schema: 1, ID: 6, Title: "Remote", Kind: tasks.KindTask, State: tasks.StateReady,
		Project: "glyph", Area: "glyph/text", Agent: "muse", Created: "2026-12-28", Updated: "2026-12-28", Acceptance: []string{"ok"},
	}))
	git(t, f.dir, "add", "tasks/0006-remote.json")
	git(t, f.dir, "commit", "-q", "-m", "task 6: remote")
	git(t, f.dir, "push", "-q", "origin", "main")
	other := filepath.Join(t.TempDir(), "other")
	git(t, "", "clone", "-q", bare, other)
	otherSvc := &fixture{t: t, dir: other, now: clock}
	otherSvc.svc = otherSvc.newService()
	otherSvc.ok("block", "4", "--agent", "muse", "remote block")
	git(t, other, "push", "-q", "origin", "main")
	f.ok("cancel", "4", "--reason", "local cancel")
	f.fail(tasks.CodeSyncConflict, "sync", "--force")
	if _, err := os.Stat(filepath.Join(f.dir, ".git/garnet.lock")); !os.IsNotExist(err) {
		t.Fatalf("failed sync leaked the lock: %v", err)
	}
}

func TestHelpMatchesCommandFlags(t *testing.T) {
	// Every flag in every command's FlagSet must be documented in its help
	// text, and every "--flag" mentioned in help must exist in the FlagSet.
	flagSets := map[string][]flagDef{
		"add": addFlags, "list": {{name: "state"}, {name: "project"}, {name: "agent"}, {name: "kind"}},
		"show": nil, "next": nextFlags, "claim": claimFlags, "renew": renewFlags,
		"release": releaseFlags, "reclaim": reclaimFlags, "block": blockFlags,
		"unblock": {{name: "agent"}}, "review": reviewFlags, "done": {{name: "agent"}},
		"cancel": cancelFlags, "ready": readyFlags, "log": logFlags, "doctor": doctorFlags,
		"sync": syncFlags,
	}
	re := regexp.MustCompile(`--[a-z][a-z-]*`)
	for cmd, defs := range flagSets {
		text, ok := commandHelp[cmd]
		if !ok {
			t.Fatalf("command %s has no help text", cmd)
		}
		// Global flags accepted by every command.
		known := map[string]bool{"--store": true, "--json": true}
		for _, d := range defs {
			known["--"+d.name] = true
			if !strings.Contains(text, "--"+d.name) {
				t.Errorf("help for %s does not document --%s", cmd, d.name)
			}
		}
		// Check the usage line and the flag documentation lines; prose may
		// mention git flags such as --rebase.
		for _, line := range strings.Split(text, "\n") {
			if !strings.HasPrefix(line, "usage:") && !strings.HasPrefix(line, "  --") {
				continue
			}
			for _, m := range re.FindAllString(line, -1) {
				if !known[m] {
					t.Errorf("help for %s mentions %s, which is not a flag: %q", cmd, m, line)
				}
			}
		}
	}
	// Every dispatchable implemented command has help text; the reserved
	// gate/worktree stubs use their summary.
	f := newFixture(t)
	for _, c := range f.svc.commands() {
		if c.name == "version" || c.name == "help" || c.name == "gate" || c.name == "worktree" {
			continue
		}
		if _, ok := commandHelp[c.name]; !ok {
			t.Errorf("command %s has no help text", c.name)
		}
	}
	// --explain was removed from next help because next has no such flag.
	if strings.Contains(commandHelp["next"], "--explain") {
		t.Error("next help still documents --explain")
	}
	f.usage("next", "--explain")
}

func TestHelpAndVersion(t *testing.T) {
	f := newFixture(t)
	code, out, _ := f.run("help")
	if code != 0 || !strings.Contains(out, "usage: garnet") || !strings.Contains(out, "claim") || !strings.Contains(out, "sync") {
		t.Fatalf("help:\n%s", out)
	}
	code, out, _ = f.run("help", "claim")
	if code != 0 || !strings.Contains(out, "usage: garnet claim <id> --agent A") {
		t.Fatalf("help claim:\n%s", out)
	}
	code, out, _ = f.run("--help")
	_ = out
	if code != 0 {
		t.Fatalf("--help exit %d", code)
	}
	// No arguments prints the usage text on stderr and exits 2.
	f.out.Reset()
	f.err.Reset()
	if code := f.newService().Run(nil); code != 2 || !strings.Contains(f.err.String(), "usage: garnet") || f.out.Len() != 0 {
		t.Fatalf("no args: exit=%d out=%q err=%q", code, f.out.String(), f.err.String())
	}
	f.usage("help", "nope")
	obj := f.ok("version")
	if obj["version"] == "" {
		t.Fatalf("version = %v", obj)
	}
}

func TestGlobalFlagsAndDispatchErrors(t *testing.T) {
	f := newFixture(t)
	// --store before the subcommand works.
	f.out.Reset()
	f.err.Reset()
	if code := f.newService().Run([]string{"--store", f.dir, "list"}); code != 0 {
		t.Fatalf("--store before command: exit %d stderr=%q", code, f.err.String())
	}
	if !strings.Contains(f.out.String(), "ID") || !strings.Contains(f.out.String(), "Bidi conformance") {
		t.Fatalf("--store before command output:\n%s", f.out.String())
	}
	// Unknown command is a usage error in both modes.
	f.usage("frobnicate")
	f.usage()
	// Reserved commands are not implemented yet and fail as usage errors.
	f.usage("gate", "1")
	f.usage("worktree", "1")
	// Unknown flags before the command.
	f.usage("--bogus", "list")
	// GARNET_STORE selects the store when --store is absent.
	t.Setenv("GARNET_STORE", f.dir)
	f.out.Reset()
	f.err.Reset()
	if code := f.newService().Run([]string{"list", "--state", "claimed"}); code != 0 {
		t.Fatalf("GARNET_STORE list exit %d stderr=%q", code, f.err.String())
	}
	if !strings.Contains(f.out.String(), "Bidi conformance") || strings.Contains(f.out.String(), "P0 input fix") {
		t.Fatalf("GARNET_STORE list output:\n%s", f.out.String())
	}
	// A store path that is not a git repository is an invalid_store refusal.
	notRepo := t.TempDir()
	code, obj, _ := func() (int, map[string]any, string) {
		f.extra = []string{"--store", notRepo, "--json"}
		defer func() { f.extra = nil }()
		c, o, e := f.run("list")
		var m map[string]any
		_ = jsonUnmarshal(o, &m)
		return c, m, e
	}()
	if code != 1 || obj["code"] != "invalid_store" {
		t.Fatalf("not a repo: exit=%d obj=%v", code, obj)
	}
	// --store without a value is a usage error.
	f.usage("--store")
}
