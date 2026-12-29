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
	LeaseMinutes int `json:"lease_minutes"`
	SyncEvery    int `json:"sync_every"`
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

// When is the task shape a rule applies to. Every present key must match;
// values within a key are OR-ed.
type When struct {
	TagsAny  []string `json:"tagsAny"`
	AreasAny []string `json:"areasAny"`
	SizeAny  []string `json:"sizeAny"`
}

// Budget bounds the work an agent may spend on a routed task.
type Budget struct {
	ToolCalls int `json:"toolCalls"`
	Minutes   int `json:"minutes"`
}

// Resolution is the routing decision for one task.
type Resolution struct {
	Agent  string `json:"agent"`
	Model  string `json:"model"`
	Rule   string `json:"rule"`
	Budget Budget `json:"budget"`
	Routed bool   `json:"routed"`
}

// LeaseDuration returns the default lease duration from the policy.
func (p *Policy) LeaseDuration() time.Duration {
	if p == nil || p.Defaults.LeaseMinutes <= 0 {
		return DefaultLeaseMinutes * time.Minute
	}
	return time.Duration(p.Defaults.LeaseMinutes) * time.Minute
}

// SyncEvery returns the default sync threshold from the policy.
func (p *Policy) SyncEvery() int {
	if p == nil || p.Defaults.SyncEvery <= 0 {
		return DefaultSyncEvery
	}
	return p.Defaults.SyncEvery
}

// Load reads routing.json from storeRoot. A missing file is not an error: it
// returns a nil policy that resolves everything as unrouted. A malformed or
// invalid file returns an invalid_routing error.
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

// Decode strictly parses and validates a routing policy document.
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
	return &p, nil
}

func (p *Policy) validate() error {
	if p.Schema != 1 {
		return fmt.Errorf("schema must be 1, got %d", p.Schema)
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
		if len(r.When.TagsAny) == 0 && len(r.When.AreasAny) == 0 && len(r.When.SizeAny) == 0 {
			return fmt.Errorf("rule %q has no when conditions", r.Name)
		}
	}
	return nil
}

// Matches reports whether rule r applies to task t: every non-empty when key
// must match, and a key matches when at least one of its values is present
// (tagsAny intersects the tags, areasAny contains the area, sizeAny contains
// the size).
func (r Rule) Matches(t *tasks.Task) bool {
	if t == nil {
		return false
	}
	if len(r.When.TagsAny) > 0 {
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
	if len(r.When.AreasAny) > 0 && !slices.Contains(r.When.AreasAny, t.Area) {
		return false
	}
	if len(r.When.SizeAny) > 0 && !slices.Contains(r.When.SizeAny, t.Size) {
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

// Resolve returns the routing decision for t. When no rule matches the result
// has Routed=false and Agent/Model/Rule empty. When a rule matches, Model is
// looked up from agents and Rule is the rule name.
func (p *Policy) Resolve(t *tasks.Task) Resolution {
	r := p.Match(t)
	if r == nil {
		return Resolution{}
	}
	res := Resolution{Agent: r.Agent, Rule: r.Name, Budget: r.Budget, Routed: true}
	if a, ok := p.Agents[r.Agent]; ok {
		res.Model = a.Model
	}
	return res
}
