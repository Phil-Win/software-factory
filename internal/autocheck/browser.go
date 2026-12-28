package autocheck

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"
)

// Chrome is a headless Chromium driven over the DevTools protocol on a pipe (--remote-debugging-pipe:
// requests on fd 3, answers on fd 4, NUL-separated JSON), so no extra library is needed. Every request a
// page makes is paused (Fetch, request stage) and goes through the guard: refused ones fail, allowed ones
// carry the view-only account's header only to the host it belongs to. Each page gets a fresh profile, so
// no cookies or sign-ins ever carry over.
type Chrome struct {
	Binary string
	Guard  *Guard
	// AccountHost is the host the account header (passed to Text and Screenshot) may go to.
	AccountHost string
	Timeout     time.Duration // per page; default 45 seconds
	Settle      time.Duration // after the load event; default 1.5 seconds
}

// NewChrome returns a browser for the guard's hosts, or nil when binary isn't there.
func NewChrome(binary string, g *Guard) *Chrome {
	if binary == "" {
		return nil
	}
	if st, err := os.Stat(binary); err != nil || st.IsDir() {
		return nil
	}
	return &Chrome{Binary: binary, Guard: g}
}

// Text is the page's visible text once loaded.
func (c *Chrome) Text(ctx context.Context, u string, h *Header) (string, error) {
	var text string
	_, err := c.page(ctx, u, h, func(s *cdpSession) error {
		raw, err := s.call(ctx, "Runtime.evaluate", map[string]any{"expression": "document.body ? document.body.innerText : ''", "returnByValue": true})
		if err != nil {
			return err
		}
		var r struct {
			Result struct {
				Value string `json:"value"`
			} `json:"result"`
		}
		if err := json.Unmarshal(raw, &r); err != nil {
			return err
		}
		text = r.Result.Value
		return nil
	})
	return text, err
}

// Screenshot is a PNG of the page and the requests refused while it loaded.
func (c *Chrome) Screenshot(ctx context.Context, u string, h *Header) ([]byte, []string, error) {
	var img []byte
	refused, err := c.page(ctx, u, h, func(s *cdpSession) error {
		raw, err := s.call(ctx, "Page.captureScreenshot", map[string]any{"format": "png", "captureBeyondViewport": false})
		if err != nil {
			return err
		}
		var r struct {
			Data string `json:"data"`
		}
		if err := json.Unmarshal(raw, &r); err != nil {
			return err
		}
		img, err = base64.StdEncoding.DecodeString(r.Data)
		return err
	})
	return img, refused, err
}

