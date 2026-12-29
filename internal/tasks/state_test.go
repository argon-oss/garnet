package tasks

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var (
	t0    = time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	lease = 60 * time.Minute
)

func readyTask(id int) *Task {
	return &Task{
		Schema: 1, ID: id, Title: "Wire event handler props", Kind: KindTask,
		State: StateReady, Project: "glyph", Area: "glyph/input", Agent: "deepseek",
		Priority: "P1", Size: "M", Tags: []string{"input"},
		Created: "2026-12-20", Updated: "2026-12-20",
		Acceptance: []string{"typecheck green"},
	}
}

func claimedTask(id int, agent string, now time.Time, d time.Duration) *Task {
	t := readyTask(id)
	t.State = StateClaimed
	t.ClaimedBy = CloneString(agent)
	t.ClaimedAt = CloneString(formatUTC(now))
	t.LeaseUntil = CloneString(formatUTC(now.Add(d)))
	return t
}

func TestEncodeCanonicalFieldOrder(t *testing.T) {
	got, err := Encode(readyTask(2))
	if err != nil {
		t.Fatalf("Encode: %v", err)
	}
	want := `{
  "schema": 1,
  "id": 2,
  "title": "Wire event handler props",
  "kind": "task",
  "state": "ready",
  "project": "glyph",
  "area": "glyph/input",
  "agent": "deepseek",
  "priority": "P1",
  "size": "M",
  "tags": [
    "input"
  ],
  "claimedBy": null,
  "claimedAt": null,
  "leaseUntil": null,
  "created": "2026-12-20",
  "updated": "2026-12-20",
  "acceptance": [
    "typecheck green"
  ]
}
`
	if string(got) != want {
		t.Fatalf("canonical JSON mismatch\n--- got ---\n%s\n--- want ---\n%s", got, want)
	}
}

func TestEncodeNormalizesArtifactsCommits(t *testing.T) {
	task := readyTask(1)
	task.Artifacts = &Artifacts{}
	got, err := Encode(task)
	if err != nil {
		t.Fatalf("Encode: %v", err)
	}
	if !strings.Contains(string(got), `"commits": []`) {
		t.Fatalf("expected empty commits array, got:\n%s", got)
	}
	if task.Artifacts.Commits != nil {
		t.Fatalf("Encode mutated its input")
	}
}

func TestDecodeRoundTrip(t *testing.T) {
	src := claimedTask(1, "muse", t0, lease)
	src.Context = "line one\nline two <tag> & more"
	src.DependsOn = []int{3, 4}
	src.Artifacts = &Artifacts{Branch: CloneString("main"), Worktree: CloneString("/tmp/wt"), Commits: []string{"abc"}}
	data, err := Encode(src)
	if err != nil {
		t.Fatalf("Encode: %v", err)
	}
	got, err := Decode(data, "tasks/0001-x.json")
	if err != nil {
		t.Fatalf("Decode: %v", err)
	}
	again, err := Encode(got)
	if err != nil {
		t.Fatalf("Encode again: %v", err)
	}
	if string(data) != string(again) {
		t.Fatalf("round trip changed bytes:\n%s\n---\n%s", data, again)
	}
	if strings.Contains(string(data), `\u003c`) {
		t.Fatalf("HTML escaping must be disabled: %s", data)
	}
}

func TestDecodeRejectsUnknownFieldNamingFile(t *testing.T) {
	data := []byte(`{"schema":1,"id":1,"title":"x","kind":"task","state":"inbox","claimedBy":null,"claimedAt":null,"leaseUntil":null,"created":"2026-12-28","updated":"2026-12-28","prioirty":"P1"}`)
	_, err := Decode(data, "tasks/0001-x.json")
	if err == nil {
		t.Fatal("expected error for unknown field")
	}
	if CodeOf(err) != CodeInvalidTask {
		t.Fatalf("code = %s, want %s", CodeOf(err), CodeInvalidTask)
	}
	if !strings.Contains(err.Error(), "invalid task file tasks/0001-x.json:") || !strings.Contains(err.Error(), "prioirty") {
		t.Fatalf("error should name the file and the field: %v", err)
	}
}

func TestDecodeRejectsTrailingData(t *testing.T) {
	data, _ := Encode(readyTask(1))
	_, err := Decode(append(data, []byte(`{"x":1}`)...), "tasks/0001-x.json")
	if err == nil || CodeOf(err) != CodeInvalidTask {
		t.Fatalf("want invalid_task, got %v", err)
	}
}

