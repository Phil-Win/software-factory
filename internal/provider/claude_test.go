package provider

import (
	"context"
	"errors"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Phil-Win/software-factory/internal/claude"
)

var baToolsToday = []string{"Read", "Grep", "Glob", "Bash(git log:*)", "Bash(git show:*)"}

// R2: the Claude command line built for every role is exactly claude.Args of the opts the engine
// built before the provider layer (the literals below are those opts).
func TestClaudeOptsMatchToday(t *testing.T) {
	const schema = `{"type":"object"}`
	dataTools := []string{"mcp__shop", "mcp__stats__get_totals"}
	for _, tc := range []struct {
		name string
		turn Turn
		want claude.Opts
	}{
		{"BA without data access",
			Turn{Dir: "/w", Prompt: "p", SystemPrompt: "sys", Model: "m1", ReadOnly: true, AllowedTools: baToolsToday, Schema: schema, Resume: "sess", Timeout: 5 * time.Minute},
			claude.Opts{Dir: "/w", Prompt: "p", SystemPrompt: "sys", Model: "m1", Mode: "dontAsk", AllowedTools: baToolsToday, Schema: schema, Resume: "sess", Timeout: 5 * time.Minute}},
		{"BA with data access",
			Turn{Dir: "/w", Prompt: "p", SystemPrompt: "sys", Model: "m1", ReadOnly: true, AllowedTools: append(append([]string{}, baToolsToday...), dataTools...), Schema: schema, Timeout: time.Minute, DataTools: "/x/mcp.json"},
			claude.Opts{Dir: "/w", Prompt: "p", SystemPrompt: "sys", Model: "m1", Mode: "dontAsk", AllowedTools: append(append([]string{}, baToolsToday...), dataTools...), Schema: schema, Timeout: time.Minute,
				MCPConfig: "/x/mcp.json", StrictMCP: true}},
		{"engineer",
			Turn{Dir: "/w", Prompt: "p", SystemPrompt: "sys", Model: "m2", Schema: schema, Resume: "sess", Timeout: time.Minute},
			claude.Opts{Dir: "/w", Prompt: "p", SystemPrompt: "sys", Model: "m2", Mode: "auto", Schema: schema, Resume: "sess", Timeout: time.Minute}},
		{"engineer with data access",
			Turn{Dir: "/w", Prompt: "p", Model: "m2", Schema: schema, DataTools: "/x/mcp.json"},
			claude.Opts{Dir: "/w", Prompt: "p", Model: "m2", Mode: "auto", Schema: schema, MCPConfig: "/x/mcp.json", StrictMCP: true}},
		{"tester",
			Turn{Dir: "/w", Prompt: "p", SystemPrompt: "sys", Schema: schema},
			claude.Opts{Dir: "/w", Prompt: "p", SystemPrompt: "sys", Mode: "auto", Schema: schema}},
		{"rewrite-checks (fresh, read-only)",
			Turn{Dir: "/w", Prompt: "p", SystemPrompt: "sys", Model: "m1", ReadOnly: true, AllowedTools: baToolsToday, Schema: schema, Timeout: 2 * time.Minute},
			claude.Opts{Dir: "/w", Prompt: "p", SystemPrompt: "sys", Model: "m1", Mode: "dontAsk", AllowedTools: baToolsToday, Schema: schema, Timeout: 2 * time.Minute}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := ClaudeOpts(tc.turn)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("opts\n got %+v\nwant %+v", got, tc.want)
			}
			if !reflect.DeepEqual(claude.Args(got), claude.Args(tc.want)) {
				t.Fatalf("args\n got %q\nwant %q", claude.Args(got), claude.Args(tc.want))
			}
		})
	}
}

func fakeRun(res *claude.Result, err error, seen *claude.Opts) RunFunc {
	return func(_ context.Context, o claude.Opts) (*claude.Result, error) {
		if seen != nil {
			*seen = o
		}
		return res, err
	}
}

func claudeAt(now time.Time, run RunFunc) *Claude {
	p := NewClaude(run)
	p.now = func() time.Time { return now }
	return p
}

