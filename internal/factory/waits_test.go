package factory

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Phil-Win/software-factory/internal/claude"
	"github.com/Phil-Win/software-factory/internal/runlog"
	"github.com/Phil-Win/software-factory/internal/slackbot"
)

func ask(o claude.Opts) (*claude.Result, error) { return result(RoleBA, questions(o)), nil }

// dep records a request the factory already knows, open.
func (e *flowEnv) dep(n int, title string) {
	e.t.Helper()
	if err := e.rl.AddRequest("t", "o/app1", n, fmt.Sprintf("https://github.com/o/app1/issues/%d", n), title, time.Now()); err != nil {
		e.t.Fatal(err)
	}
}

func (e *flowEnv) merge(n int) {
	e.t.Helper()
	if err := e.rl.Merged("o/app1", n, time.Now()); err != nil {
		e.t.Fatal(err)
	}
	e.c.enqueue(job{kind: "poll"})
}

func (e *flowEnv) quiet(desc string, calls int) {
	e.t.Helper()
	time.Sleep(250 * time.Millisecond)
	if n := len(e.snapshotCalls()); n != calls {
		e.t.Fatalf("%s: %d role run(s), want %d\n%s", desc, n, calls, e.dump())
	}
}

func (e *flowEnv) waitFor(desc string, ok func() bool) {
	e.t.Helper()
	for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if ok() {
			return
		}
	}
	e.t.Fatalf("%s\n%s", desc, e.dump())
}

// A request with an After line opens, runs nothing until every one has merged (through a restart),
// keeps what Phil says meanwhile, then starts by itself.
func TestWaitingRequestStartsWhenMerged(t *testing.T) {
	e := newFlow(t, nil, ask)
	e.dep(3, "Prices")
	e.dep(4, "Bins")
	e.start()
	text := "Add an export\nAfter: #3, #4\n\nCSV please."
	e.c.NewRequest("C1", "U1", "100.1", text)
	p := e.waitPost("opened", inThread("100.1", "It waits for"))
	if !strings.Contains(p.Text, "issues/3|#3> Prices") || !strings.Contains(p.Text, "issues/4|#4> Bins") {
		t.Errorf("opened post: %s", p.Text)
	}
	e.c.Reply("C1", "100.1", "U1", "100.2", "Use the sold date")
	e.merge(3)
	e.quiet("one of two merged", 0)
	if s := e.c.statusReport(e.ctx, 1); !strings.Contains(s, "*Waiting for other requests (1)*") || !strings.Contains(s, "(Test): after #4 ") ||
		!strings.Contains(s, "*Waiting on you (0)*") {
		t.Errorf("status:\n%s", s)
	}

	e.restart([]openIssue{recovered(7, "100.1", text, "requirements")})
	r := e.waitReq("100.1")
	e.waitFor("wait not restored", func() bool { return e.c.waitOf(r) != nil })
	e.quiet("after the restart", 0)
	e.merge(4)
	e.waitPost("started", inThread("100.1", "This request starts now"))
	e.waitPost("read", inThread("100.1", "Which page?"))
	got := e.snapshotCalls()
	if len(got) != 1 || !strings.Contains(got[0].prompt, "CSV please.") || !strings.Contains(got[0].prompt, "Use the sold date") {
		t.Errorf("runs: %+v", got)
	}
	e.c.enqueue(job{kind: "poll"})
	e.quiet("another poll", 1)
}

// One already merged is no wait at all.
func TestAfterMergedDoesNotWait(t *testing.T) {
	e := newFlow(t, nil, ask)
	e.dep(3, "Prices")
	_ = e.rl.Merged("o/app1", 3, time.Now())
	e.start()
	e.c.NewRequest("C1", "U1", "100.1", "Add an export\nAfter: #3")
	e.waitPost("read", inThread("100.1", "Which page?"))
}

// One that closes without merging never starts the waiting request; Phil is told once and decides.
func TestWaitedForClosed(t *testing.T) {
	e := newFlow(t, nil, ask)
	e.dep(3, "Prices")
	e.start()
	e.c.NewRequest("C1", "U1", "100.1", "Add an export\nAfter: #3")
	e.waitPost("opened", inThread("100.1", "It waits for"))
	_ = e.rl.Outcome("o/app1", 3, runlog.OutcomeClosed)
	e.c.enqueue(job{kind: "poll"})
	told := inThread("100.1", "won't merge")
	e.waitPost("told", told)
	e.c.enqueue(job{kind: "poll"})
	e.quiet("closed", 0)
	if n := e.count(told); n != 1 {
		t.Errorf("told %d times", n)
	}
	if s := e.c.statusReport(e.ctx, 1); !strings.Contains(s, "*Waiting on you (1)*") {
		t.Errorf("status:\n%s", s)
	}
	e.c.Reply("C1", "100.1", "U1", "100.3", "start now")
	e.waitPost("read", inThread("100.1", "Which page?"))
}

