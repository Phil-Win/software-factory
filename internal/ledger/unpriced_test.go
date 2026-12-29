package ledger

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/Phil-Win/software-factory/internal/claude"
	"github.com/Phil-Win/software-factory/internal/provider"
	"github.com/Phil-Win/software-factory/internal/runlog"
)

// R17: runs by a provider that can't say what they'd cost at API prices count as runs and tokens, not dollars.
func TestUnpricedRuns(t *testing.T) {
	l, err := runlog.Open(t.TempDir(), "s")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	must(t, l.AddRequest("cm", "o/core", 1, "https://github.com/o/core/issues/1", "Export", at("2026-12-01T10:00:00Z")))
	addRun(t, l, 1, "engineer", "build", "2026-12-01T12:05:00Z", 4) // Claude, priced
	r := &provider.Result{Provider: "standin", Started: at("2026-12-01T12:30:00Z"), Ended: at("2026-12-01T12:31:00Z"), DurationMS: 60000,
		Usage: provider.Usage{Output: 500}}
	if err := l.Turn("cm", "o/core", 1, "engineer", "fix-1", r, nil, false); err != nil {
		t.Fatal(err)
	}
	got, err := Build(l.DB(), "s", "v1", at("2026-12-10T00:00:00Z"), Options{Titles: true})
	if err != nil {
		t.Fatal(err)
	}
	sp := got.Requests[0].Spend
	if sp.Runs != 2 || sp.APIUSD != 4 || sp.UnpricedRuns != 1 || sp.Tokens.Output != 1500 {
		t.Fatalf("spend: %+v", sp)
	}
	if md := Markdown(got); !strings.Contains(md, "1 tokens-only") {
		t.Fatalf("DELIVERED.md doesn't show the tokens-only run:\n%s", md)
	}
	b, _ := json.Marshal(got)
	if !strings.Contains(string(b), `"unpriced_runs":1`) || !strings.Contains(string(b), "unpriced_runs") {
		t.Fatalf("ledger.json: %s", b)
	}
}

// R17: with only Claude's runs, ledger.json has no new field at all.
func TestClaudeOnlyLedgerHasNoUnpricedField(t *testing.T) {
	l, err := runlog.Open(t.TempDir(), "s")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	must(t, l.AddRequest("cm", "o/core", 1, "https://github.com/o/core/issues/1", "Export", at("2026-12-01T10:00:00Z")))
	r := &claude.Result{Started: at("2026-12-01T12:05:00Z"), Ended: at("2026-12-01T12:06:00Z"), TotalCostUSD: 4, Usage: claude.Usage{OutputTokens: 1000}}
	if err := l.Run("cm", "o/core", 1, "engineer", "build", r, nil); err != nil {
		t.Fatal(err)
	}
	got, err := Build(l.DB(), "s", "v1", time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC), Options{Titles: true})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(got)
	if strings.Contains(string(b), "unpriced") || got.SchemaVersion != 1 {
		t.Fatalf("ledger.json changed for a Claude-only log (schema %d): %s", got.SchemaVersion, b)
	}
	if strings.Contains(Markdown(got), "tokens-only") {
		t.Fatal("DELIVERED.md shows tokens-only for Claude-only data")
	}
}
