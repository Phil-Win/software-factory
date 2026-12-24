package factory

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Phil-Win/software-factory/internal/config"
)

// A repo that joins the app after a request opened gets its worktree before the build, instead of
// the build failing on a folder that isn't there.
func TestBuildAddsRepoThatJoinedLater(t *testing.T) {
	e := newFlow(t, nil, quietRun)
	seedRepo(t, e.root, "later", false)
	app := &e.cfg.Apps[0]
	r := &Request{App: app, Issue: 7, Channel: "C1", ThreadTS: "100.1", Slug: "x", Date: "2026-12-24", Stage: "build"}
	if err := e.c.prepare(e.ctx, r); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(e.c.WorkDir(r), "requirements.md"), []byte("R1. x\n"), 0o644)
	app.Repos = append(app.Repos, config.Repo{Name: "later", Upstream: "o/later", Fork: "bot/later", Checks: []string{"true"}})
	if err := e.c.stepBuild(e.ctx, r); err != nil && strings.Contains(err.Error(), "later") {
		t.Fatalf("build: %v", err)
	}
	for _, repo := range app.Repos {
		if b, err := git(e.ctx, e.c.repoDir(r, repo), "branch", "--show-current"); err != nil || b != r.Branch() {
			t.Errorf("%s is on %q (%v), want %s", repo.Name, b, err, r.Branch())
		}
	}
	e.waitCall("spec", func(rc runCall) bool { return rc.schema == schemaEngineer })
}

// It keeps the work there is: edits in the worktrees that exist, and commits on a branch whose
// worktree is gone.
func TestAddMissingKeepsWork(t *testing.T) {
	e := newFlow(t, nil, quietRun)
	seedRepo(t, e.root, "later", false)
	app := &e.cfg.Apps[0]
	app.Repos = append(app.Repos, config.Repo{Name: "later", Upstream: "o/later", Fork: "bot/later"})
	r := &Request{App: app, Issue: 7, Slug: "x"}
	if err := e.c.prepare(e.ctx, r); err != nil {
		t.Fatal(err)
	}
	if err := e.c.startBranch(e.ctx, r); err != nil {
		t.Fatal(err)
	}
	edit := filepath.Join(e.c.repoDir(r, app.Repos[0]), "edit.txt")
	os.WriteFile(edit, []byte("mine\n"), 0o644)
	later := e.c.repoDir(r, app.Repos[1])
	os.WriteFile(filepath.Join(later, "done.txt"), []byte("done\n"), 0o644)
	sh(t, later, "git", "add", ".")
	sh(t, later, "git", "commit", "-q", "-m", "work")
	sh(t, filepath.Join(e.cfg.ReposDir, "later"), "git", "worktree", "remove", later)

	if err := e.c.addMissing(e.ctx, r); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{edit, filepath.Join(later, "done.txt")} {
		if _, err := os.Stat(f); err != nil {
			t.Errorf("lost %s", f)
		}
	}
}
