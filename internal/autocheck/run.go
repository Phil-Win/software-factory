package autocheck

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/Phil-Win/software-factory/internal/config"
)

// maxBody caps what is read of an answer.
const maxBody = 1 << 20

// Browser renders pages for the checks that need one. Every request it makes goes through the guard.
type Browser interface {
	// Text is a page's visible text once its scripts have run.
	Text(ctx context.Context, url string, h *Header) (string, error)
	// Screenshot is a PNG of the page, and the requests the guard refused while it loaded.
	Screenshot(ctx context.Context, url string, h *Header) (png []byte, refused []string, err error)
}

// Judge looks at a screenshot and says whether it shows what expect says, with no tools.
type Judge func(ctx context.Context, png []byte, expect string) (Verdict, error)

// Env is what a check runs with. Client must come from Guard.Client. Browser and Judge may be nil: the
// checks that need them then need a person.
type Env struct {
	Repos    []config.Repo     // the request's changed repos
	Client   *http.Client      // the guarded client
	Accounts map[string]Header // view-only accounts by name (checker_account)
	Now      func() time.Time
	Browser  Browser
	Judge    Judge
}

func (e Env) now() time.Time {
	if e.Now != nil {
		return e.Now()
	}
	return time.Now()
}

// Run runs one probe and returns its result. It never returns Passed for a check that didn't run, got an
// unreadable answer or is unsure.
func Run(ctx context.Context, p Probe, e Env) Result {
	p = Clean(p)
	at := e.now()
	repo, ok := RepoByName(e.Repos, p.Repo)
	if !ok || repo.LiveURL == "" {
		return needsPhil(at, "its repo has no live address the checker may use", "", "", "")
	}
	u := URL(p, repo)
	var acct *Header
	if p.Signin {
		h, ok := e.Accounts[repo.CheckerAccount]
		if repo.CheckerAccount == "" || !ok || h.Header == "" {
			return needsPhil(at, "no view-only account", "Nothing: the page needs sign-in and there's no view-only account for it, so nothing was sent.",
				"Whether the page shows what it should.", "")
		}
		acct = &h
	}
	if e.Client == nil {
		return needsPhil(at, "the checker has no way to send requests", "", "", "")
	}
	if p.Kind == KindScreenshot {
		return screenshot(ctx, p, e, u, acct, at)
	}
	status, ctype, body, err := get(ctx, e.Client, u, acct)
	if err != nil {
		return transportFailure(at, err)
	}
	switch p.Kind {
	case KindPage:
		return page(ctx, p, e, u, acct, at, status, ctype, body)
	case KindValue:
		return value(ctx, p, e, u, acct, at, status, ctype, body)
	}
	return needsPhil(at, "unknown kind of check "+strconv.Quote(p.Kind), "", "", "")
}

func get(ctx context.Context, c *http.Client, u string, acct *Header) (int, string, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return 0, "", "", err
	}
	if acct != nil {
		req.Header.Set(acct.Header, acct.Value)
	}
	resp, err := c.Do(req)
	if err != nil {
		return 0, "", "", err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return 0, "", "", err
	}
	return resp.StatusCode, resp.Header.Get("Content-Type"), string(b), nil
}

// transportFailure is a request that got no answer: refused, timed out, cancelled or unreachable.
func transportFailure(at time.Time, err error) Result {
	if why, ok := IsRefused(err); ok {
		return needsPhil(at, "refused: "+why, "Nothing: the request wasn't sent.", "Whether the page shows what it should.", "")
	}
	var ne net.Error
	switch {
	case errors.Is(err, context.Canceled):
		return needsPhil(at, "the check was stopped before it got an answer", "", "", "")
	case errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &ne) && ne.Timeout()):
		return needsPhil(at, "timed out", "No answer in time.", "Whether the page is up or just slow.", "")
	}
	return needsPhil(at, "couldn't reach it: "+firstLine(Redact(err.Error())), "No answer.", "Whether the page is up.", "")
}

func statusLine(status int, ctype string) string {
	ct, _, _ := strings.Cut(ctype, ";")
	return strings.TrimSpace(fmt.Sprintf("HTTP %d %s", status, strings.TrimSpace(ct)))
}

