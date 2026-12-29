package factory

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/Phil-Win/software-factory/internal/config"
	"github.com/Phil-Win/software-factory/internal/provider"
	"github.com/Phil-Win/software-factory/internal/runlog"
	"github.com/Phil-Win/software-factory/internal/schemacheck"
)

func cfgWith(lists map[string][]config.ProviderEntry, on ...string) *config.Config {
	return &config.Config{Providers: on, RoleProviders: lists}
}

func one(name string) []config.ProviderEntry {
	return []config.ProviderEntry{{Provider: name, Model: "m"}}
}

// R6, R7: a provider listed for a role it can't serve is refused at startup, naming role, provider and capability.
func TestNewProvidersRejectsMissingCapability(t *testing.T) {
	for _, tc := range []struct {
		name string
		role string
		pr   *standin
		cap  provider.Capability
	}{
		{"BA without enforced read-only", RoleBA, newStandin("other", nil).without(provider.ReadOnly), provider.ReadOnly},
		{"engineer without file editing", RoleEngineer, newStandin("other", nil).without(provider.EditFiles), provider.EditFiles},
		{"tester without file editing", RoleTester, newStandin("other", nil).without(provider.EditFiles), provider.EditFiles},
		{"BA without structured answers", RoleBA, newStandin("other", nil).without(provider.Structured), provider.Structured},
		{"engineer without resume", RoleEngineer, newStandin("other", nil).without(provider.Resume), provider.Resume},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := cfgWith(map[string][]config.ProviderEntry{tc.role: one("other")}, "other")
			_, err := NewProviders(cfg, provider.NewClaude(nil), tc.pr)
			if err == nil {
				t.Fatal("startup accepted it")
			}
			for _, want := range []string{tc.role, `"other"`, string(tc.cap)} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q doesn't name %q", err, want)
				}
			}
		})
	}
	// Every problem is reported, not just the first.
	cfg := cfgWith(map[string][]config.ProviderEntry{RoleBA: one("other"), RoleEngineer: one("other")}, "other")
	_, err := NewProviders(cfg, provider.NewClaude(nil), newStandin("other", nil).without(provider.ReadOnly, provider.EditFiles))
	if err == nil || !strings.Contains(err.Error(), string(provider.ReadOnly)) || !strings.Contains(err.Error(), string(provider.EditFiles)) {
		t.Fatalf("want both problems, got %v", err)
	}
	// A provider the engine doesn't have.
	_, err = NewProviders(cfgWith(map[string][]config.ProviderEntry{RoleEngineer: one("ghost")}, "ghost"), provider.NewClaude(nil))
	if err == nil || !strings.Contains(err.Error(), "ghost") {
		t.Fatalf("unknown provider: %v", err)
	}
}

// R7: a capable provider is accepted for every role it can serve; a missing image or data capability
// is a per-step matter, not a startup error (R6).
func TestNewProvidersAcceptsCapable(t *testing.T) {
	lists := map[string][]config.ProviderEntry{RoleBA: one("other"), RoleEngineer: one("other"), RoleTester: one("other")}
	ps, err := NewProviders(cfgWith(lists, "other"), provider.NewClaude(nil), newStandin("other", nil).without(provider.Images, provider.DataTools))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, p := range ps.On() {
		names = append(names, p.Name())
	}
	if !hasStr(names, "claude") || !hasStr(names, "other") {
		t.Fatalf("on: %v", names)
	}
}

// R10, R11, R14: with no provider settings Claude is the only provider that is on, and providers that
// are available but not listed are off.
func TestNewProvidersDefaultsToClaude(t *testing.T) {
	cfg := &config.Config{Models: map[string]string{RoleEngineer: "m"}}
	ps, err := NewProviders(cfg, provider.NewClaude(nil), newStandin("other", nil))
	if err != nil {
		t.Fatal(err)
	}
	on := ps.On()
	if len(on) != 1 || on[0].Name() != "claude" {
		t.Fatalf("on: %v", on)
	}
	// So another provider's paid-use setting doesn't stop the factory (R14).
	other := newStandin("other", nil)
	other.paidEnv = []string{"OTHER_API_KEY"}
	ps, _ = NewProviders(cfg, provider.NewClaude(nil), other)
	if err := provider.CheckPaidUse(ps.On(), func(k string) string { return map[string]string{"OTHER_API_KEY": "x"}[k] }); err != nil {
		t.Fatalf("a provider that is off stopped the factory: %v", err)
	}
	ps, _ = NewProviders(cfgWith(map[string][]config.ProviderEntry{RoleEngineer: one("other")}, "other"), provider.NewClaude(nil), other)
	if err := provider.CheckPaidUse(ps.On(), func(k string) string { return map[string]string{"OTHER_API_KEY": "x"}[k] }); err == nil ||
		!strings.Contains(err.Error(), "OTHER_API_KEY") {
		t.Fatalf("a provider that is on must be refused: %v", err)
	}
}

