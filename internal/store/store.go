// Package store manages the git-backed task store: locating the clone,
// locking, atomic task mutations with commits, sync and health checks.
package store

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/argon-oss/garnet/internal/tasks"
)

// MaxTaskID is the largest task id that fits the NNNN-slug.json file name
// format (four digits). ids are never reused, so a store at the limit cannot
// allocate another task.
const MaxTaskID = 9999

// DefaultStorePath is the default store location relative to the home
// directory.
const DefaultStorePath = ".local/share/argon/hq"

// EnvStore is the environment variable that selects the store path.
const EnvStore = "GARNET_STORE"

// Store is a task store clone. The zero value is not usable; call Open.
type Store struct {
	// Root is the absolute path of the working tree.
	Root string
	// GitDir is the absolute path of the git directory.
	GitDir string
	// Now is the clock used for leases, lock ages and commit dates.
	Now func() time.Time
	// BeforeCommit, when set (tests only), is called after staging and
	// before git commit; returning an error must roll the mutation back.
	BeforeCommit func() error
	// BeforePush, when set (tests only), is called after the pull/rebase
	// step and before the ancestor check that precedes a push.
	BeforePush func() error
}

// ResolvePath resolves the store location: explicit flag, then GARNET_STORE,
// then the default under the user's home directory.
func ResolvePath(explicit string) (string, error) {
	if explicit != "" {
		return explicit, nil
	}
	if env := os.Getenv(EnvStore); env != "" {
		return env, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", tasks.Wrap(tasks.CodeInvalidStore, err, "locate home directory")
	}
	return filepath.Join(home, DefaultStorePath), nil
}

// Open resolves and validates a store clone. The path must be a git working
// tree root or a directory inside one; the repository root is used.
func Open(explicit string) (*Store, error) {
	path, err := ResolvePath(explicit)
	if err != nil {
		return nil, err
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, tasks.Wrap(tasks.CodeInvalidStore, err, "resolve store path %s", path)
	}
	fi, err := os.Stat(abs)
	if err != nil {
		return nil, tasks.Wrap(tasks.CodeInvalidStore, err, "store %s is not accessible", abs)
	}
	if !fi.IsDir() {
		return nil, tasks.Errorf(tasks.CodeInvalidStore, "store %s is not a directory", abs)
	}
	s := &Store{Root: abs, Now: func() time.Time { return time.Now().UTC() }}
	// A set-but-invalid GARNET_GITCONFIG is a git_failed error in its own
	// right, not an invalid store; surface it before the rev-parse below
	// (which would otherwise wrap it as invalid_store).
	if err := validateGitConfig(GitConfigPath()); err != nil {
		return nil, err
	}
	out, err := s.git("rev-parse", "--show-toplevel", "--absolute-git-dir")
	if err != nil {
		return nil, tasks.Errorf(tasks.CodeInvalidStore, "store %s is not a git repository: %v", abs, err)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 2 {
		return nil, tasks.Errorf(tasks.CodeInvalidStore, "store %s: unexpected git rev-parse output", abs)
	}
	// Resolve symlinks so Root matches the paths git reports elsewhere
	// (for example /private/var for /var on macOS).
	if resolved, err := filepath.EvalSymlinks(filepath.Clean(lines[0])); err == nil {
		lines[0] = resolved
	}
	s.Root = filepath.Clean(lines[0])
	s.GitDir = filepath.Clean(lines[1])
	return s, nil
}

// now returns the current time from the injected clock.
func (s *Store) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

// TasksDir returns the absolute path of the tasks directory.
func (s *Store) TasksDir() string { return filepath.Join(s.Root, "tasks") }

// TaskPath returns the absolute path of a store-relative path.
func (s *Store) TaskPath(rel string) string { return filepath.Join(s.Root, filepath.FromSlash(rel)) }

// taskFiles returns the store-relative paths of tasks/*.json sorted by name.
func (s *Store) taskFiles() ([]string, error) {
	entries, err := os.ReadDir(s.TasksDir())
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, tasks.Wrap(tasks.CodeInvalidStore, err, "read tasks directory")
	}
	var rels []string
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		rels = append(rels, "tasks/"+e.Name())
	}
	return rels, nil
}

// TaskFile pairs a task with its store-relative file path.
type TaskFile struct {
	Path string
	Task *tasks.Task
}

