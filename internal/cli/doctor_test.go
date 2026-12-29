package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/argon-oss/garnet/internal/store"
	"github.com/argon-oss/garnet/internal/tasks"
)

func TestDoctorHealthyStore(t *testing.T) {
	f := newFixture(t)
	obj := f.ok("doctor")
	if obj["store"] != f.dir && !strings.HasSuffix(obj["store"].(string), filepath.Base(f.dir)) {
		t.Fatalf("store = %v", obj["store"])
	}
	if obj["lock"] != nil {
		t.Fatalf("lock = %v, want null", obj["lock"])
	}
	if obj["fixed"] != false {
		t.Fatalf("fixed = %v", obj["fixed"])
	}
	if dirty := obj["dirty"].([]any); len(dirty) != 0 {
		t.Fatalf("dirty = %v", dirty)
	}
	if obj["branch"] != "main" || obj["origin"] != nil {
		t.Fatalf("branch/origin = %v / %v", obj["branch"], obj["origin"])
	}
	if problems := obj["problems"].([]any); len(problems) != 0 {
		t.Fatalf("problems = %v", problems)
	}
	code, out, _ := f.run("doctor")
	if code != 0 || !strings.Contains(out, "lock:   none") || !strings.Contains(out, "dirty:  none") || !strings.Contains(out, "status: healthy") {
		t.Fatalf("doctor table:\n%s", out)
	}
	f.usage("doctor", "extra")
}

func TestDoctorLockActiveAndStale(t *testing.T) {
	f := newFixture(t)
	// A fresh lock is reported as active; --fix-lock refuses to remove it.
	writeStoreFile(t, f.dir, ".git/garnet.lock", "pid=4242\nagent=deepseek\ntime=2026-12-28T09:58:00Z\n")
	obj := f.ok("doctor")
	lock := obj["lock"].(map[string]any)
	if lock["pid"].(float64) != 4242 || lock["agent"] != "deepseek" || lock["stale"] != false || lock["removed"] != false {
		t.Fatalf("lock = %v", lock)
	}
	if lock["ageSeconds"].(float64) != 120 {
		t.Fatalf("age = %v", lock["ageSeconds"])
	}
	problems := obj["problems"].([]any)
	if len(problems) != 1 || !strings.Contains(problems[0].(string), "held by deepseek") {
		t.Fatalf("problems = %v", problems)
	}
	// --fix-lock on a fresh lock is a store_locked refusal and keeps the file.
	obj = f.fail(tasks.CodeStoreLocked, "doctor", "--fix-lock")
	if !strings.Contains(obj["error"].(string), "not stale yet") {
		t.Fatalf("fresh fix-lock error = %v", obj["error"])
	}
	if _, err := os.Stat(filepath.Join(f.dir, ".git/garnet.lock")); err != nil {
		t.Fatalf("fresh lock was removed: %v", err)
	}

	// Ten minutes and one second after the holder wrote it (09:58), the lock
	// is stale: 10:08:01.
	f.now = time.Date(2026, 12, 28, 10, 8, 1, 0, time.UTC)
	_ = clock
	obj = f.ok("doctor")
	lock = obj["lock"].(map[string]any)
	if lock["stale"] != true || lock["removed"] != false {
		t.Fatalf("stale lock = %v", lock)
	}
	problems = obj["problems"].([]any)
	if len(problems) != 1 || !strings.Contains(problems[0].(string), "doctor --fix-lock") {
		t.Fatalf("stale problems = %v", problems)
	}
	// doctor without --fix-lock never removes the lock.
	if _, err := os.Stat(filepath.Join(f.dir, ".git/garnet.lock")); err != nil {
		t.Fatalf("doctor removed lock without --fix-lock: %v", err)
	}
	// A mutation still fails with store_locked naming the holder and the fix.
	f.fail(tasks.CodeStoreLocked, "release", "1", "--agent", "muse")

	// --fix-lock removes the stale lock.
	code, _, _ := f.run("doctor", "--fix-lock")
	if code != 0 {
		t.Fatalf("doctor --fix-lock exit %d", code)
	}
	obj = f.ok("doctor", "--fix-lock")
	// Second run: no lock left, so there is nothing to remove.
	if obj["lock"] != nil || obj["fixed"] != false {
		t.Fatalf("after fix: lock=%v fixed=%v", obj["lock"], obj["fixed"])
	}
	if _, err := os.Stat(filepath.Join(f.dir, ".git/garnet.lock")); !os.IsNotExist(err) {
		t.Fatalf("stale lock still present: %v", err)
	}
	// Mutations work again.
	f.ok("release", "1", "--agent", "muse")
}

