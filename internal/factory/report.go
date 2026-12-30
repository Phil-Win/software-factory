package factory

import (
	"context"
	"fmt"
	"log"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Phil-Win/software-factory/internal/gh"
	"github.com/Phil-Win/software-factory/internal/slackbot"
)

// statusCommand matches a mention that asks for the status report: "status", or "status 7d" for
// what shipped over the last 7 days (default 1 day).
var statusCommand = regexp.MustCompile(`^status(?:\s+(\d{1,2})\s*d(?:ays?)?)?\s*[.!?]?$`)

// statusDays reports whether text asks for the status report, and over how many days.
func statusDays(text string) (int, bool) {
	m := statusCommand.FindStringSubmatch(strings.ToLower(strings.TrimSpace(text)))
	if m == nil {
		return 0, false
	}
	days := 1
	if m[1] != "" {
		days, _ = strconv.Atoi(m[1])
	}
	if days < 1 {
		days = 1
	}
	return days, true
}

// reportItem is one line of the report.
type reportItem struct {
	app, title, thread, issue string
	prs                       []string
	what                      string
	at                        time.Time // shipped: when it merged
}

// statusReport builds the report: what's waiting on Phil, what's in progress, and what merged in
// the last `days` days. Every line links its Slack thread, its issue and its PRs.
func (c *Coordinator) statusReport(ctx context.Context, days int) string {
	loc := c.cfg.Location()
	now := c.now()
	c.mu.Lock()
	var open []*Request
	for _, r := range c.reqs {
		if r.Stage != "done" {
			open = append(open, r)
		}
	}
	until, paused := c.pausedUntil, !c.pausedUntil.IsZero()
	pausedBy := c.pausedBy
	held, heldKind := !c.heldUntil.IsZero(), c.heldKind
	queued := len(c.queue)
	if pausedBy == "" {
		pausedBy = "Claude"
	}
	type snap struct {
		stage            string
		pending, running bool
		wait             *waitState
		title            string
	}
	snaps := map[*Request]snap{}
	for _, r := range open {
		snaps[r] = snap{r.Stage, r.pending > 0, r.running, r.wait, r.Title}
	}
	c.mu.Unlock()

	var waiting, working, later, shipped []reportItem
	for _, r := range open {
		s := snaps[r]
		it := reportItem{app: r.App.Name, title: s.title, thread: c.slack.Permalink(ctx, r.Channel, r.ThreadTS), issue: r.IssueURL, prs: r.PRs}
		switch {
		case s.running:
			it.what = map[string]string{"requirements": "the business analyst is on it", "build": "building",
				"pr": "revising the PR", "approval": "the business analyst is on it"}[s.stage]
			if it.what == "" {
				it.what = "running"
			}
			working = append(working, it)
		case s.pending && paused:
			it.what = "waiting for the " + pausedBy + " usage limit (resumes " + until.In(loc).Format("Jan 2 15:04 MST") + ")"
			working = append(working, it)
		case s.pending && held:
			it.what = "held: " + string(heldKind)
			working = append(working, it)
		case s.pending:
			it.what = "queued"
			working = append(working, it)
		case s.wait != nil && len(s.wait.Stopped) > 0:
			it.what = "waits for " + shortKeys(r.App.IssueRepo, s.wait.Stopped) + ", which won't merge: reply `start now`, `after #n` or `close`"
			waiting = append(waiting, it)
		case s.wait != nil:
			open, _ := c.depStates(s.wait.After)
			it.what = "after " + shortKeys(r.App.IssueRepo, open)
			if len(open) == 0 {
				it.what = "starts at the next check"
			}
			later = append(later, it)
		default:
			switch s.stage {
			case "requirements":
				it.what = "answer the business analyst's questions"
			case "approval":
				it.what = "approve the requirements (or request changes)"
			case "pr":
				it.what = "review and merge the PR"
			case "blocked":
				it.what = "blocked: reply with what to do, then `retry`"
			case "build":
				it.what = "stopped mid-build: reply `retry`"
			default:
				it.what = s.stage
			}
			waiting = append(waiting, it)
		}
	}

	since := now.Add(-time.Duration(days) * 24 * time.Hour)
	merged, err := c.log.MergedSince(since)
	if err != nil {
		log.Printf("status report: %v", err)
	}
	for _, m := range merged {
		it := reportItem{app: c.appName(m.App), title: m.Title, issue: m.URL, prs: c.log.PRs(m.IssueRepo, m.Issue), at: m.MergedAt, what: checkNote(m.Check)}
		it.thread = c.threadLink(ctx, m.IssueRepo, m.Issue)
		shipped = append(shipped, it)
	}

	byTitle := func(items []reportItem) {
		sort.SliceStable(items, func(i, j int) bool {
			if items[i].app != items[j].app {
				return items[i].app < items[j].app
			}
			return items[i].title < items[j].title
		})
	}
	byTitle(waiting)
	byTitle(working)
	byTitle(later)

	var b strings.Builder
	fmt.Fprintf(&b, "*Factory status* · %s · %s\n", c.cfg.Suite, now.In(loc).Format("Mon Jan 2 15:04 MST"))
	if hs := c.prov.holds(); len(hs) > 0 {
		b.WriteString("\n*Held*\n")
		for _, h := range hs {
			fmt.Fprintf(&b, "• %s: %s, %s held, since %s, next try %s\n", c.prov.display(h.Provider), h.Kind.Text(), plural(queued, "job"),
				h.Since.In(loc).Format("Jan 2 15:04 MST"), h.NextTry.In(loc).Format("Jan 2 15:04 MST"))
		}
	}
	c.prov.refreshUsage()
	b.WriteString(c.prov.usageReport(loc, now))
	section := func(head, empty string, items []reportItem, line func(reportItem) string) {
		fmt.Fprintf(&b, "\n*%s (%d)*\n", head, len(items))
		if len(items) == 0 {
			b.WriteString("_" + empty + "_\n")
		}
		for _, it := range items {
			b.WriteString(line(it) + "\n")
		}
	}
	section("Waiting on you", "Nothing.", waiting, func(it reportItem) string { return reportLine(it, it.what) })
	section("In progress", "Nothing running.", working, func(it reportItem) string { return reportLine(it, it.what) })
	if len(later) > 0 {
		section("Waiting for other requests", "", later, func(it reportItem) string { return reportLine(it, it.what) })
	}
	span := "24 h"
	if days > 1 {
		span = fmt.Sprintf("%d days", days)
	}
	section("Shipped in the last "+span, "Nothing merged.", shipped, func(it reportItem) string {
		return reportLine(it, "merged "+it.at.In(loc).Format("Jan 2 15:04")+it.what)
	})
	if hint := c.toCheckHint(); hint != "" {
		b.WriteString("\n" + strings.TrimSpace(hint) + "\n")
	}
	b.WriteString("\n_Mention me with `status` for this any time, or `status 7d` for a week of shipped work._")
	return b.String()
}

