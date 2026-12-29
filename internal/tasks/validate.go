package tasks

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

func validPriority(p string) bool { return slices.Contains(Priorities, p) }

func validSize(s string) bool { return slices.Contains(Sizes, s) }

// validateTimestamp checks an optional RFC3339 UTC timestamp field.
func validateTimestamp(field string, v *string) error {
	if v == nil {
		return nil
	}
	if _, err := time.Parse(TimeLayout, *v); err != nil {
		return fmt.Errorf("%s must be an RFC3339 UTC timestamp, got %q", field, *v)
	}
	return nil
}

func validateDate(field string, v string) error {
	if _, err := time.Parse(DateLayout, v); err != nil {
		return fmt.Errorf("%s must be a YYYY-MM-DD date, got %q", field, v)
	}
	return nil
}

// Validate checks t against SCHEMA.md: enums, formats and the state
// invariants. It does not consult other files; cross-task rules such as
// done dependencies are checked by the state machine.
func Validate(t *Task) error {
	if t.Schema != SchemaVersion {
		return fmt.Errorf("schema must be %d, got %d", SchemaVersion, t.Schema)
	}
	if t.ID <= 0 {
		return fmt.Errorf("id must be positive, got %d", t.ID)
	}
	if strings.TrimSpace(t.Title) == "" || strings.ContainsAny(t.Title, "\r\n") {
		return fmt.Errorf("title must be a non-empty single line")
	}
	if !t.Kind.Valid() {
		return fmt.Errorf("unknown kind %q", t.Kind)
	}
	if !t.State.Valid() {
		return fmt.Errorf("unknown state %q", t.State)
	}
	if t.Priority != "" && !validPriority(t.Priority) {
		return fmt.Errorf("unknown priority %q", t.Priority)
	}
	if t.Size != "" && !validSize(t.Size) {
		return fmt.Errorf("unknown size %q", t.Size)
	}
	for _, d := range t.DependsOn {
		if d <= 0 {
			return fmt.Errorf("dependsOn contains non-positive id %d", d)
		}
	}
	if err := validateDate("created", t.Created); err != nil {
		return err
	}
	if err := validateDate("updated", t.Updated); err != nil {
		return err
	}
	if t.DoneAt != nil {
		if err := validateDate("doneAt", *t.DoneAt); err != nil {
			return err
		}
	}
	if err := validateTimestamp("claimedAt", t.ClaimedAt); err != nil {
		return err
	}
	if err := validateTimestamp("leaseUntil", t.LeaseUntil); err != nil {
		return err
	}

	switch t.State {
	case StateClaimed:
		if t.ClaimedBy == nil || *t.ClaimedBy == "" {
			return fmt.Errorf("state claimed requires claimedBy")
		}
		if t.LeaseUntil == nil {
			return fmt.Errorf("state claimed requires leaseUntil")
		}
		if t.ClaimedAt == nil {
			return fmt.Errorf("state claimed requires claimedAt")
		}
	case StateReview:
		if t.LeaseUntil != nil {
			return fmt.Errorf("state review must not have leaseUntil")
		}
	case StateBlocked:
		if t.LeaseUntil != nil {
			return fmt.Errorf("state blocked must not have leaseUntil")
		}
	case StateReady:
		if t.Kind == KindTask {
			if t.Project == "" || t.Area == "" || t.Agent == "" || len(t.Acceptance) == 0 {
				return fmt.Errorf("state ready requires project, area, agent and at least one acceptance item")
			}
		}
	case StateDone:
		if t.DoneAt == nil {
			return fmt.Errorf("state done requires doneAt")
		}
	}
	return nil
}
