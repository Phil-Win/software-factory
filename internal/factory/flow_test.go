package factory

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Phil-Win/software-factory/internal/claude"
	"github.com/Phil-Win/software-factory/internal/config"
	"github.com/Phil-Win/software-factory/internal/ledger"
	"github.com/Phil-Win/software-factory/internal/runlog"
	"github.com/Phil-Win/software-factory/internal/slackbot"
)

type fakeSlack struct {
	mu    sync.Mutex
	posts []slackbot.Message
}

func (f *fakeSlack) Post(_ context.Context, m slackbot.Message) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.posts = append(f.posts, m)
	return "1.0", nil
}
func (f *fakeSlack) React(context.Context, string, string, string)    {}
func (f *fakeSlack) Permalink(context.Context, string, string) string { return "https://slack/x" }
func (f *fakeSlack) Errorf(_ context.Context, _, format string, a ...any) {
	f.Post(nil, slackbot.Message{Text: "ERR " + format})
}

func (f *fakeSlack) waitFor(t *testing.T, sub string) slackbot.Message {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		f.mu.Lock()
		for _, p := range f.posts {
			if strings.Contains(p.Text, sub) {
				f.mu.Unlock()
				return p
			}
		}
		f.mu.Unlock()
		time.Sleep(20 * time.Millisecond)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	var all []string
	for _, p := range f.posts {
		all = append(all, p.As+": "+p.Text)
	}
	t.Fatalf("no post containing %q; posts:\n%s", sub, strings.Join(all, "\n---\n"))
	return slackbot.Message{}
}

func sh(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %v\n%s", args, err, out)
	}
}

// fakeGH puts a `gh` on PATH that logs its arguments and prints plausible output.
func fakeGH(t *testing.T) (logPath, binDir string) {
	bin := t.TempDir()
	logf := filepath.Join(bin, "gh.log")
	script := `#!/bin/sh
echo "$@" >> ` + logf + `
cat > /dev/null 2>&1 &
case "$1 $2" in
  "issue create") echo https://github.com/o/app1/issues/7 ;;
  "issue comment") echo https://github.com/o/app1/issues/7#issuecomment-1 ;;
  "issue list") echo '[]' ;;
  "pr create") if [ -e ` + bin + `/fail-pr ]; then rm ` + bin + `/fail-pr; echo "refusing to allow a Personal Access Token to create or update workflow" >&2; exit 1; fi; echo https://github.com/o/app1/pull/3 ;;
  "pr view") echo MERGED ;;
esac
`
	os.WriteFile(filepath.Join(bin, "gh"), []byte(script), 0o755)
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	return logf, bin
}

func result(role string, v any) *claude.Result {
	b, _ := json.Marshal(v)
	return &claude.Result{SessionID: "s-" + role, StructuredOutput: b, NumTurns: 1, Usage: claude.Usage{OutputTokens: 100},
		TotalCostUSD: 0.5, Started: time.Now(), Ended: time.Now()}
}

