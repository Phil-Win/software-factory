package runlog

import (
	"database/sql"
	"errors"
	"time"
)

// The data desk's questions: one row per Slack thread. Its runs go in `runs` (app "desk",
// issue_repo "desk:<channel>", issue = the question id) and its Claude session in `sessions`.
const deskSchema = `
CREATE TABLE IF NOT EXISTS desk_questions (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  channel TEXT NOT NULL,
  thread_ts TEXT NOT NULL,
  created_at TEXT NOT NULL,
  UNIQUE (channel, thread_ts)
);
`

// AddQuestion records a new question thread and returns its id (an existing thread keeps its id).
func (l *Log) AddQuestion(channel, threadTS string, at time.Time) (int, error) {
	if _, err := l.db.Exec(`INSERT OR IGNORE INTO desk_questions (channel, thread_ts, created_at) VALUES (?,?,?)`,
		channel, threadTS, ts(at)); err != nil {
		return 0, err
	}
	id, _, err := l.Question(channel, threadTS)
	return id, err
}

// Question returns the id of the question asked in a thread, if there is one.
func (l *Log) Question(channel, threadTS string) (int, bool, error) {
	var id int
	err := l.db.QueryRow(`SELECT id FROM desk_questions WHERE channel=? AND thread_ts=?`, channel, threadTS).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	return id, err == nil, err
}
