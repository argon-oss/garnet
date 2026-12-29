package store

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/argon-oss/garnet/internal/tasks"
)

// EnvGitConfig is the environment variable that selects an isolated global
// git config for store subprocesses. When it is set, every git invocation
// runs with GIT_CONFIG_GLOBAL set to its value and GIT_CONFIG_NOSYSTEM=1, so
// store commits use that identity instead of the caller's ~/.gitconfig.
// When it is empty (unset) git behavior is unchanged.
const EnvGitConfig = "GARNET_GITCONFIG"

// DefaultGitConfigPathRel is the default isolated git config location
// relative to the home directory, used by doctor --init-gitconfig when
// GARNET_GITCONFIG is unset.
const DefaultGitConfigPathRel = ".local/share/argon/gitconfig"

// DefaultGitConfigContent is the bot identity written by
// doctor --init-gitconfig.
const DefaultGitConfigContent = "[user]\n" +
	"\tname = Argon OSS\n" +
	"\temail = bot@argon-oss.dev\n" +
	"[commit]\n" +
	"\tgpgsign = false\n" +
	"[tag]\n" +
	"\tgpgSign = false\n" +
	"[push]\n" +
	"\tautoSetupRemote = true\n"

// GitConfigPath returns the GARNET_GITCONFIG value, or "" when unset.
func GitConfigPath() string { return os.Getenv(EnvGitConfig) }

// DefaultGitConfigPath returns the GARNET_GITCONFIG value when set, else
// ~/.local/share/argon/gitconfig.
func DefaultGitConfigPath() (string, error) {
	if p := GitConfigPath(); p != "" {
		return p, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", tasks.Wrap(tasks.CodeGitFailed, err, "locate home directory for default gitconfig")
	}
	return filepath.Join(home, DefaultGitConfigPathRel), nil
}

// validateGitConfig reports a git_failed domain error when path is set but
// does not name an existing file. A set-but-missing GARNET_GITCONFIG must
// fail loudly instead of being silently ignored (which would fall back to
// the caller's personal identity).
func validateGitConfig(path string) error {
	if path == "" {
		return nil
	}
	fi, err := os.Stat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return tasks.Errorf(tasks.CodeGitFailed, "%s=%s does not exist; run `garnet doctor --init-gitconfig` to create it or unset %s", EnvGitConfig, path, EnvGitConfig)
		}
		return tasks.Wrap(tasks.CodeGitFailed, err, "%s=%s is not accessible", EnvGitConfig, path)
	}
	if fi.IsDir() {
		return tasks.Errorf(tasks.CodeGitFailed, "%s=%s is a directory, not a gitconfig file", EnvGitConfig, path)
	}
	return nil
}

// gitEnv builds the environment for a git subprocess: the caller's
// environment plus LC_ALL=C and GIT_TERMINAL_PROMPT=0, and — only when
// GARNET_GITCONFIG is non-empty — GIT_CONFIG_GLOBAL=<path> with
// GIT_CONFIG_NOSYSTEM=1 overriding any inherited values. When the variable
// is unset no git config variables are added or removed.
func gitEnv() ([]string, error) {
	path := GitConfigPath()
	if err := validateGitConfig(path); err != nil {
		return nil, err
	}
	env := os.Environ()
	if path != "" {
		env = filterEnvKeys(env, "GIT_CONFIG_GLOBAL", "GIT_CONFIG_NOSYSTEM")
		env = append(env, "GIT_CONFIG_GLOBAL="+path, "GIT_CONFIG_NOSYSTEM=1")
	}
	env = append(env, "LC_ALL=C", "GIT_TERMINAL_PROMPT=0")
	return env, nil
}

// filterEnvKeys drops entries for the named keys so appended values win.
func filterEnvKeys(env []string, keys ...string) []string {
	out := env[:0:0]
	for _, kv := range env {
		key, _, _ := strings.Cut(kv, "=")
		skip := false
		for _, k := range keys {
			if key == k {
				skip = true
				break
			}
		}
		if !skip {
			out = append(out, kv)
		}
	}
	return out
}

// GitIdentity is the effective git identity for store commits: the
// user.name/user.email and commit signing that git (with this store's
// environment) would use.
type GitIdentity struct {
	// Config is the GARNET_GITCONFIG path in effect, or "" when unset.
	Config    string `json:"config"`
	UserName  string `json:"userName"`
	UserEmail string `json:"userEmail"`
	// Sign reports whether commit.gpgsign is effectively true.
	Sign bool `json:"sign"`
}

// GitIdentity reads the effective identity with git -C <root> config using
// the same environment commits run with, so the result matches what a
// commit will use. Missing keys yield empty/false values, not an error.
func (s *Store) GitIdentity() (GitIdentity, error) {
	id := GitIdentity{Config: GitConfigPath()}
	name, found, err := s.gitConfigValue("config", "--get", "user.name")
	if err != nil {
		return id, err
	}
	if found {
		id.UserName = name
	}
	email, found, err := s.gitConfigValue("config", "--get", "user.email")
	if err != nil {
		return id, err
	}
	if found {
		id.UserEmail = email
	}
	sign, found, err := s.gitConfigValue("config", "--bool", "--get", "commit.gpgsign")
	if err != nil {
		return id, err
	}
	if found {
		id.Sign = sign == "true"
	}
	return id, nil
}

// gitConfigValue runs a git config read and reports (value, found).
// git exits 1 when the key is unset; that is found=false, not an error.
func (s *Store) gitConfigValue(args ...string) (string, bool, error) {
	cmd, err := s.gitCommand(args...)
	if err != nil {
		return "", false, err
	}
	var stdout, stderr strings.Builder
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if exit, ok := err.(interface{ ExitCode() int }); ok && exit.ExitCode() == 1 {
			return "", false, nil
		}
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return "", false, tasks.Errorf(tasks.CodeGitFailed, "git %s: %s", strings.Join(args, " "), msg)
	}
	return strings.TrimSpace(stdout.String()), true, nil
}

// InitGitConfig writes DefaultGitConfigContent to the GARNET_GITCONFIG
// path (or ~/.local/share/argon/gitconfig when unset), creating parent
// directories (0755) and the file (0644). It refuses with git_failed when
// the file already exists; an existing file is never overwritten.
func InitGitConfig() (path string, created bool, err error) {
	path, err = DefaultGitConfigPath()
	if err != nil {
		return "", false, err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return path, false, tasks.Wrap(tasks.CodeGitFailed, err, "create gitconfig directory %s", dir)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return path, false, tasks.Errorf(tasks.CodeGitFailed, "gitconfig %s already exists; refusing to overwrite", path)
		}
		return path, false, tasks.Wrap(tasks.CodeGitFailed, err, "create gitconfig %s", path)
	}
	// Ensure 0644 regardless of umask, and remove a partial file on failure
	// so a later run can retry instead of hitting the exists-refusal.
	ok := false
	defer func() {
		if !ok {
			_ = os.Remove(path)
		}
	}()
	if err := f.Chmod(0o644); err != nil {
		f.Close()
		return path, false, tasks.Wrap(tasks.CodeGitFailed, err, "chmod gitconfig %s", path)
	}
	if _, err := f.WriteString(DefaultGitConfigContent); err != nil {
		f.Close()
		return path, false, tasks.Wrap(tasks.CodeGitFailed, err, "write gitconfig %s", path)
	}
	if err := f.Close(); err != nil {
		return path, false, tasks.Wrap(tasks.CodeGitFailed, err, "close gitconfig %s", path)
	}
	ok = true
	return path, true, nil
}
