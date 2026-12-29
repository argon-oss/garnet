package tasks

import (
	"fmt"
	"strings"
	"time"
)

// DefaultLease is the lease duration used when the caller does not pass one.
const DefaultLease = 60 * time.Minute

// HumanActor is the agent name recorded for human-driven operations.
const HumanActor = "human"

// ErrReasonRequired is returned by operations that demand a non-empty reason.
var ErrReasonRequired = Errorf(CodeUsage, "a non-empty reason is required")

// DoneFunc reports whether the task with the given id is in state done.
// Missing tasks report false.
type DoneFunc func(id int) bool

// Prepare returns t with the canonical empty slices and artifacts in place.
// It is used after decoding to keep output stable.
func Prepare(t *Task) *Task {
	c := t.Clone()
	c.normalize()
	return c
}

func formatUTC(t time.Time) string { return t.UTC().Truncate(time.Second).Format(TimeLayout) }

func dateOf(t time.Time) string { return t.UTC().Format(DateLayout) }

func trimReason(reason string) string { return strings.TrimSpace(reason) }

func setClaim(t *Task, agent string, now time.Time, lease time.Duration, state State) {
	t.State = state
	t.ClaimedBy = CloneString(agent)
	t.ClaimedAt = CloneString(formatUTC(now))
	t.LeaseUntil = CloneString(formatUTC(now.Add(lease)))
}

func clearClaim(t *Task) {
	t.ClaimedBy = nil
	t.ClaimedAt = nil
	t.LeaseUntil = nil
}

// Claim moves a ready task to claimed. It refuses unless the task is ready,
// unclaimed, every dependency is done and the lease is positive. When the
// task is already claimed by agent with an unexpired lease it returns
// already=true and no changes (idempotent re-claim). An expired lease held by
// agent is still refused; reclaim is the only way out.
func Claim(t *Task, agent string, now time.Time, lease time.Duration, done DoneFunc) (updated *Task, already bool, err error) {
	if strings.TrimSpace(agent) == "" {
		return nil, false, Errorf(CodeUsage, "agent is required")
	}
	if lease <= 0 {
		return nil, false, Errorf(CodeUsage, "lease must be positive")
	}
	if t.Kind != KindTask {
		return nil, false, Errorf(CodeWrongState, "task %d is an idea; ideas are never claimed (only cancel applies)", t.ID)
	}
	now = now.UTC().Truncate(time.Second)
	switch t.State {
	case StateClaimed:
		if t.ClaimedByID() != agent {
			return nil, false, Errorf(CodeLeaseHeld, "task %d is already claimed by %s until %s", t.ID, t.ClaimedByID(), deref(t.LeaseUntil))
		}
		if !now.Before(t.LeaseExpiry()) {
			return nil, false, Errorf(CodeLeaseHeld, "task %d lease of %s expired at %s; run reclaim", t.ID, agent, deref(t.LeaseUntil))
		}
		return Prepare(t), true, nil
	case StateReady:
	default:
		return nil, false, Errorf(CodeWrongState, "task %d is %s; claim requires ready", t.ID, t.State)
	}
	if t.ClaimedBy != nil {
		return nil, false, Errorf(CodeWrongState, "task %d is ready but still has claimedBy %s", t.ID, *t.ClaimedBy)
	}
	if done != nil {
		var unmet []int
		for _, dep := range t.DependsOn {
			if !done(dep) {
				unmet = append(unmet, dep)
			}
		}
		if len(unmet) > 0 {
			return nil, false, Errorf(CodeDependsUnmet, "task %d depends on unfinished tasks %v", t.ID, unmet)
		}
	}
	c := Prepare(t)
	setClaim(c, agent, now, lease, StateClaimed)
	c.Updated = dateOf(now)
	return c, false, nil
}