func TestValidateCases(t *testing.T) {
	cases := []struct {
		name    string
		mutate  func(t *Task)
		wantErr string
	}{
		{"schema mismatch", func(t *Task) { t.Schema = 2 }, "schema must be 1"},
		{"bad kind", func(t *Task) { t.Kind = "epic" }, "unknown kind"},
		{"bad state", func(t *Task) { t.State = "started" }, "unknown state"},
		{"bad priority", func(t *Task) { t.Priority = "P9" }, "unknown priority"},
		{"bad size", func(t *Task) { t.Size = "XL" }, "unknown size"},
		{"empty title", func(t *Task) { t.Title = "  " }, "title"},
		{"multiline title", func(t *Task) { t.Title = "a\nb" }, "title"},
		{"bad created", func(t *Task) { t.Created = "28.12.2026" }, "created"},
		{"bad updated", func(t *Task) { t.Updated = "2026-13-01" }, "updated"},
		{"bad dependsOn", func(t *Task) { t.DependsOn = []int{0} }, "dependsOn"},
		{"ready missing project", func(t *Task) { t.Project = "" }, "requires project"},
		{"ready missing area", func(t *Task) { t.Area = "" }, "requires project, area"},
		{"ready missing agent", func(t *Task) { t.Agent = "" }, "requires project, area, agent"},
		{"ready missing acceptance", func(t *Task) { t.Acceptance = nil }, "acceptance"},
		{"claimed without owner", func(t *Task) {
			t.State = StateClaimed
			t.LeaseUntil = CloneString(formatUTC(t0))
			t.ClaimedAt = CloneString(formatUTC(t0))
		}, "claimedBy"},
		{"claimed without lease", func(t *Task) {
			t.State = StateClaimed
			t.ClaimedBy = CloneString("a")
			t.ClaimedAt = CloneString(formatUTC(t0))
		}, "leaseUntil"},
		{"claimed without claimedAt", func(t *Task) {
			t.State = StateClaimed
			t.ClaimedBy = CloneString("a")
			t.LeaseUntil = CloneString(formatUTC(t0))
		}, "claimedAt"},
		{"claimed bad lease format", func(t *Task) {
			t.State = StateClaimed
			t.ClaimedBy = CloneString("a")
			t.ClaimedAt = CloneString(formatUTC(t0))
			t.LeaseUntil = CloneString("tomorrow")
		}, "leaseUntil"},
		{"review with lease", func(t *Task) { t.State = StateReview; t.LeaseUntil = CloneString(formatUTC(t0)) }, "leaseUntil"},
		{"blocked with lease", func(t *Task) { t.State = StateBlocked; t.LeaseUntil = CloneString(formatUTC(t0)) }, "leaseUntil"},
		{"done without doneAt", func(t *Task) { t.State = StateDone }, "doneAt"},
		{"zero id", func(t *Task) { t.ID = 0 }, "id must be positive"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			task := readyTask(1)
			tc.mutate(task)
			err := Validate(task)
			if err == nil {
				t.Fatalf("expected validation error containing %q", tc.wantErr)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error %q does not contain %q", err, tc.wantErr)
			}
		})
	}
}

func TestValidateAcceptsIdeaAndTerminalStates(t *testing.T) {
	idea := &Task{Schema: 1, ID: 1, Title: "An idea", Kind: KindIdea, State: StateInbox, Created: "2026-12-28", Updated: "2026-12-28"}
	if err := Validate(idea); err != nil {
		t.Fatalf("idea: %v", err)
	}
	done := readyTask(2)
	done.State = StateDone
	done.DoneAt = CloneString("2026-12-28")
	if err := Validate(done); err != nil {
		t.Fatalf("done: %v", err)
	}
	cancelled := readyTask(3)
	cancelled.State = StateCancelled
	if err := Validate(cancelled); err != nil {
		t.Fatalf("cancelled: %v", err)
	}
}

