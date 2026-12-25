package runlog

import (
	"database/sql"
	"errors"
	"time"
)

// A request's routing block: the web addresses the business analyst agreed with the owner, and what
// the admin needs to route each one, stored as JSON (the factory package owns its shape). posted_at
// is set once the hand-off has been posted after merge, so it's posted only once.
const routingSchema = `
CREATE TABLE IF NOT EXISTS routing (
  issue_repo TEXT NOT NULL,
  issue INTEGER NOT NULL,
  entries TEXT NOT NULL DEFAULT '',
  posted_at TEXT NOT NULL DEFAULT '',
  updated_at TEXT NOT NULL,
  PRIMARY KEY (issue_repo, issue)
);
`

// SetRouting saves a request's routing block, replacing an earlier one. The posted mark is kept.
func (l *Log) SetRouting(issueRepo string, issue int, entries string) error {
	_, err := l.db.Exec(`INSERT INTO routing (issue_repo, issue, entries, updated_at) VALUES (?,?,?,?)
		ON CONFLICT (issue_repo, issue) DO UPDATE SET entries=excluded.entries, updated_at=excluded.updated_at`,
		issueRepo, issue, entries, ts(time.Now()))
	return err
}

// Routing returns a request's routing block, or "" when none was saved.
func (l *Log) Routing(issueRepo string, issue int) (string, error) {
	var s string
	err := l.db.QueryRow(`SELECT entries FROM routing WHERE issue_repo=? AND issue=?`, issueRepo, issue).Scan(&s)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return s, err
}

// MarkRoutingPosted records that the hand-off was posted. False: it already was (or nothing was
// saved), so it mustn't be posted again.
func (l *Log) MarkRoutingPosted(issueRepo string, issue int) (bool, error) {
	res, err := l.db.Exec(`UPDATE routing SET posted_at=? WHERE issue_repo=? AND issue=? AND posted_at=''`,
		ts(time.Now()), issueRepo, issue)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}
