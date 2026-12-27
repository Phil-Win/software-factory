package runlog

import (
	"database/sql"
	"time"
)

// The ledger: one row per request (what it was, when it moved) and an event log of who acted on
// it. Events record only the kind of action and when, never message text.
const ledgerSchema = `
CREATE TABLE IF NOT EXISTS requests (
  issue_repo TEXT NOT NULL,
  issue INTEGER NOT NULL,
  app TEXT NOT NULL,
  url TEXT,
  title TEXT,
  kind TEXT,
  rework_of TEXT,
  estimate_hours REAL,
  estimate_reasoning TEXT,
  created_at TEXT NOT NULL,
  approved_at TEXT,
  first_pr_at TEXT,
  merged_at TEXT,
  outcome TEXT NOT NULL DEFAULT 'open',
  summary TEXT NOT NULL DEFAULT '',
  PRIMARY KEY (issue_repo, issue)
);
CREATE TABLE IF NOT EXISTS events (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  issue_repo TEXT NOT NULL,
  issue INTEGER NOT NULL,
  actor TEXT NOT NULL,
  kind TEXT NOT NULL,
  at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS events_issue ON events(issue_repo, issue);
`

// Actors for Event.
const (
	ActorOwner   = "owner"   // a person: request, answer, approve, changes, note, review, retry, close, check_works, check_wrong
	ActorFactory = "factory" // the coordinator: stage:<stage>, usage-limit (a run hit the Claude usage limit), resume; rewrite-checks: steps-rewritten, steps-not-needed, steps-folded
)

// AddRequest records a new request. It keeps an existing row (a restart re-adds open requests).
func (l *Log) AddRequest(app, issueRepo string, issue int, url, title string, created time.Time) error {
	_, err := l.db.Exec(`INSERT OR IGNORE INTO requests (issue_repo, issue, app, url, title, created_at) VALUES (?,?,?,?,?,?)`,
		issueRepo, issue, app, url, title, ts(created))
	return err
}

func (l *Log) SetRequestTitle(issueRepo string, issue int, title string) error {
	_, err := l.db.Exec(`UPDATE requests SET title=? WHERE issue_repo=? AND issue=?`, title, issueRepo, issue)
	return err
}

// RequestTitle returns a request's title, or "".
func (l *Log) RequestTitle(issueRepo string, issue int) string {
	var t sql.NullString
	_ = l.db.QueryRow(`SELECT title FROM requests WHERE issue_repo=? AND issue=?`, issueRepo, issue).Scan(&t)
	return t.String
}

// SetSummary saves the business analyst's one-line summary of a request (what changes for the
// person who asked). An empty summary never clears a saved one.
func (l *Log) SetSummary(issueRepo string, issue int, summary string) error {
	if summary == "" {
		return nil
	}
	_, err := l.db.Exec(`UPDATE requests SET summary=? WHERE issue_repo=? AND issue=?`, summary, issueRepo, issue)
	return err
}

// Summary returns a request's summary, or "".
func (l *Log) Summary(issueRepo string, issue int) string {
	var s sql.NullString
	_ = l.db.QueryRow(`SELECT summary FROM requests WHERE issue_repo=? AND issue=?`, issueRepo, issue).Scan(&s)
	return s.String
}

// RequestOutcome returns a request's outcome, or "" when there's no such request.
func (l *Log) RequestOutcome(issueRepo string, issue int) string {
	var o sql.NullString
	_ = l.db.QueryRow(`SELECT outcome FROM requests WHERE issue_repo=? AND issue=?`, issueRepo, issue).Scan(&o)
	return o.String
}

// Plan records the business analyst's classification and up-front estimate. It is locked once the
// requirements are approved, so it can't drift toward what the build turned out to cost.
func (l *Log) Plan(issueRepo string, issue int, kind, reworkOf string, hours float64, reasoning string) error {
	_, err := l.db.Exec(`UPDATE requests SET kind=?, rework_of=?, estimate_hours=?, estimate_reasoning=?
		WHERE issue_repo=? AND issue=? AND approved_at IS NULL`, kind, reworkOf, hours, reasoning, issueRepo, issue)
	return err
}

