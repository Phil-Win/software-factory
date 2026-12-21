package factory

import (
	"os"
	"strings"
	"testing"

	"github.com/Phil-Win/software-factory/internal/claude"
	"github.com/Phil-Win/software-factory/internal/ledger"
	"github.com/Phil-Win/software-factory/internal/slackbot"
)

// A request that bundles separate features is split: one post per feature, ready to paste into a
// new thread, then the request closes without a spec or build.
func TestBASplitClosesRequest(t *testing.T) {
	e := newFlow(t, nil, func(o claude.Opts) (*claude.Result, error) {
		if o.Schema != schemaBA {
			t.Errorf("a %s run started after the split", o.Schema)
		}
		return result(RoleBA, baOut{Status: "split", Message: "These ship independently.", Title: "Intake and views",
			Features: []splitFeature{
				{Title: "Graded cards in intake", Request: "Graded cards in intake\n\nLet me add graded slabs from the intake page."},
				{Title: "Singles All view", Request: "Add an All view to Singles that lists every single."},
				{Title: "", Request: "  "}, // dropped: no text
			}}), nil
	})
	e.start()
	e.c.NewRequest("C1", "U1", "100.1", "Graded cards in intake, and a Singles All view")
	e.waitPost("split intro", inThread("100.1", "This asks for 2 separate features"))
	e.waitPost("closed", inThread("100.1", "Closed: split into separate requests"))

	var feats []slackbot.Message
	for _, p := range e.fs.snapshot() {
		if p.ThreadTS == "100.1" && p.As == "T Business Analyst" && !strings.Contains(p.Text, "separate features") {
			feats = append(feats, p)
		}
	}
	if len(feats) != 2 {
		t.Fatalf("want 2 feature posts:\n%s", e.dump())
	}
	if feats[0].Text != "Graded cards in intake\n\nLet me add graded slabs from the intake page." {
		t.Errorf("feature 1 should be its request text as is: %q", feats[0].Text)
	}
	if feats[1].Text != "Singles All view\n\nAdd an All view to Singles that lists every single." {
		t.Errorf("feature 2 should lead with its title: %q", feats[1].Text)
	}
	if e.count(badPost) != 0 {
		t.Fatalf("unexpected warning:\n%s", e.dump())
	}
	if st := e.stage("100.1"); st != "done" {
		t.Fatalf("stage after split: %s", st)
	}
	logged, _ := os.ReadFile(e.ghLog)
	if !strings.Contains(string(logged), "issue close 7") || !strings.Contains(string(logged), "--add-label factory:done") {
		t.Errorf("issue not closed as done:\n%s", logged)
	}

	// A reply in the closed thread starts nothing.
	e.c.Reply("C1", "100.1", "U1", "100.2", "actually keep them together")
	e.waitPost("closed reply", inThread("100.1", "This request is closed"))
	if n := len(e.snapshotCalls()); n != 1 {
		t.Fatalf("runs after split: %d", n)
	}

	r := e.ledgerRow(7)
	if r.Status != "split" {
		t.Fatalf("ledger status: %q", r.Status)
	}
	if !contains(e.events(7), "factory/split") {
		t.Errorf("events: %v", e.events(7))
	}
	l, _ := ledger.Build(e.rl.DB(), "test", "dev", e.clk.now(), ledger.Options{Titles: true})
	md := ledger.Markdown(l)
	if !strings.Contains(md, "## Split into separate requests") || strings.Contains(md, "## Open") {
		t.Errorf("DELIVERED.md:\n%s", md)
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
