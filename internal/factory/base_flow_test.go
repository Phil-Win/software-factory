package factory

// Per-repo base branch (change 2026-12-17-add-an-optional-per-repo-base-setting-to):
// end-to-end flow with repos configured `base: develop`, using the fake gh, Claude runner and Slack.

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Phil-Win/software-factory/internal/claude"
	"github.com/Phil-Win/software-factory/internal/config"
	"github.com/Phil-Win/software-factory/internal/runlog"
)

// seedRepo makes bare upstream and fork repos for name under root (upstream-<name>.git,
// fork-<name>.git) and a clone in root/repos/<name> with origin = fork and upstream = upstream.
// With develop, the upstream (and fork) also get a develop branch with one commit main lacks
// (a DEVELOP file).
func seedRepo(t *testing.T, root, name string, develop bool) {
	t.Helper()
	seed := filepath.Join(root, "seed-"+name)
	os.MkdirAll(seed, 0o755)
	sh(t, seed, "git", "init", "-q", "-b", "main")
	os.WriteFile(filepath.Join(seed, "README"), []byte(name+"\n"), 0o644)
	sh(t, seed, "git", "add", ".")
	sh(t, seed, "git", "commit", "-q", "-m", "init")
	if develop {
		sh(t, seed, "git", "checkout", "-q", "-b", "develop")
		os.WriteFile(filepath.Join(seed, "DEVELOP"), []byte("develop only\n"), 0o644)
		sh(t, seed, "git", "add", ".")
		sh(t, seed, "git", "commit", "-q", "-m", "develop only")
		sh(t, seed, "git", "checkout", "-q", "main")
	}
	sh(t, root, "git", "clone", "-q", "--bare", seed, "upstream-"+name+".git")
	sh(t, root, "git", "clone", "-q", "--bare", seed, "fork-"+name+".git")
	repos := filepath.Join(root, "repos")
	os.MkdirAll(repos, 0o755)
	sh(t, repos, "git", "clone", "-q", filepath.Join(root, "fork-"+name+".git"), name)
	sh(t, filepath.Join(repos, name), "git", "remote", "add", "upstream", filepath.Join(root, "upstream-"+name+".git"))
}

