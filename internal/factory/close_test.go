package factory

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Phil-Win/software-factory/internal/claude"
	"github.com/Phil-Win/software-factory/internal/slackbot"
)

// Acceptance tests for closing a request from its thread (R1-R9). Numbers refer to requirements.md.

func quietRun(o claude.Opts) (*claude.Result, error) {
	return result(RoleBA, baOut{Status: "questions", Message: "Which one?", Title: "X"}), nil
}

// waitReq waits for startup recovery to load the request in thread.
func (e *flowEnv) waitReq(thread string) *Request {
	e.t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		if r := e.c.lookup("C1", thread); r != nil {
			return r
		}
		time.Sleep(20 * time.Millisecond)
	}
	e.t.Fatalf("request in thread %s never loaded", thread)
	return nil
}

func (e *flowEnv) ghLogText() string {
	b, _ := os.ReadFile(e.ghLog)
	return string(b)
}

func (e *flowEnv) binDir() string { return filepath.Dir(e.ghLog) }

func threadPosts(e *flowEnv, ts string) int {
	return e.count(func(m slackbot.Message) bool { return m.Channel == "C1" && m.ThreadTS == ts })
}

func closedConfirmation(ts string) func(slackbot.Message) bool {
	return func(m slackbot.Message) bool {
		return m.Channel == "C1" && m.ThreadTS == ts && strings.Contains(strings.ToLower(m.Text), "closed without merging")
	}
}

// R1, R3: `Close.` works in every stage that isn't done.
func TestCloseInEachStage(t *testing.T) {
	for _, stage := range []string{"requirements", "approval", "build", "pr", "blocked"} {
		t.Run(stage, func(t *testing.T) {
			e := newFlow(t, []openIssue{recovered(4, "40.1", "Add widgets", stage)}, quietRun)
			e.start()
			r := e.waitReq("40.1")
			if stage == "build" { // recovery turns a build into blocked; put it back
				e.c.setStage(e.ctx, r, "build")
			}
			e.c.Reply("C1", "40.1", "U1", "40.2", "Close.")
			e.waitPost("confirmation", closedConfirmation("40.1"))
			time.Sleep(200 * time.Millisecond)
			if got := e.c.stage(r); got != "done" {
				t.Fatalf("stage = %q, want done", got)
			}
			logged := e.ghLogText()
			if !strings.Contains(logged, "--add-label factory:done") || !strings.Contains(logged, "issue close 4") {
				t.Errorf("issue not closed and labelled done:\n%s", logged)
			}
			if !strings.Contains(logged, "without merging") {
				t.Errorf("issue comment should say it was closed without merging:\n%s", logged)
			}
			if row := e.ledgerRow(4); row.Status != "closed" {
				t.Errorf("ledger status = %q, want closed", row.Status)
			}
			if !contains(e.events(4), "owner/close") {
				t.Errorf("events: %v", e.events(4))
			}
			if n := e.count(closedConfirmation("40.1")); n != 1 {
				t.Errorf("%d confirmations, want 1:\n%s", n, e.dump())
			}
			if e.count(badPost) != 0 {
				t.Errorf("warning posts:\n%s", e.dump())
			}
		})
	}
}

// R1: case, spaces and trailing punctuation are ignored, and `cancel` works too.
func TestCloseWordings(t *testing.T) {
	for _, text := range []string{"close", "Close.", "  CANCEL! ", "cancel?", "Cancel"} {
		t.Run(text, func(t *testing.T) {
			e := newFlow(t, []openIssue{recovered(4, "40.1", "Add widgets", "pr")}, quietRun)
			e.start()
			r := e.waitReq("40.1")
			e.c.Reply("C1", "40.1", "U1", "40.2", text)
			e.waitPost("confirmation", closedConfirmation("40.1"))
			if got := e.c.stage(r); got != "done" {
				t.Fatalf("stage = %q", got)
			}
		})
	}
}