func mustJSON(v any) []byte { b, _ := json.Marshal(v); return b }

func hasStr(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

// R8 (risk): the engine's format check must accept every valid answer today's roles give. Each role's
// schema runs against answers built from the roles' own output types, as the flow tests make them.
func TestRoleSchemasAcceptValidAnswers(t *testing.T) {
	for _, tc := range []struct {
		name, schema string
		answer       any
	}{
		{"BA ready", schemaBA, baOut{Status: "ready", Message: "m", Title: "t", Requirements: "# R", Kind: "feature", EstimateHours: 2}},
		{"BA questions", schemaBA, baOut{Status: "questions", Message: "1. ?", Title: "t"}},
		{"BA split", schemaBA, baOut{Status: "split", Message: "why", Title: "t", Features: []splitFeature{{Title: "a", Request: "r", After: []int{2}}, {Title: "b", Request: "r", After: []int{1}}}}},
		{"BA check pass", schemaBACheck, baCheckOut{Status: "pass", Notes: "ok", EstimateHours: 3, Reasoning: "small"}},
		{"BA check fail", schemaBACheck, baCheckOut{Status: "fail", Notes: "missing R2"}},
		{"engineer", schemaEngineer, engOut{Status: "ready", Summary: "did it"}},
		{"engineer blocked", schemaEngineer, engOut{Status: "blocked", Summary: "need an answer"}},
		{"tester", schemaTester, testerOut{Status: "ready", Summary: "1 test", Commands: []TestCommand{{Repo: "app1", Command: "go test ./..."}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := mustJSON(tc.answer)
			if err := schemacheck.Check(tc.schema, b); err != nil {
				t.Fatalf("a valid answer was refused: %v\n%s", err, b)
			}
		})
	}
	// And a wrong one is refused for each.
	for _, schema := range []string{schemaBA, schemaBACheck, schemaEngineer, schemaTester} {
		if err := schemacheck.Check(schema, []byte(`{"status":"nonsense"}`)); err == nil {
			t.Errorf("accepted an answer that fits no role's schema: %.40s", schema)
		}
	}
}

// R17: the PR/merge line shows dollars as today for priced runs, and says so when some runs are tokens only.
func TestMergedSummaryTokensOnly(t *testing.T) {
	priced := runlog.Totals{Runs: 4, OutputTokens: 4000, Minutes: 10, CostUSD: 3}
	h2 := 2.0
	got := mergedSummary(priced, &h2, nil)
	if !strings.Contains(got, "~$3.00 API-equivalent") || !strings.Contains(got, "$1.50 per estimated hour") || strings.Contains(got, "tokens only") {
		t.Fatalf("priced runs: %s", got)
	}
	mixed := priced
	mixed.UnpricedRuns = 2
	got = mergedSummary(mixed, &h2, nil)
	if !strings.Contains(got, "~$3.00 API-equivalent for the priced runs") || !strings.Contains(got, "2 runs counted in tokens only") ||
		strings.Contains(got, "per estimated hour") {
		t.Fatalf("some runs unpriced: %s", got)
	}
}

// R20/R21: the docs describe providers, and what this change adds names no hosts or addresses.
func TestRunningDocsCoverProviders(t *testing.T) {
	b, err := os.ReadFile("../../docs/running.md")
	if err != nil {
		t.Fatal(err)
	}
	doc := string(b)
	for _, want := range []string{"role_providers", "providers", "sign-in", "pay-per-use"} {
		if !strings.Contains(doc, want) {
			t.Errorf("docs/running.md doesn't mention %q", want)
		}
	}
	ex, err := os.ReadFile("../../suites/example.yaml")
	if err != nil || !strings.Contains(string(ex), "role_providers") {
		t.Errorf("suites/example.yaml has no role_providers example (%v)", err)
	}
}

var ipRe = regexp.MustCompile(`\b\d{1,3}\.\d{1,3}\.\d{1,3}\.\d{1,3}\b`)

// R21: the new code and tests carry no addresses.
func TestNewFilesNameNoAddresses(t *testing.T) {
	var files []string
	for _, pat := range []string{"../provider/*.go", "../schemacheck/*.go", "providers*.go", "turn*.go", "standin_test.go"} {
		m, _ := filepath.Glob(pat)
		files = append(files, m...)
	}
	if len(files) == 0 {
		t.Fatal("no new files found")
	}
	for _, f := range files {
		b, _ := os.ReadFile(f)
		if ip := ipRe.FindString(string(b)); ip != "" {
			t.Errorf("%s contains an address: %s", f, ip)
		}
	}
}
