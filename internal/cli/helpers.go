package cli

import (
	"fmt"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/argon-oss/garnet/internal/routing"
	"github.com/argon-oss/garnet/internal/tasks"
)

// usageText is the top-level help.
const usageText = `garnet - agent workflow router over a git-backed JSON task store

usage: garnet [--store PATH] [--json] <command> [arguments] [flags]

Global flags (accepted before or after the command):
  --store PATH   task store clone (default $GARNET_STORE, then ~/.local/share/argon/hq)
  --json         machine-readable output on stdout
  -h, --help     show help

Commands:
  add, list, show, next, claim, renew, release, reclaim, block, unblock,
  review, done, cancel, ready, log, doctor, sync, version, help

Run "garnet help <command>" for flags and examples.
Exit codes: 0 success, 1 domain refusal, 2 usage error.
`

// commandHelp holds per-command usage text.
var commandHelp = map[string]string{
	"add": `usage: garnet add <title> [flags]

Create tasks/NNNN-slug.json in state inbox and commit it. String flags and
acceptance items are trimmed; blank values (or --accept items that are empty
after trimming) are usage errors, and duplicate acceptance items are dropped.

flags:
  --project P     project key (default from routing default_project)
  --area A        routing bucket, e.g. glyph/input
  --agent A       recommended agent id
  --priority P    P0..P3
  --size S        S, M or L
  --tag T         tag; repeatable, comma-separated values allowed
  --depends IDS   comma-separated task ids that must be done first
  --context TEXT  context; repeatable, joined by a blank line
  --accept ITEM   acceptance item; repeatable
  --store PATH, --json
`,
	"list": `usage: garnet list [--kind task|idea] [--state S] [--project P] [--agent A] [--json]

List documents from tasks/ and ideas/ in id order. --kind restricts the list
to tasks or ideas; without it both kinds are listed. Read-only.
`,
	"show": `usage: garnet show <id> [--json]

Show one document (task from tasks/ or idea from ideas/) by id. With --json
the stored document and its path are printed.
`,
	"next": `usage: garnet next [--project P] [--agent A] [--json]

Pick the first ready task whose dependencies are done, ordered by priority
(P0 first), created date, then id. Tasks with no routing rule and no explicit
agent are skipped and reported as "unrouted" on stderr.

flags:
  --project P   only consider tasks of this project
  --agent A     only consider tasks routed to this agent
  --store PATH, --json
`,
	"claim": `usage: garnet claim <id> --agent A [--lease 60m] [--force] [--json]

Atomically take a ready task: ready -> claimed, lease set. Refused with
wrong_state, lease_held or depends_unmet. A re-claim by the same agent with an
unexpired lease succeeds with alreadyClaimed=true and no commit.
Warns on stderr when A differs from the routed agent; --force silences it.
`,
	"renew": `usage: garnet renew <id> --agent A [--lease 60m] [--json]

Owner only. Extends leaseUntil from now; refused when the lease has expired
(run reclaim instead).
`,
	"release": `usage: garnet release <id> --agent A [--force] [--json]

Owner only (or "human" with --force): claimed -> ready, claim cleared.
`,
	"reclaim": `usage: garnet reclaim <id> [--agent A] [--json]

Returns a claimed task whose leaseUntil is in the past to ready for any
agent. Blocked tasks are not reclaimable. Agent defaults to "human".
`,
	"block": `usage: garnet block <id> --agent A [--force] "reason"

The id and reason go in either order. Owner (or "human" with --force):
claimed -> blocked keeping the owner; ready -> blocked. Requires a non-empty
reason (exit 2 otherwise). The reason is recorded in the commit subject and
the Reason trailer.
`,
	"unblock": `usage: garnet unblock <id> --agent A [--json]

blocked -> ready, claim cleared. The previous owner stays in the history.
`,
	"review": `usage: garnet review <id> --agent A [--branch B] [--worktree W] [--json]

Owner only: claimed -> review, lease cleared, claimedBy kept. --branch and
--worktree update artifacts when given; existing values are kept otherwise.
`,
	"done": `usage: garnet done <id> --agent A [--json]

review -> done, doneAt set to today, lease cleared. Any agent may record
completion; the reviewer goes into the Agent trailer.
`,
	"cancel": `usage: garnet cancel <id> --reason R [--agent A] [--json]

Any non-terminal document (task in tasks/ or idea in ideas/) -> cancelled.
Reason is required (exit 2 otherwise). The file stays in its directory; the
commit uses the task N: subject prefix and Task/Agent/State/Reason trailers.
`,
	"ready": `usage: garnet ready <id> [--agent A --area A --priority P --size S --accept ITEM] [--json]

Triage: inbox -> ready. Fields already on the task are kept unless overridden.
The result must have project, area, agent and at least one acceptance item.
`,
	"log": `usage: garnet log [<id>] [--json]

git log of commits touching tasks/ or ideas/ (or one document with an id),
newest first, parsed from the Task/Agent/State/Reason trailers.
`,
	"doctor": `usage: garnet doctor [--fix-lock | --init-gitconfig] [--json]

Report the store lock (holder and age), dirty working-tree files,
ahead/behind relative to origin/main and the effective git identity
(user.name/user.email and whether commit signing would run, honoring
$GARNET_GITCONFIG when set). --fix-lock removes the lock only when it is
older than 10 minutes. --init-gitconfig writes the default bot gitconfig
to $GARNET_GITCONFIG (else ~/.local/share/argon/gitconfig) only when the
file does not exist; it refuses to overwrite.
`,
	"sync": `usage: garnet sync [--sync-every N] [--force] [--dry-run] [--agent A] [--json]

Refuses on a dirty store. Fetches origin, pulls --rebase when behind, and
pushes when ahead >= N (default from routing.json defaults.sync_every, else 5)
or with --force. Takes the store lock for the duration of a real sync (a held
lock is a store_locked refusal, with --agent A recorded as the holder, default
human); --dry-run only reads refs and skips the lock.
Verifies origin/main is an ancestor of HEAD before pushing; never
force-pushes. --dry-run reports the plan without pulling or pushing.
`,
}

