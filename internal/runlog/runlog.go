// Package runlog is the observer: an append-only SQLite record of every role run (tokens,
// time, cost) plus per-request sessions and estimates. It is the historical record the
// periodic report is built from; never delete it.
package runlog

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"time"

	"github.com/Phil-Win/software-factory/internal/claude"
	"github.com/Phil-Win/software-factory/internal/provider"
	_ "modernc.org/sqlite"
)

const schema = `
CREATE TABLE IF NOT EXISTS runs (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  suite TEXT NOT NULL,
  app TEXT NOT NULL,
  issue_repo TEXT NOT NULL,
  issue INTEGER NOT NULL,
  role TEXT NOT NULL,
  step TEXT NOT NULL,
  session_id TEXT,
  models TEXT,
  started_at TEXT NOT NULL,
  ended_at TEXT NOT NULL,
  duration_ms INTEGER,
  num_turns INTEGER,
  input_tokens INTEGER,
  output_tokens INTEGER,
  cache_creation_tokens INTEGER,
  cache_read_tokens INTEGER,
  cost_usd REAL,
  permission_denials INTEGER,
  is_error INTEGER NOT NULL,
  error TEXT
);
CREATE INDEX IF NOT EXISTS runs_issue ON runs(issue_repo, issue);
CREATE TABLE IF NOT EXISTS sessions (
  issue_repo TEXT NOT NULL,
  issue INTEGER NOT NULL,
  role TEXT NOT NULL,
  session_id TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  PRIMARY KEY (issue_repo, issue, role)
);
CREATE TABLE IF NOT EXISTS estimates (
  issue_repo TEXT NOT NULL,
  issue INTEGER NOT NULL,
  hours REAL NOT NULL,
  reasoning TEXT,
  recorded_at TEXT NOT NULL,
  PRIMARY KEY (issue_repo, issue)
);
CREATE TABLE IF NOT EXISTS prs (
  issue_repo TEXT NOT NULL,
  issue INTEGER NOT NULL,
  url TEXT NOT NULL,
  opened_at TEXT NOT NULL,
  PRIMARY KEY (issue_repo, issue, url)
);
CREATE TABLE IF NOT EXISTS checks (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  issue_repo TEXT NOT NULL,
  issue INTEGER NOT NULL,
  round INTEGER NOT NULL,
  passed INTEGER NOT NULL,
  detail TEXT,
  at TEXT NOT NULL
);
`

type Log struct {
	db    *sql.DB
	suite string
}