// R2: a non-owner's `close`, and sentences that merely contain the word, close nothing.
func TestCloseNotTriggered(t *testing.T) {
	cases := []struct{ name, user, text string }{
		{"non-owner", "U2", "close"},
		{"sentence", "U1", "close the loop on pricing"},
		{"closed", "U1", "closed"},
		{"please", "U1", "please close"},
		{"negated", "U1", "don't close"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newFlow(t, []openIssue{recovered(4, "40.1", "Add widgets", "requirements")}, quietRun)
			e.start()
			r := e.waitReq("40.1")
			e.c.Reply("C1", "40.1", tc.user, "40.2", tc.text)
			time.Sleep(300 * time.Millisecond)
			if got := e.c.stage(r); got == "done" {
				t.Fatalf("%q closed the request", tc.text)
			}
			if contains(e.events(4), "owner/close") || strings.Contains(e.ghLogText(), "issue close") {
				t.Errorf("close recorded: events %v, gh:\n%s", e.events(4), e.ghLogText())
			}
			if e.count(closedConfirmation("40.1")) != 0 {
				t.Errorf("confirmation posted:\n%s", e.dump())
			}
		})
	}
}

// R1, R4: `cancel` while the factory is paused drops the held job; it never runs after the resume.
func TestCloseWhilePaused(t *testing.T) {
	var limitAt time.Time
	var e *flowEnv
	e = newFlow(t, nil, func(o claude.Opts) (*claude.Result, error) {
		return limitRun("Claude AI usage limit reached|" + itoa(limitAt.Unix()))
	})
	limitAt = e.clk.now().Add(2 * time.Hour)
	e.start()
	e.c.NewRequest("C1", "U1", "100.1", "Add an export")
	e.waitPost("pause post", pausePost("100.1"))
	e.clk.waitTimers(t, 1)
	calls := len(e.snapshotCalls())

	e.c.Reply("C1", "100.1", "U1", "100.2", "cancel")
	e.waitPost("confirmation", closedConfirmation("100.1"))
	r := e.c.lookup("C1", "100.1")
	if got := e.c.stage(r); got != "done" {
		t.Fatalf("stage = %q, want done", got)
	}
	e.clk.set(limitAt.Add(5 * time.Minute))
	e.clk.fire()
	time.Sleep(500 * time.Millisecond)
	if n := len(e.snapshotCalls()); n != calls {
		t.Fatalf("%d runner call(s) after the resume for a closed request", n-calls)
	}
	if got := e.c.stage(r); got != "done" {
		t.Errorf("stage after resume = %q", got)
	}
	if row := e.ledgerRow(7); row.Status != "closed" {
		t.Errorf("ledger status = %q", row.Status)
	}
}

func itoa(n int64) string { b, _ := json.Marshal(n); return string(b) }

// R4: a step running when `close` arrives finishes (or fails) without reopening the request,
// posting a failure or retry prompt, or queuing more work.
func TestCloseWhileStepRuns(t *testing.T) {
	for _, outcome := range []string{"succeeds", "fails"} {
		t.Run(outcome, func(t *testing.T) {
			started := make(chan struct{})
			release := make(chan struct{})
			e := newFlow(t, nil, func(o claude.Opts) (*claude.Result, error) {
				switch o.Schema {
				case schemaBA:
					return result(RoleBA, baOut{Status: "ready", Message: "- w", Title: "Widgets",
						Requirements: "# W\n\nR1. A file.", Kind: "feature", EstimateHours: 2}), nil
				case schemaTester:
					return result(RoleTester, testerOut{Status: "ready", Summary: "t",
						Commands: []TestCommand{{Repo: "app1", Command: "test -f feature.txt"}}}), nil
				case schemaEngineer:
					if strings.Contains(o.Prompt, "Write the technical spec") {
						close(started)
						<-release
						if outcome == "fails" {
							return nil, errors.New("boom")
						}
						return result(RoleEngineer, engOut{Status: "ready", Summary: "spec"}), nil
					}
				}
				t.Errorf("unexpected run after close: %s", o.Schema)
				return nil, errors.New("unexpected")
			})
			e.start()
			e.c.NewRequest("C1", "U1", "100.1", "Add widgets")
			e.waitPost("gate", inThread("100.1", "Requirements ready"))
			e.c.Action(actApprove, "o/app1#7", "U1", "C1", "100.1")
			<-started
			e.c.Reply("C1", "100.1", "U1", "100.2", "close")
			e.waitPost("confirmation", closedConfirmation("100.1"))
			calls := len(e.snapshotCalls())
			close(release)
			time.Sleep(700 * time.Millisecond)

			r := e.c.lookup("C1", "100.1")
			if got := e.c.stage(r); got != "done" {
				t.Fatalf("stage = %q, want done", got)
			}
			if n := len(e.snapshotCalls()); n != calls {
				t.Errorf("%d further runner call(s)", n-calls)
			}
			if e.count(badPost) != 0 || e.count(inThread("100.1", "retry")) != 0 || e.count(inThread("100.1", "Blocked")) != 0 {
				t.Errorf("failure or retry prompt for a closed request:\n%s", e.dump())
			}
			if strings.Contains(e.ghLogText(), "pr create") || strings.Contains(e.ghLogText(), "--add-label factory:blocked") {
				t.Errorf("work continued after close:\n%s", e.ghLogText())
			}
			if row := e.ledgerRow(7); row.Status != "closed" {
				t.Errorf("ledger status = %q", row.Status)
			}
		})
	}
}

