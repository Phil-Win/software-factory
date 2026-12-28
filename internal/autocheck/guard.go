package autocheck

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/Phil-Win/software-factory/internal/config"
)

// ErrRefused is a request the guard didn't let out.
type ErrRefused struct{ Why string }

func (e *ErrRefused) Error() string { return "refused: " + e.Why }

// IsRefused reports whether err is (or wraps) a refusal by the guard.
func IsRefused(err error) (string, bool) {
	var r *ErrRefused
	if errors.As(err, &r) {
		return r.Why, true
	}
	return "", false
}

// Guard is the only door out: GET and HEAD, to the hosts of the request's live and version addresses.
type Guard struct {
	hosts map[string]bool
}

// NewGuard allows the hosts of repos' live and version addresses.
func NewGuard(repos []config.Repo) *Guard {
	g := &Guard{hosts: map[string]bool{}}
	for _, r := range repos {
		for _, a := range []string{r.LiveURL, r.VersionURL} {
			if u, err := url.Parse(a); err == nil && a != "" && u.Host != "" {
				g.hosts[strings.ToLower(u.Host)] = true
			}
		}
	}
	return g
}

// Allow says why a request may not go out, or nil when it may.
func (g *Guard) Allow(method, raw string) error {
	if method != http.MethodGet && method != http.MethodHead {
		return &ErrRefused{"only GET and HEAD are allowed, not " + method}
	}
	u, err := url.Parse(raw)
	if err != nil {
		return &ErrRefused{"the address can't be read"}
	}
	if u.Scheme != "https" && u.Scheme != "http" {
		return &ErrRefused{"only http and https addresses are allowed"}
	}
	if u.User != nil {
		return &ErrRefused{"addresses with a user name aren't allowed"}
	}
	if g == nil || !g.hosts[strings.ToLower(u.Host)] {
		return &ErrRefused{"host " + u.Hostname() + " isn't one of the request's addresses"}
	}
	return nil
}

// Header is a header a view-only account sends.
type Header struct {
	Header string `json:"header"`
	Value  string `json:"value"`
}

type guardTransport struct {
	g       *Guard
	next    http.RoundTripper
	headers map[string]Header
}

func (t *guardTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if err := t.g.Allow(req.Method, req.URL.String()); err != nil {
		if req.Body != nil {
			req.Body.Close()
		}
		return nil, err
	}
	if h, ok := t.headers[strings.ToLower(req.URL.Host)]; ok && h.Header != "" && req.Header.Get(h.Header) == "" {
		req = req.Clone(req.Context())
		req.Header.Set(h.Header, h.Value)
	}
	return t.next.RoundTrip(req)
}

const maxRedirects = 5

// Client is an http.Client that can only send what Allow lets out, follows redirects only within the allowed
// hosts, keeps no cookies, and adds headers[host] to requests for that host.
func (g *Guard) Client(timeout time.Duration, headers map[string]Header) *http.Client {
	next := http.DefaultTransport.(*http.Transport).Clone()
	next.Proxy = nil
	return &http.Client{
		Timeout:   timeout,
		Transport: &guardTransport{g: g, next: next, headers: headers},
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= maxRedirects {
				return &ErrRefused{fmt.Sprintf("more than %d redirects", maxRedirects)}
			}
			if err := g.Allow(req.Method, req.URL.String()); err != nil {
				return fmt.Errorf("redirect: %w", err)
			}
			return nil
		},
	}
}
