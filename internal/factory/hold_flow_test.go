package factory

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Phil-Win/software-factory/internal/claude"
	"github.com/Phil-Win/software-factory/internal/provider"
	"github.com/Phil-Win/software-factory/internal/slackbot"
)

// The hold: a provider that can't answer (sign-in, plan, outage) keeps the work in its place, says so
// once, retries by itself and carries on when it answers. All synthetic: stand-in providers, a fake
// clock and a fake Slack.

func holdFail(kind provider.Kind) error {
	return &provider.HoldError{Provider: "alpha", Display: "Alpha", Kind: kind, Err: errors.New("provider said no")}
}

func (e *flowEnv) state() savedState {
	e.t.Helper()
	var st savedState
	b, err := os.ReadFile(e.c.stateFile())
	if os.IsNotExist(err) {
		return st // not saved yet: the coordinator saves on start and on every change
	}
	if err != nil {
		e.t.Fatal(err)
	}
	if err := json.Unmarshal(b, &st); err != nil {
		e.t.Fatal(err)
	}
	return st
}

func (e *flowEnv) waitUntil(desc string, ok func() bool) {
	e.t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		if ok() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	e.t.Fatalf("timed out: %s\n%s", desc, e.dump())
}

// order is the queued jobs' request keys in run order, from the saved state.
func (e *flowEnv) order() []string {
	st := e.state()
	key := map[int64]string{}
	for _, j := range st.Jobs {
		key[j.ID] = j.Key
	}
	var out []string
	for _, id := range st.Order {
		out = append(out, key[id])
	}
	return out
}

// place is what must not change during a hold: the queue's ids, order, `next` marks and notes.
func (e *flowEnv) place() string {
	st := e.state()
	b, _ := json.Marshal(struct {
		Order    []int64
		Jobs     []savedJob
		Notes    map[string][]string
		Requests map[string]savedRequest
	}{st.Order, st.Jobs, st.Notes, st.Requests})
	return string(b)
}

func heldPost(m slackbot.Message) bool {
	return m.Channel == "CLOG" && strings.Contains(m.Text, "Held:")
}

func resumedPost(m slackbot.Message) bool {
	return m.Channel == "CLOG" && strings.Contains(m.Text, "Resumed:")
}

func threadFailure(m slackbot.Message) bool {
	l := strings.ToLower(m.Text)
	return m.Channel == "C1" && (strings.Contains(l, "failed") || strings.Contains(l, "`retry`") || strings.Contains(l, "reply retry"))
}

// holdRig is a flow whose only provider, "alpha", fails with a hold of the kind set until told to answer.
type holdRig struct {
	*flowEnv
	a       *standin
	failing atomic.Bool
	kind    atomic.Value // provider.Kind
	gate    chan struct{}
}

// newHoldRig starts a flow with n requests (threads 100.1 ... 100.n, issues 7 ...). The first turn waits
// until all n jobs are queued, so the hold starts with n jobs held. It returns once the hold post is made.
func newHoldRig(t *testing.T, n int, kind provider.Kind) *holdRig {
	t.Helper()
	r := &holdRig{gate: make(chan struct{})}
	r.failing.Store(true)
	r.kind.Store(kind)
	r.a = newStandin("alpha", nil)
	good := r.a.happyScript(false)
	r.a.script = func(tu provider.Turn, n int) (*provider.Result, error) {
		if n == 1 {
			<-r.gate
		}
		if r.failing.Load() {
			return nil, holdFail(r.kind.Load().(provider.Kind))
		}
		return good(tu, n)
	}
	r.flowEnv = standinFlow(t, allRolesList("alpha"), r.a)
	r.start()
	for i := 1; i <= n; i++ {
		r.c.NewRequest("C1", "U1", fmt.Sprintf("100.%d", i), fmt.Sprintf("Add export number %d", i))
		i := i
		r.waitUntil("request queued", func() bool { return len(r.state().Jobs) >= i })
	}
	return r
}