// R5: closing never touches PRs; the confirmation names open ones and mentions merged ones.
func TestClosePRs(t *testing.T) {
	e := newFlow(t, []openIssue{recovered(4, "40.1", "Add widgets", "pr")}, quietRun)
	e.rl.AddPR("o/app1", 4, "https://github.com/o/app1/pull/3")
	e.rl.AddPR("o/app1", 4, "https://github.com/o/app1/pull/4")
	os.WriteFile(filepath.Join(e.binDir(), "state-3"), []byte("MERGED\n"), 0o644)
	os.WriteFile(filepath.Join(e.binDir(), "state-4"), []byte("OPEN\n"), 0o644)
	e.start()
	e.waitReq("40.1")
	e.c.Reply("C1", "40.1", "U1", "40.2", "close")
	p := e.waitPost("confirmation", closedConfirmation("40.1"))
	if !strings.Contains(p.Text, "https://github.com/o/app1/pull/4") {
		t.Errorf("confirmation should name the open PR: %s", p.Text)
	}
	if !strings.Contains(strings.ToLower(p.Text), "merged") {
		t.Errorf("confirmation should say a PR had merged: %s", p.Text)
	}
	logged := e.ghLogText()
	for _, bad := range []string{"pr close", "pr edit", "pr merge"} {
		if strings.Contains(logged, bad) {
			t.Errorf("close touched a PR (%s):\n%s", bad, logged)
		}
	}
	if row := e.ledgerRow(4); row.Status != "closed" {
		t.Errorf("ledger status = %q, want closed", row.Status)
	}
}

// R6: a closed request is gone from the status report, and isn't shipped.
func TestStatusOmitsClosed(t *testing.T) {
	e := newFlow(t, []openIssue{recovered(4, "40.1", "Open widgets", "pr"), recovered(5, "50.1", "Closed gizmos", "requirements")}, quietRun)
	e.rl.AddPR("o/app1", 4, "https://github.com/o/app1/pull/4")
	e.rl.AddPR("o/app1", 5, "https://github.com/o/app1/pull/3")
	os.WriteFile(filepath.Join(e.binDir(), "state-4"), []byte("OPEN\n"), 0o644)
	e.start()
	e.waitReq("40.1")
	e.waitReq("50.1")
	e.c.Reply("C1", "50.1", "U1", "50.2", "close")
	e.waitPost("confirmation", closedConfirmation("50.1"))

	e.c.NewRequest("CLOG", "U1", "300.1", "status 7d")
	got := e.waitPost("report", func(m slackbot.Message) bool {
		return m.Channel == "CLOG" && m.ThreadTS == "300.1" && strings.Contains(m.Text, "*Factory status*")
	}).Text
	if !strings.Contains(got, "Open widgets") {
		t.Errorf("open request missing:\n%s", got)
	}
	if strings.Contains(got, "Closed gizmos") {
		t.Errorf("closed request listed:\n%s", got)
	}
	if !strings.Contains(got, "*Shipped in the last 7 days (0)*") {
		t.Errorf("closed request counted as shipped:\n%s", got)
	}
}

