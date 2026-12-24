package factory

import (
	"context"
	"fmt"
	"log"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/Phil-Win/software-factory/internal/runlog"
)

// Requests that wait for others. A request can name the ones it comes after: a line in its text
// ("After: #12, #13"), a reply in its thread ("after #12"), or the order of a split or plan
// (split.go, plan.go). It then opens as usual, but no step runs until every one of those has merged.
// The merge poll starts it, so the analyst reads the code as it is then. The wait is kept in the
// saved queue (persist.go), so a restart keeps it.
//
// A request it waits for can also end without shipping (closed, or split). That never starts the
// waiting one by itself: Phil is told once and decides.

// waitState is what a request waits for (guarded by Coordinator.mu; replaced, never edited).
type waitState struct {
	After   []string `json:"after"`             // owner/repo#n
	Text    string   `json:"text,omitempty"`    // the analyst's first job, when it hasn't read the request yet
	Stopped []string `json:"stopped,omitempty"` // of After, the ones Phil has been told won't merge
}

// releasedBA is the analyst's job for a request it had already read before the wait.
const releasedBA = "The requests this one waited for have merged, and your working directory now holds the latest code. " +
	"Read again what they changed, then go on: update the requirements (return them in full), or ask what's still unclear."

const refPattern = `(?:[\w.-]+/[\w.-]+)?#\d+`

var (
	refRE       = regexp.MustCompile(`^` + refPattern + `$`)
	issueURLRE  = regexp.MustCompile(`<?https://github\.com/([\w.-]+/[\w.-]+)/issues/(\d+)(?:\|[^>]*)?>?`)
	afterLineRE = regexp.MustCompile(`(?i)^[\s*_]*(?:after|waits? for)[\s*_]*:[\s*_]*(.+?)[\s*_.]*$`)
	afterCmdRE  = regexp.MustCompile(`(?i)^(?:after|waits? for)\s*:?\s+(.+?)[\s.!]*$`)
	startNowRE  = regexp.MustCompile(`(?i)^(?:start(?: it)?(?: now)?|don['’]?t wait|stop waiting)[\s.!]*$`)
	refSepRE    = regexp.MustCompile(`(?i)[\s,;&]+(?:and[\s,]+)?`)
)

// parseRefs reads a list of requests ("#12, owner/repo#13 and #14", or issue links) as full keys.
// "#12" is in repo. Anything else in the text makes it not a list.
func parseRefs(repo, text string) ([]string, bool) {
	refs, parts, ok := parseAfter(repo, text)
	return refs, ok && len(refs) > 0 && len(parts) == 0
}

// parseAfter is parseRefs that also takes plain numbers: the parts of a plan.
func parseAfter(repo, text string) (refs []string, parts []int, ok bool) {
	text = issueURLRE.ReplaceAllString(text, "$1#$2")
	for _, f := range refSepRE.Split(strings.TrimSpace(text), -1) {
		if f == "" {
			continue
		}
		if n, err := strconv.Atoi(f); err == nil {
			if !slices.Contains(parts, n) {
				parts = append(parts, n)
			}
			continue
		}
		if !refRE.MatchString(f) {
			return nil, nil, false
		}
		if strings.HasPrefix(f, "#") {
			f = repo + f
		}
		if !slices.Contains(refs, f) {
			refs = append(refs, f)
		}
	}
	return refs, parts, true
}

// afterLines reads the "After: #12" lines of a new request.
func afterLines(repo, text string) []string {
	var out []string
	for _, l := range strings.Split(text, "\n") {
		if m := afterLineRE.FindStringSubmatch(l); m != nil {
			if refs, ok := parseRefs(repo, m[1]); ok {
				out = appendNew(out, refs...)
			}
		}
	}
	return out
}

func appendNew(xs []string, more ...string) []string {
	for _, x := range more {
		if !slices.Contains(xs, x) {
			xs = append(xs, x)
		}
	}
	return xs
}

func keyParts(key string) (repo string, n int) {
	i := strings.LastIndex(key, "#")
	if i < 0 {
		return key, 0
	}
	n, _ = strconv.Atoi(key[i+1:])
	return key[:i], n
}

// depStates sorts the requests waited for into those still going and those that won't merge
// (closed, split, or not known here). Merged ones are in neither.
func (c *Coordinator) depStates(after []string) (open, stopped []string) {
	for _, k := range after {
		switch c.log.RequestOutcome(keyParts(k)) {
		case runlog.OutcomeMerged:
		case runlog.OutcomeOpen:
			open = append(open, k)
		default:
			stopped = append(stopped, k)
		}
	}
	return open, stopped
}

