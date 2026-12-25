package factory

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Phil-Win/software-factory/internal/claude"
	"github.com/Phil-Win/software-factory/internal/slackbot"
)

func TestStatusDays(t *testing.T) {
	for in, want := range map[string]int{"status": 1, "Status": 1, " status ": 1, "status 7d": 7, "status 3 days": 3, "status 1 day": 1, "status?": 1} {
		if got, ok := statusDays(in); !ok || got != want {
			t.Errorf("statusDays(%q) = %d, %v; want %d", in, got, ok, want)
		}
	}
	for _, in := range []string{"status page for the shop", "add a status column", "statuses", ""} {
		if _, ok := statusDays(in); ok {
			t.Errorf("statusDays(%q) matched; it's a request", in)
		}
	}
}

func inLogChannel(sub string) func(slackbot.Message) bool {
	return func(m slackbot.Message) bool { return m.Channel == "CLOG" && strings.Contains(m.Text, sub) }
}

// Requests in each state land in the right section, each linked; a merged one is shipped.
func TestStatusReport(t *testing.T) {
	e := newFlow(t, nil, func(o claude.Opts) (*claude.Result, error) {
		switch o.Schema {
		case schemaBA:
			if strings.Contains(o.Prompt, "Questions please") {
				return result(RoleBA, baOut{Status: "questions", Message: "Which one?", Title: "Ask me"}), nil
			}
			return result(RoleBA, baOut{Status: "ready", Message: "- w", Title: "Widgets",
				Requirements: "# W\n\nR1.", Kind: "feature", EstimateHours: 2}), nil
		case schemaTester:
			return result(RoleTester, testerOut{Status: "ready", Summary: "t", Commands: []TestCommand{{Repo: "app1", Command: "test -f feature.txt"}}}), nil
		case schemaEngineer:
			if strings.Contains(o.Prompt, "Now build it") {
				writeNothingToDo(o)
				os.WriteFile(filepath.Join(o.Dir, "app1", "feature.txt"), []byte("x\n"), 0o644)
			}
			return result(RoleEngineer, engOut{Status: "ready", Summary: "ok"}), nil
		case schemaBACheck:
			return result(RoleBA, baCheckOut{Status: "pass", Notes: "ok", EstimateHours: 3}), nil
		}
		return nil, errors.New("unexpected")
	})
	e.start()
	// #7 ships; #8 waits for answers.
	e.c.NewRequest("C1", "U1", "100.1", "Add widgets")
	e.waitPost("gate", inThread("100.1", "Requirements ready"))
	e.c.Action(actApprove, "o/app1#7", "U1", "C1", "100.1")
	e.waitPost("pr", inThread("100.1", "PR ready"))
	e.c.NewRequest("C1", "U1", "200.1", "Questions please")
	e.waitPost("questions", inThread("200.1", "Which one?"))

	e.c.NewRequest("CLOG", "U1", "300.1", "status")
	got := e.waitPost("report", func(m slackbot.Message) bool {
		return m.Channel == "CLOG" && m.ThreadTS == "300.1" && strings.Contains(m.Text, "*Factory status*")
	}).Text
	waitingPart := got[strings.Index(got, "*Waiting on you (2)*"):strings.Index(got, "*In progress")]
	for _, want := range []string{"<https://slack/x|Widgets> (Test): review and merge the PR · <https://github.com/o/app1/issues/7|issue> · <https://github.com/o/app1/pull/3|app1 #3>",
		"<https://slack/x|Questions please> (Test): answer the business analyst's questions"} {
		if !strings.Contains(waitingPart, want) {
			t.Errorf("waiting section lacks %q:\n%s", want, got)
		}
	}
	if !strings.Contains(got, "*In progress (0)*\n_Nothing running._") || !strings.Contains(got, "*Shipped in the last 24 h (0)*") {
		t.Errorf("sections:\n%s", got)
	}

	// Merge #7: it moves to shipped.
	e.c.enqueue(job{kind: "poll"})
	e.waitPost("merged", inThread("100.1", ":rocket: Merged."))
	e.c.NewRequest("C1", "U1", "400.1", "status 7d")
	got = e.waitPost("report 2", inThread("400.1", "*Factory status*")).Text
	if !strings.Contains(got, "*Waiting on you (1)*") || !strings.Contains(got, "*Shipped in the last 7 days (1)*\n• <https://slack/x|Widgets> (Test): merged ") {
		t.Errorf("after the merge:\n%s", got)
	}
	// A status mention is not a request: no issue was opened for it.
	if n := e.count(inThread("400.1", "Opened")); n != 0 {
		t.Errorf("status opened a request:\n%s", e.dump())
	}
	// Someone else's status mention is ignored.
	e.c.NewRequest("CLOG", "U2", "500.1", "status")
	time.Sleep(200 * time.Millisecond)
	if e.count(func(m slackbot.Message) bool { return m.ThreadTS == "500.1" }) != 0 {
		t.Error("answered a non-owner")
	}
}

// The daily report posts to the log channel at daily_report in the timezone, once a day.
func TestDailyReport(t *testing.T) {
	e := newFlow(t, nil, func(o claude.Opts) (*claude.Result, error) { return nil, errors.New("no runs") })
	e.cfg.Timezone, e.cfg.DailyReport = "America/New_York", "08:00"
	ny, _ := time.LoadLocation("America/New_York")
	e.clk.set(time.Date(2026, 12, 22, 2, 30, 0, 0, ny))
	e.start()
	if d := e.clk.waitTimers(t, 1); d != 5*time.Hour+30*time.Minute {
		t.Fatalf("first report in %s, want 5h30m (08:00 New York)", d)
	}
	e.clk.set(time.Date(2026, 12, 22, 8, 0, 0, 0, ny))
	e.clk.fire()
	e.waitPost("daily", inLogChannel("*Factory status* · test · Tue Dec 22 08:00 EST"))
	if d := e.clk.waitTimers(t, 2); d != 24*time.Hour {
		t.Fatalf("next report in %s, want 24h", d)
	}
}
