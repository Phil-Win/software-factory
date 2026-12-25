package runlog

import (
	"database/sql"
	"path/filepath"
	"testing"
	"time"
)

func openWithRequest(t *testing.T) *Log {
	t.Helper()
	l, err := Open(t.TempDir(), "s")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	if err := l.AddRequest("a", "o/app", 1, "https://github.com/o/app/issues/1", "One", time.Now()); err != nil {
		t.Fatal(err)
	}
	return l
}

// R2: a summary is saved, a later one replaces it, an empty one never clears it.
func TestSetSummarySavesReplacesAndNeverClears(t *testing.T) {
	l := openWithRequest(t)
	if got := l.Summary("o/app", 1); got != "" {
		t.Fatalf("R4: no summary yet: want empty, got %q", got)
	}
	steps := []struct{ set, want string }{
		{"First summary.", "First summary."},
		{"Second summary.", "Second summary."},
		{"", "Second summary."},
	}
	for _, s := range steps {
		if err := l.SetSummary("o/app", 1, s.set); err != nil {
			t.Fatal(err)
		}
		if got := l.Summary("o/app", 1); got != s.want {
			t.Fatalf("after SetSummary(%q): got %q, want %q", s.set, got, s.want)
		}
	}
	if err := l.SetSummary("o/app", 99, "nobody"); err != nil {
		t.Fatalf("unknown request must not error: %v", err)
	}
	if got := l.Summary("o/app", 99); got != "" {
		t.Fatalf("unknown request: got %q", got)
	}
}

// R2/R4: a run log made before this change (no summary column) opens, keeps its rows, gains the
// column with an empty default, and opens again.
func TestOldRunLogOpensAndGainsSummary(t *testing.T) {
	dir := t.TempDir()
	db, err := sql.Open("sqlite", filepath.Join(dir, "factory.db"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`CREATE TABLE requests (
  issue_repo TEXT NOT NULL, issue INTEGER NOT NULL, app TEXT NOT NULL, url TEXT, title TEXT, kind TEXT,
  rework_of TEXT, estimate_hours REAL, estimate_reasoning TEXT, created_at TEXT NOT NULL, approved_at TEXT,
  first_pr_at TEXT, merged_at TEXT, outcome TEXT NOT NULL DEFAULT 'open', PRIMARY KEY (issue_repo, issue));
INSERT INTO requests (issue_repo, issue, app, title, created_at, outcome) VALUES ('o/app', 5, 'a', 'Old one', '2026-01-01T00:00:00Z', 'merged');`)
	if err != nil {
		t.Fatal(err)
	}
	db.Close()

	for i := 0; i < 2; i++ { // opening twice is fine
		l, err := Open(dir, "s")
		if err != nil {
			t.Fatalf("open #%d: %v", i+1, err)
		}
		if got := l.RequestTitle("o/app", 5); got != "Old one" {
			t.Fatalf("row lost: title %q", got)
		}
		if got := l.Summary("o/app", 5); i == 0 && got != "" {
			t.Fatalf("old row summary: want empty, got %q", got)
		}
		if err := l.SetSummary("o/app", 5, "Now it has one."); err != nil {
			t.Fatal(err)
		}
		l.Close()
	}
	l, err := Open(dir, "s")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if got := l.Summary("o/app", 5); got != "Now it has one." {
		t.Fatalf("summary lost across reopen: %q", got)
	}
}