func TestDoctorReportsDirtyTreeAndOrigin(t *testing.T) {
	f := newFixture(t)
	bare := filepath.Join(t.TempDir(), "origin.git")
	if err := os.MkdirAll(bare, 0o755); err != nil {
		t.Fatal(err)
	}
	git(t, bare, "init", "-q", "--bare", "-b", "main")
	git(t, f.dir, "remote", "add", "origin", bare)
	git(t, f.dir, "push", "-q", "-u", "origin", "main")
	obj := f.ok("doctor")
	origin := obj["origin"].(map[string]any)
	if origin["present"] != true || origin["ahead"].(float64) != 0 || origin["behind"].(float64) != 0 {
		t.Fatalf("origin = %v", origin)
	}
	// One local commit makes the clone ahead by one.
	writeStoreFile(t, f.dir, "tasks/0006-added.json", taskJSON(t, &tasks.Task{
		Schema: 1, ID: 6, Title: "Added", Kind: tasks.KindTask, State: tasks.StateInbox, Project: "glyph", Created: "2026-12-28", Updated: "2026-12-28",
	}))
	git(t, f.dir, "add", "tasks/0006-added.json")
	git(t, f.dir, "commit", "-q", "-m", "task 6: add")
	// Dirty the working tree with one modified and one untracked file.
	writeStoreFile(t, f.dir, "routing.json", testRouting+"\n")
	writeStoreFile(t, f.dir, "scratch.local", "notes")
	obj = f.ok("doctor")
	origin = obj["origin"].(map[string]any)
	if origin["ahead"].(float64) != 1 || origin["behind"].(float64) != 0 {
		t.Fatalf("origin = %v", origin)
	}
	dirty := obj["dirty"].([]any)
	if len(dirty) != 2 {
		t.Fatalf("dirty = %v, want routing.json and scratch.local", dirty)
	}
	joined := ""
	for _, d := range dirty {
		joined += d.(string) + " "
	}
	if !strings.Contains(joined, "routing.json") || !strings.Contains(joined, "scratch.local") {
		t.Fatalf("dirty = %v", dirty)
	}
	code, out, _ := f.run("doctor")
	if code != 0 || !strings.Contains(out, "dirty:  routing.json, scratch.local") || !strings.Contains(out, "origin: ahead 1, behind 0 of origin/main") {
		t.Fatalf("doctor table:\n%s", out)
	}
}

