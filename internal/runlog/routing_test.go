package runlog

// Acceptance tests for change 2026-12-24 (agree the web address): R7 storage, R8 once-only mark.

import (
	"database/sql"
	"path/filepath"
	"testing"

	_ "modernc.org/sqlite"
)

func TestRoutingRoundTripAndRestart(t *testing.T) {
	dir := t.TempDir()
	l, err := Open(dir, "s")
	if err != nil {
		t.Fatal(err)
	}
	if got, err := l.Routing("o/r", 1); err != nil || got != "" {
		t.Fatalf("no row: got %q, %v", got, err)
	}
	if err := l.SetRouting("o/r", 1, `[{"address":"a.example.com"}]`); err != nil {
		t.Fatal(err)
	}
	if err := l.SetRouting("o/r", 1, `[{"address":"b.example.com"}]`); err != nil { // replaces
		t.Fatal(err)
	}
	if got, _ := l.Routing("o/r", 1); got != `[{"address":"b.example.com"}]` {
		t.Fatalf("R7: round trip: %q", got)
	}
	if got, _ := l.Routing("o/r", 2); got != "" {
		t.Fatalf("other issue: %q", got)
	}
	l.Close()

	l2, err := Open(dir, "s") // a restart
	if err != nil {
		t.Fatal(err)
	}
	defer l2.Close()
	if got, _ := l2.Routing("o/r", 1); got != `[{"address":"b.example.com"}]` {
		t.Fatalf("R7: not there after reopen: %q", got)
	}
}

func TestMarkRoutingPostedOnce(t *testing.T) {
	l, err := Open(t.TempDir(), "s")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	l.SetRouting("o/r", 1, `[]`)
	if ok, err := l.MarkRoutingPosted("o/r", 1); err != nil || !ok {
		t.Fatalf("first mark: %v %v", ok, err)
	}
	if ok, _ := l.MarkRoutingPosted("o/r", 1); ok {
		t.Fatal("R8: second mark must be false (post once)")
	}
	// Saving again (e.g. a late final check) keeps the posted mark.
	l.SetRouting("o/r", 1, `[{"address":"a.example.com"}]`)
	if ok, _ := l.MarkRoutingPosted("o/r", 1); ok {
		t.Fatal("SetRouting must keep posted_at")
	}
}

// A run log made before the routing table gets it added on open, and keeps its other data.
func TestOpenAddsRoutingTable(t *testing.T) {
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
	if _, err := db.Exec(`DROP TABLE routing`); err != nil {
		t.Fatalf("routing table should exist after Open: %v", err)
	}
	db.Close()
	l, err = Open(dir, "s")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if err := l.SetRouting("o/r", 1, `[]`); err != nil {
		t.Fatalf("table not re-created: %v", err)
	}
}
