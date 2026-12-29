package config

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// providersYAML is a settings file with the given lines added at the top level.
func loadWith(t *testing.T, extra string) (*Config, error) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "s.yaml")
	// the extra keys go before apps, so they stay top-level
	body := extra + fmt.Sprintf(baseYAML, "true", "")
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return Load(p)
}

// R10, R11: a settings file with only `models` loads as today, with Claude as the only provider.
func TestModelsOnlyIsUnchanged(t *testing.T) {
	c, err := loadWith(t, "models:\n  business-analyst: model-ba\n  engineer: model-eng\n")
	if err != nil {
		t.Fatal(err)
	}
	for role, want := range map[string]string{"business-analyst": "model-ba", "engineer": "model-eng", "tester": ""} {
		if got := c.Model(role); got != want {
			t.Errorf("Model(%s) = %q, want %q", role, got, want)
		}
		if got, wantE := c.Entries(role), []ProviderEntry{{Provider: "claude", Model: want}}; !reflect.DeepEqual(got, wantE) {
			t.Errorf("Entries(%s) = %+v, want %+v", role, got, wantE)
		}
	}
	if !c.ProviderOn("claude") || c.ProviderOn("other") {
		t.Fatalf("providers on: claude=%v other=%v", c.ProviderOn("claude"), c.ProviderOn("other"))
	}
	if len(c.Providers) != 0 || len(c.RoleProviders) != 0 || len(c.Notes()) != 0 {
		t.Fatalf("new settings should be empty: %+v %+v %v", c.Providers, c.RoleProviders, c.Notes())
	}
}

// R10: the example settings (no provider settings) still load with the same models.
func TestExampleKeepsLoading(t *testing.T) {
	c, err := Load("../../suites/example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if got := c.Entries("engineer"); len(got) != 1 || got[0].Provider != "claude" || got[0].Model != c.Model("engineer") {
		t.Fatalf("entries: %+v", got)
	}
}

// R9, R11: a per-role list, in order; claude needs no `providers` entry, others do.
func TestRoleProvidersList(t *testing.T) {
	c, err := loadWith(t, "providers: [claude, other]\nrole_providers:\n  engineer:\n  - {provider: claude, model: m1}\n  - {provider: other, model: m2}\n")
	if err != nil {
		t.Fatal(err)
	}
	want := []ProviderEntry{{Provider: "claude", Model: "m1"}, {Provider: "other", Model: "m2"}}
	if got := c.Entries("engineer"); !reflect.DeepEqual(got, want) {
		t.Fatalf("entries: %+v", got)
	}
	if !c.ProviderOn("claude") || !c.ProviderOn("other") || c.ProviderOn("third") {
		t.Fatal("ProviderOn")
	}
	// A role with no list keeps the default.
	if got := c.Entries("tester"); len(got) != 1 || got[0].Provider != "claude" {
		t.Fatalf("tester entries: %+v", got)
	}
}

// R10: both `models` and a list for a role: the list wins, and there's a note about it.
func TestListWinsOverModels(t *testing.T) {
	c, err := loadWith(t, "models:\n  engineer: old\n  tester: keep\nrole_providers:\n  engineer:\n  - {provider: claude, model: new}\n")
	if err != nil {
		t.Fatal(err)
	}
	if got := c.Entries("engineer"); len(got) != 1 || got[0].Model != "new" {
		t.Fatalf("entries: %+v", got)
	}
	if c.Model("engineer") != "old" || c.Model("tester") != "keep" {
		t.Fatal("Model keeps the meaning of the models map")
	}
	notes := c.Notes()
	if len(notes) != 1 || !strings.Contains(notes[0], "engineer") || !strings.Contains(notes[0], "role_providers") || !strings.Contains(notes[0], "models") {
		t.Fatalf("notes: %v", notes)
	}
}

// R7/R9: what config alone can reject.
func TestProviderSettingsErrors(t *testing.T) {
	for _, tc := range []struct{ name, extra, want string }{
		{"provider not turned on", "role_providers:\n  engineer:\n  - {provider: other, model: m}\n", `provider "other" is not in providers`},
		{"unknown role", "role_providers:\n  designer:\n  - {provider: claude}\n", "designer"},
		{"same provider twice", "providers: [other]\nrole_providers:\n  engineer:\n  - {provider: other, model: a}\n  - {provider: other, model: b}\n", "other"},
		{"entry without a provider", "role_providers:\n  engineer:\n  - {model: a}\n", "provider"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := loadWith(t, tc.extra)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("want an error mentioning %q, got %v", tc.want, err)
			}
		})
	}
}
