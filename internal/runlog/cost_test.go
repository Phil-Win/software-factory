package runlog

import (
	"math"
	"path/filepath"
	"testing"
	"time"

	"database/sql"
	"github.com/Phil-Win/software-factory/internal/claude"
	_ "modernc.org/sqlite"
)

func costs(t *testing.T, l *Log) []float64 {
	t.Helper()
	rows, err := l.db.Query(`SELECT cost_usd FROM runs ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []float64
	for rows.Next() {
		var c float64
		rows.Scan(&c)
		out = append(out, math.Round(c*100)/100)
	}
	return out
}

func eq(a, b []float64) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// claude reports a resumed session's total so far; the log keeps each run's own cost.
func TestRunRecordsStepCost(t *testing.T) {
	l, err := Open(t.TempDir(), "s")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	now := time.Now()
	for _, r := range []*claude.Result{
		{SessionID: "a", TotalCostUSD: 3.30, Started: now, Ended: now},
		{SessionID: "a", TotalCostUSD: 3.30, Started: now, Ended: now}, // failed before any turn
		{SessionID: "b", TotalCostUSD: 1.00, Started: now, Ended: now},
		{SessionID: "a", TotalCostUSD: 6.51, Started: now, Ended: now},
		{SessionID: "a", TotalCostUSD: 9.95, Started: now, Ended: now},
		{SessionID: "", TotalCostUSD: 0.40, Started: now, Ended: now},
	} {
		if err := l.Run("app", "o/r", 1, "engineer", "x", r, nil); err != nil {
			t.Fatal(err)
		}
	}
	if got, want := costs(t, l), []float64{3.30, 0, 1.00, 3.21, 3.44, 0.40}; !eq(got, want) {
		t.Fatalf("cost_usd = %v, want %v", got, want)
	}
	if got := l.Totals("o/r", 1).CostUSD; math.Abs(got-11.35) > 0.001 {
		t.Fatalf("Totals = %.2f, want 11.35 (the sessions' final totals)", got)
	}
}

// A log written before per-run costs is rewritten once, on open.
func TestUpgradeRewritesSessionTotals(t *testing.T) {
	dir := t.TempDir()
	db, err := sql.Open("sqlite", filepath.Join(dir, "factory.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(schema); err != nil {
		t.Fatal(err)
	}
	for _, r := range []struct {
		sid  string
		cost float64
	}{{"a", 3.30}, {"a", 3.30}, {"b", 1.00}, {"a", 6.51}, {"a", 13.05}, {"", 0.40}} {
		if _, err := db.Exec(`INSERT INTO runs (suite, app, issue_repo, issue, role, step, session_id, started_at, ended_at, cost_usd, is_error)
			VALUES ('s','app','o/r',1,'engineer','x',?,'t','t',?,0)`, r.sid, r.cost); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()
	want := []float64{3.30, 0, 1.00, 3.21, 6.54, 0.40}
	for i := 0; i < 2; i++ { // the second open must not rewrite again
		l, err := Open(dir, "s")
		if err != nil {
			t.Fatal(err)
		}
		if got := costs(t, l); !eq(got, want) {
			t.Fatalf("open %d: cost_usd = %v, want %v", i+1, got, want)
		}
		l.Close()
	}
}
