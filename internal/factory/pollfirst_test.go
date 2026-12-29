package factory

import (
	"fmt"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Phil-Win/software-factory/internal/claude"
)

// Acceptance tests for running the merge check before the next queued request job. Numbers (R1-R6)
// refer to the change's requirements.md. A merge check is seen as one `issue list` line in the fake
// gh log (pollClosedIssues lists an app's open issues once while a request is open).

func (e *flowEnv) lists() int {
	b, _ := os.ReadFile(e.ghLog)
	n := 0
	for _, l := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(l, "issue list") {
			n++
		}
	}
	return n
}

// pollEnv is a prioEnv whose runner records the merge-check count at the start of every Claude call.
type pollEnv struct {
	*prioEnv
	mu     sync.Mutex
	seen   []int
	ticks  chan time.Time
	gateIn bool
}

func (p *pollEnv) seenAt() []int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]int(nil), p.seen...)
}

// newPollEnv: n saved request jobs; when gated the first blocks until release. withTick installs a
// buffered merge-check tick channel (the pollTick hook) before the engine starts.
func newPollEnv(t *testing.T, n int, gated, withTick bool) *pollEnv {
	t.Helper()
	pe := &pollEnv{ticks: make(chan time.Time, 4)}
	p := &prioEnv{gate: make(chan struct{}), started: make(chan struct{})}
	pe.prioEnv = p
	var first sync.Once
	var open []openIssue
	state := savedState{}
	for k := 1; k <= n; k++ {
		open = append(open, recovered(3+k, fmt.Sprintf("%d0.1", k), fmt.Sprintf("Item %d", k), "requirements"))
		state.Jobs = append(state.Jobs, savedJob{ID: int64(k), Kind: "ba", Key: fmt.Sprintf("o/app1#%d", 3+k), Text: "Go."})
	}
	p.flowEnv = newFlow(t, open, func(o claude.Opts) (*claude.Result, error) {
		pe.mu.Lock()
		pe.seen = append(pe.seen, p.flowEnv.lists())
		pe.mu.Unlock()
		first.Do(func() {
			close(p.started)
			if gated {
				<-p.gate
			}
		})
		return quietRun(o)
	})
	if !gated {
		p.release()
	}
	if withTick {
		p.c.pollTick = pe.ticks
	}
	p.writeState(state)
	return pe
}

// checksBefore returns, for each Claude call after the first, how many merge checks ran since the
// call before it.
func (p *pollEnv) gaps() []int {
	s := p.seenAt()
	var g []int
	for i := 1; i < len(s); i++ {
		g = append(g, s[i]-s[i-1])
	}
	return g
}

func (p *pollEnv) waitCalls(n int) {
	p.t.Helper()
	p.waitFor(fmt.Sprintf("want %d runs", n), func() bool { return len(p.snapshotCalls()) >= n })
}

// R1, R6: with a long queue and a poll queued, the poll is the next thing to run after the running
// job, every time (repeated so a random select would be caught).
func TestPollRunsBeforeNextQueuedJob(t *testing.T) {
	for i := 0; i < 20; i++ {
		t.Run(fmt.Sprintf("run%d", i), func(t *testing.T) {
			p := newPollEnv(t, 12, true, false)
			p.begin()
			p.c.enqueue(job{kind: "poll"})
			p.release()
			p.waitCalls(12)
			p.quiet("after the last run", 12)
			if g := p.gaps(); g[0] != 1 {
				t.Errorf("R1/R6: %d merge checks between the first and second job, want 1 (gaps %v)", g[0], g)
			}
			total := 0
			for _, g := range p.gaps() {
				total += g
			}
			if total != 1 {
				t.Errorf("R1: %d merge checks in all, want 1", total)
			}
			var want []int
			for k := 1; k <= 12; k++ {
				want = append(want, k)
			}
			var got []string
			for _, rc := range p.snapshotCalls() {
				got = append(got, rc.issue())
			}
			var exp []string
			for _, k := range want {
				exp = append(exp, fmt.Sprintf("t-%d", 3+k))
			}
			if !reflect.DeepEqual(got, exp) {
				t.Errorf("R5: run order = %v, want %v", got, exp)
			}
		})
	}
}

// R2, R6: the timer is due while a job runs, nothing is queued: the merge check still runs before
// the next job.
func TestDueTimerRunsMergeCheckBeforeNextJob(t *testing.T) {
	for i := 0; i < 10; i++ {
		t.Run(fmt.Sprintf("run%d", i), func(t *testing.T) {
			p := newPollEnv(t, 12, true, true)
			p.begin()
			p.ticks <- time.Now()
			p.release()
			p.waitCalls(12)
			p.quiet("after the last run", 12)
			if g := p.gaps(); g[0] != 1 {
				t.Errorf("R2: %d merge checks before the second job, want 1 (gaps %v)", g[0], g)
			}
		})
	}
}