func TestValidateSchemaInvariants(t *testing.T) {
	base := func(mut func(*Task)) *Task {
		task := readyTask(1)
		mut(task)
		return task
	}
	claimed := func(mut func(*Task)) *Task {
		return base(func(t *Task) {
			t.State = StateClaimed
			t.ClaimedBy = CloneString("deepseek")
			t.ClaimedAt = CloneString("2026-12-28T10:00:00Z")
			t.LeaseUntil = CloneString("2026-12-28T11:00:00Z")
			if mut != nil {
				mut(t)
			}
		})
	}
	idea := func(mut func(*Task)) *Task {
		task := &Task{Schema: 1, ID: 1, Title: "An idea", Kind: KindIdea, State: StateInbox, Created: "2026-12-28", Updated: "2026-12-28"}
		if mut != nil {
			mut(task)
		}
		return task
	}
	withClaim := func(t *Task) {
		t.ClaimedBy = CloneString("muse")
		t.ClaimedAt = CloneString("2026-12-28T10:00:00Z")
	}
	cases := []struct {
		name    string
		task    *Task
		wantErr string
	}{
		// Ideas have no project/acceptance and never leave inbox/cancelled.
		{"idea with project", idea(func(t *Task) { t.Project = "glyph" }), "idea must not have project"},
		{"idea with acceptance", idea(func(t *Task) { t.Acceptance = []string{"ok"} }), "idea must not have acceptance"},
		{"idea ready", idea(func(t *Task) { t.State = StateReady }), "idea state must be inbox or cancelled"},
		{"idea cancelled accepted", idea(func(t *Task) { t.State = StateCancelled }), ""},
		// Ready requires a clear claim.
		{"ready with claimedBy", base(func(t *Task) { t.ClaimedBy = CloneString("muse"); t.ClaimedAt = CloneString("2026-12-28T10:00:00Z") }), "state ready must have a clear claim"},
		{"ready with lease", base(func(t *Task) { t.LeaseUntil = CloneString("2026-12-28T10:00:00Z") }), "leaseUntil"},
		{"inbox with claim", base(func(t *Task) { t.State = StateInbox; withClaim(t) }), "state inbox must have a clear claim"},
		// Claim fields are paired, and leaseUntil only exists while claimed.
		{"claimedBy without claimedAt", base(func(t *Task) { t.ClaimedBy = CloneString("muse") }), "set together"},
		{"claimedAt without claimedBy", base(func(t *Task) { t.ClaimedAt = CloneString("2026-12-28T10:00:00Z") }), "set together"},
		{"empty claimedBy", claimed(func(t *Task) { t.ClaimedBy = CloneString("") }), "claimedBy must not be empty"},
		{"review with lease", base(func(t *Task) { t.State = StateReview; withClaim(t); t.LeaseUntil = CloneString("2026-12-28T11:00:00Z") }), "leaseUntil"},
		{"review without owner", base(func(t *Task) { t.State = StateReview }), "state review requires claimedBy and claimedAt"},
		{"review with owner accepted", base(func(t *Task) { t.State = StateReview; withClaim(t) }), ""},
		{"blocked with owner accepted", base(func(t *Task) { t.State = StateBlocked; withClaim(t) }), ""},
		{"blocked without owner accepted", base(func(t *Task) { t.State = StateBlocked }), ""},
		{"blocked with lease", base(func(t *Task) {
			t.State = StateBlocked
			withClaim(t)
			t.LeaseUntil = CloneString("2026-12-28T11:00:00Z")
		}), "leaseUntil"},
		{"cancelled with owner accepted", base(func(t *Task) { t.State = StateCancelled; withClaim(t) }), ""},
		{"cancelled without owner accepted", base(func(t *Task) { t.State = StateCancelled }), ""},
		{"cancelled with lease", claimed(func(t *Task) { t.State = StateCancelled }), "leaseUntil"},
		{"done with owner accepted", base(func(t *Task) { t.State = StateDone; t.DoneAt = CloneString("2026-12-28"); withClaim(t) }), ""},
		{"done without owner accepted", base(func(t *Task) { t.State = StateDone; t.DoneAt = CloneString("2026-12-28") }), ""},
		{"done with lease", base(func(t *Task) {
			t.State = StateDone
			t.DoneAt = CloneString("2026-12-28")
			t.LeaseUntil = CloneString("2026-12-28T11:00:00Z")
		}), "leaseUntil"},
		// Timestamps must be UTC with a Z suffix.
		{"claimedAt offset", claimed(func(t *Task) { t.ClaimedAt = CloneString("2026-12-28T13:00:00+03:00") }), "ending in Z"},
		{"leaseUntil offset", claimed(func(t *Task) { t.LeaseUntil = CloneString("2026-12-28T14:00:00+03:00") }), "ending in Z"},
		{"claimedAt missing zone", claimed(func(t *Task) { t.ClaimedAt = CloneString("2026-12-28T10:00:00") }), "ending in Z"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := Validate(tc.task)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("expected valid, got %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error = %v, want substring %q", err, tc.wantErr)
			}
		})
	}
}

