package factory

// Revising a request when some of its PRs have merged (found on Investments and Collectibles
// 2026-12-23: the hq PRs merged first, and the factory then refused to fix conflicts in the rest).

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Phil-Win/software-factory/internal/claude"
	"github.com/Phil-Win/software-factory/internal/config"
)

// halfMerged is a request over hq (docs, first repo) and app1 (code) with both PRs open: hq is
// o/hq#4 and app1 is o/app1#3. onEngineer runs for every engineer call after the build.
func halfMerged(t *testing.T, onEngineer func(o claude.Opts)) *flowEnv {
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
			if strings.Contains(o.Prompt, "Now build it") {
				writeNothingToDo(o)
				os.WriteFile(filepath.Join(o.Dir, "app1", "feature.txt"), []byte("ours\n"), 0o644)
			} else if onEngineer != nil && !strings.Contains(o.Prompt, "technical spec") {
				onEngineer(o)
			}
			return result(RoleEngineer, engOut{Status: "ready", Summary: "engineer summary"}), nil
		}
		return result(RoleBA, baCheckOut{Status: "pass", Notes: "R1 met", EstimateHours: 3}), nil
	})
	seedRepo(t, e.root, "hq", false)
	app := &e.cfg.Apps[0]
	app.Repos = append([]config.Repo{{Name: "hq", Upstream: "o/hq", Fork: "bot/hq", Checks: []string{"true"}}}, app.Repos...)
	b, err := os.ReadFile(filepath.Join(e.bin(), "gh"))
	if err != nil {
		t.Fatal(err)
	}
	script := strings.Replace(string(b), `"pr create") echo https://github.com/o/app1/pull/3 ;;`,
		`"pr create") case "$*" in *"--repo o/hq "*) echo https://github.com/o/hq/pull/4 ;; *) echo https://github.com/o/app1/pull/3 ;; esac ;;`, 1)
	if script == string(b) {
		t.Fatal("the fake gh changed: no pr create line to replace")
	}
	os.WriteFile(filepath.Join(e.bin(), "gh"), []byte(script), 0o755)
	e.prState("3", "OPEN")
	e.prState("4", "OPEN")
	e.start()
	e.c.NewRequest("C1", "U1", "100.1", "Add widgets")
	e.waitPost("gate", inThread("100.1", "Requirements ready"))
	e.c.Action(actApprove, "o/app1#7", "U1", "C1", "100.1")
	e.waitPost("pr", inThread("100.1", "PR ready"))
	return e
}

func (e *flowEnv) bin() string { return filepath.Dir(e.ghLog) }

func (e *flowEnv) prState(n, state string) {
	os.WriteFile(filepath.Join(e.bin(), "state-"+n), []byte(state+"\n"), 0o644)
}

const reqBranch = "factory/7-add-widgets"