// R7: a closed thread answers other replies as before, and `close` again changes nothing.
func TestClosedThreadReplies(t *testing.T) {
	e := newFlow(t, []openIssue{recovered(4, "40.1", "Add widgets", "blocked")}, quietRun)
	e.start()
	r := e.waitReq("40.1")
	e.c.Reply("C1", "40.1", "U1", "40.2", "close")
	e.waitPost("confirmation", closedConfirmation("40.1"))
	time.Sleep(200 * time.Millisecond)
	calls := len(e.snapshotCalls())

	e.c.Reply("C1", "40.1", "U1", "40.3", "retry")
	e.waitPost("closed message", inThread("40.1", "This request is closed. Mention me in a new message to start another."))
	n := threadPosts(e, "40.1")
	e.c.Reply("C1", "40.1", "U1", "40.4", "close")
	e.c.Reply("C1", "40.1", "U1", "40.5", "cancel")
	time.Sleep(300 * time.Millisecond)
	if got := threadPosts(e, "40.1"); got != n {
		t.Errorf("repeat close posted %d more message(s):\n%s", got-n, e.dump())
	}
	if got := e.c.stage(r); got != "done" {
		t.Errorf("stage = %q, want done", got)
	}
	if len(e.snapshotCalls()) != calls {
		t.Errorf("retry in a closed thread ran something")
	}
	closes := 0
	for _, ev := range e.events(4) {
		if ev == "owner/close" {
			closes++
		}
	}
	if closes != 1 {
		t.Errorf("close events = %d, want 1: %v", closes, e.events(4))
	}
	if row := e.ledgerRow(4); row.Status != "closed" {
		t.Errorf("ledger status = %q", row.Status)
	}
}

func issueJSON(t *testing.T, e *flowEnv, n int, state string) {
	t.Helper()
	b, _ := json.Marshal(map[string]any{"number": n, "title": "x", "body": "", "url": "u", "state": state, "labels": []any{}, "createdAt": "2026-12-17T10:00:00Z"})
	os.WriteFile(filepath.Join(e.binDir(), "issue-"+itoa(int64(n))+".json"), b, 0o644)
}

func issueClosedPost(ts string) func(slackbot.Message) bool {
	return inThread(ts, "issue was closed")
}

// R8: an issue closed by hand closes the request on the next poll, once.
func TestPollClosesRequestWhoseIssueWasClosed(t *testing.T) {
	e := newFlow(t, []openIssue{recovered(4, "40.1", "Add widgets", "requirements")}, quietRun)
	e.start()
	r := e.waitReq("40.1")
	// Closed on GitHub: gone from the open listing, and a view says CLOSED.
	os.WriteFile(filepath.Join(e.binDir(), "issues.json"), []byte("[]"), 0o644)
	issueJSON(t, e, 4, "CLOSED")

	e.c.enqueue(job{kind: "poll"})
	e.waitPost("issue closed line", issueClosedPost("40.1"))
	time.Sleep(200 * time.Millisecond)
	if got := e.c.stage(r); got != "done" {
		t.Fatalf("stage = %q, want done", got)
	}
	if row := e.ledgerRow(4); row.Status != "closed" {
		t.Errorf("ledger status = %q, want closed", row.Status)
	}
	if strings.Contains(e.ghLogText(), "issue close") {
		t.Errorf("the issue was already closed, but gh closed it again:\n%s", e.ghLogText())
	}
	if !strings.Contains(e.ghLogText(), "--add-label factory:done") {
		t.Errorf("stage label not set to done:\n%s", e.ghLogText())
	}
	n := threadPosts(e, "40.1")
	e.c.enqueue(job{kind: "poll"})
	time.Sleep(400 * time.Millisecond)
	if got := threadPosts(e, "40.1"); got != n || e.count(issueClosedPost("40.1")) != 1 {
		t.Errorf("second poll posted again:\n%s", e.dump())
	}
}

