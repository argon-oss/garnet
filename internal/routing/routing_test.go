package routing

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/argon-oss/garnet/internal/tasks"
)

const policyJSON = `{
  "schema": 1,
  "defaults": {"lease_minutes": 45, "sync_every": 3},
  "agents": {
    "savant": {"model": "vendor/savant", "role": "review"},
    "muse": {"model": "vendor/muse", "role": "implementation"},
    "deepseek": {"model": "vendor/deepseek", "role": "architecture"},
    "tencent": {"model": "vendor/tencent", "role": "frontend"}
  },
  "rules": [
    {"name": "savant-review", "when": {"tagsAny": ["review", "savant"]}, "agent": "savant", "budget": {"toolCalls": 80, "minutes": 45}},
    {"name": "review", "when": {"tagsAny": ["review"]}, "agent": "muse", "budget": {"toolCalls": 60, "minutes": 30}},
    {"name": "architecture", "when": {"areasAny": ["glyph/input", "glyph/dom"], "sizeAny": ["S", "M", "L"]}, "agent": "deepseek", "budget": {"toolCalls": 120, "minutes": 60}},
    {"name": "conformance", "when": {"areasAny": ["glyph/text"]}, "agent": "muse", "budget": {"toolCalls": 120, "minutes": 60}},
    {"name": "frontend", "when": {"areasAny": ["site", "docs"]}, "agent": "tencent", "budget": {"toolCalls": 40, "minutes": 20}},
    {"name": "small", "when": {"sizeAny": ["S"]}, "agent": "tencent", "budget": {"toolCalls": 30, "minutes": 20}}
  ]
}`

func mustPolicy(t *testing.T) *Policy {
	t.Helper()
	p, err := Decode([]byte(policyJSON))
	if err != nil {
		t.Fatalf("Decode: %v", err)
	}
	return p
}

func task(area, size string, tags ...string) *tasks.Task {
	return &tasks.Task{Schema: 1, ID: 1, Title: "t", Kind: tasks.KindTask, State: tasks.StateReady, Area: area, Size: size, Tags: tags}
}

