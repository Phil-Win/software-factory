package runlog

// Acceptance tests for change 2026-12-26: R13 (results are saved once and never edited; additive schema).

import (
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

func TestAutoCheckResultsAreWriteOnce(t *testing.T) {
	l, err := Open(t.TempDir(), "s")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	now := time.Now()
	r := AutoResult{Idx: 0, Outcome: "needs_phil", Reason: "no view-only account", Saw: "s", Unsure: "u", Guess: "g", At: now}
	if err := l.RecordAutoResult("o/hq", 1, r); err != nil {
		t.Fatal(err)
	}
	r.Outcome, r.Reason = "passed", "edited"
	if err := l.RecordAutoResult("o/hq", 1, r); err != nil {
		t.Fatalf("second write should be a no-op, not an error: %v", err)
	}
	got, err := l.AutoResults("o/hq", 1)
	if err != nil || len(got) != 1 {
		t.Fatalf("results %v, %v", got, err)
	}
	if got[0].Outcome != "needs_phil" || got[0].Reason != "no view-only account" {
		t.Errorf("R13: result was edited: %+v", got[0])
	}
}

func TestMarkAutoPostedOnce(t *testing.T) {
	l, err := Open(t.TempDir(), "s")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if err := l.StartAutoChecks(AutoRun{IssueRepo: "o/hq", Issue: 1, Channel: "C1", ThreadTS: "1.1", MergedAt: time.Now(), Merges: map[string]string{"web": "abc1234"}},
		[]AutoCheck{{Idx: 0, Repo: "web", Kind: "page", Step: `{"do":"d"}`}}); err != nil {
		t.Fatal(err)
	}
	if open, _ := l.OpenAutoCheckRuns(); len(open) != 1 {
		t.Fatalf("open runs: %d", len(open))
	}
	if first, err := l.MarkAutoPosted("o/hq", 1); err != nil || !first {
		t.Errorf("first mark: %v %v", first, err)
	}
	if again, err := l.MarkAutoPosted("o/hq", 1); err != nil || again {
		t.Errorf("R13: second mark should report false: %v %v", again, err)
	}
	if open, _ := l.OpenAutoCheckRuns(); len(open) != 0 {
		t.Errorf("R13: posted run still open")
	}
}

// The schema is additive: an older database (no auto tables) opens and gains them.
func TestAutoCheckSchemaOpensOnOldDatabase(t *testing.T) {
	dir := t.TempDir()
	l, err := Open(dir, "s")
	if err != nil {
		t.Fatal(err)
	}
	l.Close()
	db, err := sql.Open("sqlite", filepath.Join(dir, "factory.db"))
	if err != nil {
		t.Fatal(err)
	}
	for _, tb := range []string{"auto_check_runs", "auto_checks", "auto_check_live", "auto_check_results"} {
		if _, err := db.Exec("DROP TABLE IF EXISTS " + tb); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()
	l, err = Open(dir, "s")
	if err != nil {
		t.Fatalf("open on an old database: %v", err)
	}
	defer l.Close()
	if _, err := l.AutoResults("o/hq", 1); err != nil {
		t.Errorf("tables missing after open: %v", err)
	}
	if CheckChecking != "checking" {
		t.Errorf("CheckChecking = %q", CheckChecking)
	}
}

func TestCheckingIsNotWaitingOnPhil(t *testing.T) { // R15/R18
	l, err := Open(t.TempDir(), "s")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	now := time.Now()
	if err := l.AddRequest("a", "o/app", 1, "https://github.com/o/app/issues/1", "One", now); err != nil {
		t.Fatal(err)
	}
	if err := l.Merged("o/app", 1, now); err != nil {
		t.Fatal(err)
	}
	if err := l.AskCheck("o/app", 1, "C1", "1.1", CheckChecking); err != nil {
		t.Fatal(err)
	}
	if u, _ := l.Unchecked(); len(u) != 0 {
		t.Errorf("a request in checking must not be listed as waiting: %v", u)
	}
}