func isHTML(ctype, body string) bool {
	return strings.Contains(strings.ToLower(ctype), "html") || strings.Contains(strings.ToLower(body[:min(len(body), 512)]), "<html")
}

// signinStatus is a status that asked for sign-in or refused access.
func signinStatus(s int) bool { return s == http.StatusUnauthorized || s == http.StatusForbidden }

func page(ctx context.Context, p Probe, e Env, u string, acct *Header, at time.Time, status int, ctype, body string) Result {
	want := p.Status
	if want == 0 {
		want = http.StatusOK
	}
	line := statusLine(status, ctype)
	if status != want {
		if signinStatus(status) {
			return needsPhil(at, fmt.Sprintf("it asked for sign-in (status %d)", status), line, "Whether the page works for someone signed in.",
				"fail: it refused access, which may only mean the checker isn't signed in")
		}
		return failed(at, fmt.Sprintf("status %d, wanted %d", status, want), line+"; "+Excerpt(textOf(ctype, body), ""), status)
	}
	if p.Text == "" {
		return passed(at, line, status)
	}
	text := textOf(ctype, body)
	if containsFold(text, p.Text) {
		return passed(at, Excerpt(text, p.Text), status)
	}
	if isHTML(ctype, body) && scriptDrawn(body, text) {
		if e.Browser == nil {
			return needsPhil(at, "the page is drawn by script and there's no browser to read it", line+"; the page had almost no text without its scripts",
				fmt.Sprintf("Whether %q shows once the page has loaded.", p.Text), "pass: the page answered "+strconv.Itoa(status))
		}
		rendered, err := e.Browser.Text(ctx, u, acct)
		if err != nil {
			return needsPhil(at, "the browser couldn't load the page: "+firstLine(Redact(err.Error())), line, "", "pass: the page answered "+strconv.Itoa(status))
		}
		text = oneLine(rendered, 1<<20)
		if containsFold(text, p.Text) {
			return passed(at, Excerpt(text, p.Text), status)
		}
	}
	if errorBanner(text) {
		return needsPhil(at, "the expected text is missing and the page shows an error or sign-in message", Excerpt(text, ""),
			fmt.Sprintf("Whether %q is missing because of that message.", p.Text), "fail: the expected text isn't on the page")
	}
	return failed(at, fmt.Sprintf("%q isn't on the page", p.Text), line+"; "+Excerpt(text, ""), status)
}

func textOf(ctype, body string) string {
	if isHTML(ctype, body) {
		return pageText(body)
	}
	return oneLine(body, maxBody)
}

func containsFold(s, sub string) bool {
	return strings.Contains(strings.ToLower(s), strings.ToLower(strings.TrimSpace(sub)))
}

func value(ctx context.Context, p Probe, e Env, u string, acct *Header, at time.Time, status int, ctype, body string) Result {
	line := statusLine(status, ctype)
	if status < 200 || status > 299 {
		if signinStatus(status) {
			return needsPhil(at, fmt.Sprintf("it asked for sign-in (status %d)", status), line, "Whether the value is right for someone signed in.",
				"fail: it refused access, which may only mean the checker isn't signed in")
		}
		return failed(at, fmt.Sprintf("status %d, wanted a 2xx answer", status), line, status)
	}
	if p.Field == "" {
		return figure(ctx, p, e, u, acct, at, status, ctype, body)
	}
	dec := json.NewDecoder(strings.NewReader(body))
	dec.UseNumber()
	var doc any
	if err := dec.Decode(&doc); err != nil {
		return needsPhil(at, "the answer isn't readable JSON", line+"; "+Excerpt(textOf(ctype, body), ""), "What the value is.", "")
	}
	v, found := Lookup(doc, p.Field)
	if !found {
		return needsPhil(at, fmt.Sprintf("field %q isn't in the answer", p.Field), line+"; "+Excerpt(oneLine(body, maxBody), ""),
			"Whether the field moved or the path written for the check is wrong.", "fail: the field isn't there")
	}
	ev := p.Field + " = " + shown(p.Field, v)
	return compare(p, v, at, ev, status)
}