// unmerged is the requests of after that haven't merged.
func (c *Coordinator) unmerged(after []string) []string {
	open, stopped := c.depStates(after)
	return append(open, stopped...)
}

// depNames lists requests for a post, linked, with their titles.
func (c *Coordinator) depNames(keys []string) string {
	var out []string
	for _, k := range keys {
		repo, n := keyParts(k)
		s := fmt.Sprintf("<https://github.com/%s/issues/%d|#%d>", repo, n, n)
		if t := c.log.RequestTitle(repo, n); t != "" {
			s += " " + strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(t)
		}
		out = append(out, s)
	}
	return strings.Join(out, "; ")
}

func (c *Coordinator) waitOf(r *Request) *waitState {
	c.mu.Lock()
	defer c.mu.Unlock()
	return r.wait
}

const waitHelp = "Reply `start now` to start it anyway, `after #n` to wait for something else, or `close`."

// setAfter makes an existing request wait, or changes what it waits for.
func (c *Coordinator) setAfter(ctx context.Context, r *Request, after []string) {
	for _, k := range after {
		if c.log.RequestOutcome(keyParts(k)) == "" {
			c.say(ctx, r, "", fmt.Sprintf("I don't have a request %s, so nothing changed.", k))
			return
		}
	}
	if k := c.cycle(r, after); k != "" {
		c.say(ctx, r, "", fmt.Sprintf("Nothing changed: %s is this request, or already waits for it.", k))
		return
	}
	open, stopped := c.depStates(after)
	if len(open)+len(stopped) == 0 && c.waitOf(r) == nil {
		c.say(ctx, r, "", "That has merged already, so there's nothing to wait for.")
		return
	}
	c.mu.Lock()
	if r.Stage == "done" || r.pending > 0 || r.running || r.splitting || (r.wait == nil && (r.Stage == "build" || r.Stage == "pr")) {
		c.mu.Unlock()
		c.say(ctx, r, "", "A step is running or queued for this request, or it's already built, so it can't wait now. If a step is running, reply again once it finishes.")
		return
	}
	w := &waitState{After: after}
	if r.wait != nil {
		w.Text = r.wait.Text
	}
	r.wait = w
	c.mu.Unlock()
	c.persist()
	c.event(r, runlog.ActorOwner, "wait")
	c.say(ctx, r, "", "Waiting for "+c.depNames(append(open, stopped...))+". This starts by itself once that has merged.")
	c.checkWait(ctx, r)
}

// cycle returns the first of after that is r or waits for r, directly or through others.
func (c *Coordinator) cycle(r *Request, after []string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	waits := map[string][]string{}
	for _, q := range c.reqs {
		if q.wait != nil {
			waits[q.Key()] = q.wait.After
		}
	}
	seen := map[string]bool{}
	var reaches func(k string) bool
	reaches = func(k string) bool {
		if k == r.Key() {
			return true
		}
		if seen[k] {
			return false
		}
		seen[k] = true
		return slices.ContainsFunc(waits[k], reaches)
	}
	for _, k := range after {
		if reaches(k) {
			return k
		}
	}
	return ""
}

// checkWaits starts every waiting request whose requests have all merged. It runs with the poll.
func (c *Coordinator) checkWaits(ctx context.Context) {
	c.mu.Lock()
	var rs []*Request
	for _, r := range c.reqs {
		if r.wait != nil && r.Stage != "done" {
			rs = append(rs, r)
		}
	}
	c.mu.Unlock()
	sort.Slice(rs, func(i, j int) bool { return rs[i].Issue < rs[j].Issue })
	for _, r := range rs {
		c.checkWait(ctx, r)
	}
}

func (c *Coordinator) checkWait(ctx context.Context, r *Request) {
	w := c.waitOf(r)
	if w == nil {
		return
	}
	open, stopped := c.depStates(w.After)
	if len(open)+len(stopped) == 0 {
		c.release(ctx, r, w, "Merged: "+c.depNames(w.After)+". This request starts now.")
		return
	}
	if slices.Equal(stopped, w.Stopped) {
		return
	}
	nw := *w
	nw.Stopped = stopped
	c.mu.Lock()
	if r.wait != w {
		c.mu.Unlock()
		return // changed meanwhile
	}
	r.wait = &nw
	c.mu.Unlock()
	c.persist()
	if len(stopped) > 0 {
		c.say(ctx, r, "", ":warning: This waits for something that won't merge (closed, split up, or not a request here): "+
			c.depNames(stopped)+". "+waitHelp)
	}
}

