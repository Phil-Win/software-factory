package provider

import (
	"context"
	"strings"
	"testing"
)

type fakePaid struct {
	name string
	env  []string
}

func (f fakePaid) Name() string                               { return f.name }
func (f fakePaid) Display() string                            { return f.name }
func (f fakePaid) Caps() map[Capability]bool                  { return nil }
func (f fakePaid) PaidUseEnv() []string                       { return f.env }
func (f fakePaid) Attribution() Attribution                   { return Attribution{} }
func (f fakePaid) Run(context.Context, Turn) (*Result, error) { return nil, nil }
func (f fakePaid) PaidUseMessage(env string) string {
	return env + " is set: " + f.name + " would bill per use; unset it"
}

func envOf(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

// R13, R14: the refusal names the setting and says it bills per use; it is per provider.
func TestCheckPaidUse(t *testing.T) {
	claude := NewClaude(nil)
	other := fakePaid{name: "other", env: []string{"OTHER_API_KEY"}}

	err := CheckPaidUse([]Provider{claude}, envOf(map[string]string{"ANTHROPIC_API_KEY": "x"}))
	if err == nil || !strings.Contains(err.Error(), "ANTHROPIC_API_KEY is set: role runs would bill the API instead of the Claude subscription; unset it") {
		t.Fatalf("Claude's refusal: %v", err)
	}
	if err := CheckPaidUse([]Provider{claude}, envOf(nil)); err != nil {
		t.Fatalf("nothing set: %v", err)
	}
	// A flat-price plan's token isn't a paid-use setting.
	if err := CheckPaidUse([]Provider{claude}, envOf(map[string]string{"CLAUDE_CODE_OAUTH_TOKEN": "x"})); err != nil {
		t.Fatalf("subscription token refused: %v", err)
	}
	// R14: another provider's setting only matters when that provider is on (passed in).
	env := envOf(map[string]string{"OTHER_API_KEY": "x"})
	if err := CheckPaidUse([]Provider{claude}, env); err != nil {
		t.Fatalf("a provider that is off stopped the factory: %v", err)
	}
	err = CheckPaidUse([]Provider{claude, other}, env)
	if err == nil || !strings.Contains(err.Error(), "OTHER_API_KEY") || !strings.Contains(err.Error(), "bill") {
		t.Fatalf("other provider's refusal: %v", err)
	}
}