func TestReadFileChecksNameAndId(t *testing.T) {
	dir := t.TempDir()
	write := func(name string, task *Task) string {
		data, err := Encode(task)
		if err != nil {
			t.Fatalf("Encode: %v", err)
		}
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, data, 0o644); err != nil {
			t.Fatalf("write: %v", err)
		}
		return p
	}
	if _, err := ReadFile(write("0007-seven.json", readyTask(7)), 4); err != nil {
		t.Fatalf("matching name: %v", err)
	}
	if _, err := ReadFile(write("0007-seven.json", readyTask(8)), 4); CodeOf(err) != CodeInvalidTask || !strings.Contains(err.Error(), "does not match file prefix") {
		t.Fatalf("id mismatch: %v", err)
	}
	if _, err := ReadFile(write("7-seven.json", readyTask(7)), 4); CodeOf(err) != CodeInvalidTask {
		t.Fatalf("short prefix: %v", err)
	}
	if _, err := ReadFile(write("0000-zero.json", readyTask(7)), 4); CodeOf(err) != CodeInvalidTask {
		t.Fatalf("zero prefix: %v", err)
	}
	if _, err := ReadFile(write("abcd-x.json", readyTask(7)), 4); CodeOf(err) != CodeInvalidTask {
		t.Fatalf("non-numeric prefix: %v", err)
	}
	if _, err := ReadFile(dir+"/missing.json", 4); CodeOf(err) != CodeInvalidTask {
		t.Fatalf("missing file: %v", err)
	}
}

func TestCodeOf(t *testing.T) {
	if CodeOf(errors.New("plain")) != CodeInternal {
		t.Fatal("plain errors map to internal")
	}
	wrapped := Wrap(CodeGitFailed, errors.New("exit 1"), "commit")
	if CodeOf(wrapped) != CodeGitFailed || !strings.Contains(wrapped.Error(), "commit: exit 1") {
		t.Fatalf("wrapped = %v (%s)", wrapped, CodeOf(wrapped))
	}
	var e *Error
	if !errors.As(wrapped, &e) || e.Unwrap() == nil {
		t.Fatal("errors.As/Unwrap must work")
	}
}

func TestClaimHappyPathAndInvariants(t *testing.T) {
	got, already, err := Claim(readyTask(2), "muse", t0, lease, nil)
	if err != nil || already {
		t.Fatalf("Claim: already=%v err=%v", already, err)
	}
	if got.State != StateClaimed || got.ClaimedByID() != "muse" {
		t.Fatalf("unexpected claim: %+v", got)
	}
	if *got.ClaimedAt != "2026-12-28T10:00:00Z" || *got.LeaseUntil != "2026-12-28T11:00:00Z" {
		t.Fatalf("claimedAt=%s leaseUntil=%s", *got.ClaimedAt, *got.LeaseUntil)
	}
	if got.Updated != "2026-12-28" {
		t.Fatalf("updated = %s", got.Updated)
	}
	if err := Validate(got); err != nil {
		t.Fatalf("claimed task invalid: %v", err)
	}
	if got.Tags[0] != "input" {
		t.Fatal("claim lost tags")
	}
}

