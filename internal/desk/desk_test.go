package desk

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Phil-Win/software-factory/internal/claude"
	"github.com/Phil-Win/software-factory/internal/config"
	"github.com/Phil-Win/software-factory/internal/runlog"
	"github.com/Phil-Win/software-factory/internal/slackbot"
)

type fakeSlack struct {
	mu     sync.Mutex
	posts  []slackbot.Message
	reacts []string
}

func (f *fakeSlack) Post(_ context.Context, m slackbot.Message) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.posts = append(f.posts, m)
	return "1.0", nil
}

func (f *fakeSlack) React(_ context.Context, _, ts, emoji string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reacts = append(f.reacts, ts+":"+emoji)
}

func newDesk(t *testing.T, run Runner) (*Desk, *fakeSlack) {
	t.Helper()
	dir := t.TempDir()
	cfg := &config.DeskConfig{Suite: "test", Owners: []string{"UPHIL"}, Channel: config.Channel{ID: "CDESK", Name: "data-desk"},
		LogChannel: config.Channel{ID: "CLOG"}, DataDir: dir, MCPConfig: "/opt/mcp.json", AllowedTools: []string{"mcp__core"},
		Model: "claude-sonnet-5-5", RunTimeoutMinutes: 5}
	rl, err := runlog.Open(dir, "test")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { rl.Close() })
	s := &fakeSlack{}
	d, err := New(cfg, s, rl, run, "ROLE", "RULES")
	if err != nil {
		t.Fatal(err)
	}
	return d, s
}

// drain answers whatever is queued.
func drain(d *Desk) {
	for {
		select {
		case j := <-d.jobs:
			d.answer(context.Background(), j)
		default:
			return
		}
	}
}

func ok(text, session string) *claude.Result {
	now := time.Now()
	return &claude.Result{Subtype: "success", SessionID: session, Result: text, NumTurns: 3, Started: now, Ended: now.Add(5 * time.Second)}
}

func TestQuestionIsLockedDown(t *testing.T) {
	var got []claude.Opts
	d, s := newDesk(t, func(_ context.Context, o claude.Opts) (*claude.Result, error) {
		got = append(got, o)
		return ok("42 slabs listed.", "sess-1"), nil
	})
	d.NewRequest("CDESK", "UPHIL", "100.1", "how many slabs are listed?")
	drain(d)
	if len(got) != 1 {
		t.Fatalf("runs = %d", len(got))
	}
	o := got[0]
	if o.Mode != "dontAsk" || !o.StrictMCP || !o.NoBuiltinTools || !o.NoSkills || !o.Restricted || o.MCPConfig != "/opt/mcp.json" || o.Resume != "" {
		t.Fatalf("opts not locked down: %+v", o)
	}
	if strings.Join(o.AllowedTools, ",") != "mcp__core" || o.Model != "claude-sonnet-5-5" || o.Timeout != 5*time.Minute {
		t.Fatalf("opts: %+v", o)
	}
	if !strings.Contains(o.SystemPrompt, "ROLE") || !strings.Contains(o.SystemPrompt, "RULES") || o.Prompt != "how many slabs are listed?" {
		t.Fatalf("prompt: %q / %q", o.SystemPrompt, o.Prompt)
	}
	if !strings.HasSuffix(o.Dir, "/work") {
		t.Fatalf("dir %s", o.Dir)
	}
	if len(s.posts) != 2 || s.posts[0].Text != "42 slabs listed." || s.posts[0].ThreadTS != "100.1" || s.posts[0].Channel != "CDESK" {
		t.Fatalf("posts: %+v", s.posts)
	}
	if !strings.Contains(strings.Join(s.reacts, " "), "100.1:white_check_mark") {
		t.Fatalf("reacts: %v", s.reacts)
	}
}

