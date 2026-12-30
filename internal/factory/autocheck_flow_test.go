package factory

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Phil-Win/software-factory/internal/config"
	"github.com/Phil-Win/software-factory/internal/runlog"
)

// Flow tests for the factory's own checks (auto_checks): R3, R7-R10, R13-R16, R19/R20. The live app is an
// httptest server; GitHub is the hooks (and a fake gh on PATH that must see no writes).

const testMerge = "abcdef1234567890abcdef1234567890abcdef12"

type liveApp struct {
	mu      sync.Mutex
	hits    map[string]int
	version string
	srv     *httptest.Server
}

func newLiveApp(t *testing.T) *liveApp {
	a := &liveApp{hits: map[string]int{}, version: testMerge}
	a.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		a.hits[r.Method+" "+r.URL.Path]++
		v := a.version
		a.mu.Unlock()
		switch r.URL.Path {
		case "/version":
			fmt.Fprintf(w, `{"commit":%q}`, v)
		case "/ok", "/ok2", "/ok3":
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, "<html><body><h1>Items</h1><p>All the items are listed here for everyone to see.</p></body></html>")
		case "/bad":
			w.WriteHeader(500)
			fmt.Fprint(w, "oops")
		case "/api":
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"count": 3}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(a.srv.Close)
	return a
}

func (a *liveApp) hit(k string) int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.hits[k]
}

type autoClock struct {
	mu sync.Mutex
	t  time.Time
}

func (k *autoClock) now() time.Time {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.t
}

func (k *autoClock) wait(d time.Duration) <-chan time.Time {
	k.mu.Lock()
	k.t = k.t.Add(d)
	k.mu.Unlock()
	ch := make(chan time.Time, 1)
	ch <- time.Now()
	return ch
}

type autoFixture struct {
	c     *Coordinator
	slack *fakeSlack
	log   *runlog.Log
	app   *liveApp
	ghLog string
	req   *Request
	cfg   *config.Config
}

func autoStep(do, expect string, probe map[string]any) map[string]any {
	return map[string]any{"owner": "factory", "do": do, "expect": expect, "probe": probe}
}

func plainOwnerStep(do, expect string) map[string]any {
	return map[string]any{"owner": "owner", "do": do, "expect": expect}
}

func newAutoFixture(t *testing.T, on bool, version bool, steps ...map[string]any) *autoFixture {
	ghLog, _ := fakeGH(t)
	app := newLiveApp(t)
	root := t.TempDir()
	repo := config.Repo{Name: "web", Upstream: "o/web", Fork: "bot/web", LiveURL: app.srv.URL}
	if version {
		repo.VersionURL = app.srv.URL + "/version"
	}
	cfg := &config.Config{Suite: "test", Owners: []string{"U1"}, LogChannel: config.Channel{ID: "CLOG"},
		DataDir: filepath.Join(root, "data"), ReposDir: root, MaxFixRounds: 2, PollMinutes: 60, RunTimeoutMinutes: 5,
		Apps: []config.App{{Key: "t", Name: "Test", Enabled: true, Channel: config.Channel{ID: "C1"},
			IssueRepo: "o/web", Repos: []config.Repo{repo}}}}
	if on {
		cfg.AutoChecks = &config.AutoChecks{Enabled: true, CredentialsFile: filepath.Join(root, "missing.json"),
			Browser: filepath.Join(root, "no-chromium"), LiveWaitMinutes: 10, LivePollMinutes: 3}
	}
	os.MkdirAll(cfg.DataDir, 0o755)
	rl, err := runlog.Open(cfg.DataDir, cfg.Suite)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { rl.Close() })
	fs := &fakeSlack{}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	c := New(ctx, cfg, fs, rl, nil, map[string]string{}, "")
	clock := &autoClock{t: time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)}
	c.now = clock.now
	c.auto = autoHooks{
		mergeCommit: func(context.Context, string) (string, error) { return testMerge, nil },
		compare:     func(context.Context, string, string, string) (string, error) { return "behind", nil },
		wait:        clock.wait,
	}
	r := &Request{App: &cfg.Apps[0], Issue: 7, IssueURL: "https://github.com/o/web/issues/7", Title: "T", Channel: "C1",
		ThreadTS: "100.1", PRs: []string{"https://github.com/o/web/pull/3"}}
	b, _ := json.Marshal(steps)
	text, _, err := cleanSteps(r.App, mustSteps(t, string(b)))
	if err != nil {
		t.Fatal(err)
	}
	if err := rl.SetSteps("o/web", 7, text, ownerStepsJSON(text)); err != nil {
		t.Fatal(err)
	}
	return &autoFixture{c: c, slack: fs, log: rl, app: app, ghLog: ghLog, req: r, cfg: cfg}
}

