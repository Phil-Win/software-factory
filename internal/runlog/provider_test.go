package runlog

import (
	"database/sql"
	"errors"
	"math"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/Phil-Win/software-factory/internal/claude"
	"github.com/Phil-Win/software-factory/internal/provider"
)

func f64(v float64) *float64 { return &v }

func openLog(t *testing.T) *Log {
	t.Helper()
	l, err := Open(t.TempDir(), "s")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	return l
}

func str(t *testing.T, l *Log, q string, args ...any) string {
	t.Helper()
	var s sql.NullString
	if err := l.db.QueryRow(q, args...).Scan(&s); err != nil {
		t.Fatal(err)
	}
	return s.String
}

// R15: a database made before the provider columns opens, gains them, and every old row reads claude.
func TestOldDatabaseGainsProviderColumns(t *testing.T) {
	dir := t.TempDir()
	db, err := sql.Open("sqlite", filepath.Join(dir, "factory.db"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`CREATE TABLE runs (
  id INTEGER PRIMARY KEY AUTOINCREMENT, suite TEXT NOT NULL, app TEXT NOT NULL, issue_repo TEXT NOT NULL, issue INTEGER NOT NULL,
  role TEXT NOT NULL, step TEXT NOT NULL, session_id TEXT, models TEXT, started_at TEXT NOT NULL, ended_at TEXT NOT NULL,
  duration_ms INTEGER, num_turns INTEGER, input_tokens INTEGER, output_tokens INTEGER, cache_creation_tokens INTEGER,
  cache_read_tokens INTEGER, cost_usd REAL, permission_denials INTEGER, is_error INTEGER NOT NULL, error TEXT);
CREATE TABLE sessions (issue_repo TEXT NOT NULL, issue INTEGER NOT NULL, role TEXT NOT NULL, session_id TEXT NOT NULL,
  updated_at TEXT NOT NULL, PRIMARY KEY (issue_repo, issue, role));
INSERT INTO runs (suite, app, issue_repo, issue, role, step, session_id, started_at, ended_at, cost_usd, is_error)
  VALUES ('s','app','o/r',1,'engineer','build','','2026-01-01T00:00:00Z','2026-01-01T00:01:00Z',1.5,0),
         ('s','app','o/r',1,'business-analyst','requirements','','2026-01-01T00:00:00Z','2026-01-01T00:01:00Z',0.5,0);
INSERT INTO sessions VALUES ('o/r',1,'engineer','old-session','2026-01-01T00:00:00Z');`)
	if err != nil {
		t.Fatal(err)
	}
	db.Close()

	for i := 0; i < 2; i++ { // opening twice is fine
		l, err := Open(dir, "s")
		if err != nil {
			t.Fatalf("open #%d: %v", i+1, err)
		}
		var n, claudes, retries int
		if err := l.db.QueryRow(`SELECT COUNT(*), SUM(provider='claude'), SUM(format_retry) FROM runs`).Scan(&n, &claudes, &retries); err != nil {
			t.Fatal(err)
		}
		if n != 2 || claudes != 2 || retries != 0 {
			t.Fatalf("open #%d: runs=%d claude=%d retries=%d", i+1, n, claudes, retries)
		}
		if id, prov := l.SessionWith("o/r", 1, "engineer"); id != "old-session" || prov != "claude" {
			t.Fatalf("session: %q %q", id, prov)
		}
		if l.Session("o/r", 1, "engineer") != "old-session" {
			t.Fatal("Session (the data desk's) lost the saved session")
		}
		if got := l.Totals("o/r", 1); got.Runs != 2 || math.Abs(got.CostUSD-2) > 1e-9 || got.UnpricedRuns != 0 {
			t.Fatalf("totals: %+v", got)
		}
		l.Close()
	}
}

// R15: the provider is recorded for every run; sessions remember the provider that made them (R16).
func TestTurnRecordsProvider(t *testing.T) {
	l := openLog(t)
	now := time.Now()
	for _, r := range []*provider.Result{
		{Provider: "claude", SessionID: "a", SessionCostUSD: f64(1), Started: now, Ended: now},
		{Provider: "standin", SessionID: "b", SessionCostUSD: f64(1), Started: now, Ended: now},
	} {
		if err := l.Turn("app", "o/r", 1, "engineer", "x", r, nil, false); err != nil {
			t.Fatal(err)
		}
	}
	if got := str(t, l, `SELECT group_concat(provider) FROM (SELECT provider FROM runs ORDER BY id)`); got != "claude,standin" {
		t.Fatalf("providers: %q", got)
	}
	if got := l.RunProviders("o/r", 1); !reflect.DeepEqual(got, []string{"claude", "standin"}) && !reflect.DeepEqual(got, []string{"standin", "claude"}) {
		t.Fatalf("RunProviders: %v", got)
	}
	if got := l.RunProviders("o/r", 99); len(got) != 0 {
		t.Fatalf("RunProviders for no runs: %v", got)
	}

	// Sessions: saved with a provider, replaced by whichever provider saves next.
	if err := l.SetSessionWith("o/r", 1, "engineer", "s1", "claude"); err != nil {
		t.Fatal(err)
	}
	if id, p := l.SessionWith("o/r", 1, "engineer"); id != "s1" || p != "claude" {
		t.Fatalf("session: %q %q", id, p)
	}
	if err := l.SetSessionWith("o/r", 1, "engineer", "s2", "standin"); err != nil {
		t.Fatal(err)
	}
	if id, p := l.SessionWith("o/r", 1, "engineer"); id != "s2" || p != "standin" {
		t.Fatalf("session after a switch: %q %q", id, p)
	}
	if id, p := l.SessionWith("o/r", 1, "tester"); id != "" || p != "" {
		t.Fatalf("no session: %q %q", id, p)
	}
	// The data desk's SetSession keeps its signature and saves as Claude.
	if err := l.SetSession("o/r", 2, "engineer", "d1"); err != nil {
		t.Fatal(err)
	}
	if id, p := l.SessionWith("o/r", 2, "engineer"); id != "d1" || p != "claude" {
		t.Fatalf("desk session: %q %q", id, p)
	}
	// The data desk's Run keeps its signature and logs as Claude.
	cr := &claude.Result{SessionID: "z", TotalCostUSD: 2, Started: now, Ended: now}
	if err := l.Run("app", "o/r", 3, "engineer", "x", cr, nil); err != nil {
		t.Fatal(err)
	}
	if got := str(t, l, `SELECT provider FROM runs WHERE issue=3`); got != "claude" || cr.StepCostUSD != 2 {
		t.Fatalf("desk run: provider %q, step cost %v", got, cr.StepCostUSD)
	}
}

// R8: a retry run is marked as one.
func TestTurnMarksFormatRetry(t *testing.T) {
	l := openLog(t)
	now := time.Now()
	r := &provider.Result{Provider: "claude", SessionCostUSD: f64(1), Started: now, Ended: now}
	_ = l.Turn("app", "o/r", 1, "business-analyst", "requirements", r, nil, false)
	_ = l.Turn("app", "o/r", 1, "business-analyst", "requirements", r, nil, true)
	if got := str(t, l, `SELECT group_concat(format_retry) FROM (SELECT format_retry FROM runs ORDER BY id)`); got != "0,1" {
		t.Fatalf("format_retry: %q", got)
	}
}

// R17: a provider that can't say what a run costs at API prices records tokens and no dollars.
func TestTurnTokensOnly(t *testing.T) {
	l := openLog(t)
	now := time.Now()
	r := &provider.Result{Provider: "standin", SessionID: "x", Usage: provider.Usage{Input: 5, Output: 7, CacheWrite: 2, CacheRead: 3},
		DurationMS: 6000, Started: now, Ended: now}
	if err := l.Turn("app", "o/r", 1, "engineer", "build", r, nil, false); err != nil {
		t.Fatal(err)
	}
	if r.StepCostUSD != nil {
		t.Fatalf("an invented price: %v", *r.StepCostUSD)
	}
	var in, out, cw, cr int64
	var cost sql.NullFloat64
	if err := l.db.QueryRow(`SELECT input_tokens, output_tokens, cache_creation_tokens, cache_read_tokens, cost_usd FROM runs`).Scan(&in, &out, &cw, &cr, &cost); err != nil {
		t.Fatal(err)
	}
	if in != 5 || out != 7 || cw != 2 || cr != 3 || cost.Valid {
		t.Fatalf("stored: %d %d %d %d cost=%v", in, out, cw, cr, cost)
	}
	// Next to a priced run: dollars count only the priced one, tokens count both.
	if err := l.Turn("app", "o/r", 1, "engineer", "fix", &provider.Result{Provider: "claude", SessionID: "c", SessionCostUSD: f64(2.5), Usage: provider.Usage{Output: 100}, Started: now, Ended: now}, nil, false); err != nil {
		t.Fatal(err)
	}
	tot := l.Totals("o/r", 1)
	if tot.Runs != 2 || tot.UnpricedRuns != 1 || math.Abs(tot.CostUSD-2.5) > 1e-9 || tot.OutputTokens != 107 {
		t.Fatalf("totals: %+v", tot)
	}
}

// R17: Claude's costs, and the per-run difference for a resumed session, are what they were.
func TestTurnKeepsClaudeStepCosts(t *testing.T) {
	l := openLog(t)
	now := time.Now()
	var steps []float64
	for _, total := range []float64{3.30, 3.30, 6.51, 9.95} {
		r := &provider.Result{Provider: "claude", SessionID: "a", SessionCostUSD: f64(total), Started: now, Ended: now}
		if err := l.Turn("app", "o/r", 1, "engineer", "x", r, nil, false); err != nil {
			t.Fatal(err)
		}
		if r.StepCostUSD == nil {
			t.Fatal("no step cost for a priced run")
		}
		steps = append(steps, math.Round(*r.StepCostUSD*100)/100)
	}
	if want := []float64{3.30, 0, 3.21, 3.44}; !eq(steps, want) {
		t.Fatalf("step costs %v, want %v", steps, want)
	}
}

// The error column: a failed run holds the error; a run that was recovered (a warning) holds the error it
// had, so the row is what it is today.
func TestTurnErrorColumn(t *testing.T) {
	l := openLog(t)
	now := time.Now()
	_ = l.Turn("app", "o/r", 1, "engineer", "a", &provider.Result{Provider: "claude", Started: now, Ended: now}, errors.New("boom"), false)
	_ = l.Turn("app", "o/r", 1, "engineer", "b", &provider.Result{Provider: "claude", Started: now, Ended: now, IsError: true,
		Warning: "auto mode skipped a command", Text: "claude: exit status 1 [auto_mode_unchecked]"}, nil, false)
	_ = l.Turn("app", "o/r", 1, "engineer", "c", &provider.Result{Provider: "claude", Started: now, Ended: now, Text: "fine"}, nil, false)
	rows, err := l.db.Query(`SELECT is_error, COALESCE(error,'') FROM runs ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	want := []struct {
		bad  int
		text string
	}{{1, "boom"}, {1, "claude: exit status 1 [auto_mode_unchecked]"}, {0, ""}}
	for i := 0; rows.Next(); i++ {
		var bad int
		var text string
		rows.Scan(&bad, &text)
		if bad != want[i].bad || text != want[i].text {
			t.Errorf("row %d: is_error=%d error=%q, want %d %q", i, bad, text, want[i].bad, want[i].text)
		}
	}
	// A nil result still logs a row.
	if err := l.Turn("app", "o/r", 1, "engineer", "d", nil, errors.New("no result"), false); err != nil {
		t.Fatal(err)
	}
}
