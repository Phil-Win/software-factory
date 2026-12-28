package autocheck

// Acceptance tests for change 2026-12-26 (let the factory do the checks it can).
// Assumed API beyond the spec's names (the engineer matches these or tells the tester):
//   NewGuard(repos []config.Repo) *Guard
//   Env{Repos []config.Repo; Client *http.Client; Accounts map[string]Header; Now func() time.Time; Browser, Judge nil-able}
//   Header{Header, Value string}; Result.Evidence/At/Outcome as in the spec.
// Only httptest servers are used; no real network.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Phil-Win/software-factory/internal/config"
)

var t0 = time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)

func repoAt(name, live, account string) config.Repo {
	return config.Repo{Name: name, LiveURL: live, CheckerAccount: account}
}

// server counts every request it gets.
func server(t *testing.T, h http.HandlerFunc) (*httptest.Server, *int32) {
	t.Helper()
	var n int32
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&n, 1)
		h(w, r)
	}))
	t.Cleanup(s.Close)
	return s, &n
}

func env(s *httptest.Server, account string, accts map[string]Header) (Env, config.Repo) {
	r := repoAt("web", s.URL, account)
	g := NewGuard([]config.Repo{r})
	return Env{Repos: []config.Repo{r}, Client: g.Client(5*time.Second, nil), Accounts: accts, Now: func() time.Time { return t0 }}, r
}

// ---- R1/R2: Validate ---------------------------------------------------------------------------

func TestValidate(t *testing.T) {
	repos := []config.Repo{repoAt("web", "https://web.example/app", ""), repoAt("nolive", "", "")}
	ok := Probe{Kind: "page", Repo: "web", Path: "/items", Status: 200, Text: "Items"}
	for _, tc := range []struct {
		name string
		p    Probe
		step string
		want bool
	}{
		{"page", ok, "open the list", true},
		{"value range", Probe{Kind: "value", Repo: "web", Path: "/api/count", Field: "count", Min: "1", Max: "9"}, "", true},
		{"value exists", Probe{Kind: "value", Repo: "web", Path: "/api/x", Field: "items[0].price", Exists: true}, "", true},
		{"screenshot", Probe{Kind: "screenshot", Repo: "web", Path: "/home"}, "the page shows a chart", true},
		{"unknown kind", Probe{Kind: "click", Repo: "web", Path: "/x"}, "", false},
		{"unknown repo", Probe{Kind: "page", Repo: "other", Path: "/x"}, "", false},
		{"no live url", Probe{Kind: "page", Repo: "nolive", Path: "/x"}, "", false},
		{"value with no comparison", Probe{Kind: "value", Repo: "web", Path: "/a", Field: "n"}, "", false},
		{"dotdot", Probe{Kind: "page", Repo: "web", Path: "/a/../b"}, "", false},
		{"double slash", Probe{Kind: "page", Repo: "web", Path: "//evil.example/x"}, "", false},
		{"at sign", Probe{Kind: "page", Repo: "web", Path: "/x@evil.example"}, "", false},
		{"scheme", Probe{Kind: "page", Repo: "web", Path: "/http://evil.example"}, "", false},
		{"backslash", Probe{Kind: "page", Repo: "web", Path: `/a\b`}, "", false},
		{"fragment", Probe{Kind: "page", Repo: "web", Path: "/a#b"}, "", false},
		{"no leading slash", Probe{Kind: "page", Repo: "web", Path: "items"}, "", false},
		{"changing segment", Probe{Kind: "page", Repo: "web", Path: "/orders/delete"}, "", false},
		{"changing query", Probe{Kind: "page", Repo: "web", Path: "/orders?action=cancel"}, "", false},
		{"changing step text", ok, "Delete the first item", false},
	} {
		got, why := Validate(tc.p, repos, tc.step)
		if got != tc.want {
			t.Errorf("R2 %s: ok=%v (%s), want %v", tc.name, got, why, tc.want)
		}
		if !got && why == "" {
			t.Errorf("R2 %s: a rejection needs a reason", tc.name)
		}
	}
	// URL joins live_url and path.
	if u := URL(ok, repos[0]); u != "https://web.example/app/items" {
		t.Errorf("URL = %q", u)
	}
}

// ---- R4: Guard ---------------------------------------------------------------------------------

