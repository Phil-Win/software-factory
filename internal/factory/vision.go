package factory

import (
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/Phil-Win/software-factory/internal/gh"
)

// Phil's vision for a suite: the Markdown files in vision/ of the app's issue repo (the suite's hq
// repo), read from its default branch. Every role gets them in its system prompt, so requirements,
// specs and (later) the lead's decisions follow what Phil is trying to achieve. They're written
// with the analyst through a normal request, like any other change to the hq repo.

const (
	visionDir   = "vision"
	visionCap   = 40000 // characters: the vision is context, not the whole wiki
	visionCache = 10 * time.Minute
)

type visionEntry struct {
	text string
	at   time.Time
}

// vision is the vision section for r's system prompt, or "" when the hq repo has none.
func (c *Coordinator) vision(r *Request) string {
	if c.ctx == nil || c.now == nil || r.App == nil || r.App.IssueRepo == "" {
		return "" // a coordinator built without New (tests), or a request with no issue repo
	}
	repo := r.App.IssueRepo
	c.mu.Lock()
	if c.visions == nil {
		c.visions = map[string]visionEntry{}
	}
	e, ok := c.visions[repo]
	c.mu.Unlock()
	if ok && c.now().Sub(e.at) < visionCache {
		return e.text
	}
	docs, err := gh.DirDocs(c.ctx, repo, visionDir)
	text := visionText(repo, docs)
	if err != nil {
		// Keep the last good copy (or none) and don't ask again until the cache runs out.
		log.Printf("reading %s/%s: %v", repo, visionDir, err)
		text = e.text
	}
	c.mu.Lock()
	c.visions[repo] = visionEntry{text: text, at: c.now()}
	c.mu.Unlock()
	return text
}

func visionText(repo string, docs []gh.DocFile) string {
	if len(docs) == 0 {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "\n\n# Phil's vision\n\nWhat Phil is trying to achieve, from `%s/` in %s. Requirements, specs and decisions "+
		"follow it. When a request or a choice conflicts with it, say so and ask; don't decide against it.\n", visionDir, repo)
	for _, d := range docs {
		fmt.Fprintf(&b, "\n## %s\n\n%s\n", d.Name, strings.TrimSpace(d.Text))
	}
	s := b.String()
	if len(s) > visionCap {
		s = s[:visionCap] + "\n\n(The vision is longer than this; the rest was cut. Read it in the hq repo if you need it.)\n"
	}
	return s
}
