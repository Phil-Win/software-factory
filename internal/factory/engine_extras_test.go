package factory

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Phil-Win/software-factory/internal/claude"
	"github.com/Phil-Win/software-factory/internal/config"
	"github.com/Phil-Win/software-factory/internal/slackbot"
)

// dlSlack is the fake Slack plus file downloads (slackbot.Bot's Download).
type dlSlack struct {
	*fakeSlack
	mu   sync.Mutex
	urls []string
	fail error
}

func (d *dlSlack) Download(_ context.Context, url string, _ int64, w io.Writer) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.urls = append(d.urls, url)
	if d.fail != nil {
		return d.fail
	}
	_, err := io.WriteString(w, "PNGDATA "+url)
	return err
}

// shipFlow answers every step so a request goes from mention to PR; build writes feature.txt, plus
// migrations/0005_add_widgets.sql when withMigration is set.
func shipFlow(t *testing.T, withMigration bool) *flowEnv {
	t.Helper()
	return newFlow(t, nil, func(o claude.Opts) (*claude.Result, error) {
		switch o.Schema {
		case schemaBA:
			return result(RoleBA, baOut{Status: "ready", Message: "- widgets", Title: "Widgets",
				Requirements: "# Widgets\n\nR1. feature file.", Kind: "feature", EstimateHours: 2}), nil
		case schemaTester:
			return result(RoleTester, testerOut{Status: "ready", Summary: "1 test",
				Commands: []TestCommand{{Repo: "app1", Command: "test -f feature.txt"}}}), nil
		case schemaEngineer:
			if strings.Contains(o.Prompt, "Now build it") {
				os.WriteFile(filepath.Join(o.Dir, "app1", "feature.txt"), []byte("done\n"), 0o644)
				if withMigration {
					os.MkdirAll(filepath.Join(o.Dir, "app1", "migrations"), 0o755)
					os.WriteFile(filepath.Join(o.Dir, "app1", "migrations", "0005_add_widgets.sql"), []byte(
						"-- Widgets.\n\n-- +goose Up\n-- +goose StatementBegin\nCREATE TABLE widgets (id int);\n-- +goose StatementEnd\n\n-- +goose Down\nDROP TABLE widgets;\n"), 0o644)
				}
			}
			return result(RoleEngineer, engOut{Status: "ready", Summary: "done"}), nil
		case schemaBACheck:
			return result(RoleBA, baCheckOut{Status: "pass", Notes: "R1 met", EstimateHours: 3}), nil
		}
		return nil, errors.New("unexpected schema")
	})
}

// A thread reply with a screenshot reaches the role, with the file saved where it can read it.
func TestReplyWithAttachment(t *testing.T) {
	e := newFlow(t, nil, func(o claude.Opts) (*claude.Result, error) {
		return result(RoleBA, baOut{Status: "questions", Message: "Which payout terms?", Title: "Bucket"}), nil
	})
	d := &dlSlack{fakeSlack: e.fs}
	e.c.slack = d
	e.start()
	e.c.NewRequest("C1", "U1", "100.1", "Add a consignment bucket")
	e.waitPost("questions", inThread("100.1", "Which payout terms?"))

	e.c.ReplyFiles("C1", "100.1", "U1", "100.5", "here's a screenshot",
		[]slackbot.File{{Name: "image.png", Mimetype: "image/png", Size: 1000, URL: "https://files.slack.com/x/image.png"}})
	deadline := time.Now().Add(10 * time.Second)
	for len(e.snapshotCalls()) < 2 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	calls := e.snapshotCalls()
	if len(calls) < 2 {
		t.Fatalf("the reply didn't run the business analyst; posts:\n%s", e.dump())
	}
	p := calls[1].prompt
	rel := filepath.Join(AttachmentsDir, "1005-image.png")
	if !strings.Contains(p, "here's a screenshot") || !strings.Contains(p, rel) {
		t.Fatalf("prompt doesn't carry the reply and the saved file %s:\n%s", rel, p)
	}
	if b, err := os.ReadFile(filepath.Join(calls[1].dir, rel)); err != nil || !strings.HasPrefix(string(b), "PNGDATA") {
		t.Fatalf("attachment not saved: %v %q", err, b)
	}
}

