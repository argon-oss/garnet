package tasks

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Encode renders t as canonical JSON: two-space indent, trailing newline and
// the struct field order of Task.
func Encode(t *Task) ([]byte, error) {
	c := t.Clone()
	c.normalize()
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(c); err != nil {
		return nil, Wrap(CodeInternal, err, "encode task %d", t.ID)
	}
	return buf.Bytes(), nil
}

// Decode parses and validates a task document. name is used in error
// messages (normally the store-relative path). Unknown fields are rejected.
func Decode(data []byte, name string) (*Task, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var t Task
	if err := dec.Decode(&t); err != nil {
		return nil, Errorf(CodeInvalidTask, "invalid task file %s: %v", name, err)
	}
	if dec.More() {
		return nil, Errorf(CodeInvalidTask, "invalid task file %s: trailing data after JSON document", name)
	}
	if err := Validate(&t); err != nil {
		return nil, Errorf(CodeInvalidTask, "invalid task file %s: %v", name, err)
	}
	return &t, nil
}

// ReadFile reads, decodes and validates the task file at path. When
// prefixLen is positive the file name must start with a zero-padded id of
// that width and the embedded id must match it.
func ReadFile(path string, prefixLen int) (*Task, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, Wrap(CodeInvalidTask, err, "read task file %s", path)
	}
	t, err := Decode(data, path)
	if err != nil {
		return nil, err
	}
	base := filepath.Base(path)
	if prefixLen > 0 {
		if len(base) < prefixLen || base[prefixLen] != '-' {
			return nil, Errorf(CodeInvalidTask, "invalid task file %s: name must be NNNN-slug.json", path)
		}
		n, err := strconv.Atoi(base[:prefixLen])
		if err != nil || n <= 0 || strconv.Itoa(n) != strings.TrimLeft(base[:prefixLen], "0") {
			return nil, Errorf(CodeInvalidTask, "invalid task file %s: bad id prefix", path)
		}
		if n != t.ID {
			return nil, Errorf(CodeInvalidTask, "invalid task file %s: id %d does not match file prefix", path, t.ID)
		}
	}
	return t, nil
}
