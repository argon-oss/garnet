// Package cli implements the garnet command line: argument parsing, command
// implementations and table/JSON rendering.
package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/argon-oss/garnet/internal/routing"
	"github.com/argon-oss/garnet/internal/store"
	"github.com/argon-oss/garnet/internal/tasks"
)

// Version is the reported tool version; overridable at build time.
var Version = "dev"

// Service runs garnet commands. Its fields are dependencies and output sinks
// so tests can inject a clock and capture output; a zero Service is usable
// after New.
type Service struct {
	// Now returns the current time. Defaults to the UTC wall clock.
	Now func() time.Time
	// Stdout receives command output and JSON responses.
	Stdout io.Writer
	// Stderr receives human diagnostics, warnings and table-mode errors.
	Stderr io.Writer
	// OpenStore opens a store path; defaults to store.Open.
	OpenStore func(path string) (*store.Store, error)
}

// New returns a Service backed by the real clock and standard streams.
func New() *Service {
	return &Service{
		Now:       func() time.Time { return time.Now().UTC() },
		Stdout:    os.Stdout,
		Stderr:    os.Stderr,
		OpenStore: store.Open,
	}
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC().Truncate(time.Second)
	}
	return time.Now().UTC().Truncate(time.Second)
}

// globals are the options accepted before or after any subcommand.
type globals struct {
	store string
	json  bool
	help  bool
}

// output is what a successful command returns: fields merged into the JSON
// envelope and an optional human-readable table.
type output struct {
	fields map[string]any
	table  string
}

// silentError is a domain error already written to stderr by the command;
// the runner reports it in JSON mode but does not print it again in table
// mode.
type silentError struct{ err error }

func (e *silentError) Error() string { return e.err.Error() }
func (e *silentError) Unwrap() error { return e.err }

// Run executes one garnet invocation and returns the process exit code:
// 0 success, 1 domain refusal, 2 usage error.
func (s *Service) Run(args []string) int {
	if s.Stdout == nil {
		s.Stdout = os.Stdout
	}
	if s.Stderr == nil {
		s.Stderr = os.Stderr
	}
	if s.OpenStore == nil {
		s.OpenStore = store.Open
	}
	g, rest, err := scanGlobals(args)
	if err != nil {
		return s.fail(err, g.json)
	}
	var out output
	if g.help {
		out, err = s.help(rest)
	} else if len(rest) == 0 {
		out = output{table: usageText}
	} else {
		out, err = s.dispatch(rest, g)
	}
	if err != nil {
		return s.fail(err, g.json)
	}
	return s.succeed(out, g.json)
}

// exitCode maps an error to its process exit status and machine code.
func exitCode(err error) (code string, status int) {
	var ue *usageError
	if errors.As(err, &ue) {
		return string(tasks.CodeUsage), 2
	}
	var te *tasks.Error
	if errors.As(err, &te) {
		if te.Code == tasks.CodeUsage {
			return string(te.Code), 2
		}
		return string(te.Code), 1
	}
	return string(tasks.CodeInternal), 1
}

// fail writes the error in the requested format and returns the exit code.
func (s *Service) fail(err error, asJSON bool) int {
	code, status := exitCode(err)
	msg := err.Error()
	var silent *silentError
	if asJSON {
		s.writeJSON(map[string]any{"ok": false, "code": code, "error": msg})
	} else if !errors.As(err, &silent) {
		fmt.Fprintf(s.Stderr, "error: %s\n", msg)
	}
	return status
}

// succeed writes the command output and returns 0.
func (s *Service) succeed(out output, asJSON bool) int {
	if asJSON {
		fields := map[string]any{"ok": true}
		for k, v := range out.fields {
			if k != "ok" {
				fields[k] = v
			}
		}
		s.writeJSON(fields)
		return 0
	}
	if out.table != "" {
		if !strings.HasSuffix(out.table, "\n") {
			fmt.Fprintln(s.Stdout, out.table)
		} else {
			fmt.Fprint(s.Stdout, out.table)
		}
	}
	return 0
}

func (s *Service) writeJSON(v any) {
	enc := json.NewEncoder(s.Stdout)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)
}

// warn prints a diagnostic to stderr.
func (s *Service) warn(format string, args ...any) {
	fmt.Fprintf(s.Stderr, format+"\n", args...)
}

