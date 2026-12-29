package store

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/argon-oss/garnet/internal/tasks"
)

// DefaultSyncEvery is the default number of commits ahead at which sync
// pushes.
const DefaultSyncEvery = 5

// LogEntry is one parsed commit trailer set.
type LogEntry struct {
	SHA     string `json:"sha"`
	Subject string `json:"subject"`
	Task    int    `json:"task"`
	Agent   string `json:"agent"`
	State   string `json:"state"`
	Reason  string `json:"reason,omitempty"`
}

// Log returns commits touching tasks (or one task when id > 0), newest
// first, parsed from the Task/Agent/State/Reason trailers.
func (s *Store) Log(id int) ([]LogEntry, error) {
	args := []string{"log", "--format=%h%x1f%s%x1f%b%x1e"}
	if id > 0 {
		ids, err := s.findIdeaFiles(id)
		if err != nil {
			return nil, err
		}
		if len(ids) > 0 {
			args = append(args, "--", "tasks", "ideas")
		} else {
			args = append(args, "--", "tasks")
		}
	} else {
		args = append(args, "--", "tasks", "ideas")
	}
	out, err := s.runGit(args...)
	if err != nil {
		return nil, err
	}
	wantTask := id
	all := []LogEntry{}
	for _, rec := range strings.Split(out, "\x1e") {
		rec = strings.TrimSpace(rec)
		if rec == "" {
			continue
		}
		parts := strings.SplitN(rec, "\x1f", 3)
		if len(parts) < 2 {
			continue
		}
		e := LogEntry{SHA: strings.TrimSpace(parts[0]), Subject: strings.TrimSpace(parts[1])}
		if len(parts) == 3 {
			parseTrailers(parts[2], &e)
		}
		if wantTask > 0 && e.Task != wantTask {
			continue
		}
		all = append(all, e)
	}
	return all, nil
}

// findIdeaFiles reports whether ideas/<id>-*.json exists. Task-scoped logs
// include both tasks/ and ideas/ paths because git log pathspecs cannot
// exclude one name pattern.
func (s *Store) findIdeaFiles(id int) ([]string, error) {
	entries, err := os.ReadDir(filepath.Join(s.Root, "ideas"))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, tasks.Wrap(tasks.CodeInternal, err, "read ideas directory")
	}
	prefix := zeroPad(id) + "-"
	var out []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasPrefix(e.Name(), prefix) && strings.HasSuffix(e.Name(), ".json") {
			out = append(out, e.Name())
		}
	}
	return out, nil
}

func zeroPad(n int) string {
	s := strconv.Itoa(n)
	for len(s) < 4 {
		s = "0" + s
	}
	return s
}

// splitTrailer parses one "Key: value" trailer line. Keys are single tokens
// of ASCII letters, digits and '-'; the colon must be followed by a space (or
// end the line), following the git trailer convention.
func splitTrailer(line string) (key, val string, ok bool) {
	raw, rest, found := strings.Cut(line, ":")
	if !found || raw == "" {
		return "", "", false
	}
	for _, r := range raw {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-') {
			return "", "", false
		}
	}
	if rest != "" && !strings.HasPrefix(rest, " ") {
		return "", "", false
	}
	return raw, strings.TrimSpace(rest), true
}

// parseTrailers fills e from the trailer block at the end of a commit body.
// Garnet writes trailers contiguously, while the live hq history separates
// them with blank lines (SCHEMA.md trailers); both forms are accepted. The
// body is walked upward from the last non-blank line, blank lines between
// trailers are skipped, and parsing stops at the first non-trailer line, so a
// "Task: x" mentioned in prose is never read as a trailer. When a key repeats
// the occurrence nearest the end of the message wins.
func parseTrailers(raw string, e *LogEntry) {
	lines := strings.Split(raw, "\n")
	seen := false
	found := map[string]bool{}
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if line == "" {
			continue
		}
		key, val, ok := splitTrailer(line)
		if !ok {
			if !seen {
				return
			}
			break
		}
		seen = true
		if found[key] {
			continue
		}
		found[key] = true
		switch key {
		case "Task":
			if n, err := strconv.Atoi(val); err == nil {
				e.Task = n
			}
		case "Agent":
			e.Agent = val
		case "State":
			e.State = val
		case "Reason":
			e.Reason = val
		}
	}
}

