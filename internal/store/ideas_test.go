package store

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/argon-oss/garnet/internal/tasks"
)

// ideaJSON encodes an idea document in state inbox with the given id.
func ideaJSON(t *testing.T, id int, title string, state tasks.State) string {
	t.Helper()
	data, err := tasks.Encode(&tasks.Task{
		Schema: 1, ID: id, Title: title, Kind: tasks.KindIdea, State: state,
		Created: "2026-12-20", Updated: "2026-12-20",
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// addFile writes rel in the repo, commits it and returns the repo with an
// opened store.
func seedFiles(t *testing.T, dir string, files map[string]string, msg string) *Store {
	t.Helper()
	for rel, content := range files {
		abs := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
			t.Fatal(err)
		}
		writeFile(t, abs, content)
		runGitT(t, dir, "add", rel)
	}
	runGitT(t, dir, "commit", "-q", "-m", msg)
	return openRepo(t, dir)
}

func TestLoadDocumentCoversIdeas(t *testing.T) {
	dir := newRepo(t)
	s := seedFiles(t, dir, map[string]string{
		"ideas/0004-an-idea.json": ideaJSON(t, 4, "An idea", tasks.StateInbox),
	}, "seed: idea")
	idea, rel, err := s.LoadDocument(4)
	if err != nil {
		t.Fatalf("LoadDocument idea: %v", err)
	}
	if rel != "ideas/0004-an-idea.json" || idea.Kind != tasks.KindIdea || idea.ID != 4 {
		t.Fatalf("idea=%+v rel=%s", idea, rel)
	}
	if _, _, err := s.LoadDocument(99); tasks.CodeOf(err) != tasks.CodeNotFound || !strings.Contains(err.Error(), "task 99 not found") {
		t.Fatalf("missing id: %v (%s)", err, tasks.CodeOf(err))
	}
	// Ideas are listed with tasks, ordered by id.
	all, err := s.ListDocuments()
	if err != nil || len(all) != 4 || all[3].ID != 4 {
		t.Fatalf("ListDocuments = %d, %v", len(all), err)
	}
}

func TestLoadDocumentRejectsIDInBothDirs(t *testing.T) {
	dir := newRepo(t)
	s := seedFiles(t, dir, map[string]string{
		"ideas/0002-an-idea.json": ideaJSON(t, 2, "An idea", tasks.StateInbox),
	}, "seed: duplicate id")
	_, _, err := s.LoadDocument(2)
	if tasks.CodeOf(err) != tasks.CodeInvalidTask {
		t.Fatalf("duplicate id: %v (%s)", err, tasks.CodeOf(err))
	}
	for _, want := range []string{"tasks/0002-event-handler-props.json", "ideas/0002-an-idea.json"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error should name %s: %v", want, err)
		}
	}
	// Update on a duplicate id refuses instead of picking one file.
	_, err = s.Update(2, CommitSpec{Agent: "human", Subject: "cancel", Reason: "x"}, func(task *tasks.Task) (*tasks.Task, bool, error) {
		n, err := tasks.Cancel(task, "x", t0)
		return n, true, err
	})
	if tasks.CodeOf(err) != tasks.CodeInvalidTask {
		t.Fatalf("Update duplicate id: %v (%s)", err, tasks.CodeOf(err))
	}
}

func TestDocumentLocationMustMatchKind(t *testing.T) {
	dir := newRepo(t)
	s := seedFiles(t, dir, map[string]string{
		"tasks/0004-misplaced-idea.json": ideaJSON(t, 4, "Idea in tasks", tasks.StateInbox),
	}, "seed: idea in tasks")
	_, _, err := s.LoadDocument(4)
	if tasks.CodeOf(err) != tasks.CodeInvalidTask || !strings.Contains(err.Error(), "tasks/0004-misplaced-idea.json") || !strings.Contains(err.Error(), "kind idea") {
		t.Fatalf("idea in tasks/: %v (%s)", err, tasks.CodeOf(err))
	}
	list, listErr := s.ListDocuments()
	if tasks.CodeOf(listErr) != tasks.CodeInvalidTask || len(list) != 3 {
		t.Fatalf("ListDocuments with misplaced idea = %d, %v", len(list), listErr)
	}

	dir2 := newRepo(t)
	s2 := seedFiles(t, dir2, map[string]string{
		"ideas/0004-misplaced-task.json": seedJSON(4, "Task in ideas", tasks.StateInbox),
	}, "seed: task in ideas")
	_, _, err = s2.LoadDocument(4)
	if tasks.CodeOf(err) != tasks.CodeInvalidTask || !strings.Contains(err.Error(), "ideas/0004-misplaced-task.json") || !strings.Contains(err.Error(), "kind task") {
		t.Fatalf("task in ideas/: %v (%s)", err, tasks.CodeOf(err))
	}
}

func TestNextIDAndCreateAccountForIdeas(t *testing.T) {
	dir := newRepo(t)
	s := seedFiles(t, dir, map[string]string{
		"ideas/0007-an-idea.json": ideaJSON(t, 7, "An idea", tasks.StateInbox),
	}, "seed: idea 7")
	if id, err := s.NextID(); err != nil || id != 8 {
		t.Fatalf("NextID with idea 7 = %d, %v; want 8", id, err)
	}
	// An explicit id taken by an idea is refused.
	explicit := &tasks.Task{
		Schema: 1, ID: 7, Title: "Collides", Kind: tasks.KindTask, State: tasks.StateInbox,
		Project: "glyph", Created: "2026-12-20", Updated: "2026-12-20",
	}
	if _, _, err := s.Create(explicit, "human"); tasks.CodeOf(err) != tasks.CodeInvalidTask || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("explicit idea id: %v (%s)", err, tasks.CodeOf(err))
	}
	// The allocated id skips the idea.
	created, rel, err := s.Create(&tasks.Task{
		Schema: 1, Title: "Next task", Kind: tasks.KindTask, State: tasks.StateInbox,
		Project: "glyph", Created: "2026-12-20", Updated: "2026-12-20",
	}, "human")
	if err != nil || created.ID != 8 || rel != "tasks/0008-next-task.json" {
		t.Fatalf("Create = %+v, %s, %v", created, rel, err)
	}
}