func TestClaimRefusals(t *testing.T) {
	allDone := func(int) bool { return true }
	cases := []struct {
		name   string
		task   *Task
		done   DoneFunc
		code   Code
		substr string
	}{
		{"inbox", &Task{Schema: 1, ID: 1, Title: "t", Kind: KindTask, State: StateInbox, Created: "2026-12-28", Updated: "2026-12-28"}, allDone, CodeWrongState, "claim requires ready"},
		{"review", func() *Task { x := readyTask(1); x.State = StateReview; return x }(), allDone, CodeWrongState, "claim requires ready"},
		{"done", func() *Task { x := readyTask(1); x.State = StateDone; x.DoneAt = CloneString("2026-12-28"); return x }(), allDone, CodeWrongState, "claim requires ready"},
		{"cancelled", func() *Task { x := readyTask(1); x.State = StateCancelled; return x }(), allDone, CodeWrongState, "claim requires ready"},
		{"claimed by other", claimedTask(1, "muse", t0, lease), allDone, CodeLeaseHeld, "already claimed by muse"},
		{"claimed with expired lease by other", claimedTask(1, "muse", t0.Add(-2*time.Hour), 30*time.Minute), allDone, CodeLeaseHeld, "already claimed by muse"},
		{"ready with stale owner", func() *Task { x := readyTask(1); x.ClaimedBy = CloneString("muse"); return x }(), allDone, CodeWrongState, "still has claimedBy"},
		{"depends unmet", func() *Task { x := readyTask(1); x.DependsOn = []int{2, 3}; return x }(), func(id int) bool { return id == 3 }, CodeDependsUnmet, "[2]"},
		{"missing dependency counts unmet", func() *Task { x := readyTask(1); x.DependsOn = []int{9}; return x }(), func(id int) bool { return false }, CodeDependsUnmet, "[9]"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, already, err := Claim(tc.task, "deepseek", t0, lease, tc.done)
			if err == nil || got != nil || already {
				t.Fatalf("expected refusal, got task=%v already=%v err=%v", got, already, err)
			}
			if CodeOf(err) != tc.code {
				t.Fatalf("code = %s, want %s (%v)", CodeOf(err), tc.code, err)
			}
			if !strings.Contains(err.Error(), tc.substr) {
				t.Fatalf("error %q does not contain %q", err, tc.substr)
			}
		})
	}
}

func TestClaimUsageErrors(t *testing.T) {
	if _, _, err := Claim(readyTask(1), " ", t0, lease, nil); CodeOf(err) != CodeUsage {
		t.Fatalf("empty agent: %v", err)
	}
	if _, _, err := Claim(readyTask(1), "muse", t0, 0, nil); CodeOf(err) != CodeUsage {
		t.Fatalf("zero lease: %v", err)
	}
}

func TestClaimDependenciesDone(t *testing.T) {
	x := readyTask(5)
	x.DependsOn = []int{2, 3}
	got, _, err := Claim(x, "muse", t0, lease, func(int) bool { return true })
	if err != nil || got.State != StateClaimed {
		t.Fatalf("Claim with met dependencies: %v %v", got, err)
	}
}

func TestClaimIdempotentReclaim(t *testing.T) {
	task := claimedTask(4, "muse", t0, time.Hour)
	got, already, err := Claim(task, "muse", t0.Add(30*time.Minute), lease, nil)
	if err != nil || !already {
		t.Fatalf("re-claim by same agent: already=%v err=%v", already, err)
	}
	if *got.LeaseUntil != *task.LeaseUntil {
		t.Fatalf("idempotent re-claim must not change the lease: %s -> %s", *task.LeaseUntil, *got.LeaseUntil)
	}
	// Exactly at expiry the lease is no longer valid.
	if _, _, err := Claim(task, "muse", t0.Add(time.Hour), lease, nil); CodeOf(err) != CodeLeaseHeld {
		t.Fatalf("at expiry: %v", err)
	}
	// Another agent is refused even while the lease is still valid.
	if _, _, err := Claim(task, "deepseek", t0.Add(30*time.Minute), lease, nil); CodeOf(err) != CodeLeaseHeld {
		t.Fatalf("other agent: %v", err)
	}
}

func TestRenew(t *testing.T) {
	task := claimedTask(4, "muse", t0, time.Hour)
	got, err := Renew(task, "muse", t0.Add(20*time.Minute), 90*time.Minute)
	if err != nil {
		t.Fatalf("Renew: %v", err)
	}
	if *got.LeaseUntil != "2026-12-28T11:50:00Z" || *got.ClaimedAt != *task.ClaimedAt {
		t.Fatalf("lease=%s claimedAt=%s", *got.LeaseUntil, *got.ClaimedAt)
	}
	if err := Validate(got); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	if _, err := Renew(task, "deepseek", t0.Add(20*time.Minute), lease); CodeOf(err) != CodeNotOwner {
		t.Fatalf("non-owner: %v", err)
	}
	if _, err := Renew(task, "muse", t0.Add(time.Hour), lease); CodeOf(err) != CodeLeaseHeld {
		t.Fatalf("expired: %v", err)
	}
	if _, err := Renew(readyTask(1), "muse", t0, lease); CodeOf(err) != CodeWrongState {
		t.Fatalf("ready: %v", err)
	}
	if _, err := Renew(task, "muse", t0, 0); CodeOf(err) != CodeUsage {
		t.Fatalf("zero lease: %v", err)
	}
}

