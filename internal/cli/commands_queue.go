package cli

import (
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/argon-oss/garnet/internal/routing"
	"github.com/argon-oss/garnet/internal/store"
	"github.com/argon-oss/garnet/internal/tasks"
)

// skipped describes why a ready task was passed over by next.
type skipped struct {
	ID     int    `json:"id"`
	Reason string `json:"reason"`
}

// nextResult is the payload of the next command.
type nextResult struct {
	Task      *tasks.Task        `json:"task"`
	Routing   routing.Resolution `json:"routing"`
	Priority  string             `json:"priority"`
	Unrouted  []skipped          `json:"unrouted"` // reported on stderr, never handed out
	DepsUnmet []skipped          `json:"depsUnmet"`
}

// SelectNext walks ready tasks in queue order (priority P0 first, then
// created date, then id) and returns the first one that is workable:
// dependencies done, and either routed by a rule, explicitly assigned to an
// agent. Tasks with no routing rule and no explicit agent are reported as
// unrouted and skipped. When agent is non-empty only tasks whose resolved
// agent equals it qualify. project, when non-empty, restricts candidates to
// that project. done reports whether a dependency is in state done.
func SelectNext(all []*tasks.Task, policy *routing.Policy, project, agent string, done func(id int) bool) nextResult {
	res := nextResult{Unrouted: []skipped{}, DepsUnmet: []skipped{}}
	var candidates []*tasks.Task
	for _, t := range all {
		if t.State != tasks.StateReady || t.Kind != tasks.KindTask {
			continue
		}
		if project != "" && t.Project != project {
			continue
		}
		candidates = append(candidates, t)
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		a, b := candidates[i], candidates[j]
		if ra, rb := priorityRank(a.Priority), priorityRank(b.Priority); ra != rb {
			return ra < rb
		}
		if a.Created != b.Created {
			return a.Created < b.Created
		}
		return a.ID < b.ID
	})
	// Every candidate is examined so the skipped lists are complete; the
	// first workable task in queue order wins.
	for _, t := range candidates {
		unmet := false
		for _, dep := range t.DependsOn {
			if !done(dep) {
				unmet = true
				break
			}
		}
		if unmet {
			res.DepsUnmet = append(res.DepsUnmet, skipped{ID: t.ID, Reason: fmt.Sprintf("dependsOn not done: %s", formatIDs(t.DependsOn))})
			continue
		}
		rr := policy.Resolve(t)
		if !rr.Routed {
			res.Unrouted = append(res.Unrouted, skipped{ID: t.ID, Reason: fmt.Sprintf("no routing rule and no explicit agent (project %s, area %s, size %s)", orDash(t.Project), orDash(t.Area), orDash(t.Size))})
			continue
		}
		if agent != "" && rr.Agent != agent {
			continue
		}
		if res.Task == nil {
			res.Task = t
			res.Routing = rr
			res.Priority = t.Priority
		}
	}
	return res
}

// priorityRank maps P0..P3 to 0..3; empty or unknown priorities sort last.
func priorityRank(p string) int {
	for i, v := range tasks.Priorities {
		if v == p {
			return i
		}
	}
	return len(tasks.Priorities)
}

// nextFlags are the flags of the next command.
var nextFlags = []flagDef{
	{name: "project", kind: flagString},
	{name: "agent", kind: flagString},
}