// NewTaskInput carries the flags of the add command.
type NewTaskInput struct {
	Title      string
	Project    string
	Area       string
	Agent      string
	Priority   string
	Size       string
	Tags       []string
	DependsOn  []int
	Context    []string
	Acceptance []string
	Now        time.Time
}

// BuildNewTask validates add inputs and constructs an inbox task with id 0
// (the store allocates the id under its lock). Missing project falls back to
// the policy default.
func BuildNewTask(in NewTaskInput, policy *routing.Policy) (*tasks.Task, error) {
	title := strings.TrimSpace(in.Title)
	if title == "" {
		return nil, usagef("add requires a non-empty title")
	}
	if strings.ContainsAny(title, "\r\n") {
		return nil, usagef("title must be a single line")
	}
	for _, p := range []string{in.Priority} {
		if p != "" && !validPriority(p) {
			return nil, usagef("invalid priority %q (want P0..P3)", p)
		}
	}
	if in.Size != "" && !validSize(in.Size) {
		return nil, usagef("invalid size %q (want S, M or L)", in.Size)
	}
	for _, d := range in.DependsOn {
		if d <= 0 {
			return nil, usagef("invalid dependency id %d", d)
		}
	}
	project := in.Project
	if project == "" {
		project = policy.DefaultProject()
	}
	if project == "" {
		return nil, usagef("add requires --project (or a default in routing.json)")
	}
	date := in.Now.UTC().Format(tasks.DateLayout)
	t := &tasks.Task{
		Schema:     tasks.SchemaVersion,
		ID:         1, // placeholder for validation; the store allocates the real id
		Title:      title,
		Kind:       tasks.KindTask,
		State:      tasks.StateInbox,
		Project:    project,
		Area:       in.Area,
		Agent:      in.Agent,
		Priority:   in.Priority,
		Size:       in.Size,
		Tags:       dedupe(in.Tags),
		DependsOn:  dedupeInts(in.DependsOn),
		Created:    date,
		Updated:    date,
		Context:    strings.Join(in.Context, "\n\n"),
		Acceptance: dedupe(in.Acceptance),
	}
	if err := tasks.Validate(t); err != nil {
		return nil, usagef("%v", err)
	}
	t.ID = 0
	return t, nil
}

func validPriority(p string) bool {
	for _, v := range tasks.Priorities {
		if v == p {
			return true
		}
	}
	return false
}

func validSize(s string) bool {
	for _, v := range tasks.Sizes {
		if v == s {
			return true
		}
	}
	return false
}

// nonBlank returns the elements of vals that have non-whitespace content.
func nonBlank(vals []string) []string {
	var out []string
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			out = append(out, v)
		}
	}
	return out
}

// acceptanceItems trims and dedupes --accept values. A value that is empty
// after trimming is a usage error rather than being dropped silently.
func acceptanceItems(vals []string) ([]string, error) {
	out := make([]string, 0, len(vals))
	for _, v := range vals {
		if strings.TrimSpace(v) == "" {
			return nil, usagef("--accept must not be blank")
		}
		out = append(out, strings.TrimSpace(v))
	}
	return dedupe(out), nil
}

func dedupe(in []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}

func dedupeInts(in []int) []int {
	var out []int
	seen := map[int]bool{}
	for _, n := range in {
		if seen[n] {
			continue
		}
		seen[n] = true
		out = append(out, n)
	}
	return out
}