func TestRuleMatches(t *testing.T) {
	p := mustPolicy(t)
	cases := []struct {
		name string
		rule string
		task *tasks.Task
		want bool
	}{
		{"tagsAny hit", "review", task("glyph/input", "L", "review"), true},
		{"tagsAny miss", "savant-review", task("glyph/input", "L", "bidi"), false},
		{"tagsAny second value", "savant-review", task("glyph/input", "L", "savant"), true},
		{"areasAny hit", "architecture", task("glyph/dom", "M"), true},
		{"areasAny miss", "architecture", task("glyph/text", "M"), false},
		{"sizeAny hit", "small", task("glyph/unknown", "S"), true},
		{"sizeAny miss", "small", task("glyph/unknown", "L"), false},
		{"area AND size both match", "architecture", task("glyph/input", "L"), true},
		{"area matches size fails", "architecture", task("glyph/input", ""), false},
		{"size matches area fails", "architecture", task("site", "M"), false},
		{"empty condition lists never match", "small", task("", ""), false},
		{"case sensitive area", "conformance", task("Glyph/Text", "M"), false},
		{"case sensitive tag", "review", task("x", "M", "Review"), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var rule *Rule
			for i := range p.Rules {
				if p.Rules[i].Name == tc.rule {
					rule = &p.Rules[i]
				}
			}
			if rule == nil {
				t.Fatalf("rule %q not in fixture", tc.rule)
			}
			if got := rule.Matches(tc.task); got != tc.want {
				t.Fatalf("Matches = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestMatchPriorityAny(t *testing.T) {
	// The live store routes P0 tasks in selected areas to deepseek via
	// priorityAny, combined with areasAny and sizeAny.
	p, err := Decode([]byte(`{"schema":1,"rules":[
	  {"name":"savant-review","when":{"tagsAny":["review"]},"agent":"savant"},
	  {"name":"hard","when":{"priorityAny":["P0"],"areasAny":["glyph/input"],"sizeAny":["M","L"]},"agent":"deepseek"}
	]}`))
	if err != nil {
		t.Fatalf("Decode: %v", err)
	}
	t0 := task("glyph/input", "M")
	t0.Priority = "P0"
	if got := p.Resolve(t0); got.Agent != "deepseek" || got.Rule != "hard" {
		t.Fatalf("P0 input M: %+v", got)
	}
	t1 := task("glyph/input", "M")
	t1.Priority = "P1"
	if got := p.Resolve(t1); got.Routed {
		t.Fatalf("P1 must not match hard: %+v", got)
	}
	t2 := task("glyph/input", "S")
	t2.Priority = "P0"
	if got := p.Resolve(t2); got.Routed {
		t.Fatalf("P0 input S must not match hard: %+v", got)
	}
	// Priority rule alone applies to any area/size.
	q, err := Decode([]byte(`{"schema":1,"rules":[{"name":"p0","when":{"priorityAny":["P0"]},"agent":"a"}]}`))
	if err != nil {
		t.Fatalf("Decode: %v", err)
	}
	anyP0 := task("other", "L")
	anyP0.Priority = "P0"
	if got := q.Resolve(anyP0); got.Rule != "p0" || got.Agent != "a" {
		t.Fatalf("priority only: %+v", got)
	}
	// Invalid priority values are rejected at load time.
	if _, err := Decode([]byte(`{"schema":1,"rules":[{"name":"r","when":{"priorityAny":["urgent"]},"agent":"a"}]}`)); err == nil || !strings.Contains(err.Error(), "unknown priority") {
		t.Fatalf("bad priority: %v", err)
	}
}

func TestMatchFirstMatchWins(t *testing.T) {
	p := mustPolicy(t)
	// "savant-review" precedes "review"; both would match a review+savant task.
	if got := p.Match(task("glyph/input", "S", "review", "savant")); got == nil || got.Name != "savant-review" {
		t.Fatalf("first match = %+v, want savant-review", got)
	}
	// Architecture (area+size) precedes "small"; a small input task is
	// architecture, a small task in an unlisted area falls through to small.
	if got := p.Match(task("glyph/input", "S")); got == nil || got.Name != "architecture" {
		t.Fatalf("first match = %+v, want architecture", got)
	}
	if got := p.Match(task("other", "S")); got == nil || got.Name != "small" {
		t.Fatalf("first match = %+v, want small", got)
	}
	// Conformance precedes small; a small text task is conformance.
	if got := p.Match(task("glyph/text", "S")); got == nil || got.Name != "conformance" {
		t.Fatalf("first match = %+v, want conformance", got)
	}
	// No earlier rule applies -> small.
	if got := p.Match(task("other", "S")); got == nil || got.Name != "small" {
		t.Fatalf("first match = %+v, want small", got)
	}
	// No rule at all.
	if got := p.Match(task("other", "L")); got != nil {
		t.Fatalf("expected no match, got %+v", got)
	}
}

func TestResolve(t *testing.T) {
	p := mustPolicy(t)
	res := p.Resolve(task("glyph/input", "M", "dom"))
	want := Resolution{Agent: "deepseek", Model: "vendor/deepseek", Rule: "architecture", Budget: Budget{ToolCalls: 120, Minutes: 60}, Routed: true}
	if res != want {
		t.Fatalf("Resolve = %+v, want %+v", res, want)
	}
	// A rule naming an agent absent from agents resolves without a model.
	unlisted, err := Decode([]byte(`{"schema":1,"rules":[{"name":"r","when":{"sizeAny":["S"]},"agent":"ghost","budget":{"toolCalls":5,"minutes":5}}]}`))
	if err != nil {
		t.Fatalf("Decode: %v", err)
	}
	got := unlisted.Resolve(task("x", "S"))
	if !got.Routed || got.Agent != "ghost" || got.Model != "" || got.Rule != "r" || got.Budget.ToolCalls != 5 {
		t.Fatalf("ghost resolve = %+v", got)
	}
	// No rule matches and the task has no explicit recommended agent:
	// unrouted, zero resolution.
	if explicit := p.Resolve(task("other", "L")); explicit.Routed || explicit != (Resolution{}) {
		t.Fatalf("explicit-empty resolve = %+v", explicit)
	}
	withAgent := task("other", "L")
	withAgent.Agent = "muse"
	explicit := p.Resolve(withAgent)
	wantExplicit := Resolution{Agent: "muse", Model: "vendor/muse", Routed: true, Explicit: true}
	if explicit != wantExplicit {
		t.Fatalf("explicit resolve = %+v, want %+v", explicit, wantExplicit)
	}
	// A rule still wins over the explicit field.
	withAgent.Area, withAgent.Size = "glyph/text", "M"
	if got := p.Resolve(withAgent); got.Rule != "conformance" || got.Explicit {
		t.Fatalf("rule must win over explicit agent: %+v", got)
	}
	// A nil policy still honors the explicit agent, without a model.
	var nilPolicy *Policy
	if got := nilPolicy.Resolve(withAgent); !got.Routed || !got.Explicit || got.Agent != "muse" || got.Model != "" || got.Rule != "" {
		t.Fatalf("nil policy explicit = %+v", got)
	}
	// No match and no explicit agent -> unrouted zero resolution.
	if got := p.Resolve(task("other", "L")); got != (Resolution{}) || got.Routed {
		t.Fatalf("unmatched resolve = %+v", got)
	}
}

func TestResolveNilPolicyIsUnrouted(t *testing.T) {
	var p *Policy
	if got := p.Resolve(task("glyph/input", "M")); got.Routed || got != (Resolution{}) {
		t.Fatalf("nil policy = %+v", got)
	}
	if p.Match(task("glyph/input", "M")) != nil {
		t.Fatal("nil policy must not match")
	}
	if p.LeaseDuration() != 60*time.Minute {
		t.Fatalf("nil policy lease = %s", p.LeaseDuration())
	}
	if p.SyncEvery() != 5 {
		t.Fatalf("nil policy sync every = %d", p.SyncEvery())
	}
	var nilTask *tasks.Task
	if p.Match(nilTask) != nil {
		t.Fatal("nil task must not match")
	}
}

func TestDefaultsAndFallbacks(t *testing.T) {
	p := mustPolicy(t)
	if p.LeaseDuration() != 45*time.Minute {
		t.Fatalf("lease = %s", p.LeaseDuration())
	}
	if p.SyncEvery() != 3 {
		t.Fatalf("sync every = %d", p.SyncEvery())
	}
	empty, err := Decode([]byte(`{"schema":1}`))
	if err != nil {
		t.Fatalf("Decode empty: %v", err)
	}
	if empty.LeaseDuration() != 60*time.Minute || empty.SyncEvery() != 5 {
		t.Fatalf("fallbacks: %s %d", empty.LeaseDuration(), empty.SyncEvery())
	}
}

func TestDecodeWhenKeySemantics(t *testing.T) {
	// A key absent from the JSON does not constrain; a present key with an
	// empty list is rejected rather than silently ignored.
	p, err := Decode([]byte(`{"schema":1,"rules":[{"name":"only-size","when":{"sizeAny":["S"]},"agent":"a"},{"name":"only-area","when":{"areasAny":["x/y"]},"agent":"b"}]}`))
	if err != nil {
		t.Fatalf("Decode: %v", err)
	}
	if got := p.Resolve(task("anything", "S", "tag")); got.Agent != "a" || got.Rule != "only-size" {
		t.Fatalf("absent keys must not constrain: %+v", got)
	}
	if got := p.Resolve(task("x/y", "L")); got.Agent != "b" || got.Rule != "only-area" {
		t.Fatalf("absent keys must not constrain: %+v", got)
	}
	for _, doc := range []string{
		`{"schema":1,"rules":[{"name":"r","when":{"tagsAny":[]},"agent":"a"}]}`,
		`{"schema":1,"rules":[{"name":"r","when":{"areasAny":[],"sizeAny":["S"]},"agent":"a"}]}`,
	} {
		if _, err := Decode([]byte(doc)); err == nil || !strings.Contains(err.Error(), "empty when.") {
			t.Fatalf("empty list must be rejected: %v", err)
		}
	}
	// Rules are matched in order; a later rule with only sizeAny still
	// applies when the earlier ones do not.
	if got := p.Match(task("other", "S")); got == nil || got.Name != "only-size" {
		t.Fatalf("Match = %+v", got)
	}
}

func TestDecodeRejectsInvalidPolicies(t *testing.T) {
	cases := []struct {
		name string
		json string
		want string
	}{
		{"unknown top-level field", `{"schema":1,"rules":[],"bogus":1}`, "bogus"},
		{"unknown when field", `{"schema":1,"rules":[{"name":"r","when":{"kindAny":["task"]},"agent":"a"}]}`, "kindAny"},
		{"unknown rule field", `{"schema":1,"rules":[{"name":"r","when":{"sizeAny":["S"]},"agent":"a","model":"m"}]}`, "model"},
		{"bad schema", `{"schema":2}`, "schema must be 1"},
		{"negative lease", `{"schema":1,"defaults":{"lease_minutes":-1}}`, "lease_minutes"},
		{"negative sync every", `{"schema":1,"defaults":{"sync_every":-5}}`, "sync_every"},
		{"agent without model", `{"schema":1,"agents":{"a":{}}}`, "no model"},
		{"rule without name", `{"schema":1,"rules":[{"when":{"sizeAny":["S"]},"agent":"a"}]}`, "no name"},
		{"duplicate rule", `{"schema":1,"rules":[{"name":"r","when":{"sizeAny":["S"]},"agent":"a"},{"name":"r","when":{"sizeAny":["M"]},"agent":"b"}]}`, "duplicated"},
		{"rule without agent", `{"schema":1,"rules":[{"name":"r","when":{"sizeAny":["S"]}}]}`, "no agent"},
		{"rule without when", `{"schema":1,"rules":[{"name":"r","agent":"a"}]}`, "no when conditions"},
		{"empty when list", `{"schema":1,"rules":[{"name":"r","when":{"tagsAny":[]},"agent":"a"}]}`, "empty when.tagsAny list"},
		{"empty when value", `{"schema":1,"rules":[{"name":"r","when":{"areasAny":[""]},"agent":"a"}]}`, "empty value in when.areasAny"},
		{"negative budget", `{"schema":1,"rules":[{"name":"r","when":{"sizeAny":["S"]},"agent":"a","budget":{"toolCalls":-1}}]}`, "negative budget"},
		{"trailing data", `{"schema":1}{}`, "trailing data"},
		{"not json", `{`, "unexpected EOF"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Decode([]byte(tc.json))
			if err == nil {
				t.Fatalf("expected error containing %q", tc.want)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %q does not contain %q", err, tc.want)
			}
		})
	}
}

func TestLoad(t *testing.T) {
	dir := t.TempDir()
	p, err := Load(dir)
	if err != nil || p != nil {
		t.Fatalf("missing routing.json: p=%v err=%v", p, err)
	}
	if err := os.WriteFile(filepath.Join(dir, FileName), []byte(policyJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	p, err = Load(dir)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !reflect.DeepEqual(p, mustPolicy(t)) {
		t.Fatal("loaded policy differs from decoded fixture")
	}
	if err := os.WriteFile(filepath.Join(dir, FileName), []byte(`{"schema":1,"oops":true}`), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err = Load(dir)
	if err == nil || tasks.CodeOf(err) != tasks.CodeInvalidRouting || !strings.Contains(err.Error(), FileName) {
		t.Fatalf("invalid routing.json: %v (%s)", err, tasks.CodeOf(err))
	}
}