// release lets the first turn answer and waits for the hold post.
func (r *holdRig) release() {
	close(r.gate)
	r.waitPost("hold post", heldPost)
	r.waitUntil("hold saved", func() bool { return len(r.state().Holds) == 1 })
}

// retry waits for the n-th timer, checks it is for want, moves the clock there, fires it, and waits
// for the held provider to be asked once more (turn number turns).
func (r *holdRig) retry(n int, want time.Duration, turns int) {
	r.t.Helper()
	if d := r.clk.waitTimers(r.t, n); d != want {
		r.t.Fatalf("retry timer #%d is for %s, want %s", n, d, want)
	}
	r.clk.set(r.clk.now().Add(want))
	r.clk.fire()
	r.waitUntil(fmt.Sprintf("turn %d to the held provider", turns), func() bool { return len(r.a.seen()) >= turns })
}

func (r *holdRig) noneBlockedOrFailed(threads ...string) {
	r.t.Helper()
	for _, th := range threads {
		if st := r.stage(th); st == "blocked" {
			r.t.Errorf("request %s is blocked", th)
		}
	}
	if n := r.count(threadFailure); n != 0 {
		r.t.Errorf("%d failure post(s) in a thread:\n%s", n, r.dump())
	}
	if logged, _ := os.ReadFile(r.ghLog); strings.Contains(string(logged), "--add-label factory:blocked") {
		r.t.Errorf("a request was labelled blocked:\n%s", logged)
	}
}

// R4: the sole provider fails with a sign-in, plan or outage error: the job goes back into the queue
// with its id, its `next` mark and notes; the request isn't blocked; no failure in the thread.
func TestHoldKeepsJobInPlace(t *testing.T) {
	for _, kind := range []provider.Kind{provider.SignIn, provider.PlanEnded, provider.Outage} {
		t.Run(string(kind), func(t *testing.T) {
			r := newHoldRig(t, 2, kind)
			r.c.Reply("C1", "100.2", "U1", "100.20", "next")
			r.waitUntil("next mark saved", func() bool { return r.state().Requests["o/app1#8"].Next != 0 })
			r.release()
			// A reply during the hold is a note for the held job (before the hold, in requirements, a reply is
			// an answer and queues its own analyst job, as it always has).
			r.c.Reply("C1", "100.1", "U1", "100.10", "use the sold date")
			r.waitUntil("note saved", func() bool { return len(r.state().Notes["o/app1#7"]) == 1 })
			if len(r.a.seen()) != 1 {
				t.Fatalf("turns before any retry: %d", len(r.a.seen()))
			}
			st := r.state()
			if len(st.Jobs) != 2 || len(st.Order) != 2 {
				t.Fatalf("jobs after the hold: %+v", st)
			}
			if st.Requests["o/app1#8"].Next == 0 {
				t.Errorf("the `next` mark was lost: %+v", st.Requests)
			}
			if got := r.order(); got[0] != "o/app1#8" || got[1] != "o/app1#7" {
				t.Errorf("order after the hold: %v, want #8 (next) first", got)
			}
			if st.Jobs[0].ID == st.Jobs[1].ID || st.Notes["o/app1#7"][0] != "use the sold date" {
				t.Errorf("jobs or notes after the hold: %+v", st)
			}
			if st.Holds[0].Provider != "alpha" || st.Holds[0].Kind != kind || st.HeldUntil.IsZero() {
				t.Errorf("saved hold: %+v until %v", st.Holds, st.HeldUntil)
			}
			r.noneBlockedOrFailed("100.1", "100.2")
			if r.count(pausePost("100.1")) != 0 {
				t.Error("a hold was treated as a usage limit")
			}
		})
	}
}

