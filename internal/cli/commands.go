package cli

import (
	"fmt"
	"strings"

	"github.com/argon-oss/garnet/internal/routing"
	"github.com/argon-oss/garnet/internal/store"
	"github.com/argon-oss/garnet/internal/tasks"
)

// addFlags are the flags of the add command.
var addFlags = []flagDef{
	{name: "project", kind: flagString, value: "P"},
	{name: "area", kind: flagString, value: "A"},
	{name: "agent", kind: flagString, value: "A"},
	{name: "priority", kind: flagString, value: "P"},
	{name: "size", kind: flagString, value: "S"},
	{name: "tag", kind: flagStringSlice, repeat: true},
	{name: "depends", kind: flagString, value: "IDS"},
	{name: "context", kind: flagStringSlice, repeat: true},
	{name: "accept", kind: flagStringSlice, repeat: true},
}

func (s *Service) cmdAdd(args []string, g globals) (output, error) {
	pos, p, err := parseArgs(args, addFlags)
	if err != nil {
		return output{}, err
	}
	if len(pos) == 0 {
		return output{}, usagef("add requires a title")
	}
	title := strings.Join(pos, " ")
	if strings.TrimSpace(title) == "" {
		return output{}, usagef("add requires a non-empty title")
	}
	st, policy, err := s.openStoreWithPolicy(g)
	if err != nil {
		return output{}, err
	}
	var depends []int
	for _, v := range p.all("depends") {
		ids, err := parseIDList(v)
		if err != nil {
			return output{}, err
		}
		depends = append(depends, ids...)
	}
	var tags []string
	for _, v := range p.all("tag") {
		tags = append(tags, parseCSV(v)...)
	}
	in := NewTaskInput{
		Title: title, Project: p.str("project"), Area: p.str("area"), Agent: p.str("agent"),
		Priority: p.str("priority"), Size: p.str("size"), Tags: tags, DependsOn: depends,
		Context: p.all("context"), Acceptance: p.all("accept"), Now: s.now(),
	}
	task, err := BuildNewTask(in, policy)
	if err != nil {
		return output{}, err
	}
	created, rel, err := st.Create(task, tasks.HumanActor)
	if err != nil {
		return output{}, err
	}
	table := writeTable(
		[]string{"ID", "STATE", "PROJECT", "TITLE"},
		[][]string{{fmt.Sprint(created.ID), string(created.State), created.Project, created.Title}},
	)
	return output{fields: map[string]any{"task": created, "path": rel}, table: table + rel + "\n"}, nil
}

func (s *Service) cmdList(args []string, g globals) (output, error) {
	names := []flagDef{
		{name: "state", kind: flagString, value: "S"},
		{name: "project", kind: flagString, value: "P"},
		{name: "agent", kind: flagString, value: "A"},
	}
	pos, p, err := parseArgs(args, names)
	if err != nil {
		return output{}, err
	}
	if len(pos) > 0 {
		return output{}, usagef("list takes no positional arguments, got %q", pos[0])
	}
	if v := p.str("state"); v != "" && !tasks.State(v).Valid() {
		return output{}, usagef("invalid state %q", v)
	}
	st, err := s.openStore(g)
	if err != nil {
		return output{}, err
	}
	files, listErr := st.ListTaskFiles()
	stateFilter, projectFilter, agentFilter := p.str("state"), p.str("project"), p.str("agent")
	rows := []taskRow{}
	for _, f := range files {
		t := f.Task
		if stateFilter != "" && string(t.State) != stateFilter {
			continue
		}
		if projectFilter != "" && t.Project != projectFilter {
			continue
		}
		if agentFilter != "" && t.Agent != agentFilter && t.ClaimedByID() != agentFilter {
			continue
		}
		rows = append(rows, rowOf(t, f.Path))
	}
	if listErr != nil {
		// Report the invalid files and fail: list must not hide a task that
		// does not parse. In table mode the runner prints the error.
		return output{}, listErr
	}
	tableRows := make([][]string, 0, len(rows))
	for _, r := range rows {
		tableRows = append(tableRows, []string{
			fmt.Sprintf("%04d", r.ID), r.State, r.Priority, r.Size, r.Area, r.Agent, r.Title,
		})
	}
	table := writeTable([]string{"ID", "STATE", "PRI", "SIZE", "AREA", "AGENT", "TITLE"}, tableRows)
	// Attach the parsed document so JSON consumers get full tasks too.
	tasksByRow := make([]*tasks.Task, 0, len(rows))
	byPath := map[string]*tasks.Task{}
	for _, f := range files {
		byPath[f.Path] = f.Task
	}
	for _, r := range rows {
		tasksByRow = append(tasksByRow, byPath[r.Path])
	}
	return output{fields: map[string]any{"tasks": tasksByRow, "count": len(tasksByRow)}, table: table}, nil
}

