package factory

// The engineer brings the work onto a base that moved and conflicts with it, including a new
// migration whose number the base took meanwhile (found on Collectibles 2026-12-22: two pregrader
// requests built side by side, both adding migration 0046).

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Phil-Win/software-factory/internal/claude"
	"github.com/Phil-Win/software-factory/internal/config"
)

// conflictFlow: the build writes README, feature.txt and migrations/0005_add_widgets.sql while
// another change lands on upstream main touching README and adding migrations/0005_other.sql.
// resolve is what the engineer does when asked to rebase (nil: nothing).
func conflictFlow(t *testing.T, resolve func(dir string)) *flowEnv {
	t.Helper()
	var e *flowEnv
	e = newFlow(t, nil, func(o claude.Opts) (*claude.Result, error) {
		switch o.Schema {
		case schemaBA:
			return result(RoleBA, baOut{Status: "ready", Message: "- widgets", Title: "Widgets",
				Requirements: "# Widgets\n\nR1. feature file.", Kind: "feature", EstimateHours: 2}), nil
		case schemaTester:
			return result(RoleTester, testerOut{Status: "ready", Summary: "1 test",
				Commands: []TestCommand{{Repo: "app1", Command: "test -f feature.txt"}}}), nil
		case schemaEngineer:
			dir := filepath.Join(o.Dir, "app1")
			switch {
			case strings.Contains(o.Prompt, "Now build it"):
				writeNothingToDo(o)
				os.WriteFile(filepath.Join(dir, "feature.txt"), []byte("done\n"), 0o644)
				os.WriteFile(filepath.Join(dir, "README"), []byte("app1\nwidgets\n"), 0o644)
				os.MkdirAll(filepath.Join(dir, "migrations"), 0o755)
				os.WriteFile(filepath.Join(dir, "migrations", "0005_add_widgets.sql"), []byte("CREATE TABLE widgets (id int);\n"), 0o644)
				landUpstream(t, e.root, map[string]string{"README": "app1\ngadgets\n", "migrations/0005_other.sql": "CREATE TABLE gadgets (id int);\n"})
			case strings.Contains(o.Prompt, "couldn't bring the work onto the latest"):
				if resolve != nil {
					resolve(dir)
				}
			}
			return result(RoleEngineer, engOut{Status: "ready", Summary: "done"}), nil
		case schemaBACheck:
			return result(RoleBA, baCheckOut{Status: "pass", Notes: "R1 met", EstimateHours: 3}), nil
		}
		return nil, errors.New("unexpected schema")
	})
	e.cfg.Apps[0].Repos[0].Migrations = &config.Migrations{Dir: "migrations", Target: "the test database", Apply: "psql {file}"}
	return e
}

// landUpstream commits files on upstream main from a separate clone.
func landUpstream(t *testing.T, root string, files map[string]string) {
	other := filepath.Join(root, "other")
	if _, err := os.Stat(other); err != nil {
		sh(t, root, "git", "clone", "-q", filepath.Join(root, "upstream-app1.git"), "other")
	}
	for f, body := range files {
		os.MkdirAll(filepath.Dir(filepath.Join(other, f)), 0o755)
		os.WriteFile(filepath.Join(other, f), []byte(body), 0o644)
	}
	sh(t, other, "git", "add", ".")
	sh(t, other, "git", "commit", "-q", "-m", "landed meanwhile")
	sh(t, other, "git", "push", "-q", "origin", "main")
}

