package factory

import (
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/Phil-Win/software-factory/internal/claude"
	"github.com/Phil-Win/software-factory/internal/ledger"
	"github.com/Phil-Win/software-factory/internal/slackbot"
)

// splitRun answers the first analyst run with a split into two features, and every later run
// (the new requests' first reads, or a revision) with next.
func splitRun(t *testing.T, next func(o claude.Opts) baOut) func(o claude.Opts) (*claude.Result, error) {
	var mu sync.Mutex
	n := 0
	return func(o claude.Opts) (*claude.Result, error) {
		if o.Schema != schemaBA {
			t.Errorf("a %s run started", o.Schema)
		}
		mu.Lock()
		n++
		first := n == 1
		mu.Unlock()
		if first {
			return result(RoleBA, baOut{Status: "split", Message: "These ship independently.", Title: "Intake and views",
				Features: []splitFeature{
					{Title: "Graded cards in intake", Request: "Graded cards in intake\n\nLet me add graded slabs from the intake page."},
					{Title: "Singles All view", Request: "Add an All view to Singles that lists every single."},
					{Title: "", Request: "  "}, // dropped: no text
				}}), nil
		}
		return result(RoleBA, next(o)), nil
	}
}

func questions(claude.Opts) baOut {
	return baOut{Status: "questions", Message: "Which page?", Title: "x"}
}

// topLevel lists the factory's new top-level messages in the request channel.
func (e *flowEnv) topLevel() []slackbot.Message {
	var out []slackbot.Message
	for _, p := range e.fs.snapshot() {
		if p.Channel == "C1" && p.ThreadTS == "" {
			out = append(out, p)
		}
	}
	return out
}

// topTS is the ts the fake gave the i-th new top-level message (fakeSlack.Post: "900.<n>").
func (e *flowEnv) topTS(i int) string {
	k := 0
	for n, p := range e.fs.snapshot() {
		if p.Channel == "C1" && p.ThreadTS == "" {
			if k == i {
				return fmt.Sprintf("900.%d", n+1)
			}
			k++
		}
	}
	return ""
}

// A request that bundles separate features gets a split proposal; nothing opens until Phil
// approves. On approval each feature is posted as a new message with its own request, and the
// original closes with links to them.
func TestBASplitApprovedOpensRequests(t *testing.T) {
	e := newFlow(t, nil, splitRun(t, questions))
	e.start()
	e.c.NewRequest("C1", "U1", "100.1", "Graded cards in intake, and a Singles All view")
	e.waitPost("proposal", inThread("100.1", "Split into 2 requests?"))
	if st := e.stage("100.1"); st != "approval" {
		t.Fatalf("stage while proposed: %s", st)
	}
	if n := len(e.topLevel()); n != 0 {
		t.Fatalf("opened before approval: %d", n)
	}
	if e.count(inThread("100.1", "*1 of 2*\n\nGraded cards in intake\n\nLet me add graded slabs")) != 1 ||
		e.count(inThread("100.1", "*2 of 2*\n\nSingles All view\n\nAdd an All view")) != 1 {
		t.Fatalf("each feature should be shown in full:\n%s", e.dump())
	}

	e.c.Action(actApproveSplit, "o/app1#7", "U1", "C1", "100.1")
	e.waitPost("closed", inThread("100.1", "Split into 2 requests, each in its own thread"))
	top := e.topLevel()
	if len(top) != 2 {
		t.Fatalf("want 2 new messages:\n%s", e.dump())
	}
	if !strings.HasPrefix(top[0].Text, "Graded cards in intake\n\nLet me add graded slabs") ||
		!strings.HasPrefix(top[1].Text, "Singles All view\n\nAdd an All view") || !strings.Contains(top[1].Text, "Split from") {
		t.Errorf("new messages: %q / %q", top[0].Text, top[1].Text)
	}
	// Each new message is its own request, read by the analyst in order.
	first, second := e.topTS(0), e.topTS(1)
	e.waitPost("opened 1", inThread(first, "Opened <https://github.com/o/app1/issues/8"))
	e.waitPost("opened 2", inThread(second, "Opened <https://github.com/o/app1/issues/9"))
	e.waitPost("new request read", inThread(second, "Which page?"))
	if st := e.stage(first); st != "requirements" {
		t.Errorf("new request stage: %s", st)
	}
	if st := e.stage("100.1"); st != "done" {
		t.Fatalf("original stage: %s", st)
	}
	if e.count(badPost) != 0 {
		t.Fatalf("unexpected warning:\n%s", e.dump())
	}
	logged, _ := os.ReadFile(e.ghLog)
	if !strings.Contains(string(logged), "issue close 7") || !strings.Contains(string(logged), "--add-label factory:done") ||
		!strings.Contains(string(logged), "o/app1#8") {
		t.Errorf("issue not closed as done with its links:\n%s", logged)
	}
	if r := e.ledgerRow(7); r.Status != "split" {
		t.Fatalf("ledger status: %q", r.Status)
	}
	if ev := e.events(7); !contains(ev, "factory/split_proposed") || !contains(ev, "owner/approve_split") || !contains(ev, "factory/split") {
		t.Errorf("events: %v", ev)
	}
	if _, err := os.Stat(e.c.splitFile(e.c.lookup("C1", "100.1"))); err == nil {
		t.Error("split.json kept after the split")
	}
	l, _ := ledger.Build(e.rl.DB(), "test", "dev", e.clk.now(), ledger.Options{Titles: true})
	if md := ledger.Markdown(l); !strings.Contains(md, "## Split into separate requests") {
		t.Errorf("DELIVERED.md:\n%s", md)
	}

	// Approving twice, or replying in the closed thread, opens nothing more.
	e.c.Action(actApproveSplit, "o/app1#7", "U1", "C1", "100.1")
	e.c.Reply("C1", "100.1", "U1", "100.9", "actually keep them together")
	e.waitPost("closed reply", inThread("100.1", "This request is closed"))
	if n := len(e.topLevel()); n != 2 {
		t.Fatalf("new messages after the split: %d", n)
	}
}