// R3: a due timer and a queued poll make one merge check, not two, and no extra one later.
func TestTimerAndQueuedPollMakeOneCheck(t *testing.T) {
	for i := 0; i < 10; i++ {
		t.Run(fmt.Sprintf("run%d", i), func(t *testing.T) {
			p := newPollEnv(t, 12, true, true)
			p.begin()
			p.c.enqueue(job{kind: "poll"})
			p.ticks <- time.Now()
			p.release()
			p.waitCalls(12)
			p.quiet("after the last run", 12)
			g := p.gaps()
			if g[0] != 1 {
				t.Errorf("R3: %d merge checks before the second job, want exactly 1 (gaps %v)", g[0], g)
			}
			if total := p.lists() - p.seenAt()[0]; total != 1 {
				t.Errorf("R3: %d merge checks in all, want 1", total)
			}
		})
	}
}

// R4: a merge check never starts in the middle of a job: while the first job is held, a queued poll
// and a due tick wait.
func TestMergeCheckWaitsForRunningJob(t *testing.T) {
	p := newPollEnv(t, 3, true, true)
	p.begin()
	base := p.lists()
	p.c.enqueue(job{kind: "poll"})
	p.ticks <- time.Now()
	time.Sleep(300 * time.Millisecond)
	if n := p.lists(); n != base {
		t.Fatalf("R4: %d merge check(s) ran during a running job", n-base)
	}
	p.release()
	p.waitCalls(3)
}

// R5: after the merge check the queue keeps `next` and priority order.
func TestQueueOrderKeptAfterMergeCheck(t *testing.T) {
	p := newPollEnv(t, 12, true, false)
	p.begin()
	p.req(7)
	p.req(9)
	p.say(7, "next")
	p.waitPost("next", inThread("70.1", "Moved up"))
	p.say(9, "high priority")
	p.waitPost("high", inThread("90.1", "high"))
	p.c.enqueue(job{kind: "poll"})
	p.order(1, 7, 9, 2, 3, 4, 5, 6, 8, 10, 11, 12)
	if g := p.gaps(); g[0] != 1 {
		t.Errorf("R1: %d merge checks before the second job, want 1 (gaps %v)", g[0], g)
	}
}

// R5: during a usage-limit pause a queued poll and a due timer still run merge checks, request jobs
// stay held, and they run after the resume.
func TestMergeCheckRunsWhilePaused(t *testing.T) {
	var limitAt time.Time
	var once sync.Once
	var pe pollEnv
	pe.ticks = make(chan time.Time, 4)
	open := []openIssue{}
	state := savedState{}
	for k := 1; k <= 4; k++ {
		open = append(open, recovered(3+k, fmt.Sprintf("%d0.1", k), fmt.Sprintf("Item %d", k), "requirements"))
		state.Jobs = append(state.Jobs, savedJob{ID: int64(k), Kind: "ba", Key: fmt.Sprintf("o/app1#%d", 3+k), Text: "Go."})
	}
	e := newFlow(t, open, func(o claude.Opts) (*claude.Result, error) {
		hit := false
		once.Do(func() { hit = true })
		if hit {
			return limitRun("Claude AI usage limit reached|" + itoa(limitAt.Unix()))
		}
		return quietRun(o)
	})
	clk := e.clk
	limitAt = clk.now().Add(2 * time.Hour)
	e.c.pollTick = pe.ticks
	e.writeState(state)
	e.start()
	e.waitPost("pause", pausePost("10.1"))
	clk.waitTimers(t, 1)
	base := e.lists()
	e.c.enqueue(job{kind: "poll"})
	e.waitFor("queued poll ran while paused", func() bool { return e.lists() > base })
	base = e.lists()
	pe.ticks <- time.Now()
	e.waitFor("due timer ran a merge check while paused", func() bool { return e.lists() > base })
	if n := len(e.snapshotCalls()); n != 1 {
		t.Fatalf("R5: %d runs during the pause, want 1", n)
	}
	clk.set(limitAt.Add(2 * time.Minute))
	clk.fire()
	e.waitFor("all ran", func() bool { return len(e.snapshotCalls()) >= 5 })
}

// pollsFirst on its own: {queued polls} x {tick due} -> merge checks run (R1, R2, R3).
func TestPollsFirstTable(t *testing.T) {
	for _, tc := range []struct {
		polls int
		tick  bool
		want  int
	}{
		{0, false, 0}, {1, false, 1}, {2, false, 2}, {0, true, 1}, {1, true, 1}, {2, true, 2},
	} {
		t.Run(fmt.Sprintf("polls%d_tick%v", tc.polls, tc.tick), func(t *testing.T) {
			e := newFlow(t, nil, quietRun)
			e.c.add(&Request{App: &e.cfg.Apps[0], Issue: 5, Channel: "C1", ThreadTS: "1.1", Stage: "requirements"})
			tick := make(chan time.Time, 1)
			if tc.tick {
				tick <- time.Now()
			}
			for i := 0; i < tc.polls; i++ {
				e.c.enqueue(job{kind: "poll"})
			}
			e.c.pollsFirst(e.ctx, tick)
			if got := e.lists(); got != tc.want {
				t.Errorf("merge checks = %d, want %d", got, tc.want)
			}
			if len(tick) != 0 {
				t.Errorf("a due tick was left pending")
			}
			if len(e.c.jobs) != 0 {
				t.Errorf("%d polls left queued", len(e.c.jobs))
			}
		})
	}
}
