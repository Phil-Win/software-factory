package factory

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/Phil-Win/software-factory/internal/gh"
	"github.com/Phil-Win/software-factory/internal/runlog"
	"github.com/Phil-Win/software-factory/internal/slackbot"
)

// Splitting a request. When the business analyst finds a request bundles separate features, it
// proposes a split: one feature per new request, in build order. Phil approves it (the button, or a
// short "approve" reply) or asks for changes. On approval the factory posts each feature as a new
// message in the channel, opens a request for each (its own thread, issue and analyst run, queued
// in order), then closes this request with links to them and a check mark on its message.
//
// The proposal is kept in the request's folder (split.json) until it's carried out or replaced, so
// it survives a restart. Features already opened are moved to `opened` as they go: approving again
// after a partial failure opens only the rest.

type splitPlan struct {
	Why      string         `json:"why"`
	Features []splitFeature `json:"features"`
	Opened   []splitOpened  `json:"opened,omitempty"`
}

type splitOpened struct {
	Title    string `json:"title"`
	Thread   string `json:"thread"` // permalink of the new request's message
	Issue    string `json:"issue"`  // owner/repo#n
	IssueURL string `json:"issue_url"`
}

func (c *Coordinator) splitFile(r *Request) string { return filepath.Join(c.WorkDir(r), "split.json") }

// hasSplit reports whether a split proposal is waiting for Phil.
func (c *Coordinator) hasSplit(r *Request) bool {
	_, err := os.Stat(c.splitFile(r))
	return err == nil
}

// dropSplit forgets a proposal (the request is kept as one, or the analyst is asking again).
func (c *Coordinator) dropSplit(r *Request) { _ = os.Remove(c.splitFile(r)) }

func (c *Coordinator) readSplit(r *Request) (*splitPlan, error) {
	b, err := os.ReadFile(c.splitFile(r))
	if err != nil {
		return nil, err
	}
	var p splitPlan
	if err := json.Unmarshal(b, &p); err != nil {
		return nil, err
	}
	return &p, nil
}

func (c *Coordinator) writeSplit(r *Request, p *splitPlan) error {
	if err := os.MkdirAll(c.WorkDir(r), 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return err
	}
	tmp := c.splitFile(r) + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, c.splitFile(r))
}

// featureText is a feature's request as it's posted: led by its title.
func featureText(f splitFeature) string {
	if f.Title != "" && !strings.HasPrefix(f.Request, f.Title) {
		return f.Title + "\n\n" + f.Request
	}
	return f.Request
}

// proposeSplit posts the analyst's split for Phil to approve. Nothing is opened yet.
func (c *Coordinator) proposeSplit(ctx context.Context, r *Request, why, title string, fs []splitFeature) error {
	if err := c.writeSplit(r, &splitPlan{Why: strings.TrimSpace(why), Features: fs}); err != nil {
		return err
	}
	if t := strings.TrimSpace(title); t != "" && t != r.Title {
		if err := gh.SetTitle(ctx, r.App.IssueRepo, r.Issue, t); err == nil {
			r.Title = t
			_ = c.log.SetRequestTitle(r.App.IssueRepo, r.Issue, t)
		}
	}
	intro := fmt.Sprintf("This asks for %d separate features. Each should go through the factory on its own, so I'd split it. "+
		"Each one is below, as it would be posted.", len(fs))
	if w := strings.TrimSpace(why); w != "" {
		intro = w + "\n\n" + intro
	}
	c.say(ctx, r, RoleBA, intro)
	var list strings.Builder
	for i, f := range fs {
		text := featureText(f)
		c.say(ctx, r, RoleBA, fmt.Sprintf("*%d of %d*\n\n%s", i+1, len(fs), text))
		fmt.Fprintf(&list, "%d. %s\n", i+1, firstLine(text))
	}
	c.event(r, runlog.ActorFactory, "split_proposed")
	c.setStage(ctx, r, "approval")
	text := fmt.Sprintf("*Split into %d requests?*\n\n%s\nApprove and I'll post each as a new message in <#%s>, open a request "+
		"for each (in this order, so the first is read first) and close this thread. Or reply with changes: "+
		"\"keep 2 and 3 together\", \"drop 4\", or \"keep it as one request\".", len(fs), list.String(), r.Channel)
	_, err := c.slack.Post(ctx, slackbot.Message{Channel: r.Channel, ThreadTS: r.ThreadTS, As: c.as(r, RoleBA),
		Text: text, Blocks: slackbot.GateBlocks(text, actApproveSplit, actChanges, r.Key())})
	return err
}