// Renew extends the lease of a claimed task. Only the current owner may
// renew, and only while the lease has not expired.
func Renew(t *Task, agent string, now time.Time, lease time.Duration) (*Task, error) {
	if strings.TrimSpace(agent) == "" {
		return nil, Errorf(CodeUsage, "agent is required")
	}
	if lease <= 0 {
		return nil, Errorf(CodeUsage, "lease must be positive")
	}
	if t.State != StateClaimed {
		return nil, Errorf(CodeWrongState, "task %d is %s; renew requires claimed", t.ID, t.State)
	}
	if t.ClaimedByID() != agent {
		return nil, Errorf(CodeNotOwner, "task %d is claimed by %s, not %s", t.ID, t.ClaimedByID(), agent)
	}
	now = now.UTC().Truncate(time.Second)
	if !now.Before(t.LeaseExpiry()) {
		return nil, Errorf(CodeLeaseHeld, "lease of %s on task %d expired at %s; run reclaim", agent, t.ID, deref(t.LeaseUntil))
	}
	c := Prepare(t)
	c.LeaseUntil = CloneString(formatUTC(now.Add(lease)))
	c.Updated = dateOf(now)
	return c, nil
}

// Release returns a claimed task to ready and clears its claim. The owner may
// always release; another agent may release only with force and must be the
// human actor.
func Release(t *Task, agent string, force bool, now time.Time) (*Task, error) {
	if strings.TrimSpace(agent) == "" {
		return nil, Errorf(CodeUsage, "agent is required")
	}
	if t.State != StateClaimed {
		return nil, Errorf(CodeWrongState, "task %d is %s; release requires claimed", t.ID, t.State)
	}
	if t.ClaimedByID() != agent && !(force && agent == HumanActor) {
		return nil, Errorf(CodeNotOwner, "task %d is claimed by %s, not %s", t.ID, t.ClaimedByID(), agent)
	}
	c := Prepare(t)
	clearClaim(c)
	c.State = StateReady
	c.Updated = dateOf(now)
	return c, nil
}

// Reclaim resets a claimed task whose lease has expired back to ready for
// any agent. It returns the previous owner so the caller can record it in the
// commit message. It does not clear blocked tasks.
func Reclaim(t *Task, now time.Time) (updated *Task, previous string, err error) {
	if t.State != StateClaimed {
		return nil, "", Errorf(CodeWrongState, "task %d is %s; reclaim requires a claimed task with an expired lease", t.ID, t.State)
	}
	now = now.UTC().Truncate(time.Second)
	if now.Before(t.LeaseExpiry()) {
		return nil, "", Errorf(CodeLeaseActive, "lease of %s on task %d is active until %s", t.ClaimedByID(), t.ID, deref(t.LeaseUntil))
	}
	c := Prepare(t)
	previous = t.ClaimedByID()
	clearClaim(c)
	c.State = StateReady
	c.Updated = dateOf(now)
	return c, previous, nil
}

// Block moves a claimed or ready task to blocked. The reason is mandatory.
// The owner (or the human actor with force) may block a claimed task; any
// agent may block a ready task. A claimed task keeps its owner, a ready task
// stays unclaimed, and the lease is always cleared.
func Block(t *Task, agent, reason string, force bool, now time.Time) (*Task, error) {
	if strings.TrimSpace(agent) == "" {
		return nil, Errorf(CodeUsage, "agent is required")
	}
	reason = trimReason(reason)
	if reason == "" {
		return nil, ErrReasonRequired
	}
	switch t.State {
	case StateClaimed:
		if t.ClaimedByID() != agent && !(force && agent == HumanActor) {
			return nil, Errorf(CodeNotOwner, "task %d is claimed by %s, not %s", t.ID, t.ClaimedByID(), agent)
		}
		c := Prepare(t)
		c.State = StateBlocked
		c.LeaseUntil = nil
		c.Updated = dateOf(now)
		return c, nil
	case StateReady:
		c := Prepare(t)
		c.State = StateBlocked
		c.LeaseUntil = nil
		c.Updated = dateOf(now)
		return c, nil
	default:
		return nil, Errorf(CodeWrongState, "task %d is %s; block requires claimed or ready", t.ID, t.State)
	}
}

// Unblock moves a blocked task back to ready and clears its claim.
func Unblock(t *Task, now time.Time) (*Task, error) {
	if t.State != StateBlocked {
		return nil, Errorf(CodeWrongState, "task %d is %s; unblock requires blocked", t.ID, t.State)
	}
	c := Prepare(t)
	clearClaim(c)
	c.State = StateReady
	c.Updated = dateOf(now)
	return c, nil
}