// R4: the same with Claude as the only provider, from its own wording.
func TestClaudeHoldTextsHoldTheJob(t *testing.T) {
	for name, text := range map[string]string{
		"sign-in": "Please run /login",
		"plan":    "Your subscription has ended",
		"outage":  `API Error: 529 {"type":"error","error":{"type":"overloaded_error"}}`,
	} {
		t.Run(name, func(t *testing.T) {
			e := newFlow(t, nil, func(o claude.Opts) (*claude.Result, error) {
				return &claude.Result{Subtype: "success", IsError: true, Result: text, Started: time.Now(), Ended: time.Now()},
					fmt.Errorf("claude run ended with an error (subtype success): %s", text)
			})
			e.start()
			e.c.NewRequest("C1", "U1", "100.1", "Add an export")
			e.waitPost("hold post", heldPost)
			if st := e.stage("100.1"); st == "blocked" {
				t.Fatal("blocked")
			}
			if n := e.count(threadFailure); n != 0 {
				t.Fatalf("failure post in the thread:\n%s", e.dump())
			}
			if st := e.state(); len(st.Jobs) != 1 || st.Jobs[0].Kind != "ba" || len(st.Order) != 1 {
				t.Fatalf("the job isn't queued: %+v", st)
			}
		})
	}
}

// R4: a second provider listed for the role takes the turn; nothing is held.
func TestHoldMovesTurnToListedProvider(t *testing.T) {
	for _, kind := range []provider.Kind{provider.SignIn, provider.PlanEnded, provider.Outage} {
		t.Run(string(kind), func(t *testing.T) {
			a, b := newStandin("alpha", nil), newStandin("beta", nil)
			a.script = func(provider.Turn, int) (*provider.Result, error) { return nil, holdFail(kind) }
			b.script = b.happyScript(false)
			e := standinFlow(t, allRolesList("alpha", "beta"), a, b)
			e.toPR()
			if n := len(a.seen()); n != 1 {
				t.Errorf("alpha was asked %d times, want once (then held)", n)
			}
			if len(b.bySchema(schemaBA)) == 0 || len(b.bySchema(schemaEngineer)) == 0 {
				t.Error("beta didn't take the turns")
			}
			if st := e.state(); len(st.Jobs) != 0 {
				t.Errorf("jobs left: %+v", st.Jobs)
			}
			if n := e.count(threadFailure); n != 0 {
				t.Errorf("failure post:\n%s", e.dump())
			}
		})
	}
}

// R5, R6, R8, "done when": 60 minutes of refused sign-ins with three jobs for different requests: retries at
// 10 and 30 minutes, the queue is what it was, nothing is blocked, and exactly one log post.
func TestHoldForAnHourChangesNothing(t *testing.T) {
	r := newHoldRig(t, 3, provider.SignIn)
	r.c.Reply("C1", "100.3", "U1", "100.30", "next")
	r.waitUntil("next mark", func() bool { return r.state().Requests["o/app1#9"].Next != 0 })
	r.release()
	r.c.Reply("C1", "100.2", "U1", "100.20", "keep the header row") // during the hold: a note
	r.waitUntil("note saved", func() bool { return len(r.state().Notes["o/app1#8"]) == 1 })
	before, order := r.place(), r.order()
	if len(order) != 3 || order[0] != "o/app1#9" {
		t.Fatalf("order: %v", order)
	}
	start := r.clk.now()
	r.retry(1, 10*time.Minute, 2)
	r.waitUntil("the held job is back", func() bool { return len(r.state().Jobs) == 3 && r.state().Holds[0].Attempts == 1 })
	r.retry(2, 20*time.Minute, 3)
	r.waitUntil("second retry saved", func() bool { return r.state().Holds[0].Attempts == 2 })
	r.clk.set(start.Add(60 * time.Minute))
	if n := len(r.a.seen()); n != 3 {
		t.Fatalf("%d turns in the hour, want 3 (the first and the retries at 10 and 30 minutes)", n)
	}
	if after := r.place(); after != before {
		t.Fatalf("the queue changed:\n before %s\n after  %s", before, after)
	}
	r.noneBlockedOrFailed("100.1", "100.2", "100.3")
	if n := r.count(heldPost); n != 1 {
		t.Fatalf("%d hold posts, want exactly one:\n%s", n, r.dump())
	}
	if n := r.count(func(m slackbot.Message) bool { return m.Channel == "CLOG" }); n != 1 {
		t.Fatalf("%d log posts, want exactly one:\n%s", n, r.dump())
	}
}

