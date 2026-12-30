package factory

import (
	"context"
	"fmt"
	"log"
	"os"
	"slices"
	"strings"

	"github.com/Phil-Win/software-factory/internal/config"
	"github.com/Phil-Win/software-factory/internal/runlog"
	"github.com/Phil-Win/software-factory/internal/slackbot"
)

// Follow-up requests. Work the factory can do itself is never an "After merging" step: the engineer
// writes it as a "Follow-up [<repo>]: <request>" line in a repo's part of after-merging.md. Once the
// request's PRs have merged, each follow-up is posted as a new message in the channel of the app that
// owns the repo and opened like an approved split's part: the business analyst reads it, and nothing is
// built until Phil approves its requirements. A claim row in the run log makes sure each one is opened
// only once, even when the merge is seen again.

// appRepoNames are the repo names across the enabled apps, in config order, each once: the repos a
// follow-up may name.
func (c *Coordinator) appRepoNames() []string {
	var out []string
	if c.cfg == nil {
		return nil
	}
	for _, a := range c.cfg.Apps {
		if !a.Enabled {
			continue
		}
		for _, r := range a.Repos {
			if !slices.Contains(out, r.Name) {
				out = append(out, r.Name)
			}
		}
	}
	return out
}

// followUpApp is the app a follow-up for repo goes to: r's own app if it has the repo, else the first
// enabled app that does; nil when none does.
func (c *Coordinator) followUpApp(r *Request, repo string) *config.App {
	return c.appForRepo(r.App, repo)
}

// appForRepo is own if it's enabled and has repo, else the first enabled app that does; nil when none does.
func (c *Coordinator) appForRepo(own *config.App, repo string) *config.App {
	has := func(a *config.App) bool {
		return slices.ContainsFunc(a.Repos, func(x config.Repo) bool { return x.Name == repo })
	}
	if own != nil && own.Enabled && has(own) {
		return own
	}
	for i := range c.cfg.Apps {
		if a := &c.cfg.Apps[i]; a.Enabled && has(a) {
			return a
		}
	}
	return nil
}

// openFollowUps opens, once each, the follow-up requests in the merged request's after-merging.md.
func (c *Coordinator) openFollowUps(ctx context.Context, r *Request) {
	abs, _ := c.afterMergingPath(r)
	text, err := os.ReadFile(abs)
	if err != nil {
		return
	}
	parts, err := ParseAfterMergingFile(string(text))
	if err != nil {
		log.Printf("%s: reading the follow-ups: %v", r.Key(), err)
		return
	}
	origin := c.slack.Permalink(ctx, r.Channel, r.ThreadTS)
	var opened []string
	for _, repo := range r.App.Repos {
		part, ok := parts[repo.Name]
		if !ok {
			continue
		}
		for i, fu := range FollowUps(part) {
			ok, err := c.log.ClaimFollowUp(r.App.IssueRepo, r.Issue, repo.Name, i, fu.Repo, fu.Text)
			if err != nil {
				log.Printf("%s: claiming a follow-up: %v", r.Key(), err)
				continue
			}
			if !ok {
				continue // already opened
			}
			if link, err := c.openFollowUp(ctx, r, fu, origin); err != nil {
				_ = c.log.ReleaseFollowUp(r.App.IssueRepo, r.Issue, repo.Name, i)
				c.slack.Errorf(ctx, c.cfg.LogChannel.ID, "%s: opening a follow-up for %s: %v", r.Key(), fu.Repo, err)
				c.say(ctx, r, "", fmt.Sprintf(":warning: I couldn't open this follow-up for %s (%s). Post it yourself if it's still wanted:\n> %s",
					fu.Repo, firstLine(err.Error()), fu.Text))
			} else {
				_ = c.log.SetFollowUpOpened(r.App.IssueRepo, r.Issue, repo.Name, i, link.key)
				opened = append(opened, link.slack)
			}
		}
	}
	if len(opened) > 0 {
		plural := map[bool]string{true: "s", false: ""}[len(opened) > 1]
		c.say(ctx, r, "", fmt.Sprintf("Opened %d follow-up request%s: %s. Each waits for your approval of its requirements.",
			len(opened), plural, strings.Join(opened, ", ")))
		c.event(r, runlog.ActorFactory, "followups_opened")
	}
}

type followUpLink struct{ key, slack string }

// openFollowUp posts one follow-up in its app's channel and opens a request for it.
func (c *Coordinator) openFollowUp(ctx context.Context, r *Request, fu FollowUp, origin string) (followUpLink, error) {
	app := c.followUpApp(r, fu.Repo)
	if app == nil {
		return followUpLink{}, fmt.Errorf("no enabled app works on %s", fu.Repo)
	}
	post := fu.Text
	if origin != "" {
		post += fmt.Sprintf("\n\n_Follow-up from <%s|%s>._", origin, r.Key())
	} else {
		post += fmt.Sprintf("\n\n_Follow-up from %s._", r.Key())
	}
	ts, err := c.slack.Post(ctx, slackbot.Message{Channel: app.Channel.ID, As: c.as(r, ""), Text: post})
	if err != nil || ts == "" {
		return followUpLink{}, fmt.Errorf("posting it: %v", err)
	}
	nr, err := c.openRequest(ctx, app, app.Channel.ID, ts, fu.Text, nil, openOpts{from: fmt.Sprintf("Follow-up from %s (%s).", r.Key(), r.IssueURL)})
	if err != nil {
		return followUpLink{}, err
	}
	return followUpLink{key: nr.Key(), slack: fmt.Sprintf("<%s|%s>", nr.IssueURL, nr.Key())}, nil
}