// Promote moves an inbox task to ready, filling in the routing fields the
// caller supplies. Fields already set on the task are kept when the argument
// is empty. The task must satisfy the ready invariants afterwards.
func Promote(t *Task, agent, area, priority, size string, acceptance []string, now time.Time) (*Task, error) {
	if t.State != StateInbox {
		return nil, Errorf(CodeWrongState, "task %d is %s; ready requires inbox", t.ID, t.State)
	}
	c := Prepare(t)
	if area != "" {
		c.Area = area
	}
	if agent != "" {
		c.Agent = agent
	}
	if priority != "" {
		c.Priority = priority
	}
	if size != "" {
		c.Size = size
	}
	if len(acceptance) > 0 {
		c.Acceptance = append([]string(nil), acceptance...)
	}
	c.State = StateReady
	c.Updated = dateOf(now)
	if c.Kind != KindTask {
		return nil, Errorf(CodeWrongState, "task %d is an idea; ideas cannot become ready", t.ID)
	}
	if err := Validate(c); err != nil {
		return nil, Errorf(CodeWrongState, "task %d cannot become ready: %v", t.ID, err)
	}
	return c, nil
}

// Review moves a claimed task to review on behalf of its owner. The lease is
// cleared, claimedBy is kept, and branch/worktree are written to artifacts
// when supplied.
func Review(t *Task, agent, branch, worktree string, now time.Time) (*Task, error) {
	if strings.TrimSpace(agent) == "" {
		return nil, Errorf(CodeUsage, "agent is required")
	}
	if t.State != StateClaimed {
		return nil, Errorf(CodeWrongState, "task %d is %s; review requires claimed", t.ID, t.State)
	}
	if t.ClaimedByID() != agent {
		return nil, Errorf(CodeNotOwner, "task %d is claimed by %s, not %s", t.ID, t.ClaimedByID(), agent)
	}
	c := Prepare(t)
	if branch != "" || worktree != "" {
		if c.Artifacts == nil {
			c.Artifacts = &Artifacts{Commits: []string{}}
		}
		if branch != "" {
			c.Artifacts.Branch = CloneString(branch)
		}
		if worktree != "" {
			c.Artifacts.Worktree = CloneString(worktree)
		}
	}
	c.State = StateReview
	c.LeaseUntil = nil
	c.Updated = dateOf(now)
	return c, nil
}

// Done moves a reviewed task to done. Any agent may record completion; the
// reviewer is captured in the commit trailer, not the task body.
func Done(t *Task, agent string, now time.Time) (*Task, error) {
	if strings.TrimSpace(agent) == "" {
		return nil, Errorf(CodeUsage, "agent is required")
	}
	if t.State != StateReview {
		return nil, Errorf(CodeWrongState, "task %d is %s; done requires review", t.ID, t.State)
	}
	c := Prepare(t)
	c.State = StateDone
	c.LeaseUntil = nil
	c.DoneAt = CloneString(dateOf(now))
	c.Updated = dateOf(now)
	return c, nil
}

// Cancel moves any non-terminal task to cancelled. A reason is mandatory.
func Cancel(t *Task, reason string, now time.Time) (*Task, error) {
	reason = trimReason(reason)
	if reason == "" {
		return nil, ErrReasonRequired
	}
	if t.State.Terminal() {
		return nil, Errorf(CodeWrongState, "task %d is already %s", t.ID, t.State)
	}
	c := Prepare(t)
	c.State = StateCancelled
	c.LeaseUntil = nil
	c.Updated = dateOf(now)
	return c, nil
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// Describe returns a short human summary of t: the document kind, id, state
// and title, e.g. "task 12 (ready, ...)" or "idea 16 (inbox, ...)". It is a
// human label only; commit subjects and trailers keep the "task N" prefix.
func Describe(t *Task) string {
	kind := "task"
	if t.Kind == KindIdea {
		kind = string(KindIdea)
	}
	return fmt.Sprintf("%s %d (%s, %s)", kind, t.ID, t.State, t.Title)
}