// Closing a waiting request ends its wait.
func TestCloseWhileWaiting(t *testing.T) {
	e := newFlow(t, nil, ask)
	e.dep(3, "Prices")
	e.start()
	e.c.NewRequest("C1", "U1", "100.1", "Add an export\nAfter: #3")
	e.waitPost("opened", inThread("100.1", "It waits for"))
	e.c.Reply("C1", "100.1", "U1", "100.2", "close")
	e.waitPost("closed", inThread("100.1", "Closed without merging"))
	e.merge(3)
	e.quiet("closed", 0)
}

// `after #n` holds a request whose requirements are written. Approving meanwhile is kept, and the
// build starts once it has merged.
func TestAfterReplyHoldsTheBuild(t *testing.T) {
	e := newFlow(t, nil, quietRun)
	e.dep(3, "Prices")
	e.start()
	e.c.NewRequest("C1", "U1", "100.1", "Add an export")
	e.waitPost("asked", inThread("100.1", "Which one?"))
	r := e.waitReq("100.1")
	e.waitFor("idle", func() bool { e.c.mu.Lock(); defer e.c.mu.Unlock(); return r.pending == 0 && !r.running })
	os.WriteFile(filepath.Join(e.c.WorkDir(r), "requirements.md"), []byte("R1. x\n"), 0o644)
	e.c.setStage(e.ctx, r, "approval")
	n := len(e.snapshotCalls())
	e.c.Reply("C1", "100.1", "U1", "100.2", "after #99")
	e.waitPost("unknown", inThread("100.1", "I don't have a request o/app1#99"))
	e.c.Reply("C1", "100.1", "U1", "100.2", "after #7")
	e.waitPost("itself", inThread("100.1", "Nothing changed"))
	e.c.Reply("C1", "100.1", "U1", "100.2", "after #3")
	e.waitPost("waiting", inThread("100.1", "Waiting for"))
	e.c.Action(actApprove, "o/app1#7", "U1", "C1", "100.1")
	e.waitPost("approved", inThread("100.1", "The build starts by itself"))
	e.quiet("approved while waiting", n)

	// A restart doesn't mistake it for a build that was cut off.
	e.restart([]openIssue{recovered(7, "100.1", "Add an export", "build")})
	r = e.waitReq("100.1")
	e.waitFor("wait not restored", func() bool { return e.c.waitOf(r) != nil })
	if st := e.stage("100.1"); st != "build" {
		t.Fatalf("stage after the restart: %s", st)
	}
	e.merge(3)
	e.waitCall("spec", func(rc runCall) bool { return rc.schema == schemaEngineer })
	e.waitFor("the build to end", func() bool { e.c.mu.Lock(); defer e.c.mu.Unlock(); return r.pending == 0 && !r.running })
}

func TestWaitCycle(t *testing.T) {
	e := newFlow(t, nil, ask)
	a := &Request{App: &e.cfg.Apps[0], Issue: 1, Channel: "C1", ThreadTS: "1"}
	b := &Request{App: &e.cfg.Apps[0], Issue: 2, Channel: "C1", ThreadTS: "2", wait: &waitState{After: []string{"o/app1#1"}}}
	e.c.add(a)
	e.c.add(b)
	if k := e.c.cycle(a, []string{"o/app1#5", "o/app1#2"}); k != "o/app1#2" {
		t.Errorf("cycle: %q", k)
	}
	if k := e.c.cycle(a, []string{"o/app1#5"}); k != "" {
		t.Errorf("no cycle: %q", k)
	}
}

const plan = `Plan: Inventory

After: #3

Part 1: Clean up the page
Drop the old filters.

Second paragraph.

**Part 2: New prices**
After: 1, #4

Read them from the tracker.

## Part 3: Audits
Count things.
`

// A plan is opened without a role run: approve once, each part is posted word for word, and the
// parts that come after others wait for them.
func TestPlanOpensPartsInOrder(t *testing.T) {
	e := newFlow(t, nil, ask)
	e.dep(3, "Old")
	_ = e.rl.Merged("o/app1", 3, time.Now())
	e.dep(4, "Other")
	e.start()
	e.c.NewRequest("C1", "U1", "100.1", plan)
	g := e.waitPost("gate", inThread("100.1", "Open these 3 requests?"))
	if !strings.Contains(g.Text, "2. New prices _(after 1, #4)_") || !strings.Contains(g.Text, "All of them wait for #3.") {
		t.Errorf("gate: %s", g.Text)
	}
	e.quiet("proposed", 0)
	e.c.Action(actApproveSplit, "o/app1#7", "U1", "C1", "100.1")
	e.waitPost("closed", inThread("100.1", "Split into 3 requests"))
	top := e.topLevel()
	if len(top) != 3 || !strings.HasPrefix(top[0].Text, "Clean up the page\n\nDrop the old filters.\n\nSecond paragraph.") {
		t.Fatalf("posted: %+v", top)
	}
	one, two, three := e.topTS(0), e.topTS(1), e.topTS(2)
	e.waitPost("1 read", inThread(one, "Which page?"))
	e.waitPost("3 read", inThread(three, "Which page?"))
	w := e.c.waitOf(e.c.lookup("C1", two))
	if w == nil || !reflect.DeepEqual(w.After, []string{"o/app1#3", "o/app1#4", "o/app1#8"}) {
		t.Fatalf("part 2 waits for %+v", w)
	}
	e.quiet("part 2 held", 2)
	e.merge(4)
	e.merge(8)
	e.waitPost("2 read", inThread(two, "Which page?"))
}

