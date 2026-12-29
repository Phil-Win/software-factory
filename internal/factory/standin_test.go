package factory

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Phil-Win/software-factory/internal/claude"
	"github.com/Phil-Win/software-factory/internal/config"
	"github.com/Phil-Win/software-factory/internal/provider"
)

// claudeOnly is the provider layer for a test that fakes Claude: the real adapter around run.
// A settings file with no provider settings gives Claude as the only provider (R10, R11, R19).
func claudeOnly(t *testing.T, cfg *config.Config, run func(context.Context, claude.Opts) (*claude.Result, error)) *Providers {
	t.Helper()
	ps, err := NewProviders(cfg, provider.NewClaude(run))
	if err != nil {
		t.Fatal(err)
	}
	return ps
}

// standin is a test provider (R20). script answers each turn; every turn it gets is kept.
type standin struct {
	name, display string
	caps          map[provider.Capability]bool
	paidEnv       []string
	attr          provider.Attribution
	script        func(t provider.Turn, n int) (*provider.Result, error)

	mu    sync.Mutex
	turns []provider.Turn
}

func allCaps() map[provider.Capability]bool {
	m := map[provider.Capability]bool{}
	for _, c := range []provider.Capability{provider.ReadOnly, provider.EditFiles, provider.Resume, provider.Structured, provider.Images, provider.DataTools} {
		m[c] = true
	}
	return m
}

func newStandin(name string, script func(t provider.Turn, n int) (*provider.Result, error)) *standin {
	return &standin{name: name, display: strings.ToUpper(name[:1]) + name[1:], caps: allCaps(), script: script,
		attr: provider.Attribution{Footer: "Built with " + name + " tool", Trailer: "Co-Authored-By: " + name + " <noreply@example.invalid>"}}
}

func (s *standin) without(cs ...provider.Capability) *standin {
	for _, c := range cs {
		s.caps[c] = false
	}
	return s
}

func (s *standin) Name() string                       { return s.name }
func (s *standin) Display() string                    { return s.display }
func (s *standin) Caps() map[provider.Capability]bool { return s.caps }
func (s *standin) PaidUseEnv() []string               { return s.paidEnv }
func (s *standin) PaidUseMessage(env string) string {
	return env + " is set: " + s.name + " would bill per use; unset it"
}
func (s *standin) Attribution() provider.Attribution { return s.attr }
func (s *standin) Run(_ context.Context, t provider.Turn) (*provider.Result, error) {
	s.mu.Lock()
	s.turns = append(s.turns, t)
	n := len(s.turns)
	s.mu.Unlock()
	return s.script(t, n)
}

func (s *standin) seen() []provider.Turn {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]provider.Turn{}, s.turns...)
}

func (s *standin) bySchema(schema string) []provider.Turn {
	var out []provider.Turn
	for _, t := range s.seen() {
		if t.Schema == schema {
			out = append(out, t)
		}
	}
	return out
}

// answer is a good answer of v, with its own session and cost at API prices (or none when tokensOnly).
func (s *standin) answer(v any, tokensOnly bool) *provider.Result {
	b, _ := json.Marshal(v)
	r := &provider.Result{Provider: s.name, SessionID: fmt.Sprintf("%s-%d", s.name, sessionSeq.Add(1)), Answer: b, NumTurns: 1,
		Usage: provider.Usage{Input: 10, Output: 100}, Started: time.Now(), Ended: time.Now()}
	if !tokensOnly {
		c := 0.5
		r.SessionCostUSD = &c
	}
	return r
}

// happyScript answers every role the way the flow tests' fake Claude does.
func (s *standin) happyScript(tokensOnly bool) func(provider.Turn, int) (*provider.Result, error) {
	return func(t provider.Turn, _ int) (*provider.Result, error) {
		return s.roleAnswer(t, tokensOnly)
	}
}

func (s *standin) roleAnswer(t provider.Turn, tokensOnly bool) (*provider.Result, error) {
	switch t.Schema {
	case schemaBA:
		return s.answer(baOut{Status: "ready", Message: "- export as CSV", Title: "Export",
			Requirements: "# Export\n\n## Requirements\nR1. There is a feature file.", Kind: "feature", EstimateHours: 2}, tokensOnly), nil
	case schemaTester:
		return s.answer(testerOut{Status: "ready", Summary: "1 test",
			Commands: []TestCommand{{Repo: "app1", Command: "test -f feature.txt"}}}, tokensOnly), nil
	case schemaEngineer:
		if strings.Contains(t.Prompt, "Now build it") {
			writeNothingToDo(claude.Opts{Dir: t.Dir, Prompt: t.Prompt})
			writeFeature(t.Dir)
		}
		return s.answer(engOut{Status: "ready", Summary: "did it"}, tokensOnly), nil
	case schemaBACheck:
		return s.answer(baCheckOut{Status: "pass", Notes: "R1 met", EstimateHours: 3, Reasoning: "small"}, tokensOnly), nil
	}
	return nil, fmt.Errorf("unexpected schema %q", t.Schema)
}

func writeFeature(dir string) {
	_ = os.WriteFile(filepath.Join(dir, "app1", "feature.txt"), []byte("done\n"), 0o644)
}
