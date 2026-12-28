package runlog

import (
	"database/sql"
	"errors"
	"time"
)

// A checklist is how to check a request once it's live: the steps the business analyst wrote with
// the final check, and where the person got to with them. The steps are stored as JSON; the factory
// package owns their shape.
const checklistSchema = `
CREATE TABLE IF NOT EXISTS checklists (
  issue_repo TEXT NOT NULL,
  issue INTEGER NOT NULL,
  channel TEXT NOT NULL DEFAULT '',
  thread_ts TEXT NOT NULL DEFAULT '',
  steps TEXT NOT NULL DEFAULT '',
  state TEXT NOT NULL DEFAULT '',
  followup TEXT NOT NULL DEFAULT '',
  updated_at TEXT NOT NULL,
  PRIMARY KEY (issue_repo, issue)
);
CREATE INDEX IF NOT EXISTS checklists_thread ON checklists(channel, thread_ts);
CREATE TABLE IF NOT EXISTS presses (
  id TEXT PRIMARY KEY,
  issue_repo TEXT NOT NULL DEFAULT '',
  issue INTEGER NOT NULL DEFAULT 0,
  kind TEXT NOT NULL DEFAULT '',
  outcome TEXT NOT NULL DEFAULT '',
  state TEXT NOT NULL DEFAULT '',
  reason TEXT NOT NULL DEFAULT '',
  fix_url TEXT NOT NULL DEFAULT '',
  at TEXT NOT NULL
);
`

// Where a checklist stands.
const (
	CheckNone    = ""        // not merged yet, or merged before checklists existed
	CheckPending = "pending" // merged, waiting for the person to check it
	CheckWorks   = "works"   // checked: it works
	CheckWrong   = "wrong"   // checked: something's wrong; waiting to hear what
	CheckFixing  = "fixing"  // a follow-up request was opened for what's wrong
	// CheckNotNeeded: merged, and none of its steps needs the owner's eyes (only host work or what
	// tests prove). It never waits and is never marked as checked.
	CheckNotNeeded = "not_needed"
	// CheckChecking: merged, and the factory checks some steps itself first (auto_checks). Nothing waits on
	// the person yet; it moves to CheckPending or CheckNotNeeded once the results are posted.
	CheckChecking = "checking"
)

// Checklist is one request's checklist.
type Checklist struct {
	IssueRepo string
	Issue     int
	Channel   string
	ThreadTS  string
	Steps     string // JSON; "" when none were written
	State     string
	Followup  string // the fix's issue URL, once state is CheckFixing
	// OwnerSteps is JSON: the steps the owner is shown (the factory decides which). "" when not worked out yet
	// (saved before this existed), "[]" when there are none.
	OwnerSteps string
}

// SetSteps saves a request's steps and the ones its owner is shown, replacing earlier ones. Its state is kept.
func (l *Log) SetSteps(issueRepo string, issue int, steps, ownerSteps string) error {
	_, err := l.db.Exec(`INSERT INTO checklists (issue_repo, issue, steps, owner_steps, updated_at) VALUES (?,?,?,?,?)
		ON CONFLICT (issue_repo, issue) DO UPDATE SET steps=excluded.steps, owner_steps=excluded.owner_steps, updated_at=excluded.updated_at`,
		issueRepo, issue, steps, ownerSteps, ts(time.Now()))
	return err
}

// SetOwnerSteps saves the steps a request's owner is shown, for a checklist saved before they were stored.
func (l *Log) SetOwnerSteps(issueRepo string, issue int, ownerSteps string) error {
	_, err := l.db.Exec(`UPDATE checklists SET owner_steps=? WHERE issue_repo=? AND issue=?`, ownerSteps, issueRepo, issue)
	return err
}