// scanGlobals extracts --store, --json and --help from anywhere in args and
// returns the remaining arguments (subcommand first).
func scanGlobals(args []string) (globals, []string, error) {
	var g globals
	var rest []string
	seenCmd := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			rest = append(rest, args[i:]...)
			break
		}
		switch {
		case a == "--json":
			g.json = true
		case a == "-h" || a == "--help":
			g.help = true
		case a == "--store":
			if i+1 >= len(args) {
				return g, nil, usagef("flag --store requires a value")
			}
			i++
			g.store = args[i]
		case strings.HasPrefix(a, "--store="):
			g.store = strings.TrimPrefix(a, "--store=")
			if g.store == "" {
				return g, nil, usagef("flag --store requires a value")
			}
		case strings.HasPrefix(a, "-") && a != "-" && !seenCmd:
			return g, nil, usagef("unknown flag %s", a)
		default:
			seenCmd = true
			rest = append(rest, a)
		}
	}
	return g, rest, nil
}

// command is one entry of the subcommand table.
type command struct {
	name    string
	summary string
	run     func(*Service, []string, globals) (output, error)
}

func (s *Service) commands() []command {
	return []command{
		{"add", "add a task in state inbox", (*Service).cmdAdd},
		{"list", "list tasks", (*Service).cmdList},
		{"show", "show one task in full", (*Service).cmdShow},
		{"next", "show the next ready task to work on", (*Service).cmdNext},
		{"claim", "claim a ready task (ready -> claimed)", (*Service).cmdClaim},
		{"renew", "extend the lease of a claimed task", (*Service).cmdRenew},
		{"release", "release a claimed task (claimed -> ready)", (*Service).cmdRelease},
		{"reclaim", "return an expired claim to the queue", (*Service).cmdReclaim},
		{"block", "block a claimed or ready task with a reason", (*Service).cmdBlock},
		{"unblock", "unblock a task (blocked -> ready)", (*Service).cmdUnblock},
		{"review", "request review (claimed -> review)", (*Service).cmdReview},
		{"done", "mark a reviewed task done (review -> done)", (*Service).cmdDone},
		{"cancel", "cancel a task with a reason", (*Service).cmdCancel},
		{"ready", "promote an inbox task to ready (triage)", (*Service).cmdReady},
		{"log", "show commit history with task trailers", (*Service).cmdLog},
		{"doctor", "check the store lock, working tree and origin", (*Service).cmdDoctor},
		{"sync", "pull --rebase and push the store in batches", (*Service).cmdSync},
		{"help", "show help", (*Service).cmdHelp},
		{"version", "print the version", (*Service).cmdVersion},
		// Reserved for the next slices; they are listed so the lifecycle
		// commands and their flags stay separate from worktree and gate
		// execution, which need a project checkout.
		{"gate", "run project gates for a task (not implemented yet)", notImplemented("gate")},
		{"worktree", "create a branch and worktree for a task (not implemented yet)", notImplemented("worktree")},
	}
}

func notImplemented(name string) func(*Service, []string, globals) (output, error) {
	return func(*Service, []string, globals) (output, error) {
		return output{}, usagef("garnet %s is not implemented in this release", name)
	}
}

func (s *Service) lookup(name string) *command {
	for _, c := range s.commands() {
		if c.name == name {
			cc := c
			return &cc
		}
	}
	return nil
}

func (s *Service) dispatch(rest []string, g globals) (output, error) {
	cmd := s.lookup(rest[0])
	if cmd == nil {
		return output{}, usagef("unknown command %q; run `garnet help`", rest[0])
	}
	return cmd.run(s, rest[1:], g)
}

func (s *Service) help(rest []string) (output, error) {
	if len(rest) == 0 {
		return output{table: usageText}, nil
	}
	cmd := s.lookup(rest[0])
	if cmd == nil {
		return output{}, usagef("unknown command %q", rest[0])
	}
	text, ok := commandHelp[cmd.name]
	if !ok {
		text = fmt.Sprintf("usage: garnet %s\n\n%s\n", cmd.name, cmd.summary)
	}
	return output{table: text}, nil
}

func (s *Service) cmdHelp(args []string, _ globals) (output, error) {
	return s.help(args)
}

func (s *Service) cmdVersion(_ []string, _ globals) (output, error) {
	return output{fields: map[string]any{"version": Version}, table: "garnet " + Version}, nil
}

// openStore opens the store selected by --store / GARNET_STORE / default and
// pins its clock to the service clock.
func (s *Service) openStore(g globals) (*store.Store, error) {
	st, err := s.OpenStore(g.store)
	if err != nil {
		return nil, err
	}
	now := s.Now
	if now == nil {
		now = func() time.Time { return time.Now().UTC() }
	}
	st.Now = now
	return st, nil
}

// openStoreWithPolicy also loads routing.json. A missing file yields a nil
// policy; a malformed one is an error.
func (s *Service) openStoreWithPolicy(g globals) (*store.Store, *routing.Policy, error) {
	st, err := s.openStore(g)
	if err != nil {
		return nil, nil, err
	}
	policy, err := routing.Load(st.Root)
	if err != nil {
		return nil, nil, err
	}
	return st, policy, nil
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