// R6: the post names the provider, the kind, the job count and what Phil does; five more failed retries
// of the same kind post nothing; a kind change posts once more.
func TestHoldPostsOnceAndOnKindChange(t *testing.T) {
	r := newHoldRig(t, 3, provider.SignIn)
	r.release()
	post := r.waitPost("hold post", heldPost)
	for _, want := range []string{"Alpha", "sign-in", "3 jobs"} {
		if !strings.Contains(post.Text, want) {
			t.Errorf("hold post lacks %q: %s", want, post.Text)
		}
	}
	if !strings.Contains(strings.ToLower(post.Text), "by hand") {
		t.Errorf("hold post doesn't say what to do: %s", post.Text)
	}
	d := 10 * time.Minute
	for i := 1; i <= 5; i++ {
		r.retry(i, d, i+1)
		r.waitUntil("retry saved", func() bool { return r.state().Holds[0].Attempts == i })
		d *= 2
	}
	if n := r.count(heldPost); n != 1 {
		t.Fatalf("%d hold posts after five failed retries, want 1:\n%s", n, r.dump())
	}
	r.kind.Store(provider.Outage)
	r.retry(6, d, 7)
	r.waitPost("post for the new kind", func(m slackbot.Message) bool { return heldPost(m) && strings.Contains(m.Text, "outage") })
	if n := r.count(heldPost); n != 2 {
		t.Fatalf("%d hold posts after the kind changed, want 2:\n%s", n, r.dump())
	}
}

// R8, R6: retries are 10, 20, 40, 80, 160, 320 minutes apart, then every 360. After a success the
// next hold starts at 10 minutes and posts again.
func TestHoldRetryIntervals(t *testing.T) {
	r := newHoldRig(t, 1, provider.SignIn)
	r.release()
	want := []time.Duration{10, 20, 40, 80, 160, 320, 360, 360}
	for i, w := range want {
		r.retry(i+1, w*time.Minute, i+2)
		i := i
		r.waitUntil("retry saved", func() bool { return r.state().Holds[0].Attempts == i+1 })
	}
	r.failing.Store(false)
	r.retry(len(want)+1, 360*time.Minute, len(want)+2)
	r.waitPost("resumed", resumedPost)
	r.waitUntil("hold cleared", func() bool { return len(r.state().Holds) == 0 })
	r.failing.Store(true)
	r.c.NewRequest("C1", "U1", "100.2", "Add another export")
	r.waitUntil("second hold post", func() bool { return r.count(heldPost) == 2 })
	timers := r.clk.timerCount()
	if d := r.clk.waitTimers(r.t, timers); d != 10*time.Minute {
		t.Fatalf("a new hold retries after %s, want 10 minutes (the interval resets)", d)
	}
}