// approveSplit carries out an approved split: a new message and request per feature, then this
// request closes with links to them. Runs off the Slack loop.
func (c *Coordinator) approveSplit(ctx context.Context, r *Request) {
	c.mu.Lock()
	if r.splitting || r.Stage != "approval" {
		c.mu.Unlock()
		return
	}
	r.splitting = true
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		r.splitting = false
		c.mu.Unlock()
	}()

	p, err := c.readSplit(r)
	if err != nil {
		c.say(ctx, r, "", "There's no split waiting to be approved here.")
		return
	}
	c.event(r, runlog.ActorOwner, "approve_split")
	from := fmt.Sprintf("Split from %s (%s).", r.Key(), r.IssueURL)
	origin := c.slack.Permalink(ctx, r.Channel, r.ThreadTS)
	for len(p.Features) > 0 {
		f := p.Features[0]
		text := featureText(f)
		post := text
		if origin != "" {
			post += fmt.Sprintf("\n\n_Split from <%s|%s>._", origin, r.Key())
		}
		ts, err := c.slack.Post(ctx, slackbot.Message{Channel: r.Channel, As: c.as(r, ""), Text: post})
		if err != nil || ts == "" {
			c.splitFailed(ctx, r, p, fmt.Sprintf("posting %q: %v", firstLine(text), err))
			return
		}
		nr, err := c.openRequest(ctx, r.App, r.Channel, ts, text, nil, from)
		if err != nil {
			c.splitFailed(ctx, r, p, fmt.Sprintf("opening %q: %v", firstLine(text), err))
			return
		}
		p.Opened = append(p.Opened, splitOpened{Title: firstLine(text), Thread: c.slack.Permalink(ctx, r.Channel, ts),
			Issue: nr.Key(), IssueURL: nr.IssueURL})
		p.Features = p.Features[1:]
		if err := c.writeSplit(r, p); err != nil {
			log.Printf("%s: saving the split: %v", r.Key(), err)
		}
	}

	var slackList, issueList strings.Builder
	for i, o := range p.Opened {
		title := o.Title
		if o.Thread != "" {
			title = fmt.Sprintf("<%s|%s>", o.Thread, o.Title)
		}
		fmt.Fprintf(&slackList, "%d. %s (<%s|%s>)\n", i+1, title, o.IssueURL, o.Issue)
		fmt.Fprintf(&issueList, "%d. %s: %s\n", i+1, o.Title, o.Issue)
	}
	c.mu.Lock()
	r.Notes, r.taken = nil, nil
	c.mu.Unlock()
	c.event(r, runlog.ActorFactory, "split")
	if err := c.log.Outcome(r.App.IssueRepo, r.Issue, runlog.OutcomeSplit); err != nil {
		log.Printf("runlog: %v", err)
	}
	c.setStage(ctx, r, "done")
	c.dropSplit(r)
	c.say(ctx, r, "", fmt.Sprintf(":scissors: Split into %d requests, each in its own thread:\n%s\nThis thread is closed.", len(p.Opened), slackList.String()))
	c.slack.React(ctx, r.Channel, r.ThreadTS, "white_check_mark")
	if err := gh.Close(ctx, r.App.IssueRepo, r.Issue, "Split, with Phil's approval, into separate requests, each in its own thread:\n\n"+issueList.String()); err != nil {
		log.Printf("%s: closing the issue: %v", r.Key(), err)
	}
}

// splitFailed reports a split that stopped partway. What was opened stays open and is saved, so
// approving again opens only the rest.
func (c *Coordinator) splitFailed(ctx context.Context, r *Request, p *splitPlan, what string) {
	if err := c.writeSplit(r, p); err != nil {
		log.Printf("%s: saving the split: %v", r.Key(), err)
	}
	c.slack.Errorf(ctx, c.cfg.LogChannel.ID, "%s: split stopped: %s", r.Key(), what)
	msg := fmt.Sprintf(":warning: The split stopped: %s.", firstLine(what))
	if n := len(p.Opened); n > 0 {
		msg += fmt.Sprintf(" %d of %d were opened already.", n, n+len(p.Features))
	}
	msg += " Approve again to open the rest."
	text := msg
	_, _ = c.slack.Post(ctx, slackbot.Message{Channel: r.Channel, ThreadTS: r.ThreadTS, As: c.as(r, ""),
		Text: text, Blocks: slackbot.GateBlocks(text, actApproveSplit, actChanges, r.Key())})
}

// approveRE matches a reply that only approves: "approve", "approved.", "yes", "ok", "go ahead",
// "split it", "lgtm", "sounds good", "do it", optionally with a trailing "!" or ".". Anything
// longer goes to the analyst as a change.
var approveRE = regexp.MustCompile(`^(approved?|approve (the )?split|yes|yep|ok(ay)?|go( ahead)?|split( it)?|lgtm|sounds good|do it|:white_check_mark:|:\+1:|👍|✅)[.!\s]*$`)

func isApproveText(text string) bool {
	return approveRE.MatchString(strings.ToLower(strings.TrimSpace(text)))
}
