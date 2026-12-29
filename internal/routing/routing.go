// Package routing loads the routing policy (routing.json) and resolves which
// agent, model and budget a task should be handled by.
package routing

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/argon-oss/garnet/internal/tasks"
)

// DefaultLeaseMinutes is used when routing.json is absent or silent.
const DefaultLeaseMinutes = 60

// DefaultSyncEvery is used when routing.json is absent or silent.
const DefaultSyncEvery = 5

// FileName is the policy file at the root of the store.
const FileName = "routing.json"

// Policy is the parsed routing.json document.
type Policy struct {
	Schema   int              `json:"schema"`
	Defaults Defaults         `json:"defaults"`
	Agents   map[string]Agent `json:"agents"`
	Rules    []Rule           `json:"rules"`
}

// Defaults are the policy-wide defaults.
type Defaults struct {
	LeaseMinutes   int    `json:"lease_minutes"`
	SyncEvery      int    `json:"sync_every"`
	DefaultProject string `json:"default_project"`
}

// Agent describes a known agent id.
type Agent struct {
	Model string `json:"model"`
	Role  string `json:"role"`
}

// Rule maps a task shape to an agent and budget.
type Rule struct {
	Name   string `json:"name"`
	When   When   `json:"when"`
	Agent  string `json:"agent"`
	Budget Budget `json:"budget"`
}

// When is the task shape a rule applies to. Every key present in the JSON
// must match; values within a key are OR-ed. Keys absent from the JSON are
// nil and do not constrain the rule.
type When struct {
	TagsAny     []string `json:"tagsAny"`
	AreasAny    []string `json:"areasAny"`
	SizeAny     []string `json:"sizeAny"`
	PriorityAny []string `json:"priorityAny"`
}

// Budget bounds the work an agent may spend on a routed task.
type Budget struct {
	ToolCalls int `json:"toolCalls"`
	Minutes   int `json:"minutes"`
}

// Resolution is the routing decision for one task.
type Resolution struct {
	Agent    string `json:"agent"`
	Model    string `json:"model"`
	Rule     string `json:"rule"`
	Budget   Budget `json:"budget"`
	Routed   bool   `json:"routed"`
	Explicit bool   `json:"explicit,omitempty"`
}

// LeaseDuration returns the default lease duration from the policy.
func (p *Policy) LeaseDuration() time.Duration {
	if p == nil || p.Defaults.LeaseMinutes <= 0 {
		return DefaultLeaseMinutes * time.Minute
	}
	return time.Duration(p.Defaults.LeaseMinutes) * time.Minute
}

// DefaultProject returns the project key used when add omits --project, or
// "" when the policy sets none.
func (p *Policy) DefaultProject() string {
	if p == nil {
		return ""
	}
	return p.Defaults.DefaultProject
}

// SyncEvery returns the default sync threshold from the policy.
func (p *Policy) SyncEvery() int {
	if p == nil || p.Defaults.SyncEvery <= 0 {
		return DefaultSyncEvery
	}
	return p.Defaults.SyncEvery
}

// DefaultPolicy returns the policy used when routing.json is absent: no
// rules (everything is unrouted) and the standard defaults. The result must
// not be mutated.
func DefaultPolicy() *Policy {
	return &Policy{Schema: 1, Defaults: Defaults{LeaseMinutes: DefaultLeaseMinutes, SyncEvery: DefaultSyncEvery}, Agents: map[string]Agent{}}
}

// Load reads routing.json from storeRoot. A missing file is not an error: it
// returns a nil policy that resolves everything as unrouted and carries the
// standard defaults (see DefaultLeaseMinutes, DefaultSyncEvery). A malformed
// or invalid file returns an invalid_routing error.
func Load(storeRoot string) (*Policy, error) {
	path := filepath.Join(storeRoot, FileName)
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, tasks.Wrap(tasks.CodeInvalidRouting, err, "read %s", FileName)
	}
	p, err := Decode(data)
	if err != nil {
		return nil, tasks.Wrap(tasks.CodeInvalidRouting, err, "%s", FileName)
	}
	return p, nil
}

// Decode strictly parses and validates a routing policy document. Omitted
// defaults are filled with DefaultLeaseMinutes and DefaultSyncEvery.
func Decode(data []byte) (*Policy, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var p Policy
	if err := dec.Decode(&p); err != nil {
		return nil, err
	}
	if dec.More() {
		return nil, fmt.Errorf("trailing data after JSON document")
	}
	if err := p.validate(); err != nil {
		return nil, err
	}
	p.applyDefaults()
	return &p, nil
}

// applyDefaults fills omitted defaults (lease 60 minutes, sync every 5).
func (p *Policy) applyDefaults() {
	if p.Defaults.LeaseMinutes == 0 {
		p.Defaults.LeaseMinutes = DefaultLeaseMinutes
	}
	if p.Defaults.SyncEvery == 0 {
		p.Defaults.SyncEvery = DefaultSyncEvery
	}
}