func Open(dataDir, suite string) (*Log, error) {
	db, err := sql.Open("sqlite", filepath.Join(dataDir, "factory.db")+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	for _, q := range []string{schema, ledgerSchema, deskSchema, checklistSchema, routingSchema, followupsSchema, autoCheckSchema, deskStepsSchema} {
		if _, err := db.Exec(q); err != nil {
			return nil, fmt.Errorf("runlog schema: %w", err)
		}
	}
	if err := addColumn(db, "requests", "summary", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return nil, fmt.Errorf("runlog schema: %w", err)
	}
	if err := addColumn(db, "checklists", "owner_steps", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return nil, fmt.Errorf("runlog schema: %w", err)
	}
	for _, c := range []struct{ table, column, decl string }{
		{"runs", "provider", "TEXT NOT NULL DEFAULT 'claude'"},
		{"runs", "format_retry", "INTEGER NOT NULL DEFAULT 0"},
		{"sessions", "provider", "TEXT NOT NULL DEFAULT 'claude'"},
	} {
		if err := addColumn(db, c.table, c.column, c.decl); err != nil {
			return nil, fmt.Errorf("runlog schema: %w", err)
		}
	}
	if err := upgrade(db); err != nil {
		return nil, fmt.Errorf("runlog upgrade: %w", err)
	}
	return &Log{db: db, suite: suite}, nil
}

// addColumn adds a column to an older run log's table when it's missing (additive only; SQLite
// has no ADD COLUMN IF NOT EXISTS).
func addColumn(db *sql.DB, table, column, decl string) error {
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info(?) WHERE name=?`, table, column).Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return nil
	}
	_, err := db.Exec(`ALTER TABLE ` + table + ` ADD COLUMN ` + column + ` ` + decl)
	return err
}

// upgrade brings an older run log's data up to date, once (PRAGMA user_version).
//
// Version 1: runs.cost_usd is each run's own cost. Before it, a resumed session's row held the
// session's total so far (claude's total_cost_usd), so sums counted earlier runs again. Rows are
// rewritten to the increase over the session's highest earlier total.
func upgrade(db *sql.DB) error {
	var v int
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&v); err != nil {
		return err
	}
	if v >= 1 {
		return nil
	}
	rows, err := db.Query(`SELECT id, session_id, COALESCE(cost_usd,0) FROM runs WHERE COALESCE(session_id,'') <> '' ORDER BY id`)
	if err != nil {
		return err
	}
	type fix struct {
		id   int64
		cost float64
	}
	var fixes []fix
	high := map[string]float64{}
	for rows.Next() {
		var id int64
		var sid string
		var cost float64
		if err := rows.Scan(&id, &sid, &cost); err != nil {
			rows.Close()
			return err
		}
		step := cost - high[sid]
		if step < 0 {
			step = 0
		}
		if cost > high[sid] {
			high[sid] = cost
		}
		if step != cost {
			fixes = append(fixes, fix{id, step})
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	for _, f := range fixes {
		if _, err := tx.Exec(`UPDATE runs SET cost_usd=? WHERE id=?`, f.cost, f.id); err != nil {
			tx.Rollback()
			return err
		}
	}
	if _, err := tx.Exec(`PRAGMA user_version = 1`); err != nil {
		tx.Rollback()
		return err
	}
	return tx.Commit()
}

func (l *Log) Close() error { return l.db.Close() }

// DB is the underlying database, for read-only reports (the ledger export).
func (l *Log) DB() *sql.DB { return l.db }

// Suite is the suite this log records.
func (l *Log) Suite() string { return l.suite }

func ts(t time.Time) string { return t.UTC().Format(time.RFC3339) }

// Run records one Claude Code run (the data desk's). It sets r.StepCostUSD: the run's own cost,
// which is what cost_usd holds (see upgrade).
func (l *Log) Run(app, issueRepo string, issue int, role, step string, r *claude.Result, runErr error) error {
	if r == nil {
		r = &claude.Result{Started: time.Now(), Ended: time.Now()}
	}
	pr := provider.FromClaude(r)
	err := l.Turn(app, issueRepo, issue, role, step, pr, runErr, false)
	if pr.StepCostUSD != nil {
		r.StepCostUSD = *pr.StepCostUSD
	}
	return err
}

// Turn records one role turn of any provider. r may be partly filled, or nil, when the turn failed.
// It sets r.StepCostUSD: the run's own cost at API prices, which is what cost_usd holds (see
// upgrade). A provider that can't say what a run costs leaves cost_usd NULL. formatRetry marks the
// one retry after an answer that didn't fit its format.
func (l *Log) Turn(app, issueRepo string, issue int, role, step string, r *provider.Result, runErr error, formatRetry bool) error {
	if r == nil {
		cost := 0.0
		r = &provider.Result{Provider: "claude", Started: time.Now(), Ended: time.Now(), SessionCostUSD: &cost}
	}
	prov := r.Provider
	if prov == "" {
		prov = "claude"
	}
	var cost any // NULL when the provider can't price the run
	r.StepCostUSD = nil
	if r.SessionCostUSD != nil {
		step := *r.SessionCostUSD
		if r.SessionID != "" {
			var before float64
			if err := l.db.QueryRow(`SELECT COALESCE(SUM(cost_usd),0) FROM runs WHERE session_id=?`, r.SessionID).Scan(&before); err != nil {
				return err
			}
			if step -= before; step < 0 {
				step = 0
			}
		}
		r.StepCostUSD = &step
		cost = step
	}
	errText := ""
	switch {
	case runErr != nil:
		errText = runErr.Error()
	case r.Warning != "":
		errText = r.Text // the error the provider recovered from
	}
	_, err := l.db.Exec(`INSERT INTO runs (suite, app, issue_repo, issue, role, step, session_id, models,
		started_at, ended_at, duration_ms, num_turns, input_tokens, output_tokens, cache_creation_tokens,
		cache_read_tokens, cost_usd, permission_denials, is_error, error, provider, format_retry)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		l.suite, app, issueRepo, issue, role, step, r.SessionID, r.Models,
		ts(r.Started), ts(r.Ended), r.DurationMS, r.NumTurns,
		r.Usage.Input, r.Usage.Output, r.Usage.CacheWrite, r.Usage.CacheRead,
		cost, r.PermissionDenials, runErr != nil || r.IsError, errText, prov, formatRetry)
	return err
}

// RunProviders lists the providers that ran turns for a request, in the order they first did.
func (l *Log) RunProviders(issueRepo string, issue int) []string {
	rows, err := l.db.Query(`SELECT provider FROM runs WHERE issue_repo=? AND issue=? GROUP BY provider ORDER BY MIN(id)`, issueRepo, issue)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var p string
		if rows.Scan(&p) == nil {
			out = append(out, p)
		}
	}
	return out
}

func (l *Log) Session(issueRepo string, issue int, role string) string {
	var s string
	_ = l.db.QueryRow(`SELECT session_id FROM sessions WHERE issue_repo=? AND issue=? AND role=?`, issueRepo, issue, role).Scan(&s)
	return s
}

