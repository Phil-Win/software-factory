package factory

// The work is moved onto the latest base before the checks and the PR, and test commands with
// placeholders are refused (both found on Polylabs 2026-12-22: a request built on a base from
// before its dependency merged, and a test command with a <local test database URL> placeholder).

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func gitEnv(t *testing.T) {
	for k, v := range map[string]string{"GIT_AUTHOR_NAME": "t", "GIT_AUTHOR_EMAIL": "t@t", "GIT_COMMITTER_NAME": "t", "GIT_COMMITTER_EMAIL": "t@t"} {
		t.Setenv(k, v)
	}
}

// syncRepo returns a clone (on branch work, from the upstream's first commit) and a function
// that lands a commit on upstream main from a second clone.
func syncRepo(t *testing.T) (dir string, land func(file, body string)) {
	t.Helper()
	gitEnv(t)
	root := t.TempDir()
	seedRepo(t, root, "app", false)
	dir = filepath.Join(root, "repos", "app")
	sh(t, dir, "git", "fetch", "-q", "upstream")
	sh(t, dir, "git", "checkout", "-q", "-B", "work", "upstream/main")
	other := filepath.Join(root, "other")
	sh(t, root, "git", "clone", "-q", filepath.Join(root, "upstream-app.git"), "other")
	land = func(file, body string) {
		os.MkdirAll(filepath.Dir(filepath.Join(other, file)), 0o755)
		os.WriteFile(filepath.Join(other, file), []byte(body), 0o644)
		sh(t, other, "git", "add", ".")
		sh(t, other, "git", "commit", "-q", "-m", "land "+file)
		sh(t, other, "git", "push", "-q", "origin", "main")
	}
	return dir, land
}