func gitOut(t *testing.T, dir string, args ...string) string {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func TestEngineerResolvesBaseConflict(t *testing.T) {
	e := conflictFlow(t, func(dir string) {
		// what the role file asks: wip commit, rebase, resolve keeping both, renumber, undo wip
		run := func(args ...string) string { return gitOut(t, dir, args...) }
		run("add", "-A")
		run("commit", "-qm", "wip")
		exec.Command("git", "-C", dir, "rebase", "upstream/main").Run() // stops on README
		os.WriteFile(filepath.Join(dir, "README"), []byte("app1\ngadgets\nwidgets\n"), 0o644)
		run("add", "README")
		cmd := exec.Command("git", "-C", dir, "-c", "core.editor=true", "rebase", "--continue")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("continue: %v %s", err, out)
		}
		run("reset", "-q", "--soft", "HEAD~1")
		run("reset", "-q")
		os.Rename(filepath.Join(dir, "migrations", "0005_add_widgets.sql"), filepath.Join(dir, "migrations", "0006_add_widgets.sql"))
	})
	e.start()
	e.c.NewRequest("C1", "U1", "100.1", "Add widgets")
	e.waitPost("gate", inThread("100.1", "Requirements ready"))
	e.c.Action(actApprove, "o/app1#7", "U1", "C1", "100.1")
	found := e.waitPost("issues", inThread("100.1", "doesn't apply cleanly")).Text
	for _, want := range []string{"app1: conflicts with `upstream/main` in README", "migrations/0005_add_widgets.sql (upstream/main has 0005_other.sql)"} {
		if !strings.Contains(found, want) {
			t.Errorf("issue post lacks %q:\n%s", want, found)
		}
	}
	e.waitPost("resolved", inThread("100.1", "The work is on the latest base now."))
	e.waitPost("pr", inThread("100.1", "PR ready"))

	rc := e.waitCall("rebase prompt", func(c runCall) bool { return strings.Contains(c.prompt, "couldn't bring the work onto the latest") })
	for _, want := range []string{"`upstream/main`", "branch `factory/7-", "Renumber", "Don't push"} {
		if !strings.Contains(rc.prompt, want) {
			t.Errorf("rebase prompt lacks %q", want)
		}
	}
	fork := filepath.Join(e.root, "fork-app1.git")
	branch := gitOut(t, fork, "for-each-ref", "--format=%(refname:short)", "refs/heads/factory/")
	files := gitOut(t, fork, "ls-tree", "-r", "--name-only", branch)
	if !strings.Contains(files, "migrations/0006_add_widgets.sql") || strings.Contains(files, "0005_add_widgets") || !strings.Contains(files, "0005_other.sql") {
		t.Errorf("pushed tree:\n%s", files)
	}
	if got := gitOut(t, fork, "show", branch+":README"); got != "app1\ngadgets\nwidgets" {
		t.Errorf("README = %q", got)
	}
	up := gitOut(t, filepath.Join(e.root, "other"), "rev-parse", "HEAD")
	if base := gitOut(t, fork, "merge-base", branch, up); base != up {
		t.Errorf("pushed branch isn't on the latest upstream main")
	}
}

// If the engineer leaves it unresolved, the request blocks naming what's still in the way, and the
// work is as it was.
func TestUnresolvedBaseConflictBlocks(t *testing.T) {
	e := conflictFlow(t, nil)
	e.start()
	e.c.NewRequest("C1", "U1", "100.1", "Add widgets")
	e.waitPost("gate", inThread("100.1", "Requirements ready"))
	e.c.Action(actApprove, "o/app1#7", "U1", "C1", "100.1")
	b := e.waitPost("blocked", inThread("100.1", "The work still isn't on the latest base")).Text
	if !strings.Contains(b, "README") || !strings.Contains(b, "0005_add_widgets.sql") {
		t.Errorf("block message:\n%s", b)
	}
	if e.count(inThread("100.1", "PR ready")) != 0 {
		t.Error("opened a PR anyway")
	}
	wt := filepath.Join(e.cfg.DataDir, "work", "t-7", "app1")
	if got, _ := os.ReadFile(filepath.Join(wt, "README")); string(got) != "app1\nwidgets\n" {
		t.Errorf("work changed: README = %q", got)
	}
	if _, err := os.Stat(filepath.Join(wt, "migrations", "0005_add_widgets.sql")); err != nil {
		t.Error("migration lost")
	}
}
