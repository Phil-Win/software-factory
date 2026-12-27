package runlog

import (
	"database/sql"
	"path/filepath"
	"testing"
	"time"
)

// One check page, R11, R16, R17, R19: checklists.owner_steps and the presses table, both additive. Made-up data only.

const oldChecklists = `CREATE TABLE checklists (
  issue_repo TEXT NOT NULL, issue INTEGER NOT NULL, channel TEXT NOT NULL DEFAULT '', thread_ts TEXT NOT NULL DEFAULT '',
  steps TEXT NOT NULL DEFAULT '', state TEXT NOT NULL DEFAULT '', followup TEXT NOT NULL DEFAULT '', updated_at TEXT NOT NULL,
  PRIMARY KEY (issue_repo, issue));`

func TestOwnerStepsColumnIsAddedToAnOldRunLogWithoutLosingRows(t *testing.T) {
	dir := t.TempDir()
	db, err := sql.Open("sqlite", filepath.Join(dir, "factory.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(oldChecklists); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO checklists (issue_repo, issue, channel, thread_ts, steps, state, updated_at) VALUES ('o/app', 1, 'C1', '1.1', '[{"do":"a"}]', 'pending', 'x')`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	for i := 0; i < 2; i++ { // opening twice is fine
		l, err := Open(dir, "s")
		if err != nil {
			t.Fatal(err)
		}
		k, ok, err := l.Checklist("o/app", 1)
		if err != nil || !ok || k.Steps != `[{"do":"a"}]` || k.State != CheckPending || k.OwnerSteps != "" {
			t.Fatalf("row after upgrade %d: %+v %v %v", i, k, ok, err)
		}
		l.Close()
	}
}

func TestSetStepsSavesBothAndKeepsTheState(t *testing.T) {
	l, err := Open(t.TempDir(), "s")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	now := time.Now()
	l.AddRequest("a", "o/app", 1, "https://github.com/o/app/issues/1", "One", now)
	l.Merged("o/app", 1, now)
	if err := l.AskCheck("o/app", 1, "C1", "1.1", CheckPending); err != nil {
		t.Fatal(err)
	}
	if err := l.SetSteps("o/app", 1, `[{"do":"a"},{"do":"b"}]`, `[{"do":"a"}]`); err != nil {
		t.Fatal(err)
	}
	k, _, _ := l.Checklist("o/app", 1)
	if k.Steps != `[{"do":"a"},{"do":"b"}]` || k.OwnerSteps != `[{"do":"a"}]` || k.State != CheckPending {
		t.Fatalf("%+v", k)
	}
	if err := l.SetSteps("o/app", 1, "", ""); err != nil { // "none written" replaces an earlier version
		t.Fatal(err)
	}
	if k, _, _ = l.Checklist("o/app", 1); k.Steps != "" || k.OwnerSteps != "" {
		t.Fatalf("%+v", k)
	}
}

func TestChecklistsWithoutOwnerStepsAreFoundAndFilled(t *testing.T) {
	l, err := Open(t.TempDir(), "s")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	l.SetSteps("o/app", 1, `[{"do":"a"}]`, "")
	l.SetSteps("o/app", 2, `[{"do":"b"}]`, `[{"do":"b"}]`)
	l.SetSteps("o/app", 3, "", "")
	got, err := l.ChecklistsWithoutOwnerSteps()
	if err != nil || len(got) != 2 {
		t.Fatalf("%+v %v", got, err)
	}
	if err := l.SetOwnerSteps("o/app", 1, `[{"do":"a"}]`); err != nil {
		t.Fatal(err)
	}
	if err := l.SetOwnerSteps("o/app", 3, "[]"); err != nil { // "[]" means worked out: nothing for the owner
		t.Fatal(err)
	}
	if got, _ = l.ChecklistsWithoutOwnerSteps(); len(got) != 0 {
		t.Fatalf("still without: %+v", got)
	}
	if k, _, _ := l.Checklist("o/app", 1); k.OwnerSteps != `[{"do":"a"}]` || k.Steps != `[{"do":"a"}]` {
		t.Fatalf("%+v", k)
	}
}

func TestRecordPressOncePerID(t *testing.T) {
	l, err := Open(t.TempDir(), "s")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	id := "0123456789abcdef0123456789abcdef"
	if _, ok, err := l.PressResult(id); err != nil || ok {
		t.Fatalf("before: %v %v", ok, err)
	}
	first := PressRecord{ID: id, IssueRepo: "o/app", Issue: 1, Kind: "works", Outcome: "done", State: CheckWorks}
	if ok, err := l.RecordPress(first); err != nil || !ok {
		t.Fatalf("first: %v %v", ok, err)
	}
	second := first
	second.Outcome, second.State = "already_answered", CheckFixing
	if ok, err := l.RecordPress(second); err != nil || ok {
		t.Fatalf("second: %v %v", ok, err)
	}
	got, ok, err := l.PressResult(id)
	if err != nil || !ok || got.Outcome != "done" || got.State != CheckWorks || got.Kind != "works" || got.IssueRepo != "o/app" || got.Issue != 1 {
		t.Fatalf("%+v %v %v", got, ok, err)
	}
	if ok, _ := l.RecordPress(PressRecord{ID: id[:31] + "0", Kind: "wrong", Outcome: "refused", Reason: "not_owner"}); !ok {
		t.Fatal("another id was refused")
	}
	if r, _, _ := l.PressResult(id[:31] + "0"); r.Reason != "not_owner" {
		t.Fatalf("%+v", r)
	}
}