// R9: the provider answers at the retry: one "Resumed" post, the jobs run in their saved order with
// Phil's note, and nobody replies `retry`.
func TestHoldResumesInSavedOrder(t *testing.T) {
	r := newHoldRig(t, 3, provider.SignIn)
	r.c.Reply("C1", "100.3", "U1", "100.30", "next")
	r.waitUntil("next mark", func() bool { return r.state().Requests["o/app1#9"].Next != 0 })
	r.release()
	// R5: a reply during the hold stays attached to its request.
	r.c.Reply("C1", "100.2", "U1", "100.20", "Use the sold date")
	r.waitUntil("note saved", func() bool { return len(r.state().Notes["o/app1#8"]) == 1 })
	want := r.order()
	r.failing.Store(false)
	r.retry(1, 10*time.Minute, 2)
	for _, th := range []string{"100.1", "100.2", "100.3"} {
		r.waitPost("requirements for "+th, inThread(th, "Requirements ready"))
	}
	if n := r.count(resumedPost); n != 1 {
		t.Fatalf("%d resumed posts, want 1:\n%s", n, r.dump())
	}
	var got []string
	for _, tu := range r.a.seen()[1:] {
		got = append(got, "o/app1#"+strings.TrimPrefix(lastElem(tu.Dir), "t-"))
	}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("run order after the hold: %v, want the saved order %v", got, want)
	}
	if st := r.state(); len(st.Holds) != 0 || len(st.Jobs) != 0 || !st.HeldUntil.IsZero() {
		t.Errorf("state after resuming: %+v", st)
	}
	for _, tu := range r.a.seen()[1:] {
		if strings.HasSuffix(tu.Dir, "t-8") && !strings.Contains(tu.Prompt, "Use the sold date") {
			t.Errorf("Phil's note didn't reach the run:\n%s", tu.Prompt)
		}
	}
	if n := r.count(inLog("Held:")); n != 1 {
		t.Errorf("hold posts: %d", n)
	}
}

func lastElem(p string) string {
	if i := strings.LastIndex(p, "/"); i >= 0 {
		return p[i+1:]
	}
	return p
}

// R5: while held, nothing is sent until the retry; the hold and the queue are saved and come back after a
// restart (the new process starts with no hold in memory).
func TestHoldSurvivesRestart(t *testing.T) {
	r := newHoldRig(t, 3, provider.PlanEnded)
	r.release()
	before, order := r.place(), r.order()
	turns := len(r.a.seen())
	st := r.state()
	if len(st.Holds) != 1 || st.Holds[0].Kind != provider.PlanEnded || st.HeldUntil.IsZero() {
		t.Fatalf("saved hold: %+v", st)
	}
	timers := r.clk.timerCount()
	r.c.prov.clearHold("alpha") // a new process knows nothing but the saved file
	r.restart([]openIssue{recovered(7, "100.1", "Add export number 1", "requirements"), recovered(8, "100.2", "Add export number 2", "requirements"),
		recovered(9, "100.3", "Add export number 3", "requirements")})
	r.clk.waitTimers(t, timers+1) // the restored hold sets its retry timer
	if got := r.c.prov.heldUntil("alpha", r.clk.now()); got.IsZero() {
		t.Fatal("the hold wasn't restored")
	}
	time.Sleep(200 * time.Millisecond)
	if n := len(r.a.seen()); n != turns {
		t.Fatalf("%d turn(s) sent to the held provider after the restart", n-turns)
	}
	if got := r.order(); strings.Join(got, ",") != strings.Join(order, ",") {
		t.Fatalf("order after the restart: %v, want %v", got, order)
	}
	if after := r.state(); len(after.Jobs) != len(st.Jobs) {
		t.Fatalf("jobs after the restart: %d, want %d (before: %s)", len(after.Jobs), len(st.Jobs), before)
	}
}

// R5: an old saved file, with no hold fields, loads as no hold.
func TestOldStateLoadsWithoutHold(t *testing.T) {
	e := newFlow(t, []openIssue{recovered(4, "40.1", "Add widgets", "build")}, quietRun)
	e.writeState(savedState{Jobs: []savedJob{{ID: 3, Kind: "build", Key: "o/app1#4"}}})
	var raw map[string]any
	b, _ := os.ReadFile(e.c.stateFile())
	json.Unmarshal(b, &raw)
	if _, ok := raw["holds"]; ok {
		t.Fatalf("an empty hold list should be left out of the file: %s", b)
	}
	e.start()
	e.waitReq("40.1")
	if h := e.c.prov.holds(); len(h) != 0 {
		t.Fatalf("holds: %+v", h)
	}
}

