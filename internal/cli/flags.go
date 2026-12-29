package cli

import (
	"fmt"
	"strconv"
	"strings"
)

// flagKind describes how a flag consumes arguments.
type flagKind int

const (
	flagBool flagKind = iota
	flagString
	flagInt
	flagStringSlice
	flagDuration
)

// flagDef declares one command flag.
type flagDef struct {
	name   string
	short  string
	kind   flagKind
	value  string // help placeholder
	usage  string
	repeat bool // StringSlice flags may be given more than once
}

// parsed holds the values of the flags given on the command line.
type parsed struct {
	values map[string][]string
}

func (p *parsed) has(name string) bool { return len(p.values[name]) > 0 }

func (p *parsed) str(name string) string {
	v := p.values[name]
	if len(v) == 0 {
		return ""
	}
	return v[len(v)-1]
}

func (p *parsed) all(name string) []string { return p.values[name] }

func (p *parsed) boolean(name string) bool {
	v := p.values[name]
	if len(v) == 0 {
		return false
	}
	b, _ := strconv.ParseBool(v[len(v)-1])
	return b
}

// usageError is a command-line usage problem; it exits with status 2.
type usageError struct {
	msg string
}

func (e *usageError) Error() string { return e.msg }

func usagef(format string, args ...any) error {
	return &usageError{msg: fmt.Sprintf(format, args...)}
}

// parseArgs splits args into positionals and flag values according to defs.
// Flags and positionals may be interleaved. "--" ends flag parsing. Unknown
// flags, missing values and malformed numbers are usage errors. Negative
// numbers are treated as values, not flags.
func parseArgs(args []string, defs []flagDef) ([]string, *parsed, error) {
	byName := map[string]*flagDef{}
	for i := range defs {
		d := &defs[i]
		byName["--"+d.name] = d
		if d.short != "" {
			byName["-"+d.short] = d
		}
	}
	p := &parsed{values: map[string][]string{}}
	var positional []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			positional = append(positional, args[i+1:]...)
			break
		}
		if !strings.HasPrefix(arg, "-") || arg == "-" {
			positional = append(positional, arg)
			continue
		}
		name, inline, hasInline := strings.Cut(arg, "=")
		def, ok := byName[name]
		if !ok {
			return nil, nil, usagef("unknown flag %s", name)
		}
		if def.kind == flagBool {
			val := "true"
			if hasInline {
				if inline != "true" && inline != "false" {
					return nil, nil, usagef("flag --%s expects true or false, got %q", def.name, inline)
				}
				val = inline
			}
			p.values[def.name] = append(p.values[def.name], val)
			continue
		}
		var val string
		if hasInline {
			val = inline
		} else {
			if i+1 >= len(args) {
				return nil, nil, usagef("flag %s requires a value", name)
			}
			i++
			val = args[i]
		}
		switch def.kind {
		case flagInt:
			if _, err := strconv.Atoi(val); err != nil {
				return nil, nil, usagef("flag --%s expects an integer, got %q", def.name, val)
			}
		case flagDuration:
			if _, err := parseLease(val); err != nil {
				return nil, nil, usagef("flag --%s: %v", def.name, err)
			}
		}
		p.values[def.name] = append(p.values[def.name], val)
	}
	return positional, p, nil
}
