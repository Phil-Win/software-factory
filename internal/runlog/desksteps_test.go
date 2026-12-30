package runlog

// Acceptance tests for change 2026-12-27 (the admin desk's read and browser steps): additive schema (R4, R7)
// and the once-only summary claim (R13). Only names the spec fixes are used here; the table and result rules
// are also checked end to end in internal/factory/desksteps_flow_test.go.

import (
	"database/sql"
	"path/filepath"
	"testing"

	_ "modernc.org/sqlite"
)

var deskTables = []string{"desk_step_runs", "desk_steps", "desk_step_tries", "desk_step_results", "desk_live", "desk_summaries"}

func hasTable(t *testing.T, dir, name string) bool {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(dir, "factory.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var n int
	if err := db.QueryRow("SELECT count(*) FROM sqlite_master WHERE type='table' AND name=?", name).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n == 1
}

// The six desk tables exist after Open, and an older database (without them) gains them with its other
// tables untouched.
func TestDeskTablesAreAdditive(t *testing.T) {
	dir := t.TempDir()
	l, err := Open(dir, "s")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.ClaimFollowUp("o/r", 1, "web", 0, "web", "x"); err != nil {
		t.Fatal(err)
	}
	l.Close()
	for _, tb := range deskTables {
		if !hasTable(t, dir, tb) {
			t.Errorf("table %s missing after Open", tb)
		}
	}
	db, _ := sql.Open("sqlite", filepath.Join(dir, "factory.db"))
	for _, tb := range deskTables {
		if _, err := db.Exec("DROP TABLE IF EXISTS " + tb); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()
	l, err = Open(dir, "s")
	if err != nil {
		t.Fatalf("an old database must open: %v", err)
	}
	defer l.Close()
	for _, tb := range deskTables {
		if !hasTable(t, dir, tb) {
			t.Errorf("table %s not added to an old database", tb)
		}
	}
	if ok, _ := l.ClaimFollowUp("o/r", 1, "web", 0, "web", "x"); ok {
		t.Error("existing follow-up claims were lost")
	}
}

// R13: a weekly slot is claimed once, survives a restart, and can be released after a failed post.
func TestSummarySlotClaimedOnce(t *testing.T) {
	dir := t.TempDir()
	l, err := Open(dir, "s")
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := l.ClaimSummary("2026-12-28 monday 08:00"); err != nil || !ok {
		t.Fatalf("first claim: %v %v", ok, err)
	}
	if ok, _ := l.ClaimSummary("2026-12-28 monday 08:00"); ok {
		t.Fatal("R13: the same slot claimed twice")
	}
	l.Close()
	l, err = Open(dir, "s")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if ok, _ := l.ClaimSummary("2026-12-28 monday 08:00"); ok {
		t.Fatal("R13: the claim should survive a restart")
	}
	if err := l.ReleaseSummary("2026-12-28 monday 08:00"); err != nil {
		t.Fatal(err)
	}
	if ok, _ := l.ClaimSummary("2026-12-28 monday 08:00"); !ok {
		t.Fatal("a released slot can be claimed again")
	}
	if ok, _ := l.ClaimSummary("2027-01-04 monday 08:00"); !ok {
		t.Fatal("the next week is a new slot")
	}
}

// R7: a step's result is written once; a second write for the same step is ignored.
func TestRecordDeskResultIsWriteOnce(t *testing.T) {
	l, err := Open(t.TempDir(), "s")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	r := DeskResult{IssueRepo: "o/r", Issue: 1, Part: "web", Idx: 0, Outcome: "needs_phil", Saw: "a sign-in form", Question: "Does it show?", Tries: 2}
	if ok, err := l.RecordDeskResult(r); err != nil || !ok {
		t.Fatalf("first write: %v %v", ok, err)
	}
	r.Outcome, r.Saw = "passed", "changed"
	if ok, _ := l.RecordDeskResult(r); ok {
		t.Error("a second write was accepted")
	}
	got, err := l.DeskResults("o/r", 1)
	if err != nil || len(got) != 1 || got[0].Outcome != "needs_phil" || got[0].Saw != "a sign-in form" || got[0].Tries != 2 || got[0].At.IsZero() {
		t.Errorf("stored result changed: %+v (%v)", got, err)
	}
}