// ChecklistsWithoutOwnerSteps lists the checklists whose owner steps aren't worked out yet.
func (l *Log) ChecklistsWithoutOwnerSteps() ([]Checklist, error) {
	rows, err := l.db.Query(`SELECT ` + checklistCols + ` FROM checklists WHERE owner_steps=''`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Checklist
	for rows.Next() {
		var k Checklist
		if err := rows.Scan(&k.IssueRepo, &k.Issue, &k.Channel, &k.ThreadTS, &k.Steps, &k.State, &k.Followup, &k.OwnerSteps); err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

// AskCheck records a merged request's thread, so its buttons and replies still work after a restart
// (a merged request isn't loaded again), and puts it in state: CheckPending to wait for a check, or
// CheckNotNeeded. A checklist that already has a state keeps it.
func (l *Log) AskCheck(issueRepo string, issue int, channel, threadTS, state string) error {
	_, err := l.db.Exec(`INSERT INTO checklists (issue_repo, issue, channel, thread_ts, state, updated_at) VALUES (?,?,?,?,?,?)
		ON CONFLICT (issue_repo, issue) DO UPDATE SET channel=excluded.channel, thread_ts=excluded.thread_ts,
		state=CASE WHEN state='' THEN excluded.state ELSE state END, updated_at=excluded.updated_at`,
		issueRepo, issue, channel, threadTS, state, ts(time.Now()))
	return err
}

const checklistCols = `issue_repo, issue, channel, thread_ts, steps, state, followup, owner_steps`

func (l *Log) checklist(where string, args ...any) (Checklist, bool, error) {
	var k Checklist
	err := l.db.QueryRow(`SELECT `+checklistCols+` FROM checklists WHERE `+where, args...).
		Scan(&k.IssueRepo, &k.Issue, &k.Channel, &k.ThreadTS, &k.Steps, &k.State, &k.Followup, &k.OwnerSteps)
	if errors.Is(err, sql.ErrNoRows) {
		return k, false, nil
	}
	return k, err == nil, err
}

// Checklist returns a request's checklist, if it has one.
func (l *Log) Checklist(issueRepo string, issue int) (Checklist, bool, error) {
	return l.checklist(`issue_repo=? AND issue=?`, issueRepo, issue)
}

// ChecklistByThread returns the checklist of the merged request in a Slack thread, if any.
func (l *Log) ChecklistByThread(channel, threadTS string) (Checklist, bool, error) {
	return l.checklist(`channel=? AND thread_ts=? AND state<>'' ORDER BY updated_at DESC LIMIT 1`, channel, threadTS)
}

// MoveCheck changes a checklist from state from to state to. False: it was no longer in from (a
// second click, say), and nothing changed.
func (l *Log) MoveCheck(issueRepo string, issue int, from, to string) (bool, error) {
	res, err := l.db.Exec(`UPDATE checklists SET state=?, updated_at=? WHERE issue_repo=? AND issue=? AND state=?`,
		to, ts(time.Now()), issueRepo, issue, from)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// SetFollowup records the request opened to fix what was wrong.
func (l *Log) SetFollowup(issueRepo string, issue int, url string) error {
	_, err := l.db.Exec(`UPDATE checklists SET followup=? WHERE issue_repo=? AND issue=?`, url, issueRepo, issue)
	return err
}

// Unchecked lists the merged requests still waiting to be checked, or waiting to hear what's wrong,
// newest first.
func (l *Log) Unchecked() ([]MergedRequest, error) {
	return l.merged(`k.state IN ('pending','wrong')`)
}

// PressRecord is what became of one press from another page (no account, no text).
type PressRecord struct {
	ID        string
	IssueRepo string
	Issue     int
	Kind      string // works | wrong
	Outcome   string // done | already_answered | refused
	State     string // the check's state after it
	Reason    string // refused: not_owner | not_waiting | malformed | fix_failed
	FixURL    string
	At        time.Time
}

// RecordPress saves a press's outcome. False: that press id was recorded already, and nothing changed.
func (l *Log) RecordPress(p PressRecord) (bool, error) {
	if p.At.IsZero() {
		p.At = time.Now()
	}
	res, err := l.db.Exec(`INSERT OR IGNORE INTO presses (id, issue_repo, issue, kind, outcome, state, reason, fix_url, at) VALUES (?,?,?,?,?,?,?,?,?)`,
		p.ID, p.IssueRepo, p.Issue, p.Kind, p.Outcome, p.State, p.Reason, p.FixURL, ts(p.At))
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// PressResult returns a recorded press, if there is one.
func (l *Log) PressResult(id string) (PressRecord, bool, error) {
	var p PressRecord
	var at string
	err := l.db.QueryRow(`SELECT id, issue_repo, issue, kind, outcome, state, reason, fix_url, at FROM presses WHERE id=?`, id).
		Scan(&p.ID, &p.IssueRepo, &p.Issue, &p.Kind, &p.Outcome, &p.State, &p.Reason, &p.FixURL, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return p, false, nil
	}
	if err != nil {
		return p, false, err
	}
	p.At, _ = time.Parse(time.RFC3339Nano, at)
	return p, true, nil
}