func read(t *testing.T, dir, file string) string {
	b, err := os.ReadFile(filepath.Join(dir, file))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestSyncBaseNoOpWhenCurrent(t *testing.T) {
	dir, _ := syncRepo(t)
	os.WriteFile(filepath.Join(dir, "new.txt"), []byte("x\n"), 0o644)
	moved, err := syncBase(context.Background(), dir, "main")
	if err != nil || moved {
		t.Fatalf("moved=%t err=%v", moved, err)
	}
	if s, _ := git(context.Background(), dir, "status", "--porcelain"); s != "?? new.txt" {
		t.Fatalf("status %q", s)
	}
}

// The base moved: committed and uncommitted work both land on the new base, and the edits stay
// uncommitted.
func TestSyncBaseMovesWork(t *testing.T) {
	ctx := context.Background()
	dir, land := syncRepo(t)
	os.WriteFile(filepath.Join(dir, "a.txt"), []byte("a\n"), 0o644)
	sh(t, dir, "git", "add", ".")
	sh(t, dir, "git", "commit", "-q", "-m", "a")
	os.WriteFile(filepath.Join(dir, "b.txt"), []byte("b\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "README"), []byte("app\nedited\n"), 0o644)
	land("dep.txt", "dependency\n")

	moved, err := syncBase(ctx, dir, "main")
	if err != nil || !moved {
		t.Fatalf("moved=%t err=%v", moved, err)
	}
	if _, err := git(ctx, dir, "merge-base", "--is-ancestor", "upstream/main", "HEAD"); err != nil {
		t.Fatal("HEAD isn't on the new base")
	}
	if read(t, dir, "dep.txt") != "dependency\n" || read(t, dir, "a.txt") != "a\n" || read(t, dir, "b.txt") != "b\n" {
		t.Fatal("files lost")
	}
	st, _ := git(ctx, dir, "status", "--porcelain")
	if !strings.Contains(st, "M README") || !strings.Contains(st, "?? b.txt") || strings.Contains(st, "a.txt") {
		t.Fatalf("edits should stay uncommitted, the commit stay committed: %q", st)
	}
	if n, _ := git(ctx, dir, "rev-list", "--count", "upstream/main..HEAD"); n != "1" {
		t.Fatalf("commits beyond base = %s, want 1", n)
	}
	if b, _ := git(ctx, dir, "branch", "--show-current"); b != "work" {
		t.Fatalf("branch %q", b)
	}
}

// The work carries a copy of what merged (the Polylabs case): after the move only the work's own
// change is left against the base.
func TestSyncBaseDropsMergedCopy(t *testing.T) {
	ctx := context.Background()
	dir, land := syncRepo(t)
	os.MkdirAll(filepath.Join(dir, "migrations"), 0o755)
	os.WriteFile(filepath.Join(dir, "migrations", "0001.sql"), []byte("create table a();\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "migrations", "0002.sql"), []byte("create table b();\n"), 0o644)
	sh(t, dir, "git", "add", "migrations/0001.sql")
	land("migrations/0001.sql", "create table a();\n")

	if moved, err := syncBase(ctx, dir, "main"); err != nil || !moved {
		t.Fatalf("moved=%t err=%v", moved, err)
	}
	sh(t, dir, "git", "add", "-A")
	if d, _ := git(ctx, dir, "diff", "--cached", "--name-only", "upstream/main"); d != "migrations/0002.sql" {
		t.Fatalf("change against base = %q, want only migrations/0002.sql", d)
	}
}

// A conflict leaves the worktree exactly as it was and names the file.
func TestSyncBaseConflictRestores(t *testing.T) {
	ctx := context.Background()
	dir, land := syncRepo(t)
	os.WriteFile(filepath.Join(dir, "README"), []byte("ours\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "new.txt"), []byte("n\n"), 0o644)
	head, _ := git(ctx, dir, "rev-parse", "HEAD")
	land("README", "theirs\n")

	moved, err := syncBase(ctx, dir, "main")
	if err == nil || moved || !strings.Contains(err.Error(), "README") {
		t.Fatalf("moved=%t err=%v", moved, err)
	}
	if h, _ := git(ctx, dir, "rev-parse", "HEAD"); h != head {
		t.Fatal("HEAD moved")
	}
	if read(t, dir, "README") != "ours\n" || read(t, dir, "new.txt") != "n\n" {
		t.Fatal("work changed")
	}
	if st, _ := git(ctx, dir, "status", "--porcelain"); st != "M README\n?? new.txt" {
		t.Fatalf("status %q", st)
	}
}

func TestPlaceholderCommands(t *testing.T) {
	bad := []string{
		"TEST_DATABASE_URL=<local test* database URL> uv run pytest -q",
		"pytest --db <DATABASE_URL>",
		"curl <url>",
	}
	good := []string{
		"uv run pytest -q tests/test_x.py",
		"go test ./... 2>&1",
		"python3 check.py < input.txt",
		"sort <in.txt >out.txt",
		"[ $a -lt 3 ] && echo ok",
	}
	for _, c := range bad {
		if len(placeholderCommands([]TestCommand{{Repo: "r", Command: c}})) != 1 {
			t.Errorf("not caught: %q", c)
		}
	}
	for _, c := range good {
		if got := placeholderCommands([]TestCommand{{Repo: "r", Command: c}}); len(got) != 0 {
			t.Errorf("false positive: %q", c)
		}
	}
}

// The conflict error names only the files git couldn't merge.
func TestSyncBaseConflictNamesOnlyConflictingFiles(t *testing.T) {
	ctx := context.Background()
	dir, land := syncRepo(t)
	os.WriteFile(filepath.Join(dir, "README"), []byte("ours\n"), 0o644)
	land("README", "theirs\n")
	land("other.txt", "unrelated\n")
	_, err := syncBase(ctx, dir, "main")
	var bc *baseConflict
	if !errors.As(err, &bc) || strings.Join(bc.Files, ",") != "README" {
		t.Fatalf("err=%v", err)
	}
}

func TestMigrationClashes(t *testing.T) {
	ctx := context.Background()
	dir, land := syncRepo(t)
	land("migrations/0001_a.sql", "a\n")
	land("migrations/0003_c.sql", "c\n")
	land("migrations/0003_d.sql", "d\n") // a duplicate already on the base isn't the work's
	sh(t, dir, "git", "fetch", "-q", "upstream")
	sh(t, dir, "git", "reset", "-q", "--hard", "upstream/main")
	os.WriteFile(filepath.Join(dir, "migrations", "0001_mine.sql"), []byte("x\n"), 0o644) // untracked, clashes
	os.WriteFile(filepath.Join(dir, "migrations", "0002_mine.sql"), []byte("x\n"), 0o644) // free
	os.MkdirAll(filepath.Join(dir, "migrations", "sub"), 0o755)
	os.WriteFile(filepath.Join(dir, "migrations", "sub", "0003_x.sql"), []byte("x\n"), 0o644) // not directly in dir
	got := migrationClashes(ctx, dir, "main", "migrations")
	if len(got) != 1 || got[0] != "migrations/0001_mine.sql (upstream/main has 0001_a.sql)" {
		t.Fatalf("got %q", got)
	}
	// committed on the branch counts too
	sh(t, dir, "git", "add", "migrations/0001_mine.sql")
	sh(t, dir, "git", "commit", "-q", "-m", "mine")
	if got := migrationClashes(ctx, dir, "main", "migrations"); len(got) != 1 {
		t.Fatalf("committed clash missed: %q", got)
	}
	if got := migrationClashes(ctx, dir, "main", ""); got != nil {
		t.Fatalf("no dir: %q", got)
	}
}
