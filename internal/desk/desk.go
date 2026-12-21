// Package desk is the data desk: Phil asks a question in the desk's Slack channel and Claude answers
// in the thread from read-only MCP servers. Claude gets no built-in tools (no Bash, files or web),
// no skills, no settings files or plugins and no MCP servers but the desk's own; it runs in an
// empty folder. Replies in a thread
// are follow-ups that resume the same Claude session. Questions are answered one at a time.
package desk

import (
	"context"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Phil-Win/software-factory/internal/claude"
	"github.com/Phil-Win/software-factory/internal/config"
	"github.com/Phil-Win/software-factory/internal/runlog"
	"github.com/Phil-Win/software-factory/internal/slackbot"
)

const (
	Role      = "data-desk"
	runApp    = "desk"
	postLimit = 3500 // characters per Slack message
	display   = "Data Desk"
)

type Slack interface {
	Post(ctx context.Context, m slackbot.Message) (string, error)
	React(ctx context.Context, channel, ts, emoji string)
}

type Runner func(ctx context.Context, o claude.Opts) (*claude.Result, error)

type job struct {
	qid      int
	threadTS string // the question's thread
	ts       string // the message being answered
	text     string
	followUp bool
}

type Desk struct {
	cfg    *config.DeskConfig
	slack  Slack
	log    *runlog.Log
	run    Runner
	system string // role + suite rules
	work   string // Claude's (empty) working directory
	jobs   chan job
	now    func() time.Time
}

// New builds a desk. role is roles/data-desk.md; rules is the suite's rules file ("" for none).
func New(cfg *config.DeskConfig, s Slack, l *runlog.Log, run Runner, role, rules string) (*Desk, error) {
	work := filepath.Join(cfg.DataDir, "work")
	if err := os.MkdirAll(work, 0o755); err != nil {
		return nil, err
	}
	system := strings.TrimSpace(role)
	if rules = strings.TrimSpace(rules); rules != "" {
		system += "\n\n# Notes for this suite\n\n" + rules
	}
	return &Desk{cfg: cfg, slack: s, log: l, run: run, system: system, work: work,
		jobs: make(chan job, 50), now: time.Now}, nil
}

func (d *Desk) issueRepo() string { return "desk:" + d.cfg.Channel.ID }

// NewRequest: a top-level message that mentions the bot starts a question.
func (d *Desk) NewRequest(channel, user, ts, text string) {
	if channel != d.cfg.Channel.ID {
		return
	}
	ctx := context.Background()
	if !d.cfg.IsOwner(user) {
		d.slack.React(ctx, channel, ts, "no_entry_sign")
		log.Printf("desk: ignored a question from %s (not an owner)", user)
		return
	}
	if strings.TrimSpace(text) == "" {
		return
	}
	qid, err := d.log.AddQuestion(channel, ts, d.now())
	if err != nil {
		d.fail(ctx, ts, ts, fmt.Errorf("recording the question: %w", err))
		return
	}
	d.enqueue(ctx, job{qid: qid, threadTS: ts, ts: ts, text: text})
}

// Reply: a message in a question's thread is a follow-up.
func (d *Desk) Reply(channel, threadTS, user, ts, text string) {
	if channel != d.cfg.Channel.ID || !d.cfg.IsOwner(user) || strings.TrimSpace(text) == "" {
		return
	}
	qid, ok, err := d.log.Question(channel, threadTS)
	if err != nil || !ok {
		return // not a thread the desk started
	}
	d.enqueue(context.Background(), job{qid: qid, threadTS: threadTS, ts: ts, text: text, followUp: true})
}

// Action: the desk has no buttons.
func (d *Desk) Action(actionID, value, user, channel, threadTS string) {}

func (d *Desk) enqueue(ctx context.Context, j job) {
	select {
	case d.jobs <- j:
		d.slack.React(ctx, d.cfg.Channel.ID, j.ts, "eyes")
	default:
		d.post(ctx, j.threadTS, ":warning: The desk has too many questions queued. Ask again in a few minutes.")
	}
}

// Run answers queued questions one at a time until ctx ends.
func (d *Desk) Run(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case j := <-d.jobs:
			d.answer(ctx, j)
		}
	}
}