// A short typed approval works like the button.
func TestBASplitTypedApproval(t *testing.T) {
	e := newFlow(t, nil, splitRun(t, questions))
	e.start()
	e.c.NewRequest("C1", "U1", "100.1", "Graded cards in intake, and a Singles All view")
	e.waitPost("proposal", inThread("100.1", "Split into 2 requests?"))
	e.c.Reply("C1", "100.1", "U1", "100.2", "Approved.")
	e.waitPost("closed", inThread("100.1", "Split into 2 requests, each in its own thread"))
	if n := len(e.topLevel()); n != 2 {
		t.Fatalf("new messages: %d\n%s", n, e.dump())
	}
}

// Any other reply goes to the analyst. Keeping it as one request drops the proposal and goes on
// to requirements as usual.
func TestBASplitChangesKeepAsOne(t *testing.T) {
	e := newFlow(t, nil, splitRun(t, func(claude.Opts) baOut {
		return baOut{Status: "ready", Message: "- one request", Title: "Intake and views", Requirements: "# Intake and views\n\nR1. x",
			Kind: "feature", EstimateHours: 3}
	}))
	e.start()
	e.c.NewRequest("C1", "U1", "100.1", "Graded cards in intake, and a Singles All view")
	e.waitPost("proposal", inThread("100.1", "Split into 2 requests?"))
	e.c.Reply("C1", "100.1", "U1", "100.2", "keep it as one request")
	e.waitPost("requirements", inThread("100.1", "Requirements ready"))
	if n := len(e.topLevel()); n != 0 {
		t.Fatalf("opened after keep-as-one: %d", n)
	}
	r := e.c.lookup("C1", "100.1")
	if e.c.hasSplit(r) {
		t.Error("the proposal should be dropped")
	}
	if st := e.stage("100.1"); st != "approval" {
		t.Fatalf("stage: %s", st)
	}
}

func TestIsApproveText(t *testing.T) {
	for _, s := range []string{"approve", "Approved.", "yes", "OK!", "go ahead", "Split it", "lgtm", "✅"} {
		if !isApproveText(s) {
			t.Errorf("%q should approve", s)
		}
	}
	for _, s := range []string{"approve but keep 2 and 3 together", "no", "keep it as one", "yes, but drop 4"} {
		if isApproveText(s) {
			t.Errorf("%q shouldn't approve", s)
		}
	}
}

// A split with fewer than two usable features is posted like questions and the request stays open.
func TestBASplitWithOneFeatureStaysOpen(t *testing.T) {
	e := newFlow(t, nil, func(o claude.Opts) (*claude.Result, error) {
		return result(RoleBA, baOut{Status: "split", Message: "Is this one feature or two?", Title: "Export",
			Features: []splitFeature{{Title: "Export", Request: "Add an export"}}}), nil
	})
	e.start()
	e.c.NewRequest("C1", "U1", "100.1", "Add an export")
	e.waitPost("message", inThread("100.1", "one feature or two"))
	if st := e.stage("100.1"); st != "requirements" {
		t.Fatalf("stage: %s", st)
	}
	if r := e.ledgerRow(7); r.Status != "open" {
		t.Fatalf("ledger status: %q", r.Status)
	}
}
