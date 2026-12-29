package store

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/argon-oss/garnet/internal/tasks"
)

// Trailers are the git commit trailers for a task mutation.
type Trailers struct {
	Task   int
	Agent  string
	State  tasks.State
	Reason string
}

// String renders the trailers in the canonical order.
func (t Trailers) String() string {
	var b strings.Builder
	fmt.Fprintf(&b, "Task: %d\n", t.Task)
	fmt.Fprintf(&b, "Agent: %s\n", t.Agent)
	fmt.Fprintf(&b, "State: %s\n", t.State)
	if r := singleLine(t.Reason); r != "" {
		fmt.Fprintf(&b, "Reason: %s\n", r)
	}
	return b.String()
}

// CommitSpec describes the commit a mutation produces. State is taken from
// the mutated task, not from the spec.
type CommitSpec struct {
	Agent string
	// Subject is the commit subject without the "task N: " prefix.
	Subject string
	// SubjectFunc, when set, computes the subject after the mutation from
	// the task before and after it; it takes precedence over Subject.
	SubjectFunc func(prev, next *tasks.Task) string
	Reason      string
}

// singleLine collapses whitespace and line breaks so a value is safe as one
// commit or trailer line.
func singleLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// DirtyFiles returns the repository-relative paths of tracked files with
// uncommitted changes and of untracked files outside .git (which git never
// lists itself). The list is empty for a clean working tree.
func (s *Store) DirtyFiles() ([]string, error) {
	out, err := s.runGit("status", "--porcelain", "--untracked-files=all")
	if err != nil {
		return nil, err
	}
	var dirty []string
	for _, line := range strings.Split(out, "\n") {
		if len(line) < 4 {
			continue
		}
		p := strings.TrimSpace(line[3:])
		if i := strings.Index(p, " -> "); i >= 0 {
			p = p[i+4:]
		}
		p = strings.Trim(p, `"`)
		if p == ".git" || strings.HasPrefix(p, ".git/") {
			continue
		}
		dirty = append(dirty, p)
	}
	return dirty, nil
}

// ensureClean returns store_dirty listing the files when the working tree
// has any change at all.
func (s *Store) ensureClean() error {
	dirty, err := s.DirtyFiles()
	if err != nil {
		return err
	}
	if len(dirty) > 0 {
		return tasks.Errorf(tasks.CodeStoreDirty, "store has uncommitted changes: %s", strings.Join(dirty, ", "))
	}
	return nil
}

// MutateFunc transforms the task read from disk. Returning changed=false
// makes Update a no-op that writes and commits nothing (used by idempotent
// re-claims). Returning an error aborts without touching the file.
type MutateFunc func(t *tasks.Task) (next *tasks.Task, changed bool, err error)

// Update is the single atomic mutation protocol for document files (tasks/
// and ideas/). It takes the store lock, requires a clean working tree,
// re-reads and validates the document from disk, applies mutate to a copy,
// validates the result, writes canonical JSON atomically, stages only that
// file (tasks/... or ideas/...) and commits it with the task N: subject
// prefix and Task/Agent/State/Reason trailers. When any step after
// the file write fails, the original file content is restored. The lock is
// released when Update returns.
func (s *Store) Update(id int, spec CommitSpec, mutate MutateFunc) (*tasks.Task, error) {
	if strings.TrimSpace(spec.Agent) == "" {
		return nil, tasks.Errorf(tasks.CodeUsage, "commit for task %d requires an agent", id)
	}
	if strings.TrimSpace(spec.Subject) == "" && spec.SubjectFunc == nil {
		return nil, tasks.Errorf(tasks.CodeUsage, "commit for task %d requires a subject", id)
	}
	unlock, err := s.AcquireLock(spec.Agent)
	if err != nil {
		return nil, err
	}
	defer unlock()

	if err := s.ensureClean(); err != nil {
		return nil, err
	}
	t, rel, err := s.LoadDocument(id)
	if err != nil {
		return nil, err
	}
	original, err := os.ReadFile(s.TaskPath(rel))
	if err != nil {
		return nil, tasks.Wrap(tasks.CodeInvalidTask, err, "read task file %s", rel)
	}
	next, changed, err := mutate(t)
	if err != nil {
		return nil, err
	}
	if next == nil {
		return nil, tasks.Errorf(tasks.CodeInternal, "mutation for task %d returned no task", id)
	}
	if !changed {
		return tasks.Prepare(next), nil
	}
	if next.Kind != t.Kind {
		return nil, tasks.Errorf(tasks.CodeInvalidTask, "mutation of task %d changed its kind from %s to %s", id, t.Kind, next.Kind)
	}
	if err := tasks.Validate(next); err != nil {
		return nil, tasks.Errorf(tasks.CodeInvalidTask, "mutation of task %d produced an invalid task: %v", id, err)
	}
	data, err := tasks.Encode(next)
	if err != nil {
		return nil, err
	}
	subject := spec.Subject
	if spec.SubjectFunc != nil {
		subject = spec.SubjectFunc(t, next)
	}
	if strings.TrimSpace(subject) == "" {
		return nil, tasks.Errorf(tasks.CodeInternal, "commit for task %d produced an empty subject", id)
	}
	msg := fmt.Sprintf("task %d: %s", id, singleLine(subject))
	trailers := Trailers{Task: id, Agent: spec.Agent, State: next.State, Reason: spec.Reason}
	if err := s.commitFile(rel, data, original, msg, trailers); err != nil {
		return nil, err
	}
	return tasks.Prepare(next), nil
}

