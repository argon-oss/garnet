package tasks

import (
	"slices"
	"time"
)

// SchemaVersion is the only supported value of the schema field.
const SchemaVersion = 1

// DateLayout is the layout of calendar dates in task files.
const DateLayout = "2006-01-02"

// TimeLayout is the layout of timestamps in task files (UTC, seconds, Z).
const TimeLayout = time.RFC3339

// State is a task lifecycle state.
type State string

// Lifecycle states defined by SCHEMA.md.
const (
	StateInbox     State = "inbox"
	StateReady     State = "ready"
	StateClaimed   State = "claimed"
	StateReview    State = "review"
	StateBlocked   State = "blocked"
	StateDone      State = "done"
	StateCancelled State = "cancelled"
)

var states = []State{
	StateInbox, StateReady, StateClaimed, StateReview,
	StateBlocked, StateDone, StateCancelled,
}

// Valid reports whether s is a known state.
func (s State) Valid() bool { return slices.Contains(states, s) }

// Terminal reports whether no further transition is allowed from s.
func (s State) Terminal() bool { return s == StateDone || s == StateCancelled }

// Kind is the document kind.
type Kind string

// Document kinds defined by SCHEMA.md.
const (
	KindTask Kind = "task"
	KindIdea Kind = "idea"
)

// Valid reports whether k is a known kind.
func (k Kind) Valid() bool { return k == KindTask || k == KindIdea }

// Priorities in descending urgency.
var Priorities = []string{"P0", "P1", "P2", "P3"}

// Sizes accepted for the size field.
var Sizes = []string{"S", "M", "L"}

// Artifacts records where the work for a task lives.
type Artifacts struct {
	Branch   *string  `json:"branch"`
	Worktree *string  `json:"worktree"`
	Commits  []string `json:"commits"`
	PR       *string  `json:"pr"`
}

// Task is one document in tasks/ or ideas/. Field order is the canonical
// on-disk order; optional fields are omitted when empty and the claim fields
// are always present (explicit null when unset).
type Task struct {
	Schema     int        `json:"schema"`
	ID         int        `json:"id"`
	Title      string     `json:"title"`
	Kind       Kind       `json:"kind"`
	State      State      `json:"state"`
	Project    string     `json:"project,omitempty"`
	Area       string     `json:"area,omitempty"`
	Agent      string     `json:"agent,omitempty"`
	Priority   string     `json:"priority,omitempty"`
	Size       string     `json:"size,omitempty"`
	Tags       []string   `json:"tags,omitempty"`
	DependsOn  []int      `json:"dependsOn,omitempty"`
	ClaimedBy  *string    `json:"claimedBy"`
	ClaimedAt  *string    `json:"claimedAt"`
	LeaseUntil *string    `json:"leaseUntil"`
	Created    string     `json:"created"`
	Updated    string     `json:"updated"`
	DoneAt     *string    `json:"doneAt,omitempty"`
	Context    string     `json:"context,omitempty"`
	Acceptance []string   `json:"acceptance,omitempty"`
	Artifacts  *Artifacts `json:"artifacts,omitempty"`
}

// Clone returns a deep copy of t.
func (t *Task) Clone() *Task {
	c := *t
	c.Tags = slices.Clone(t.Tags)
	c.DependsOn = slices.Clone(t.DependsOn)
	c.Acceptance = slices.Clone(t.Acceptance)
	c.ClaimedBy = clonePtr(t.ClaimedBy)
	c.ClaimedAt = clonePtr(t.ClaimedAt)
	c.LeaseUntil = clonePtr(t.LeaseUntil)
	c.DoneAt = clonePtr(t.DoneAt)
	if t.Artifacts != nil {
		a := *t.Artifacts
		a.Branch = clonePtr(t.Artifacts.Branch)
		a.Worktree = clonePtr(t.Artifacts.Worktree)
		a.Commits = slices.Clone(t.Artifacts.Commits)
		a.PR = clonePtr(t.Artifacts.PR)
		c.Artifacts = &a
	}
	return &c
}

// ClaimedByID returns the agent holding the task, or "" when unclaimed.
func (t *Task) ClaimedByID() string {
	if t.ClaimedBy == nil {
		return ""
	}
	return *t.ClaimedBy
}

// LeaseExpiry parses leaseUntil. It returns the zero time when no lease is
// set; validation rejects malformed values before this is called.
func (t *Task) LeaseExpiry() time.Time {
	if t.LeaseUntil == nil {
		return time.Time{}
	}
	ts, err := time.Parse(TimeLayout, *t.LeaseUntil)
	if err != nil {
		return time.Time{}
	}
	return ts
}

// CloneString returns a pointer to a copy of s.
func CloneString(s string) *string { return &s }

// normalize replaces nil slices with empty ones so canonical output is
// deterministic.
func (t *Task) normalize() {
	if t.Artifacts != nil && t.Artifacts.Commits == nil {
		t.Artifacts.Commits = []string{}
	}
}

func clonePtr(s *string) *string {
	if s == nil {
		return nil
	}
	return CloneString(*s)
}
