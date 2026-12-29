package store

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/argon-oss/garnet/internal/tasks"
)

// gitCmd builds a git command with an identity and isolated global config,
// used by helpers that run outside the repository directory.
func gitCmd(dir string, args ...string) *exec.Cmd {
	if dir != "" {
		args = append([]string{"-C", dir}, args...)
	}
	cmd := exec.Command("git", args...)
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME="+testName, "GIT_AUTHOR_EMAIL="+testEmail,
		"GIT_COMMITTER_NAME="+testName, "GIT_COMMITTER_EMAIL="+testEmail,
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null",
	)
	return cmd
}

// makeBareOrigin creates a bare repository and a working clone of it with one
// seed commit. It returns the bare path and the clone path.
func makeBareOrigin(t *testing.T) (bare, clone string) {
	t.Helper()
	bare = filepath.Join(t.TempDir(), "origin.git")
	if err := os.MkdirAll(bare, 0o755); err != nil {
		t.Fatal(err)
	}
	runGitT(t, bare, "init", "-q", "--bare", "-b", "main")
	clone = filepath.Join(t.TempDir(), "clone")
	runGitT(t, "", "clone", "-q", bare, clone)
	if err := os.MkdirAll(filepath.Join(clone, "tasks"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(clone, ".gitignore"), ".git/garnet/\n.git/garnet.lock\n")
	writeFile(t, filepath.Join(clone, "tasks/0001-seed.json"), seedJSON(1, "Seed task", tasks.StateReady))
	runGitT(t, clone, "add", ".gitignore", "tasks/0001-seed.json")
	runGitT(t, clone, "commit", "-q", "-m", "seed: task store")
	runGitT(t, clone, "push", "-q", "-u", "origin", "main")
	return bare, clone
}

// cloneOrigin clones the bare origin into a fresh directory with identity
// configured.
func cloneOrigin(t *testing.T, bare string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "other")
	runGitT(t, "", "clone", "-q", bare, dir)
	return dir
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// addCommit makes an empty commit in dir.
func addCommit(t *testing.T, dir, msg string) {
	t.Helper()
	runGitT(t, dir, "commit", "-q", "--allow-empty", "-m", msg)
}

func TestSyncDryRunAheadAndPushThreshold(t *testing.T) {
	_, clone := makeBareOrigin(t)
	s := openRepo(t, clone)
	// Two local commits ahead: below the default threshold of five.
	addCommit(t, clone, `task 2: add "A"`)
	addCommit(t, clone, `task 3: add "B"`)

	res, err := s.Sync(SyncOptions{Every: 5, DryRun: true})
	if err != nil {
		t.Fatalf("Sync dry-run: %v", err)
	}
	if !res.DryRun || res.Ahead != 2 || res.Behind != 0 || res.Every != 5 || res.Pushed {
		t.Fatalf("unexpected result: %+v", res)
	}
	if len(res.Actions) != 1 || res.Actions[0].Action != "none" {
		t.Fatalf("below threshold must not plan a push: %+v", res.Actions)
	}

	// At the threshold a push is planned, and dry-run does not perform it
	// even though the ahead count is refreshed from origin during dry-run.
	res, err = s.Sync(SyncOptions{Every: 2, DryRun: true})
	if err != nil {
		t.Fatalf("Sync dry-run at threshold: %v", err)
	}
	if res.Ahead != 2 {
		t.Fatalf("ahead = %d, want 2", res.Ahead)
	}
	if len(res.Actions) != 1 || res.Actions[0].Action != "push" || !strings.Contains(res.Actions[0].Detail, "git push origin main") {
		t.Fatalf("expected push plan, got %+v", res.Actions)
	}
	if ahead, _ := s.DiffCounts("origin/main", "HEAD"); ahead != 2 {
		t.Fatalf("dry-run must not push; ahead still %d", ahead)
	}
	// Force plans a push below the threshold.
	res, err = s.Sync(SyncOptions{Every: 5, Force: true, DryRun: true})
	if err != nil {
		t.Fatalf("Sync dry-run force: %v", err)
	}
	if len(res.Actions) != 1 || res.Actions[0].Action != "push" {
		t.Fatalf("force must plan a push: %+v", res.Actions)
	}
}

func TestSyncPushesOnlyAtThresholdOrForce(t *testing.T) {
	_, clone := makeBareOrigin(t)
	s := openRepo(t, clone)
	addCommit(t, clone, "c1")
	addCommit(t, clone, "c2")

	res, err := s.Sync(SyncOptions{Every: 5})
	if err != nil {
		t.Fatalf("Sync below threshold: %v", err)
	}
	if res.Pushed || res.Ahead != 2 {
		t.Fatalf("below threshold must not push: %+v", res)
	}
	// Force pushes even below the threshold.
	res, err = s.Sync(SyncOptions{Every: 5, Force: true})
	if err != nil {
		t.Fatalf("Sync force: %v", err)
	}
	if !res.Pushed || res.Ahead != 0 {
		t.Fatalf("force must push: %+v", res)
	}
	if got, want := runGitT(t, clone, "rev-parse", "origin/main"), runGitT(t, clone, "rev-parse", "HEAD"); got != want {
		t.Fatalf("origin/main = %s, HEAD = %s", got, want)
	}
	// At the threshold (2), no force needed.
	addCommit(t, clone, "c3")
	addCommit(t, clone, "c4")
	res, err = s.Sync(SyncOptions{Every: 2})
	if err != nil {
		t.Fatalf("Sync at threshold: %v", err)
	}
	if !res.Pushed {
		t.Fatalf("at threshold must push: %+v", res)
	}
	// Nothing to do once in sync.
	res, err = s.Sync(SyncOptions{Every: 5})
	if err != nil {
		t.Fatalf("Sync in sync: %v", err)
	}
	if res.Pushed || res.Pulled || len(res.Actions) != 0 {
		t.Fatalf("in-sync result: %+v", res)
	}
}

func TestSyncRejectsBadOptionsAndDirtyStore(t *testing.T) {
	_, clone := makeBareOrigin(t)
	s := openRepo(t, clone)
	if _, err := s.Sync(SyncOptions{Every: 0}); tasks.CodeOf(err) != tasks.CodeUsage {
		t.Fatalf("zero every: %v", err)
	}
	writeFile(t, filepath.Join(clone, "notes.txt"), "wip")
	if _, err := s.Sync(SyncOptions{Every: 5, DryRun: true}); tasks.CodeOf(err) != tasks.CodeStoreDirty {
		t.Fatalf("dirty dry-run: %v (%s)", err, tasks.CodeOf(err))
	}
	if _, err := s.Sync(SyncOptions{Every: 5, Force: true}); tasks.CodeOf(err) != tasks.CodeStoreDirty || !strings.Contains(err.Error(), "notes.txt") {
		t.Fatalf("dirty sync: %v", err)
	}
}

func TestSyncPullsRebaseThenPushes(t *testing.T) {
	bare, clone := makeBareOrigin(t)
	other := cloneOrigin(t, bare)
	// Another clone pushes a commit; the first clone has its own local commit.
	writeFile(t, filepath.Join(other, "tasks/0002-remote.json"), seedJSON(2, "Remote task", tasks.StateReady))
	runGitT(t, other, "add", "tasks/0002-remote.json")
	runGitT(t, other, "commit", "-q", "-m", `task 2: add "Remote task"`)
	runGitT(t, other, "push", "-q", "origin", "main")

	s := openRepo(t, clone)
	addCommit(t, clone, `task 3: add "Local task"`)

	// Dry-run reports the pull (behind) and the push (force).
	res, err := s.Sync(SyncOptions{Every: 5, Force: true, DryRun: true})
	if err != nil {
		t.Fatalf("dry-run: %v", err)
	}
	if res.Ahead != 1 || res.Behind != 1 {
		t.Fatalf("ahead/behind = %d/%d, want 1/1", res.Ahead, res.Behind)
	}
	if len(res.Actions) != 2 || res.Actions[0].Action != "pull" || res.Actions[1].Action != "push" {
		t.Fatalf("plan = %+v", res.Actions)
	}

	res, err = s.Sync(SyncOptions{Every: 5, Force: true})
	if err != nil {
		t.Fatalf("Sync: %v", err)
	}
	if !res.Pulled || !res.Pushed {
		t.Fatalf("expected pull and push: %+v", res)
	}
	if _, err := os.Stat(filepath.Join(clone, "tasks/0002-remote.json")); err != nil {
		t.Fatalf("remote task not pulled: %v", err)
	}
	if got := runGitT(t, clone, "log", "-1", "--format=%s"); got != `task 3: add "Local task"` {
		t.Fatalf("local commit not on top after rebase: %q", got)
	}
	if got, want := runGitT(t, clone, "rev-parse", "origin/main"), runGitT(t, clone, "rev-parse", "HEAD"); got != want {
		t.Fatal("push did not update origin/main")
	}
}

func TestSyncRebaseConflictIsSyncConflictAndNeverPushes(t *testing.T) {
	bare, clone := makeBareOrigin(t)
	other := cloneOrigin(t, bare)
	// The remote clone edits the seed task and pushes.
	remoteTask := strings.Replace(seedJSON(1, "Seed task", tasks.StateReady), "seed context", "remote context", 1)
	writeFile(t, filepath.Join(other, "tasks/0001-seed.json"), remoteTask)
	runGitT(t, other, "commit", "-q", "-am", "task 1: block by remote")
	runGitT(t, other, "push", "-q", "origin", "main")
	bareTip := runGitT(t, bare, "rev-parse", "main")

	// The local clone edits the same task differently.
	s := openRepo(t, clone)
	if _, err := s.Update(1, CommitSpec{Agent: "muse", Subject: "block by muse", Reason: "local reason"}, func(task *tasks.Task) (*tasks.Task, bool, error) {
		next, err := tasks.Block(task, "muse", "local reason", false, t0)
		return next, true, err
	}); err != nil {
		t.Fatalf("local Update: %v", err)
	}
	localHead := runGitT(t, clone, "rev-parse", "HEAD")

	_, err := s.Sync(SyncOptions{Every: 1, Force: true})
	if tasks.CodeOf(err) != tasks.CodeSyncConflict {
		t.Fatalf("want sync_conflict, got %v (%s)", err, tasks.CodeOf(err))
	}
	// No force-push: the bare origin is unchanged.
	if got := runGitT(t, bare, "rev-parse", "main"); got != bareTip {
		t.Fatalf("origin changed during failed sync: %s -> %s", bareTip, got)
	}
	// The failed rebase was aborted; the local commit is still there.
	if got := runGitT(t, clone, "rev-parse", "HEAD"); got != localHead {
		t.Fatalf("local HEAD changed: %s -> %s", localHead, got)
	}
	if st := runGitT(t, clone, "status", "--porcelain"); st != "" {
		t.Fatalf("working tree not clean after aborted rebase: %q", st)
	}
}

func TestSyncAncestorCheckRejectsDivergedOriginWithoutForcePush(t *testing.T) {
	// The remote-tracking ref origin/main moves between the pull step and
	// the push step (simulated through BeforePush). The commit it now points
	// at edits the same task differently, so the one allowed rebase fails.
	// Sync must report sync_conflict and never force-push.
	bare, clone := makeBareOrigin(t)
	other := cloneOrigin(t, bare)
	originBefore := runGitT(t, bare, "rev-parse", "main")

	s := openRepo(t, clone)
	if _, err := s.Update(1, CommitSpec{Agent: "muse", Subject: "block by muse", Reason: "local"}, func(task *tasks.Task) (*tasks.Task, bool, error) {
		next, err := tasks.Block(task, "muse", "local", false, t0)
		return next, true, err
	}); err != nil {
		t.Fatalf("local Update: %v", err)
	}
	localHead := runGitT(t, clone, "rev-parse", "HEAD")

	// A divergent commit on the remote, published on a side branch only.
	remoteTask := strings.Replace(seedJSON(1, "Seed task", tasks.StateReady), "seed context", "divergent context", 1)
	writeFile(t, filepath.Join(other, "tasks/0001-seed.json"), remoteTask)
	runGitT(t, other, "commit", "-q", "-am", "task 1: block by remote")
	runGitT(t, other, "push", "-q", "origin", "HEAD:refs/heads/rogue")
	rogue := runGitT(t, other, "rev-parse", "HEAD")

	s.BeforePush = func() error {
		runGitT(t, clone, "fetch", "-q", "origin", "rogue:refs/remotes/origin/main")
		return nil
	}
	_, err := s.Sync(SyncOptions{Every: 1, Force: true})
	if tasks.CodeOf(err) != tasks.CodeSyncConflict {
		t.Fatalf("want sync_conflict, got %v (%s)", err, tasks.CodeOf(err))
	}
	// No force-push: the bare origin's main is unchanged and rogue was never
	// merged or pushed onto main.
	if got := runGitT(t, bare, "rev-parse", "main"); got != originBefore {
		t.Fatalf("origin main changed during rejected sync: %s -> %s", originBefore, got)
	}
	if got := runGitT(t, clone, "rev-parse", "refs/remotes/origin/main"); got != rogue {
		t.Fatalf("test setup: origin/main = %s, want %s", got, rogue)
	}
	// The rebase was aborted: the local commit is still in place and the
	// working tree is clean.
	if got := runGitT(t, clone, "rev-parse", "HEAD"); got != localHead {
		t.Fatalf("local HEAD changed: %s -> %s", localHead, got)
	}
	if st := runGitT(t, clone, "status", "--porcelain"); st != "" {
		t.Fatalf("working tree not clean after aborted rebase: %q", st)
	}
}

func TestSyncTakesAndReleasesLock(t *testing.T) {
	_, clone := makeBareOrigin(t)
	s := openRepo(t, clone)
	addCommit(t, clone, "c1")
	// Another process holds the lock: real sync must refuse and push nothing.
	lock := Lock{PID: 4242, Agent: "muse", Time: t0.Add(-time.Minute)}
	writeFile(t, s.LockPath(), lock.String())
	before, _ := s.Head()
	originBefore, err := s.runGit("rev-parse", "refs/remotes/origin/main")
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.Sync(SyncOptions{Every: 1, Force: true, Agent: "deepseek"})
	if tasks.CodeOf(err) != tasks.CodeStoreLocked || !strings.Contains(err.Error(), "muse") {
		t.Fatalf("locked sync: %v (%s)", err, tasks.CodeOf(err))
	}
	after, _ := s.Head()
	originAfter, _ := s.runGit("rev-parse", "refs/remotes/origin/main")
	if before != after || originBefore != originAfter {
		t.Fatalf("sync mutated refs under lock: head %s->%s origin %s->%s", before, after, originBefore, originAfter)
	}
	if l, err := s.ReadLock(); err != nil || l.PID != 4242 {
		t.Fatalf("lock changed under refused sync: %+v %v", l, err)
	}
	// Dry-run does not take or check the lock.
	if _, err := s.Sync(SyncOptions{Every: 5, DryRun: true}); err != nil {
		t.Fatalf("dry-run under lock: %v", err)
	}
	if err := os.Remove(s.LockPath()); err != nil {
		t.Fatal(err)
	}
	// During a real sync the lock is held (BeforePush observes it as an
	// outside reader would) and it is released afterwards.
	var holder Lock
	s.BeforePush = func() error {
		l, err := s.ReadLock()
		if err != nil {
			return err
		}
		holder = l
		return nil
	}
	if _, err := s.Sync(SyncOptions{Every: 1, Force: true, Agent: "deepseek"}); err != nil {
		t.Fatalf("sync: %v", err)
	}
	s.BeforePush = nil
	if holder.Agent != "deepseek" || holder.PID != os.Getpid() {
		t.Fatalf("lock during sync = %+v", holder)
	}
	if _, err := s.ReadLock(); !os.IsNotExist(err) {
		t.Fatalf("lock leaked after sync: %v", err)
	}
}

func TestSyncWithoutOrigin(t *testing.T) {
	dir := newRepo(t)
	s := openRepo(t, dir)
	tr, err := s.TrackingStatus()
	if err != nil || tr.HasOrigin {
		t.Fatalf("TrackingStatus = %+v, %v", tr, err)
	}
	if _, err := s.Sync(SyncOptions{Every: 5}); tasks.CodeOf(err) != tasks.CodeSyncConflict {
		t.Fatalf("sync without origin: %v (%s)", err, tasks.CodeOf(err))
	}
}

func TestLogParsesTrailers(t *testing.T) {
	dir := newRepo(t)
	s := openRepo(t, dir)
	if _, err := s.Update(2, CommitSpec{Agent: "deepseek", Subject: "claim by deepseek (lease 2026-12-28T11:00:00Z)"}, func(task *tasks.Task) (*tasks.Task, bool, error) {
		next, already, err := tasks.Claim(task, "deepseek", t0, time.Hour, nil)
		return next, !already, err
	}); err != nil {
		t.Fatalf("Update: %v", err)
	}
	all, err := s.Log(0)
	if err != nil {
		t.Fatalf("Log: %v", err)
	}
	if len(all) != 2 {
		t.Fatalf("want 2 commits touching tasks, got %d: %+v", len(all), all)
	}
	e := all[0]
	if e.Task != 2 || e.Agent != "deepseek" || e.State != "claimed" || e.Subject != "task 2: claim by deepseek (lease 2026-12-28T11:00:00Z)" {
		t.Fatalf("newest entry = %+v", e)
	}
	if len(e.SHA) < 7 || len(e.SHA) > 12 {
		t.Fatalf("sha = %q", e.SHA)
	}
	// The seed commit has no trailers, so task/agent/state stay empty.
	seed := all[1]
	if seed.Subject != "seed: store" || seed.Task != 0 || seed.Agent != "" || seed.State != "" {
		t.Fatalf("seed entry = %+v", seed)
	}

	// Filtering by task id.
	one, err := s.Log(2)
	if err != nil || len(one) != 1 || one[0].Task != 2 {
		t.Fatalf("Log(2) = %+v, %v", one, err)
	}
	none, err := s.Log(3)
	if err != nil || len(none) != 0 {
		t.Fatalf("Log(3) = %+v, %v", none, err)
	}
}

func TestLogIncludesReasonAndTaskFilter(t *testing.T) {
	dir := newRepo(t)
	s := openRepo(t, dir)
	if _, err := s.Update(3, CommitSpec{Agent: "deepseek", Subject: "cancel by human", Reason: "superseded\nby another task"}, func(task *tasks.Task) (*tasks.Task, bool, error) {
		next, err := tasks.Cancel(task, "superseded by another task", t0)
		return next, true, err
	}); err != nil {
		t.Fatalf("Update: %v", err)
	}
	entries, err := s.Log(3)
	if err != nil || len(entries) != 1 {
		t.Fatalf("Log(3) = %+v, %v", entries, err)
	}
	e := entries[0]
	if e.State != "cancelled" || e.Reason != "superseded by another task" || e.Agent != "deepseek" {
		t.Fatalf("entry = %+v", e)
	}
}

func TestLogParsesBlankLineSeparatedTrailers(t *testing.T) {
	dir := newRepo(t)
	s := openRepo(t, dir)
	// The live store separates trailers with blank lines; log must parse both
	// that layout and the contiguous RFC-style block garnet writes.
	writeFile(t, filepath.Join(dir, "tasks/0002-event-handler-props.json"), seedFile(2))
	runGitT(t, dir, "commit", "-q", "-am", "task 2: claim by deepseek (lease 2026-12-29T07:20:00Z)\n\nTask: 2\n\nAgent: deepseek\n\nState: claimed")
	// A body that mentions trailers in prose before the real trailing block.
	writeFile(t, filepath.Join(dir, "tasks/0004-prose.json"), seedFile(4))
	runGitT(t, dir, "add", "tasks/0004-prose.json")
	runGitT(t, dir, "commit", "-q", "-m", "task 4: claim by muse\n\nTask: 4 is mentioned in prose.\nAgent: wrong\n\nTask: 4\nAgent: muse\nState: claimed\nReason: waiting on upstream")
	for _, tc := range []struct {
		subject, agent, state, reason string
		task                          int
	}{
		{"task 2: claim by deepseek (lease 2026-12-29T07:20:00Z)", "deepseek", "claimed", "", 2},
		{"task 4: claim by muse", "muse", "claimed", "waiting on upstream", 4},
	} {
		entries, err := s.Log(tc.task)
		if err != nil {
			t.Fatalf("Log(%d): %v", tc.task, err)
		}
		if len(entries) != 1 {
			t.Fatalf("Log(%d) = %+v, want one entry", tc.task, entries)
		}
		e := entries[0]
		if e.Subject != tc.subject || e.Task != tc.task || e.Agent != tc.agent || e.State != tc.state || e.Reason != tc.reason {
			t.Fatalf("Log(%d) entry = %+v", tc.task, e)
		}
	}
	// The seed commit has no trailers at all.
	all, err := s.Log(0)
	if err != nil {
		t.Fatalf("Log(0): %v", err)
	}
	seed := all[len(all)-1]
	if seed.Subject != "seed: store" || seed.Task != 0 || seed.Agent != "" || seed.State != "" || seed.Reason != "" {
		t.Fatalf("seed entry = %+v", seed)
	}
	// The contiguous block written by Update still parses.
	if _, err := s.Update(4, CommitSpec{Agent: "muse", Subject: "renew by muse"}, func(task *tasks.Task) (*tasks.Task, bool, error) {
		next, err := tasks.Renew(task, "muse", t0.Add(-10*time.Minute), time.Hour)
		return next, true, err
	}); err != nil {
		t.Fatalf("Update: %v", err)
	}
	entries, err := s.Log(4)
	if err != nil || len(entries) != 2 {
		t.Fatalf("contiguous log = %+v, %v", entries, err)
	}
	if e := entries[0]; e.Agent != "muse" || e.State != "claimed" || e.Task != 4 || e.Reason != "" || e.Subject != "task 4: renew by muse" {
		t.Fatalf("contiguous entry = %+v", e)
	}
}

func TestParseTrailersTolerance(t *testing.T) {
	cases := []struct {
		name string
		body string
		want LogEntry
	}{
		{"live blank-line format", "task 2: claim\n\nTask: 2\n\nAgent: deepseek\n\nState: claimed\n", LogEntry{Task: 2, Agent: "deepseek", State: "claimed"}},
		{"contiguous", "task 3: cancel\n\nTask: 3\nAgent: human\nState: cancelled\nReason: superseded by 5", LogEntry{Task: 3, Agent: "human", State: "cancelled", Reason: "superseded by 5"}},
		{"no trailers", "seed: store\n", LogEntry{}},
		{"prose only", "task 2: notes\n\nTask: 2 was discussed.\n\nAgent: nobody", LogEntry{Agent: "nobody"}},
		{"prose before trailing block", "body\n\nTask: 9\nAgent: prose\n\nnot a trailer prose line\n\nTask: 2\nAgent: muse\nState: done", LogEntry{Task: 2, Agent: "muse", State: "done"}},
		{"trailer after prose without block", "task 2: claim\n\nwe talked about Task: 7 and Agent: x", LogEntry{}},
		{"key needs space after colon", "task 2: x\n\nTask:2", LogEntry{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var e LogEntry
			parseTrailers(tc.body, &e)
			if e.Task != tc.want.Task || e.Agent != tc.want.Agent || e.State != tc.want.State || e.Reason != tc.want.Reason {
				t.Fatalf("parseTrailers(%q) = %+v, want %+v", tc.body, e, tc.want)
			}
		})
	}
}

// seedFile renders a minimal claimed task file with the given id.
func seedFile(id int) string {
	t := &tasks.Task{
		Schema: 1, ID: id, Title: "Task", Kind: tasks.KindTask, State: tasks.StateClaimed,
		Project: "glyph", Area: "glyph/input", Agent: "deepseek",
		ClaimedBy: tasks.CloneString("muse"), ClaimedAt: tasks.CloneString("2026-12-28T09:00:00Z"),
		LeaseUntil: tasks.CloneString("2026-12-28T10:00:00Z"),
		Created:    "2026-12-20", Updated: "2026-12-20", Acceptance: []string{"ok"},
	}
	data, err := tasks.Encode(t)
	if err != nil {
		panic(err)
	}
	return string(data)
}

func TestTrackingStatusAndHead(t *testing.T) {
	bare, clone := makeBareOrigin(t)
	s := openRepo(t, clone)
	tr, err := s.TrackingStatus()
	if err != nil || !tr.HasOrigin || tr.Ahead != 0 || tr.Behind != 0 {
		t.Fatalf("fresh clone: %+v %v", tr, err)
	}
	head, err := s.Head()
	if err != nil || head != tr.HeadSHA || len(head) != 40 {
		t.Fatalf("Head = %q (%v), tracking head %q", head, err, tr.HeadSHA)
	}
	addCommit(t, clone, "ahead")
	tr, _ = s.TrackingStatus()
	if tr.Ahead != 1 || tr.Behind != 0 {
		t.Fatalf("after local commit: %+v", tr)
	}
	_ = bare
}