// SessionUpdated returns when a role's session for a request last finished a run.
func (l *Log) SessionUpdated(issueRepo string, issue int, role string) (time.Time, bool) {
	var s string
	if err := l.db.QueryRow(`SELECT updated_at FROM sessions WHERE issue_repo=? AND issue=? AND role=?`, issueRepo, issue, role).Scan(&s); err != nil {
		return time.Time{}, false
	}
	t, err := time.Parse(time.RFC3339, s)
	return t, err == nil
}

// SetSession saves a Claude Code session (the data desk's).
func (l *Log) SetSession(issueRepo string, issue int, role, id string) error {
	return l.SetSessionWith(issueRepo, issue, role, id, "claude")
}

// SessionWith returns a role's saved session for a request and the provider that made it.
func (l *Log) SessionWith(issueRepo string, issue int, role string) (id, prov string) {
	_ = l.db.QueryRow(`SELECT session_id, provider FROM sessions WHERE issue_repo=? AND issue=? AND role=?`, issueRepo, issue, role).Scan(&id, &prov)
	return id, prov
}

// SetSessionWith saves a role's session for a request, made by prov. It replaces the one saved before.
func (l *Log) SetSessionWith(issueRepo string, issue int, role, id, prov string) error {
	if id == "" {
		return nil
	}
	_, err := l.db.Exec(`INSERT INTO sessions (issue_repo, issue, role, session_id, updated_at, provider) VALUES (?,?,?,?,?,?)
		ON CONFLICT(issue_repo, issue, role) DO UPDATE SET session_id=excluded.session_id, updated_at=excluded.updated_at,
		provider=excluded.provider`,
		issueRepo, issue, role, id, ts(time.Now()), prov)
	return err
}

func (l *Log) Estimate(issueRepo string, issue int, hours float64, reasoning string) error {
	_, err := l.db.Exec(`INSERT INTO estimates (issue_repo, issue, hours, reasoning, recorded_at) VALUES (?,?,?,?,?)
		ON CONFLICT(issue_repo, issue) DO UPDATE SET hours=excluded.hours, reasoning=excluded.reasoning, recorded_at=excluded.recorded_at`,
		issueRepo, issue, hours, reasoning, ts(time.Now()))
	return err
}

// GetEstimate returns the business analyst's estimate for a request, if one was recorded.
func (l *Log) GetEstimate(issueRepo string, issue int) (hours float64, reasoning string, found bool) {
	err := l.db.QueryRow(`SELECT hours, COALESCE(reasoning,'') FROM estimates WHERE issue_repo=? AND issue=?`, issueRepo, issue).Scan(&hours, &reasoning)
	return hours, reasoning, err == nil
}

func (l *Log) Check(issueRepo string, issue, round int, passed bool, detail string) error {
	_, err := l.db.Exec(`INSERT INTO checks (issue_repo, issue, round, passed, detail, at) VALUES (?,?,?,?,?,?)`,
		issueRepo, issue, round, passed, detail, ts(time.Now()))
	return err
}

// Totals is a request's usage so far.
type Totals struct {
	Runs         int
	InputTokens  int64
	OutputTokens int64
	CacheTokens  int64
	CostUSD      float64 // priced runs only
	Minutes      float64
	UnpricedRuns int // runs by a provider that can't say what they cost at API prices
}

func (l *Log) Totals(issueRepo string, issue int) Totals {
	var t Totals
	var ms sql.NullInt64
	_ = l.db.QueryRow(`SELECT COUNT(*), COALESCE(SUM(input_tokens),0), COALESCE(SUM(output_tokens),0),
		COALESCE(SUM(cache_creation_tokens+cache_read_tokens),0), COALESCE(SUM(cost_usd),0), SUM(duration_ms),
		COALESCE(SUM(cost_usd IS NULL),0)
		FROM runs WHERE issue_repo=? AND issue=?`, issueRepo, issue).
		Scan(&t.Runs, &t.InputTokens, &t.OutputTokens, &t.CacheTokens, &t.CostUSD, &ms, &t.UnpricedRuns)
	t.Minutes = float64(ms.Int64) / 60000
	return t
}

func (l *Log) AddPR(issueRepo string, issue int, url string) error {
	now := ts(time.Now())
	if _, err := l.db.Exec(`INSERT OR IGNORE INTO prs (issue_repo, issue, url, opened_at) VALUES (?,?,?,?)`,
		issueRepo, issue, url, now); err != nil {
		return err
	}
	_, err := l.db.Exec(`UPDATE requests SET first_pr_at=? WHERE issue_repo=? AND issue=? AND first_pr_at IS NULL`, now, issueRepo, issue)
	return err
}

func (l *Log) PRs(issueRepo string, issue int) []string {
	rows, err := l.db.Query(`SELECT url FROM prs WHERE issue_repo=? AND issue=? ORDER BY opened_at`, issueRepo, issue)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var u string
		if rows.Scan(&u) == nil {
			out = append(out, u)
		}
	}
	return out
}