func TestCheckDependenciesSeesIdeas(t *testing.T) {
	dir := newRepo(t)
	s := seedFiles(t, dir, map[string]string{
		"ideas/0007-an-idea.json": ideaJSON(t, 7, "An idea", tasks.StateInbox),
	}, "seed: idea 7")
	err := s.CheckDependencies(4, []int{7})
	if tasks.CodeOf(err) != tasks.CodeInvalidTask || !strings.Contains(err.Error(), "dependency 7 is an idea, not a task") {
		t.Fatalf("idea dependency: %v (%s)", err, tasks.CodeOf(err))
	}
	if err := s.CheckDependencies(4, []int{99}); tasks.CodeOf(err) != tasks.CodeNotFound {
		t.Fatalf("missing dependency: %v (%s)", err, tasks.CodeOf(err))
	}
	// A task dependency in tasks/ is still accepted.
	if err := s.CheckDependencies(4, []int{2}); err != nil {
		t.Fatalf("task dependency: %v", err)
	}
	// A misplaced idea in tasks/ is also rejected as an idea dependency.
	dir2 := newRepo(t)
	s2 := seedFiles(t, dir2, map[string]string{
		"tasks/0007-an-idea.json": ideaJSON(t, 7, "An idea", tasks.StateInbox),
	}, "seed: misplaced idea")
	err = s2.CheckDependencies(4, []int{7})
	if tasks.CodeOf(err) != tasks.CodeInvalidTask || !strings.Contains(err.Error(), "idea") {
		t.Fatalf("misplaced idea dependency: %v (%s)", err, tasks.CodeOf(err))
	}
}