// release ends the wait w and queues the request's next step.
func (c *Coordinator) release(ctx context.Context, r *Request, w *waitState, why string) {
	c.mu.Lock()
	if r.wait != w || r.Stage == "done" {
		c.mu.Unlock()
		return
	}
	r.wait = nil
	c.mu.Unlock()
	var j job
	switch {
	case w.Text != "":
		j = job{kind: "ba", req: r, text: w.Text}
	case len(r.PRs) > 0 || c.approved(r):
		j = c.retryJob(r)
	default:
		if err := c.refresh(ctx, r); err != nil {
			log.Printf("%s: moving to the latest base: %v", r.Key(), err)
		}
		j = job{kind: "ba", req: r, text: releasedBA}
	}
	c.event(r, runlog.ActorFactory, "start")
	c.enqueue(j) // saves the queue: the wait gone and the job in, together
	c.say(ctx, r, "", ":arrow_forward: "+why+c.pauseNote("next step"))
}

// refresh moves an unbuilt request's worktrees to the latest upstream/<base>.
func (c *Coordinator) refresh(ctx context.Context, r *Request) error {
	if err := c.prepare(ctx, r); err != nil {
		return err
	}
	if c.hasWork(r) {
		return nil
	}
	for _, repo := range r.App.Repos {
		dir := c.repoDir(r, repo)
		if _, err := git(ctx, dir, "fetch", "-q", "upstream"); err != nil {
			return err
		}
		if _, err := git(ctx, dir, "checkout", "-q", "--detach", "upstream/"+repo.BaseBranch()); err != nil {
			return err
		}
	}
	return nil
}

// followSplit points requests waiting for a request that was split at its parts instead.
func (c *Coordinator) followSplit(ctx context.Context, key string, parts []string) {
	c.mu.Lock()
	var moved []*Request
	for _, r := range c.reqs {
		if r.wait == nil || r.Stage == "done" || !slices.Contains(r.wait.After, key) {
			continue
		}
		w := &waitState{Text: r.wait.Text}
		for _, k := range r.wait.After {
			if k == key {
				w.After = appendNew(w.After, parts...)
			} else {
				w.After = appendNew(w.After, k)
			}
		}
		r.wait = w
		moved = append(moved, r)
	}
	c.mu.Unlock()
	if len(moved) == 0 {
		return
	}
	c.persist()
	for _, r := range moved {
		_, n := keyParts(key)
		c.say(ctx, r, "", fmt.Sprintf("#%d was split, so this now waits for its parts: %s.", n, c.depNames(parts)))
	}
}

// waitReply handles a thread reply about waiting: `after #n`, and anything said while the request
// waits. It reports whether the reply was one.
func (c *Coordinator) waitReply(ctx context.Context, r *Request, ts, text string) bool {
	if c.stage(r) == "done" {
		return false
	}
	text = strings.TrimSpace(text)
	if m := afterCmdRE.FindStringSubmatch(text); m != nil {
		if refs, ok := parseRefs(r.App.IssueRepo, m[1]); ok {
			c.slack.React(ctx, r.Channel, ts, "eyes")
			if c.stage(r) == "approval" && c.hasSplit(r) {
				go c.splitAfter(ctx, r, refs)
			} else {
				go c.setAfter(ctx, r, refs)
			}
			return true
		}
	}
	w := c.waitOf(r)
	switch {
	case w == nil:
		return false
	case startNowRE.MatchString(text):
		c.slack.React(ctx, r.Channel, ts, "eyes")
		c.event(r, runlog.ActorOwner, "start_now")
		go c.release(ctx, r, w, "Not waiting any longer. This request starts now.")
	case strings.EqualFold(text, "retry"):
		c.say(ctx, r, "", "This is waiting for "+c.depNames(c.unmerged(w.After))+". "+waitHelp)
	default:
		c.event(r, runlog.ActorOwner, "note")
		c.mu.Lock()
		r.Notes = append(r.Notes, text)
		c.mu.Unlock()
		c.persist()
		c.slack.React(ctx, r.Channel, ts, "memo")
	}
	return true
}
