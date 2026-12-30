// Package provider is the engine's view of the tools that run role turns: one turn in, one result
// out, in the engine's own types. Claude Code (claude.go) is one provider; tests supply stand-ins.
package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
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
	// ReportsUsage: the provider reports how full its usage windows are. No role needs it.
	ReportsUsage Capability = "reports usage windows"
)

// UsageWindow is one usage window's fill level as a run reported it.
type UsageWindow struct {
	PercentUsed float64   // 0–100
	ResetsAt    time.Time // zero = not given
}

// Windows are the usage windows one run reported, read at ReadAt (the run's end). A nil window wasn't
// reported by the run.
type Windows struct {
	Provider         string
	ReadAt           time.Time
	FiveHour, Weekly *UsageWindow
}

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

// Kind is why a provider is held: it stopped answering in a way the engine waits out.
type Kind string

const (
	SignIn    Kind = "sign-in"    // the sign-in expired or was refused
	PlanEnded Kind = "plan ended" // the plan or subscription ended
	Outage    Kind = "outage"     // an outage at the company
)

// Text is the kind in messages.
func (k Kind) Text() string {
	switch k {
	case SignIn:
		return "sign-in expired or refused"
	case PlanEnded:
		return "plan ended"
	case Outage:
		return "outage at the company"
	}
	return string(k)
}

// Action is what the owner needs to do about a hold of this kind on the provider named display.
func (k Kind) Action(display string) string {
	switch k {
	case SignIn:
		return "sign in to " + display + " again by hand on the factory's machine"
	case PlanEnded:
		return "check the " + display + " plan"
	case Outage:
		return "nothing: the outage is on their side"
	}
	return "nothing"
}

// HoldError is a turn that failed because the provider stopped answering: its sign-in expired or was
// refused, its plan ended, or it has an outage. The engine holds the work and retries by itself; only
// a person can sign in again, and the engine never touches a sign-in. NextTry and Notify are set by
// the engine (the provider leaves them zero): when the held provider is tried next, and whether this
// hold is new or changed kind (so it's announced).
type HoldError struct {
	Provider, Display string
	Kind              Kind
	NextTry           time.Time
	Notify            bool
	Err               error
}

func (e *HoldError) Error() string {
	return fmt.Sprintf("%s is held (%s): %v", e.Display, e.Kind.Text(), e.Err)
}

func (e *HoldError) Unwrap() error { return e.Err }

// SessionMissingError is a resume the provider refused because the session isn't there (it doesn't
// exist, or belongs to another account). The engine starts the role over in a fresh session.
type SessionMissingError struct {
	Provider string
	Err      error
}

func (e *SessionMissingError) Error() string {
	return fmt.Sprintf("%s couldn't resume the session: %v", e.Provider, e.Err)
}

func (e *SessionMissingError) Unwrap() error { return e.Err }

// Redact replaces the value of each named environment setting found in text with "[redacted]".
// Values shorter than 8 characters are left alone, so a short value never blanks ordinary words.
func Redact(text string, getenv func(string) string, envs ...string) string {
	for _, env := range envs {
		if v := getenv(env); len(v) >= 8 {
			text = strings.ReplaceAll(text, v, "[redacted]")
		}
	}
	return text
}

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