// writeTempGitconfig writes a gitconfig file under t.TempDir() and returns
// its path.
func writeTempGitconfig(t *testing.T, name, email string, sign bool) string {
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

func TestDoctorReportsGitIdentityFromGarnetGitconfig(t *testing.T) {
	f := newFixture(t)
	bot := writeTempGitconfig(t, "Bot Doctor", "bot-doctor@test", false)
	hostile := writeTempGitconfig(t, "Hostile", "hostile@test", true)
	t.Setenv("GIT_CONFIG_GLOBAL", hostile)
	t.Setenv(store.EnvGitConfig, bot)

	obj := f.ok("doctor")
	gitInfo := obj["git"].(map[string]any)
	if gitInfo["config"] != bot || gitInfo["userName"] != "Bot Doctor" || gitInfo["userEmail"] != "bot-doctor@test" || gitInfo["sign"] != false {
		t.Fatalf("git = %v", gitInfo)
	}
	code, out, _ := f.run("doctor")
	if code != 0 || !strings.Contains(out, "Bot Doctor <bot-doctor@test> (signing off)") || !strings.Contains(out, bot+" (GARNET_GITCONFIG)") {
		t.Fatalf("doctor table:\n%s", out)
	}
}

func TestDoctorReportsAmbientGitIdentityWhenUnset(t *testing.T) {
	f := newFixture(t)
	ambient := writeTempGitconfig(t, "Ambient Doctor", "ambient-doctor@test", true)
	t.Setenv("GIT_CONFIG_GLOBAL", ambient)
	t.Setenv(store.EnvGitConfig, "")

	obj := f.ok("doctor")
	gitInfo := obj["git"].(map[string]any)
	if gitInfo["config"] != "" || gitInfo["userName"] != "Ambient Doctor" || gitInfo["userEmail"] != "ambient-doctor@test" || gitInfo["sign"] != true {
		t.Fatalf("git = %v", gitInfo)
	}
	code, out, _ := f.run("doctor")
	if code != 0 || !strings.Contains(out, "Ambient Doctor <ambient-doctor@test> (signing on)") || !strings.Contains(out, "ambient (GARNET_GITCONFIG unset)") {
		t.Fatalf("doctor table:\n%s", out)
	}
}

func TestDoctorInitGitconfig(t *testing.T) {
	f := newFixture(t)
	path := filepath.Join(t.TempDir(), "nested", "deep", "gitconfig")
	t.Setenv(store.EnvGitConfig, path)

	obj := f.ok("doctor", "--init-gitconfig")
	if obj["path"] != path || obj["created"] != true {
		t.Fatalf("init-gitconfig = %v", obj)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	want := "[user]\n\tname = Argon OSS\n\temail = bot@argon-oss.dev\n[commit]\n\tgpgsign = false\n[tag]\n\tgpgSign = false\n[push]\n\tautoSetupRemote = true\n"
	if string(data) != want {
		t.Fatalf("created gitconfig = %q, want %q", data, want)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o644 {
		t.Fatalf("gitconfig mode = %v, %v; want 0644", info.Mode().Perm(), err)
	}
	// A second run refuses with git_failed and never overwrites.
	obj = f.fail(tasks.CodeGitFailed, "doctor", "--init-gitconfig")
	if !strings.Contains(obj["error"].(string), path) || !strings.Contains(obj["error"].(string), "already exists") {
		t.Fatalf("refusal = %v", obj["error"])
	}
	after, _ := os.ReadFile(path)
	if string(after) != want {
		t.Fatal("existing gitconfig was overwritten")
	}
	// --fix-lock and --init-gitconfig are mutually exclusive.
	f.usage("doctor", "--init-gitconfig", "--fix-lock")
	// Table mode prints the created path.
	tablePath := filepath.Join(t.TempDir(), "table", "gitconfig")
	t.Setenv(store.EnvGitConfig, tablePath)
	code, out, _ := f.run("doctor", "--init-gitconfig")
	if code != 0 || !strings.Contains(out, tablePath) {
		t.Fatalf("init-gitconfig table code=%d out=%q", code, out)
	}
}

func TestDoctorInitGitconfigDefaultPath(t *testing.T) {
	f := newFixture(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv(store.EnvGitConfig, "")
	obj := f.ok("doctor", "--init-gitconfig")
	want := filepath.Join(home, ".local", "share", "argon", "gitconfig")
	if obj["path"] != want || obj["created"] != true {
		t.Fatalf("init-gitconfig default = %v, want path %s", obj, want)
	}
	if _, err := os.Stat(want); err != nil {
		t.Fatalf("default gitconfig not created: %v", err)
	}
}