func TestUpdateCancelIdeaInPlace(t *testing.T) {
	dir := newRepo(t)
	s := seedFiles(t, dir, map[string]string{
		"ideas/0004-an-idea.json": ideaJSON(t, 4, "An idea", tasks.StateInbox),
	}, "seed: idea 4")
	before := commitCount(t, dir)
	updated, err := s.Update(4, CommitSpec{Agent: "human", Subject: "cancel by human (was inbox): done already", Reason: "implemented as task 2"}, func(task *tasks.Task) (*tasks.Task, bool, error) {
		n, err := tasks.Cancel(task, "implemented as task 2", t0)
		return n, true, err
	})
	if err != nil {
		t.Fatalf("Update idea: %v", err)
	}
	if updated.State != tasks.StateCancelled || updated.Kind != tasks.KindIdea {
		t.Fatalf("updated = %+v", updated)
	}
	subject, body := lastCommit(t, dir)
	if subject != "task 4: cancel by human (was inbox): done already" {
		t.Fatalf("subject = %q", subject)
	}
	for _, want := range []string{"Task: 4", "Agent: human", "State: cancelled", "Reason: implemented as task 2"} {
		if !strings.Contains(body, want) {
			t.Fatalf("body missing %q:\n%s", want, body)
		}
	}
	// The file stayed in ideas/ and nothing was added under tasks/.
	if st := runGitT(t, dir, "show", "--name-only", "--format=", "HEAD"); st != "ideas/0004-an-idea.json" {
		t.Fatalf("changed files = %q", st)
	}
	if _, err := os.Stat(filepath.Join(dir, "tasks/0004-an-idea.json")); !os.IsNotExist(err) {
		t.Fatalf("idea moved into tasks/: %v", err)
	}
	if commitCount(t, dir) != before+1 {
		t.Fatalf("commits = %d, want %d", commitCount(t, dir), before+1)
	}
	// A rollback after staging restores the idea file in ideas/.
	s.BeforeCommit = func() error { return tasks.Errorf(tasks.CodeInternal, "injected failure") }
	var beforeRollback []byte
	beforeRollback, _ = os.ReadFile(filepath.Join(dir, "ideas/0004-an-idea.json"))
	if _, err := s.Update(4, CommitSpec{Agent: "human", Subject: "x", Reason: "y"}, func(task *tasks.Task) (*tasks.Task, bool, error) {
		return task, true, nil
	}); err == nil {
		t.Fatal("expected injected failure")
	}
	afterRollback, _ := os.ReadFile(filepath.Join(dir, "ideas/0004-an-idea.json"))
	if string(afterRollback) != string(beforeRollback) || commitCount(t, dir) != before+1 {
		t.Fatal("rollback did not restore the idea file")
	}
	// Cancel of an already cancelled idea is wrong_state.
	s.BeforeCommit = nil
	_, err = s.Update(4, CommitSpec{Agent: "human", Subject: "cancel", Reason: "again"}, func(task *tasks.Task) (*tasks.Task, bool, error) {
		n, err := tasks.Cancel(task, "again", t0)
		return n, true, err
	})
	if tasks.CodeOf(err) != tasks.CodeWrongState {
		t.Fatalf("cancel cancelled idea: %v (%s)", err, tasks.CodeOf(err))
	}
	// A mutation cannot change the kind of a document.
	_, err = s.Update(4, CommitSpec{Agent: "human", Subject: "flip"}, func(task *tasks.Task) (*tasks.Task, bool, error) {
		next := task.Clone()
		next.Kind = tasks.KindTask
		return next, true, nil
	})
	if tasks.CodeOf(err) != tasks.CodeInvalidTask || !strings.Contains(err.Error(), "kind") {
		t.Fatalf("kind change: %v (%s)", err, tasks.CodeOf(err))
	}
}
