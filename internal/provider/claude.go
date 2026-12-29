package provider

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/Phil-Win/software-factory/internal/claude"
)

// RunFunc runs one Claude Code turn (claude.Run, or a fake in tests).
type RunFunc func(ctx context.Context, o claude.Opts) (*claude.Result, error)

// Claude is Claude Code as a provider.
type Claude struct {
	run RunFunc
	now func() time.Time // test hook
}

// NewClaude wraps run; nil means claude.Run.
func NewClaude(run RunFunc) *Claude {
	if run == nil {
		run = claude.Run
	}
	return &Claude{run: run, now: time.Now}
}

// SetClock sets the clock a usage limit's reset is worked out from (tests use a fake one).
func (p *Claude) SetClock(now func() time.Time) { p.now = now }

// RunClaude runs Claude Code with o as given, for an engine run that needs Claude-only options (the
// screenshot judge: an image inline and no tools). It is not a role turn.
func (p *Claude) RunClaude(ctx context.Context, o claude.Opts) (*claude.Result, error) {
	return p.run(ctx, o)
}

func (*Claude) Name() string    { return "claude" }
func (*Claude) Display() string { return "Claude" }

func (*Claude) Caps() map[Capability]bool {
	return map[Capability]bool{ReadOnly: true, EditFiles: true, Resume: true, Structured: true, Images: true, DataTools: true}
}

// PaidUseEnv: an API key bills per use. A subscription token (CLAUDE_CODE_OAUTH_TOKEN) does not.
func (*Claude) PaidUseEnv() []string { return []string{"ANTHROPIC_API_KEY"} }

func (*Claude) PaidUseMessage(env string) string {
	return env + " is set: role runs would bill the API instead of the Claude subscription; unset it"
}

func (*Claude) Attribution() Attribution {
	return Attribution{Footer: "🤖 Generated with [Claude Code](https://claude.com/claude-code)",
		Trailer: "Co-Authored-By: Claude <noreply@anthropic.com>"}
}

// ClaudeOpts is the Claude Code options for t (exported for tests).
func ClaudeOpts(t Turn) claude.Opts {
	o := claude.Opts{Dir: t.Dir, Prompt: t.Prompt, SystemPrompt: t.SystemPrompt, Model: t.Model,
		AllowedTools: t.AllowedTools, Schema: t.Schema, Resume: t.Resume, Timeout: t.Timeout}
	if t.ReadOnly {
		o.Mode = "dontAsk"
	} else {
		o.Mode = "auto"
	}
	if t.DataTools != "" {
		// Read-only data servers: the only MCP servers this run has.
		o.MCPConfig, o.StrictMCP = t.DataTools, true
	}
	return o
}

func (p *Claude) Run(ctx context.Context, t Turn) (*Result, error) {
	cr, err := p.run(ctx, ClaudeOpts(t))
	var res *Result
	if cr != nil {
		res = fromClaude(cr)
	}
	if err == nil {
		return res, nil
	}
	text := err.Error()
	if cr != nil {
		text = cr.Result + "\n" + text
	}
	if cr != nil && autoModeUnchecked(text) {
		// The run finished and returned its output, but auto mode gave no verdict on a command, so that
		// command didn't run and claude exited non-zero. The engine runs every check itself next, so the
		// output can be used; the error is kept for the run log.
		var probe json.RawMessage
		if json.Unmarshal(cr.StructuredOutput, &probe) == nil && len(probe) > 0 && string(probe) != "null" {
			res.Warning = "auto mode skipped a command it couldn't check; using the run's output"
			res.Text = err.Error()
			return res, nil
		}
	}
	// Only a failed run can be the usage limit, so a summary that mentions it never pauses.
	if resume, ok := claude.UsageLimit(text, p.now()); ok {
		return res, &LimitError{Provider: p.Name(), Resume: resume, Err: err}
	}
	if claude.SignedOut(text) {
		return res, &SignedOutError{Provider: p.Name(), Display: p.Display(), Err: err}
	}
	return res, err
}

func fromClaude(cr *claude.Result) *Result {
	cost := cr.TotalCostUSD
	return &Result{Provider: "claude", SessionID: cr.SessionID, Models: cr.Models(), NumTurns: cr.NumTurns,
		DurationMS: cr.DurationMS, Started: cr.Started, Ended: cr.Ended,
		Usage: Usage{Input: cr.Usage.InputTokens, Output: cr.Usage.OutputTokens,
			CacheWrite: cr.Usage.CacheCreationInputTokens, CacheRead: cr.Usage.CacheReadInputTokens},
		SessionCostUSD: &cost, Text: cr.Result, Answer: cr.StructuredOutput,
		PermissionDenials: len(cr.PermissionDenials), IsError: cr.IsError, Subtype: cr.Subtype}
}

// FromClaude converts a Claude Code result (the data desk's run log rows go through it).
func FromClaude(cr *claude.Result) *Result { return fromClaude(cr) }

func autoModeUnchecked(text string) bool {
	return strings.Contains(text, "auto_mode_unchecked") || strings.Contains(text, "Auto mode could not check some actions")
}