func TestRelease(t *testing.T) {
	task := claimedTask(4, "muse", t0, time.Hour)
	got, err := Release(task, "muse", false, t0.Add(time.Minute))
	if err != nil {
		t.Fatalf("Release: %v", err)
	}
	if got.State != StateReady || got.ClaimedBy != nil || got.ClaimedAt != nil || got.LeaseUntil != nil {
		t.Fatalf("release did not clear claim: %+v", got)
	}
	if err := Validate(got); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	if _, err := Release(task, "deepseek", false, t0); CodeOf(err) != CodeNotOwner {
		t.Fatalf("non-owner: %v", err)
	}
	if _, err := Release(task, "human", false, t0); CodeOf(err) != CodeNotOwner {
		t.Fatalf("human without --force must be refused: %v", err)
	}
	if _, err := Release(task, "deepseek", true, t0); CodeOf(err) != CodeNotOwner {
		t.Fatalf("force by non-human must be refused: %v", err)
	}
	if got, err := Release(task, "human", true, t0); err != nil || got.State != StateReady {
		t.Fatalf("human with force: %v %v", got, err)
	}
	if _, err := Release(readyTask(1), "muse", false, t0); CodeOf(err) != CodeWrongState {
		t.Fatalf("ready: %v", err)
	}
	// Release is allowed after expiry by the owner.
	if got, err := Release(claimedTask(4, "muse", t0, time.Minute), "muse", false, t0.Add(time.Hour)); err != nil || got.State != StateReady {
		t.Fatalf("owner after expiry: %v %v", got, err)
	}
}

func TestReclaim(t *testing.T) {
	task := claimedTask(4, "muse", t0.Add(-2*time.Hour), 30*time.Minute)
	got, prev, err := Reclaim(task, t0)
	if err != nil {
		t.Fatalf("Reclaim: %v", err)
	}
	if prev != "muse" || got.State != StateReady || got.ClaimedBy != nil || got.ClaimedAt != nil || got.LeaseUntil != nil {
		t.Fatalf("prev=%q got=%+v", prev, got)
	}
	if err := Validate(got); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	// Lease still active, even one second before expiry.
	active := claimedTask(4, "muse", t0, time.Hour)
	if _, _, err := Reclaim(active, t0.Add(59*time.Minute+59*time.Second)); CodeOf(err) != CodeLeaseActive {
		t.Fatalf("before expiry: %v", err)
	}
	if _, _, err := Reclaim(active, t0.Add(time.Hour)); err != nil {
		t.Fatalf("at expiry should be reclaimable: %v", err)
	}
	blocked := readyTask(4)
	blocked.State = StateBlocked
	if _, _, err := Reclaim(blocked, t0.Add(24*time.Hour)); CodeOf(err) != CodeWrongState {
		t.Fatalf("blocked: %v", err)
	}
	if _, _, err := Reclaim(readyTask(4), t0); CodeOf(err) != CodeWrongState {
		t.Fatalf("ready: %v", err)
	}
}

func TestBlockAndUnblock(t *testing.T) {
	claimed := claimedTask(4, "muse", t0, time.Hour)
	got, err := Block(claimed, "muse", "waiting for upstream", false, t0)
	if err != nil {
		t.Fatalf("Block claimed: %v", err)
	}
	if got.State != StateBlocked || got.ClaimedByID() != "muse" || got.LeaseUntil != nil || got.ClaimedAt == nil {
		t.Fatalf("blocked from claimed: %+v", got)
	}
	if err := Validate(got); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	ready := readyTask(5)
	gotReady, err := Block(ready, "deepseek", "needs design", false, t0)
	if err != nil {
		t.Fatalf("Block ready: %v", err)
	}
	if gotReady.State != StateBlocked || gotReady.ClaimedBy != nil {
		t.Fatalf("blocked from ready: %+v", gotReady)
	}
	if _, err := Block(claimed, "deepseek", "not mine", false, t0); CodeOf(err) != CodeNotOwner {
		t.Fatalf("non-owner block: %v", err)
	}
	if got, err := Block(claimed, "human", "trivial", true, t0); err != nil || got.State != StateBlocked {
		t.Fatalf("human force block: %v %v", got, err)
	}
	for _, reason := range []string{"", "   ", "\n\t"} {
		if _, err := Block(claimed, "muse", reason, false, t0); CodeOf(err) != CodeUsage {
			t.Fatalf("empty reason %q: %v", reason, err)
		}
	}
	for _, s := range []State{StateInbox, StateReview, StateDone, StateCancelled} {
		x := readyTask(1)
		x.State = s
		x.DoneAt = nil
		if s == StateDone {
			x.DoneAt = CloneString("2026-12-28")
		}
		if _, err := Block(x, "muse", "r", false, t0); CodeOf(err) != CodeWrongState {
			t.Fatalf("block from %s: %v", s, err)
		}
	}

	unblocked, err := Unblock(got, t0.Add(time.Hour))
	if err != nil {
		t.Fatalf("Unblock: %v", err)
	}
	if unblocked.State != StateReady || unblocked.ClaimedBy != nil || unblocked.ClaimedAt != nil || unblocked.LeaseUntil != nil {
		t.Fatalf("unblock: %+v", unblocked)
	}
	if err := Validate(unblocked); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	if _, err := Unblock(claimed, t0); CodeOf(err) != CodeWrongState {
		t.Fatalf("unblock claimed: %v", err)
	}
}