// page starts the browser, opens u under the guard and runs do on it.
func (c *Chrome) page(ctx context.Context, u string, h *Header, do func(*cdpSession) error) ([]string, error) {
	if err := c.Guard.Allow("GET", u); err != nil {
		return nil, err
	}
	timeout, settle := c.Timeout, c.Settle
	if timeout == 0 {
		timeout = 45 * time.Second
	}
	if settle == 0 {
		settle = 1500 * time.Millisecond
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	profile, err := os.MkdirTemp("", "factory-check-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(profile)
	toChrome, toChromeW, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	fromChromeR, fromChrome, err := os.Pipe()
	if err != nil {
		toChrome.Close()
		toChromeW.Close()
		return nil, err
	}
	cmd := exec.CommandContext(ctx, c.Binary, "--headless=new", "--remote-debugging-pipe", "--no-first-run", "--no-default-browser-check",
		"--disable-extensions", "--disable-background-networking", "--disable-sync", "--disable-component-update",
		"--disable-features=ServiceWorker,Translate", "--window-size=1280,1600", "--user-data-dir="+profile, "about:blank")
	cmd.ExtraFiles = []*os.File{toChrome, fromChrome}
	if err := cmd.Start(); err != nil {
		toChrome.Close()
		toChromeW.Close()
		fromChromeR.Close()
		fromChrome.Close()
		return nil, fmt.Errorf("starting the browser: %w", err)
	}
	toChrome.Close()
	fromChrome.Close()
	defer func() {
		toChromeW.Close()
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		fromChromeR.Close()
	}()
	conn := newCDP(toChromeW, fromChromeR)
	go conn.read()
	return c.drive(ctx, conn, u, h, settle, do)
}

// drive opens u in a new tab on conn and runs do once it has loaded.
func (c *Chrome) drive(ctx context.Context, conn *cdpConn, u string, h *Header, settle time.Duration, do func(*cdpSession) error) ([]string, error) {
	root := &cdpSession{conn: conn}
	raw, err := root.call(ctx, "Target.createTarget", map[string]any{"url": "about:blank"})
	if err != nil {
		return nil, err
	}
	var t struct {
		TargetID string `json:"targetId"`
	}
	_ = json.Unmarshal(raw, &t)
	if raw, err = root.call(ctx, "Target.attachToTarget", map[string]any{"targetId": t.TargetID, "flatten": true}); err != nil {
		return nil, err
	}
	var a struct {
		SessionID string `json:"sessionId"`
	}
	_ = json.Unmarshal(raw, &a)
	s := &cdpSession{conn: conn, id: a.SessionID}
	pr := &pauser{guard: c.Guard, host: c.AccountHost, header: h, main: u}
	loaded := make(chan struct{}, 1)
	conn.onEvent(a.SessionID, func(method string, params json.RawMessage) {
		switch method {
		case "Fetch.requestPaused":
			m, p := pr.decide(params)
			go func() { _, _ = s.call(context.Background(), m, p) }()
		case "Page.loadEventFired":
			select {
			case loaded <- struct{}{}:
			default:
			}
		}
	})
	for _, step := range []struct {
		method string
		params map[string]any
	}{
		{"Fetch.enable", map[string]any{"patterns": []map[string]any{{"urlPattern": "*", "requestStage": "Request"}}}},
		{"Network.enable", map[string]any{}},
		{"Network.setBlockedURLs", map[string]any{"urls": []string{"ws://*", "wss://*"}}},
		{"Network.setCacheDisabled", map[string]any{"cacheDisabled": true}},
		{"Page.enable", map[string]any{}},
		{"Emulation.setDeviceMetricsOverride", map[string]any{"width": 1280, "height": 1600, "deviceScaleFactor": 1, "mobile": false}},
	} {
		if _, err := s.call(ctx, step.method, step.params); err != nil {
			return nil, fmt.Errorf("%s: %w", step.method, err)
		}
	}
	raw, err = s.call(ctx, "Page.navigate", map[string]any{"url": u})
	if err != nil {
		return pr.refusedList(), err
	}
	var nav struct {
		ErrorText string `json:"errorText"`
	}
	_ = json.Unmarshal(raw, &nav)
	if pr.mainRefused() {
		return pr.refusedList(), &ErrRefused{"the page itself wasn't allowed"}
	}
	if nav.ErrorText != "" {
		return pr.refusedList(), fmt.Errorf("the page didn't load: %s", nav.ErrorText)
	}
	select {
	case <-loaded:
	case <-ctx.Done():
		return pr.refusedList(), ctx.Err()
	}
	select {
	case <-time.After(settle):
	case <-ctx.Done():
		return pr.refusedList(), ctx.Err()
	}
	if err := do(s); err != nil {
		return pr.refusedList(), err
	}
	_, _ = root.call(ctx, "Browser.close", map[string]any{})
	return pr.refusedList(), nil
}

// pauser decides what happens to each paused request.
type pauser struct {
	guard  *Guard
	host   string
	header *Header
	main   string

	mu      sync.Mutex
	refused []string
	mainNo  bool
}

// decide answers one Fetch.requestPaused: continue it (with the account header for its own host) or fail it.
func (p *pauser) decide(params json.RawMessage) (string, map[string]any) {
	var ev struct {
		RequestID string `json:"requestId"`
		Request   struct {
			URL     string            `json:"url"`
			Method  string            `json:"method"`
			Headers map[string]string `json:"headers"`
		} `json:"request"`
		ResourceType string `json:"resourceType"`
	}
	if err := json.Unmarshal(params, &ev); err != nil {
		return "Fetch.failRequest", map[string]any{"requestId": ev.RequestID, "errorReason": "BlockedByClient"}
	}
	if err := p.guard.Allow(ev.Request.Method, ev.Request.URL); err != nil {
		p.mu.Lock()
		if len(p.refused) < 10 {
			p.refused = append(p.refused, ev.Request.Method+" "+shortURL(ev.Request.URL))
		}
		if ev.ResourceType == "Document" && ev.Request.URL == p.main {
			p.mainNo = true
		}
		p.mu.Unlock()
		return "Fetch.failRequest", map[string]any{"requestId": ev.RequestID, "errorReason": "BlockedByClient"}
	}
	out := map[string]any{"requestId": ev.RequestID}
	if p.header != nil && p.host != "" {
		if u, err := url.Parse(ev.Request.URL); err == nil && strings.EqualFold(u.Host, p.host) {
			var hs []map[string]string
			for k, v := range ev.Request.Headers {
				if !strings.EqualFold(k, p.header.Header) && !strings.EqualFold(k, "cookie") {
					hs = append(hs, map[string]string{"name": k, "value": v})
				}
			}
			hs = append(hs, map[string]string{"name": p.header.Header, "value": p.header.Value})
			out["headers"] = hs
		}
	}
	return "Fetch.continueRequest", out
}

func (p *pauser) refusedList() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.refused...)
}