// ListTaskFiles reads every task file in name order. Files that fail strict
// decoding or validation are reported in the returned error while the valid
// ones are still returned, so read-only callers can show what they can and
// fail loudly at the same time.
func (s *Store) ListTaskFiles() ([]TaskFile, error) {
	rels, err := s.taskFiles()
	if err != nil {
		return nil, err
	}
	var out []TaskFile
	var errs []error
	for _, rel := range rels {
		t, err := tasks.ReadFile(s.TaskPath(rel), 4)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		out = append(out, TaskFile{Path: rel, Task: tasks.Prepare(t)})
	}
	if len(errs) > 0 {
		return out, errors.Join(errs...)
	}
	return out, nil
}

// ListTasks reads every valid task file in name order; see ListTaskFiles.
func (s *Store) ListTasks() ([]*tasks.Task, error) {
	files, err := s.ListTaskFiles()
	out := make([]*tasks.Task, 0, len(files))
	for _, f := range files {
		out = append(out, f.Task)
	}
	return out, err
}

// findTaskFile locates the task file for id and returns its store-relative
// path.
func (s *Store) findTaskFile(id int) (string, error) {
	rels, err := s.taskFiles()
	if err != nil {
		return "", err
	}
	prefix := fmt.Sprintf("%04d-", id)
	var matches []string
	for _, rel := range rels {
		if strings.HasPrefix(filepath.Base(rel), prefix) || filepath.Base(rel) == fmt.Sprintf("%04d.json", id) {
			matches = append(matches, rel)
		}
	}
	switch len(matches) {
	case 0:
		return "", tasks.Errorf(tasks.CodeNotFound, "task %d not found", id)
	case 1:
		return matches[0], nil
	default:
		return "", tasks.Errorf(tasks.CodeInvalidTask, "task %d is defined by more than one file: %s", id, strings.Join(matches, ", "))
	}
}

// LoadTask reads and validates the task with the given id.
func (s *Store) LoadTask(id int) (*tasks.Task, string, error) {
	rel, err := s.findTaskFile(id)
	if err != nil {
		return nil, "", err
	}
	t, err := tasks.ReadFile(s.TaskPath(rel), 4)
	if err != nil {
		return nil, "", err
	}
	return tasks.Prepare(t), rel, nil
}

// NextID returns max(existing task ids) + 1 based on the file names in tasks/.
func (s *Store) NextID() (int, error) {
	rels, err := s.taskFiles()
	if err != nil {
		return 0, err
	}
	maxID := 0
	for _, rel := range rels {
		base := filepath.Base(rel)
		idx := strings.IndexByte(base, '-')
		if idx <= 0 {
			continue
		}
		n, err := strconv.Atoi(base[:idx])
		if err != nil || n <= 0 {
			continue
		}
		if n > maxID {
			maxID = n
		}
	}
	return maxID + 1, nil
}

// TaskDone reports whether task id exists and is in state done. A missing
// task reports false with no error; an unreadable or invalid task file
// returns that error.
func (s *Store) TaskDone(id int) (bool, error) {
	t, _, err := s.LoadTask(id)
	if err != nil {
		if tasks.CodeOf(err) == tasks.CodeNotFound {
			return false, nil
		}
		return false, err
	}
	return t.State == tasks.StateDone, nil
}

// runGit executes git in the store root and returns stdout. Errors are
// wrapped as git_failed with the command's stderr. The environment comes
// from gitEnv, so GARNET_GITCONFIG (when set) isolates every invocation.
func (s *Store) runGit(args ...string) (string, error) {
	cmd, err := s.gitCommand(args...)
	if err != nil {
		return "", err
	}
	var stdout, stderr strings.Builder
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return stdout.String(), tasks.Errorf(tasks.CodeGitFailed, "git %s: %s", strings.Join(args, " "), msg)
	}
	return stdout.String(), nil
}

// git is an alias for runGit used by read helpers.
func (s *Store) git(args ...string) (string, error) { return s.runGit(args...) }

// gitCommand builds a git command in the store root without running it.
// The error is the git_failed validation error for a bad GARNET_GITCONFIG.
func (s *Store) gitCommand(args ...string) (*exec.Cmd, error) {
	env, err := gitEnv()
	if err != nil {
		return nil, err
	}
	cmd := exec.Command("git", append([]string{"-C", s.Root}, args...)...)
	cmd.Env = env
	return cmd, nil
}