func mustSteps(t *testing.T, s string) []checkStep {
	var out []checkStep
	if err := json.Unmarshal([]byte(s), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// merge runs the merge step and waits for the checker to finish.
func (f *autoFixture) merge(t *testing.T) {
	t.Helper()
	f.c.startCheck(context.Background(), f.req, false)
	f.c.bg.Wait()
}

func (f *autoFixture) state(t *testing.T) string {
	k, _, err := f.log.Checklist("o/web", 7)
	if err != nil {
		t.Fatal(err)
	}
	return k.State
}

func (f *autoFixture) postsWith(sub string) []int {
	f.slack.mu.Lock()
	defer f.slack.mu.Unlock()
	var out []int
	for i, p := range f.slack.posts {
		if strings.Contains(p.Text, sub) {
			out = append(out, i)
		}
	}
	return out
}

func (f *autoFixture) post(i int) (text string, buttons bool, channel, thread string) {
	f.slack.mu.Lock()
	defer f.slack.mu.Unlock()
	p := f.slack.posts[i]
	return p.Text, len(p.Blocks) > 0, p.Channel, p.ThreadTS
}

// Every post went to the request's channel and thread, and gh saw no write (R7).
func (f *autoFixture) onlyInThread(t *testing.T) {
	t.Helper()
	f.slack.mu.Lock()
	for _, p := range f.slack.posts {
		if p.Channel != "C1" || p.ThreadTS != "100.1" {
			t.Errorf("R7: post outside the thread: %s/%s %q", p.Channel, p.ThreadTS, p.Text)
		}
	}
	f.slack.mu.Unlock()
	b, _ := os.ReadFile(f.ghLog)
	for _, w := range []string{"issue create", "issue comment", "pr comment"} {
		if strings.Contains(string(b), w) {
			t.Errorf("R7: gh %s called: %s", w, b)
		}
	}
}

var (
	pOK   = map[string]any{"kind": "page", "repo": "web", "path": "/ok", "status": 200, "text": "Items"}
	pBad  = map[string]any{"kind": "page", "repo": "web", "path": "/bad", "status": 200}
	pMiss = map[string]any{"kind": "value", "repo": "web", "path": "/api", "field": "total", "exists": true}
)

// R14/R15/R16: one passed, one failed, one needs-Phil.
func TestAutoCheckMixedResults(t *testing.T) {
	f := newAutoFixture(t, true, true,
		autoStep("The items page loads", "It shows Items", pOK),
		autoStep("The report page loads", "It answers", pBad),
		autoStep("The total is there", "A total shows", pMiss))
	f.merge(t)
	f.onlyInThread(t)
	cf := f.postsWith("Checked for you")
	if len(cf) != 1 {
		t.Fatalf("R14: %d checked-for-you posts", len(cf))
	}
	text, _, _, _ := f.post(cf[0])
	fi, ni, pi := strings.Index(text, "*Failed*"), strings.Index(text, "*Needs Phil*"), strings.Index(text, "*Passed*")
	if fi < 0 || ni < fi || pi < ni {
		t.Errorf("R14: order failed < needs < passed broken:\n%s", text)
	}
	for _, w := range []string{"Saw:", "Unsure:", "Best guess:", "Evidence:", "Dec 27"} {
		if !strings.Contains(text, w) {
			t.Errorf("R14: %q missing:\n%s", w, text)
		}
	}
	ck := f.postsWith("*Check it*")
	if len(ck) != 1 {
		t.Fatalf("R15: %d check posts", len(ck))
	}
	ctext, buttons, _, _ := f.post(ck[0])
	if !buttons || !strings.Contains(ctext, "Failed automatic checks") || !strings.Contains(ctext, "Needs you") || strings.Contains(ctext, "items page loads") {
		t.Errorf("R15: the check should list failed and needs-Phil only, with buttons:\n%s", ctext)
	}
	if s := f.state(t); s != runlog.CheckPending {
		t.Errorf("R16: state %q, want pending", s)
	}
	run, _, _ := f.log.AutoCheckRun("o/web", 7)
	if run.PostedAt.IsZero() {
		t.Error("R13: not marked posted")
	}
}

// R15: all passed and no owner steps: no buttons, no ask, "no check needed".
func TestAutoCheckAllPassedNeedsNothing(t *testing.T) {
	f := newAutoFixture(t, true, true, autoStep("The items page loads", "It shows Items", pOK))
	f.merge(t)
	if s := f.state(t); s != runlog.CheckNotNeeded {
		t.Errorf("R15: state %q, want not_needed", s)
	}
	for _, i := range f.postsWith("Nothing for Phil to check") {
		if _, b, _, _ := f.post(i); b {
			t.Error("R15: buttons on a request with nothing to check")
		}
	}
	if len(f.postsWith("Nothing for Phil to check")) != 1 || len(f.postsWith("*Check it*")) != 0 {
		t.Error("R15: want one 'nothing to check' post and no check")
	}
	f.onlyInThread(t)
}

// R15: a needs-Phil result and no owner steps: the check holds just that step.
func TestAutoCheckNeedsPhilOnly(t *testing.T) {
	f := newAutoFixture(t, true, true, autoStep("The total is there", "A total shows", pMiss))
	f.merge(t)
	ck := f.postsWith("*Check it*")
	if len(ck) != 1 || f.state(t) != runlog.CheckPending {
		t.Fatalf("R15: want one check, pending; got %d, %q", len(ck), f.state(t))
	}
	text, b, _, _ := f.post(ck[0])
	if !b || !strings.Contains(text, "The total is there") || strings.Contains(text, "For ") {
		t.Errorf("R15: the check should hold just the needs-Phil step:\n%s", text)
	}
}

// R9/R20: no version address: couldn't confirm it's live at once, nothing sent to the pages.
func TestAutoCheckNoVersionAddress(t *testing.T) {
	f := newAutoFixture(t, true, false, autoStep("The items page loads", "It shows Items", pOK),
		plainOwnerStep("Open the items page and look at the list", "The list shows"))
	f.merge(t)
	if f.app.hit("GET /ok") != 0 {
		t.Error("R9: a probe ran on an unconfirmed repo")
	}
	cf := f.postsWith("Checked for you")
	if len(cf) != 1 {
		t.Fatal("R9: no checked-for-you post")
	}
	text, _, _, _ := f.post(cf[0])
	if !strings.Contains(text, "Couldn't confirm it's live") || !strings.Contains(text, "no version address") || strings.Contains(text, "*Passed*") {
		t.Errorf("R9: %s", text)
	}
	ck := f.postsWith("*Check it*")
	if len(ck) != 1 {
		t.Fatal("R9: no check")
	}
	ctext, _, _, _ := f.post(ck[0])
	if !strings.Contains(ctext, "couldn't confirm it's live") || !strings.Contains(ctext, "Open the items page") {
		t.Errorf("R9/R15: the check should hold the needs-Phil step and the owner step:\n%s", ctext)
	}
}

// R8/R9: a version older than the merge until the limit: unconfirmed, no check ran.
func TestAutoCheckNotLiveUntilLimit(t *testing.T) {
	f := newAutoFixture(t, true, true, autoStep("The items page loads", "It shows Items", pOK))
	f.app.mu.Lock()
	f.app.version = "1111111111111111111111111111111111111111"
	f.app.mu.Unlock()
	f.merge(t)
	if f.app.hit("GET /ok") != 0 {
		t.Error("R9: a probe ran before the repo was live")
	}
	if n := f.app.hit("GET /version"); n < 2 {
		t.Errorf("R8: the version address was read %d times, want it re-read", n)
	}
	text, _, _, _ := f.post(f.postsWith("Checked for you")[0])
	if !strings.Contains(text, "Couldn't confirm it's live") || !strings.Contains(text, "older version") {
		t.Errorf("R9: %s", text)
	}
}

// R8: a version that contains the merge (GitHub says ahead) is live.
func TestAutoCheckLiveWhenAhead(t *testing.T) {
	f := newAutoFixture(t, true, true, autoStep("The items page loads", "It shows Items", pOK))
	f.app.mu.Lock()
	f.app.version = "2222222222222222222222222222222222222222"
	f.app.mu.Unlock()
	f.c.auto.compare = func(context.Context, string, string, string) (string, error) { return "ahead", nil }
	f.merge(t)
	if f.app.hit("GET /ok") != 1 || f.state(t) != runlog.CheckNotNeeded {
		t.Errorf("R8: probe hits %d, state %q", f.app.hit("GET /ok"), f.state(t))
	}
}

// R3: with the setting off a factory step is an owner step, and no checker runs.
func TestAutoCheckOffIsToday(t *testing.T) {
	f := newAutoFixture(t, false, true, autoStep("Open the items page and look at the list", "It shows Items", pOK))
	f.merge(t)
	if f.app.hit("GET /version")+f.app.hit("GET /ok") != 0 {
		t.Error("R3: the checker ran with the setting off")
	}
	if len(f.postsWith("Checked for you")) != 0 || len(f.postsWith("I'll check")) != 0 {
		t.Error("R3: auto-check posts with the setting off")
	}
	ck := f.postsWith("*Check it*")
	if len(ck) != 1 || f.state(t) != runlog.CheckPending {
		t.Fatalf("R3: want today's check; posts %d, state %q", len(ck), f.state(t))
	}
	if text, _, _, _ := f.post(ck[0]); !strings.Contains(text, "Open the items page") {
		t.Errorf("R3: the factory step should show as an owner step:\n%s", text)
	}
	if _, ok, _ := f.log.AutoCheckRun("o/web", 7); ok {
		t.Error("R3: an auto-check run was saved")
	}
}

// R13: a restart after two of three results runs only the third, and posts once.
func TestAutoCheckRestartRunsOnlyTheRest(t *testing.T) {
	f := newAutoFixture(t, true, true,
		autoStep("Page one loads", "It shows Items", pOK),
		autoStep("Page two loads", "It shows Items", map[string]any{"kind": "page", "repo": "web", "path": "/ok2", "status": 200, "text": "Items"}),
		autoStep("Page three loads", "It shows Items", map[string]any{"kind": "page", "repo": "web", "path": "/ok3", "status": 200, "text": "Items"}))
	k, _, _ := f.log.Checklist("o/web", 7)
	p := planStepsFor(k.Steps, f.c.autoCtxFor(f.cfg.Apps[0].Repos))
	var checks []runlog.AutoCheck
	for i, s := range p.auto {
		b, _ := json.Marshal(s)
		checks = append(checks, runlog.AutoCheck{Idx: i, Repo: "web", Kind: "page", Step: string(b)})
	}
	at := f.c.now()
	if err := f.log.AskCheck("o/web", 7, "C1", "100.1", runlog.CheckChecking); err != nil {
		t.Fatal(err)
	}
	if err := f.log.StartAutoChecks(runlog.AutoRun{IssueRepo: "o/web", Issue: 7, Channel: "C1", ThreadTS: "100.1", MergedAt: at,
		Merges: map[string]string{"web": testMerge}, StartedAt: at}, checks); err != nil {
		t.Fatal(err)
	}
	f.log.RecordLive("o/web", 7, runlog.AutoLive{Repo: "web", Outcome: runlog.LiveYes, Reported: testMerge, At: at})
	for i := 0; i < 2; i++ {
		f.log.RecordAutoResult("o/web", 7, runlog.AutoResult{Idx: i, Outcome: "passed", Evidence: "status 200", At: at})
	}
	f.c.resumeCheckers()
	f.c.bg.Wait()
	if f.app.hit("GET /ok")+f.app.hit("GET /ok2") != 0 || f.app.hit("GET /ok3") != 1 || f.app.hit("GET /version") != 0 {
		t.Errorf("R13: hits %v", f.app.hits)
	}
	f.c.resumeCheckers() // posted: nothing runs again
	f.c.bg.Wait()
	if n := len(f.postsWith("Checked for you")); n != 1 {
		t.Errorf("R13: %d checked-for-you posts, want 1", n)
	}
}

// R20: none of the host set-up (no credentials file, no browser): a screenshot and a sign-in step come
// back as needs Phil with their reasons.
func TestAutoCheckWithoutHostSetup(t *testing.T) {
	f := newAutoFixture(t, true, true,
		autoStep("The home page looks right", "It shows the item list", map[string]any{"kind": "screenshot", "repo": "web", "path": "/ok"}),
		autoStep("The private page loads", "It shows Items", map[string]any{"kind": "page", "repo": "web", "path": "/ok2", "status": 200, "text": "Items", "signin": true}))
	f.merge(t)
	text, _, _, _ := f.post(f.postsWith("Checked for you")[0])
	for _, w := range []string{"no screenshot support", "no view-only account"} {
		if !strings.Contains(text, w) {
			t.Errorf("R20: %q missing:\n%s", w, text)
		}
	}
	if f.app.hit("GET /ok2") != 0 {
		t.Error("R6: a sign-in page was requested without an account")
	}
	if strings.Contains(text, "*Passed*") || f.state(t) != runlog.CheckPending {
		t.Errorf("R10: state %q:\n%s", f.state(t), text)
	}
}

// R16: while the factory checks, presses and "works" don't mark it; the request isn't listed as waiting.
func TestCheckingIsNotMarkable(t *testing.T) {
	f := newAutoFixture(t, true, true, autoStep("The items page loads", "It shows Items", pOK))
	if err := f.log.AskCheck("o/web", 7, "C1", "100.1", runlog.CheckChecking); err != nil {
		t.Fatal(err)
	}
	f.c.checkAction(context.Background(), actWorks, "o/web#7", "C1", "100.1")
	if s := f.state(t); s != runlog.CheckChecking {
		t.Errorf("R16: a press moved a checking request to %q", s)
	}
	if open, _ := f.log.Unchecked(); len(open) != 0 {
		t.Error("R15: a checking request is listed as waiting")
	}
	if checkNote(runlog.CheckChecking) == "" {
		t.Error("checkNote has no text for checking")
	}
}
