package factory

import (
	"context"
	"errors"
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
		"*Or hand it to Claude:*\n```Apply migration 0005 (migrations/0005_add_widgets.sql in o/app1, merged in https://github.com/o/app1/pull/3) to the test database",
	} {
		if !strings.Contains(note, want) {
			t.Errorf("migration note lacks %q:\n%s", want, note)
		}
	}
	if strings.Contains(note, "DROP TABLE") || strings.Contains(note, "goose") {
		t.Errorf("note carries the Down section or goose lines:\n%s", note)
	}
}

// Without a migrations config, a merge posts nothing extra.
func TestMergedNoMigrationConfig(t *testing.T) {
	e := shipFlow(t, true)
	os.WriteFile(filepath.Join(filepath.Dir(e.ghLog), "added"), []byte("migrations/0005_add_widgets.sql\n"), 0o644)
	e.start()
	e.c.NewRequest("C1", "U1", "100.1", "Add widgets")
	e.waitPost("gate", inThread("100.1", "Requirements ready"))
	e.c.Action(actApprove, "o/app1#7", "U1", "C1", "100.1")
	e.waitPost("pr", inThread("100.1", "PR ready"))
	e.c.enqueue(job{kind: "poll"})
	merged := e.waitPost("merged", inThread("100.1", ":rocket: Merged."))
	time.Sleep(200 * time.Millisecond)
	if strings.Contains(merged.Text, "migration") || e.count(inThread("100.1", "Apply migration")) != 0 {
		t.Fatalf("no migrations config, but a migration was posted:\n%s", e.dump())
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
	note := migrationNote(m)
	if strings.Contains(note, "Run it yourself") || !strings.Contains(note, "too long to post here") || !strings.Contains(note, "hand it to Claude") {
		t.Fatalf("long SQL: %s", note)
	}
	m.Repo.Migrations.Apply, m.SQL = "", "CREATE x;"
	if note := migrationNote(m); !strings.Contains(note, "*The SQL* (apply it to the database):\n```CREATE x;```") {
		t.Fatalf("no apply template: %s", note)
	}
}