// UpfrontEstimate returns the business analyst's up-front estimate, if one was recorded.
func (l *Log) UpfrontEstimate(issueRepo string, issue int) (float64, bool) {
	var h sql.NullFloat64
	if err := l.db.QueryRow(`SELECT estimate_hours FROM requests WHERE issue_repo=? AND issue=?`, issueRepo, issue).Scan(&h); err != nil {
		return 0, false
	}
	return h.Float64, h.Valid
}

func (l *Log) Approved(issueRepo string, issue int, at time.Time) error {
	_, err := l.db.Exec(`UPDATE requests SET approved_at=? WHERE issue_repo=? AND issue=? AND approved_at IS NULL`, ts(at), issueRepo, issue)
	return err
}

// Merged closes a request as delivered.
func (l *Log) Merged(issueRepo string, issue int, at time.Time) error {
	_, err := l.db.Exec(`UPDATE requests SET merged_at=?, outcome='merged' WHERE issue_repo=? AND issue=?`, ts(at), issueRepo, issue)
	return err
}

// Request outcomes. A request is open until it merges, is split into new requests, or a person
// closes it without merging (`close` in its thread, or its issue closed on GitHub).
const (
	OutcomeOpen   = "open"
	OutcomeMerged = "merged"
	OutcomeSplit  = "split"
	OutcomeClosed = "closed"
)

// Outcome closes an open request with an outcome other than merged (see Merged).
func (l *Log) Outcome(issueRepo string, issue int, outcome string) error {
	_, err := l.db.Exec(`UPDATE requests SET outcome=? WHERE issue_repo=? AND issue=? AND outcome='open'`, outcome, issueRepo, issue)
	return err
}

// Event records that someone acted on a request (no message text).
func (l *Log) Event(issueRepo string, issue int, actor, kind string) error {
	_, err := l.db.Exec(`INSERT INTO events (issue_repo, issue, actor, kind, at) VALUES (?,?,?,?,?)`,
		issueRepo, issue, actor, kind, ts(time.Now()))
	return err
}

// Untracked lists requests that have runs but no ledger row (from before the ledger existed).
type Untracked struct {
	App, IssueRepo string
	Issue          int
}

func (l *Log) Untracked() ([]Untracked, error) {
	rows, err := l.db.Query(`SELECT DISTINCT r.app, r.issue_repo, r.issue FROM runs r
		LEFT JOIN requests q ON q.issue_repo=r.issue_repo AND q.issue=r.issue WHERE q.issue IS NULL ORDER BY r.issue_repo, r.issue`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Untracked
	for rows.Next() {
		var u Untracked
		if err := rows.Scan(&u.App, &u.IssueRepo, &u.Issue); err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// MergedRequest is a request that merged, for the status report and the "what shipped" answer.
type MergedRequest struct {
	IssueRepo string
	Issue     int
	App       string
	Title     string
	URL       string
	MergedAt  time.Time
	Check     string // its checklist's state; CheckNone for one merged before checklists existed
	Steps     string // its checklist's steps (JSON)
}

// MergedSince lists the requests merged at or after since, newest first.
func (l *Log) MergedSince(since time.Time) ([]MergedRequest, error) {
	return l.merged(`q.merged_at >= ?`, ts(since))
}

func (l *Log) merged(where string, args ...any) ([]MergedRequest, error) {
	rows, err := l.db.Query(`SELECT q.issue_repo, q.issue, q.app, COALESCE(q.title,''), COALESCE(q.url,''), q.merged_at,
		COALESCE(k.state,''), COALESCE(k.steps,'') FROM requests q
		LEFT JOIN checklists k ON k.issue_repo=q.issue_repo AND k.issue=q.issue
		WHERE q.outcome='merged' AND `+where+` ORDER BY q.merged_at DESC`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []MergedRequest
	for rows.Next() {
		var m MergedRequest
		var at string
		if err := rows.Scan(&m.IssueRepo, &m.Issue, &m.App, &m.Title, &m.URL, &at, &m.Check, &m.Steps); err != nil {
			return nil, err
		}
		m.MergedAt, _ = time.Parse(time.RFC3339, at)
		out = append(out, m)
	}
	return out, rows.Err()
}
