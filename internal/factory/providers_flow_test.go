package factory

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Phil-Win/software-factory/internal/claude"
	"github.com/Phil-Win/software-factory/internal/config"
	"github.com/Phil-Win/software-factory/internal/provider"
	"github.com/Phil-Win/software-factory/internal/slackbot"
)

var allRoleNames = []string{RoleBA, RoleEngineer, RoleTester}

// noClaude is Claude's runner in a test where Claude must never run (it isn't listed for any role).
func noClaude(t *testing.T) func(context.Context, claude.Opts) (*claude.Result, error) {
	return func(_ context.Context, o claude.Opts) (*claude.Result, error) {
		t.Errorf("Claude ran (schema %.30q) but no role lists it", o.Schema)
		return nil, errors.New("claude must not run")
	}
}

// withLists turns on the stand-ins and gives each role the named providers in order (models are "m-<name>").
func withLists(t *testing.T, cfg *config.Config, lists map[string][]string, ps ...*standin) *Providers {
	t.Helper()
	cfg.RoleProviders = map[string][]config.ProviderEntry{}
	for role, names := range lists {
		for _, n := range names {
			cfg.RoleProviders[role] = append(cfg.RoleProviders[role], config.ProviderEntry{Provider: n, Model: "m-" + n})
		}
	}
	avail := []provider.Provider{provider.NewClaude(noClaude(t))}
	for _, p := range ps {
		cfg.Providers = append(cfg.Providers, p.name)
		avail = append(avail, p)
	}
	out, err := NewProviders(cfg, avail...)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func allRolesList(names ...string) map[string][]string {
	m := map[string][]string{}
	for _, r := range allRoleNames {
		m[r] = names
	}
	return m
}

// standinFlow is a flow env whose roles all run on the given stand-ins.
func standinFlow(t *testing.T, lists map[string][]string, ps ...*standin) *flowEnv {
	return newFlowP(t, nil, func(e *flowEnv) *Providers { return withLists(t, e.cfg, lists, ps...) })
}

// toPR takes a request from intake through approval to its PR and returns the "PR ready" post.
func (e *flowEnv) toPR() string {
	e.t.Helper()
	capturing(e) // keeps the PR body for prBody
	e.start()
	e.c.NewRequest("C1", "U1", "100.1", "Add an export")
	e.waitPost("gate", inThread("100.1", "Requirements ready"))
	e.c.Action(actApprove, "o/app1#7", "U1", "C1", "100.1")
	return e.waitPost("pr", inThread("100.1", "PR ready")).Text
}

func (e *flowEnv) query(q string, args ...any) *sql.Row { return e.rl.DB().QueryRow(q, args...) }

func (e *flowEnv) count1(q string, args ...any) int {
	e.t.Helper()
	var n int
	if err := e.query(q, args...).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

func (e *flowEnv) commitMessage() string {
	e.t.Helper()
	out, err := exec.Command("git", "--git-dir", filepath.Join(e.root, "fork-app1.git"), "log", "-1", "--format=%B", "factory/7-add-an-export").CombinedOutput()
	if err != nil {
		e.t.Fatalf("fork branch: %v %s", err, out)
	}
	return string(out)
}

func (e *flowEnv) prBody() string {
	e.t.Helper()
	if !strings.Contains(e.ghLogText(), "pr create") {
		e.t.Fatalf("no PR created:\n%s", e.ghLogText())
	}
	b, err := os.ReadFile(filepath.Join(e.binDir(), "stdin-pr-create")) // kept by capturing (toPR)
	if err != nil {
		e.t.Fatalf("PR body: %v", err)
	}
	return string(b)
}

const claudeFooter = "🤖 Generated with [Claude Code](https://claude.com/claude-code)"
const claudeTrailer = "Co-Authored-By: Claude <noreply@anthropic.com>"

// R1, R5, R15, R18, R20: a stand-in as the only entry for every role runs a request from intake to its PR;
// every run is logged under its name, and the PR text and the commit name it.
func TestStandinRunsWholeRequest(t *testing.T) {
	s := newStandin("standin", nil)
	s.script = s.happyScript(false)
	e := standinFlow(t, allRolesList("standin"), s)
	e.toPR()

	total := e.count1(`SELECT COUNT(*) FROM runs`)
	if total < 5 {
		t.Fatalf("only %d runs logged", total)
	}
	if n := e.count1(`SELECT COUNT(*) FROM runs WHERE provider='standin'`); n != total {
		t.Fatalf("%d of %d runs carry the stand-in's name", n, total)
	}
	if n := e.count1(`SELECT COUNT(*) FROM sessions WHERE provider='standin'`); n < 2 {
		t.Fatalf("saved sessions record their provider: %d", n)
	}
	for _, tu := range s.seen() {
		if tu.Model != "m-standin" {
			t.Errorf("a turn ran with model %q, want the entry's model", tu.Model)
		}
		if tu.Dir == "" || tu.Schema == "" {
			t.Errorf("turn is missing its dir or schema: %+v", tu)
		}
	}
	// Roles' needs reach the provider as the engine's own turn fields.
	for _, tu := range s.bySchema(schemaBA) {
		if !tu.ReadOnly || len(tu.AllowedTools) == 0 {
			t.Errorf("BA turn must be read-only with its tools: %+v", tu)
		}
	}
	for _, tu := range s.bySchema(schemaEngineer) {
		if tu.ReadOnly {
			t.Errorf("engineer turn must edit files: %+v", tu)
		}
	}
	body := e.prBody()
	if !strings.Contains(body, s.attr.Footer) || strings.Contains(body, "Claude Code") {
		t.Fatalf("PR text should name the stand-in only:\n%s", body)
	}
	if msg := e.commitMessage(); !strings.Contains(msg, s.attr.Trailer) || strings.Contains(msg, "Claude") {
		t.Fatalf("commit message: %q", msg)
	}
}

// R18: a Claude-only request gets today's PR footer and commit trailer, exactly.
func TestClaudeOnlyPRTextUnchanged(t *testing.T) {
	e := newFlow(t, nil, func(o claude.Opts) (*claude.Result, error) {
		switch o.Schema {
		case schemaBA:
			return result(RoleBA, baOut{Status: "ready", Message: "- w", Title: "Export", Requirements: "# E\n\nR1. A file.", Kind: "feature", EstimateHours: 2}), nil
		case schemaTester:
			return result(RoleTester, testerOut{Status: "ready", Summary: "t", Commands: []TestCommand{{Repo: "app1", Command: "test -f feature.txt"}}}), nil
		case schemaEngineer:
			if strings.Contains(o.Prompt, "Now build it") {
				writeNothingToDo(o)
				os.WriteFile(filepath.Join(o.Dir, "app1", "feature.txt"), []byte("done\n"), 0o644)
			}
			return result(RoleEngineer, engOut{Status: "ready", Summary: "did it"}), nil
		case schemaBACheck:
			return result(RoleBA, baCheckOut{Status: "pass", Notes: "R1 met", EstimateHours: 3}), nil
		}
		return nil, errors.New("unexpected")
	})
	e.toPR()
	body := e.prBody()
	if n := strings.Count(body, claudeFooter); n != 1 || strings.Count(body, "Generated with") != 1 {
		t.Fatalf("PR footer, want today's line once:\n%s", body)
	}
	msg := strings.TrimSpace(e.commitMessage())
	if !strings.HasSuffix(msg, "\n\nPart of https://github.com/o/app1/issues/7\n\n"+claudeTrailer) || strings.Count(msg, "Co-Authored-By") != 1 {
		t.Fatalf("commit message: %q", msg)
	}
	if n := e.count1(`SELECT COUNT(*) FROM runs WHERE provider<>'claude'`); n != 0 {
		t.Fatalf("%d runs not logged as claude", n)
	}
}

// R18: when two providers worked on a request, both are named.
func TestTwoProvidersAreBothNamed(t *testing.T) {
	a, b := newStandin("alpha", nil), newStandin("beta", nil)
	a.script, b.script = a.happyScript(false), b.happyScript(false)
	lists := map[string][]string{RoleBA: {"alpha"}, RoleTester: {"alpha"}, RoleEngineer: {"beta"}}
	e := standinFlow(t, lists, a, b)
	e.toPR()
	body, msg := e.prBody(), e.commitMessage()
	for _, p := range []*standin{a, b} {
		if !strings.Contains(body, p.attr.Footer) {
			t.Errorf("PR text misses %s's footer:\n%s", p.name, body)
		}
		if !strings.Contains(msg, p.attr.Trailer) {
			t.Errorf("commit message misses %s's trailer: %q", p.name, msg)
		}
	}
	if strings.Count(msg, a.attr.Trailer) != 1 {
		t.Errorf("trailers aren't deduplicated: %q", msg)
	}
	if got := e.count1(`SELECT COUNT(DISTINCT provider) FROM runs`); got != 2 {
		t.Fatalf("providers in the run log: %d", got)
	}
}

func badAnswer(s *standin) *provider.Result {
	r := s.answer(map[string]string{"status": "bogus"}, false)
	return r
}

// R8: the first answer doesn't fit, the second does: exactly two turns, the step succeeds, and the retry is logged.
func TestFormatRetrySucceeds(t *testing.T) {
	s := newStandin("standin", nil)
	good := s.happyScript(false)
	var first *provider.Result
	s.script = func(tu provider.Turn, n int) (*provider.Result, error) {
		if tu.Schema == schemaBA && first == nil {
			first = badAnswer(s)
			return first, nil
		}
		return good(tu, n)
	}
	e := standinFlow(t, allRolesList("standin"), s)
	e.start()
	e.c.NewRequest("C1", "U1", "100.1", "Add an export")
	e.waitPost("gate", inThread("100.1", "Requirements ready"))

	ba := s.bySchema(schemaBA)
	if len(ba) != 2 {
		t.Fatalf("BA turns: %d, want exactly 2", len(ba))
	}
	if !strings.Contains(ba[1].Prompt, "didn't fit the required format") {
		t.Errorf("the retry doesn't say what was wrong:\n%s", ba[1].Prompt)
	}
	if ba[1].Resume != first.SessionID {
		t.Errorf("the retry should continue the same session: resume %q, want %q", ba[1].Resume, first.SessionID)
	}
	if got := e.query(`SELECT group_concat(format_retry) FROM (SELECT format_retry FROM runs WHERE role=? AND step='requirements' ORDER BY id)`, RoleBA); true {
		var s string
		if err := got.Scan(&s); err != nil || s != "0,1" {
			t.Fatalf("format_retry column: %q %v", s, err)
		}
	}
	if e.count(badPost) != 0 {
		t.Fatalf("a recovered answer posted a failure:\n%s", e.dump())
	}
}

// R8: two bad answers fail the step as today, with both turns logged.
func TestFormatRetryFails(t *testing.T) {
	s := newStandin("standin", nil)
	s.script = func(tu provider.Turn, _ int) (*provider.Result, error) { return badAnswer(s), nil }
	e := standinFlow(t, allRolesList("standin"), s)
	e.start()
	e.c.NewRequest("C1", "U1", "100.1", "Add an export")
	e.waitPost("failure", inThread("100.1", "The ba step failed"))
	if n := len(s.bySchema(schemaBA)); n != 2 {
		t.Fatalf("BA turns: %d, want 2 (one retry only)", n)
	}
	if n := e.count1(`SELECT COUNT(*) FROM runs WHERE role=?`, RoleBA); n != 2 {
		t.Fatalf("logged runs: %d", n)
	}
	if n := e.count1(`SELECT COUNT(*) FROM runs WHERE format_retry=1`); n != 1 {
		t.Fatalf("retry rows: %d", n)
	}
	if st := e.stage("100.1"); st != "blocked" {
		t.Fatalf("stage: %s", st)
	}
}

func limitFor(name string, at time.Time) func(provider.Turn, int) (*provider.Result, error) {
	return func(provider.Turn, int) (*provider.Result, error) {
		return nil, &provider.LimitError{Provider: name, Resume: at, Err: errors.New("limit reached")}
	}
}

// R3, R12: a limit any provider reports pauses the request until the time it gives, then it carries on.
func TestStandinLimitPausesUntilReset(t *testing.T) {
	var resume time.Time
	s := newStandin("standin", nil)
	good := s.happyScript(false)
	hit := false
	s.script = func(tu provider.Turn, n int) (*provider.Result, error) {
		if !hit {
			hit = true
			return nil, &provider.LimitError{Provider: "standin", Resume: resume, Err: errors.New("limit reached")}
		}
		return good(tu, n)
	}
	e := standinFlow(t, allRolesList("standin"), s)
	resume = e.clk.now().Add(2*time.Hour + time.Minute)
	e.start()
	e.c.NewRequest("C1", "U1", "100.1", "Add an export")
	post := e.waitPost("pause", pausePost("100.1"))
	if !strings.Contains(post.Text, "Standin") || strings.Contains(post.Text, "Claude") {
		t.Fatalf("the pause should name the provider that hit its limit: %s", post.Text)
	}
	if d := e.clk.waitTimers(t, 1); d != 2*time.Hour+time.Minute {
		t.Fatalf("waits %s, want until one minute after the reset", d)
	}
	e.clk.set(resume)
	e.clk.fire()
	e.waitPost("gate after the resume", inThread("100.1", "Requirements ready"))
}

// R3: Claude's own limit text (an unknown reset) still pauses for an hour, in today's words.
func TestClaudeLimitUnknownResetWaitsAnHour(t *testing.T) {
	e := newFlow(t, nil, func(o claude.Opts) (*claude.Result, error) { return limitRun("Claude AI usage limit reached") })
	e.start()
	e.c.NewRequest("C1", "U1", "100.1", "Add an export")
	post := e.waitPost("pause", pausePost("100.1"))
	if !strings.Contains(post.Text, "The Claude usage limit was reached.") {
		t.Fatalf("pause text changed: %s", post.Text)
	}
	if d := e.clk.waitTimers(t, 1); d != time.Hour {
		t.Fatalf("waits %s, want an hour", d)
	}
	if e.count(logPausePost) == 0 {
		t.Fatal("no log-channel pause post")
	}
}

// R9: [A, B] with A at its limit: B is used, and A isn't asked again before it resets.
func TestFallsToNextProviderOnLimit(t *testing.T) {
	a, b := newStandin("alpha", nil), newStandin("beta", nil)
	b.script = b.happyScript(false)
	e := standinFlow(t, allRolesList("alpha", "beta"), a, b)
	a.script = limitFor("alpha", e.clk.now().Add(3*time.Hour))
	e.toPR()
	if e.count(pausePost("100.1")) != 0 {
		t.Fatalf("a request paused although B could serve it:\n%s", e.dump())
	}
	if n := len(a.seen()); n != 1 {
		t.Fatalf("A was asked %d times, want once (then skipped until its reset)", n)
	}
	if len(b.bySchema(schemaBA)) == 0 || len(b.bySchema(schemaEngineer)) == 0 || len(b.bySchema(schemaTester)) == 0 {
		t.Fatal("B didn't serve every role")
	}
	if n := e.count1(`SELECT COUNT(*) FROM runs WHERE provider='beta' AND is_error=0`); n < 5 {
		t.Fatalf("B's runs: %d", n)
	}
}

// R12: every entry at a limit: the request waits for the earliest reset.
func TestAllAtLimitWaitsForEarliestReset(t *testing.T) {
	a, b := newStandin("alpha", nil), newStandin("beta", nil)
	e := standinFlow(t, allRolesList("alpha", "beta"), a, b)
	a.script = limitFor("alpha", e.clk.now().Add(3*time.Hour))
	b.script = limitFor("beta", e.clk.now().Add(2*time.Hour))
	e.start()
	e.c.NewRequest("C1", "U1", "100.1", "Add an export")
	e.waitPost("pause", pausePost("100.1"))
	if d := e.clk.waitTimers(t, 1); d != 2*time.Hour {
		t.Fatalf("waits %s, want the earlier reset (2h)", d)
	}
}

func signedOut(name string) func(provider.Turn, int) (*provider.Result, error) {
	return func(provider.Turn, int) (*provider.Result, error) {
		return nil, &provider.HoldError{Provider: name, Display: strings.ToUpper(name[:1]) + name[1:], Kind: provider.SignIn, Err: errors.New("not logged in")}
	}
}

// R4, R9: A signed out and B listed: B runs, and the log channel says A needs a manual sign-in.
func TestSignedOutFallsToListedProvider(t *testing.T) {
	a, b := newStandin("alpha", nil), newStandin("beta", nil)
	a.script, b.script = signedOut("alpha"), b.happyScript(false)
	e := standinFlow(t, allRolesList("alpha", "beta"), a, b)
	e.toPR()
	post := e.waitPost("hold note", inLog("Held: Alpha"))
	if !strings.Contains(post.Text, "sign-in") || !strings.Contains(strings.ToLower(post.Text), "by hand") {
		t.Fatalf("sign-in message: %s", post.Text)
	}
	if len(b.bySchema(schemaBA)) == 0 {
		t.Fatal("B never ran")
	}
}

// R4 (was: the step stops): A signed out and no other entry: the job is held in the queue, the request
// isn't blocked, and nothing is posted in its thread as a failure.
func TestSignedOutHoldsWithoutFallback(t *testing.T) {
	a := newStandin("alpha", signedOut("alpha"))
	e := standinFlow(t, allRolesList("alpha"), a)
	e.start()
	e.c.NewRequest("C1", "U1", "100.1", "Add an export")
	post := e.waitPost("hold", inLog("Held: Alpha"))
	if !strings.Contains(strings.ToLower(post.Text), "by hand") {
		t.Fatalf("hold message: %s", post.Text)
	}
	if e.count(pausePost("100.1")) != 0 {
		t.Fatal("a sign-in hold was treated as a usage limit")
	}
	if st := e.stage("100.1"); st == "blocked" {
		t.Fatal("the request was blocked")
	}
	if n := e.count(func(m slackbot.Message) bool {
		return m.Channel == "C1" && m.ThreadTS == "100.1" && strings.Contains(strings.ToLower(m.Text), "failed")
	}); n != 0 {
		t.Fatalf("a failure was posted in the thread:\n%s", e.dump())
	}
}

// R6: a provider without images (or the data tools) isn't chosen for a BA step that needs them.
func TestStepNeedsPickTheNextEntry(t *testing.T) {
	for _, tc := range []struct {
		name  string
		lack  provider.Capability
		setup func(t *testing.T, e *flowEnv, r *Request)
	}{
		{"image attachment", provider.Images, func(t *testing.T, e *flowEnv, r *Request) {
			d := filepath.Join(e.c.WorkDir(r), AttachmentsDir)
			os.MkdirAll(d, 0o755)
			os.WriteFile(filepath.Join(d, "1-shot.png"), []byte("x"), 0o644)
		}},
		{"data access", provider.DataTools, func(t *testing.T, e *flowEnv, r *Request) {
			e.cfg.DataAccess = daBlock(RoleBA)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, b := newStandin("alpha", nil).without(tc.lack), newStandin("beta", nil)
			ok := func(provider.Turn, int) (*provider.Result, error) { return b.answer(map[string]string{}, false), nil }
			a.script, b.script = ok, ok
			e := standinFlow(t, map[string][]string{RoleBA: {"alpha", "beta"}, RoleEngineer: {"alpha"}, RoleTester: {"alpha"}}, a, b)
			r := &Request{App: &e.cfg.Apps[0], Issue: 7, IssueURL: "https://github.com/o/app1/issues/7"}
			var out map[string]any
			// Without the need, the first entry serves.
			if err := e.c.invoke(e.ctx, r, RoleBA, "t", "p", "{}", &out); err != nil {
				t.Fatal(err)
			}
			if len(a.seen()) != 1 || len(b.seen()) != 0 {
				t.Fatalf("no need: A %d turns, B %d", len(a.seen()), len(b.seen()))
			}
			tc.setup(t, e, r)
			if err := e.c.invoke(e.ctx, r, RoleBA, "t", "p", "{}", &out); err != nil {
				t.Fatal(err)
			}
			if len(a.seen()) != 1 || len(b.seen()) != 1 {
				t.Fatalf("with the need: A %d turns, B %d, want B to serve it", len(a.seen()), len(b.seen()))
			}
			if tc.lack == provider.DataTools && b.seen()[0].DataTools != "/etc/x/mcp.json" {
				t.Errorf("data tools config not passed: %q", b.seen()[0].DataTools)
			}
			// And with no entry able to serve it, the step fails and says why.
			only := newStandin("gamma", func(provider.Turn, int) (*provider.Result, error) { return nil, errors.New("must not run") }).without(tc.lack)
			e2 := standinFlow(t, map[string][]string{RoleBA: {"gamma"}, RoleEngineer: {"gamma"}, RoleTester: {"gamma"}}, only)
			r2 := &Request{App: &e2.cfg.Apps[0], Issue: 7, IssueURL: "https://github.com/o/app1/issues/7"}
			tc.setup(t, e2, r2)
			err := e2.c.invoke(e2.ctx, r2, RoleBA, "t", "p", "{}", &out)
			if err == nil || !strings.Contains(err.Error(), "no provider") || !strings.Contains(err.Error(), string(tc.lack)) {
				t.Fatalf("want a 'no provider' error naming %q, got %v", tc.lack, err)
			}
			if len(only.seen()) != 0 {
				t.Fatal("a provider lacking a need was given the step")
			}
		})
	}
}

// R16: a session resumes only on the provider that made it.
func TestSessionResumesOnlyOnItsProvider(t *testing.T) {
	newReq := func(e *flowEnv) *Request {
		return &Request{App: &e.cfg.Apps[0], Issue: 7, IssueURL: "https://github.com/o/app1/issues/7", Date: "2026-12-27", Slug: "x", Channel: "C1", ThreadTS: "1.1"}
	}
	run := func(prov string) (*standin, *flowEnv, *Request) {
		s := newStandin(prov, nil)
		s.script = func(provider.Turn, int) (*provider.Result, error) { return s.answer(map[string]string{}, false), nil }
		e := standinFlow(t, allRolesList(prov), s)
		return s, e, newReq(e)
	}
	var out map[string]any

	// Made by another provider: no resume ID, a fresh start with the hand-off, and the new session is saved for this one.
	b, e, r := run("beta")
	if err := e.rl.SetSessionWith("o/app1", 7, RoleEngineer, "old-session", "alpha"); err != nil {
		t.Fatal(err)
	}
	if err := e.c.invoke(e.ctx, r, RoleEngineer, "build", "DO THE WORK", "{}", &out); err != nil {
		t.Fatal(err)
	}
	got := b.seen()[0]
	if got.Resume != "" {
		t.Fatalf("resumed another provider's session: %q", got.Resume)
	}
	if !strings.HasPrefix(got.Prompt, "You're continuing work on") || !strings.Contains(got.Prompt, "DO THE WORK") {
		t.Fatalf("the engineer should start with the hand-off, then the prompt:\n%s", got.Prompt)
	}
	id, prov := e.rl.SessionWith("o/app1", 7, RoleEngineer)
	if prov != "beta" || id == "" || id == "old-session" {
		t.Fatalf("saved session: %q by %q", id, prov)
	}
	// The next turn on the same provider resumes it, without the hand-off.
	if err := e.c.invoke(e.ctx, r, RoleEngineer, "build", "AGAIN", "{}", &out); err != nil {
		t.Fatal(err)
	}
	if next := b.seen()[1]; next.Resume != id || strings.HasPrefix(next.Prompt, "You're continuing") {
		t.Fatalf("second turn: resume %q (want %q), prompt %.40q", next.Resume, id, next.Prompt)
	}

	// Made by the same provider: resumed.
	a, e2, r2 := run("alpha")
	if err := e2.rl.SetSessionWith("o/app1", 7, RoleEngineer, "mine", "alpha"); err != nil {
		t.Fatal(err)
	}
	if err := e2.c.invoke(e2.ctx, r2, RoleEngineer, "build", "p", "{}", &out); err != nil {
		t.Fatal(err)
	}
	if got := a.seen()[0].Resume; got != "mine" {
		t.Fatalf("resume = %q, want the provider's own session", got)
	}
}

// R17: a provider that reports tokens only: tokens are stored, no dollars, and the text says so.
func TestTokensOnlyProviderInTheFlow(t *testing.T) {
	s := newStandin("standin", nil)
	s.script = s.happyScript(true)
	e := standinFlow(t, allRolesList("standin"), s)
	pr := e.toPR()
	total := e.count1(`SELECT COUNT(*) FROM runs`)
	if n := e.count1(`SELECT COUNT(*) FROM runs WHERE cost_usd IS NULL`); n != total || total == 0 {
		t.Fatalf("%d of %d runs have no dollar figure", n, total)
	}
	if n := e.count1(`SELECT COUNT(*) FROM runs WHERE output_tokens > 0`); n != total {
		t.Fatalf("tokens stored for %d of %d runs", n, total)
	}
	if got := e.rl.Totals("o/app1", 7); got.UnpricedRuns != total || got.CostUSD != 0 {
		t.Fatalf("totals: %+v", got)
	}
	if !strings.Contains(pr, "tokens only") {
		t.Fatalf("PR post should say runs were counted in tokens only:\n%s", pr)
	}
	if row := e.ledgerRow(7); row.Spend.UnpricedRuns != total || row.Spend.APIUSD != 0 || row.Spend.Tokens.Output == 0 {
		t.Fatalf("ledger spend: %+v", row.Spend)
	}
}