func (d *Desk) answer(ctx context.Context, j job) {
	step := "answer"
	if j.followUp {
		step = "follow-up"
	}
	o := claude.Opts{
		Dir:            d.work,
		Prompt:         j.text,
		SystemPrompt:   d.system,
		Model:          d.cfg.Model,
		Mode:           "dontAsk",
		AllowedTools:   d.cfg.AllowedTools,
		MCPConfig:      d.cfg.MCPConfig,
		StrictMCP:      true,
		NoBuiltinTools: true,
		NoSkills:       true,
		Restricted:     true,
		Timeout:        time.Duration(d.cfg.RunTimeoutMinutes) * time.Minute,
	}
	if j.followUp {
		o.Resume = d.log.Session(d.issueRepo(), j.qid, Role)
	}
	res, err := d.run(ctx, o)
	if lerr := d.log.Run(runApp, d.issueRepo(), j.qid, Role, step, res, err); lerr != nil {
		log.Printf("desk: run log: %v", lerr)
	}
	if res != nil && res.SessionID != "" {
		if serr := d.log.SetSession(d.issueRepo(), j.qid, Role, res.SessionID); serr != nil {
			log.Printf("desk: session: %v", serr)
		}
	}
	if err != nil {
		text := err.Error()
		if res != nil {
			text = res.Result + "\n" + text
		}
		if t, ok := claude.UsageLimit(text, d.now()); ok {
			d.slack.React(ctx, d.cfg.Channel.ID, j.ts, "hourglass")
			d.post(ctx, j.threadTS, fmt.Sprintf(":hourglass: The Claude usage limit is reached. Ask again after %s.",
				t.UTC().Format("15:04 MST")))
			return
		}
		d.fail(ctx, j.threadTS, j.ts, err)
		return
	}
	answer := strings.TrimSpace(res.Result)
	if answer == "" {
		d.fail(ctx, j.threadTS, j.ts, fmt.Errorf("the run returned no answer (%s)", res.Subtype))
		return
	}
	for _, part := range Split(answer, postLimit) {
		d.post(ctx, j.threadTS, part)
	}
	d.post(ctx, j.threadTS, fmt.Sprintf("_%d turns · %s · $%.2f API-equivalent · reply here to follow up_",
		res.NumTurns, res.Ended.Sub(res.Started).Round(time.Second), res.TotalCostUSD))
	d.slack.React(ctx, d.cfg.Channel.ID, j.ts, "white_check_mark")
}

func (d *Desk) fail(ctx context.Context, threadTS, ts string, err error) {
	log.Printf("desk: %v", err)
	d.slack.React(ctx, d.cfg.Channel.ID, ts, "x")
	d.post(ctx, threadTS, ":warning: I couldn't answer that: "+slackbot.Trim(err.Error())+"\nReply in this thread to try again.")
	if d.cfg.LogChannel.ID != "" {
		_, _ = d.slack.Post(ctx, slackbot.Message{Channel: d.cfg.LogChannel.ID, Text: ":rotating_light: data desk: " + slackbot.Trim(err.Error())})
	}
}

func (d *Desk) post(ctx context.Context, threadTS, text string) {
	if _, err := d.slack.Post(ctx, slackbot.Message{Channel: d.cfg.Channel.ID, ThreadTS: threadTS, As: display, Text: text}); err != nil {
		log.Printf("desk: post: %v", err)
	}
}

// Split cuts text into parts of at most max bytes, at paragraph breaks, then line breaks, then
// spaces. A code block cut in two is closed and reopened, so each part renders on its own.
func Split(text string, max int) []string {
	var parts []string
	for len(text) > max {
		cut := cutAt(text, max)
		part, rest := strings.TrimRight(text[:cut], " \n"), strings.TrimLeft(text[cut:], " \n")
		if strings.Count(part, "```")%2 == 1 {
			part += "\n```"
			rest = "```\n" + rest
		}
		parts = append(parts, part)
		text = rest
	}
	if text != "" {
		parts = append(parts, text)
	}
	return parts
}

func cutAt(text string, max int) int {
	limit := max - 8 // room to close a code block
	window := text[:limit]
	for _, sep := range []string{"\n\n", "\n", " "} {
		if i := strings.LastIndex(window, sep); i > limit/2 {
			return i
		}
	}
	for limit > 0 && !utf8Start(text[limit]) {
		limit--
	}
	return limit
}

func utf8Start(b byte) bool { return b&0xC0 != 0x80 }