func TestGuardRefusesOtherMethodsAndSendsNothing(t *testing.T) {
	s, n := server(t, func(w http.ResponseWriter, r *http.Request) {})
	_, r := env(s, "", nil)
	c := NewGuard([]config.Repo{r}).Client(5*time.Second, nil)
	for _, m := range []string{"POST", "PUT", "PATCH", "DELETE", "OPTIONS"} {
		req, _ := http.NewRequest(m, s.URL+"/x", strings.NewReader("a=b"))
		if resp, err := c.Do(req); err == nil {
			resp.Body.Close()
			t.Errorf("R4: %s was sent", m)
		}
	}
	if *n != 0 {
		t.Errorf("R4: server saw %d requests, want 0", *n)
	}
	for _, m := range []string{"GET", "HEAD"} {
		req, _ := http.NewRequest(m, s.URL+"/x", nil)
		resp, err := c.Do(req)
		if err != nil {
			t.Fatalf("R4: %s refused: %v", m, err)
		}
		resp.Body.Close()
	}
}

func TestGuardAllow(t *testing.T) {
	g := NewGuard([]config.Repo{{Name: "a", LiveURL: "https://a.example/app", VersionURL: "https://v.example/version"}})
	for _, tc := range []struct {
		method, u string
		ok        bool
	}{
		{"GET", "https://a.example/x", true},
		{"HEAD", "https://v.example/version", true},
		{"POST", "https://a.example/x", false},
		{"GET", "https://other.example/x", false},
		{"GET", "ftp://a.example/x", false},
		{"GET", "https://user:pw@a.example/x", false},
	} {
		if err := g.Allow(tc.method, tc.u); (err == nil) != tc.ok {
			t.Errorf("R4: Allow(%s %s) = %v, want ok=%v", tc.method, tc.u, err, tc.ok)
		}
	}
}

func TestGuardRedirects(t *testing.T) {
	other, otherN := server(t, func(w http.ResponseWriter, r *http.Request) {})
	var gotAuth string
	s, _ := server(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/off":
			http.Redirect(w, r, other.URL+"/x", http.StatusFound)
		case "/in":
			http.Redirect(w, r, "/landed", http.StatusFound)
		case "/landed":
			gotAuth = r.Header.Get("Authorization")
		}
	})
	r := repoAt("web", s.URL, "")
	c := NewGuard([]config.Repo{r}).Client(5*time.Second, nil)
	if resp, err := c.Get(s.URL + "/off"); err == nil {
		resp.Body.Close()
		t.Error("R4: redirect to another host was followed")
	}
	if *otherN != 0 {
		t.Errorf("R4: off-list host got %d requests", *otherN)
	}
	resp, err := c.Get(s.URL + "/in")
	if err != nil {
		t.Fatalf("R4: redirect within the host refused: %v", err)
	}
	resp.Body.Close()
	_ = gotAuth
}

// ---- R5/R6: sign-in ----------------------------------------------------------------------------

func TestSigninWithoutAccountSendsNothing(t *testing.T) {
	s, n := server(t, func(w http.ResponseWriter, r *http.Request) {})
	e, _ := env(s, "admin", nil)
	res := Run(context.Background(), Probe{Kind: "page", Repo: "web", Path: "/home", Signin: true}, e)
	if res.Outcome != NeedsPhil || !strings.Contains(res.Reason, "no view-only account") {
		t.Errorf("R6: got %s %q", res.Outcome, res.Reason)
	}
	if *n != 0 {
		t.Errorf("R6: %d requests sent without an account", *n)
	}
}

func TestSigninWithAccountSendsOnlyGetWithThatHeader(t *testing.T) {
	var methods []string
	var auth []string
	var other []string
	s, _ := server(t, func(w http.ResponseWriter, r *http.Request) {
		methods = append(methods, r.Method)
		auth = append(auth, r.Header.Get("Authorization"))
		other = append(other, r.Header.Get("Cookie"))
		w.Write([]byte("hello"))
	})
	e, _ := env(s, "admin", map[string]Header{"admin": {Header: "Authorization", Value: "Bearer viewonly"}})
	res := Run(context.Background(), Probe{Kind: "page", Repo: "web", Path: "/home", Signin: true, Text: "hello"}, e)
	if res.Outcome != Passed {
		t.Fatalf("R6: %s %q", res.Outcome, res.Reason)
	}
	for i := range methods {
		if methods[i] != "GET" || auth[i] != "Bearer viewonly" || other[i] != "" {
			t.Errorf("R5/R6: request %d: %s auth=%q cookie=%q", i, methods[i], auth[i], other[i])
		}
	}
}

func TestOffListProbeIsNeedsPhilWithReason(t *testing.T) { // R4 acceptance
	s, _ := server(t, func(w http.ResponseWriter, r *http.Request) {})
	e, _ := env(s, "", nil)
	e.Repos = []config.Repo{repoAt("web", "https://elsewhere.invalid", "")} // URL is not on the guard's list
	res := Run(context.Background(), Probe{Kind: "page", Repo: "web", Path: "/x"}, e)
	if res.Outcome != NeedsPhil || res.Reason == "" {
		t.Errorf("R4: got %s %q", res.Outcome, res.Reason)
	}
}

