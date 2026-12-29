package factory

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Phil-Win/software-factory/internal/claude"
	"github.com/Phil-Win/software-factory/internal/config"
	"github.com/Phil-Win/software-factory/internal/ledger"
	"github.com/Phil-Win/software-factory/internal/runlog"
	"github.com/Phil-Win/software-factory/internal/slackbot"
)

type fakeSlack struct {
	mu     sync.Mutex
	posts  []slackbot.Message
	reacts []string // channel/ts emoji
}

func (f *fakeSlack) Post(_ context.Context, m slackbot.Message) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.posts = append(f.posts, m)
	if m.ThreadTS == "" && m.Channel != "" && m.Channel != "CLOG" {
		return fmt.Sprintf("900.%d", len(f.posts)), nil // a new top-level message gets its own ts
	}
	return "1.0", nil
}
func (f *fakeSlack) React(_ context.Context, channel, ts, emoji string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reacts = append(f.reacts, channel+"/"+ts+" "+emoji)
}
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
  "pr view") cat ` + bin + `/state-$(basename "$3") 2>/dev/null || cat ` + bin + `/pr-state 2>/dev/null || echo MERGED ;;
esac
`
	os.WriteFile(filepath.Join(bin, "gh"), []byte(script), 0o755)
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	return logf, bin
}

var sessionSeq atomic.Int64

func result(role string, v any) *claude.Result {
	b, _ := json.Marshal(v)
	b = withSplitAfter(b)
	// A session per fake run: claude reports a session's cost so far, and the run log keeps the
	// difference, so each fake run's TotalCostUSD stays that run's own cost.
	return &claude.Result{SessionID: fmt.Sprintf("s-%s-%d", role, sessionSeq.Add(1)), StructuredOutput: b, NumTurns: 1, Usage: claude.Usage{OutputTokens: 100},
		TotalCostUSD: 0.5, Started: time.Now(), Ended: time.Now()}
}

// withSplitAfter puts "after" back on each split feature: the schema requires it, and a real
// structured answer always has it, but splitFeature's omitempty drops an empty list.
func withSplitAfter(b []byte) []byte {
	var m map[string]any
	if json.Unmarshal(b, &m) != nil {
		return b
	}
	fs, ok := m["features"].([]any)
	if !ok {
		return b
	}
	for _, f := range fs {
		if f, ok := f.(map[string]any); ok && f["after"] == nil {
			f["after"] = []any{}
		}
	}
	out, err := json.Marshal(m)
	if err != nil {
		return b
	}
	return out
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
				writeNothingToDo(o)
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
	c := New(ctx, cfg, fs, rl, claudeOnly(t, cfg, run), map[string]string{RoleBA: "ba", RoleEngineer: "eng", RoleTester: "test"}, "rules")
	done := make(chan struct{})
	go func() { defer close(done); c.Run(ctx) }()
	defer func() { cancel(); <-done }() // stop it before the temp dirs go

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
	for _, p := range fs.snapshot() {
		if strings.HasPrefix(p.Text, "ERR") {
			errs++
		}
	}
	if errs != 1 { // the one deliberate PR failure
		t.Errorf("want 1 error post, got %d", errs)
	}
}

// --- Keep the request on early retry
// (R1–R4), pause on the Claude usage limit (R5–R14), hours in the Merged message (R15–R17). ---

// flowEnv is one end-to-end setup: a seeded app1 repo, a fake gh that numbers new issues from 7
// and lists the given open issues to recover, a fake runner that records every call, fake Slack
// and a fake clock for the pause timer.
type flowEnv struct {
	t      *testing.T
	root   string
	ghLog  string
	cfg    *config.Config
	rl     *runlog.Log
	fs     *fakeSlack
	clk    *fakeClock
	c      *Coordinator
	ctx    context.Context
	cancel context.CancelFunc

	mu    sync.Mutex
	calls []runCall
}

type runCall struct{ dir, schema, prompt string }

// issue is the request a call was for: "t-7" for o/app1#7.
func (rc runCall) issue() string { return filepath.Base(rc.dir) }

type openIssue struct {
	Number    int    `json:"number"`
	Title     string `json:"title"`
	Body      string `json:"body"`
	URL       string `json:"url"`
	State     string `json:"state"`
	CreatedAt string `json:"createdAt"`
	Labels    []struct {
		Name string `json:"name"`
	} `json:"labels"`
}

// recovered is an open factory issue for app1 at stage, as NewRequest would have written it.
func recovered(n int, thread, text, stage string) openIssue {
	slug := Slugify(Title(text))
	is := openIssue{Number: n, Title: Title(text), URL: fmt.Sprintf("https://github.com/o/app1/issues/%d", n), State: "OPEN",
		CreatedAt: "2026-12-17T10:00:00Z",
		Body:      fmt.Sprintf("%s\n\n---\nRequested by Phil in Slack: https://slack/x\n\n%s", text, Marker("C1", thread, slug, "2026-12-17"))}
	is.Labels = append(is.Labels, struct {
		Name string `json:"name"`
	}{"factory"}, struct {
		Name string `json:"name"`
	}{"factory:" + stage})
	return is
}

func newFlow(t *testing.T, open []openIssue, run func(o claude.Opts) (*claude.Result, error)) *flowEnv {
	t.Helper()
	return newFlowP(t, open, func(e *flowEnv) *Providers {
		rec := func(_ context.Context, o claude.Opts) (*claude.Result, error) {
			e.mu.Lock()
			e.calls = append(e.calls, runCall{o.Dir, o.Schema, o.Prompt})
			e.mu.Unlock()
			return run(o)
		}
		return claudeOnly(t, e.cfg, rec)
	})
}

// newFlowP is newFlow with the provider layer built by the test (stand-ins, or Claude with a fake run).
func newFlowP(t *testing.T, open []openIssue, mk func(e *flowEnv) *Providers) *flowEnv {
	t.Helper()
	for k, v := range map[string]string{"GIT_AUTHOR_NAME": "t", "GIT_AUTHOR_EMAIL": "t@t", "GIT_COMMITTER_NAME": "t", "GIT_COMMITTER_EMAIL": "t@t"} {
		t.Setenv(k, v)
	}
	e := &flowEnv{t: t, root: t.TempDir(), fs: &fakeSlack{}, clk: &fakeClock{t: time.Now().Truncate(time.Second)}}
	bin := t.TempDir()
	e.ghLog = filepath.Join(bin, "gh.log")
	if open == nil {
		open = []openIssue{}
	}
	b, _ := json.Marshal(open)
	os.WriteFile(filepath.Join(bin, "issues.json"), b, 0o644)
	script := `#!/bin/sh