// A file that can't be downloaded is named in the prompt, and a missing scope is reported.
func TestAttachmentMissingScope(t *testing.T) {
	e := newFlow(t, nil, func(o claude.Opts) (*claude.Result, error) {
		return result(RoleBA, baOut{Status: "questions", Message: "Questions?", Title: "Bucket"}), nil
	})
	d := &dlSlack{fakeSlack: e.fs, fail: errors.New("slack answered with a web page, not the file: the app needs the files:read scope")}
	e.c.slack = d
	e.start()
	e.c.NewRequestFiles("C1", "U1", "100.1", "",
		[]slackbot.File{{Name: "terms.png", Mimetype: "image/png", Size: 10, URL: "https://files.slack.com/x/terms.png"},
			{Name: "app.exe", Mimetype: "application/x-msdownload", Size: 10, URL: "https://files.slack.com/x/app.exe"}})
	e.waitPost("questions", inThread("100.1", "Questions?"))
	p := e.snapshotCalls()[0].prompt
	for _, want := range []string{"See the attached files", "terms.png (slack answered with a web page", "app.exe (a application/x-msdownload file can't be read here)", "paste it as text"} {
		if !strings.Contains(p, want) {
			t.Errorf("prompt lacks %q:\n%s", want, p)
		}
	}
	e.waitPost("scope", func(m slackbot.Message) bool { return strings.Contains(m.Text, "needs the files:read scope") })
	if len(d.urls) != 1 {
		t.Errorf("downloaded %v; want only the readable file", d.urls)
	}
}

// An engineer session idle past the cache's hour starts over with a catch-up; a recent one resumes.
func TestStaleEngineerSessionStartsFresh(t *testing.T) {
	e := shipFlow(t, false)
	e.start()
	e.c.NewRequest("C1", "U1", "100.1", "Add widgets")
	e.waitPost("gate", inThread("100.1", "Requirements ready"))
	e.c.Action(actApprove, "o/app1#7", "U1", "C1", "100.1")
	e.waitPost("pr", inThread("100.1", "PR ready"))
	r := e.c.lookup("C1", "100.1")
	if e.c.staleSession(r, RoleEngineer) {
		t.Fatal("a session that just ran is stale")
	}

	e.clk.set(e.clk.now().Add(2 * time.Hour))
	if !e.c.staleSession(r, RoleEngineer) || e.c.staleSession(r, RoleBA) {
		t.Fatal("after 2 h: want the engineer's session stale and the business analyst's not")
	}
	os.WriteFile(filepath.Join(filepath.Dir(e.ghLog), "pr-state"), []byte("OPEN\n"), 0o644) // still under review
	n := len(e.snapshotCalls())
	e.c.Reply("C1", "100.1", "U1", "100.9", "Rename it to gadgets")
	e.waitPost("updated", inThread("100.1", "PR updated"))
	revise := e.snapshotCalls()[n]
	for _, want := range []string{"in a new session", "requirements.md", "git diff upstream/main", "Phil's feedback on the PR(s):\n\nRename it to gadgets"} {
		if !strings.Contains(revise.prompt, want) {
			t.Errorf("revise prompt lacks %q:\n%s", want, revise.prompt)
		}
	}

	e.c.cfg.FreshSessionAfterMinutes = -1
	e.clk.set(e.clk.now().Add(5 * time.Hour))
	if e.c.staleSession(r, RoleEngineer) {
		t.Fatal("fresh_session_after_minutes < 0 should always resume")
	}
}

