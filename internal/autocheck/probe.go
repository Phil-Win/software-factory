// Package autocheck runs the checks the factory does itself after a merge: a page loads, a value is what it
// should be, a screenshot looks right. Every request goes through one guard (GET and HEAD only, to the
// request's own addresses only), and every result is passed, failed or needs a person; anything the checker
// couldn't do or isn't sure of is never passed. It knows nothing of Slack or the run log.
package autocheck

import (
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"github.com/Phil-Win/software-factory/internal/config"
)

// Kinds of probe.
const (
	KindPage       = "page"       // a page or path answers with a status, optionally with some text
	KindValue      = "value"      // a JSON field (or a figure on a page) equals, is within a range, or exists
	KindScreenshot = "screenshot" // a page looks as expected, judged from a screenshot
)

// Probe is what a `factory` check step asks for. Expect, for a screenshot, is the step's own expectation;
// it isn't part of the probe the business analyst writes.
type Probe struct {
	Kind   string `json:"kind"`
	Repo   string `json:"repo"`
	Path   string `json:"path"`
	Status int    `json:"status"`
	Text   string `json:"text"`
	Field  string `json:"field"`
	Equals string `json:"equals"`
	Min    string `json:"min"`
	Max    string `json:"max"`
	Exists bool   `json:"exists"`
	Signin bool   `json:"signin"`

	Expect string `json:"-"`
}

const (
	maxPath  = 300
	maxValue = 200
)

// Clean trims a probe's text fields and caps them.
func Clean(p Probe) Probe {
	trim := func(s string, max int) string {
		s = strings.TrimSpace(s)
		if r := []rune(s); len(r) > max {
			return string(r[:max])
		}
		return s
	}
	p.Kind = strings.ToLower(strings.TrimSpace(p.Kind))
	p.Repo = strings.TrimSpace(p.Repo)
	p.Path = trim(p.Path, maxPath)
	p.Text, p.Field, p.Equals = trim(p.Text, maxValue), trim(p.Field, maxValue), trim(p.Equals, maxValue)
	p.Min, p.Max = trim(p.Min, 40), trim(p.Max, 40)
	return p
}

var (
	// Words that change something, as a path segment, a query key or value.
	changingWords = map[string]bool{}
	// Step text that changes something.
	changingTextRE = regexp.MustCompile(`(?i)\b(?:buy|purchase|sell|delete|remove|delist|relist|publish|refund|withdraw|transfer|cancel|submit|create|edit|update|save|send|approve|reject|reset|import|sync|trigger)\b`)
	wordSplitRE    = regexp.MustCompile(`[^a-z0-9]+`)
)

func init() {
	for _, w := range strings.Fields(`delete remove create update edit save submit send post put patch cancel buy purchase sell publish
		refund withdraw transfer import sync trigger reset approve reject logout signout`) {
		changingWords[w] = true
	}
}

// RepoByName returns the named repo from repos.
func RepoByName(repos []config.Repo, name string) (config.Repo, bool) {
	for _, r := range repos {
		if r.Name == name {
			return r, true
		}
	}
	return config.Repo{}, false
}

// Validate reports whether p may be checked automatically: its kind and fields fit, its repo is one of repos
// (the request's changed repos) with a live address, its path stays under that address, and nothing in it
// (path, query or the step's text) reads as a change. why says what's wrong when it may not.
func Validate(p Probe, repos []config.Repo, step string) (ok bool, why string) {
	p = Clean(p)
	switch p.Kind {
	case KindPage, KindScreenshot:
	case KindValue:
		n := 0
		if p.Equals != "" {
			n++
		}
		if p.Min != "" || p.Max != "" {
			n++
		}
		if p.Exists {
			n++
		}
		if n != 1 {
			return false, "a value check needs exactly one of equals, a range or exists"
		}
		if p.Field == "" && p.Text == "" {
			return false, "a value check needs a JSON field or the label of a figure on the page"
		}
		if p.Field == "" && p.Exists {
			return false, "a figure on a page needs equals or a range"
		}
	default:
		return false, fmt.Sprintf("%q isn't a kind of automatic check (page, value, screenshot)", p.Kind)
	}
	repo, found := RepoByName(repos, p.Repo)
	if !found {
		return false, fmt.Sprintf("repo %q isn't one this request changed", p.Repo)
	}
	if repo.LiveURL == "" {
		return false, fmt.Sprintf("repo %q has no live address", p.Repo)
	}
	if why := badPath(p.Path); why != "" {
		return false, why
	}
	if !underLive(URL(p, repo), repo.LiveURL) {
		return false, "the path isn't under the repo's live address"
	}
	for _, w := range wordSplitRE.Split(strings.ToLower(p.Path), -1) {
		if changingWords[w] {
			return false, fmt.Sprintf("the path reads as a change (%q)", w)
		}
	}
	if changingTextRE.MatchString(step) {
		return false, "the step reads as a change"
	}
	return true, ""
}

// badPath says what's wrong with a probe's path, or "".
func badPath(path string) string {
	switch {
	case path == "" || path[0] != '/':
		return "the path must start with /"
	case strings.Contains(path, "//"):
		return "the path must not contain //"
	case strings.Contains(path, ".."):
		return "the path must not contain .."
	case strings.ContainsAny(path, `\@#`):
		return `the path must not contain \, @ or #`
	case strings.Contains(path, "://"):
		return "the path must not contain an address"
	}
	for _, r := range path {
		if r <= ' ' || r == 0x7f || r == '<' || r == '>' || r == '"' {
			return "the path must not contain spaces, control characters, quotes or angle brackets"
		}
	}
	return ""
}

// underLive reports whether u is on live's scheme and host, under its path.
func underLive(u, live string) bool {
	pu, err1 := url.Parse(u)
	pl, err2 := url.Parse(live)
	if err1 != nil || err2 != nil || pu.User != nil || pu.Scheme != pl.Scheme || !strings.EqualFold(pu.Host, pl.Host) {
		return false
	}
	base := strings.TrimRight(pl.Path, "/")
	return pu.Path == base || strings.HasPrefix(pu.Path, base+"/")
}

// URL is the address a probe reads: the repo's live address and the probe's path.
func URL(p Probe, repo config.Repo) string {
	return strings.TrimRight(repo.LiveURL, "/") + p.Path
}
