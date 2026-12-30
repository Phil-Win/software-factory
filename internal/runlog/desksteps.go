package runlog

import (
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

// Desk steps: the admin desk's read and browser after-merging steps, which the factory checks itself after a
// merge (auto_checks). One run row per merged request, one row per step, an append-only row per try, and one
// result per step that is never edited. Evidence and screenshots are files in the data folder; the rows hold
// their names only.
const deskStepsSchema = `
CREATE TABLE IF NOT EXISTS desk_step_runs (
  issue_repo TEXT NOT NULL, issue INTEGER NOT NULL,
  app_key TEXT NOT NULL DEFAULT '', channel TEXT NOT NULL DEFAULT '', thread_ts TEXT NOT NULL DEFAULT '',
  merged_at TEXT NOT NULL, merges TEXT NOT NULL DEFAULT '{}',
  requirements TEXT NOT NULL DEFAULT '',
  other_steps INTEGER NOT NULL DEFAULT 0,
  closed_at TEXT NOT NULL DEFAULT '',
  PRIMARY KEY (issue_repo, issue));
CREATE TABLE IF NOT EXISTS desk_steps (
  issue_repo TEXT NOT NULL, issue INTEGER NOT NULL, part TEXT NOT NULL, idx INTEGER NOT NULL,
  access TEXT NOT NULL, who TEXT NOT NULL, text TEXT NOT NULL, check_line TEXT NOT NULL DEFAULT '',
  timing TEXT NOT NULL DEFAULT '', due_at TEXT NOT NULL DEFAULT '',
  plan TEXT NOT NULL DEFAULT '',
  posted_at TEXT NOT NULL DEFAULT '',
  PRIMARY KEY (issue_repo, issue, part, idx));
CREATE TABLE IF NOT EXISTS desk_step_tries (
  issue_repo TEXT NOT NULL, issue INTEGER NOT NULL, part TEXT NOT NULL, idx INTEGER NOT NULL,
  n INTEGER NOT NULL, at TEXT NOT NULL, outcome TEXT NOT NULL,
  note TEXT NOT NULL DEFAULT '',
  PRIMARY KEY (issue_repo, issue, part, idx, n));
CREATE TABLE IF NOT EXISTS desk_step_results (
  issue_repo TEXT NOT NULL, issue INTEGER NOT NULL, part TEXT NOT NULL, idx INTEGER NOT NULL,
  outcome TEXT NOT NULL,
  reason TEXT NOT NULL DEFAULT '', saw TEXT NOT NULL DEFAULT '', question TEXT NOT NULL DEFAULT '',
  evidence TEXT NOT NULL DEFAULT '', screenshot TEXT NOT NULL DEFAULT '',
  tries INTEGER NOT NULL DEFAULT 0, at TEXT NOT NULL,
  PRIMARY KEY (issue_repo, issue, part, idx));
CREATE TABLE IF NOT EXISTS desk_live (
  issue_repo TEXT NOT NULL, issue INTEGER NOT NULL, repo TEXT NOT NULL, reported TEXT NOT NULL DEFAULT '',
  at TEXT NOT NULL, PRIMARY KEY (issue_repo, issue, repo));
CREATE TABLE IF NOT EXISTS desk_summaries (slot TEXT PRIMARY KEY, posted_at TEXT NOT NULL);
`

// How a try of a desk step ended.
const (
	TryNotYet  = "not_yet" // the result wasn't there yet: tried again later
	TrySettled = "settled" // it gave the step its result
)

// DeskRun is a merged request whose desk steps the factory checks.
type DeskRun struct {
	IssueRepo    string
	Issue        int
	AppKey       string
	Channel      string
	ThreadTS     string
	MergedAt     time.Time
	Merges       map[string]string // repo folder -> merge commit
	Requirements string            // requirements.md as it was at the merge
	OtherSteps   int               // after-merging steps the factory doesn't take
	ClosedAt     time.Time         // zero until the "all passed" line is posted
}

// DeskStep is one desk step. Due is zero for an "After <event>" step, which is never run.
type DeskStep struct {
	IssueRepo string
	Issue     int
	Part      string
	Idx       int
	Access    string
	Who       string
	Text      string
	Check     string
	Timing    string
	Due       time.Time
	Plan      string // JSON, set on the first try
	PostedAt  time.Time
}

// DeskTry is one try of a step.
type DeskTry struct {
	N       int
	At      time.Time
	Outcome string // TryNotYet | TrySettled
	Note    string
}

// DeskResult is a step's result.
type DeskResult struct {
	IssueRepo  string
	Issue      int
	Part       string
	Idx        int
	Outcome    string // passed | failed | needs_phil
	Reason     string
	Saw        string
	Question   string
	Evidence   string // file name under the data folder
	Screenshot string // file name under the data folder
	Tries      int
	At         time.Time
}

func pt(s string) time.Time {
	if s == "" {
		return time.Time{}
	}
	t, _ := time.Parse(time.RFC3339, s)
	return t
}

func tsOrEmpty(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return ts(t)
}

// StartDeskSteps saves a run and its steps. What was saved before is kept.
func (l *Log) StartDeskSteps(run DeskRun, steps []DeskStep) error {
	merges, err := json.Marshal(run.Merges)
	if err != nil {
		return err
	}
	tx, err := l.db.Begin()
	if err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT OR IGNORE INTO desk_step_runs (issue_repo, issue, app_key, channel, thread_ts, merged_at, merges, requirements, other_steps)
		VALUES (?,?,?,?,?,?,?,?,?)`, run.IssueRepo, run.Issue, run.AppKey, run.Channel, run.ThreadTS, ts(run.MergedAt), string(merges),
		run.Requirements, run.OtherSteps); err != nil {
		tx.Rollback()
		return err
	}
	for _, s := range steps {
		if _, err := tx.Exec(`INSERT OR IGNORE INTO desk_steps (issue_repo, issue, part, idx, access, who, text, check_line, timing, due_at)
			VALUES (?,?,?,?,?,?,?,?,?,?)`, run.IssueRepo, run.Issue, s.Part, s.Idx, s.Access, s.Who, s.Text, s.Check, s.Timing,
			tsOrEmpty(s.Due)); err != nil {
			tx.Rollback()
			return err
		}
	}
	return tx.Commit()
}

const deskRunCols = `issue_repo, issue, app_key, channel, thread_ts, merged_at, merges, requirements, other_steps, closed_at`

// DeskRun returns a request's run, if it has one.
func (l *Log) DeskRun(issueRepo string, issue int) (DeskRun, bool, error) {
	var r DeskRun
	var merged, merges, closed string
	err := l.db.QueryRow(`SELECT `+deskRunCols+` FROM desk_step_runs WHERE issue_repo=? AND issue=?`, issueRepo, issue).Scan(
		&r.IssueRepo, &r.Issue, &r.AppKey, &r.Channel, &r.ThreadTS, &merged, &merges, &r.Requirements, &r.OtherSteps, &closed)
	if errors.Is(err, sql.ErrNoRows) {
		return r, false, nil
	}
	if err != nil {
		return r, false, err
	}
	r.MergedAt, r.ClosedAt = pt(merged), pt(closed)
	_ = json.Unmarshal([]byte(merges), &r.Merges)
	return r, true, nil
}

const deskStepCols = `issue_repo, issue, part, idx, access, who, text, check_line, timing, due_at, plan, posted_at`

func (l *Log) deskSteps(where string, args ...any) ([]DeskStep, error) {
	rows, err := l.db.Query(`SELECT `+deskStepCols+` FROM desk_steps s WHERE `+where+` ORDER BY issue_repo, issue, part, idx`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []DeskStep
	for rows.Next() {
		var s DeskStep
		var due, posted string
		if err := rows.Scan(&s.IssueRepo, &s.Issue, &s.Part, &s.Idx, &s.Access, &s.Who, &s.Text, &s.Check, &s.Timing, &due, &s.Plan, &posted); err != nil {
			return nil, err
		}
		s.Due, s.PostedAt = pt(due), pt(posted)
		out = append(out, s)
	}
	return out, rows.Err()
}

// OpenDeskSteps lists the steps without a result, in order.
func (l *Log) OpenDeskSteps() ([]DeskStep, error) {
	return l.deskSteps(`NOT EXISTS (SELECT 1 FROM desk_step_results r WHERE r.issue_repo=s.issue_repo AND r.issue=s.issue AND r.part=s.part AND r.idx=s.idx)`)
}

// DeskSteps lists a request's steps in order.
func (l *Log) DeskSteps(issueRepo string, issue int) ([]DeskStep, error) {
	return l.deskSteps(`issue_repo=? AND issue=?`, issueRepo, issue)
}

// SetDeskPlan saves a step's plan, once.
func (l *Log) SetDeskPlan(s DeskStep, plan string) error {
	_, err := l.db.Exec(`UPDATE desk_steps SET plan=? WHERE issue_repo=? AND issue=? AND part=? AND idx=? AND plan=''`,
		plan, s.IssueRepo, s.Issue, s.Part, s.Idx)
	return err
}

// AddDeskTry appends a try. A second try with the same number is a no-op.
func (l *Log) AddDeskTry(s DeskStep, t DeskTry) error {
	_, err := l.db.Exec(`INSERT OR IGNORE INTO desk_step_tries (issue_repo, issue, part, idx, n, at, outcome, note) VALUES (?,?,?,?,?,?,?,?)`,
		s.IssueRepo, s.Issue, s.Part, s.Idx, t.N, ts(t.At), t.Outcome, t.Note)
	return err
}

// DeskTries lists a step's tries in order.
func (l *Log) DeskTries(s DeskStep) ([]DeskTry, error) {
	rows, err := l.db.Query(`SELECT n, at, outcome, note FROM desk_step_tries WHERE issue_repo=? AND issue=? AND part=? AND idx=? ORDER BY n`,
		s.IssueRepo, s.Issue, s.Part, s.Idx)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []DeskTry
	for rows.Next() {
		var t DeskTry
		var at string
		if err := rows.Scan(&t.N, &at, &t.Outcome, &t.Note); err != nil {
			return nil, err
		}
		t.At = pt(at)
		out = append(out, t)
	}
	return out, rows.Err()
}

// RecordDeskResult saves a step's result. A result is never edited: false when the step already had one.
func (l *Log) RecordDeskResult(r DeskResult) (bool, error) {
	if r.At.IsZero() {
		r.At = time.Now()
	}
	res, err := l.db.Exec(`INSERT OR IGNORE INTO desk_step_results (issue_repo, issue, part, idx, outcome, reason, saw, question, evidence, screenshot, tries, at)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?)`, r.IssueRepo, r.Issue, r.Part, r.Idx, r.Outcome, r.Reason, r.Saw, r.Question, r.Evidence,
		r.Screenshot, r.Tries, ts(r.At))
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

func (l *Log) deskResults(where string, args ...any) ([]DeskResult, error) {
	rows, err := l.db.Query(`SELECT r.issue_repo, r.issue, r.part, r.idx, r.outcome, r.reason, r.saw, r.question, r.evidence, r.screenshot, r.tries, r.at
		FROM desk_step_results r WHERE `+where+` ORDER BY r.at, r.issue_repo, r.issue, r.part, r.idx`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []DeskResult
	for rows.Next() {
		var r DeskResult
		var at string
		if err := rows.Scan(&r.IssueRepo, &r.Issue, &r.Part, &r.Idx, &r.Outcome, &r.Reason, &r.Saw, &r.Question, &r.Evidence, &r.Screenshot, &r.Tries, &at); err != nil {
			return nil, err
		}
		r.At = pt(at)
		out = append(out, r)
	}
	return out, rows.Err()
}

// DeskResults lists a request's results.
func (l *Log) DeskResults(issueRepo string, issue int) ([]DeskResult, error) {
	return l.deskResults(`r.issue_repo=? AND r.issue=?`, issueRepo, issue)
}

// UnpostedDeskResults lists the results whose step isn't marked posted yet.
func (l *Log) UnpostedDeskResults() ([]DeskResult, error) {
	return l.deskResults(`EXISTS (SELECT 1 FROM desk_steps s WHERE s.issue_repo=r.issue_repo AND s.issue=r.issue AND s.part=r.part AND s.idx=r.idx AND s.posted_at='')`)
}

// FailedDeskResults lists every failed result (the fix requests are opened from these).
func (l *Log) FailedDeskResults() ([]DeskResult, error) {
	return l.deskResults(`r.outcome='failed'`)
}

// DeskResultsBetween lists the results saved in [from, to).
func (l *Log) DeskResultsBetween(from, to time.Time) ([]DeskResult, error) {
	return l.deskResults(`r.at >= ? AND r.at < ?`, ts(from), ts(to))
}

// MarkDeskPosted claims a step's result post. False: it was already posted.
func (l *Log) MarkDeskPosted(r DeskResult) (bool, error) {
	res, err := l.db.Exec(`UPDATE desk_steps SET posted_at=? WHERE issue_repo=? AND issue=? AND part=? AND idx=? AND posted_at=''`,
		ts(time.Now()), r.IssueRepo, r.Issue, r.Part, r.Idx)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// MarkDeskClosed claims a run's "all passed" line. False: it was already posted.
func (l *Log) MarkDeskClosed(issueRepo string, issue int) (bool, error) {
	res, err := l.db.Exec(`UPDATE desk_step_runs SET closed_at=? WHERE issue_repo=? AND issue=? AND closed_at=''`, ts(time.Now()), issueRepo, issue)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// DeskLive reports whether a repo was confirmed live for a request's desk steps.
func (l *Log) DeskLive(issueRepo string, issue int, repo string) (bool, error) {
	var n int
	err := l.db.QueryRow(`SELECT count(*) FROM desk_live WHERE issue_repo=? AND issue=? AND repo=?`, issueRepo, issue, repo).Scan(&n)
	return n > 0, err
}

// RecordDeskLive saves that a repo was confirmed live. A second write is a no-op.
func (l *Log) RecordDeskLive(issueRepo string, issue int, repo, reported string, at time.Time) error {
	_, err := l.db.Exec(`INSERT OR IGNORE INTO desk_live (issue_repo, issue, repo, reported, at) VALUES (?,?,?,?,?)`, issueRepo, issue, repo, reported, ts(at))
	return err
}

// ClaimSummary claims a weekly summary's slot before it's posted. False: it's claimed already.
func (l *Log) ClaimSummary(slot string) (bool, error) {
	res, err := l.db.Exec(`INSERT OR IGNORE INTO desk_summaries (slot, posted_at) VALUES (?,?)`, slot, ts(time.Now()))
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// ReleaseSummary drops a slot's claim after its post failed, so it's tried again.
func (l *Log) ReleaseSummary(slot string) error {
	_, err := l.db.Exec(`DELETE FROM desk_summaries WHERE slot=?`, slot)
	return err
}