// tip is a ref's commit in one of the bare repos, "" if it isn't there.
func (e *flowEnv) tip(bare, ref string) string {
	out, err := exec.Command("git", "--git-dir", filepath.Join(e.root, bare), "rev-parse", "--verify", "-q", ref).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// mergeHQ squash-merges the hq PR on GitHub: its files land on upstream main in one new commit and
// the fork's branch is deleted.
func (e *flowEnv) mergeHQ() {
	e.t.Helper()
	other := filepath.Join(e.root, "merge-hq")
	sh(e.t, e.root, "git", "clone", "-q", filepath.Join(e.root, "upstream-hq.git"), other)
	sh(e.t, other, "git", "fetch", "-q", filepath.Join(e.root, "fork-hq.git"), reqBranch)
	sh(e.t, other, "git", "merge", "-q", "--squash", "FETCH_HEAD")
	sh(e.t, other, "git", "commit", "-q", "-m", "Widgets docs (#4)")
	sh(e.t, other, "git", "push", "-q", "origin", "main")
	sh(e.t, e.root, "git", "--git-dir", filepath.Join(e.root, "fork-hq.git"), "update-ref", "-d", "refs/heads/"+reqBranch)
	e.prState("4", "MERGED")
}

// landApp puts a commit on app1's base that conflicts with the request's feature.txt.
func (e *flowEnv) landApp() {
	e.t.Helper()
	other := filepath.Join(e.root, "land-app")
	sh(e.t, e.root, "git", "clone", "-q", filepath.Join(e.root, "upstream-app1.git"), other)
	os.WriteFile(filepath.Join(other, "feature.txt"), []byte("theirs\n"), 0o644)
	sh(e.t, other, "git", "add", ".")
	sh(e.t, other, "git", "commit", "-q", "-m", "someone else's feature")
	sh(e.t, other, "git", "push", "-q", "origin", "main")
}

// resolve finishes the conflict the way the rebase prompt asks.
func resolve(t *testing.T, o claude.Opts) {
	dir := filepath.Join(o.Dir, "app1")
	exec.Command("git", "-C", dir, "rebase", "upstream/main").Run() // stops on the conflict
	os.WriteFile(filepath.Join(dir, "feature.txt"), []byte("theirs\nours\n"), 0o644)
	sh(t, dir, "git", "add", "-A")
	sh(t, dir, "git", "-c", "core.editor=true", "rebase", "--continue")
}

// The stuck case: hq merged first, app1 conflicts. The reply fixes app1's PR and leaves hq alone.
func TestReviseHalfMergedResolvesConflicts(t *testing.T) {
	e := halfMerged(t, func(o claude.Opts) {
		if strings.Contains(o.Prompt, "couldn't bring the work onto the latest") {
			resolve(t, o)
		}
	})
	e.mergeHQ()
	e.landApp()
	n := len(e.snapshotCalls())
	e.c.Reply("C1", "100.1", "U1", "100.9", "Resolve the merge conflicts with the latest base and update the PR.")
	e.waitPost("scope", inThread("100.1", "Already merged, so I'll leave it as it is: https://github.com/o/hq/pull/4. I'm updating only https://github.com/o/app1/pull/3."))
	upd := e.waitPost("updated", inThread("100.1", "PR updated")).Text
	if strings.Contains(upd, "o/hq/pull/4") || !strings.Contains(upd, "o/app1/pull/3") {
		t.Errorf("the update should list only the open PR:\n%s", upd)
	}
	out, _ := exec.Command("git", "--git-dir", filepath.Join(e.root, "fork-app1.git"), "show", reqBranch+":feature.txt").Output()
	if string(out) != "theirs\nours\n" {
		t.Errorf("the app1 PR's file = %q, want both sides", out)
	}
	if err := exec.Command("git", "--git-dir", filepath.Join(e.root, "fork-app1.git"), "fetch", "-q", filepath.Join(e.root, "upstream-app1.git"), "main:up").Run(); err != nil {
		t.Fatal(err)
	}
	if err := exec.Command("git", "--git-dir", filepath.Join(e.root, "fork-app1.git"), "merge-base", "--is-ancestor", "up", reqBranch).Run(); err != nil {
		t.Error("the app1 PR isn't on the latest base")
	}
	if tip := e.tip("fork-hq.git", "refs/heads/"+reqBranch); tip != "" {
		t.Errorf("the merged hq branch was pushed again: %s", tip)
	}
	for _, rc := range e.snapshotCalls()[n:] {
		if !strings.Contains(rc.prompt, "already merged in: hq") {
			t.Errorf("a %.12s prompt doesn't say hq has merged:\n%s", rc.schema, rc.prompt)
		}
	}
	// The spec the roles read is still in hq's folder, from the merged base.
	r := e.c.lookup("C1", "100.1")
	if _, err := os.Stat(filepath.Join(e.c.WorkDir(r), "hq", r.ChangesDir(), "requirements.md")); err != nil {
		t.Errorf("hq's change folder: %v", err)
	}
	if b, _ := git(context.Background(), filepath.Join(e.root, "repos", "hq"), "rev-parse", "--verify", "-q", reqBranch); b == "" {
		t.Error("the local hq branch lost its commits")
	}
	logged, _ := os.ReadFile(e.ghLog)
	if c := strings.Count(string(logged), "pr create"); c != 2 {
		t.Errorf("pr create ran %d times, want 2 (none on the revise)", c)
	}
	e.prState("3", "MERGED")
	e.c.enqueue(job{kind: "poll"})
	e.waitPost("merged", inThread("100.1", ":rocket: Merged."))
	if e.count(badPost) != 0 {
		t.Errorf("error posts:\n%s", e.dump())
	}
}

// Edits the engineer makes in a merged repo anyway aren't shipped or lost: they're stashed and named.
func TestReviseHalfMergedLeavesOutMergedEdits(t *testing.T) {
	e := halfMerged(t, func(o claude.Opts) {
		os.WriteFile(filepath.Join(o.Dir, "app1", "feature.txt"), []byte("ours, tweaked\n"), 0o644)
		os.WriteFile(filepath.Join(o.Dir, "hq", "late.md"), []byte("late\n"), 0o644)
	})
	e.mergeHQ()
	e.c.Reply("C1", "100.1", "U1", "100.9", "One more tweak")
	e.waitPost("left out", inThread("100.1", "I left out edits to hq"))
	e.waitPost("updated", inThread("100.1", "PR updated"))
	if tip := e.tip("fork-hq.git", "refs/heads/"+reqBranch); tip != "" {
		t.Errorf("hq was pushed: %s", tip)
	}
	if e.count(inThread("100.1", "engineer summary")) == 0 {
		t.Error("the engineer's summary, which may name a change hq still needs, wasn't posted")
	}
	s, _ := git(context.Background(), filepath.Join(e.root, "repos", "hq"), "stash", "list")
	if !strings.Contains(s, "o/app1#7") {
		t.Errorf("the edits weren't kept in a stash: %q", s)
	}
}

// A PR that merges while the revise runs isn't pushed to.
func TestMergedDuringRevise(t *testing.T) {
	var e *flowEnv
	e = halfMerged(t, func(o claude.Opts) {
		os.WriteFile(filepath.Join(o.Dir, "app1", "feature.txt"), []byte("ours, tweaked\n"), 0o644)
		e.mergeHQ()
	})
	e.c.Reply("C1", "100.1", "U1", "100.9", "One more tweak")
	e.waitPost("late", inThread("100.1", "The PR in hq merged while I was working"))
	upd := e.waitPost("updated", inThread("100.1", "PR updated")).Text
	if strings.Contains(upd, "o/hq/pull/4") {
		t.Errorf("the update lists the merged PR:\n%s", upd)
	}
	if tip := e.tip("fork-hq.git", "refs/heads/"+reqBranch); tip != "" {
		t.Errorf("hq was pushed after it merged: %s", tip)
	}
}

// Every PR merges while the revise runs: nothing is pushed and the next poll closes the request.
func TestAllMergedDuringRevise(t *testing.T) {
	var e *flowEnv
	e = halfMerged(t, func(o claude.Opts) {
		os.WriteFile(filepath.Join(o.Dir, "app1", "feature.txt"), []byte("ours, tweaked\n"), 0o644)
		e.prState("3", "MERGED")
		e.prState("4", "MERGED")
	})
	before := e.tip("fork-app1.git", "refs/heads/"+reqBranch)
	e.c.Reply("C1", "100.1", "U1", "100.9", "One more tweak")
	e.waitPost("late", inThread("100.1", "The PR in hq, app1 merged while I was working"))
	e.c.enqueue(job{kind: "poll"})
	e.waitPost("merged", inThread("100.1", ":rocket: Merged."))
	if after := e.tip("fork-app1.git", "refs/heads/"+reqBranch); after != before {
		t.Errorf("app1 was pushed after it merged: %s -> %s", before, after)
	}
	if e.count(inThread("100.1", "Blocked")) != 0 {
		t.Errorf("it blocked:\n%s", e.dump())
	}
}

// Nothing left open (one merged, one closed): the revise is refused and says why.
func TestReviseMergedAndClosedRefuses(t *testing.T) {
	e := halfMerged(t, nil)
	e.prState("4", "MERGED")
	e.prState("3", "CLOSED")
	n := len(e.snapshotCalls())
	e.c.Reply("C1", "100.1", "U1", "100.9", "One more tweak")
	e.waitPost("refused", inThread("100.1", "https://github.com/o/hq/pull/4 already merged and https://github.com/o/app1/pull/3 was closed"))
	if calls := e.snapshotCalls(); len(calls) != n {
		t.Errorf("a role ran: %d new call(s)", len(calls)-n)
	}
	if got := e.stage("100.1"); got != "blocked" {
		t.Errorf("stage = %q, want blocked", got)
	}
}