// commitFile writes data to rel atomically, stages only rel, commits and
// restores the original content when any step after the write fails.
func (s *Store) commitFile(rel string, data, original []byte, subject string, trailers Trailers) error {
	abs := s.TaskPath(rel)
	restore := func() {
		_, _ = s.runGit("reset", "-q", "--", rel)
		_ = atomicWrite(abs, original)
	}
	if err := atomicWrite(abs, data); err != nil {
		return err
	}
	if _, err := s.runGit("add", "--", rel); err != nil {
		restore()
		return err
	}
	if s.BeforeCommit != nil {
		if err := s.BeforeCommit(); err != nil {
			restore()
			return err
		}
	}
	if _, err := s.runGit("commit", "-q", "-m", subject, "-m", trailers.String(), "--", rel); err != nil {
		restore()
		return err
	}
	return nil
}

// atomicWrite writes data to a temporary file in the same directory, syncs
// it and renames it over path.
func atomicWrite(path string, data []byte) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".garnet-tmp-*")
	if err != nil {
		return tasks.Wrap(tasks.CodeInternal, err, "create temporary file in %s", dir)
	}
	tmpName := tmp.Name()
	cleanup := func() { _ = os.Remove(tmpName) }
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		cleanup()
		return tasks.Wrap(tasks.CodeInternal, err, "write %s", tmpName)
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		cleanup()
		return tasks.Wrap(tasks.CodeInternal, err, "sync %s", tmpName)
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return tasks.Wrap(tasks.CodeInternal, err, "close %s", tmpName)
	}
	if err := os.Chmod(tmpName, 0o644); err != nil {
		cleanup()
		return tasks.Wrap(tasks.CodeInternal, err, "chmod %s", tmpName)
	}
	if err := os.Rename(tmpName, path); err != nil {
		cleanup()
		return tasks.Wrap(tasks.CodeInternal, err, "rename %s to %s", tmpName, path)
	}
	return nil
}

// Create writes a new task file and commits it with the add message and
// trailers. When t.ID is zero the id max(existing ids)+1 is allocated under
// the store lock. The file name is derived from the task id and title slug;
// if a file with the same name exists a numeric suffix is appended so nothing
// is ever overwritten. A new task id must not already be taken by a file in
// tasks/ or ideas/ (one shared id namespace). Existing files are never
// modified. It returns the stored task
// (with the allocated id) and the store-relative file path.
func (s *Store) Create(t *tasks.Task, agent string) (*tasks.Task, string, error) {
	if strings.TrimSpace(agent) == "" {
		return nil, "", tasks.Errorf(tasks.CodeUsage, "agent is required to create a task")
	}
	unlock, err := s.AcquireLock(agent)
	if err != nil {
		return nil, "", err
	}
	defer unlock()
	if err := s.ensureClean(); err != nil {
		return nil, "", err
	}
	next := t.Clone()
	if next.ID == 0 {
		if next.ID, err = s.NextID(); err != nil {
			return nil, "", err
		}
	}
	if next.ID > MaxTaskID {
		return nil, "", tasks.Errorf(tasks.CodeInvalidTask, "task id %d exceeds the maximum id %d (task ids are 4 digits); no task can be allocated", next.ID, MaxTaskID)
	}
	// Dependencies are part of the contract: a task may only depend on tasks
	// (not ideas), never on itself, and never through a cycle.
	if err := s.CheckDependencies(next.ID, next.DependsOn); err != nil {
		return nil, "", err
	}
	if err := tasks.Validate(next); err != nil {
		return nil, "", tasks.Errorf(tasks.CodeInvalidTask, "new task is invalid: %v", err)
	}
	data, err := tasks.Encode(next)
	if err != nil {
		return nil, "", err
	}
	if err := os.MkdirAll(s.TasksDir(), 0o755); err != nil {
		return nil, "", tasks.Wrap(tasks.CodeInternal, err, "create tasks directory")
	}

	// The id must not be taken by any existing document file (tasks/ or
	// ideas/), whatever its slug.
	if taken, err := s.idTaken(next.ID); err != nil {
		return nil, "", err
	} else if taken {
		return nil, "", tasks.Errorf(tasks.CodeInvalidTask, "task id %d already exists", next.ID)
	}
	// Choose a file name without ever clobbering an existing file.
	base := fmt.Sprintf("%04d-%s", next.ID, Slugify(next.Title))
	rel := "tasks/" + base + ".json"
	for i := 2; ; i++ {
		_, statErr := os.Lstat(s.TaskPath(rel))
		if errors.Is(statErr, os.ErrNotExist) {
			break
		}
		if statErr != nil {
			return nil, "", tasks.Wrap(tasks.CodeInternal, statErr, "stat %s", rel)
		}
		rel = fmt.Sprintf("tasks/%s-%d.json", base, i)
	}
	abs := s.TaskPath(rel)
	if err := atomicWrite(abs, data); err != nil {
		return nil, "", err
	}
	msg := fmt.Sprintf("task %d: add %q", next.ID, singleLine(next.Title))
	trailers := Trailers{Task: next.ID, Agent: agent, State: next.State}
	if _, err := s.runGit("add", "--", rel); err != nil {
		_ = os.Remove(abs)
		return nil, "", err
	}
	if _, err := s.runGit("commit", "-q", "-m", msg, "-m", trailers.String(), "--", rel); err != nil {
		_ = os.Remove(abs)
		_, _ = s.runGit("reset", "-q", "--", rel)
		return nil, "", err
	}
	return tasks.Prepare(next), rel, nil
}