// A request waiting for one that gets split waits for all its parts.
func TestWaitFollowsSplit(t *testing.T) {
	e := newFlow(t, nil, ask)
	e.dep(3, "Old")
	_ = e.rl.Merged("o/app1", 3, time.Now())
	e.dep(4, "Other")
	e.start()
	e.c.NewRequest("C1", "U1", "100.1", plan)
	e.waitPost("gate", inThread("100.1", "Open these 3 requests?"))
	e.c.NewRequest("C1", "U1", "200.1", "Something later\nAfter: #7")
	e.waitPost("waits", inThread("200.1", "It waits for"))
	e.c.Reply("C1", "100.1", "U1", "100.2", "approve")
	e.waitPost("follows", inThread("200.1", "waits for its parts"))
	e.waitPost("closed", inThread("100.1", "Split into 3 requests"))
	if w := e.c.waitOf(e.c.lookup("C1", "200.1")); w == nil || len(w.After) != 3 {
		t.Fatalf("waits for %+v", w)
	}
}

func TestPlanFromFileAndBadPlan(t *testing.T) {
	e := newFlow(t, nil, ask)
	e.dep(3, "Old")
	e.dep(4, "Other")
	e.c.slack = &planSlack{fakeSlack: e.fs, body: plan}
	e.start()
	f := []slackbot.File{{Name: "inventory.md", Mimetype: "text/plain", Size: len(plan), URL: "https://files/x"}}
	e.c.NewRequestFiles("C1", "U1", "100.1", "plan", f)
	e.waitPost("gate", inThread("100.1", "Open these 3 requests?"))
	e.c.NewRequest("C1", "U1", "200.1", "Plan: x\nPart 1: a\nA.\nPart 2: b\nAfter: 3\nB.")
	e.waitPost("refused", inThread("200.1", "part 2 can't come after part 3"))
	if e.c.lookup("C1", "200.1") != nil {
		t.Error("a bad plan opened a request")
	}
}

type planSlack struct {
	*fakeSlack
	body string
}

func (p *planSlack) Download(_ context.Context, _ string, _ int64, w io.Writer) error {
	_, err := io.WriteString(w, p.body)
	return err
}

func TestParsePlan(t *testing.T) {
	for _, s := range []string{"Plan a new page for prices", "Plan: a page for prices", "Fix it\nPart 1: a\nx\nPart 2: b\ny"} {
		if _, _, ok, _ := parsePlan("o/r", s); ok {
			t.Errorf("%q isn't a plan", s)
		}
	}
	for s, want := range map[string]string{
		"Plan\nPart 1: a\nx":                            "two or more",
		"Plan\nPart 1: a\nx\nPart 3: b\ny":              "in order",
		"Plan\nPart 1: a\n\nPart 2: b\ny":               "part 1 has no text",
		"Plan\nPart 1: a\nx\nPart 2: b\nAfter: soon\ny": "can't read",
	} {
		if _, _, ok, err := parsePlan("o/r", s); !ok || err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: ok=%t err=%v, want %q", s, ok, err, want)
		}
	}
}

func TestParseRefs(t *testing.T) {
	for in, want := range map[string][]string{
		"#3":               {"o/r#3"},
		"#3, #4 and x/y#5": {"o/r#3", "o/r#4", "x/y#5"},
		"<https://github.com/o/r/issues/9|o/r#9>": {"o/r#9"},
		"the merge of #3":                         nil,
		"3":                                       nil,
	} {
		got, ok := parseRefs("o/r", in)
		if ok != (want != nil) || (ok && !reflect.DeepEqual(got, want)) {
			t.Errorf("parseRefs(%q) = %v, %t", in, got, ok)
		}
	}
}

// Dropped features don't shift what the others come after, and one can't come after itself or a later one.
func TestSplitFeaturesOrder(t *testing.T) {
	got := splitFeatures([]splitFeature{{Request: "a"}, {Request: " "}, {Request: "c", After: []int{1, 2, 3, 4}}, {Request: "d", After: []int{3}}})
	if len(got) != 3 || !reflect.DeepEqual(got[1].After, []int{1}) || !reflect.DeepEqual(got[2].After, []int{2}) {
		t.Errorf("%+v", got)
	}
}