func (s *Service) cmdShow(args []string, g globals) (output, error) {
	pos, _, err := parseArgs(args, nil)
	if err != nil {
		return output{}, err
	}
	if len(pos) != 1 {
		return output{}, usagef("show requires exactly one task id")
	}
	id, err := parseID(pos[0])
	if err != nil {
		return output{}, err
	}
	st, err := s.openStore(g)
	if err != nil {
		return output{}, err
	}
	task, rel, err := st.LoadTask(id)
	if err != nil {
		return output{}, err
	}
	if g.json {
		return output{fields: map[string]any{"task": task}}, nil
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s  %s\n", tasks.Describe(task), rel)
	fmt.Fprintf(&b, "title:    %s\n", task.Title)
	fmt.Fprintf(&b, "project:  %s\n", orDash(task.Project))
	fmt.Fprintf(&b, "area:     %s\n", orDash(task.Area))
	fmt.Fprintf(&b, "agent:    %s\n", orDash(task.Agent))
	fmt.Fprintf(&b, "priority: %s\n", orDash(task.Priority))
	fmt.Fprintf(&b, "size:     %s\n", orDash(task.Size))
	if len(task.Tags) > 0 {
		fmt.Fprintf(&b, "tags:     %s\n", strings.Join(task.Tags, ", "))
	}
	if len(task.DependsOn) > 0 {
		fmt.Fprintf(&b, "depends:  %s\n", formatIDs(task.DependsOn))
	}
	if task.ClaimedBy != nil {
		fmt.Fprintf(&b, "claimed:  %s at %s until %s\n", *task.ClaimedBy, deref(task.ClaimedAt), deref(task.LeaseUntil))
	}
	fmt.Fprintf(&b, "created:  %s  updated: %s\n", task.Created, task.Updated)
	if task.DoneAt != nil {
		fmt.Fprintf(&b, "doneAt:   %s\n", *task.DoneAt)
	}
	if task.Context != "" {
		fmt.Fprintf(&b, "\ncontext:\n  %s\n", strings.ReplaceAll(task.Context, "\n", "\n  "))
	}
	if len(task.Acceptance) > 0 {
		b.WriteString("\nacceptance:\n")
		for _, a := range task.Acceptance {
			fmt.Fprintf(&b, "  - %s\n", a)
		}
	}
	if task.Artifacts != nil {
		fmt.Fprintf(&b, "\nartifacts: branch=%s worktree=%s commits=%d pr=%s\n",
			orDash(deref(task.Artifacts.Branch)), orDash(deref(task.Artifacts.Worktree)),
			len(task.Artifacts.Commits), orDash(deref(task.Artifacts.PR)))
	}
	return output{table: b.String()}, nil
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func formatIDs(ids []int) string {
	parts := make([]string, len(ids))
	for i, id := range ids {
		parts[i] = fmt.Sprint(id)
	}
	return strings.Join(parts, ", ")
}

// claimFlags are the flags of the claim command.
var claimFlags = []flagDef{
	{name: "agent", kind: flagString, value: "A"},
	leaseFlagDef,
	{name: "force", kind: flagBool},
}

func (s *Service) cmdClaim(args []string, g globals) (output, error) {
	pos, p, err := parseArgs(args, claimFlags)
	if err != nil {
		return output{}, err
	}
	if len(pos) != 1 {
		return output{}, usagef("claim requires exactly one task id")
	}
	id, err := parseID(pos[0])
	if err != nil {
		return output{}, err
	}
	agent, err := requireAgent(p, "claim")
	if err != nil {
		return output{}, err
	}
	st, policy, err := s.openStoreWithPolicy(g)
	if err != nil {
		return output{}, err
	}
	lease, err := leaseOrDefault(p, policy)
	if err != nil {
		return output{}, usagef("--lease: %v", err)
	}

	// Warn when the claiming agent differs from the routed one; the claim
	// still proceeds (a human may override), and --force silences it. An
	// unreadable task is left for Update to report.
	if current, _, loadErr := st.LoadTask(id); loadErr == nil && !p.boolean("force") &&
		current.State == tasks.StateReady {
		if res := policy.Resolve(current); res.Routed && res.Agent != agent {
			s.warn("warning: task %d is routed to %s (rule %s); claiming as %s (use --force to silence)", id, res.Agent, ruleName(res), agent)
		}
	}

	now := s.now()
	var already bool
	stored, err := st.Update(id, store.CommitSpec{
		Agent: agent,
		SubjectFunc: func(_, n *tasks.Task) string {
			return fmt.Sprintf("claim by %s (lease %s)", agent, deref(n.LeaseUntil))
		},
	}, func(t *tasks.Task) (*tasks.Task, bool, error) {
		var depErr error
		n, wasAlready, err := tasks.Claim(t, agent, now, lease, func(dep int) bool {
			done, derr := st.TaskDone(dep)
			if derr != nil {
				depErr = derr
				return false
			}
			return done
		})
		if depErr != nil {
			return nil, false, fmt.Errorf("claim %d: check dependency: %w", id, depErr)
		}
		already = wasAlready
		return n, !wasAlready, err
	})
	if err != nil {
		return output{}, fmt.Errorf("claim %d: %w", id, err)
	}
	table := fmt.Sprintf("task %d claimed by %s until %s\n", stored.ID, stored.ClaimedByID(), deref(stored.LeaseUntil))
	if already {
		table = fmt.Sprintf("task %d already claimed by %s until %s\n", stored.ID, stored.ClaimedByID(), deref(stored.LeaseUntil))
	}
	return output{
		fields: map[string]any{"task": stored, "alreadyClaimed": already, "leaseUntil": deref(stored.LeaseUntil)},
		table:  table,
	}, nil
}

func ruleName(res routing.Resolution) string {
	if res.Rule != "" {
		return res.Rule
	}
	return "explicit"
}

// renewFlags are the flags of the renew command.
var renewFlags = []flagDef{
	{name: "agent", kind: flagString, value: "A"},
	leaseFlagDef,
}

func (s *Service) cmdRenew(args []string, g globals) (output, error) {
	pos, p, err := parseArgs(args, renewFlags)
	if err != nil {
		return output{}, err
	}
	if len(pos) != 1 {
		return output{}, usagef("renew requires exactly one task id")
	}
	id, err := parseID(pos[0])
	if err != nil {
		return output{}, err
	}
	agent, err := requireAgent(p, "renew")
	if err != nil {
		return output{}, err
	}
	st, policy, err := s.openStoreWithPolicy(g)
	if err != nil {
		return output{}, err
	}
	lease, err := leaseOrDefault(p, policy)
	if err != nil {
		return output{}, usagef("--lease: %v", err)
	}
	now := s.now()
	stored, err := st.Update(id, store.CommitSpec{
		Agent: agent,
		SubjectFunc: func(_, n *tasks.Task) string {
			return fmt.Sprintf("renew by %s (lease %s)", agent, deref(n.LeaseUntil))
		},
	}, func(t *tasks.Task) (*tasks.Task, bool, error) {
		n, err := tasks.Renew(t, agent, now, lease)
		return n, true, err
	})
	if err != nil {
		return output{}, fmt.Errorf("renew %d: %w", id, err)
	}
	return output{
		fields: map[string]any{"task": stored, "leaseUntil": deref(stored.LeaseUntil)},
		table:  fmt.Sprintf("task %d lease renewed until %s\n", stored.ID, deref(stored.LeaseUntil)),
	}, nil
}

// releaseFlags are the flags of the release command.
var releaseFlags = []flagDef{
	{name: "agent", kind: flagString, value: "A"},
	{name: "force", kind: flagBool},
}

func (s *Service) cmdRelease(args []string, g globals) (output, error) {
	pos, p, err := parseArgs(args, releaseFlags)
	if err != nil {
		return output{}, err
	}
	if len(pos) != 1 {
		return output{}, usagef("release requires exactly one task id")
	}
	id, err := parseID(pos[0])
	if err != nil {
		return output{}, err
	}
	agent, err := requireAgent(p, "release")
	if err != nil {
		return output{}, err
	}
	force := p.boolean("force")
	st, err := s.openStore(g)
	if err != nil {
		return output{}, err
	}
	now := s.now()
	stored, err := st.Update(id, store.CommitSpec{
		Agent: agent,
		SubjectFunc: func(prev, _ *tasks.Task) string {
			return fmt.Sprintf("release by %s (was claimed by %s)", agent, ownerLabel(prev))
		},
	}, func(t *tasks.Task) (*tasks.Task, bool, error) {
		n, err := tasks.Release(t, agent, force, now)
		return n, true, err
	})
	if err != nil {
		return output{}, fmt.Errorf("release %d: %w", id, err)
	}
	return output{
		fields: map[string]any{"task": stored},
		table:  fmt.Sprintf("task %d released to ready\n", stored.ID),
	}, nil
}

func ownerLabel(t *tasks.Task) string {
	if t.ClaimedBy == nil {
		return "none"
	}
	return *t.ClaimedBy
}

// reclaimFlags are the flags of the reclaim command.
var reclaimFlags = []flagDef{
	{name: "agent", kind: flagString, value: "A"},
}

func (s *Service) cmdReclaim(args []string, g globals) (output, error) {
	pos, p, err := parseArgs(args, reclaimFlags)
	if err != nil {
		return output{}, err
	}
	if len(pos) != 1 {
		return output{}, usagef("reclaim requires exactly one task id")
	}
	id, err := parseID(pos[0])
	if err != nil {
		return output{}, err
	}
	agent := strings.TrimSpace(p.str("agent"))
	if agent == "" {
		agent = tasks.HumanActor
	}
	st, err := s.openStore(g)
	if err != nil {
		return output{}, err
	}
	now := s.now()
	var previous string
	stored, err := st.Update(id, store.CommitSpec{
		Agent:       agent,
		SubjectFunc: func(_, _ *tasks.Task) string { return fmt.Sprintf("reclaim by %s (previous %s)", agent, previous) },
	}, func(t *tasks.Task) (*tasks.Task, bool, error) {
		n, prev, err := tasks.Reclaim(t, now)
		previous = prev
		return n, true, err
	})
	if err != nil {
		return output{}, fmt.Errorf("reclaim %d: %w", id, err)
	}
	return output{
		fields: map[string]any{"task": stored, "previous": previous},
		table:  fmt.Sprintf("task %d reclaimed from %s\n", stored.ID, previous),
	}, nil
}

// blockFlags are the flags of the block command.
var blockFlags = []flagDef{
	{name: "agent", kind: flagString, value: "A"},
	{name: "force", kind: flagBool},
}

func (s *Service) cmdBlock(args []string, g globals) (output, error) {
	pos, p, err := parseArgs(args, blockFlags)
	if err != nil {
		return output{}, err
	}
	id, reason, err := positionalIDAndReason(pos, "block")
	if err != nil {
		return output{}, err
	}
	agent, err := requireAgent(p, "block")
	if err != nil {
		return output{}, err
	}
	reason = strings.Join(strings.Fields(reason), " ")
	if strings.TrimSpace(reason) == "" {
		return output{}, usagef("block requires a non-empty reason")
	}
	force := p.boolean("force")
	st, err := s.openStore(g)
	if err != nil {
		return output{}, err
	}
	now := s.now()
	stored, err := st.Update(id, store.CommitSpec{
		Agent:   agent,
		Subject: fmt.Sprintf("block by %s: %s", agent, reason),
		Reason:  reason,
	}, func(t *tasks.Task) (*tasks.Task, bool, error) {
		n, err := tasks.Block(t, agent, reason, force, now)
		return n, true, err
	})
	if err != nil {
		return output{}, fmt.Errorf("block %d: %w", id, err)
	}
	return output{
		fields: map[string]any{"task": stored, "reason": reason},
		table:  fmt.Sprintf("task %d blocked: %s\n", stored.ID, reason),
	}, nil
}

// positionalIDAndReason parses "<id> <reason...>", accepting either order of
// the id and the reason words.
func positionalIDAndReason(pos []string, cmd string) (int, string, error) {
	if len(pos) == 0 {
		return 0, "", usagef("%s requires a task id and a reason", cmd)
	}
	id, err := parseID(pos[0])
	if err != nil {
		return 0, "", err
	}
	if len(pos) < 2 {
		return 0, "", usagef("%s requires a non-empty reason", cmd)
	}
	return id, strings.Join(pos[1:], " "), nil
}

func (s *Service) cmdUnblock(args []string, g globals) (output, error) {
	pos, p, err := parseArgs(args, []flagDef{{name: "agent", kind: flagString, value: "A"}})
	if err != nil {
		return output{}, err
	}
	if len(pos) != 1 {
		return output{}, usagef("unblock requires exactly one task id")
	}
	id, err := parseID(pos[0])
	if err != nil {
		return output{}, err
	}
	agent, err := requireAgent(p, "unblock")
	if err != nil {
		return output{}, err
	}
	st, err := s.openStore(g)
	if err != nil {
		return output{}, err
	}
	now := s.now()
	stored, err := st.Update(id, store.CommitSpec{
		Agent: agent,
		SubjectFunc: func(prev, _ *tasks.Task) string {
			return fmt.Sprintf("unblock by %s (was owned by %s)", agent, ownerLabel(prev))
		},
	}, func(t *tasks.Task) (*tasks.Task, bool, error) {
		n, err := tasks.Unblock(t, now)
		return n, true, err
	})
	if err != nil {
		return output{}, fmt.Errorf("unblock %d: %w", id, err)
	}
	return output{
		fields: map[string]any{"task": stored},
		table:  fmt.Sprintf("task %d unblocked to ready\n", stored.ID),
	}, nil
}

// readyFlags are the flags of the triage command.
var readyFlags = []flagDef{
	{name: "agent", kind: flagString, value: "A"},
	{name: "area", kind: flagString, value: "A"},
	{name: "priority", kind: flagString, value: "P"},
	{name: "size", kind: flagString, value: "S"},
	{name: "accept", kind: flagStringSlice, repeat: true},
}

func (s *Service) cmdReady(args []string, g globals) (output, error) {
	pos, p, err := parseArgs(args, readyFlags)
	if err != nil {
		return output{}, err
	}
	if len(pos) != 1 {
		return output{}, usagef("ready requires exactly one task id")
	}
	id, err := parseID(pos[0])
	if err != nil {
		return output{}, err
	}
	if v := p.str("priority"); v != "" && !validPriority(v) {
		return output{}, usagef("invalid priority %q (want P0..P3)", v)
	}
	if v := p.str("size"); v != "" && !validSize(v) {
		return output{}, usagef("invalid size %q (want S, M or L)", v)
	}
	agent := strings.TrimSpace(p.str("agent"))
	if agent == "" {
		agent = tasks.HumanActor
	}
	st, err := s.openStore(g)
	if err != nil {
		return output{}, err
	}
	now := s.now()
	stored, err := st.Update(id, store.CommitSpec{
		Agent:       agent,
		SubjectFunc: func(_, n *tasks.Task) string { return fmt.Sprintf("ready by %s", agent) },
	}, func(t *tasks.Task) (*tasks.Task, bool, error) {
		n, err := tasks.Promote(t, p.str("agent"), p.str("area"), p.str("priority"), p.str("size"), p.all("accept"), now)
		return n, true, err
	})
	if err != nil {
		return output{}, fmt.Errorf("ready %d: %w", id, err)
	}
	return output{
		fields: map[string]any{"task": stored},
		table:  fmt.Sprintf("task %d is ready\n", stored.ID),
	}, nil
}

// reviewFlags are the flags of the review command.
var reviewFlags = []flagDef{
	{name: "agent", kind: flagString, value: "A"},
	{name: "branch", kind: flagString, value: "B"},
	{name: "worktree", kind: flagString, value: "W"},
}

func (s *Service) cmdReview(args []string, g globals) (output, error) {
	pos, p, err := parseArgs(args, reviewFlags)
	if err != nil {
		return output{}, err
	}
	if len(pos) != 1 {
		return output{}, usagef("review requires exactly one task id")
	}
	id, err := parseID(pos[0])
	if err != nil {
		return output{}, err
	}
	agent, err := requireAgent(p, "review")
	if err != nil {
		return output{}, err
	}
	st, err := s.openStore(g)
	if err != nil {
		return output{}, err
	}
	now := s.now()
	branch, worktree := p.str("branch"), p.str("worktree")
	stored, err := st.Update(id, store.CommitSpec{
		Agent:       agent,
		SubjectFunc: func(_, _ *tasks.Task) string { return fmt.Sprintf("review by %s", agent) },
	}, func(t *tasks.Task) (*tasks.Task, bool, error) {
		n, err := tasks.Review(t, agent, branch, worktree, now)
		return n, true, err
	})
	if err != nil {
		return output{}, fmt.Errorf("review %d: %w", id, err)
	}
	return output{
		fields: map[string]any{"task": stored},
		table:  fmt.Sprintf("task %d is in review\n", stored.ID),
	}, nil
}

func (s *Service) cmdDone(args []string, g globals) (output, error) {
	pos, p, err := parseArgs(args, []flagDef{{name: "agent", kind: flagString, value: "A"}})
	if err != nil {
		return output{}, err
	}
	if len(pos) != 1 {
		return output{}, usagef("done requires exactly one task id")
	}
	id, err := parseID(pos[0])
	if err != nil {
		return output{}, err
	}
	agent, err := requireAgent(p, "done")
	if err != nil {
		return output{}, err
	}
	st, err := s.openStore(g)
	if err != nil {
		return output{}, err
	}
	now := s.now()
	stored, err := st.Update(id, store.CommitSpec{
		Agent:       agent,
		SubjectFunc: func(_, _ *tasks.Task) string { return fmt.Sprintf("done by %s", agent) },
	}, func(t *tasks.Task) (*tasks.Task, bool, error) {
		n, err := tasks.Done(t, agent, now)
		return n, true, err
	})
	if err != nil {
		return output{}, fmt.Errorf("done %d: %w", id, err)
	}
	return output{
		fields: map[string]any{"task": stored},
		table:  fmt.Sprintf("task %d is done (%s)\n", stored.ID, deref(stored.DoneAt)),
	}, nil
}

// cancelFlags are the flags of the cancel command.
var cancelFlags = []flagDef{
	{name: "reason", kind: flagString, value: "R"},
	{name: "agent", kind: flagString, value: "A"},
}

func (s *Service) cmdCancel(args []string, g globals) (output, error) {
	pos, p, err := parseArgs(args, cancelFlags)
	if err != nil {
		return output{}, err
	}
	id, reason, err := splitReasonAndID(pos, p, "cancel")
	if err != nil {
		return output{}, err
	}
	agent := strings.TrimSpace(p.str("agent"))
	if agent == "" {
		agent = tasks.HumanActor
	}
	st, err := s.openStore(g)
	if err != nil {
		return output{}, err
	}
	now := s.now()
	stored, err := st.Update(id, store.CommitSpec{
		Agent: agent,
		SubjectFunc: func(prev, _ *tasks.Task) string {
			return fmt.Sprintf("cancel by %s (was %s): %s", agent, prev.State, reason)
		},
		Reason: reason,
	}, func(t *tasks.Task) (*tasks.Task, bool, error) {
		n, err := tasks.Cancel(t, reason, now)
		return n, true, err
	})
	if err != nil {
		return output{}, fmt.Errorf("cancel %d: %w", id, err)
	}
	return output{
		fields: map[string]any{"task": stored, "reason": reason},
		table:  fmt.Sprintf("task %d cancelled: %s\n", stored.ID, reason),
	}, nil
}

// splitReasonAndID accepts either "<id> --reason R" or "<id> <reason...>".
// Reason words are collapsed; a missing or blank reason is a usage error.
func splitReasonAndID(pos []string, p *parsed, cmd string) (int, string, error) {
	if len(pos) == 0 {
		return 0, "", usagef("%s requires a task id", cmd)
	}
	id, err := parseID(pos[0])
	if err != nil {
		return 0, "", err
	}
	var reason string
	if p.has("reason") {
		if len(pos) > 1 {
			return 0, "", usagef("%s: unexpected argument %q after --reason", cmd, pos[1])
		}
		reason = p.str("reason")
	} else {
		reason = strings.Join(pos[1:], " ")
	}
	reason = strings.Join(strings.Fields(reason), " ")
	if reason == "" {
		return 0, "", usagef("%s requires a non-empty reason (--reason R)", cmd)
	}
	return id, reason, nil
}
