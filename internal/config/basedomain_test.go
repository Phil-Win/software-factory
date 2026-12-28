package config

// Acceptance tests for change 2026-12-24 (agree the web address): R1, R2.

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func loadWithBaseDomain(t *testing.T, line string) (*Config, error) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "s.yaml")
	y := "suite: x\nowners: [U1]\nlog_channel: {id: C1}\ndata_dir: /d\nrepos_dir: /r\n" + line +
		"apps:\n- key: shop\n  name: Shop\n  enabled: true\n  channel: {id: C2}\n  issue_repo: o/api\n  repos:\n" +
		"  - name: api\n    upstream: o/api\n    fork: f/api\n"
	if err := os.WriteFile(p, []byte(y), 0o644); err != nil {
		t.Fatal(err)
	}
	return Load(p)
}

// R1: unset loads and stays empty; a bare domain loads (lower-cased).
func TestBaseDomainAccepted(t *testing.T) {
	for _, tc := range []struct{ line, want string }{
		{"", ""},
		{"base_domain: example.com\n", "example.com"},
		{"base_domain: Example.COM\n", "example.com"},
		{"base_domain: apps.example.com\n", "apps.example.com"},
	} {
		c, err := loadWithBaseDomain(t, tc.line)
		if err != nil {
			t.Errorf("R1: %q: %v", tc.line, err)
			continue
		}
		if c.BaseDomain != tc.want {
			t.Errorf("R1: %q: BaseDomain = %q, want %q", tc.line, c.BaseDomain, tc.want)
		}
	}
}

// R1: a scheme, a path, spaces, a leading dot or a single label fail at load, naming base_domain.
func TestBaseDomainRejected(t *testing.T) {
	for _, v := range []string{"https://example.com", ".example.com", "example.com/x", "exa mple.com", "example", "example.com."} {
		_, err := loadWithBaseDomain(t, "base_domain: \""+v+"\"\n")
		if err == nil || !strings.Contains(err.Error(), "base_domain") {
			t.Errorf("R1: base_domain %q: want an error naming base_domain, got %v", v, err)
		}
	}
}

func TestValidHost(t *testing.T) {
	long := strings.Repeat("a", 63)
	for _, tc := range []struct {
		s  string
		ok bool
	}{
		{"example.com", true},
		{"widget-shop.example.com", true},
		{"Tools.Example.com", true},
		{"a.b", true},
		{long + ".com", true},
		{"example", false},
		{"", false},
		{".example.com", false},
		{"example.com.", false},
		{"https://example.com", false},
		{"example.com/x", false},
		{"exa mple.com", false},
		{"-a.example.com", false},
		{"a-.example.com", false},
		{"a..example.com", false},
		{"under_score.example.com", false},
		{long + "a.com", false},
		{strings.Repeat(long+".", 4) + "com", false}, // over 253
	} {
		if got := ValidHost(tc.s); got != tc.ok {
			t.Errorf("ValidHost(%q) = %v, want %v", tc.s, got, tc.ok)
		}
	}
}

// R2: live_url stays the only per-repo web address (base_domain adds no key of its own). The factory's own
// checks (auto_checks) later added the version address, its commit field and the view-only account name.
func TestRepoHasNoNewAddressKey(t *testing.T) {
	var keys []string
	rt := reflect.TypeOf(Repo{})
	for i := 0; i < rt.NumField(); i++ {
		keys = append(keys, strings.Split(rt.Field(i).Tag.Get("yaml"), ",")[0])
	}
	want := []string{"name", "upstream", "fork", "checks", "base", "live_url", "migrations", "version_url", "version_commit_field", "checker_account"}
	if !reflect.DeepEqual(keys, want) {
		t.Errorf("R2: Repo yaml keys = %v, want %v", keys, want)
	}
}

// R13: the example config documents base_domain and still loads.
func TestExampleConfigDocumentsBaseDomain(t *testing.T) {
	b, err := os.ReadFile("../../suites/example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "base_domain") || !strings.Contains(string(b), "example.com") {
		t.Error("R13: suites/example.yaml doesn't mention base_domain with example.com")
	}
	if _, err := Load("../../suites/example.yaml"); err != nil {
		t.Fatal(err)
	}
}