// parseID parses a task id argument: a positive decimal integer with or
// without leading zeros.
func parseID(arg string) (int, error) {
	if arg == "" {
		return 0, usagef("a task id is required")
	}
	n := 0
	for _, r := range arg {
		if r < '0' || r > '9' {
			return 0, usagef("invalid task id %q", arg)
		}
		n = n*10 + int(r-'0')
		if n > 1_000_000_000 {
			return 0, usagef("invalid task id %q", arg)
		}
	}
	if n <= 0 {
		return 0, usagef("invalid task id %q", arg)
	}
	return n, nil
}

// parseLease parses a lease duration: a positive Go duration ("60m", "1h30m")
// or a bare number of minutes ("90").
func parseLease(v string) (time.Duration, error) {
	if v == "" {
		return 0, fmt.Errorf("lease must not be empty")
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		// Bare integers are minutes.
		allDigits := true
		for _, r := range v {
			if r < '0' || r > '9' {
				allDigits = false
				break
			}
		}
		if !allDigits {
			return 0, fmt.Errorf("invalid lease %q (examples: 60m, 1h30m, 90)", v)
		}
		mins, convErr := time.ParseDuration(v + "m")
		if convErr != nil {
			return 0, fmt.Errorf("invalid lease %q", v)
		}
		d = mins
	}
	if d <= 0 {
		return 0, fmt.Errorf("lease must be positive")
	}
	return d, nil
}

// formatTimestamp renders t as an RFC3339 UTC timestamp with seconds.
func formatTimestamp(t time.Time) string {
	return t.UTC().Truncate(time.Second).Format(tasks.TimeLayout)
}

// ago renders d as a compact human duration such as "3m12s" or "-2s".
func ago(d time.Duration) string {
	neg := d < 0
	if neg {
		d = -d
	}
	d = d.Round(time.Second)
	var s string
	switch {
	case d < time.Minute:
		s = fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		s = fmt.Sprintf("%dm%02ds", int(d.Minutes()), int(d.Seconds())%60)
	default:
		s = fmt.Sprintf("%dh%02dm", int(d.Hours()), int(d.Minutes())%60)
	}
	if neg {
		return "-" + s
	}
	return s
}

// taskRow is one row of the list table.
type taskRow struct {
	ID       int     `json:"id"`
	State    string  `json:"state"`
	Priority string  `json:"priority,omitempty"`
	Size     string  `json:"size,omitempty"`
	Project  string  `json:"project,omitempty"`
	Area     string  `json:"area,omitempty"`
	Agent    string  `json:"agent,omitempty"`
	Title    string  `json:"title"`
	Claimed  string  `json:"claimedBy,omitempty"`
	Lease    *string `json:"leaseUntil,omitempty"`
	Depends  []int   `json:"dependsOn,omitempty"`
	Created  string  `json:"created"`
	Path     string  `json:"path,omitempty"`
}

func rowOf(t *tasks.Task, path string) taskRow {
	return taskRow{
		ID: t.ID, State: string(t.State), Priority: t.Priority, Size: t.Size,
		Project: t.Project, Area: t.Area, Agent: t.Agent, Title: t.Title,
		Claimed: t.ClaimedByID(), Lease: t.LeaseUntil, Depends: t.DependsOn,
		Created: t.Created, Path: path,
	}
}

// writeTable renders rows aligned with a tabwriter.
func writeTable(header []string, rows [][]string) string {
	var b strings.Builder
	tw := tabwriter.NewWriter(&b, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, strings.Join(header, "\t"))
	for _, r := range rows {
		fmt.Fprintln(tw, strings.Join(r, "\t"))
	}
	_ = tw.Flush()
	return b.String()
}

// parseCSV splits a flag value on commas, trimming spaces and dropping empty
// items.
func parseCSV(v string) []string {
	var out []string
	for _, part := range strings.Split(v, ",") {
		part = strings.TrimSpace(part)
		if part != "" {
			out = append(out, part)
		}
	}
	return out
}

// parseIDList parses comma-separated task ids, accepting "1,2" and "1, 2".
func parseIDList(v string) ([]int, error) {
	if strings.TrimSpace(v) == "" {
		return nil, nil
	}
	var out []int
	for _, part := range strings.Split(v, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		n, err := parseID(part)
		if err != nil {
			return nil, usagef("invalid id %q in --depends", part)
		}
		out = append(out, n)
	}
	return out, nil
}

// requireAgent validates the --agent flag.
func requireAgent(p *parsed, cmd string) (string, error) {
	a := strings.TrimSpace(p.str("agent"))
	if a == "" {
		return "", usagef("%s requires --agent", cmd)
	}
	if strings.ContainsAny(a, " \t\r\n") {
		return "", usagef("--agent must be a single word")
	}
	return a, nil
}

// leaseOrDefault parses --lease or falls back to the policy default.
func leaseOrDefault(p *parsed, policy *routing.Policy) (time.Duration, error) {
	if v := p.str("lease"); v != "" {
		return parseLease(v)
	}
	return policy.LeaseDuration(), nil
}

// leaseFlagDef is shared by claim and renew.
var leaseFlagDef = flagDef{name: "lease", kind: flagDuration}