func (p *pauser) mainRefused() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.mainNo
}

// shortURL is an address's host and path, no query, for evidence.
func shortURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return "(unreadable address)"
	}
	return oneLine(Redact(u.Host+u.Path), 80)
}

// --- a minimal DevTools protocol connection ---

type cdpMsg struct {
	ID        int                       `json:"id,omitempty"`
	Method    string                    `json:"method,omitempty"`
	Params    json.RawMessage           `json:"params,omitempty"`
	Result    json.RawMessage           `json:"result,omitempty"`
	Error     *struct{ Message string } `json:"error,omitempty"`
	SessionID string                    `json:"sessionId,omitempty"`
}

type cdpConn struct {
	w io.Writer
	r io.Reader

	mu      sync.Mutex
	next    int
	pending map[int]chan cdpMsg
	events  map[string]func(string, json.RawMessage)
	closed  chan struct{}
}

func newCDP(w io.Writer, r io.Reader) *cdpConn {
	return &cdpConn{w: w, r: r, pending: map[int]chan cdpMsg{}, events: map[string]func(string, json.RawMessage){}, closed: make(chan struct{})}
}

func (c *cdpConn) onEvent(session string, f func(string, json.RawMessage)) {
	c.mu.Lock()
	c.events[session] = f
	c.mu.Unlock()
}

// read delivers answers to their callers and events to their session's handler, until the pipe closes.
func (c *cdpConn) read() {
	defer close(c.closed)
	br := bufio.NewReader(c.r)
	for {
		b, err := br.ReadBytes(0)
		if len(b) > 1 {
			var m cdpMsg
			if json.Unmarshal(b[:len(b)-1], &m) == nil {
				c.mu.Lock()
				if m.ID != 0 {
					if ch, ok := c.pending[m.ID]; ok {
						delete(c.pending, m.ID)
						ch <- m
					}
				} else if f := c.events[m.SessionID]; f != nil && m.Method != "" {
					f(m.Method, m.Params)
				}
				c.mu.Unlock()
			}
		}
		if err != nil {
			return
		}
	}
}

type cdpSession struct {
	conn *cdpConn
	id   string
}

// call sends one command and waits for its answer.
func (s *cdpSession) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	c := s.conn
	p, err := json.Marshal(params)
	if err != nil {
		return nil, err
	}
	ch := make(chan cdpMsg, 1)
	c.mu.Lock()
	c.next++
	id := c.next
	c.pending[id] = ch
	b, _ := json.Marshal(cdpMsg{ID: id, Method: method, Params: p, SessionID: s.id})
	_, err = c.w.Write(append(b, 0))
	c.mu.Unlock()
	if err != nil {
		return nil, err
	}
	select {
	case m := <-ch:
		if m.Error != nil {
			return nil, errors.New(method + ": " + m.Error.Message)
		}
		return m.Result, nil
	case <-c.closed:
		return nil, errors.New("the browser closed")
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}