echo "$@" >> ` + e.ghLog + `
cat > /dev/null 2>&1 &
case "$1 $2" in
  "issue create") n=$(cat ` + bin + `/next 2>/dev/null || echo 7); echo $((n+1)) > ` + bin + `/next; echo https://github.com/o/app1/issues/$n ;;
  "issue comment") echo https://github.com/o/app1/issues/7#issuecomment-1 ;;
  "issue list") cat ` + bin + `/issues.json ;;
  "issue view") cat ` + bin + `/issue-$3.json 2>/dev/null ;;
  "pr create") echo https://github.com/o/app1/pull/3 ;;
  "pr view") cat ` + bin + `/state-$(basename "$3") 2>/dev/null || cat ` + bin + `/pr-state 2>/dev/null || echo MERGED ;;
  "api --paginate") cat ` + bin + `/added 2>/dev/null ;;
  "api repos/o/app1/contents/vision") cat ` + bin + `/vision.json 2>/dev/null ;;
  "api repos/o/app1/contents/vision/"*) cat ` + bin + `/vision-$(basename "$2") 2>/dev/null ;;
esac
`
	os.WriteFile(filepath.Join(bin, "gh"), []byte(script), 0o755)
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))

	seedRepo(t, e.root, "app1", false)
	e.cfg = &config.Config{Suite: "test", Owners: []string{"U1"}, LogChannel: config.Channel{ID: "CLOG"},
		DataDir: filepath.Join(e.root, "data"), ReposDir: filepath.Join(e.root, "repos"), MaxFixRounds: 2, PollMinutes: 60, RunTimeoutMinutes: 5,
		Apps: []config.App{{Key: "t", Name: "Test", RolePrefix: "T", Enabled: true, Channel: config.Channel{ID: "C1"},
			IssueRepo: "o/app1", Repos: []config.Repo{{Name: "app1", Upstream: "o/app1", Fork: "bot/app1", Checks: []string{"true"}}}}}}
	os.MkdirAll(e.cfg.DataDir, 0o755)
	rl, err := runlog.Open(e.cfg.DataDir, e.cfg.Suite)
	if err != nil {
		t.Fatal(err)
	}
	e.rl = rl
	t.Cleanup(func() { rl.Close() })
	ctx, cancel := context.WithCancel(context.Background())
	e.ctx, e.cancel = ctx, cancel
	t.Cleanup(cancel)
	e.c = New(ctx, e.cfg, e.fs, rl, mk(e), map[string]string{RoleBA: "ba", RoleEngineer: "eng", RoleTester: "test"}, "rules")
	// R18: the pause/resume wait goes through test hooks, so nothing sleeps for real minutes.
	e.c.now = e.clk.now
	e.c.after = e.clk.after
	if cl := e.c.prov.claude(); cl != nil {
		cl.SetClock(e.clk.now)
	}
	return e
}

// start runs the coordinator until the test ends. The cleanup stops it and waits for its current job
// to finish, so nothing still writes into the test's temp dirs when they're removed (that made
// TempDir cleanup fail now and then).
func (e *flowEnv) start() {
	done := make(chan struct{})
	go func() {
		defer close(done)
		e.c.Run(e.ctx)
	}()
	e.t.Cleanup(func() {
		e.cancel()
		select {
		case <-done:
		case <-time.After(30 * time.Second):
			e.t.Log("coordinator still running 30s after the test ended")
		}
	})
}

func (e *flowEnv) snapshotCalls() []runCall {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]runCall{}, e.calls...)
}

// waitCall waits for a runner call that matches.
func (e *flowEnv) waitCall(desc string, match func(runCall) bool) runCall {
	e.t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		for _, rc := range e.snapshotCalls() {
			if match(rc) {
				return rc
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	e.t.Fatalf("no runner call: %s", desc)
	return runCall{}
}

func (f *fakeSlack) snapshot() []slackbot.Message {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]slackbot.Message{}, f.posts...)
}

func (e *flowEnv) waitPost(desc string, match func(slackbot.Message) bool) slackbot.Message {
	e.t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		for _, p := range e.fs.snapshot() {
			if match(p) {
				return p
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	e.t.Fatalf("no post: %s; posts:\n%s", desc, e.dump())
	return slackbot.Message{}
}

func (e *flowEnv) count(match func(slackbot.Message) bool) int {
	n := 0
	for _, p := range e.fs.snapshot() {
		if match(p) {
			n++
		}
	}
	return n
}

func (e *flowEnv) dump() string {
	var all []string
	for _, p := range e.fs.snapshot() {
		all = append(all, fmt.Sprintf("[%s/%s %s] %s", p.Channel, p.ThreadTS, p.As, p.Text))
	}
	return strings.Join(all, "\n---\n")
}

// inThread matches a post in app1's channel thread ts containing sub.
func inThread(ts, sub string) func(slackbot.Message) bool {
	return func(m slackbot.Message) bool {
		return m.Channel == "C1" && m.ThreadTS == ts && strings.Contains(m.Text, sub)
	}
}

// inLog matches a post in the log channel containing sub (case-insensitive).
func inLog(sub string) func(slackbot.Message) bool {
	return func(m slackbot.Message) bool {
		return m.Channel == "CLOG" && strings.Contains(strings.ToLower(m.Text), strings.ToLower(sub))
	}
}

// pausePost is the thread's "usage limit reached" post (not a reply confirming a queued job).
func pausePost(ts string) func(slackbot.Message) bool {
	return func(m slackbot.Message) bool {
		l := strings.ToLower(m.Text)
		return m.Channel == "C1" && m.ThreadTS == ts && strings.Contains(l, "usage limit") && !strings.Contains(l, "queued") &&
			!strings.Contains(l, "opened")
	}
}

// logPausePost is a log-channel post about the limit other than the "resumed" line.
func logPausePost(m slackbot.Message) bool {
	l := strings.ToLower(m.Text)
	return m.Channel == "CLOG" && strings.Contains(l, "usage limit") && !strings.Contains(l, "resumed")
}

func badPost(m slackbot.Message) bool {
	return strings.HasPrefix(m.Text, "ERR") || strings.Contains(m.Text, ":warning:") || strings.Contains(m.Text, "step failed")
}

func (e *flowEnv) stage(thread string) string {
	r := e.c.lookup("C1", thread)
	if r == nil {
		e.t.Fatalf("no request for thread %s", thread)
	}
	return e.c.stage(r)
}

func (e *flowEnv) events(issue int) []string {
	rows, err := e.rl.DB().Query(`SELECT actor || '/' || kind FROM events WHERE issue_repo='o/app1' AND issue=? ORDER BY id`, issue)
	if err != nil {
		e.t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		rows.Scan(&s)
		out = append(out, s)
	}
	return out
}

func (e *flowEnv) ledgerRow(issue int) ledger.Request {
	e.t.Helper()
	l, err := ledger.Build(e.rl.DB(), "test", "dev", time.Now(), ledger.Options{Titles: true})
	if err != nil {
		e.t.Fatal(err)
	}
	for _, r := range l.Requests {
		if r.IssueRepo == "o/app1" && r.Issue == issue {
			return r
		}
	}
	e.t.Fatalf("no ledger row for o/app1#%d: %+v", issue, l.Requests)
	return ledger.Request{}
}

func contains(xs []string, x string) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}

// fakeClock is the coordinator's now/after: time stands still until the test moves it, and each
// after() returns a channel only the test fires.
type fakeClock struct {
	mu     sync.Mutex
	t      time.Time
	timers []chan time.Time
	durs   []time.Duration
}

func (k *fakeClock) now() time.Time {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.t
}

func (k *fakeClock) set(t time.Time) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.t = t
}

func (k *fakeClock) after(d time.Duration) <-chan time.Time {
	ch := make(chan time.Time, 1)
	k.mu.Lock()
	defer k.mu.Unlock()
	k.timers = append(k.timers, ch)
	k.durs = append(k.durs, d)
	return ch
}

func (k *fakeClock) timerCount() int {
	k.mu.Lock()
	defer k.mu.Unlock()
	return len(k.timers)
}

// waitTimers waits until after() has been called n times and returns the n-th duration.
func (k *fakeClock) waitTimers(t *testing.T, n int) time.Duration {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		k.mu.Lock()
		if len(k.timers) >= n {
			d := k.durs[n-1]
			k.mu.Unlock()
			return d
		}
		k.mu.Unlock()
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("the coordinator never set resume timer #%d", n)
	return 0
}

// fire fires the latest timer at the clock's current time.
func (k *fakeClock) fire() {
	k.mu.Lock()
	ch, now := k.timers[len(k.timers)-1], k.t
	k.mu.Unlock()
	ch <- now
}

// limitRun is a run that failed on the Claude usage limit (synthetic message).
func limitRun(text string) (*claude.Result, error) {
	return &claude.Result{Subtype: "success", IsError: true, SessionID: "s-engineer", Result: text, Started: time.Now(), Ended: time.Now()},
		fmt.Errorf("claude run ended with an error (subtype success): %s", text)
}

// R1 (and R4, R7's "ordinary failure" path): the first BA step fails in prepare, before the
// analyst has a session; `retry` must hand the analyst the original request.
func TestRetryAfterEarlyBAFailureKeepsRequest(t *testing.T) {
	const request = "Add an export\n\nInclude the sold date column."
	baCalls := 0
	e := newFlow(t, nil, func(o claude.Opts) (*claude.Result, error) {
		if o.Schema != schemaBA {
			t.Errorf("unexpected %s run", o.Schema)
			return nil, fmt.Errorf("unexpected")
		}
		baCalls++
		if baCalls == 1 {
			return result(RoleBA, baOut{Status: "questions", Message: "1. CSV or JSON? (default CSV)", Title: "Export"}), nil
		}
		return result(RoleBA, baOut{Status: "ready", Message: "- export as CSV", Title: "Export",
			Requirements: "# Export\n\nR1. CSV.", Kind: "feature", EstimateHours: 2}), nil
	})
	clone := filepath.Join(e.cfg.ReposDir, "app1")
	if err := os.Rename(clone, clone+".off"); err != nil { // prepare fails: the clone is missing
		t.Fatal(err)
	}
	e.start()
	e.c.NewRequest("C1", "U1", "100.1", request)
	// An ordinary failure is handled as today: warning and blocked.
	e.waitPost("ba step warning", inThread("100.1", ":warning: The ba step failed"))
	if st := e.stage("100.1"); st != "blocked" {
		t.Fatalf("stage after the prepare failure: %s", st)
	}
	if n := len(e.snapshotCalls()); n != 0 {
		t.Fatalf("the analyst ran %d times before prepare worked", n)
	}
	if e.count(pausePost("100.1")) != 0 || e.count(logPausePost) != 0 {
		t.Fatalf("an ordinary failure was treated as the usage limit:\n%s", e.dump())
	}

	if err := os.Rename(clone+".off", clone); err != nil {
		t.Fatal(err)
	}
	e.c.Reply("C1", "100.1", "U1", "100.2", "retry")
	e.waitPost("BA questions", inThread("100.1", "CSV or JSON"))
	first := e.snapshotCalls()[0]
	if want := "New request from Phil:\n\n" + request; !strings.HasPrefix(first.prompt, want) {
		t.Errorf("R1: first BA prompt should start with %q:\n%s", want, first.prompt)
	}
	if strings.Contains(first.prompt, "Retry where you left off.") {
		t.Errorf("R1: first BA prompt holds the retry text instead of the request:\n%s", first.prompt)
	}

	// R4: with a session, Phil's answer is passed as today.
	e.c.Reply("C1", "100.1", "U1", "100.3", "defaults")
	e.waitPost("requirements gate", inThread("100.1", "Requirements ready"))
	second := e.snapshotCalls()[1]
	if want := "Phil's reply:\n\ndefaults"; !strings.HasPrefix(second.prompt, want) {
		t.Errorf("R4: BA prompt with a session should start with %q:\n%s", want, second.prompt)
	}
	if strings.Contains(second.prompt, "New request from Phil") {
		t.Errorf("R4: BA prompt with a session repeats the request:\n%s", second.prompt)
	}
}

// R2, R3: after a restart the request text comes from the issue body (a `---` inside it is
// kept); with no session, a typed reply follows the original request; notes left while blocked
// are still added.
func TestBAPromptAfterRestart(t *testing.T) {
	const blockedText = "Add a staging switch\n\nDetails:\n---\nkeep the old flag working"
	const reqText = "Show the sold date\n\nOn the sales table."
	e := newFlow(t, []openIssue{recovered(4, "40.1", blockedText, "blocked"), recovered(3, "30.1", reqText, "requirements")},
		func(o claude.Opts) (*claude.Result, error) {
			return result(RoleBA, baOut{Status: "questions", Message: "Which page? (" + filepath.Base(o.Dir) + ")", Title: "X"}), nil
		})
	e.start()
	deadline := time.Now().Add(10 * time.Second)
	for e.c.lookup("C1", "40.1") == nil || e.c.lookup("C1", "30.1") == nil {
		if time.Now().After(deadline) {
			t.Fatal("open issues were not recovered")
		}
		time.Sleep(20 * time.Millisecond)
	}

	// R2 + R3's notes: a note while blocked, then retry.
	e.c.Reply("C1", "40.1", "U1", "40.2", "mind the legacy flag")
	e.waitPost("noted", inThread("40.1", "Noted"))
	e.c.Reply("C1", "40.1", "U1", "40.3", "retry")
	e.waitPost("BA questions for #4", inThread("40.1", "Which page? (t-4)"))
	p := e.waitCall("BA run for #4", func(rc runCall) bool { return rc.issue() == "t-4" }).prompt
	if want := "New request from Phil:\n\n" + blockedText; !strings.HasPrefix(p, want) {
		t.Errorf("R2: BA prompt after restart should start with %q:\n%s", want, p)
	}
	for _, bad := range []string{"Retry where you left off.", "Requested by Phil in Slack", "<!-- factory:"} {
		if strings.Contains(p, bad) {
			t.Errorf("R2: BA prompt after restart contains %q:\n%s", bad, p)
		}
	}
	if !strings.Contains(p, "mind the legacy flag") {
		t.Errorf("R3: the note left while blocked is missing:\n%s", p)
	}

	// R3: requirements stage, no session, Phil answers.
	e.c.Reply("C1", "30.1", "U1", "30.2", "use the staging repo")
	e.waitPost("BA questions for #3", inThread("30.1", "Which page? (t-3)"))
	p = e.waitCall("BA run for #3", func(rc runCall) bool { return rc.issue() == "t-3" }).prompt
	if want := "New request from Phil:\n\n" + reqText; !strings.HasPrefix(p, want) {
		t.Errorf("R3: BA prompt should start with the original request %q:\n%s", want, p)
	}
	i, j := strings.Index(p, "Phil's reply:"), strings.Index(p, "use the staging repo")
	if i < len(reqText) || j < i {
		t.Errorf("R3: want the original request, then \"Phil's reply:\" and the answer:\n%s", p)
	}
}

// R5/R7: a failure that isn't the usage limit is handled as today, and a successful run that
// merely mentions the limit never pauses.
func TestOrdinaryRunFailureStillBlocks(t *testing.T) {
	baCalls := 0
	e := newFlow(t, nil, func(o claude.Opts) (*claude.Result, error) {
		baCalls++
		if baCalls == 1 {
			return &claude.Result{Result: `{"type":"rate_limit_error"}`, IsError: true, Started: time.Now(), Ended: time.Now()},
				fmt.Errorf(`claude run ended with an error (subtype success): API Error: 429 {"type":"rate_limit_error"}`)
		}
		r := result(RoleBA, baOut{Status: "ready", Message: "- export", Title: "Export", Requirements: "# Export\n\nR1.", Kind: "feature", EstimateHours: 1})
		r.Result = "Done. (An earlier attempt said: usage limit reached.)"
		return r, nil
	})
	e.start()
	e.c.NewRequest("C1", "U1", "100.1", "Add an export")
	e.waitPost("warning", inThread("100.1", ":warning: The ba step failed"))
	if st := e.stage("100.1"); st != "blocked" {
		t.Fatalf("stage: %s", st)
	}
	e.c.Reply("C1", "100.1", "U1", "100.2", "retry")
	e.waitPost("requirements gate", inThread("100.1", "Requirements ready"))
	if e.count(pausePost("100.1")) != 0 || e.count(logPausePost) != 0 || e.clk.timerCount() != 0 {
		t.Fatalf("paused on a non-limit failure or a successful run:\n%s", e.dump())
	}
}

// R7–R14, R18(b): the engineer's build run hits the usage limit once. The factory pauses (no
// block, no warning), holds every job, keeps polling, and resumes by itself when the timer fires.
func TestUsageLimitPausesAndResumes(t *testing.T) {
	const blockedText = "Add a staging switch\n\nDetails:\n---\nkeep the old flag working"
	open := []openIssue{recovered(4, "40.1", blockedText, "blocked"), recovered(5, "50.1", "Old merged change", "pr")}
	specGate := make(chan struct{})
	var e *flowEnv
	limitHit := false
	var limitAt time.Time
	run := func(o claude.Opts) (*claude.Result, error) {
		issue := filepath.Base(o.Dir)
		switch o.Schema {
		case schemaBA:
			if issue == "t-7" {
				return result(RoleBA, baOut{Status: "ready", Message: "- export", Title: "Export",
					Requirements: "# Export\n\nR1. There is a feature file.", Kind: "feature", EstimateHours: 2}), nil
			}
			return result(RoleBA, baOut{Status: "questions", Message: "Which format? (" + issue + ")", Title: "X"}), nil
		case schemaTester:
			return result(RoleTester, testerOut{Status: "ready", Summary: "1 test", Commands: []TestCommand{{Repo: "app1", Command: "test -f feature.txt"}}}), nil
		case schemaEngineer:
			if strings.Contains(o.Prompt, "Write the technical spec") {
				<-specGate
				return result(RoleEngineer, engOut{Status: "ready", Summary: "spec"}), nil
			}
			if strings.Contains(o.Prompt, "Now build it") && !limitHit {
				limitHit = true
				return limitRun("Claude AI usage limit reached|" + strconv.FormatInt(limitAt.Unix(), 10))
			}
			writeNothingToDo(o)
			os.WriteFile(filepath.Join(o.Dir, "app1", "feature.txt"), []byte("done\n"), 0o644)
			return result(RoleEngineer, engOut{Status: "ready", Summary: "did it"}), nil
		case schemaBACheck:
			return result(RoleBA, baCheckOut{Status: "pass", Notes: "R1 met", EstimateHours: 3, Reasoning: "small"}), nil
		}
		return nil, fmt.Errorf("unexpected schema %q", o.Schema)
	}
	e = newFlow(t, open, run)
	base := e.clk.now()
	limitAt = base.Add(2 * time.Hour)
	resume := limitAt.Add(time.Minute) // R6: reset + 1 min
	clock := resume.Local().Format("15:04")
	e.rl.AddPR("o/app1", 5, "https://github.com/o/app1/pull/5")
	e.start()

	e.c.NewRequest("C1", "U1", "100.1", "Add an export")
	e.waitPost("requirements gate", inThread("100.1", "Requirements ready"))
	e.c.Action(actApprove, "o/app1#7", "U1", "C1", "100.1")
	// A note while the spec runs is consumed by the build prompt that then hits the limit (R12).
	e.waitCall("spec run", func(rc runCall) bool { return strings.Contains(rc.prompt, "Write the technical spec") })
	e.c.Reply("C1", "100.1", "U1", "100.2", "keep the header row")
	close(specGate)

	// R7, R8: one pause post in the thread and one in the log channel; no block, no warning.
	tp := e.waitPost("thread pause post", pausePost("100.1"))
	lp := e.waitPost("log pause post", logPausePost)
	d := e.clk.waitTimers(t, 1)
	if d < 2*time.Hour || d > 2*time.Hour+2*time.Minute {
		t.Errorf("R6/R9: resume timer set for %s, want about 2h1m", d)
	}
	for _, p := range []slackbot.Message{tp, lp} {
		if !strings.Contains(p.Text, clock) || !strings.Contains(p.Text, "in about 2 h 1 min") {
			t.Errorf("R8: pause post lacks the resume time %q / \"in about 2 h 1 min\": %s", clock, p.Text)
		}
	}
	if !strings.Contains(tp.Text, roleDisplay[RoleEngineer]) || !strings.Contains(tp.Text, "build") {
		t.Errorf("R8: thread post should name the waiting step: %s", tp.Text)
	}
	for _, want := range []string{"o/app1#7", roleDisplay[RoleEngineer], "build", "1 job"} {
		if !strings.Contains(lp.Text, want) {
			t.Errorf("R8: log post lacks %q: %s", want, lp.Text)
		}
	}
	if st := e.stage("100.1"); st != "build" {
		t.Errorf("R7: stage changed to %s", st)
	}
	if logged, _ := os.ReadFile(e.ghLog); strings.Contains(string(logged), "--add-label factory:blocked") {
		t.Errorf("R7: the request was labelled blocked:\n%s", logged)
	}
	failed := e.waitCall("failed build run", func(rc runCall) bool { return strings.Contains(rc.prompt, "Now build it") })
	if !strings.Contains(failed.prompt, "keep the header row") {
		t.Fatalf("test setup: the note should have reached the failed build prompt:\n%s", failed.prompt)
	}
	held := len(e.snapshotCalls())

	// R12: retry on the waiting request is only confirmed; other text becomes a note.
	e.c.Reply("C1", "100.1", "U1", "100.3", "retry")
	aq := e.waitPost("already queued", inThread("100.1", "Already queued"))
	if !strings.Contains(aq.Text, clock) {
		t.Errorf("R12: confirmation lacks the resume time %q: %s", clock, aq.Text)
	}
	e.c.Reply("C1", "100.1", "U1", "100.4", "use plain CSV")

	// R13: a new request still opens its issue; the reply mentions the pause and resume time.
	e.c.NewRequest("C1", "U1", "200.1", "Add an import")
	op := e.waitPost("opened during pause", inThread("200.1", "Opened <https://github.com/o/app1/issues/8"))
	if !strings.Contains(strings.ToLower(op.Text), "paused") || !strings.Contains(op.Text, "usage limit") || !strings.Contains(op.Text, clock) {
		t.Errorf("R13: Opened reply should mention the pause and %q: %s", clock, op.Text)
	}
	// R12: retry on a request blocked for another reason is queued and confirmed.
	e.c.Reply("C1", "40.1", "U1", "40.2", "retry")
	q := e.waitPost("queued confirmation", func(m slackbot.Message) bool {
		return m.Channel == "C1" && m.ThreadTS == "40.1" && strings.Contains(strings.ToLower(m.Text), "queued")
	})
	if !strings.Contains(q.Text, "resumes at") || !strings.Contains(q.Text, clock) {
		t.Errorf("R12: queued confirmation lacks the resume time: %s", q.Text)
	}

	// R9: polls still run (and close merged requests); nothing reaches the runner.
	time.Sleep(200 * time.Millisecond) // let NewRequest's goroutine enqueue the BA job first
	e.c.enqueue(job{kind: "poll"})
	e.waitPost("merged during pause", inThread("50.1", ":rocket: Merged."))
	if n := len(e.snapshotCalls()); n != held {
		t.Fatalf("R9: %d runner call(s) during the pause: %+v", n-held, e.snapshotCalls()[held:])
	}

	// R10: the timer fires; one "resumed" line; the interrupted job runs first.
	e.clk.set(resume.Add(time.Minute))
	e.clk.fire()
	rp := e.waitPost("resumed line", inLog("resumed"))
	if !strings.Contains(rp.Text, "3 job") {
		t.Errorf("R10: resumed line should count 3 waiting jobs: %s", rp.Text)
	}
	e.waitPost("PR ready", inThread("100.1", "PR ready"))
	e.waitPost("BA for the new request", inThread("200.1", "Which format? (t-8)"))
	e.waitPost("BA for the retried request", inThread("40.1", "Which format? (t-4)"))

	after := e.snapshotCalls()[held:]
	if len(after) == 0 || after[0].issue() != "t-7" {
		t.Fatalf("R10: the interrupted job should run first; calls after resume: %+v", after)
	}
	last7, firstOther, checks7 := -1, -1, 0
	var notes7 bool
	for i, rc := range after {
		if rc.issue() == "t-7" {
			last7 = i
			if rc.schema == schemaBACheck {
				checks7++
			}
			if rc.schema == schemaEngineer && strings.Contains(rc.prompt, "use plain CSV") && strings.Contains(rc.prompt, "keep the header row") {
				notes7 = true
			}
		} else if firstOther < 0 {
			firstOther = i
		}
	}
	if firstOther < 0 || last7 > firstOther {
		t.Errorf("R9/R10: the interrupted job must finish before queued jobs run: %+v", after)
	}
	if !notes7 {
		t.Errorf("R12: the resumed run didn't get Phil's notes (both the consumed one and the one sent while paused): %+v", after)
	}
	if checks7 != 1 || e.count(inThread("100.1", "PR ready")) != 1 {
		t.Errorf("R12: the waiting job ran more than once (final checks %d, PR ready posts %d)", checks7, e.count(inThread("100.1", "PR ready")))
	}

	// R8, R11: exactly one pause post each; one resumed line; nothing blocked or failed.
	if n := e.count(pausePost("100.1")); n != 1 {
		t.Errorf("R8: %d pause posts in the thread, want 1:\n%s", n, e.dump())
	}
	if n := e.count(logPausePost); n != 1 {
		t.Errorf("R8: %d pause posts in the log channel, want 1:\n%s", n, e.dump())
	}
	if n := e.count(inLog("resumed")); n != 1 {
		t.Errorf("R10: %d resumed lines, want 1", n)
	}
	if n := e.count(badPost); n != 0 {
		t.Errorf("R7: warning/failure posts:\n%s", e.dump())
	}

	// R14: events, the failed run still logged, and the ledger's owner counts untouched.
	evs := e.events(7)
	if !contains(evs, "factory/usage-limit") || !contains(evs, "factory/resume") {
		t.Errorf("R14: events for #7: %v", evs)
	}
	for _, other := range []int{4, 5, 8} {
		if ev := e.events(other); contains(ev, "factory/usage-limit") {
			t.Errorf("R14: usage-limit recorded on #%d: %v", other, ev)
		}
	}
	var failedRuns int
	e.rl.DB().QueryRow(`SELECT COUNT(*) FROM runs WHERE issue_repo='o/app1' AND issue=7 AND step='build' AND is_error=1`).Scan(&failedRuns)
	if failedRuns != 1 {
		t.Errorf("R14: failed build runs logged: %d, want 1", failedRuns)
	}
	// request, approve, the note during the spec, the note during the pause. The no-op retry and
	// the factory's events don't count.
	lr := e.ledgerRow(7)
	if lr.OwnerTouches == nil || *lr.OwnerTouches != 4 || lr.Retries != 0 {
		t.Errorf("R14: ledger owner_touches=%v retries=%d, want 4 and 0", lr.OwnerTouches, lr.Retries)
	}
}

// R11: the resumed run hits the limit again. No second thread post; the factory waits again
// until the new resume time, then carries on.
func TestUsageLimitRehitExtendsPause(t *testing.T) {
	ny, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	var limitAt time.Time
	limits := 0
	run := func(o claude.Opts) (*claude.Result, error) {
		switch o.Schema {
		case schemaBA:
			return result(RoleBA, baOut{Status: "ready", Message: "- export", Title: "Export",
				Requirements: "# Export\n\nR1. There is a feature file.", Kind: "feature", EstimateHours: 2}), nil
		case schemaTester:
			return result(RoleTester, testerOut{Status: "ready", Summary: "1 test", Commands: []TestCommand{{Repo: "app1", Command: "test -f feature.txt"}}}), nil
		case schemaEngineer:
			if strings.Contains(o.Prompt, "Write the technical spec") {
				return result(RoleEngineer, engOut{Status: "ready", Summary: "spec"}), nil
			}
			// The build run and the first engineer run after the resume both hit the limit.
			switch limits++; limits {
			case 1:
				return limitRun("Claude AI usage limit reached|" + strconv.FormatInt(limitAt.Unix(), 10))
			case 2:
				return limitRun("You've hit your limit · resets 3pm (America/New_York)")
			}
			writeNothingToDo(o)
			os.WriteFile(filepath.Join(o.Dir, "app1", "feature.txt"), []byte("done\n"), 0o644)
			return result(RoleEngineer, engOut{Status: "ready", Summary: "did it"}), nil
		case schemaBACheck:
			return result(RoleBA, baCheckOut{Status: "pass", Notes: "R1 met", EstimateHours: 3, Reasoning: "small"}), nil
		}
		return nil, fmt.Errorf("unexpected schema %q", o.Schema)
	}
	e := newFlow(t, nil, run)
	base := e.clk.now()
	limitAt = base.Add(2 * time.Hour)
	e.start()

	e.c.NewRequest("C1", "U1", "100.1", "Add an export")
	e.waitPost("requirements gate", inThread("100.1", "Requirements ready"))
	e.c.Action(actApprove, "o/app1#7", "U1", "C1", "100.1")
	e.waitPost("thread pause post", pausePost("100.1"))
	e.clk.waitTimers(t, 1)

	e.clk.set(limitAt.Add(2 * time.Minute))
	now := e.clk.now().In(ny)
	reset := time.Date(now.Year(), now.Month(), now.Day(), 15, 0, 0, 0, ny)
	if !reset.After(now) {
		reset = time.Date(now.Year(), now.Month(), now.Day()+1, 15, 0, 0, 0, ny)
	}
	resume2 := reset.Add(time.Minute)
	e.clk.fire()
	d2 := e.clk.waitTimers(t, 2)
	if want := resume2.Sub(e.clk.now()); d2 != want {
		t.Errorf("R11: the extended pause waits %s, want %s (next 15:00 New York + 1 min)", d2, want)
	}
	held := len(e.snapshotCalls())
	time.Sleep(200 * time.Millisecond)
	if n := len(e.snapshotCalls()); n != held {
		t.Fatalf("R11: %d runner call(s) after the second limit, before the new resume time", n-held)
	}
	if n := e.count(pausePost("100.1")); n != 1 {
		t.Errorf("R11: %d pause posts in the thread, want 1:\n%s", n, e.dump())
	}
	if n := e.count(logPausePost); n < 1 || n > 2 {
		t.Errorf("R11: %d pause posts in the log channel, want 1 or 2:\n%s", n, e.dump())
	} else if n == 2 {
		var second slackbot.Message
		for _, p := range e.fs.snapshot() {
			if logPausePost(p) {
				second = p
			}
		}
		if !strings.Contains(second.Text, resume2.Format("15:04")) {
			t.Errorf("R11: the log line should give the new resume time %s: %s", resume2.Format("15:04 MST"), second.Text)
		}
	}
	if st := e.stage("100.1"); st == "blocked" {
		t.Errorf("R11: the request was blocked")
	}

	e.clk.set(resume2.Add(time.Minute))
	e.clk.fire()
	e.waitPost("PR ready", inThread("100.1", "PR ready"))
	if n := e.count(pausePost("100.1")); n != 1 {
		t.Errorf("R11: %d pause posts in the thread, want 1", n)
	}
	if n := e.count(badPost); n != 0 {
		t.Errorf("R7: warning/failure posts:\n%s", e.dump())
	}
}

// R15–R17, R18(c): the Merged message and the issue-close comment, with the hours from the same
// rule as the ledger's delivered_hours.
func TestMergedMessageHours(t *testing.T) {
	cases := []struct {
		name           string
		upfront, final float64
		lastCost       float64 // the final-check run's cost; the other four runs cost $0.50 each
		hours          float64
		head           string // the summary up to the usage figures
		perHour        bool
	}{
		{"up-front only", 3, 0, 0.5, 3, "Merged. About 3 h of engineering by hand. ", true},
		{"up-front and post-build differ", 18, 20, 16.01, 18, "Merged. About 18 h of engineering by hand (20 h by the post-build estimate). ", true},
		{"post-build only", 0, 2.5, 0.5, 2.5, "Merged. About 2.5 h of engineering by hand. ", true},
		{"no estimate", 0, 0, 0.5, 0, "Merged. ", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newFlow(t, nil, func(o claude.Opts) (*claude.Result, error) {
				switch o.Schema {
				case schemaBA:
					return result(RoleBA, baOut{Status: "ready", Message: "- export", Title: "Export",
						Requirements: "# Export\n\nR1. There is a feature file.", Kind: "feature", EstimateHours: tc.upfront}), nil
				case schemaTester:
					return result(RoleTester, testerOut{Status: "ready", Summary: "1 test", Commands: []TestCommand{{Repo: "app1", Command: "test -f feature.txt"}}}), nil
				case schemaEngineer:
					if strings.Contains(o.Prompt, "Now build it") {
						writeNothingToDo(o)
						os.WriteFile(filepath.Join(o.Dir, "app1", "feature.txt"), []byte("done\n"), 0o644)
					}
					return result(RoleEngineer, engOut{Status: "ready", Summary: "did it"}), nil
				case schemaBACheck:
					r := result(RoleBA, baCheckOut{Status: "pass", Notes: "R1 met", EstimateHours: tc.final, Reasoning: "x"})
					r.TotalCostUSD = tc.lastCost
					return r, nil
				}
				return nil, fmt.Errorf("unexpected schema %q", o.Schema)
			})
			e.start()
			e.c.NewRequest("C1", "U1", "100.1", "Add an export")
			e.waitPost("requirements gate", inThread("100.1", "Requirements ready"))
			e.c.Action(actApprove, "o/app1#7", "U1", "C1", "100.1")
			e.waitPost("PR ready", inThread("100.1", "PR ready"))
			e.c.enqueue(job{kind: "poll"})
			got := e.waitPost("merged", inThread("100.1", ":rocket: Merged.")).Text

			tot := e.rl.Totals("o/app1", 7)
			summary := tc.head + fmt.Sprintf("%d role runs, %s output tokens, %.0f min of model time, ~$%.2f API-equivalent",
				tot.Runs, humanInt(tot.OutputTokens), tot.Minutes, tot.CostUSD)
			if tc.perHour {
				summary += fmt.Sprintf(" ($%.2f per estimated hour)", tot.CostUSD/tc.hours)
			}
			summary += "."
			if want := ":rocket: " + summary + " It deploys on merge; check it once it's live."; got != want {
				t.Errorf("R16: Merged message:\n got %q\nwant %q", got, want)
			}
			if tc.name == "up-front and post-build differ" {
				// The acceptance example: $18.01 total, $1.00 per estimated hour.
				if !strings.Contains(got, "~$18.01 API-equivalent ($1.00 per estimated hour).") {
					t.Errorf("R16: want ~$18.01 and $1.00 per estimated hour: %s", got)
				}
			}
			if !tc.perHour && (strings.Contains(got, "About") || strings.Contains(got, "per estimated hour")) {
				t.Errorf("R16: no estimate, but the message has hours: %s", got)
			}

			// R17: the close comment holds the same line, without the emoji and the deploy sentence.
			logged, _ := os.ReadFile(e.ghLog)
			var closeLine string
			for _, l := range strings.Split(string(logged), "\n") {
				if strings.HasPrefix(l, "issue close 7 ") {
					closeLine = l
				}
			}
			if want := "issue close 7 --repo o/app1 --comment " + summary; closeLine != want {
				t.Errorf("R17: close comment:\n got %q\nwant %q", closeLine, want)
			}
			if strings.Contains(closeLine, ":rocket:") || strings.Contains(closeLine, "It deploys") {
				t.Errorf("R17: close comment has the emoji or the deploy sentence: %s", closeLine)
			}

			// R15: the hours are the ledger's delivered_hours.
			lr := e.ledgerRow(7)
			if lr.Status != "merged" || lr.DeliveredHours != tc.hours {
				t.Errorf("R15: ledger delivered_hours %v (status %s), want %v", lr.DeliveredHours, lr.Status, tc.hours)
			}
			if tc.hours > 0 && !strings.Contains(got, "About "+fmtHours(lr.DeliveredHours)+" h ") {
				t.Errorf("R15: message hours differ from delivered_hours %v: %s", lr.DeliveredHours, got)
			}
		})
	}
}

// writeNothingToDo is what a fake engineer's build writes for the after-merging check: "Nothing to do." for
// every repo in its working directory, in the change folder the prompt names (or the one on disk).
func writeNothingToDo(o claude.Opts) {
	rel := changesDirRe.FindString(o.Prompt)
	if rel == "" {
		found, _ := filepath.Glob(filepath.Join(o.Dir, "*", "docs", "changes", "*"))
		if len(found) == 0 {
			return
		}
		rel = filepath.Join("docs", "changes", filepath.Base(found[0]))
	}
	ents, _ := os.ReadDir(o.Dir)
	var text strings.Builder
	primary := ""
	for _, e := range ents {
		if !e.IsDir() {
			continue
		}
		if _, err := os.Stat(filepath.Join(o.Dir, e.Name(), ".git")); err != nil {
			continue
		}
		text.WriteString("## " + e.Name() + "\nNothing to do.\n\n")
		if _, err := os.Stat(filepath.Join(o.Dir, e.Name(), rel)); err == nil {
			primary = e.Name()
		}
	}
	if primary != "" {
		os.WriteFile(filepath.Join(o.Dir, primary, rel, AfterMergingFile), []byte(text.String()), 0o644)
	}
}
