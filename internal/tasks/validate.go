package tasks

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

func validPriority(p string) bool { return slices.Contains(Priorities, p) }

func validSize(s string) bool { return slices.Contains(Sizes, s) }

// validateTimestamp checks an optional RFC3339 timestamp field. SCHEMA.md
// requires timestamps to be ISO-8601 UTC with a Z suffix, so an explicit
// offset such as +03:00 is rejected even though time.Parse would accept it.
func validateTimestamp(field string, v *string) error {
	if v == nil {
		return nil
	}
	s := *v
	if !strings.HasSuffix(s, "Z") {
		return fmt.Errorf("%s must be an RFC3339 UTC timestamp ending in Z, got %q", field, s)
	}
	if _, err := time.Parse(TimeLayout, s); err != nil {
		return fmt.Errorf("%s must be an RFC3339 UTC timestamp, got %q", field, s)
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

	// SCHEMA.md "Invariants":
	//  - state == claimed  <=>  claimedBy != null and leaseUntil != null.
	//  - state == review keeps claimedBy from the last owner and clears
	//    leaseUntil.
	//  - state == blocked keeps its last owner until unblock/release: the
	//    claim (claimedBy + claimedAt) is either both set (blocked from
	//    claimed) or both null (blocked from ready), with leaseUntil null.
	//  - state == ready requires project, area, agent and >= 1 acceptance
	//    item and has a clear claim.
	//  - state == done has doneAt and no lease; claimedBy/claimedAt may
	//    remain from the last owner or be cleared, but stay paired.
	//  - idea tasks have no project/acceptance and are never ready/claimed/
	//    review/blocked/done; they are closed as cancelled when promoted.
	// Across all states claimedBy and claimedAt are set together, and
	// leaseUntil is only allowed while claimed.
	if t.ClaimedBy != nil && *t.ClaimedBy == "" {
		return fmt.Errorf("claimedBy must not be empty")
	}
	if (t.ClaimedBy == nil) != (t.ClaimedAt == nil) {
		return fmt.Errorf("claimedBy and claimedAt must be set together")
	}
	if t.State != StateClaimed && t.LeaseUntil != nil {
		return fmt.Errorf("state %s must not have leaseUntil", t.State)
	}
	if t.Kind == KindIdea {
		if t.Project != "" {
			return fmt.Errorf("idea must not have project")
		}
		if len(t.Acceptance) > 0 {
			return fmt.Errorf("idea must not have acceptance")
		}
		if t.State != StateInbox && t.State != StateCancelled {
			return fmt.Errorf("idea state must be inbox or cancelled, got %s", t.State)
		}
	}

	switch t.State {
	case StateInbox:
		if t.ClaimedBy != nil || t.LeaseUntil != nil {
			return fmt.Errorf("state inbox must have a clear claim")
		}
	case StateReady:
		if t.ClaimedBy != nil {
			return fmt.Errorf("state ready must have a clear claim")
		}
		if t.Kind == KindTask {
			if t.Project == "" || t.Area == "" || t.Agent == "" || len(t.Acceptance) == 0 {
				return fmt.Errorf("state ready requires project, area, agent and at least one acceptance item")
			}
		}
	case StateClaimed:
		if t.ClaimedBy == nil {
			return fmt.Errorf("state claimed requires claimedBy")
		}
		if t.LeaseUntil == nil {
			return fmt.Errorf("state claimed requires leaseUntil")
		}
		if t.ClaimedAt == nil {
			return fmt.Errorf("state claimed requires claimedAt")
		}
	case StateReview:
		if t.ClaimedBy == nil || t.ClaimedAt == nil {
			return fmt.Errorf("state review requires claimedBy and claimedAt from the last owner")
		}
	case StateBlocked:
		// claimedBy/claimedAt are both set or both nil (checked above).
	case StateDone:
		if t.DoneAt == nil {
			return fmt.Errorf("state done requires doneAt")
		}
	case StateCancelled:
		// Claim provenance is optional but paired (checked above).
	}
	return nil
}