func (s *Service) cmdNext(args []string, g globals) (output, error) {
	pos, p, err := parseArgs(args, nextFlags)
	if err != nil {
		return output{}, err
	}
	if len(pos) > 0 {
		return output{}, usagef("next takes no positional arguments, got %q", pos[0])
	}
	st, policy, err := s.openStoreWithPolicy(g)
	if err != nil {
		return output{}, err
	}
	all, listErr := st.ListDocuments()
	if listErr != nil {
		return output{}, listErr
	}
	// all was read from disk just now, so dependency state comes from the
	// same snapshot; a missing dependency is not done.
	doneState := make(map[int]bool, len(all))
	for _, t := range all {
		doneState[t.ID] = t.State == tasks.StateDone
	}
	done := func(id int) bool { return doneState[id] }
	project, agent := p.str("project"), strings.TrimSpace(p.str("agent"))
	res := SelectNext(all, policy, project, agent, done)
	for _, u := range res.Unrouted {
		s.warn("unrouted: task %d: %s", u.ID, u.Reason)
	}
	fields := map[string]any{
		"task":      res.Task,
		"routing":   res.Routing,
		"priority":  res.Priority,
		"unrouted":  res.Unrouted,
		"depsUnmet": res.DepsUnmet,
	}
	if res.Task == nil {
		return output{fields: fields, table: "no task available\n"}, nil
	}
	t := res.Task
	var b strings.Builder
	fmt.Fprintf(&b, "task %d: %s\n", t.ID, t.Title)
	fmt.Fprintf(&b, "  priority: %s   size: %s   project: %s   area: %s\n", orDash(t.Priority), orDash(t.Size), orDash(t.Project), orDash(t.Area))
	fmt.Fprintf(&b, "  route:    %s", res.Routing.Agent)
	if res.Routing.Rule != "" {
		fmt.Fprintf(&b, " (rule %s)", res.Routing.Rule)
	} else {
		b.WriteString(" (explicit agent)")
	}
	b.WriteString("\n")
	if res.Routing.Model != "" {
		fmt.Fprintf(&b, "  model:    %s\n", res.Routing.Model)
	}
	if res.Routing.Budget.ToolCalls > 0 || res.Routing.Budget.Minutes > 0 {
		fmt.Fprintf(&b, "  budget:   %d tool calls, %d minutes\n", res.Routing.Budget.ToolCalls, res.Routing.Budget.Minutes)
	}
	if t.Context != "" {
		fmt.Fprintf(&b, "  context:  %s\n", strings.ReplaceAll(t.Context, "\n", "\n            "))
	}
	return output{fields: fields, table: b.String()}, nil
}

// logFlags are the flags of the log command.
var logFlags = []flagDef{}

func (s *Service) cmdLog(args []string, g globals) (output, error) {
	pos, _, err := parseArgs(args, logFlags)
	if err != nil {
		return output{}, err
	}
	if len(pos) > 1 {
		return output{}, usagef("log takes at most one task id")
	}
	id := 0
	if len(pos) == 1 {
		if id, err = parseID(pos[0]); err != nil {
			return output{}, err
		}
	}
	st, err := s.openStore(g)
	if err != nil {
		return output{}, err
	}
	entries, err := st.Log(id)
	if err != nil {
		return output{}, err
	}
	rows := make([][]string, 0, len(entries))
	for _, e := range entries {
		agent, state := orDash(e.Agent), orDash(e.State)
		rows = append(rows, []string{e.SHA, e.Subject, agent, state})
	}
	table := writeTable([]string{"SHA", "SUBJECT", "AGENT", "STATE"}, rows)
	return output{fields: map[string]any{"entries": entries, "count": len(entries)}, table: table}, nil
}

// doctorFlags are the flags of the doctor command.
var doctorFlags = []flagDef{
	{name: "fix-lock", kind: flagBool},
	{name: "init-gitconfig", kind: flagBool},
}

// DoctorReport is the JSON payload of the doctor command.
type DoctorReport struct {
	Store    string             `json:"store"`
	Lock     *DoctorLock        `json:"lock"`
	Fixed    bool               `json:"fixed"`
	Dirty    []string           `json:"dirty"`
	Branch   string             `json:"branch"`
	Head     string             `json:"head"`
	Origin   *DoctorOrigin      `json:"origin"`
	Git      *store.GitIdentity `json:"git"`
	Problems []string           `json:"problems"`
}

// DoctorLock describes the lock file, when present.
type DoctorLock struct {
	Path    string `json:"path"`
	PID     int    `json:"pid"`
	Agent   string `json:"agent"`
	Time    string `json:"time"`
	AgeSec  int    `json:"ageSeconds"`
	Stale   bool   `json:"stale"`
	Removed bool   `json:"removed"`
}

// DoctorOrigin describes the relationship to origin/main.
type DoctorOrigin struct {
	Present bool `json:"present"`
	Ahead   int  `json:"ahead"`
	Behind  int  `json:"behind"`
}