// R7: the daily report has a line per held provider and says "held: <kind>" for held jobs; without a
// hold it has neither; the queue view says the same.
func TestHoldInReportAndQueue(t *testing.T) {
	r := newHoldRig(t, 3, provider.SignIn)
	r.release()
	rep := r.c.statusReport(r.ctx, 1)
	for _, want := range []string{"Held", "Alpha", "sign-in expired or refused", "3 jobs", "next try", "held: " + string(provider.SignIn)} {
		if !strings.Contains(rep, want) {
			t.Errorf("report lacks %q:\n%s", want, rep)
		}
	}
	if strings.Contains(rep, "queued") {
		t.Errorf("held jobs should not read \"queued\":\n%s", rep)
	}
	r.c.NewRequest("C1", "U1", "100.50", "queue")
	q := r.waitPost("queue view", inThread("100.50", "Queue"))
	if !strings.Contains(q.Text, "held") || !strings.Contains(q.Text, string(provider.SignIn)) {
		t.Errorf("queue view doesn't show the hold:\n%s", q.Text)
	}
}

// R7: after the hold clears, the report has no hold wording.
func TestReportHasNoHoldWhenClear(t *testing.T) {
	r := newHoldRig(t, 1, provider.Outage)
	r.release()
	r.failing.Store(false)
	r.retry(1, 10*time.Minute, 2)
	r.waitPost("resumed", resumedPost)
	r.waitUntil("cleared", func() bool { return len(r.state().Holds) == 0 })
	if rep := r.c.statusReport(r.ctx, 1); strings.Contains(rep, "Held") || strings.Contains(rep, "held:") {
		t.Errorf("report still mentions a hold:\n%s", rep)
	}
}

// R9, R3: a usage limit from a held provider clears the hold and pauses as today.
func TestLimitAfterHoldClearsHold(t *testing.T) {
	r := newHoldRig(t, 1, provider.SignIn)
	r.release()
	resume := r.clk.now().Add(3 * time.Hour)
	r.a.script = limitFor("alpha", resume)
	r.retry(1, 10*time.Minute, 2)
	r.waitPost("pause", pausePost("100.1"))
	r.waitUntil("hold cleared", func() bool { return len(r.state().Holds) == 0 })
	if r.count(threadFailure) != 0 {
		t.Errorf("failure post:\n%s", r.dump())
	}
}

// R11: a resume refused because the session isn't there restarts once with a fresh session from the
// saved files, for the engineer, the analyst and the tester; the saved session is the new one.
func TestMissingSessionRestartsFresh(t *testing.T) {
	for _, role := range []string{RoleEngineer, RoleBA, RoleTester} {
		t.Run(role, func(t *testing.T) {
			s := newStandin("alpha", nil)
			s.script = func(tu provider.Turn, _ int) (*provider.Result, error) {
				if tu.Resume != "" {
					return nil, &provider.SessionMissingError{Provider: "alpha", Err: errors.New("No conversation found with session ID: old-session")}
				}
				return s.answer(map[string]string{}, false), nil
			}
			e := standinFlow(t, allRolesList("alpha"), s)
			r := &Request{App: &e.cfg.Apps[0], Issue: 7, IssueURL: "https://github.com/o/app1/issues/7", Date: "2026-12-27", Slug: "x", Channel: "C1", ThreadTS: "1.1"}
			if err := e.rl.SetSessionWith("o/app1", 7, role, "old-session", "alpha"); err != nil {
				t.Fatal(err)
			}
			var out map[string]any
			if err := e.c.invoke(e.ctx, r, role, "step", "DO THE WORK", "{}", &out); err != nil {
				t.Fatalf("a missing session must not fail the step: %v", err)
			}
			seen := s.seen()
			if len(seen) != 2 || seen[0].Resume != "old-session" || seen[1].Resume != "" {
				t.Fatalf("turns: %+v", seen)
			}
			if !strings.Contains(seen[1].Prompt, "DO THE WORK") {
				t.Errorf("the fresh run lost the prompt:\n%s", seen[1].Prompt)
			}
			if role == RoleEngineer && !strings.HasPrefix(seen[1].Prompt, "You're continuing work on") {
				t.Errorf("the engineer should get the hand-off text:\n%s", seen[1].Prompt)
			}
			if id, prov := e.rl.SessionWith("o/app1", 7, role); id == "" || id == "old-session" || prov != "alpha" {
				t.Errorf("saved session: %q by %q, want the new one", id, prov)
			}
			if e.c.prov.heldUntil("alpha", e.clk.now()) != (time.Time{}) {
				t.Error("a failure to resume is not a hold")
			}
		})
	}
}