// Once merged, a PR's new migration is posted with the commands to apply it and a hand-off line.
func TestMergedMigrationHandoff(t *testing.T) {
	e := shipFlow(t, true)
	e.cfg.Apps[0].Repos[0].Migrations = &config.Migrations{Dir: "migrations", Target: "the test database",
		Apply: "psql <<'SQL'\n{sql}\nSQL\nrelease {number}"}
	bin := filepath.Dir(e.ghLog)
	os.WriteFile(filepath.Join(bin, "added"), []byte("migrations/0005_add_widgets.sql\napp/other.go\n"), 0o644)
	e.start()
	e.c.NewRequest("C1", "U1", "100.1", "Add widgets")
	e.waitPost("gate", inThread("100.1", "Requirements ready"))
	e.c.Action(actApprove, "o/app1#7", "U1", "C1", "100.1")
	e.waitPost("pr", inThread("100.1", "PR ready"))
	e.c.enqueue(job{kind: "poll"})
	merged := e.waitPost("merged", inThread("100.1", ":rocket: Merged."))
	if !strings.Contains(merged.Text, "once the migration below is applied") {
		t.Errorf("merged message doesn't mention the migration: %s", merged.Text)
	}
	note := e.waitPost("migration", inThread("100.1", "Apply migration 0005")).Text
	for _, want := range []string{
		"`migrations/0005_add_widgets.sql`",
		"*Run it yourself:*\n```psql <<'SQL'\nCREATE TABLE widgets (id int);\nSQL\nrelease 0005```",
		"*Or hand it to the homelab admin* (Claude on agent1):\n```Apply migration 0005 (migrations/0005_add_widgets.sql in o/app1, https://github.com/o/app1/pull/3) to the test database and check it went in.```",
	} {
		if !strings.Contains(note, want) {
			t.Errorf("migration note lacks %q:\n%s", want, note)
		}
	}
	if strings.Contains(note, "DROP TABLE") || strings.Contains(note, "goose") {
		t.Errorf("note carries the Down section or goose lines:\n%s", note)
	}
}

// Without a migrations config, a migration still gets its SQL and a hand-off, with no commands.
func TestMergedNoMigrationConfig(t *testing.T) {
	e := shipFlow(t, true)
	os.WriteFile(filepath.Join(filepath.Dir(e.ghLog), "added"), []byte("migrations/0005_add_widgets.sql\n"), 0o644)
	e.start()
	e.c.NewRequest("C1", "U1", "100.1", "Add widgets")
	e.waitPost("gate", inThread("100.1", "Requirements ready"))
	e.c.Action(actApprove, "o/app1#7", "U1", "C1", "100.1")
	e.waitPost("pr", inThread("100.1", "PR ready"))
	e.c.enqueue(job{kind: "poll"})
	e.waitPost("merged", inThread("100.1", ":rocket: Merged."))
	note := e.waitPost("migration", inThread("100.1", "*Apply migration 0005*")).Text
	for _, want := range []string{"no apply commands are configured for app1, so apply it to the app1 database by hand",
		"```CREATE TABLE widgets (id int);```", "*Or hand it to the homelab admin*"} {
		if !strings.Contains(note, want) {
			t.Errorf("note lacks %q:\n%s", want, note)
		}
	}
	if strings.Contains(note, "Run it yourself") {
		t.Errorf("no config, but commands were posted:\n%s", note)
	}
}

// At delivery the PR-ready message says how many migrations there are, each is posted with its
// commands and a hand-off, and a change without migrations says nothing about them.
func TestDeliveryMigrations(t *testing.T) {
	for _, withMig := range []bool{true, false} {
		t.Run(fmt.Sprint("migration=", withMig), func(t *testing.T) {
			e := shipFlow(t, withMig)
			e.cfg.Apps[0].Repos[0].Migrations = &config.Migrations{Dir: "migrations", Target: "the test database",
				Apply: "psql <<'SQL'\n{sql}\nSQL\nrelease {number}"}
			e.start()
			e.c.NewRequest("C1", "U1", "100.1", "Add widgets")
			e.waitPost("gate", inThread("100.1", "Requirements ready"))
			e.c.Action(actApprove, "o/app1#7", "U1", "C1", "100.1")
			ready := e.waitPost("pr", inThread("100.1", "PR ready")).Text
			if strings.Contains(ready, "Migrations, if any") {
				t.Errorf("old migration line:\n%s", ready)
			}
			if !withMig {
				time.Sleep(200 * time.Millisecond)
				if strings.Contains(ready, "migration") || e.count(inThread("100.1", "card_file_box")) != 0 {
					t.Errorf("no migration, but one was mentioned:\n%s", e.dump())
				}
				return
			}
			if !strings.Contains(ready, "• 1 migration to apply after merging: commands and an admin hand-off below.") {
				t.Errorf("PR ready lacks the migration line:\n%s", ready)
			}
			note := e.waitPost("note", inThread("100.1", "*Migration 0005 to apply after you merge*")).Text
			for _, want := range []string{"<https://github.com/o/app1/pull/3|the app1 PR>", "`migrations/0005_add_widgets.sql`",
				"*Run it yourself:*\n```psql <<'SQL'\nCREATE TABLE widgets (id int);\nSQL\nrelease 0005```",
				"```Once it's merged, apply migration 0005 (migrations/0005_add_widgets.sql in o/app1, https://github.com/o/app1/pull/3) to the test database and check it went in.```"} {
				if !strings.Contains(note, want) {
					t.Errorf("delivery note lacks %q:\n%s", want, note)
				}
			}
		})
	}
}