// reportLine is one item: the title linked to its thread, the app, what's next, then its links.
func reportLine(it reportItem, what string) string {
	title := it.title
	if len([]rune(title)) > 80 {
		title = string([]rune(title)[:79]) + "…"
	}
	title = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", "|", "¦").Replace(title)
	head := "*" + title + "*"
	if it.thread != "" {
		head = "<" + it.thread + "|" + title + ">"
	}
	links := []string{}
	if it.issue != "" {
		links = append(links, "<"+it.issue+"|issue>")
	}
	for _, p := range it.prs {
		links = append(links, "<"+p+"|"+prLabel(p)+">")
	}
	line := fmt.Sprintf("• %s (%s): %s", head, it.app, what)
	if len(links) > 0 {
		line += " · " + strings.Join(links, " · ")
	}
	return line
}

// prLabel is "fg-collect-core #266" for a PR URL.
func prLabel(url string) string {
	if repo, n, ok := gh.ParsePRURL(url); ok {
		return fmt.Sprintf("%s #%d", repo[strings.Index(repo, "/")+1:], n)
	}
	return "PR"
}

func (c *Coordinator) appName(key string) string {
	for _, a := range c.cfg.Apps {
		if a.Key == key {
			return a.Name
		}
	}
	return key
}

// threadLink is the Slack link to a request's thread: from memory, or from the marker in its issue.
func (c *Coordinator) threadLink(ctx context.Context, issueRepo string, issue int) string {
	c.mu.Lock()
	for _, r := range c.reqs {
		if r.App.IssueRepo == issueRepo && r.Issue == issue {
			ch, th := r.Channel, r.ThreadTS
			c.mu.Unlock()
			return c.slack.Permalink(ctx, ch, th)
		}
	}
	c.mu.Unlock()
	is, err := gh.GetIssue(ctx, issueRepo, issue)
	if err != nil {
		return ""
	}
	ch, th, _, _, ok := ParseMarker(is.Body)
	if !ok {
		return ""
	}
	return c.slack.Permalink(ctx, ch, th)
}

// postStatus answers a `status` mention in its thread.
func (c *Coordinator) postStatus(channel, ts string, days int) {
	ctx := c.ctx
	c.slack.React(ctx, channel, ts, "eyes")
	if _, err := c.slack.Post(ctx, slackbot.Message{Channel: channel, ThreadTS: ts, Text: c.statusReport(ctx, days)}); err != nil {
		log.Printf("status report: %v", err)
	}
}

// nextDailyReport is the next daily_report time after now, or zero when it's off.
func (c *Coordinator) nextDailyReport(now time.Time) time.Time {
	h, m, ok := c.cfg.DailyReportAt()
	if c.cfg.DailyReport == "" || !ok {
		return time.Time{}
	}
	loc := c.cfg.Location()
	n := now.In(loc)
	t := time.Date(n.Year(), n.Month(), n.Day(), h, m, 0, 0, loc)
	if !t.After(n) {
		t = time.Date(n.Year(), n.Month(), n.Day()+1, h, m, 0, 0, loc)
	}
	return t
}