// shown is a value as evidence: hidden when its field identifies someone or something.
func shown(field string, v any) string {
	last := field
	if i := strings.LastIndexAny(field, ".["); i >= 0 {
		last = field[i+1:]
	}
	if sensitiveFieldRE.MatchString(last) {
		kind := "text"
		switch v.(type) {
		case json.Number:
			kind = "number"
		case nil:
			kind = "null"
		case bool:
			kind = "true/false"
		case map[string]any, []any:
			kind = "object"
		}
		return "[hidden] (" + kind + ")"
	}
	return oneLine(Redact(scalar(v)), maxValue)
}

func scalar(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case json.Number:
		return x.String()
	case nil:
		return "null"
	}
	b, _ := json.Marshal(v)
	return string(b)
}

func number(s string) (*big.Float, bool) {
	f, ok := new(big.Float).SetString(strings.TrimSpace(s))
	return f, ok
}

// compare checks a found value against the probe's expectation: the only place a value check passes.
func compare(p Probe, v any, at time.Time, ev string, status int) Result {
	switch {
	case p.Exists:
		if v == nil {
			return failed(at, fmt.Sprintf("%s is null", p.Field), ev, status)
		}
		return passed(at, ev, status)
	case p.Equals != "":
		got := scalar(v)
		a, okA := number(got)
		b, okB := number(p.Equals)
		if _, isStr := v.(string); okA && okB && !isStr {
			if a.Cmp(b) == 0 {
				return passed(at, ev, status)
			}
		} else if got == p.Equals {
			return passed(at, ev, status)
		}
		return failed(at, fmt.Sprintf("the value isn't %s", p.Equals), ev, status)
	default:
		n, ok := number(scalar(v))
		if !ok {
			return needsPhil(at, "the value isn't a number", ev, "Whether the value is in range.", "fail: it isn't a number")
		}
		if p.Min != "" {
			if lo, ok := number(p.Min); !ok {
				return needsPhil(at, "the check's minimum isn't a number", ev, "", "")
			} else if n.Cmp(lo) < 0 {
				return failed(at, fmt.Sprintf("the value is under %s", p.Min), ev, status)
			}
		}
		if p.Max != "" {
			if hi, ok := number(p.Max); !ok {
				return needsPhil(at, "the check's maximum isn't a number", ev, "", "")
			} else if n.Cmp(hi) > 0 {
				return failed(at, fmt.Sprintf("the value is over %s", p.Max), ev, status)
			}
		}
		return passed(at, ev, status)
	}
}

var figureRE = regexp.MustCompile(`-?\$?\d[\d,]*(?:\.\d+)?`)

// figure checks a figure shown next to a label on a page.
func figure(ctx context.Context, p Probe, e Env, u string, acct *Header, at time.Time, status int, ctype, body string) Result {
	text := textOf(ctype, body)
	f, ok := figureAfter(text, p.Text)
	if !ok && isHTML(ctype, body) && scriptDrawn(body, text) && e.Browser != nil {
		if rendered, err := e.Browser.Text(ctx, u, acct); err == nil {
			text = oneLine(rendered, 1<<20)
			f, ok = figureAfter(text, p.Text)
		}
	}
	if !ok {
		return needsPhil(at, fmt.Sprintf("no figure found next to %q", p.Text), Excerpt(text, p.Text),
			"Whether the figure is missing or drawn in a way the checker can't read.", "")
	}
	return compare(Probe{Field: p.Text, Equals: p.Equals, Min: p.Min, Max: p.Max}, json.Number(f), at, p.Text+": "+f, status)
}

// figureAfter is the first number within 60 characters after label in text.
func figureAfter(text, label string) (string, bool) {
	i := strings.Index(strings.ToLower(text), strings.ToLower(label))
	if label == "" || i < 0 {
		return "", false
	}
	rest := text[i+len(label):]
	if len(rest) > 60 {
		rest = rest[:60]
	}
	m := figureRE.FindString(rest)
	if m == "" {
		return "", false
	}
	return strings.NewReplacer("$", "", ",", "").Replace(m), true
}