// R3, R4, R5, R6 (and R7 through the real final-check prompt).
func TestRequestOnDevelopBase(t *testing.T) {
	for k, v := range map[string]string{"GIT_AUTHOR_NAME": "t", "GIT_AUTHOR_EMAIL": "t@t", "GIT_COMMITTER_NAME": "t", "GIT_COMMITTER_EMAIL": "t@t"} {
		t.Setenv(k, v)
	}
	ghLog, _ := fakeGH(t)
	root := t.TempDir()
	seedRepo(t, root, "app1", true)
	seedRepo(t, root, "app2", true)

	cfg := &config.Config{Suite: "test", Owners: []string{"U1"}, LogChannel: config.Channel{ID: "CLOG"},
		DataDir: filepath.Join(root, "data"), ReposDir: filepath.Join(root, "repos"), MaxFixRounds: 2, PollMinutes: 60, RunTimeoutMinutes: 5,
		Apps: []config.App{{Key: "t", Name: "Test", RolePrefix: "T", Enabled: true, Channel: config.Channel{ID: "C1"},
			IssueRepo: "o/app1", Repos: []config.Repo{
				{Name: "app1", Upstream: "o/app1", Fork: "bot/app1", Checks: []string{"true"}, Base: "develop"},
				// app2 gets no edits. If it counted as changed, the check `false` would fail the request.
				{Name: "app2", Upstream: "o/app2", Fork: "bot/app2", Checks: []string{"false"}, Base: "develop"},
			}}}}
	os.MkdirAll(cfg.DataDir, 0o755)
	rl, err := runlog.Open(cfg.DataDir, cfg.Suite)
	if err != nil {
		t.Fatal(err)
	}
	defer rl.Close()

	var finalPrompt, systemPrompt, review1Diff, review1Stat, review2Stat, history1, status1 string
	run := func(_ context.Context, o claude.Opts) (*claude.Result, error) {
		switch o.Schema {
		case schemaBA:
			return result(RoleBA, baOut{Status: "ready", Message: "- a feature file", Title: "Export",
				Requirements: "# Export\n\n## Requirements\nR1. There is a feature file.", Kind: "feature", EstimateHours: 2}), nil
		case schemaTester:
			return result(RoleTester, testerOut{Status: "ready", Summary: "1 test",
				Commands: []TestCommand{{Repo: "app1", Command: "test -f feature.txt && test -f DEVELOP"}}}), nil
		case schemaEngineer:
			if strings.Contains(o.Prompt, "Now build it") {
				writeNothingToDo(o)
				systemPrompt = o.SystemPrompt
				os.WriteFile(filepath.Join(o.Dir, "app1", "feature.txt"), []byte("done\n"), 0o644)
			}
			return result(RoleEngineer, engOut{Status: "ready", Summary: "did it"}), nil
		case schemaBACheck:
			finalPrompt = o.Prompt
			read := func(name string) string { b, _ := os.ReadFile(filepath.Join(o.Dir, ReviewDir, name)); return string(b) }
			review1Diff, review1Stat, review2Stat, history1 = read("app1.diff"), read("app1.stat"), read("app2.stat"), read("app1.history")
			out, _ := exec.Command("git", "-C", filepath.Join(o.Dir, "app1"), "status", "--porcelain").CombinedOutput()
			status1 = string(out)
			return result(RoleBA, baCheckOut{Status: "pass", Notes: "R1 met", EstimateHours: 3, Reasoning: "small"}), nil
		}
		t.Fatalf("unexpected schema %q", o.Schema)
		return nil, nil
	}

	fs := &fakeSlack{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c := New(ctx, cfg, fs, rl, claudeOnly(t, cfg, run), map[string]string{RoleBA: "ba", RoleEngineer: "eng", RoleTester: "test"}, "rules")
	done := make(chan struct{})
	go func() { defer close(done); c.Run(ctx) }()
	defer func() { cancel(); <-done }() // stop it before the temp dirs go

	c.NewRequest("C1", "U1", "100.1", "Add an export")
	fs.waitFor(t, "Requirements ready")

	// R3: the worktree was created detached at upstream/develop, not upstream/main.
	wt1 := filepath.Join(WorkDir(cfg.DataDir, "t", 7), "app1")
	if _, err := os.Stat(filepath.Join(wt1, "DEVELOP")); err != nil {
		t.Errorf("R3: app1 worktree isn't at upstream/develop (no DEVELOP file): %v", err)
	}

	c.Action(actApprove, "o/app1#7", "U1", "C1", "100.1")
	fs.waitFor(t, "PR ready")
	cancel()

	branch := "factory/7-add-an-export"
	// R4: the request branch starts from upstream/develop.
	if out, err := exec.Command("git", "-C", wt1, "merge-base", "--is-ancestor", "upstream/develop", "HEAD").CombinedOutput(); err != nil {
		t.Errorf("R4: upstream/develop is not an ancestor of app1's HEAD: %v %s", err, out)
	}
	if out, _ := exec.Command("git", "-C", wt1, "branch", "--show-current").CombinedOutput(); strings.TrimSpace(string(out)) != branch {
		t.Errorf("app1 worktree on %q, want %s", out, branch)
	}
	if out, err := exec.Command("git", "--git-dir", filepath.Join(root, "fork-app1.git"), "show", branch+":DEVELOP").CombinedOutput(); err != nil {
		t.Errorf("R4: the pushed branch lacks the develop-only commit: %v %s", err, out)
	}
	if out, err := exec.Command("git", "--git-dir", filepath.Join(root, "fork-app1.git"), "show", branch+":feature.txt").CombinedOutput(); err != nil || strings.TrimSpace(string(out)) != "done" {
		t.Errorf("fork branch: %v %s", err, out)
	}

	// R5: app2 has nothing beyond upstream/develop, so it's unchanged: no push, no PR.
	if out, err := exec.Command("git", "--git-dir", filepath.Join(root, "fork-app2.git"), "rev-parse", "--verify", "-q", branch).CombinedOutput(); err == nil {
		t.Errorf("R5: app2's branch was pushed though it has no changes: %s", out)
	}

	// R6: the PR targets develop.
	logged, _ := os.ReadFile(ghLog)
	if want := "pr create --repo o/app1 --base develop --head bot:" + branch; !strings.Contains(string(logged), want) {
		t.Errorf("R6: gh never called with %q; log:\n%s", want, logged)
	}
	if strings.Contains(string(logged), "pr create --repo o/app2") {
		t.Errorf("R5: a PR was opened for unchanged app2; log:\n%s", logged)
	}
	if strings.Contains(string(logged), "--base main") {
		t.Errorf("R6: a PR targeted main; log:\n%s", logged)
	}

	// The analyst reviews files the coordinator wrote: the diff includes the new, untracked file, the
	// unchanged repo says so, and the worktree's own index is untouched (feature.txt still untracked).
	if !strings.Contains(review1Diff, "+++ b/feature.txt") || !strings.Contains(review1Diff, "+done") || !strings.Contains(review1Stat, "feature.txt") {
		t.Errorf("review/app1 diff/stat miss the new file:\nstat: %s\ndiff: %s", review1Stat, review1Diff)
	}
	if !strings.Contains(review2Stat, "no changes against upstream/develop") {
		t.Errorf("review/app2.stat: %q", review2Stat)
	}
	if strings.TrimSpace(history1) == "" || strings.Contains(history1, "unavailable") {
		t.Errorf("review/app1.history: %q", history1)
	}
	if !strings.Contains(status1, "?? feature.txt") {
		t.Errorf("the review diff touched the worktree's index: %q", status1)
	}

	// R7: the real final-check prompt names each repo's own base.
	for _, want := range []string{"app1 (against upstream/develop): `review/app1.stat`", "app2 (against upstream/develop): `review/app2.stat`"} {
		if !strings.Contains(finalPrompt, want) {
			t.Errorf("R7: final-check prompt lacks %q:\n%s", want, finalPrompt)
		}
	}
	if strings.Contains(finalPrompt, "upstream/main") {
		t.Errorf("R7: final-check prompt still names upstream/main:\n%s", finalPrompt)
	}
	// R8: the role's "This request" section shows the base.
	var line string
	for _, l := range strings.Split(systemPrompt, "\n") {
		if strings.HasPrefix(l, "- app1 ") {
			line = l
		}
	}
	if !strings.Contains(line, "o/app1") || !strings.Contains(line, "develop") {
		t.Errorf("R8: system prompt repo line %q; prompt:\n%s", line, systemPrompt)
	}

	fs.mu.Lock()
	defer fs.mu.Unlock()
	for _, p := range fs.posts {
		if strings.HasPrefix(p.Text, "ERR") || strings.Contains(p.Text, "failed") || strings.Contains(p.Text, "Round ") {
			t.Errorf("unexpected post: %s", p.Text)
		}
	}
}