func (s *Service) cmdDoctor(args []string, g globals) (output, error) {
	pos, p, err := parseArgs(args, doctorFlags)
	if err != nil {
		return output{}, err
	}
	if len(pos) > 0 {
		return output{}, usagef("doctor takes no positional arguments, got %q", pos[0])
	}
	if p.boolean("init-gitconfig") {
		// Initialization is independent of the store: it must work when
		// GARNET_GITCONFIG points at a file that does not exist yet, which
		// openStore would refuse. It never overwrites an existing file
		// (store.InitGitConfig refuses with git_failed).
		if p.boolean("fix-lock") {
			return output{}, usagef("doctor: --fix-lock and --init-gitconfig cannot be used together")
		}
		path, created, err := store.InitGitConfig()
		if err != nil {
			return output{}, err
		}
		return output{
			fields: map[string]any{"path": path, "created": created},
			table:  fmt.Sprintf("created gitconfig: %s\n", path),
		}, nil
	}
	st, err := s.openStore(g)
	if err != nil {
		return output{}, err
	}
	now := s.now()
	report := DoctorReport{Store: st.Root, Dirty: []string{}, Problems: []string{}}

	lock, lerr := st.ReadLock()
	switch {
	case lerr == nil:
		dl := &DoctorLock{
			Path: st.LockPath(), PID: lock.PID, Agent: lock.Agent,
			AgeSec: int(lock.Age(now).Seconds()), Stale: lock.Stale(now),
		}
		if !lock.Time.IsZero() {
			dl.Time = formatTimestamp(lock.Time)
		}
		report.Lock = dl
		if p.boolean("fix-lock") && dl.Stale {
			if _, ferr := st.FixLock(); ferr != nil {
				return output{}, ferr
			}
			dl.Removed = true
			report.Fixed = true
		} else if p.boolean("fix-lock") {
			// A lock younger than 10 minutes is not stale and is never
			// removed automatically.
			return output{}, tasks.Errorf(tasks.CodeStoreLocked, "lock is held by %s (pid %d, age %s); it is not stale yet (stale after %s), run again later", dl.Agent, dl.PID, ago(lock.Age(now)), store.LockStaleAfter)
		} else if dl.Stale {
			report.Problems = append(report.Problems, fmt.Sprintf("lock %s by %s (pid %d) is stale (age %s); run `garnet doctor --fix-lock` to remove it", dl.Path, dl.Agent, dl.PID, ago(lock.Age(now))))
		} else {
			report.Problems = append(report.Problems, fmt.Sprintf("lock is held by %s (pid %d, age %s)", dl.Agent, dl.PID, ago(lock.Age(now))))
		}
	case os.IsNotExist(lerr):
	default:
		return output{}, lerr
	}

	dirty, err := st.Dirty()
	if err != nil {
		return output{}, err
	}
	if len(dirty) > 0 {
		report.Dirty = dirty
		report.Problems = append(report.Problems, fmt.Sprintf("working tree is dirty: %s", strings.Join(dirty, ", ")))
	}
	branch, err := st.GitOutput("rev-parse", "--abbrev-ref", "HEAD")
	if err != nil {
		return output{}, err
	}
	report.Branch = branch
	head, err := st.Head()
	if err != nil {
		return output{}, err
	}
	report.Head = head
	tr, err := st.TrackingStatus()
	if err != nil {
		return output{}, err
	}
	if tr.HasOrigin {
		report.Origin = &DoctorOrigin{Present: true, Ahead: tr.Ahead, Behind: tr.Behind}
		if tr.Behind > 0 {
			report.Problems = append(report.Problems, fmt.Sprintf("branch is behind origin/main by %d commit(s)", tr.Behind))
		}
	}
	identity, err := st.GitIdentity()
	if err != nil {
		return output{}, err
	}
	report.Git = &identity

	var b strings.Builder
	fmt.Fprintf(&b, "store:  %s\n", report.Store)
	if report.Lock != nil {
		status := "active"
		if report.Lock.Removed {
			status = "stale, removed"
		} else if report.Lock.Stale {
			status = "stale"
		}
		fmt.Fprintf(&b, "lock:   %s by %s (pid %d) %s, age %s\n", report.Lock.Path, report.Lock.Agent, report.Lock.PID, status, ago(lock.Age(now)))
	} else {
		b.WriteString("lock:   none\n")
	}
	if len(report.Dirty) > 0 {
		fmt.Fprintf(&b, "dirty:  %s\n", strings.Join(report.Dirty, ", "))
	} else {
		b.WriteString("dirty:  none\n")
	}
	fmt.Fprintf(&b, "branch: %s at %s\n", report.Branch, shortSHA(report.Head))
	if report.Origin != nil {
		fmt.Fprintf(&b, "origin: ahead %d, behind %d of origin/main\n", report.Origin.Ahead, report.Origin.Behind)
	} else {
		b.WriteString("origin: no origin/main ref\n")
	}
	signWord := "off"
	if report.Git.Sign {
		signWord = "on"
	}
	gitLabel := "-"
	if report.Git.UserName != "" || report.Git.UserEmail != "" {
		gitLabel = fmt.Sprintf("%s <%s>", orDash(report.Git.UserName), orDash(report.Git.UserEmail))
	}
	fmt.Fprintf(&b, "git:    %s (signing %s)\n", gitLabel, signWord)
	if report.Git.Config != "" {
		fmt.Fprintf(&b, "gitcfg: %s (%s)\n", report.Git.Config, store.EnvGitConfig)
	} else {
		fmt.Fprintf(&b, "gitcfg: ambient (%s unset)\n", store.EnvGitConfig)
	}
	if len(report.Problems) > 0 {
		b.WriteString("problems:\n")
		for _, pr := range report.Problems {
			fmt.Fprintf(&b, "  - %s\n", pr)
		}
	} else {
		b.WriteString("status: healthy\n")
	}
	return output{fields: map[string]any{
		"store": report.Store, "lock": report.Lock, "fixed": report.Fixed,
		"dirty": report.Dirty, "branch": report.Branch, "head": report.Head,
		"origin": report.Origin, "git": report.Git, "problems": report.Problems,
	}, table: b.String()}, nil
}