func TestPRBodyMigrations(t *testing.T) {
	repo := config.Repo{Name: "core", Upstream: "o/core", Checks: []string{"go test ./..."},
		Migrations: &config.Migrations{Dir: "migrations", Target: "prod", Apply: "apply {sql}\nrelease {number}"}}
	r := &Request{App: &config.App{Repos: []config.Repo{repo}}, IssueURL: "https://github.com/o/core/issues/1", Slug: "x", Date: "2026-12-22"}
	c := &Coordinator{}
	body := c.prBody(r, repo, baCheckOut{Notes: "ok"}, []migration{{Repo: repo, File: "migrations/0009_a.sql", Number: "0009", SQL: "CREATE a;"}})
	for _, want := range []string{"## Migrations to apply after merging", "**Migration 0009 to apply after you merge** the core PR: `migrations/0009_a.sql`.",
		"**Run it yourself:**\n\n```\napply CREATE a;\nrelease 0009\n```", "**Or hand it to the homelab admin** (Claude on agent1):"} {
		if !strings.Contains(body, want) {
			t.Errorf("PR body lacks %q:\n%s", want, body)
		}
	}
	if body2 := c.prBody(r, repo, baCheckOut{Notes: "ok"}, nil); !strings.Contains(body2, "No migrations.") {
		t.Errorf("no migrations: %s", body2)
	}
}