// R8: nothing closes on a doubtful read: still listed open, or a view that doesn't say CLOSED.
func TestPollKeepsRequestWhenIssueNotConfirmedClosed(t *testing.T) {
	t.Run("still listed", func(t *testing.T) {
		e := newFlow(t, []openIssue{recovered(4, "40.1", "Add widgets", "requirements")}, quietRun)
		e.start()
		r := e.waitReq("40.1")
		issueJSON(t, e, 4, "CLOSED") // a stale view must not matter while the listing has it
		e.c.enqueue(job{kind: "poll"})
		time.Sleep(500 * time.Millisecond)
		if got := e.c.stage(r); got == "done" {
			t.Fatal("closed a request whose issue is still listed open")
		}
	})
	t.Run("view fails", func(t *testing.T) {
		e := newFlow(t, []openIssue{recovered(4, "40.1", "Add widgets", "requirements")}, quietRun)
		e.start()
		r := e.waitReq("40.1")
		os.WriteFile(filepath.Join(e.binDir(), "issues.json"), []byte("[]"), 0o644) // listing is missing it, no issue-4.json
		e.c.enqueue(job{kind: "poll"})
		time.Sleep(500 * time.Millisecond)
		if got := e.c.stage(r); got == "done" {
			t.Fatal("closed a request without a confirmed CLOSED state")
		}
	})
	t.Run("open state", func(t *testing.T) {
		e := newFlow(t, []openIssue{recovered(4, "40.1", "Add widgets", "requirements")}, quietRun)
		e.start()
		r := e.waitReq("40.1")
		os.WriteFile(filepath.Join(e.binDir(), "issues.json"), []byte("[]"), 0o644)
		issueJSON(t, e, 4, "OPEN")
		e.c.enqueue(job{kind: "poll"})
		time.Sleep(500 * time.Millisecond)
		if got := e.c.stage(r); got == "done" {
			t.Fatal("closed a request whose issue is open")
		}
	})
}

// R8: a request that already merged keeps its `merged` outcome when its issue is seen closed.
func TestMergedOutcomeSurvivesClosedIssue(t *testing.T) {
	e := newFlow(t, []openIssue{recovered(4, "40.1", "Add widgets", "pr")}, quietRun)
	e.rl.AddPR("o/app1", 4, "https://github.com/o/app1/pull/3") // fake gh reports MERGED
	e.start()
	e.waitReq("40.1")
	e.c.enqueue(job{kind: "poll"})
	e.waitPost("merged", inThread("40.1", ":rocket: Merged."))

	os.WriteFile(filepath.Join(e.binDir(), "issues.json"), []byte("[]"), 0o644)
	issueJSON(t, e, 4, "CLOSED")
	e.c.enqueue(job{kind: "poll"})
	time.Sleep(400 * time.Millisecond)
	if row := e.ledgerRow(4); row.Status != "merged" {
		t.Errorf("ledger status = %q, want merged", row.Status)
	}
	if e.count(issueClosedPost("40.1")) != 0 {
		t.Errorf("posted about a closed issue for a merged request:\n%s", e.dump())
	}
}

// R8 + R5: when the PRs all merged and the issue closed in the same poll, it closes as merged.
func TestPollMergedBeatsClosedIssue(t *testing.T) {
	e := newFlow(t, []openIssue{recovered(4, "40.1", "Add widgets", "pr")}, quietRun)
	e.rl.AddPR("o/app1", 4, "https://github.com/o/app1/pull/3")
	e.start()
	e.waitReq("40.1")
	os.WriteFile(filepath.Join(e.binDir(), "issues.json"), []byte("[]"), 0o644)
	issueJSON(t, e, 4, "CLOSED")
	e.c.enqueue(job{kind: "poll"})
	e.waitPost("merged", inThread("40.1", ":rocket: Merged."))
	time.Sleep(300 * time.Millisecond)
	if row := e.ledgerRow(4); row.Status != "merged" {
		t.Errorf("ledger status = %q, want merged", row.Status)
	}
}