func shortSHA(s string) string {
	if len(s) > 7 {
		return s[:7]
	}
	return s
}

// syncFlags are the flags of the sync command.
var syncFlags = []flagDef{
	{name: "sync-every", kind: flagInt},
	{name: "force", kind: flagBool},
	{name: "dry-run", kind: flagBool},
	{name: "agent", kind: flagString},
}

func (s *Service) cmdSync(args []string, g globals) (output, error) {
	pos, p, err := parseArgs(args, syncFlags)
	if err != nil {
		return output{}, err
	}
	if len(pos) > 0 {
		return output{}, usagef("sync takes no positional arguments, got %q", pos[0])
	}
	if p.has("agent") && strings.TrimSpace(p.str("agent")) == "" {
		return output{}, usagef("--agent must not be blank")
	}
	st, policy, err := s.openStoreWithPolicy(g)
	if err != nil {
		return output{}, err
	}
	every := policy.SyncEvery()
	if p.has("sync-every") {
		n := 0
		fmt.Sscanf(p.str("sync-every"), "%d", &n)
		if n <= 0 {
			return output{}, usagef("--sync-every must be a positive integer")
		}
		every = n
	}
	res, err := st.Sync(store.SyncOptions{Every: every, Force: p.boolean("force"), DryRun: p.boolean("dry-run"), Agent: strings.TrimSpace(p.str("agent"))})
	if err != nil {
		return output{}, err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "ahead %d, behind %d of origin/main (threshold %d)%s\n", res.Ahead, res.Behind, res.Every, drySuffix(res.DryRun))
	for _, a := range res.Actions {
		fmt.Fprintf(&b, "  %-5s %s\n", a.Action, a.Detail)
	}
	return output{fields: map[string]any{
		"dryRun": res.DryRun, "ahead": res.Ahead, "behind": res.Behind,
		"every": res.Every, "pushed": res.Pushed, "pulled": res.Pulled, "actions": res.Actions,
	}, table: b.String()}, nil
}

func drySuffix(dry bool) string {
	if dry {
		return " (dry run)"
	}
	return ""
}