func TestFollowUpResumesSession(t *testing.T) {
	var got []claude.Opts
	d, _ := newDesk(t, func(_ context.Context, o claude.Opts) (*claude.Result, error) {
		got = append(got, o)
		return ok("answer", "sess-"+string(rune('a'+len(got)))), nil
	})
	d.NewRequest("CDESK", "UPHIL", "100.1", "q1")
	drain(d)
	d.Reply("CDESK", "100.1", "UPHIL", "100.2", "and last month?")
	drain(d)
	if len(got) != 2 || got[1].Resume != "sess-b" || got[1].Prompt != "and last month?" {
		t.Fatalf("follow-up: %+v", got)
	}
	// A reply in a thread the desk didn't start is ignored.
	d.Reply("CDESK", "999.9", "UPHIL", "999.10", "hello")
	drain(d)
	if len(got) != 2 {
		t.Fatalf("answered a foreign thread")
	}
}

func TestOnlyOwnersInTheDeskChannel(t *testing.T) {
	runs := 0
	d, s := newDesk(t, func(context.Context, claude.Opts) (*claude.Result, error) { runs++; return ok("x", "s"), nil })
	d.NewRequest("CDESK", "USOMEONE", "1.1", "show me everything")
	d.NewRequest("COTHER", "UPHIL", "1.2", "q")
	d.NewRequest("CDESK", "UPHIL", "1.3", "q")
	drain(d)
	d.Reply("CDESK", "1.3", "USOMEONE", "1.4", "and this?")
	drain(d)
	if runs != 1 {
		t.Fatalf("runs = %d, want 1", runs)
	}
	if !strings.Contains(strings.Join(s.reacts, " "), "1.1:no_entry_sign") {
		t.Fatalf("reacts: %v", s.reacts)
	}
}

func TestUsageLimitAndFailure(t *testing.T) {
	fail := errors.New("claude: exit status 1")
	d, s := newDesk(t, func(_ context.Context, o claude.Opts) (*claude.Result, error) {
		if o.Prompt == "limit" {
			return &claude.Result{Result: "You've hit your 5-hour limit · resets 3:10pm (UTC)"}, fail
		}
		return &claude.Result{}, fail
	})
	d.now = func() time.Time { return time.Date(2026, 12, 21, 13, 0, 0, 0, time.UTC) }
	d.NewRequest("CDESK", "UPHIL", "2.1", "limit")
	d.NewRequest("CDESK", "UPHIL", "2.2", "boom")
	drain(d)
	var texts []string
	for _, p := range s.posts {
		texts = append(texts, p.Channel+"|"+p.Text)
	}
	all := strings.Join(texts, "\n")
	if !strings.Contains(all, "CDESK|:hourglass: The Claude usage limit is reached. Ask again after 15:11 UTC.") {
		t.Fatalf("no limit notice:\n%s", all)
	}
	if !strings.Contains(all, "CDESK|:warning: I couldn't answer that") || !strings.Contains(all, "CLOG|:rotating_light: data desk") {
		t.Fatalf("no failure notice:\n%s", all)
	}
}

func TestSplit(t *testing.T) {
	long := strings.Repeat("word ", 300) // 1500 bytes
	parts := Split(long+"\n\n"+long, 1000)
	for _, p := range parts {
		if len(p) > 1000 {
			t.Fatalf("part of %d bytes", len(p))
		}
	}
	if strings.Join(strings.Fields(strings.Join(parts, " ")), " ") != strings.Join(strings.Fields(long+long), " ") {
		t.Fatal("split lost text")
	}
	code := "intro\n```\n" + strings.Repeat("row 1234567890\n", 100) + "```\noutro"
	parts = Split(code, 600)
	for i, p := range parts {
		if strings.Count(p, "```")%2 != 0 {
			t.Fatalf("part %d leaves a code block open:\n%s", i, p)
		}
		if len(p) > 600 {
			t.Fatalf("part %d is %d bytes", i, len(p))
		}
	}
	if got := Split("short", 1000); len(got) != 1 || got[0] != "short" {
		t.Fatalf("short: %v", got)
	}
}