func TestRequestToMerge(t *testing.T) {
	for k, v := range map[string]string{"GIT_AUTHOR_NAME": "t", "GIT_AUTHOR_EMAIL": "t@t", "GIT_COMMITTER_NAME": "t", "GIT_COMMITTER_EMAIL": "t@t"} {
		t.Setenv(k, v)
	}
	ghLog, ghBin := fakeGH(t)
	root := t.TempDir()
	// upstream (o/app1) and fork (bot/app1) as bare repos; the clone has origin = fork.
	seed := filepath.Join(root, "seed")
	os.MkdirAll(seed, 0o755)
	sh(t, seed, "git", "init", "-q", "-b", "main")
	os.WriteFile(filepath.Join(seed, "README"), []byte("app\n"), 0o644)
	sh(t, seed, "git", "add", ".")
	sh(t, seed, "git", "commit", "-q", "-m", "init")
	sh(t, root, "git", "clone", "-q", "--bare", seed, "upstream.git")
	sh(t, root, "git", "clone", "-q", "--bare", seed, "fork.git")
	repos := filepath.Join(root, "repos")
	os.MkdirAll(repos, 0o755)
	sh(t, repos, "git", "clone", "-q", filepath.Join(root, "fork.git"), "app1")
	sh(t, filepath.Join(repos, "app1"), "git", "remote", "add", "upstream", filepath.Join(root, "upstream.git"))

	cfg := &config.Config{Suite: "test", Owners: []string{"U1"}, LogChannel: config.Channel{ID: "CLOG"},
		DataDir: filepath.Join(root, "data"), ReposDir: repos, MaxFixRounds: 2, PollMinutes: 60, RunTimeoutMinutes: 5,
		Apps: []config.App{{Key: "t", Name: "Test", RolePrefix: "T", Enabled: true, Channel: config.Channel{ID: "C1"},
			IssueRepo: "o/app1", Repos: []config.Repo{{Name: "app1", Upstream: "o/app1", Fork: "bot/app1", Checks: []string{"true"}}}}}}
	os.MkdirAll(cfg.DataDir, 0o755)
	rl, err := runlog.Open(cfg.DataDir, cfg.Suite)
	if err != nil {
		t.Fatal(err)
	}
	defer rl.Close()

	baCalls := 0
	run := func(_ context.Context, o claude.Opts) (*claude.Result, error) {
		switch o.Schema {
		case schemaBA:
			if o.Mode != "dontAsk" {
				t.Errorf("BA must run read-only, got mode %q", o.Mode)
			}
			baCalls++
			if baCalls == 1 {
				return result(RoleBA, baOut{Status: "questions", Message: "1. CSV or JSON? (default CSV)", Title: "Export"}), nil
			}
			return result(RoleBA, baOut{Status: "ready", Message: "- export as CSV", Title: "Export",
				Requirements: "# Export\n\n## Requirements\nR1. There is a feature file.", Kind: "feature", EstimateHours: 2}), nil
		case schemaTester:
			return result(RoleTester, testerOut{Status: "ready", Summary: "1 test",
				Commands: []TestCommand{{Repo: "app1", Command: "test -f feature.txt"}}}), nil
		case schemaEngineer:
			if strings.Contains(o.Prompt, "Now build it") {
				os.WriteFile(filepath.Join(o.Dir, "app1", "feature.txt"), []byte("done\n"), 0o644)
			}
			return result(RoleEngineer, engOut{Status: "ready", Summary: "did it"}), nil
		case schemaBACheck:
			return result(RoleBA, baCheckOut{Status: "pass", Notes: "R1 met", EstimateHours: 3, Reasoning: "small"}), nil
		}
		t.Fatalf("unexpected schema %q", o.Schema)
		return nil, nil
	}

	fs := &fakeSlack{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c := New(ctx, cfg, fs, rl, run, map[string]string{RoleBA: "ba", RoleEngineer: "eng", RoleTester: "test"}, "rules")
	go c.Run(ctx)

	c.NewRequest("C1", "U2", "99.1", "not the owner") // ignored
	c.NewRequest("C1", "U1", "100.1", "Add an export")
	fs.waitFor(t, "Opened <https://github.com/o/app1/issues/7")
	fs.waitFor(t, "CSV or JSON")

	c.Reply("C1", "100.1", "U1", "100.2", "defaults")
	gate := fs.waitFor(t, "Requirements ready")
	if len(gate.Blocks) == 0 || gate.As != "T Business Analyst" {
		t.Fatalf("gate post: %+v", gate)
	}

	// The first PR creation fails (as a missing token scope would); "retry" must resume at the
	// push, keeping the built work and without running the roles again.
	os.WriteFile(filepath.Join(ghBin, "fail-pr"), nil, 0o644)
	c.Action(actApprove, "o/app1#7", "U9", "C1", "100.1") // not the owner: ignored
	c.Action(actApprove, "o/app1#7", "U1", "C1", "100.1")
	fs.waitFor(t, "Acceptance tests written")
	fs.waitFor(t, "The build step failed")
	before := rl.Totals("o/app1", 7).Runs
	c.Reply("C1", "100.1", "U1", "100.3", "retry")
	fs.waitFor(t, "Resuming: the checks still pass")
	pr := fs.waitFor(t, "PR ready")
	if after := rl.Totals("o/app1", 7).Runs; after != before {
		t.Fatalf("retry ran the roles again: %d -> %d runs", before, after)
	}
	if !strings.Contains(pr.Text, "https://github.com/o/app1/pull/3") || !strings.Contains(pr.Text, "3.0 h") {
		t.Fatalf("handoff: %s", pr.Text)
	}

	// The branch reached the fork with the change.
	out, err := exec.Command("git", "--git-dir", filepath.Join(root, "fork.git"), "show", "factory/7-add-an-export:feature.txt").CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != "done" {
		t.Fatalf("fork branch: %v %s", err, out)
	}
	if out, _ := exec.Command("git", "--git-dir", filepath.Join(root, "fork.git"), "show", "factory/7-add-an-export:docs/changes").CombinedOutput(); !strings.Contains(string(out), "add-an-export") {
		t.Fatalf("changes dir not committed: %s", out)
	}

	c.enqueue(job{kind: "poll"})
	fs.waitFor(t, ":rocket: Merged.")

	tot := rl.Totals("o/app1", 7)
	if tot.Runs != 6 { // BA x2, spec, tests, build, final check
		t.Fatalf("runs logged: %d", tot.Runs)
	}
	logged, _ := os.ReadFile(ghLog)
	for _, want := range []string{"issue create --repo o/app1", "--add-label factory:approval", "--add-label factory:pr",
		"pr create --repo o/app1 --base main --head bot:factory/7-add-an-export", "--add-label factory:done", "issue close 7"} {
		if !strings.Contains(string(logged), want) {
			t.Errorf("gh never called with %q", want)
		}
	}
	// The ledger: up-front estimate locked, merged, first pass, and who acted (no text).
	l, err := ledger.Build(rl.DB(), "test", "dev", time.Now(), ledger.Options{Titles: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(l.Requests) != 1 {
		t.Fatalf("ledger requests: %+v", l.Requests)
	}
	lr := l.Requests[0]
	if lr.Status != "merged" || lr.Kind != "feature" || lr.Title != "Export" || lr.DeliveredHours != 2 || lr.EstimateSource != "upfront" ||
		lr.EstimateFinal == nil || *lr.EstimateFinal != 3 || !lr.FirstPass || lr.ApprovedAt == "" || lr.MergedAt == "" || lr.FirstPRAt == "" {
		t.Fatalf("ledger row: %+v", lr)
	}
	// request, answer ("defaults"), approve, retry; the non-owner's mention and click don't count.
	if lr.OwnerTouches == nil || *lr.OwnerTouches != 4 || lr.Retries != 1 || lr.Spend.Runs != 6 || lr.ByPhase["requirements"].Runs != 2 {
		t.Fatalf("ledger touches/spend: touches=%v retries=%d spend=%+v phases=%+v", lr.OwnerTouches, lr.Retries, lr.Spend, lr.ByPhase)
	}
	if md := ledger.Markdown(l); !strings.Contains(md, "[Export](https://github.com/o/app1/issues/7)") {
		t.Fatalf("DELIVERED.md:\n%s", md)
	}

	errs := 0
	for _, p := range fs.posts {
		if strings.HasPrefix(p.Text, "ERR") {
			errs++
		}
	}
	if errs != 1 { // the one deliberate PR failure
		t.Errorf("want 1 error post, got %d", errs)
	}
}
