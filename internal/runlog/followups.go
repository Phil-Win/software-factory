package runlog

import "time"

// Follow-up requests from a merged request's after-merging.md: one row per follow-up, claimed before
// it's opened so a merge seen again never opens it twice. opened is the request it became.
const followupsSchema = `
CREATE TABLE IF NOT EXISTS followups (
  issue_repo TEXT NOT NULL,
  issue INTEGER NOT NULL,
  part TEXT NOT NULL,
  idx INTEGER NOT NULL,
  repo TEXT NOT NULL,
  text TEXT NOT NULL,
  opened TEXT NOT NULL DEFAULT '',
  claimed_at TEXT NOT NULL,
  PRIMARY KEY (issue_repo, issue, part, idx)
);
`

// ClaimFollowUp claims a follow-up for opening. False: it's already claimed (opened, or being opened).
func (l *Log) ClaimFollowUp(issueRepo string, issue int, part string, idx int, repo, text string) (bool, error) {
	res, err := l.db.Exec(`INSERT INTO followups (issue_repo, issue, part, idx, repo, text, claimed_at) VALUES (?,?,?,?,?,?,?)
		ON CONFLICT (issue_repo, issue, part, idx) DO NOTHING`, issueRepo, issue, part, idx, repo, text, ts(time.Now()))
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// SetFollowUpOpened records the request a claimed follow-up became (owner/repo#n).
func (l *Log) SetFollowUpOpened(issueRepo string, issue int, part string, idx int, key string) error {
	_, err := l.db.Exec(`UPDATE followups SET opened=? WHERE issue_repo=? AND issue=? AND part=? AND idx=?`, key, issueRepo, issue, part, idx)
	return err
}

// ReleaseFollowUp drops a claim whose opening failed, so it can be claimed again.
func (l *Log) ReleaseFollowUp(issueRepo string, issue int, part string, idx int) error {
	_, err := l.db.Exec(`DELETE FROM followups WHERE issue_repo=? AND issue=? AND part=? AND idx=? AND opened=''`, issueRepo, issue, part, idx)
	return err
}