func TestUpSQL(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"-- +goose Up\nALTER TABLE a ADD b int;\n\n-- +goose Down\nALTER TABLE a DROP b;\n", "ALTER TABLE a ADD b int;"},
		{"-- note\n-- +goose Up\n-- +goose StatementBegin\nCREATE x;\n-- +goose StatementEnd\n-- +goose Down\nDROP x;", "CREATE x;"},
		{"CREATE TABLE plain (id int);\n", "CREATE TABLE plain (id int);"},
	} {
		if got := upSQL(tc.in); got != tc.want {
			t.Errorf("upSQL(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestMigrationNoteLongSQL(t *testing.T) {
	m := migration{Repo: config.Repo{Name: "core", Upstream: "o/core", Migrations: &config.Migrations{Dir: "migrations", Apply: "run {sql}"}},
		PR: "https://github.com/o/core/pull/9", File: "migrations/0200_big.sql", Number: "0200", SQL: strings.Repeat("x", maxMigrationPost+1)}
	note := migrationNote(m, true)
	if strings.Contains(note, "Run it yourself") || !strings.Contains(note, "too long to post here") || !strings.Contains(note, "hand it to the homelab admin") {
		t.Fatalf("long SQL: %s", note)
	}
	m.Repo.Migrations.Apply, m.SQL = "", "CREATE x;"
	if note := migrationNote(m, true); !strings.Contains(note, "*The SQL* (no apply commands are configured for core, so apply it to the core database by hand):\n```CREATE x;```") {
		t.Fatalf("no apply template: %s", note)
	}
}

// A repo whose app applies its own migrations gets one line at delivery and nothing to run.
func TestAutoMigrations(t *testing.T) {
	e := shipFlow(t, true)
	e.cfg.Apps[0].Repos[0].Migrations = &config.Migrations{Dir: "migrations", Auto: true}
	os.WriteFile(filepath.Join(filepath.Dir(e.ghLog), "added"), []byte("migrations/0005_add_widgets.sql\n"), 0o644)
	e.start()
	e.c.NewRequest("C1", "U1", "100.1", "Add widgets")
	e.waitPost("gate", inThread("100.1", "Requirements ready"))
	e.c.Action(actApprove, "o/app1#7", "U1", "C1", "100.1")
	ready := e.waitPost("pr", inThread("100.1", "PR ready")).Text
	if !strings.Contains(ready, "• Migration applied automatically when the app restarts after the deploy: `migrations/0005_add_widgets.sql` (app1). Nothing to run.") {
		t.Errorf("PR ready:\n%s", ready)
	}
	e.c.enqueue(job{kind: "poll"})
	merged := e.waitPost("merged", inThread("100.1", ":rocket: Merged.")).Text
	time.Sleep(200 * time.Millisecond)
	if strings.Contains(merged, "migration") || e.count(inThread("100.1", "card_file_box")) != 0 {
		t.Errorf("auto migration got a hand-off:\n%s", e.dump())
	}
}

// A review reply after every PR has merged closes the request instead of revising (the merged
// branches are gone from the fork, so a push would fail).
func TestReviseAfterMergeCloses(t *testing.T) {
	e := shipFlow(t, false)
	e.start()
	e.c.NewRequest("C1", "U1", "100.1", "Add widgets")
	e.waitPost("gate", inThread("100.1", "Requirements ready"))
	e.c.Action(actApprove, "o/app1#7", "U1", "C1", "100.1")
	e.waitPost("pr", inThread("100.1", "PR ready"))
	n := len(e.snapshotCalls())
	e.c.Reply("C1", "100.1", "U1", "100.9", "One more tweak")
	e.waitPost("closed", inThread("100.1", "already merged, so there's nothing left to revise"))
	e.waitPost("merged", inThread("100.1", ":rocket: Merged."))
	if calls := e.snapshotCalls(); len(calls) != n {
		t.Errorf("a role ran after the merge: %d new call(s)", len(calls)-n)
	}
	if got := e.c.stage(e.c.lookup("C1", "100.1")); got != "done" {
		t.Errorf("stage = %q, want done", got)
	}
	if logged, _ := os.ReadFile(e.ghLog); !strings.Contains(string(logged), "issue close") {
		t.Error("the issue wasn't closed")
	}
}

// With only some PRs merged, a review reply is refused and the request waits on the rest.
func TestReviseWithSomeMergedRefuses(t *testing.T) {
	e := shipFlow(t, false)
	e.start()
	e.c.NewRequest("C1", "U1", "100.1", "Add widgets")
	e.waitPost("gate", inThread("100.1", "Requirements ready"))
	e.c.Action(actApprove, "o/app1#7", "U1", "C1", "100.1")
	e.waitPost("pr", inThread("100.1", "PR ready"))
	r := e.c.lookup("C1", "100.1")
	e.c.mu.Lock()
	r.PRs = []string{"https://github.com/o/app1/pull/3", "https://github.com/o/app2/pull/4"}
	e.c.mu.Unlock()
	bin := filepath.Dir(e.ghLog)
	os.WriteFile(filepath.Join(bin, "state-3"), []byte("MERGED\n"), 0o644)
	os.WriteFile(filepath.Join(bin, "state-4"), []byte("OPEN\n"), 0o644)
	n := len(e.snapshotCalls())
	e.c.Reply("C1", "100.1", "U1", "100.9", "One more tweak")
	msg := e.waitPost("refused", inThread("100.1", "I didn't revise")).Text
	if !strings.Contains(msg, "https://github.com/o/app1/pull/3 already merged") || !strings.Contains(msg, "(https://github.com/o/app2/pull/4)") {
		t.Errorf("refusal doesn't name the merged and open PRs: %s", msg)
	}
	if calls := e.snapshotCalls(); len(calls) != n {
		t.Errorf("a role ran: %d new call(s)", len(calls)-n)
	}
	if got := e.c.stage(r); got != "pr" {
		t.Errorf("stage = %q, want pr", got)
	}
}

// A request left blocked (say, by a revise that failed because its PRs merged meanwhile) closes
// on the next poll once every PR is merged.
func TestPollClosesBlockedMerged(t *testing.T) {
	e := shipFlow(t, false)
	e.start()
	e.c.NewRequest("C1", "U1", "100.1", "Add widgets")
	e.waitPost("gate", inThread("100.1", "Requirements ready"))
	e.c.Action(actApprove, "o/app1#7", "U1", "C1", "100.1")
	e.waitPost("pr", inThread("100.1", "PR ready"))
	r := e.c.lookup("C1", "100.1")
	e.c.setStage(e.ctx, r, "blocked")
	e.c.enqueue(job{kind: "poll"})
	e.waitPost("merged", inThread("100.1", ":rocket: Merged."))
	if got := e.c.stage(r); got != "done" {
		t.Errorf("stage = %q, want done", got)
	}
}