// R11: when the fresh run fails with a sign-in error, the hold handling applies to it.
func TestMissingSessionThenSignInHolds(t *testing.T) {
	for _, role := range []string{RoleEngineer, RoleBA, RoleTester} {
		t.Run(role, func(t *testing.T) {
			s := newStandin("alpha", func(tu provider.Turn, _ int) (*provider.Result, error) {
				if tu.Resume != "" {
					return nil, &provider.SessionMissingError{Provider: "alpha", Err: errors.New("No conversation found")}
				}
				return nil, holdFail(provider.SignIn)
			})
			e := standinFlow(t, allRolesList("alpha"), s)
			r := &Request{App: &e.cfg.Apps[0], Issue: 7, IssueURL: "https://github.com/o/app1/issues/7", Date: "2026-12-27", Slug: "x", Channel: "C1", ThreadTS: "1.1"}
			e.rl.SetSessionWith("o/app1", 7, role, "old-session", "alpha")
			var out map[string]any
			err := e.c.invoke(e.ctx, r, role, "step", "p", "{}", &out)
			var he *HoldError
			if !errors.As(err, &he) || he.Kind != provider.SignIn {
				t.Fatalf("want the hold, got %v", err)
			}
			if e.c.prov.heldUntil("alpha", e.clk.now()).IsZero() {
				t.Error("the provider should be held")
			}
		})
	}
}

// R12, R16: a token in the environment never reaches a log post, a thread post, the run log or the
// state file; the held run is logged as an error with no cost.
func TestHoldNeverLeaksTheToken(t *testing.T) {
	const token = "tok-FIXTURE-abcdef0123456789"
	t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", token)
	text := "Please run /login (OAuth token has expired: " + token + ")"
	e := newFlow(t, nil, func(o claude.Opts) (*claude.Result, error) {
		return &claude.Result{Subtype: "success", IsError: true, Result: text, Started: time.Now(), Ended: time.Now()},
			errors.New("claude run ended with an error (subtype success): " + text)
	})
	e.start()
	e.c.NewRequest("C1", "U1", "100.1", "Add an export")
	e.waitPost("hold post", heldPost)
	if strings.Contains(e.dump(), token) {
		t.Errorf("a post holds the token:\n%s", e.dump())
	}
	if n := e.count1(`SELECT COUNT(*) FROM runs WHERE error LIKE '%' || ? || '%'`, token); n != 0 {
		t.Errorf("%d run log rows hold the token", n)
	}
	if b, _ := os.ReadFile(e.c.stateFile()); strings.Contains(string(b), token) {
		t.Error("the state file holds the token")
	}
	if n := e.count1(`SELECT COUNT(*) FROM runs WHERE is_error=1`); n < 1 {
		t.Error("the held run isn't in the run log as an error")
	}
	if n := e.count1(`SELECT COUNT(*) FROM runs WHERE COALESCE(cost_usd,0) > 0`); n != 0 {
		t.Errorf("%d held run(s) have a cost", n)
	}
}