func inboxTask() *Task {
	idea := readyTask(1)
	idea.Title = "Promoted from inbox"
	idea.State = StateInbox
	idea.Area, idea.Agent, idea.Priority, idea.Size, idea.Acceptance = "", "", "", "", nil
	return idea
}

func TestPromote(t *testing.T) {
	// Without area/agent/acceptance the task cannot satisfy the ready invariants.
	if _, err := Promote(inboxTask(), "", "", "", "", nil, t0); CodeOf(err) != CodeWrongState || !strings.Contains(err.Error(), "cannot become ready") {
		t.Fatalf("incomplete promotion: %v", err)
	}
	// Fields already on the task are kept when the override is empty.
	task := inboxTask()
	task.Agent, task.Priority, task.Size, task.Acceptance = "muse", "P1", "M", []string{"ok"}
	got, err := Promote(task, "", "glyph/input", "", "", nil, t0)
	if err != nil {
		t.Fatalf("Promote: %v", err)
	}
	if got.State != StateReady || got.Area != "glyph/input" || got.Agent != "muse" || got.Priority != "P1" || got.Size != "M" || got.Updated != "2026-12-28" {
		t.Fatalf("promoted: %+v", got)
	}
	if err := Validate(got); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	// Overrides replace existing values.
	got, err = Promote(task, "deepseek", "glyph/dom", "P0", "L", []string{"a", "b"}, t0)
	if err != nil {
		t.Fatalf("Promote with overrides: %v", err)
	}
	if got.Agent != "deepseek" || got.Area != "glyph/dom" || got.Priority != "P0" || got.Size != "L" || len(got.Acceptance) != 2 {
		t.Fatalf("overrides not applied: %+v", got)
	}
	if _, err := Promote(readyTask(1), "muse", "", "", "", nil, t0); CodeOf(err) != CodeWrongState {
		t.Fatalf("promote non-inbox: %v", err)
	}
}

func TestReview(t *testing.T) {
	task := claimedTask(4, "muse", t0, time.Hour)
	task.Artifacts = &Artifacts{Branch: CloneString("feat/x"), Commits: []string{}}
	got, err := Review(task, "muse", "feat/x", "/tmp/wt", t0.Add(10*time.Minute))
	if err != nil {
		t.Fatalf("Review: %v", err)
	}
	if got.State != StateReview || got.LeaseUntil != nil || got.ClaimedByID() != "muse" {
		t.Fatalf("review: %+v", got)
	}
	if got.Artifacts == nil || got.Artifacts.Branch == nil || *got.Artifacts.Branch != "feat/x" || got.Artifacts.Worktree == nil || *got.Artifacts.Worktree != "/tmp/wt" {
		t.Fatalf("artifacts: %+v", got.Artifacts)
	}
	if err := Validate(got); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	// Without branch/worktree flags existing artifacts are kept untouched.
	got, err = Review(task, "muse", "", "", t0)
	if err != nil {
		t.Fatalf("Review without flags: %v", err)
	}
	if got.Artifacts.Branch == nil || *got.Artifacts.Branch != "feat/x" || got.Artifacts.Worktree != nil {
		t.Fatalf("existing artifacts must be preserved: %+v", got.Artifacts)
	}
	// No artifacts before, no flags -> still none.
	if got, err := Review(claimedTask(4, "muse", t0, time.Hour), "muse", "", "", t0); err != nil || got.Artifacts != nil {
		t.Fatalf("no artifacts: %+v %v", got, err)
	}
	if _, err := Review(task, "deepseek", "", "", t0); CodeOf(err) != CodeNotOwner {
		t.Fatalf("non-owner: %v", err)
	}
	if _, err := Review(readyTask(1), "muse", "", "", t0); CodeOf(err) != CodeWrongState {
		t.Fatalf("ready: %v", err)
	}
}

