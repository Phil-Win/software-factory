// Package provider is the engine's view of the tools that run role turns: one turn in, one result
// out, in the engine's own types. Claude Code (claude.go) is one provider; tests supply stand-ins.
package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"time"
)

// Capability is something a provider can do. A role is only given to a provider that has every
// capability the role (and the step) needs.
type Capability string

const (
	ReadOnly   Capability = "enforces read-only"
	EditFiles  Capability = "edits files"
	Resume     Capability = "resumes a session"
	Structured Capability = "returns an answer in a set format"
	Images     Capability = "reads images"
	DataTools  Capability = "uses the read-only data tools"
)

// Turn is one role turn, in the engine's terms.
type Turn struct {
	Dir          string // working directory
	Prompt       string
	SystemPrompt string
	Model        string // "" = the provider's default
	ReadOnly     bool   // the provider itself must refuse edits and anything outside AllowedTools
	AllowedTools []string
	Schema       string // JSON Schema the answer must fit
	Resume       string // session to continue; "" = fresh
	Timeout      time.Duration
	DataTools    string // the read-only data tools' config file; "" = none
}

// Usage is a turn's token counts.
type Usage struct {
	Input, Output, CacheWrite, CacheRead int64
}

// Result is what a turn returned. It may be partly filled when the turn failed.
type Result struct {
	Provider       string
	SessionID      string
	Models         string // comma-separated
	NumTurns       int
	DurationMS     int64
	Started, Ended time.Time
	Usage          Usage
	// SessionCostUSD is the session's total so far at API prices; nil when the provider can't say.
	SessionCostUSD *float64
	// StepCostUSD is this run's own share, set by the run log; nil when SessionCostUSD is.
	StepCostUSD       *float64
	Text              string          // the free-text result
	Answer            json.RawMessage // the structured answer
	PermissionDenials int
	IsError           bool
	Subtype           string
	// Warning is a problem the provider recovered from; the turn's answer can be used. Text then
	// holds the original error, which the run log records.
	Warning string
}

// Decode unmarshals the structured answer into v.
func (r *Result) Decode(v any) error {
	if len(r.Answer) == 0 || string(r.Answer) == "null" {
		return fmt.Errorf("run returned no structured output (subtype %s): %.300s", r.Subtype, r.Text)
	}
	return json.Unmarshal(r.Answer, v)
}

// Attribution names the tool in a PR description's footer and a commit's trailer.
type Attribution struct {
	Footer  string
	Trailer string
}

type Provider interface {
	Name() string    // in settings and the run log
	Display() string // in messages
	Caps() map[Capability]bool
	// PaidUseEnv lists the environment settings that would switch the provider to pay-per-use.
	PaidUseEnv() []string
	PaidUseMessage(env string) string
	Attribution() Attribution
	Run(ctx context.Context, t Turn) (*Result, error)
}

// LimitError is a turn that hit the provider's usage limit. Resume is when to try again.
type LimitError struct {
	Provider string
	Resume   time.Time
	Err      error
}

func (e *LimitError) Error() string {
	return fmt.Sprintf("%s usage limit reached, resume at %s: %v", e.Provider, e.Resume.Format(time.RFC3339), e.Err)
}

func (e *LimitError) Unwrap() error { return e.Err }

// SignedOutError is a turn that failed because the provider's sign-in stopped working. Only a
// person can sign in again; the engine never touches a sign-in.
type SignedOutError struct {
	Provider, Display string
	Err               error
}

func (e *SignedOutError) Error() string {
	return fmt.Sprintf("%s's sign-in stopped working: %v", e.Display, e.Err)
}

func (e *SignedOutError) Unwrap() error { return e.Err }

// CheckPaidUse refuses when a paid-use setting of any of ps is present.
func CheckPaidUse(ps []Provider, getenv func(string) string) error {
	for _, p := range ps {
		for _, env := range p.PaidUseEnv() {
			if getenv(env) != "" {
				return fmt.Errorf("%s", p.PaidUseMessage(env))
			}
		}
	}
	return nil
}