func (p *Policy) validate() error {
	if p.Schema != 1 {
		return fmt.Errorf("schema must be 1, got %d", p.Schema)
	}
	for _, r := range p.Rules {
		if r.When.TagsAny == nil && r.When.AreasAny == nil && r.When.SizeAny == nil && r.When.PriorityAny == nil {
			return fmt.Errorf("rule %q has no when conditions", r.Name)
		}
		for key, vals := range map[string][]string{"tagsAny": r.When.TagsAny, "areasAny": r.When.AreasAny, "sizeAny": r.When.SizeAny, "priorityAny": r.When.PriorityAny} {
			if vals == nil {
				continue // key absent from the document: does not constrain
			}
			if len(vals) == 0 {
				return fmt.Errorf("rule %q has an empty when.%s list", r.Name, key)
			}
			for _, v := range vals {
				if strings.TrimSpace(v) == "" {
					return fmt.Errorf("rule %q has an empty value in when.%s", r.Name, key)
				}
				if key == "priorityAny" {
					valid := false
					for _, pr := range tasks.Priorities {
						if v == pr {
							valid = true
						}
					}
					if !valid {
						return fmt.Errorf("rule %q has unknown priority %q in when.priorityAny", r.Name, v)
					}
				}
			}
		}
	}
	if p.Defaults.LeaseMinutes < 0 {
		return fmt.Errorf("defaults.lease_minutes must not be negative")
	}
	if p.Defaults.SyncEvery < 0 {
		return fmt.Errorf("defaults.sync_every must not be negative")
	}
	for id, a := range p.Agents {
		if strings.TrimSpace(id) == "" {
			return fmt.Errorf("agents contains an empty id")
		}
		if strings.TrimSpace(a.Model) == "" {
			return fmt.Errorf("agent %q has no model", id)
		}
	}
	seen := map[string]bool{}
	for i, r := range p.Rules {
		if strings.TrimSpace(r.Name) == "" {
			return fmt.Errorf("rules[%d] has no name", i)
		}
		if seen[r.Name] {
			return fmt.Errorf("rule name %q is duplicated", r.Name)
		}
		seen[r.Name] = true
		if strings.TrimSpace(r.Agent) == "" {
			return fmt.Errorf("rule %q has no agent", r.Name)
		}
		if r.Budget.ToolCalls < 0 || r.Budget.Minutes < 0 {
			return fmt.Errorf("rule %q has a negative budget", r.Name)
		}
	}
	return nil
}

// Matches reports whether rule r applies to task t: every non-empty when key
// must match, and a key matches when at least one of its values is present
// (tagsAny intersects the tags, areasAny contains the area, sizeAny contains
// the size, priorityAny contains the priority). A key that is absent (nil)
// does not constrain the rule; a key present with an empty list matches
// nothing.
func (r Rule) Matches(t *tasks.Task) bool {
	if t == nil {
		return false
	}
	if r.When.TagsAny != nil {
		hit := false
		for _, tag := range r.When.TagsAny {
			if slices.Contains(t.Tags, tag) {
				hit = true
				break
			}
		}
		if !hit {
			return false
		}
	}
	if r.When.AreasAny != nil && !slices.Contains(r.When.AreasAny, t.Area) {
		return false
	}
	if r.When.SizeAny != nil && !slices.Contains(r.When.SizeAny, t.Size) {
		return false
	}
	if r.When.PriorityAny != nil && !slices.Contains(r.When.PriorityAny, t.Priority) {
		return false
	}
	return true
}

// Match returns the first rule matching t, or nil.
func (p *Policy) Match(t *tasks.Task) *Rule {
	if p == nil || t == nil {
		return nil
	}
	for i := range p.Rules {
		if p.Rules[i].Matches(t) {
			return &p.Rules[i]
		}
	}
	return nil
}

// Resolve returns the routing decision for t. Rules take precedence; when no
// rule matches, an explicit recommended agent on the task (t.Agent) is used
// with that agent's configured model when present (Routed=true,
// Explicit=true). With neither, the result has Routed=false and empty
// Agent/Model/Rule. When a rule matches, Model is looked up from agents and
// Rule is the rule name.
func (p *Policy) Resolve(t *tasks.Task) Resolution {
	if t == nil {
		return Resolution{}
	}
	if r := p.Match(t); r != nil {
		res := Resolution{Agent: r.Agent, Rule: r.Name, Budget: r.Budget, Routed: true}
		if a, ok := p.Agents[r.Agent]; ok {
			res.Model = a.Model
		}
		return res
	}
	if t.Agent != "" {
		res := Resolution{Agent: t.Agent, Routed: true, Explicit: true}
		if p != nil {
			if a, ok := p.Agents[t.Agent]; ok {
				res.Model = a.Model
			}
		}
		return res
	}
	return Resolution{}
}