// ---- R10/R12: outcomes -------------------------------------------------------------------------

func TestRunOutcomes(t *testing.T) {
	for _, tc := range []struct {
		name string
		h    http.HandlerFunc
		p    Probe
		want Outcome
	}{
		{"200 with text", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("<p>Items</p>")) }, Probe{Kind: "page", Path: "/", Text: "Items"}, Passed},
		{"500", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(500) }, Probe{Kind: "page", Path: "/"}, Failed},
		{"expected 404", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(404) }, Probe{Kind: "page", Path: "/", Status: 404}, Passed},
		{"403 unexpected", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(403) }, Probe{Kind: "page", Path: "/"}, NeedsPhil},
		{"text absent", func(w http.ResponseWriter, r *http.Request) {
			w.Write([]byte("<html><body><h1>Welcome</h1><p>plenty of normal page text here to read</p></body></html>"))
		}, Probe{Kind: "page", Path: "/", Text: "Items"}, Failed},
		{"text absent, error banner", func(w http.ResponseWriter, r *http.Request) {
			w.Write([]byte("<html><body><div class=error>Something went wrong. Page not found.</div></body></html>"))
		}, Probe{Kind: "page", Path: "/", Text: "Items"}, NeedsPhil},
		{"script shell, no browser", func(w http.ResponseWriter, r *http.Request) {
			w.Write([]byte(`<html><body><div id="root"></div><script src="/a.js"></script></body></html>`))
		}, Probe{Kind: "page", Path: "/", Text: "Items"}, NeedsPhil},
		{"value in range", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{"count": 5}`)) }, Probe{Kind: "value", Path: "/", Field: "count", Min: "1", Max: "9"}, Passed},
		{"value out of range", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{"count": 50}`)) }, Probe{Kind: "value", Path: "/", Field: "count", Min: "1", Max: "9"}, Failed},
		{"value equals number", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{"n": 5.0}`)) }, Probe{Kind: "value", Path: "/", Field: "n", Equals: "5"}, Passed},
		{"nested field exists", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{"items":[{"price":3}]}`)) }, Probe{Kind: "value", Path: "/", Field: "items[0].price", Exists: true}, Passed},
		{"unreadable json", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`<html>`)) }, Probe{Kind: "value", Path: "/", Field: "n", Equals: "1"}, NeedsPhil},
		{"field missing", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{"a":1}`)) }, Probe{Kind: "value", Path: "/", Field: "n", Equals: "1"}, NeedsPhil},
		{"screenshot without browser", func(w http.ResponseWriter, r *http.Request) {}, Probe{Kind: "screenshot", Path: "/"}, NeedsPhil},
	} {
		s, _ := server(t, tc.h)
		e, _ := env(s, "", nil)
		tc.p.Repo = "web"
		res := Run(context.Background(), tc.p, e)
		if res.Outcome != tc.want {
			t.Errorf("R10 %s: got %s (%s), want %s", tc.name, res.Outcome, res.Reason, tc.want)
		}
		if res.At.IsZero() {
			t.Errorf("R11 %s: no time on the result", tc.name)
		}
		if res.Outcome == NeedsPhil && (res.Saw == "" || res.Unsure == "" || res.Guess == "" || !res.Valid()) {
			t.Errorf("R10 %s: needs-Phil must carry saw/unsure/guess: %+v", tc.name, res)
		}
	}
}

func TestTimeoutAndNoServerAreNeverPassed(t *testing.T) { // R10/R18
	s, _ := server(t, func(w http.ResponseWriter, r *http.Request) { time.Sleep(400 * time.Millisecond) })
	r := repoAt("web", s.URL, "")
	e := Env{Repos: []config.Repo{r}, Client: NewGuard([]config.Repo{r}).Client(50*time.Millisecond, nil), Now: func() time.Time { return t0 }}
	res := Run(context.Background(), Probe{Kind: "page", Repo: "web", Path: "/"}, e)
	if res.Outcome != NeedsPhil {
		t.Errorf("R10: timeout gave %s", res.Outcome)
	}
	s.Close()
	res = Run(context.Background(), Probe{Kind: "value", Repo: "web", Path: "/", Field: "a", Exists: true}, e)
	if res.Outcome != NeedsPhil {
		t.Errorf("R10: unreachable gave %s", res.Outcome)
	}
	cctx, cancel := context.WithCancel(context.Background())
	cancel()
	if res := Run(cctx, Probe{Kind: "page", Repo: "web", Path: "/"}, e); res.Outcome == Passed {
		t.Error("R10: a cancelled run passed")
	}
}

// ---- R11: evidence -----------------------------------------------------------------------------

func TestEvidenceCappedAndRedacted(t *testing.T) {
	long := strings.Repeat("filler text ", 5000) + " TARGET " + strings.Repeat("more ", 5000)
	if got := Excerpt(long, "TARGET"); len(got) > 500 || !strings.Contains(got, "TARGET") {
		t.Errorf("R11: excerpt len %d, has target %v", len(got), strings.Contains(got, "TARGET"))
	}
	for _, s := range []string{
		"mail bob@example.com now", "0x" + strings.Repeat("ab", 20), "cert 123456789012", "wallet 9xQeWvG816bUx9EPjHmaT23yvVM2ZWbrrpZb9PusVFin",
	} {
		if got := Redact(s); !strings.Contains(got, "[hidden]") || strings.ContainsAny(got, "@") || strings.Contains(got, "123456789012") || strings.Contains(got, "9xQeWv") || strings.Contains(got, "0xab") {
			t.Errorf("R11: Redact(%q) = %q", s, got)
		}
	}
	// A page with a 50 KB body: stored evidence stays small and carries a time.
	s, _ := server(t, func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("<p>" + long + "</p>")) })
	e, _ := env(s, "", nil)
	res := Run(context.Background(), Probe{Kind: "page", Repo: "web", Path: "/", Text: "TARGET"}, e)
	if res.Outcome != Passed || len(res.Evidence) > 500 || !res.At.Equal(t0) {
		t.Errorf("R11: %s len=%d at=%v", res.Outcome, len(res.Evidence), res.At)
	}
	// A field named email is stored as [hidden].
	s2, _ := server(t, func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{"owner_email":"bob@example.com"}`)) })
	e2, _ := env(s2, "", nil)
	res = Run(context.Background(), Probe{Kind: "value", Repo: "web", Path: "/", Field: "owner_email", Exists: true}, e2)
	if strings.Contains(res.Evidence, "bob@") || !strings.Contains(res.Evidence, "[hidden]") {
		t.Errorf("R11: evidence %q", res.Evidence)
	}
}