// R2, R17: a good run converts one to one, and Claude always says what the session cost.
func TestClaudeRunConvertsResult(t *testing.T) {
	started := time.Now()
	res := &claude.Result{SessionID: "s1", NumTurns: 3, DurationMS: 1200, TotalCostUSD: 1.25, Subtype: "success",
		Usage:            claude.Usage{InputTokens: 1, OutputTokens: 2, CacheCreationInputTokens: 3, CacheReadInputTokens: 4},
		StructuredOutput: []byte(`{"a":1}`), Result: "text", Started: started, Ended: started.Add(time.Second),
		ModelUsage:        map[string]jsonRaw{"m-b": nil, "m-a": nil},
		PermissionDenials: []jsonRaw{nil, nil}}
	var seen claude.Opts
	p := NewClaude(fakeRun(res, nil, &seen))
	got, err := p.Run(context.Background(), Turn{Dir: "/w", Prompt: "hi", Schema: `{}`})
	if err != nil {
		t.Fatal(err)
	}
	if seen.Prompt != "hi" || seen.Dir != "/w" {
		t.Fatalf("opts passed: %+v", seen)
	}
	if got.Provider != "claude" || got.SessionID != "s1" || got.NumTurns != 3 || got.DurationMS != 1200 || got.Models != "m-a,m-b" ||
		got.Usage != (Usage{Input: 1, Output: 2, CacheWrite: 3, CacheRead: 4}) || string(got.Answer) != `{"a":1}` ||
		got.PermissionDenials != 2 || got.IsError || got.Subtype != "success" || !got.Started.Equal(started) {
		t.Fatalf("result: %+v", got)
	}
	if got.SessionCostUSD == nil || *got.SessionCostUSD != 1.25 {
		t.Fatalf("session cost: %v", got.SessionCostUSD)
	}
}

// R3, R12: a limit is reported as a LimitError holding the time to resume.
func TestClaudeRunReportsLimit(t *testing.T) {
	now := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	reset := now.Add(2 * time.Hour)
	for _, tc := range []struct {
		name, text string
		want       time.Time
	}{
		{"reset time given: one minute after", "Claude AI usage limit reached|" + strconv.FormatInt(reset.Unix(), 10), reset.Add(time.Minute)},
		{"unknown reset: an hour from now", "Claude AI usage limit reached", now.Add(time.Hour)},
		{"reset in the past: an hour from now", "Claude AI usage limit reached|" + strconv.FormatInt(now.Add(-time.Hour).Unix(), 10), now.Add(time.Hour)},
		{"reset over a week away: an hour from now", "Claude AI usage limit reached|" + strconv.FormatInt(now.Add(9*24*time.Hour).Unix(), 10), now.Add(time.Hour)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := &claude.Result{IsError: true, Result: tc.text}
			p := claudeAt(now, fakeRun(res, errors.New("claude run ended with an error (subtype success): "+tc.text), nil))
			_, err := p.Run(context.Background(), Turn{})
			var le *LimitError
			if !errors.As(err, &le) {
				t.Fatalf("want a LimitError, got %v", err)
			}
			if le.Provider != "claude" || !le.Resume.Equal(tc.want) {
				t.Fatalf("limit: %+v, want resume %s", le, tc.want)
			}
		})
	}
	// A summary that merely mentions the limit, in a run that worked, is never a limit.
	ok := &claude.Result{Result: "Claude AI usage limit reached was discussed", StructuredOutput: []byte(`{}`)}
	if _, err := claudeAt(now, fakeRun(ok, nil, nil)).Run(context.Background(), Turn{}); err != nil {
		t.Fatalf("successful run: %v", err)
	}
}

