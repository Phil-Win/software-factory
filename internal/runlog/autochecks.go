package runlog

import (
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

// The factory's own checks after a merge (auto_checks). A run is planned once, when the request's last PR
// merges: its probes go in auto_checks. Whether each repo was confirmed live goes in auto_check_live, and
// each probe's result in auto_check_results, the moment it's known. Live rows and results are written once
// and never edited (INSERT OR IGNORE), so a restart runs only what has no result yet. The factory package
// owns the shape of a step.
const autoCheckSchema = `
CREATE TABLE IF NOT EXISTS auto_check_runs (
  issue_repo TEXT NOT NULL,
  issue INTEGER NOT NULL,
  channel TEXT NOT NULL DEFAULT '',
  thread_ts TEXT NOT NULL DEFAULT '',
  merged_at TEXT NOT NULL,
  merges TEXT NOT NULL DEFAULT '{}',
  started_at TEXT NOT NULL,
  posted_at TEXT NOT NULL DEFAULT '',
  PRIMARY KEY (issue_repo, issue)
);
CREATE TABLE IF NOT EXISTS auto_checks (
  issue_repo TEXT NOT NULL,
  issue INTEGER NOT NULL,
  idx INTEGER NOT NULL,
  repo TEXT NOT NULL,
  kind TEXT NOT NULL,
  step TEXT NOT NULL,
  PRIMARY KEY (issue_repo, issue, idx)
);
CREATE TABLE IF NOT EXISTS auto_check_live (
  issue_repo TEXT NOT NULL,
  issue INTEGER NOT NULL,
  repo TEXT NOT NULL,
  outcome TEXT NOT NULL,
  reason TEXT NOT NULL DEFAULT '',
  reported TEXT NOT NULL DEFAULT '',
  at TEXT NOT NULL,
  PRIMARY KEY (issue_repo, issue, repo)
);
CREATE TABLE IF NOT EXISTS auto_check_results (
  issue_repo TEXT NOT NULL,
  issue INTEGER NOT NULL,
  idx INTEGER NOT NULL,
  outcome TEXT NOT NULL,
  reason TEXT NOT NULL DEFAULT '',
  saw TEXT NOT NULL DEFAULT '',
  unsure TEXT NOT NULL DEFAULT '',
  guess TEXT NOT NULL DEFAULT '',
  evidence TEXT NOT NULL DEFAULT '',
  status INTEGER NOT NULL DEFAULT 0,
  screenshot TEXT NOT NULL DEFAULT '',
  at TEXT NOT NULL,
  PRIMARY KEY (issue_repo, issue, idx)
);
`

// Whether a repo was confirmed live.
const (
	LiveYes         = "live"
	LiveUnconfirmed = "unconfirmed"
)

// AutoRun is one request's run of the factory's own checks.
type AutoRun struct {
	IssueRepo string
	Issue     int
	Channel   string
	ThreadTS  string
	MergedAt  time.Time         // the live wait counts from here, so a restart doesn't extend it
	Merges    map[string]string // repo folder -> merge commit
	StartedAt time.Time
	PostedAt  time.Time // zero until the results and the person's check are posted
}

// AutoCheck is one planned probe: the step as JSON, with its probe.
type AutoCheck struct {
	Idx  int
	Repo string
	Kind string
	Step string
}

// AutoLive is whether one repo was confirmed live for a run.
type AutoLive struct {
	Repo     string
	Outcome  string // LiveYes | LiveUnconfirmed
	Reason   string
	Reported string // the commit the version address reported, if any
	At       time.Time
}

// AutoResult is one probe's result.
type AutoResult struct {
	Idx        int
	Outcome    string // passed | failed | needs_phil
	Reason     string
	Saw        string
	Unsure     string
	Guess      string
	Evidence   string
	Status     int
	Screenshot string // file name under the data folder, never the image
	At         time.Time
}

// StartAutoChecks saves a run and its probes. A run saved before keeps what it has.
func (l *Log) StartAutoChecks(run AutoRun, checks []AutoCheck) error {
	merges, err := json.Marshal(run.Merges)
	if err != nil {
		return err
	}
	if run.StartedAt.IsZero() {
		run.StartedAt = time.Now()
	}
	tx, err := l.db.Begin()
	if err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT OR IGNORE INTO auto_check_runs (issue_repo, issue, channel, thread_ts, merged_at, merges, started_at) VALUES (?,?,?,?,?,?,?)`,
		run.IssueRepo, run.Issue, run.Channel, run.ThreadTS, ts(run.MergedAt), string(merges), ts(run.StartedAt)); err != nil {
		tx.Rollback()
		return err
	}
	for _, c := range checks {
		if _, err := tx.Exec(`INSERT OR IGNORE INTO auto_checks (issue_repo, issue, idx, repo, kind, step) VALUES (?,?,?,?,?,?)`,
			run.IssueRepo, run.Issue, c.Idx, c.Repo, c.Kind, c.Step); err != nil {
			tx.Rollback()
			return err
		}
	}
	return tx.Commit()
}

const autoRunCols = `issue_repo, issue, channel, thread_ts, merged_at, merges, started_at, posted_at`

func scanAutoRun(s interface{ Scan(...any) error }) (AutoRun, error) {
	var r AutoRun
	var merged, merges, started, posted string
	if err := s.Scan(&r.IssueRepo, &r.Issue, &r.Channel, &r.ThreadTS, &merged, &merges, &started, &posted); err != nil {
		return r, err
	}
	r.MergedAt, _ = time.Parse(time.RFC3339, merged)
	r.StartedAt, _ = time.Parse(time.RFC3339, started)
	if posted != "" {
		r.PostedAt, _ = time.Parse(time.RFC3339, posted)
	}
	_ = json.Unmarshal([]byte(merges), &r.Merges)
	return r, nil
}

// AutoCheckRun returns a request's run, if it has one.
func (l *Log) AutoCheckRun(issueRepo string, issue int) (AutoRun, bool, error) {
	r, err := scanAutoRun(l.db.QueryRow(`SELECT `+autoRunCols+` FROM auto_check_runs WHERE issue_repo=? AND issue=?`, issueRepo, issue))
	if errors.Is(err, sql.ErrNoRows) {
		return r, false, nil
	}
	return r, err == nil, err
}

// OpenAutoCheckRuns lists the runs whose results aren't posted yet, oldest first.
func (l *Log) OpenAutoCheckRuns() ([]AutoRun, error) {
	rows, err := l.db.Query(`SELECT ` + autoRunCols + ` FROM auto_check_runs WHERE posted_at='' ORDER BY started_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AutoRun
	for rows.Next() {
		r, err := scanAutoRun(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// AutoChecks lists a run's probes in order.
func (l *Log) AutoChecks(issueRepo string, issue int) ([]AutoCheck, error) {
	rows, err := l.db.Query(`SELECT idx, repo, kind, step FROM auto_checks WHERE issue_repo=? AND issue=? ORDER BY idx`, issueRepo, issue)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AutoCheck
	for rows.Next() {
		var c AutoCheck
		if err := rows.Scan(&c.Idx, &c.Repo, &c.Kind, &c.Step); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// RecordLive saves whether a repo was confirmed live. A second write for the same repo is a no-op.
func (l *Log) RecordLive(issueRepo string, issue int, v AutoLive) error {
	if v.At.IsZero() {
		v.At = time.Now()
	}
	_, err := l.db.Exec(`INSERT OR IGNORE INTO auto_check_live (issue_repo, issue, repo, outcome, reason, reported, at) VALUES (?,?,?,?,?,?,?)`,
		issueRepo, issue, v.Repo, v.Outcome, v.Reason, v.Reported, ts(v.At))
	return err
}

// AutoLiveRows lists what's known about each repo being live for a run.
func (l *Log) AutoLiveRows(issueRepo string, issue int) (map[string]AutoLive, error) {
	rows, err := l.db.Query(`SELECT repo, outcome, reason, reported, at FROM auto_check_live WHERE issue_repo=? AND issue=?`, issueRepo, issue)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]AutoLive{}
	for rows.Next() {
		var v AutoLive
		var at string
		if err := rows.Scan(&v.Repo, &v.Outcome, &v.Reason, &v.Reported, &at); err != nil {
			return nil, err
		}
		v.At, _ = time.Parse(time.RFC3339, at)
		out[v.Repo] = v
	}
	return out, rows.Err()
}

// RecordAutoResult saves a probe's result. A result is never edited: a second write is a no-op.
func (l *Log) RecordAutoResult(issueRepo string, issue int, r AutoResult) error {
	if r.At.IsZero() {
		r.At = time.Now()
	}
	_, err := l.db.Exec(`INSERT OR IGNORE INTO auto_check_results (issue_repo, issue, idx, outcome, reason, saw, unsure, guess, evidence, status, screenshot, at)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?)`,
		issueRepo, issue, r.Idx, r.Outcome, r.Reason, r.Saw, r.Unsure, r.Guess, r.Evidence, r.Status, r.Screenshot, ts(r.At))
	return err
}

// AutoResults lists a run's results in probe order.
func (l *Log) AutoResults(issueRepo string, issue int) ([]AutoResult, error) {
	rows, err := l.db.Query(`SELECT idx, outcome, reason, saw, unsure, guess, evidence, status, screenshot, at FROM auto_check_results
		WHERE issue_repo=? AND issue=? ORDER BY idx`, issueRepo, issue)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AutoResult
	for rows.Next() {
		var r AutoResult
		var at string
		if err := rows.Scan(&r.Idx, &r.Outcome, &r.Reason, &r.Saw, &r.Unsure, &r.Guess, &r.Evidence, &r.Status, &r.Screenshot, &at); err != nil {
			return nil, err
		}
		r.At, _ = time.Parse(time.RFC3339, at)
		out = append(out, r)
	}
	return out, rows.Err()
}

// MarkAutoPosted records that a run's results are posted. False: they were already.
func (l *Log) MarkAutoPosted(issueRepo string, issue int) (bool, error) {
	res, err := l.db.Exec(`UPDATE auto_check_runs SET posted_at=? WHERE issue_repo=? AND issue=? AND posted_at=''`, ts(time.Now()), issueRepo, issue)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}