// Lookup finds a dotted path with [n] indexes (items[0].price) in decoded JSON.
func Lookup(doc any, path string) (any, bool) {
	cur := doc
	for _, part := range strings.Split(path, ".") {
		name, rest, _ := strings.Cut(part, "[")
		if name != "" {
			m, ok := cur.(map[string]any)
			if !ok {
				return nil, false
			}
			if cur, ok = m[name]; !ok {
				return nil, false
			}
		}
		for rest != "" {
			idx, after, ok := strings.Cut(rest, "]")
			if !ok {
				return nil, false
			}
			n, err := strconv.Atoi(idx)
			arr, isArr := cur.([]any)
			if err != nil || !isArr || n < 0 || n >= len(arr) {
				return nil, false
			}
			cur = arr[n]
			rest = strings.TrimPrefix(after, "[")
		}
	}
	return cur, true
}

func screenshot(ctx context.Context, p Probe, e Env, u string, acct *Header, at time.Time) Result {
	if e.Browser == nil {
		return needsPhil(at, "no screenshot support", "Nothing: there's no browser to take the screenshot.", "Whether the page looks as it should.", "")
	}
	if e.Judge == nil {
		return needsPhil(at, "no way to judge the screenshot", "", "Whether the page looks as it should.", "")
	}
	// The main page must be allowed before the browser starts.
	if err := guardOf(e).Allow(http.MethodGet, u); err != nil {
		return transportFailure(at, err)
	}
	img, refused, err := e.Browser.Screenshot(ctx, u, acct)
	if err != nil {
		if why, ok := IsRefused(err); ok {
			return needsPhil(at, "refused: "+why, "Nothing: the page wasn't loaded.", "Whether the page looks as it should.", "")
		}
		return needsPhil(at, "the browser couldn't take the screenshot: "+firstLine(Redact(err.Error())), "", "Whether the page looks as it should.", "")
	}
	v, err := e.Judge(ctx, img, p.Expect)
	r := FromVerdict(v, err, at)
	r.Image = img
	if len(refused) > 0 {
		note := fmt.Sprintf(" (the page tried %d request(s) the checker refused: %s)", len(refused), strings.Join(refused, ", "))
		r.Evidence = cap500(r.Evidence + note)
		if r.Outcome == NeedsPhil {
			r.Saw = cap500(r.Saw + note)
		}
	}
	return r
}

// guardOf is the guard behind e.Client, or one built from e.Repos.
func guardOf(e Env) *Guard {
	if t, ok := e.Client.Transport.(*guardTransport); ok {
		return t.g
	}
	return NewGuard(e.Repos)
}

// ReadVersion reads the commit a version address reports: a JSON answer with the commit at field (dotted).
func ReadVersion(ctx context.Context, c *http.Client, u, field string) (string, error) {
	status, _, body, err := get(ctx, c, u, nil)
	if err != nil {
		return "", err
	}
	if status != http.StatusOK {
		return "", fmt.Errorf("the version address answered %d", status)
	}
	dec := json.NewDecoder(bytes.NewReader([]byte(body)))
	dec.UseNumber()
	var doc any
	if err := dec.Decode(&doc); err != nil {
		return "", errors.New("the version address's answer isn't JSON")
	}
	if field == "" {
		field = "commit"
	}
	v, ok := Lookup(doc, field)
	s, isStr := v.(string)
	if !ok || !isStr {
		return "", fmt.Errorf("the version address's answer has no %q", field)
	}
	s = strings.ToLower(strings.TrimSpace(s))
	if !commitRE.MatchString(s) {
		return "", fmt.Errorf("the version address reports %q, not a commit", oneLine(s, 60))
	}
	return s, nil
}

var commitRE = regexp.MustCompile(`^[0-9a-f]{7,40}$`)

// hostOf is the host of an address, for logs and evidence.
func hostOf(u string) string {
	p, err := url.Parse(u)
	if err != nil {
		return ""
	}
	return p.Host
}