func TestDone(t *testing.T) {
	task := claimedTask(4, "muse", t0, time.Hour)
	task.State = StateReview
	task.LeaseUntil = nil
	got, err := Done(task, "savant", time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("Done: %v", err)
	}
	if got.State != StateDone || got.DoneAt == nil || *got.DoneAt != "2026-12-29" || got.Updated != "2026-12-29" || got.ClaimedByID() != "muse" {
		t.Fatalf("done: %+v", got)
	}
	if err := Validate(got); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	if _, err := Done(claimedTask(4, "muse", t0, time.Hour), "muse", t0); CodeOf(err) != CodeWrongState {
		t.Fatalf("done from claimed: %v", err)
	}
	if _, err := Done(readyTask(1), "muse", t0); CodeOf(err) != CodeWrongState {
		t.Fatalf("done from ready: %v", err)
	}
}

func TestCancel(t *testing.T) {
	for _, s := range []State{StateInbox, StateReady, StateClaimed, StateReview, StateBlocked} {
		x := readyTask(1)
		x.State = s
		x.DoneAt = nil
		x.ClaimedBy, x.ClaimedAt, x.LeaseUntil = nil, nil, nil
		if s == StateClaimed {
			x.ClaimedBy = CloneString("muse")
			x.ClaimedAt = CloneString(formatUTC(t0))
			x.LeaseUntil = CloneString(formatUTC(t0.Add(time.Hour)))
		}
		got, err := Cancel(x, "superseded", t0)
		if err != nil {
			t.Fatalf("cancel from %s: %v", s, err)
		}
		if got.State != StateCancelled || got.LeaseUntil != nil {
			t.Fatalf("cancel from %s: %+v", s, got)
		}
		if err := Validate(got); err != nil {
			t.Fatalf("Validate: %v", err)
		}
	}
	for _, s := range []State{StateDone, StateCancelled} {
		x := readyTask(1)
		x.State = s
		if s == StateDone {
			x.DoneAt = CloneString("2026-12-28")
		}
		if _, err := Cancel(x, "no", t0); CodeOf(err) != CodeWrongState {
			t.Fatalf("cancel from %s: %v", s, err)
		}
	}
	if _, err := Cancel(readyTask(1), " ", t0); CodeOf(err) != CodeUsage {
		t.Fatalf("empty reason: %v", err)
	}
}

func TestFullLifecyclePassesValidationAtEachStep(t *testing.T) {
	cur := readyTask(10)
	steps := []func(*Task) (*Task, error){
		func(x *Task) (*Task, error) { y, _, err := Claim(x, "muse", t0, lease, nil); return y, err },
		func(x *Task) (*Task, error) { return Renew(x, "muse", t0.Add(10*time.Minute), 2*lease) },
		func(x *Task) (*Task, error) { return Review(x, "muse", "feat/t", "/wt", t0.Add(20*time.Minute)) },
		func(x *Task) (*Task, error) { return Done(x, "savant", t0.Add(30*time.Minute)) },
	}
	for i, step := range steps {
		next, err := step(cur)
		if err != nil {
			t.Fatalf("step %d: %v", i, err)
		}
		if err := Validate(next); err != nil {
			t.Fatalf("step %d produced invalid task: %v", i, err)
		}
		data, err := Encode(next)
		if err != nil {
			t.Fatalf("step %d encode: %v", i, err)
		}
		decoded, err := Decode(data, "tasks/0010-t.json")
		if err != nil {
			t.Fatalf("step %d decode: %v", i, err)
		}
		cur = decoded
	}
	if cur.State != StateDone || *cur.DoneAt != "2026-12-28" {
		t.Fatalf("final: %+v", cur)
	}
}

func TestEncodeDoesNotMutateClaimPointers(t *testing.T) {
	task := claimedTask(1, "muse", t0, lease)
	before := *task.LeaseUntil
	if _, err := json.Marshal(task); err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	if *task.LeaseUntil != before {
		t.Fatal("marshal mutated task")
	}
}
