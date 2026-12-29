package store

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/argon-oss/garnet/internal/tasks"
)

// unsetEnv removes key from the process environment for the test (a present
// but empty GIT_AUTHOR_NAME would still be honored by git), restoring the
// previous value afterwards.
func unsetEnv(t *testing.T, key string) {
	t.Helper()
	old, had := os.LookupEnv(key)
	if err := os.Unsetenv(key); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if had {
			_ = os.Setenv(key, old)
		} else {
			_ = os.Unsetenv(key)
		}
	})
}

// clearAuthorEnv drops GIT_AUTHOR_*/GIT_COMMITTER_* so commit identity
// comes only from git config, as in a clean agent environment.
func clearAuthorEnv(t *testing.T) {
	t.Helper()
	for _, k := range []string{"GIT_AUTHOR_NAME", "GIT_AUTHOR_EMAIL", "GIT_COMMITTER_NAME", "GIT_COMMITTER_EMAIL"} {
		unsetEnv(t, k)
	}
}

func writeGitconfig(t *testing.T, name, email string, sign bool) string {
	t.Helper()
	signVal := "false"
	if sign {
		signVal = "true"
	}
	p := filepath.Join(t.TempDir(), "gitconfig")
	content := "[user]\n\tname = " + name + "\n\temail = " + email + "\n[commit]\n\tgpgsign = " + signVal + "\n"
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func commitIdentity(t *testing.T, dir string) string {
	t.Helper()
	return runGitT(t, dir, "log", "-1", "--format=%an|%ae|%cn|%ce")
}

func claimTask2(t *testing.T, s *Store) {
	t.Helper()
	if _, err := s.Update(2, CommitSpec{Agent: "deepseek", Subject: "claim by deepseek"}, func(task *tasks.Task) (*tasks.Task, bool, error) {
		next, already, err := tasks.Claim(task, "deepseek", t0, time.Hour, func(int) bool { return true })
		return next, !already, err
	}); err != nil {
		t.Fatalf("Update: %v", err)
	}
}

func TestGitconfigEnvIdentityUsedWhenGarnetGitconfigSet(t *testing.T) {
	dir := newRepo(t)
	bot := writeGitconfig(t, "Bot Test", "bot@test", false)
	hostile := writeGitconfig(t, "Hostile", "hostile@test", false)
	clearAuthorEnv(t)
	// The ambient global config disagrees; GARNET_GITCONFIG must win.
	t.Setenv("GIT_CONFIG_GLOBAL", hostile)
	t.Setenv(EnvGitConfig, bot)

	s := openRepo(t, dir)
	claimTask2(t, s)
	if got := commitIdentity(t, dir); got != "Bot Test|bot@test|Bot Test|bot@test" {
		t.Fatalf("commit identity = %q, want bot identity", got)
	}
	id, err := s.GitIdentity()
	if err != nil {
		t.Fatalf("GitIdentity: %v", err)
	}
	if id.Config != bot || id.UserName != "Bot Test" || id.UserEmail != "bot@test" || id.Sign {
		t.Fatalf("identity = %+v", id)
	}
}

func TestGitconfigAmbientIdentityUsedWhenUnset(t *testing.T) {
	dir := newRepo(t)
	ambient := writeGitconfig(t, "Ambient Test", "ambient@test", false)
	clearAuthorEnv(t)
	t.Setenv("GIT_CONFIG_GLOBAL", ambient)
	t.Setenv(EnvGitConfig, "")

	s := openRepo(t, dir)
	claimTask2(t, s)
	if got := commitIdentity(t, dir); got != "Ambient Test|ambient@test|Ambient Test|ambient@test" {
		t.Fatalf("commit identity = %q, want ambient identity", got)
	}
	id, err := s.GitIdentity()
	if err != nil {
		t.Fatalf("GitIdentity: %v", err)
	}
	if id.Config != "" || id.UserName != "Ambient Test" || id.UserEmail != "ambient@test" || id.Sign {
		t.Fatalf("identity = %+v", id)
	}
	// Signing on is reported read-only (a real signed commit would need
	// gpg, which tests must not require).
	if err := os.WriteFile(ambient, []byte("[user]\n\tname = Ambient Test\n\temail = ambient@test\n[commit]\n\tgpgsign = true\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	id, err = s.GitIdentity()
	if err != nil || !id.Sign {
		t.Fatalf("signed identity = %+v, %v; want sign=true", id, err)
	}
}

func TestGitconfigNonexistentPathFails(t *testing.T) {
	dir := newRepo(t)
	missing := filepath.Join(t.TempDir(), "does-not-exist", "gitconfig")
	t.Setenv(EnvGitConfig, missing)
	_, err := Open(dir)
	if tasks.CodeOf(err) != tasks.CodeGitFailed {
		t.Fatalf("Open with missing GARNET_GITCONFIG: %v (%s)", err, tasks.CodeOf(err))
	}
	if !strings.Contains(err.Error(), missing) || !strings.Contains(err.Error(), EnvGitConfig) {
		t.Fatalf("error must name the variable and path: %v", err)
	}
}

func TestInitGitConfigCreatesDefaultAndRefusesOverwrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "deeper", "gitconfig")
	t.Setenv(EnvGitConfig, path)

	got, created, err := InitGitConfig()
	if err != nil || !created || got != path {
		t.Fatalf("InitGitConfig = %q, %v, %v", got, created, err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	want := "[user]\n\tname = Argon OSS\n\temail = bot@argon-oss.dev\n[commit]\n\tgpgsign = false\n[tag]\n\tgpgSign = false\n[push]\n\tautoSetupRemote = true\n"
	if string(data) != want {
		t.Fatalf("gitconfig content = %q, want %q", data, want)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o644 {
		t.Fatalf("gitconfig mode = %v, %v; want 0644", info.Mode().Perm(), err)
	}
	if info, err := os.Stat(filepath.Dir(path)); err != nil || info.Mode().Perm() != 0o755 {
		t.Fatalf("parent mode = %v, %v; want 0755", info.Mode().Perm(), err)
	}
	// A second init refuses (git_failed) and never overwrites.
	if _, _, err := InitGitConfig(); tasks.CodeOf(err) != tasks.CodeGitFailed || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("second InitGitConfig: %v (%s)", err, tasks.CodeOf(err))
	}
	after, _ := os.ReadFile(path)
	if string(after) != want {
		t.Fatal("existing gitconfig was overwritten")
	}
}

func TestInitGitConfigDefaultPathUsesHome(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv(EnvGitConfig, "")
	got, created, err := InitGitConfig()
	want := filepath.Join(home, ".local", "share", "argon", "gitconfig")
	if err != nil || !created || got != want {
		t.Fatalf("InitGitConfig = %q, %v, %v; want %q", got, created, err, want)
	}
	if _, err := os.Stat(want); err != nil {
		t.Fatalf("default gitconfig not created: %v", err)
	}
}
