package store

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/argon-oss/garnet/internal/tasks"
)

var t0 = time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)

const (
	testName  = "Garnet Test"
	testEmail = "garnet@example.invalid"
)

func seedJSON(id int, title string, state tasks.State) string {
	t := &tasks.Task{
		Schema: 1, ID: id, Title: title, Kind: tasks.KindTask, State: state,
		Project: "glyph", Area: "glyph/input", Agent: "deepseek", Priority: "P1", Size: "M",
		Tags: []string{"input"}, Created: "2026-12-20", Updated: "2026-12-20",
		Context: "seed context", Acceptance: []string{"typecheck green"},
	}
	if state == tasks.StateInbox {
		t.Area, t.Agent, t.Priority, t.Size, t.Acceptance = "", "", "", "", nil
	}
	if state == tasks.StateClaimed {
		t.ClaimedBy = tasks.CloneString("muse")
		t.ClaimedAt = tasks.CloneString("2026-12-28T09:00:00Z")
		t.LeaseUntil = tasks.CloneString("2026-12-28T10:00:00Z")
	}
	data, err := tasks.Encode(t)
	if err != nil {
		panic(err)
	}
	return string(data)
}

func runGitT(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME="+testName, "GIT_AUTHOR_EMAIL="+testEmail,
		"GIT_COMMITTER_NAME="+testName, "GIT_COMMITTER_EMAIL="+testEmail,
		"GIT_CONFIG_NOSYSTEM=1", "HOME="+t.TempDir(),
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// newRepo creates a store repository with a seeded tasks/ directory and an
// initial commit. It returns the repository path.
func newRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	runGitT(t, dir, "init", "-q", "-b", "main")
	if err := os.MkdirAll(filepath.Join(dir, "tasks"), 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(name, content string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("tasks/0001-bidi-conformance.json", seedJSON(1, "Bring bidi conformance to 100%", tasks.StateClaimed))
	write("tasks/0002-event-handler-props.json", seedJSON(2, "Wire event handler props", tasks.StateReady))
	write("tasks/0003-components-and-hooks.json", seedJSON(3, "Add components and hooks layers", tasks.StateInbox))
	write(".gitignore", ".git/garnet/\n.git/garnet.lock\n")
	runGitT(t, dir, "add", "-A")
	runGitT(t, dir, "commit", "-q", "-m", "seed: store")
	return dir
}

// openRepo opens the store at dir with a fixed clock.
func openRepo(t *testing.T, dir string) *Store {
	t.Helper()
	s, err := Open(dir)
	if err != nil {
		t.Fatalf("Open(%s): %v", dir, err)
	}
	now := t0
	s.Now = func() time.Time { return now }
	return s
}

func commitCount(t *testing.T, dir string) int {
	t.Helper()
	out := runGitT(t, dir, "rev-list", "--count", "HEAD")
	n := 0
	for _, c := range out {
		if c < '0' || c > '9' {
			t.Fatalf("bad rev-list output %q", out)
		}
		n = n*10 + int(c-'0')
	}
	return n
}

func lastCommit(t *testing.T, dir string) (subject, body string) {
	t.Helper()
	subject = runGitT(t, dir, "log", "-1", "--format=%s")
	body = runGitT(t, dir, "log", "-1", "--format=%b")
	return subject, body
}

func TestOpenResolvesStoreAndSubdirectory(t *testing.T) {
	dir := newRepo(t)
	wantRoot := runGitT(t, dir, "rev-parse", "--show-toplevel")
	s, err := Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if s.Root != wantRoot {
		t.Fatalf("root = %s, want %s", s.Root, wantRoot)
	}
	sub, err := Open(filepath.Join(dir, "tasks"))
	if err != nil {
		t.Fatalf("Open subdir: %v", err)
	}
	if sub.Root != wantRoot {
		t.Fatalf("subdir root = %s, want %s", sub.Root, wantRoot)
	}
}

func TestOpenRejectsNonRepository(t *testing.T) {
	dir := t.TempDir()
	if _, err := Open(dir); err == nil || tasks.CodeOf(err) != tasks.CodeInvalidStore {
		t.Fatalf("non-repo: %v (%s)", err, tasks.CodeOf(err))
	}
	if _, err := Open(filepath.Join(dir, "missing")); tasks.CodeOf(err) != tasks.CodeInvalidStore {
		t.Fatalf("missing: %v", err)
	}
	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(file); tasks.CodeOf(err) != tasks.CodeInvalidStore {
		t.Fatalf("file: %v", err)
	}
}

func TestResolvePathPrecedence(t *testing.T) {
	t.Setenv("GARNET_STORE", "/from/env")
	if p, _ := ResolvePath("/explicit"); p != "/explicit" {
		t.Fatalf("explicit flag must win, got %s", p)
	}
	if p, _ := ResolvePath(""); p != "/from/env" {
		t.Fatalf("env must be used without flag, got %s", p)
	}
	t.Setenv("GARNET_STORE", "")
	home := t.TempDir()
	t.Setenv("HOME", home)
	want := filepath.Join(home, ".local/share/argon/hq")
	if p, err := ResolvePath(""); err != nil || p != want {
		t.Fatalf("default = %q, %v; want %q", p, err, want)
	}
}

func TestListTasksAndNextID(t *testing.T) {
	s := openRepo(t, newRepo(t))
	list, err := s.ListDocuments()
	if err != nil {
		t.Fatalf("ListDocuments: %v", err)
	}
	if len(list) != 3 || list[0].ID != 1 || list[1].ID != 2 || list[2].ID != 3 {
		t.Fatalf("unexpected list: %+v", list)
	}
	if id, err := s.NextID(); err != nil || id != 4 {
		t.Fatalf("NextID = %d, %v", id, err)
	}
}

func TestListTasksReportsInvalidFileWithPath(t *testing.T) {
	dir := newRepo(t)
	if err := os.WriteFile(filepath.Join(dir, "tasks/0009-bad.json"), []byte(`{"schema":1,"id":9,"title":"x","kind":"task","state":"inbox","bogus":true}`), 0o644); err != nil {
		t.Fatal(err)
	}
	s := openRepo(t, dir)
	list, err := s.ListDocuments()
	if err == nil || tasks.CodeOf(err) != tasks.CodeInvalidTask {
		t.Fatalf("expected invalid_task, got %v", err)
	}
	if !strings.Contains(err.Error(), "invalid task file ") || !strings.Contains(err.Error(), "0009-bad.json") {
		t.Fatalf("error should name the file: %v", err)
	}
	if len(list) != 3 {
		t.Fatalf("valid tasks should still be returned, got %d", len(list))
	}
}

func TestNextIDWithGaps(t *testing.T) {
	dir := newRepo(t)
	if err := os.Remove(filepath.Join(dir, "tasks/0002-event-handler-props.json")); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(dir, "tasks/0003-components-and-hooks.json"), filepath.Join(dir, "tasks/0012-gap.json")); err != nil {
		t.Fatal(err)
	}
	// Fix the id inside the renamed file so it stays valid.
	data, _ := os.ReadFile(filepath.Join(dir, "tasks/0012-gap.json"))
	data = bytes.Replace(data, []byte(`"id": 3`), []byte(`"id": 12`), 1)
	if err := os.WriteFile(filepath.Join(dir, "tasks/0012-gap.json"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	s := openRepo(t, dir)
	if id, err := s.NextID(); err != nil || id != 13 {
		t.Fatalf("NextID = %d, %v; want 13", id, err)
	}
}

func TestLoadTask(t *testing.T) {
	s := openRepo(t, newRepo(t))
	task, rel, err := s.LoadDocument(2)
	if err != nil {
		t.Fatalf("LoadDocument: %v", err)
	}
	if rel != "tasks/0002-event-handler-props.json" || task.ID != 2 || task.State != tasks.StateReady {
		t.Fatalf("task=%+v rel=%s", task, rel)
	}
	if _, _, err := s.LoadDocument(99); tasks.CodeOf(err) != tasks.CodeNotFound {
		t.Fatalf("missing task: %v (%s)", err, tasks.CodeOf(err))
	}
}

func TestCreateRejectsIDOverflow(t *testing.T) {
	dir := newRepo(t)
	writeFile(t, filepath.Join(dir, "tasks/9999-big.json"), seedJSON(9999, "Big", tasks.StateInbox))
	runGitT(t, dir, "add", "tasks/9999-big.json")
	runGitT(t, dir, "commit", "-q", "-m", "seed: max id")
	s := openRepo(t, dir)
	before := commitCount(t, dir)
	// NextID would be 10000, which does not fit NNNN-slug.json; refuse before
	// writing anything.
	_, _, err := s.Create(&tasks.Task{
		Schema: 1, Title: "One too many", Kind: tasks.KindTask, State: tasks.StateInbox,
		Project: "glyph", Created: "2026-12-20", Updated: "2026-12-20",
	}, "human")
	if tasks.CodeOf(err) != tasks.CodeInvalidTask || !strings.Contains(err.Error(), "9999") || !strings.Contains(err.Error(), "10000") {
		t.Fatalf("want invalid_task naming the limit, got %v (%s)", err, tasks.CodeOf(err))
	}
	// An explicit id above the limit is refused the same way.
	_, _, err = s.Create(&tasks.Task{
		Schema: 1, ID: 10000, Title: "Explicit", Kind: tasks.KindTask, State: tasks.StateInbox,
		Project: "glyph", Created: "2026-12-20", Updated: "2026-12-20",
	}, "human")
	if tasks.CodeOf(err) != tasks.CodeInvalidTask {
		t.Fatalf("explicit id > max: %v", err)
	}
	if commitCount(t, dir) != before {
		t.Fatal("refused create must not commit")
	}
	if st := runGitT(t, dir, "status", "--porcelain"); st != "" {
		t.Fatalf("store dirty after refused create: %q", st)
	}
	all, err := s.ListDocuments()
	if err != nil || len(all) != 4 {
		t.Fatalf("ListTasks after refusal = %d, %v", len(all), err)
	}
}

func TestCreateValidatesDependencies(t *testing.T) {
	dir := newRepo(t)
	reseed := func(files map[string]string, msg string) {
		t.Helper()
		for name, content := range files {
			if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755); err != nil {
				t.Fatal(err)
			}
			writeFile(t, filepath.Join(dir, name), content)
			runGitT(t, dir, "add", name)
		}
		runGitT(t, dir, "commit", "-q", "-m", msg)
	}
	// Task 1 depends on 2 and 2 on 1: a cycle. Task 4 is an idea document.
	t1 := seedJSON(1, "A", tasks.StateReady)
	t1 = strings.Replace(t1, `"acceptance": [`, `"dependsOn": [2],`+"\n  "+`"acceptance": [`, 1)
	t2 := seedJSON(2, "B", tasks.StateReady)
	t2 = strings.Replace(t2, `"acceptance": [`, `"dependsOn": [1],`+"\n  "+`"acceptance": [`, 1)
	idea, err := tasks.Encode(&tasks.Task{
		Schema: 1, ID: 4, Title: "An idea", Kind: tasks.KindIdea, State: tasks.StateInbox,
		Created: "2026-12-20", Updated: "2026-12-20",
	})
	if err != nil {
		t.Fatal(err)
	}
	runGitT(t, dir, "rm", "-q", "tasks/0001-bidi-conformance.json", "tasks/0002-event-handler-props.json", "tasks/0003-components-and-hooks.json")
	reseed(map[string]string{
		"tasks/0001-a.json":    t1,
		"tasks/0002-b.json":    t2,
		"tasks/0003-c.json":    seedJSON(3, "C", tasks.StateReady),
		"ideas/0004-idea.json": string(idea),
	}, "seed: dependency shapes")
	s := openRepo(t, dir)
	before := commitCount(t, dir)
	newTask := func(deps ...int) *tasks.Task {
		return &tasks.Task{
			Schema: 1, Title: "New", Kind: tasks.KindTask, State: tasks.StateInbox,
			Project: "glyph", DependsOn: deps, Created: "2026-12-20", Updated: "2026-12-20",
		}
	}
	// Next id is 5: self-dependency.
	if _, _, err := s.Create(newTask(5), "human"); tasks.CodeOf(err) != tasks.CodeInvalidTask || !strings.Contains(err.Error(), "cannot depend on itself") {
		t.Fatalf("self dependency: %v (%s)", err, tasks.CodeOf(err))
	}
	// A dependency that does not exist is still not_found.
	if _, _, err := s.Create(newTask(99), "human"); tasks.CodeOf(err) != tasks.CodeNotFound {
		t.Fatalf("missing dependency: %v (%s)", err, tasks.CodeOf(err))
	}
	// An idea in ideas/ is not a task dependency.
	if _, _, err := s.Create(newTask(4), "human"); tasks.CodeOf(err) != tasks.CodeInvalidTask || !strings.Contains(err.Error(), "dependency 4 is an idea, not a task") {
		t.Fatalf("idea dependency: %v (%s)", err, tasks.CodeOf(err))
	}
	// Depending on either member of the 1<->2 cycle closes a cycle 5 -> 1 -> 2 -> 1.
	if _, _, err := s.Create(newTask(1), "human"); tasks.CodeOf(err) != tasks.CodeInvalidTask || !strings.Contains(err.Error(), "cycle") {
		t.Fatalf("cycle dependency: %v (%s)", err, tasks.CodeOf(err))
	}
	if commitCount(t, dir) != before {
		t.Fatal("refused creates must not commit")
	}
	if st := runGitT(t, dir, "status", "--porcelain"); st != "" {
		t.Fatalf("store dirty after refused creates: %q", st)
	}
	// The next id skips the idea id 4 (max across tasks/ and ideas/) and is 5.
	if id, err := s.NextID(); err != nil || id != 5 {
		t.Fatalf("NextID with idea 4 = %d, %v; want 5", id, err)
	}
	// An explicit id taken by an idea is refused.
	explicit := newTask()
	explicit.ID = 4
	if _, _, err := s.Create(explicit, "human"); tasks.CodeOf(err) != tasks.CodeInvalidTask || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("explicit idea id: %v (%s)", err, tasks.CodeOf(err))
	}
	// The dependency graph is fine for task 3 (no deps); it allocates id 5.
	created, rel, err := s.Create(newTask(3), "human")
	if err != nil || created.ID != 5 || rel != "tasks/0005-new.json" {
		t.Fatalf("acyclic dependency: id=%d rel=%s err=%v", created.ID, rel, err)
	}
}

func TestCheckDependenciesTransitiveAndChain(t *testing.T) {
	dir := newRepo(t)
	s := openRepo(t, dir)
	runGitT(t, dir, "rm", "-q", "tasks/0002-event-handler-props.json", "tasks/0003-components-and-hooks.json")
	runGitT(t, dir, "commit", "-q", "-m", "seed: drop tasks for chain")
	// Chain: 2 depends on 1, 3 depends on 2. A new task depending on 3 is fine.
	for _, pair := range []struct{ id, dep int }{{2, 1}, {3, 2}} {
		content := seedJSON(pair.id, "T", tasks.StateReady)
		content = strings.Replace(content, `"acceptance": [`, fmt.Sprintf(`"dependsOn": [%d],`+"\n  "+`"acceptance": [`, pair.dep), 1)
		writeFile(t, filepath.Join(dir, fmt.Sprintf("tasks/%04d-t.json", pair.id)), content)
		runGitT(t, dir, "add", fmt.Sprintf("tasks/%04d-t.json", pair.id))
		runGitT(t, dir, "commit", "-q", "-m", fmt.Sprintf("seed: %d depends on %d", pair.id, pair.dep))
	}
	if err := s.CheckDependencies(4, []int{3}); err != nil {
		t.Fatalf("chain of length 3 rejected: %v", err)
	}
	// A cycle underneath the immediate dependency is found transitively.
	content := seedJSON(1, "A", tasks.StateReady)
	content = strings.Replace(content, `"acceptance": [`, `"dependsOn": [3],`+"\n  "+`"acceptance": [`, 1)
	runGitT(t, dir, "rm", "-q", "tasks/0001-bidi-conformance.json")
	writeFile(t, filepath.Join(dir, "tasks/0001-a.json"), content)
	runGitT(t, dir, "add", "tasks/0001-a.json")
	runGitT(t, dir, "commit", "-q", "-m", "seed: close the chain into a cycle")
	err := s.CheckDependencies(4, []int{3})
	if tasks.CodeOf(err) != tasks.CodeInvalidTask || !strings.Contains(err.Error(), "cycle") || !strings.Contains(err.Error(), "3 -> 2 -> 1 -> 3") {
		t.Fatalf("transitive cycle: %v (%s)", err, tasks.CodeOf(err))
	}
}

func TestSlugify(t *testing.T) {
	cases := []struct{ title, want string }{
		{"Wire event handler props", "wire-event-handler-props"},
		{"  Hello,   World!  ", "hello-world"},
		{"UPPER lower 123", "upper-lower-123"},
		{"!!!", "untitled"},
		{"", "untitled"},
		{"Bring bidi (UAX #9) to 100% conformance and unfiltered fixtures", "bring-bidi-uax-9-to-100-conformance-and"},
		{"Add components and hooks layers now please", "add-components-and-hooks-layers-now"},
		{"a-very-long-single-token-that-exceeds-the-limit-xyz", "a-very-long-single-token-that-exceeds"},
		{"averylongsingletokenthatcannotbecutanywhere", "averylongsingletokenthatcannotbecutanywh"},
	}
	for _, tc := range cases {
		got := Slugify(tc.title)
		if got != tc.want {
			t.Errorf("Slugify(%q) = %q, want %q", tc.title, got, tc.want)
		}
		if len(got) > 40 {
			t.Errorf("Slugify(%q) too long: %d", tc.title, len(got))
		}
	}
}

func TestCreateWritesCanonicalFileAndCommit(t *testing.T) {
	dir := newRepo(t)
	s := openRepo(t, dir)
	before := commitCount(t, dir)
	task := &tasks.Task{
		Schema: 1, ID: 4, Title: "Add export API", Kind: tasks.KindTask, State: tasks.StateInbox,
		Project: "glyph", Created: "2026-12-28", Updated: "2026-12-28",
	}
	created, rel, err := s.Create(task, "human")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if rel != "tasks/0004-add-export-api.json" || created.ID != 4 {
		t.Fatalf("rel = %s id = %d", rel, created.ID)
	}
	if task.ID != 4 {
		t.Fatalf("Create must not mutate its input, id = %d", task.ID)
	}
	data, err := os.ReadFile(filepath.Join(dir, rel))
	if err != nil {
		t.Fatal(err)
	}
	want, _ := tasks.Encode(task)
	if string(data) != string(want) {
		t.Fatalf("file is not canonical JSON:\n%s", data)
	}
	if !strings.HasSuffix(string(data), "}\n") {
		t.Fatalf("file must end with a newline")
	}
	if commitCount(t, dir) != before+1 {
		t.Fatalf("expected one new commit")
	}
	subject, body := lastCommit(t, dir)
	if subject != `task 4: add "Add export API"` {
		t.Fatalf("subject = %q", subject)
	}
	for _, want := range []string{"Task: 4", "Agent: human", "State: inbox"} {
		if !strings.Contains(body, want) {
			t.Fatalf("trailers missing %q:\n%s", want, body)
		}
	}
	if st := runGitT(t, dir, "status", "--porcelain"); st != "" {
		t.Fatalf("store not clean after create: %s", st)
	}
	if _, err := os.Stat(s.LockPath()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("lock must be released after create: %v", err)
	}
}

func TestCreateNeverOverwritesExistingId(t *testing.T) {
	dir := newRepo(t)
	s := openRepo(t, dir)
	mk := func(id int, title string) *tasks.Task {
		return &tasks.Task{Schema: 1, ID: id, Title: title, Kind: tasks.KindTask, State: tasks.StateInbox, Project: "glyph", Created: "2026-12-28", Updated: "2026-12-28"}
	}
	_, rel, err := s.Create(mk(4, "Fix the build"), "human")
	if err != nil {
		t.Fatalf("Create 4: %v", err)
	}
	if rel != "tasks/0004-fix-the-build.json" {
		t.Fatalf("rel = %s", rel)
	}
	orig, _ := os.ReadFile(filepath.Join(dir, rel))
	// Same id, different title: still a duplicate id and must be refused.
	if _, _, err := s.Create(mk(4, "Another title"), "human"); err == nil {
		t.Fatal("creating a task whose id already exists must fail")
	}
	// Same id and title: the existing file must not be overwritten.
	if _, _, err := s.Create(mk(4, "Fix the build"), "human"); err == nil {
		t.Fatal("creating a duplicate id must fail")
	}
	after, _ := os.ReadFile(filepath.Join(dir, rel))
	if string(after) != string(orig) {
		t.Fatal("existing task file was overwritten")
	}
}

func TestCreateAllocatesNextIDWhenZero(t *testing.T) {
	dir := newRepo(t)
	s := openRepo(t, dir)
	// The seed store has ids 1..3, so the next allocated id is 4.
	first, rel, err := s.Create(&tasks.Task{Schema: 1, Title: "First allocated", Kind: tasks.KindTask, State: tasks.StateInbox, Project: "glyph", Created: "2026-12-28", Updated: "2026-12-28"}, "human")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if first.ID != 4 || rel != "tasks/0004-first-allocated.json" {
		t.Fatalf("id=%d rel=%s", first.ID, rel)
	}
	second, rel2, err := s.Create(&tasks.Task{Schema: 1, Title: "Second allocated", Kind: tasks.KindTask, State: tasks.StateInbox, Project: "glyph", Created: "2026-12-28", Updated: "2026-12-28"}, "human")
	if err != nil {
		t.Fatalf("Create second: %v", err)
	}
	if second.ID != 5 || rel2 != "tasks/0005-second-allocated.json" {
		t.Fatalf("id=%d rel=%s", second.ID, rel2)
	}
}

func TestCreateRefusesDirtyStoreAndLockedStore(t *testing.T) {
	dir := newRepo(t)
	s := openRepo(t, dir)
	task := &tasks.Task{Schema: 1, ID: 4, Title: "New", Kind: tasks.KindTask, State: tasks.StateInbox, Project: "glyph", Created: "2026-12-28", Updated: "2026-12-28"}
	if err := os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("wip"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Create(task, "human"); tasks.CodeOf(err) != tasks.CodeStoreDirty {
		t.Fatalf("dirty store: %v (%s)", err, tasks.CodeOf(err))
	}
	if _, err := os.Stat(filepath.Join(dir, "tasks/0004-new.json")); !os.IsNotExist(err) {
		t.Fatalf("task file must not be written in a dirty store")
	}
	os.Remove(filepath.Join(dir, "notes.txt"))
	unlock, err := s.AcquireLock("other")
	if err != nil {
		t.Fatalf("AcquireLock: %v", err)
	}
	defer unlock()
	if _, _, err := s.Create(task, "human"); tasks.CodeOf(err) != tasks.CodeStoreLocked {
		t.Fatalf("locked store: %v (%s)", err, tasks.CodeOf(err))
	}
}

func TestUpdateClaimHappyPath(t *testing.T) {
	dir := newRepo(t)
	s := openRepo(t, dir)
	before := commitCount(t, dir)
	got, err := s.Update(2, CommitSpec{Agent: "deepseek", Subject: "claim by deepseek (lease 2026-12-28T11:00:00Z)"}, func(task *tasks.Task) (*tasks.Task, bool, error) {
		next, already, err := tasks.Claim(task, "deepseek", t0, time.Hour, func(int) bool { return true })
		return next, !already, err
	})
	if err != nil {
		t.Fatalf("Update: %v", err)
	}
	if got.State != tasks.StateClaimed || got.ClaimedByID() != "deepseek" || *got.LeaseUntil != "2026-12-28T11:00:00Z" {
		t.Fatalf("unexpected task: %+v", got)
	}
	if commitCount(t, dir) != before+1 {
		t.Fatal("expected exactly one commit")
	}
	subject, body := lastCommit(t, dir)
	if subject != "task 2: claim by deepseek (lease 2026-12-28T11:00:00Z)" {
		t.Fatalf("subject = %q", subject)
	}
	for _, want := range []string{"Task: 2", "Agent: deepseek", "State: claimed"} {
		if !strings.Contains(body, want) {
			t.Fatalf("trailers missing %q:\n%s", want, body)
		}
	}
	// Disk content is canonical and re-readable, and the store is clean.
	onDisk, _, err := s.LoadDocument(2)
	if err != nil {
		t.Fatalf("LoadTask after update: %v", err)
	}
	if onDisk.ClaimedByID() != "deepseek" {
		t.Fatalf("on-disk task not updated: %+v", onDisk)
	}
	if st := runGitT(t, dir, "status", "--porcelain"); st != "" {
		t.Fatalf("store not clean: %s", st)
	}
	if st := runGitT(t, dir, "show", "--name-only", "--format=", "HEAD"); st != "tasks/0002-event-handler-props.json" {
		t.Fatalf("commit touched unexpected paths: %q", st)
	}
}

func TestUpdateNoChangeDoesNotWriteOrCommit(t *testing.T) {
	dir := newRepo(t)
	s := openRepo(t, dir)
	before := commitCount(t, dir)
	path := filepath.Join(dir, "tasks/0003-components-and-hooks.json")
	statBefore, _ := os.Stat(path)
	got, err := s.Update(3, CommitSpec{Agent: "x", Subject: "noop"}, func(task *tasks.Task) (*tasks.Task, bool, error) {
		return task, false, nil
	})
	if err != nil {
		t.Fatalf("Update: %v", err)
	}
	if got.ID != 3 {
		t.Fatalf("got id %d", got.ID)
	}
	if commitCount(t, dir) != before {
		t.Fatal("no-op must not commit")
	}
	statAfter, _ := os.Stat(path)
	if !statBefore.ModTime().Equal(statAfter.ModTime()) {
		t.Fatal("no-op must not rewrite the file")
	}
}

func TestUpdateRefusesDirtyStoreLeavingFileUntouched(t *testing.T) {
	dir := newRepo(t)
	s := openRepo(t, dir)
	before := commitCount(t, dir)
	// A tracked WIP change in an unrelated file.
	readme := filepath.Join(dir, "README.md")
	if err := os.WriteFile(readme, []byte("base\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitT(t, dir, "add", "README.md")
	runGitT(t, dir, "commit", "-q", "-m", "docs: readme")
	if err := os.WriteFile(readme, []byte("someone's wip\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	taskPath := filepath.Join(dir, "tasks/0002-event-handler-props.json")
	orig, _ := os.ReadFile(taskPath)
	called := false
	_, err := s.Update(2, CommitSpec{Agent: "deepseek", Subject: "claim by deepseek"}, func(task *tasks.Task) (*tasks.Task, bool, error) {
		called = true
		return task, true, nil
	})
	if tasks.CodeOf(err) != tasks.CodeStoreDirty {
		t.Fatalf("want store_dirty, got %v (%s)", err, tasks.CodeOf(err))
	}
	if !strings.Contains(err.Error(), "README.md") {
		t.Fatalf("error must list dirty files: %v", err)
	}
	if called {
		t.Fatal("mutation must not run on a dirty store")
	}
	after, _ := os.ReadFile(taskPath)
	if string(after) != string(orig) {
		t.Fatal("task file changed on dirty store")
	}
	if commitCount(t, dir) != before+1 {
		t.Fatal("no commit allowed on dirty store")
	}
	// An untracked file outside .git also blocks mutation.
	os.WriteFile(readme, []byte("base\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "scratch.txt"), []byte("x"), 0o644)
	if _, err := s.Update(2, CommitSpec{Agent: "deepseek", Subject: "claim"}, func(task *tasks.Task) (*tasks.Task, bool, error) {
		return task, true, nil
	}); tasks.CodeOf(err) != tasks.CodeStoreDirty || !strings.Contains(err.Error(), "scratch.txt") {
		t.Fatalf("untracked file: %v", err)
	}
}

func TestUpdateLockHeldReportsHolder(t *testing.T) {
	dir := newRepo(t)
	s := openRepo(t, dir)
	unlock, err := s.AcquireLock("holder-agent")
	if err != nil {
		t.Fatalf("AcquireLock: %v", err)
	}
	defer unlock()
	_, err = s.Update(2, CommitSpec{Agent: "deepseek", Subject: "claim"}, func(task *tasks.Task) (*tasks.Task, bool, error) {
		return task, true, nil
	})
	if tasks.CodeOf(err) != tasks.CodeStoreLocked {
		t.Fatalf("want store_locked, got %v (%s)", err, tasks.CodeOf(err))
	}
	if !strings.Contains(err.Error(), "holder-agent") {
		t.Fatalf("lock error must name holder: %v", err)
	}
}

func TestUpdateFailedCommitRollsBackTaskFile(t *testing.T) {
	dir := newRepo(t)
	s := openRepo(t, dir)
	before := commitCount(t, dir)
	taskPath := filepath.Join(dir, "tasks/0002-event-handler-props.json")
	orig, _ := os.ReadFile(taskPath)
	s.BeforeCommit = func() error { return errors.New("simulated commit failure") }
	_, err := s.Update(2, CommitSpec{Agent: "deepseek", Subject: "claim by deepseek"}, func(task *tasks.Task) (*tasks.Task, bool, error) {
		next, _, err := tasks.Claim(task, "deepseek", t0, time.Hour, nil)
		return next, true, err
	})
	if err == nil || !strings.Contains(err.Error(), "simulated commit failure") {
		t.Fatalf("expected simulated error, got %v", err)
	}
	after, _ := os.ReadFile(taskPath)
	if string(after) != string(orig) {
		t.Fatalf("task file was not restored:\n%s", after)
	}
	if commitCount(t, dir) != before {
		t.Fatal("no commit may exist after failure")
	}
	if st := runGitT(t, dir, "status", "--porcelain"); st != "" {
		t.Fatalf("store must be clean after rollback, got %q", st)
	}
	// The lock must have been released, and a later update must succeed.
	if _, err := os.Stat(s.LockPath()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("lock leaked after failure: %v", err)
	}
	s.BeforeCommit = nil
	if _, err := s.Update(2, CommitSpec{Agent: "deepseek", Subject: "claim by deepseek"}, func(task *tasks.Task) (*tasks.Task, bool, error) {
		next, _, err := tasks.Claim(task, "deepseek", t0, time.Hour, nil)
		return next, true, err
	}); err != nil {
		t.Fatalf("update after rollback: %v", err)
	}
}

func TestUpdateGitCommitRejectionRollsBack(t *testing.T) {
	dir := newRepo(t)
	s := openRepo(t, dir)
	// A failing pre-commit hook makes the real git commit fail.
	hook := filepath.Join(dir, ".git", "hooks", "pre-commit")
	if err := os.WriteFile(hook, []byte("#!/bin/sh\necho blocked by hook >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	taskPath := filepath.Join(dir, "tasks/0002-event-handler-props.json")
	orig, _ := os.ReadFile(taskPath)
	_, err := s.Update(2, CommitSpec{Agent: "deepseek", Subject: "claim by deepseek"}, func(task *tasks.Task) (*tasks.Task, bool, error) {
		next, _, err := tasks.Claim(task, "deepseek", t0, time.Hour, nil)
		return next, true, err
	})
	if tasks.CodeOf(err) != tasks.CodeGitFailed || !strings.Contains(err.Error(), "blocked by hook") {
		t.Fatalf("want git_failed from hook, got %v (%s)", err, tasks.CodeOf(err))
	}
	after, _ := os.ReadFile(taskPath)
	if string(after) != string(orig) {
		t.Fatal("task file not restored after real git failure")
	}
	if st := runGitT(t, dir, "status", "--porcelain"); st != "" {
		t.Fatalf("store must be clean after git failure, got %q", st)
	}
}

func TestUpdateMutationErrorLeavesFileUntouched(t *testing.T) {
	dir := newRepo(t)
	s := openRepo(t, dir)
	before := commitCount(t, dir)
	taskPath := filepath.Join(dir, "tasks/0003-components-and-hooks.json")
	orig, _ := os.ReadFile(taskPath)
	_, err := s.Update(3, CommitSpec{Agent: "deepseek", Subject: "claim"}, func(task *tasks.Task) (*tasks.Task, bool, error) {
		_, _, err := tasks.Claim(task, "deepseek", t0, time.Hour, nil)
		return nil, true, err
	})
	if tasks.CodeOf(err) != tasks.CodeWrongState {
		t.Fatalf("want wrong_state, got %v", err)
	}
	after, _ := os.ReadFile(taskPath)
	if string(after) != string(orig) || commitCount(t, dir) != before {
		t.Fatal("refused mutation must not touch the file or history")
	}
}

func TestUpdateRefusesInvalidTaskOnDisk(t *testing.T) {
	dir := newRepo(t)
	bad := strings.ReplaceAll(seedJSON(2, "Wire event handler props", tasks.StateReady), `"state": "ready"`, `"state": "started"`)
	if err := os.WriteFile(filepath.Join(dir, "tasks/0002-event-handler-props.json"), []byte(bad), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitT(t, dir, "commit", "-q", "-am", "seed: corrupt state")
	s := openRepo(t, dir)
	if _, _, err := s.LoadDocument(2); tasks.CodeOf(err) != tasks.CodeInvalidTask || !strings.Contains(err.Error(), "0002-event-handler-props.json") {
		t.Fatalf("LoadTask on invalid file: %v", err)
	}
	_, err := s.Update(2, CommitSpec{Agent: "deepseek", Subject: "block"}, func(task *tasks.Task) (*tasks.Task, bool, error) {
		return task, true, nil
	})
	if tasks.CodeOf(err) != tasks.CodeInvalidTask || !strings.Contains(err.Error(), "0002-event-handler-props.json") {
		t.Fatalf("invalid task in store: %v", err)
	}
}

func TestLockLifecycle(t *testing.T) {
	dir := newRepo(t)
	s := openRepo(t, dir)
	if _, err := s.ReadLock(); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected no lock, got %v", err)
	}
	unlock, err := s.AcquireLock("agent-a")
	if err != nil {
		t.Fatalf("AcquireLock: %v", err)
	}
	info, err := os.Stat(s.LockPath())
	if err != nil {
		t.Fatalf("lock file missing: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o644 {
		t.Fatalf("lock mode = %o, want 644", perm)
	}
	if filepath.Dir(s.LockPath()) != s.GitDir {
		t.Fatalf("lock must live in .git, got %s", s.LockPath())
	}
	l, err := s.ReadLock()
	if err != nil {
		t.Fatalf("ReadLock: %v", err)
	}
	if l.PID != os.Getpid() || l.Agent != "agent-a" || !l.Time.Equal(t0) {
		t.Fatalf("lock content = %+v", l)
	}
	raw, _ := os.ReadFile(s.LockPath())
	if !strings.Contains(string(raw), "pid=") || !strings.Contains(string(raw), "agent=agent-a") || !strings.Contains(string(raw), "time=2026-12-28T10:00:00Z") {
		t.Fatalf("lock file content: %q", raw)
	}
	// A second acquisition fails while the lock exists, even from the same process.
	if _, err := s.AcquireLock("agent-b"); tasks.CodeOf(err) != tasks.CodeStoreLocked || !strings.Contains(err.Error(), "agent-a") {
		t.Fatalf("second acquire: %v", err)
	}
	// Stale locks are NOT auto-removed by AcquireLock.
	s.Now = func() time.Time { return t0.Add(2 * time.Hour) }
	_, err = s.AcquireLock("agent-b")
	if tasks.CodeOf(err) != tasks.CodeStoreLocked {
		t.Fatalf("stale lock: %v", err)
	}
	if !strings.Contains(err.Error(), "doctor --fix-lock") {
		t.Fatalf("stale lock message must say how to fix: %v", err)
	}
	unlock()
	if _, err := os.Stat(s.LockPath()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("lock must be removed by unlock: %v", err)
	}
	// Acquiring again works after release.
	unlock2, err := s.AcquireLock("agent-b")
	if err != nil {
		t.Fatalf("re-acquire: %v", err)
	}
	unlock2()
}

func TestFixLock(t *testing.T) {
	dir := newRepo(t)
	s := openRepo(t, dir)
	if _, err := s.FixLock(); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("no lock: %v", err)
	}
	unlock, err := s.AcquireLock("agent-a")
	if err != nil {
		t.Fatal(err)
	}
	// Fresh lock cannot be removed.
	if _, err := s.FixLock(); tasks.CodeOf(err) != tasks.CodeStoreLocked {
		t.Fatalf("fresh lock: %v", err)
	}
	// Exactly ten minutes is not yet stale; a second past is.
	s.Now = func() time.Time { return t0.Add(LockStaleAfter) }
	if _, err := s.FixLock(); tasks.CodeOf(err) != tasks.CodeStoreLocked {
		t.Fatalf("at threshold: %v", err)
	}
	s.Now = func() time.Time { return t0.Add(LockStaleAfter + time.Second) }
	removed, err := s.FixLock()
	if err != nil {
		t.Fatalf("FixLock stale: %v", err)
	}
	if removed.Agent != "agent-a" {
		t.Fatalf("removed = %+v", removed)
	}
	if _, err := os.Stat(s.LockPath()); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("stale lock still present")
	}
	unlock() // removing an already removed file is harmless
}

func TestLockRequestNotBlockedByWait(t *testing.T) {
	// Two stores in two repositories do not share locks; a lock in one does
	// not affect the other. This also documents that locks are per clone.
	a := openRepo(t, newRepo(t))
	b := openRepo(t, newRepo(t))
	unlock, err := a.AcquireLock("agent")
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	unlockB, err := b.AcquireLock("agent")
	if err != nil {
		t.Fatalf("other store should be free: %v", err)
	}
	unlockB()
}

func TestTrailersString(t *testing.T) {
	tr := Trailers{Task: 12, Agent: "muse", State: tasks.StateBlocked, Reason: "waiting for\nupstream  fix"}
	want := "Task: 12\nAgent: muse\nState: blocked\nReason: waiting for upstream fix\n"
	if got := tr.String(); got != want {
		t.Fatalf("trailers = %q, want %q", got, want)
	}
	tr.Reason = ""
	if strings.Contains(tr.String(), "Reason:") {
		t.Fatal("empty reason must be omitted")
	}
}