// CheckDependencies validates the dependsOn list of task id: every
// dependency must be an existing task document in tasks/ (kind task, not an
// idea in ideas/ or a misplaced kind idea), must not be id itself, and the
// whole reachable graph must be acyclic. It
// is called before a task is created (Create) and when an inbox task is
// promoted to ready (cmdReady), so a cycle can never make a task permanently
// unclaimable.
func (s *Store) CheckDependencies(id int, deps []int) error {
	if len(deps) == 0 {
		return nil
	}
	depsOf := map[int][]int{id: deps}
	load := func(n int) (*tasks.Task, error) {
		t, rel, err := s.LoadDocument(n)
		if err != nil {
			if tasks.CodeOf(err) == tasks.CodeNotFound {
				return nil, tasks.Errorf(tasks.CodeNotFound, "dependency %d does not exist", n)
			}
			return nil, fmt.Errorf("check dependency %d: %w", n, err)
		}
		if t.Kind != tasks.KindTask || strings.HasPrefix(rel, "ideas/") {
			return nil, tasks.Errorf(tasks.CodeInvalidTask, "dependency %d is an idea, not a task", n)
		}
		return t, nil
	}
	for _, dep := range deps {
		if dep == id {
			return tasks.Errorf(tasks.CodeInvalidTask, "task %d cannot depend on itself", id)
		}
		if _, err := load(dep); err != nil {
			return err
		}
	}
	// Iterative DFS over the graph; a node on the current path closes a cycle.
	const (
		unseen = iota
		active
		done
	)
	state := map[int]int{}
	var visit func(n int, path []int) error
	visit = func(n int, path []int) error {
		state[n] = active
		path = append(path, n)
		next, ok := depsOf[n]
		if !ok {
			t, _, err := s.LoadDocument(n)
			if err != nil {
				if tasks.CodeOf(err) == tasks.CodeNotFound {
					return nil
				}
				return fmt.Errorf("check dependency %d: %w", n, err)
			}
			next = t.DependsOn
		}
		for _, dep := range next {
			switch state[dep] {
			case active:
				cycle := append(append([]int(nil), path...), dep)
				return tasks.Errorf(tasks.CodeInvalidTask, "dependency cycle: %s", formatCycle(cycle))
			case unseen:
				if err := visit(dep, path); err != nil {
					return err
				}
			}
		}
		state[n] = done
		return nil
	}
	for _, dep := range deps {
		if state[dep] == unseen {
			if err := visit(dep, nil); err != nil {
				return err
			}
		}
	}
	return nil
}

func formatCycle(cycle []int) string {
	parts := make([]string, len(cycle))
	for i, n := range cycle {
		parts[i] = strconv.Itoa(n)
	}
	return strings.Join(parts, " -> ")
}

// idTaken reports whether any document file name in tasks/ or ideas/ starts
// with the id. It reads the directories rather than trusting NextID alone, so
// a caller that passes an explicitly chosen id still cannot shadow an existing
// task or idea.
func (s *Store) idTaken(id int) (bool, error) {
	rels, err := s.documentFiles()
	if err != nil {
		return false, err
	}
	prefix := fmt.Sprintf("%04d", id)
	for _, rel := range rels {
		base := filepath.Base(rel)
		if base == prefix+".json" || strings.HasPrefix(base, prefix+"-") {
			return true, nil
		}
	}
	return false, nil
}

// Slugify turns a title into a lowercase kebab-case slug of at most 40
// characters, cut at a word boundary where possible.
func Slugify(title string) string {
	const maxLen = 40
	var b strings.Builder
	pendingDash := false
	for _, r := range strings.ToLower(title) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			if pendingDash && b.Len() > 0 {
				b.WriteByte('-')
			}
			pendingDash = false
			b.WriteRune(r)
		default:
			pendingDash = true
		}
	}
	slug := b.String()
	if len(slug) > maxLen {
		cut := slug[:maxLen]
		if i := strings.LastIndexByte(cut, '-'); i > maxLen/2 {
			cut = cut[:i]
		}
		slug = strings.TrimRight(cut, "-")
	}
	if slug == "" {
		return "untitled"
	}
	return slug
}
