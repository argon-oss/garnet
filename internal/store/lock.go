package store

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/argon-oss/garnet/internal/tasks"
)

// LockFileName is the lock file inside the git directory. It is never
// committed.
const LockFileName = "garnet.lock"

// LockStaleAfter is the age after which a lock is reported stale and may be
// removed with doctor --fix-lock. Locks are never removed automatically.
const LockStaleAfter = 10 * time.Minute

// Lock is the content of the lock file.
type Lock struct {
	PID   int
	Agent string
	Time  time.Time
}

// Age returns how old the lock is at now; negative when now precedes Time.
func (l Lock) Age(now time.Time) time.Duration { return now.Sub(l.Time) }

// Stale reports whether the lock is older than LockStaleAfter.
func (l Lock) Stale(now time.Time) bool { return l.Age(now) > LockStaleAfter }

// String renders the lock as stored in the file.
func (l Lock) String() string {
	return fmt.Sprintf("pid=%d\nagent=%s\ntime=%s\n", l.PID, l.Agent, l.Time.UTC().Truncate(time.Second).Format(tasks.TimeLayout))
}

// LockPath returns the absolute lock file path.
func (s *Store) LockPath() string { return filepath.Join(s.GitDir, LockFileName) }

// ReadLock parses the lock file. It returns the zero Lock and os.ErrNotExist
// when no lock is held. A malformed lock file yields a zero-time lock with
// the raw content kept in Agent-free fields, which callers report as stale.
func (s *Store) ReadLock() (Lock, error) {
	data, err := os.ReadFile(s.LockPath())
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return Lock{}, os.ErrNotExist
		}
		return Lock{}, tasks.Wrap(tasks.CodeInternal, err, "read lock file")
	}
	var l Lock
	for _, line := range strings.Split(string(data), "\n") {
		key, val, ok := strings.Cut(strings.TrimSpace(line), "=")
		if !ok {
			continue
		}
		switch key {
		case "pid":
			l.PID, _ = strconv.Atoi(val)
		case "agent":
			l.Agent = val
		case "time":
			l.Time, _ = time.Parse(tasks.TimeLayout, val)
		}
	}
	return l, nil
}

// lockError builds the store_locked refusal naming the holder and how to
// clear a stale lock.
func lockError(l Lock, now time.Time) error {
	age := l.Age(now).Round(time.Second)
	msg := fmt.Sprintf("store is locked by %s (pid %d, %s ago)", l.Agent, l.PID, age)
	if l.Stale(now) {
		msg += fmt.Sprintf("; the lock is stale, run `garnet doctor --fix-lock` to remove it")
	}
	return tasks.Errorf(tasks.CodeStoreLocked, "%s", msg)
}

// AcquireLock takes the exclusive store lock for the given agent. It never
// waits and never removes an existing lock, even a stale one.
func (s *Store) AcquireLock(agent string) (func(), error) {
	now := s.now()
	if existing, err := s.ReadLock(); err == nil {
		return nil, lockError(existing, now)
	}
	path := s.LockPath()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			if existing, rerr := s.ReadLock(); rerr == nil {
				return nil, lockError(existing, now)
			}
			return nil, tasks.Errorf(tasks.CodeStoreLocked, "store is locked (%s)", path)
		}
		return nil, tasks.Wrap(tasks.CodeInternal, err, "create lock file")
	}
	lock := Lock{PID: os.Getpid(), Agent: agent, Time: now}
	if _, err := f.WriteString(lock.String()); err != nil {
		f.Close()
		os.Remove(path)
		return nil, tasks.Wrap(tasks.CodeInternal, err, "write lock file")
	}
	if err := f.Close(); err != nil {
		os.Remove(path)
		return nil, tasks.Wrap(tasks.CodeInternal, err, "close lock file")
	}
	return func() { _ = os.Remove(path) }, nil
}

// FixLock removes the lock file when it is older than LockStaleAfter. It
// returns the removed lock, or os.ErrNotExist when no lock was present.
func (s *Store) FixLock() (Lock, error) {
	l, err := s.ReadLock()
	if err != nil {
		return Lock{}, err
	}
	if !l.Stale(s.now()) {
		return l, tasks.Errorf(tasks.CodeStoreLocked, "lock is not stale yet (age %s, stale after %s)", l.Age(s.now()).Round(time.Second), LockStaleAfter)
	}
	if err := os.Remove(s.LockPath()); err != nil && !errors.Is(err, os.ErrNotExist) {
		return l, tasks.Wrap(tasks.CodeInternal, err, "remove stale lock")
	}
	return l, nil
}