// ---- R12: judge --------------------------------------------------------------------------------

func TestJudgeVerdicts(t *testing.T) {
	for _, tc := range []struct {
		name string
		v    Verdict
		err  error
		want Outcome
	}{
		{"high pass", Verdict{Pass: true, Confidence: "high"}, nil, Passed},
		{"high fail", Verdict{Pass: false, Confidence: "high", Why: "blank"}, nil, Failed},
		{"medium pass", Verdict{Pass: true, Confidence: "medium"}, nil, NeedsPhil},
		{"low fail", Verdict{Pass: false, Confidence: "low"}, nil, NeedsPhil},
		{"error", Verdict{}, context.DeadlineExceeded, NeedsPhil},
	} {
		got := FromVerdict(tc.v, tc.err, t0)
		if got.Outcome != tc.want {
			t.Errorf("R12 %s: got %s want %s", tc.name, got.Outcome, tc.want)
		}
		if got.Outcome == NeedsPhil && !got.Valid() {
			t.Errorf("R12 %s: needs-Phil lacks saw/unsure/guess", tc.name)
		}
	}
}

// ---- R8/R9: version ----------------------------------------------------------------------------

func TestReadVersion(t *testing.T) {
	for _, tc := range []struct {
		body, field, want string
		err               bool
	}{
		{`{"commit":"abc1234def"}`, "commit", "abc1234def", false},
		{`{"build":{"sha":"0123456789abcdef0123456789abcdef01234567"}}`, "build.sha", "0123456789abcdef0123456789abcdef01234567", false},
		{`{"commit":"not-a-commit"}`, "commit", "", true},
		{`{"commit":"abc"}`, "commit", "", true},
		{`<html>`, "commit", "", true},
		{`{}`, "commit", "", true},
	} {
		s, _ := server(t, func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(tc.body)) })
		u, _ := url.Parse(s.URL)
		g := NewGuard([]config.Repo{{Name: "a", LiveURL: "https://x.example", VersionURL: u.String()}})
		got, err := ReadVersion(context.Background(), g.Client(5*time.Second, nil), s.URL, tc.field)
		if (err != nil) != tc.err || got != tc.want {
			t.Errorf("R8 %s: got %q, %v", tc.body, got, err)
		}
	}
}