// R4: a stopped sign-in is its own condition; the limit check comes first.
func TestClaudeRunReportsSignedOut(t *testing.T) {
	for _, text := range []string{"Please run /login", "OAuth token has expired", "Not logged in", `API Error 401 {"type":"authentication_error"}`} {
		t.Run(text, func(t *testing.T) {
			res := &claude.Result{IsError: true, Result: text}
			p := NewClaude(fakeRun(res, errors.New("claude run ended with an error: "+text), nil))
			_, err := p.Run(context.Background(), Turn{})
			var so *SignedOutError
			if !errors.As(err, &so) || so.Provider != "claude" || so.Display != "Claude" {
				t.Fatalf("want a SignedOutError for Claude, got %v", err)
			}
			if !claude.SignedOut(text) {
				t.Fatalf("claude.SignedOut(%q) = false", text)
			}
		})
	}
	both := &claude.Result{IsError: true, Result: "Claude AI usage limit reached\nPlease run /login"}
	_, err := NewClaude(fakeRun(both, errors.New("failed"), nil)).Run(context.Background(), Turn{})
	var le *LimitError
	if !errors.As(err, &le) {
		t.Fatalf("a limit wins over a sign-in message, got %v", err)
	}
	// Ordinary failures stay ordinary, and the error is the same one.
	boom := errors.New("claude: exit status 1: something else")
	_, err = NewClaude(fakeRun(&claude.Result{IsError: true, Result: "something else"}, boom, nil)).Run(context.Background(), Turn{})
	if !errors.Is(err, boom) {
		t.Fatalf("ordinary failure: %v", err)
	}
	if claude.SignedOut("API Error: 429 rate_limit_error") || claude.SignedOut("") {
		t.Fatal("SignedOut matched a message that isn't a sign-in failure")
	}
}

// Moved from the coordinator: auto mode skipping a command still gives the output, with a warning.
func TestClaudeRunAutoModeUnchecked(t *testing.T) {
	errText := "claude: exit status 1 (subtype success): Error: Auto mode could not check some actions Claude tried [auto_mode_unchecked]"
	res := &claude.Result{IsError: true, SessionID: "s", Result: "done", StructuredOutput: []byte(`{"status":"ready"}`)}
	got, err := NewClaude(fakeRun(res, errors.New(errText), nil)).Run(context.Background(), Turn{})
	if err != nil {
		t.Fatalf("want the output used, got %v", err)
	}
	if got.Warning == "" || !got.IsError || !strings.Contains(got.Text, "auto_mode_unchecked") || string(got.Answer) != `{"status":"ready"}` {
		t.Fatalf("result: %+v", got)
	}
	// Without an answer there's nothing to use: the failure stands.
	bad := &claude.Result{IsError: true, Result: "nothing"}
	if _, err := NewClaude(fakeRun(bad, errors.New(errText), nil)).Run(context.Background(), Turn{}); err == nil {
		t.Fatal("a run with no answer must still fail")
	}
}

// R5, R13, R18: what Claude declares.
func TestClaudeDeclarations(t *testing.T) {
	p := NewClaude(nil)
	if p.Name() != "claude" || p.Display() != "Claude" {
		t.Fatalf("names: %q %q", p.Name(), p.Display())
	}
	for _, c := range []Capability{ReadOnly, EditFiles, Resume, Structured, Images, DataTools} {
		if !p.Caps()[c] {
			t.Errorf("Claude lacks %q", c)
		}
	}
	if !reflect.DeepEqual(p.PaidUseEnv(), []string{"ANTHROPIC_API_KEY"}) {
		t.Fatalf("paid-use settings: %v", p.PaidUseEnv())
	}
	if got := p.PaidUseMessage("ANTHROPIC_API_KEY"); got != "ANTHROPIC_API_KEY is set: role runs would bill the API instead of the Claude subscription; unset it" {
		t.Fatalf("message: %q", got)
	}
	a := p.Attribution()
	if a.Footer != "🤖 Generated with [Claude Code](https://claude.com/claude-code)" || a.Trailer != "Co-Authored-By: Claude <noreply@anthropic.com>" {
		t.Fatalf("attribution: %+v", a)
	}
}

// R1: Decode says what claude.Result.Decode says.
func TestResultDecode(t *testing.T) {
	var v struct{ A int }
	r := &Result{Answer: []byte(`{"A":4}`)}
	if err := r.Decode(&v); err != nil || v.A != 4 {
		t.Fatalf("decode: %v %+v", err, v)
	}
	for _, empty := range []*Result{{Subtype: "x", Text: "why"}, {Answer: []byte("null"), Subtype: "x", Text: "why"}} {
		err := empty.Decode(&v)
		if err == nil || err.Error() != "run returned no structured output (subtype x): why" {
			t.Fatalf("empty answer: %v", err)
		}
	}
}