// GitOutput runs a read-only git command in the store root and returns its
// trimmed stdout.
func (s *Store) GitOutput(args ...string) (string, error) {
	out, err := s.runGit(args...)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

// Head returns the full SHA of HEAD.
func (s *Store) Head() (string, error) {
	out, err := s.runGit("rev-parse", "HEAD")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

// Dirty is a subset of git status relevant to sync and doctor. Lock files
// inside .git are not reported by git and never make a store dirty.
func (s *Store) Dirty() ([]string, error) { return s.DirtyFiles() }

// Tracking describes how local main relates to origin/main.
type Tracking struct {
	// HasOrigin reports whether origin/main resolves.
	HasOrigin bool
	// Ahead and Behind count commits relative to origin/main.
	Ahead  int
	Behind int
	// OriginSHA and HeadSHA are the resolved commit ids.
	OriginSHA string
	HeadSHA   string
}

// DiffCounts returns the number of commits in range from..to, where from
// and to are revision expressions.
func (s *Store) DiffCounts(from, to string) (int, error) {
	out, err := s.runGit("rev-list", "--count", from+".."+to)
	if err != nil {
		return 0, err
	}
	n, err := strconv.Atoi(strings.TrimSpace(out))
	if err != nil {
		return 0, tasks.Wrap(tasks.CodeGitFailed, err, "parse rev-list count %q", out)
	}
	return n, nil
}

// IsAncestor reports whether commit a is an ancestor of commit b.
func (s *Store) IsAncestor(a, b string) (bool, error) {
	cmd, err := s.gitCommand("merge-base", "--is-ancestor", a, b)
	if err != nil {
		return false, err
	}
	err = cmd.Run()
	if err == nil {
		return true, nil
	}
	if exit, ok := err.(interface{ ExitCode() int }); ok && exit.ExitCode() == 1 {
		return false, nil
	}
	return false, tasks.Wrap(tasks.CodeGitFailed, err, "git merge-base --is-ancestor %s %s", a, b)
}

// TrackingStatus reports ahead/behind against origin/main without fetching.
func (s *Store) TrackingStatus() (Tracking, error) {
	var tr Tracking
	head, err := s.Head()
	if err != nil {
		return tr, err
	}
	tr.HeadSHA = head
	origin, err := s.runGit("rev-parse", "--verify", "--quiet", "refs/remotes/origin/main")
	if err != nil {
		return tr, nil
	}
	tr.HasOrigin = true
	tr.OriginSHA = strings.TrimSpace(origin)
	ahead, err := s.DiffCounts("refs/remotes/origin/main", "HEAD")
	if err != nil {
		return tr, err
	}
	behind, err := s.DiffCounts("HEAD", "refs/remotes/origin/main")
	if err != nil {
		return tr, err
	}
	tr.Ahead, tr.Behind = ahead, behind
	return tr, nil
}

// GitFetch runs git fetch origin.
func (s *Store) GitFetch() error {
	_, err := s.runGit("fetch", "origin")
	return err
}

// SyncOptions controls Sync.
type SyncOptions struct {
	// Every is the ahead threshold; when ahead >= Every a push happens.
	Every int
	// Force pushes regardless of the ahead threshold.
	Force bool
	// DryRun reports the plan without fetching, pulling, pushing or
	// mutating refs. Dry-run is read-only and does not take the store lock.
	DryRun bool
	// Agent is recorded as the lock holder while a real sync runs; empty
	// defaults to "human".
	Agent string
}

// SyncAction is one planned or executed step, used by --dry-run output.
type SyncAction struct {
	Action string `json:"action"`
	Detail string `json:"detail"`
}

// SyncResult reports what Sync did or, in dry-run mode, would do.
type SyncResult struct {
	DryRun  bool         `json:"dryRun"`
	Ahead   int          `json:"ahead"`
	Behind  int          `json:"behind"`
	Every   int          `json:"every"`
	Pushed  bool         `json:"pushed"`
	Pulled  bool         `json:"pulled"`
	Actions []SyncAction `json:"actions"`
}

// branchConflict reports the upstream branch state after a rebase failed;
// Sync never force-pushes, so this is a terminal sync_conflict. The failed
// rebase is aborted so the clone returns to its pre-sync commit.
func (s *Store) branchConflict(err error) error {
	_, _ = s.runGit("rebase", "--abort")
	return tasks.Wrap(tasks.CodeSyncConflict, err, "rebase onto origin/main failed; resolve conflicts in the store clone and run sync again")
}

// Sync brings the store up to date with origin/main and pushes when ahead by
// at least Every commits (or when Force is set). It never force-pushes: before
// pushing it verifies origin/main is an ancestor of HEAD, rebases once more
// if it is not, then fails with sync_conflict if the histories still diverge.
// A real sync takes the store lock like any mutation and releases it on every
// return path; DryRun only reads refs and does not take the lock.
func (s *Store) Sync(opts SyncOptions) (*SyncResult, error) {
	if opts.Every <= 0 {
		return nil, tasks.Errorf(tasks.CodeUsage, "sync-every must be positive")
	}
	if !opts.DryRun {
		agent := opts.Agent
		if strings.TrimSpace(agent) == "" {
			agent = tasks.HumanActor
		}
		unlock, err := s.AcquireLock(agent)
		if err != nil {
			return nil, err
		}
		defer unlock()
	}
	if err := s.ensureClean(); err != nil {
		return nil, err
	}
	tr, err := s.TrackingStatus()
	if err != nil {
		return nil, err
	}
	res := &SyncResult{DryRun: opts.DryRun, Ahead: tr.Ahead, Behind: tr.Behind, Every: opts.Every, Actions: []SyncAction{}}
	if !tr.HasOrigin {
		if opts.DryRun {
			res.Actions = append(res.Actions, SyncAction{Action: "none", Detail: "origin/main not found; nothing to compare"})
			return res, nil
		}
		return nil, tasks.Errorf(tasks.CodeSyncConflict, "origin/main not found; cannot sync")
	}
	wantPush := opts.Force || tr.Ahead >= opts.Every

	if opts.DryRun {
		// Fetch remote-tracking refs only, so ahead/behind reflect
		// origin/main without pulling, pushing or rewriting local history.
		if err := s.GitFetch(); err != nil {
			return nil, err
		}
		if tr, err = s.TrackingStatus(); err != nil {
			return nil, err
		}
		res.Ahead, res.Behind = tr.Ahead, tr.Behind
		wantPush = opts.Force || tr.Ahead >= opts.Every
		if tr.Behind > 0 {
			res.Actions = append(res.Actions, SyncAction{Action: "pull", Detail: "git pull --rebase origin main"})
		}
		if wantPush {
			res.Actions = append(res.Actions, SyncAction{Action: "push", Detail: "git push origin main"})
		}
		if len(res.Actions) == 0 {
			res.Actions = append(res.Actions, SyncAction{Action: "none", Detail: "nothing to pull or push"})
		}
		return res, nil
	}

	// Fetch first so ahead/behind reflect the real remote state.
	if err := s.GitFetch(); err != nil {
		return nil, err
	}
	tr, err = s.TrackingStatus()
	if err != nil {
		return nil, err
	}
	res.Ahead, res.Behind = tr.Ahead, tr.Behind
	wantPush = opts.Force || tr.Ahead >= opts.Every

	if tr.Behind > 0 {
		if _, err := s.runGit("pull", "--rebase", "origin", "main"); err != nil {
			return nil, s.branchConflict(err)
		}
		res.Pulled = true
		res.Actions = append(res.Actions, SyncAction{Action: "pull", Detail: "rebased onto origin/main"})
		if tr, err = s.TrackingStatus(); err != nil {
			return nil, err
		}
	}
	if !wantPush {
		res.Ahead, res.Behind = tr.Ahead, tr.Behind
		return res, nil
	}

	if s.BeforePush != nil {
		if err := s.BeforePush(); err != nil {
			return nil, err
		}
		if tr, err = s.TrackingStatus(); err != nil {
			return nil, err
		}
	}
	ancestor, err := s.IsAncestor(tr.OriginSHA, tr.HeadSHA)
	if err != nil {
		return nil, err
	}
	if !ancestor {
		// One more rebase attempt, then verify again. Never force-push.
		if _, err := s.runGit("rebase", "origin/main"); err != nil {
			return nil, s.branchConflict(err)
		}
		res.Actions = append(res.Actions, SyncAction{Action: "rebase", Detail: "rebased onto origin/main before push"})
		if tr, err = s.TrackingStatus(); err != nil {
			return nil, err
		}
		ancestor, err = s.IsAncestor(tr.OriginSHA, tr.HeadSHA)
		if err != nil {
			return nil, err
		}
		if !ancestor {
			return nil, tasks.Errorf(tasks.CodeSyncConflict, "origin/main is not an ancestor of HEAD after rebase; refusing to push")
		}
	}
	if _, err := s.runGit("push", "origin", "main"); err != nil {
		return nil, err
	}
	res.Ahead, res.Behind = 0, 0
	res.Pushed = true
	res.Actions = append(res.Actions, SyncAction{Action: "push", Detail: "pushed to origin/main"})
	return res, nil
}