// R2, R15: with the default settings a normal request runs as before: successful runs that mention a
// limit or /login are used, nothing is held, no timer is set and no hold or resume line is posted.
func TestNoHoldForSuccessfulRunsMentioningFailures(t *testing.T) {
	e := newFlow(t, nil, func(o claude.Opts) (*claude.Result, error) {
		switch o.Schema {
		case schemaBA:
			r := result(RoleBA, baOut{Status: "ready", Message: "- w", Title: "Export", Requirements: "# E\n\nR1. A file.", Kind: "feature", EstimateHours: 2})
			r.Result = "Done. Earlier an attempt said usage limit reached and please run /login; API Error: 500 api_error."
			return r, nil
		case schemaTester:
			return result(RoleTester, testerOut{Status: "ready", Summary: "t", Commands: []TestCommand{{Repo: "app1", Command: "test -f feature.txt"}}}), nil
		case schemaEngineer:
			if strings.Contains(o.Prompt, "Now build it") {
				writeNothingToDo(o)
				writeFeature(o.Dir)
			}
			return result(RoleEngineer, engOut{Status: "ready", Summary: "did it"}), nil
		case schemaBACheck:
			return result(RoleBA, baCheckOut{Status: "pass", Notes: "R1 met", EstimateHours: 3}), nil
		}
		return nil, errors.New("unexpected")
	})
	e.toPR()
	if n := e.count(heldPost) + e.count(resumedPost) + e.count(pausePost("100.1")) + e.count(logPausePost); n != 0 {
		t.Fatalf("hold or pause posts in a normal run:\n%s", e.dump())
	}
	if e.clk.timerCount() != 0 {
		t.Errorf("%d timer(s) set in a normal run", e.clk.timerCount())
	}
	if n := e.count1(`SELECT COUNT(*) FROM runs WHERE is_error=1`); n != 0 {
		t.Errorf("%d failed runs logged", n)
	}
	if n := e.count1(`SELECT COUNT(*) FROM events WHERE kind IN ('held','usage-limit','resume')`); n != 0 {
		t.Errorf("%d hold/limit events in a normal run", n)
	}
	if st := e.state(); len(st.Holds) != 0 || !st.HeldUntil.IsZero() {
		t.Errorf("state: %+v", st)
	}
}

// R2: unknown failure text still blocks and asks for `retry`, and holds nothing.
func TestUnknownFailureStillBlocksNotHolds(t *testing.T) {
	e := newFlow(t, nil, func(o claude.Opts) (*claude.Result, error) {
		return &claude.Result{Result: "something odd", IsError: true, Started: time.Now(), Ended: time.Now()},
			errors.New("claude run ended with an error (subtype success): something odd")
	})
	e.start()
	e.c.NewRequest("C1", "U1", "100.1", "Add an export")
	e.waitPost("warning", inThread("100.1", ":warning: The ba step failed"))
	if st := e.stage("100.1"); st != "blocked" {
		t.Fatalf("stage: %s", st)
	}
	if e.count(heldPost) != 0 || len(e.c.prov.holds()) != 0 || e.clk.timerCount() != 0 {
		t.Fatalf("unknown wording was held:\n%s", e.dump())
	}
}

// R10: a request already blocked is left alone by a hold starting and clearing.
func TestHoldLeavesBlockedRequestsAlone(t *testing.T) {
	open := []openIssue{recovered(4, "40.1", "Old blocked change", "blocked")}
	r := &holdRig{gate: make(chan struct{})}
	r.failing.Store(true)
	r.kind.Store(provider.SignIn)
	r.a = newStandin("alpha", func(provider.Turn, int) (*provider.Result, error) { return nil, holdFail(provider.SignIn) })
	r.flowEnv = newFlowP(t, open, func(e *flowEnv) *Providers { return withLists(t, e.cfg, allRolesList("alpha"), r.a) })
	r.start()
	r.c.NewRequest("C1", "U1", "100.1", "Add an export")
	r.waitPost("hold post", heldPost)
	if st := r.stage("40.1"); st != "blocked" {
		t.Fatalf("the blocked request changed to %s", st)
	}
	if n := len(r.state().Jobs); n != 1 {
		t.Fatalf("jobs: %d, want only the new request's", n)
	}
}
