package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLoadExample(t *testing.T) {
	c, err := Load("../../suites/example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if !c.IsOwner("U0000000000") || c.IsOwner("U999") {
		t.Fatal("owners")
	}
	a := c.AppByChannel("C0000000001")
	if a == nil || a.Key != "shop" || len(a.Repos) != 2 || a.Repos[0].Name != "shop-api" {
		t.Fatalf("shop app: %+v", a)
	}
	if c.AppByChannel("C0000000000") != nil {
		t.Fatal("the log channel is not an app")
	}
	if c.LogChannel.Name != "factory-log" || c.MaxFixRounds != 3 {
		t.Fatalf("defaults: %+v", c)
	}
	if c.RulesFile != "../../suites/example.rules.md" {
		t.Fatalf("rules_file should resolve next to the config: %q", c.RulesFile)
	}
	if _, err := os.Stat(c.RulesFile); err != nil {
		t.Fatal(err)
	}
}

func TestValidate(t *testing.T) {
	p := filepath.Join(t.TempDir(), "s.yaml")
	os.WriteFile(p, []byte("suite: x\nowners: [nope]\nlog_channel: {id: C1}\ndata_dir: /d\nrepos_dir: /r\napps:\n- {key: a, enabled: true, channel: {id: C2}}\n"), 0o644)
	_, err := Load(p)
	if err == nil || !strings.Contains(err.Error(), "not a Slack member ID") || !strings.Contains(err.Error(), "at least one repo") {
		t.Fatalf("got %v", err)
	}
}

// Per-repo base branch (change 2026-12-17-add-an-optional-per-repo-base-setting-to).

const baseYAML = "suite: x\nowners: [U1]\nlog_channel: {id: C1}\ndata_dir: /d\nrepos_dir: /r\napps:\n" +
	"- key: shop\n  name: Shop\n  enabled: %s\n  channel: {id: C2}\n  issue_repo: o/api\n  repos:\n" +
	"  - name: api\n    upstream: o/api\n    fork: f/api\n%s"

func loadBase(t *testing.T, enabled, baseLine string) (*Config, error) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "s.yaml")
	if err := os.WriteFile(p, []byte(fmt.Sprintf(baseYAML, enabled, baseLine)), 0o644); err != nil {
		t.Fatal(err)
	}
	return Load(p)
}

// R1: base is optional; missing or blank means main, and Load normalises the field.
func TestBaseDefaultAndValue(t *testing.T) {
	cases := []struct {
		name, line, want string
	}{
		{"missing", "", "main"},
		{"develop", "    base: develop\n", "develop"},
		{"blank", "    base: \"  \"\n", "main"},
		{"empty", "    base: \"\"\n", "main"},
		{"padded", "    base: \" develop \"\n", "develop"},
		{"slash", "    base: release/1.2\n", "release/1.2"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, err := loadBase(t, "true", tc.line)
			if err != nil {
				t.Fatal(err)
			}
			r := c.Apps[0].Repos[0]
			if r.Base != tc.want || r.BaseBranch() != tc.want {
				t.Fatalf("Base=%q BaseBranch()=%q, want %q", r.Base, r.BaseBranch(), tc.want)
			}
		})
	}
}

// R1/R9: a hand-built Repo (no Load) still defaults to main.
func TestBaseBranchZeroRepo(t *testing.T) {
	if got := (Repo{}).BaseBranch(); got != "main" {
		t.Fatalf("Repo{}.BaseBranch() = %q, want main", got)
	}
	if got := (Repo{Base: "  "}).BaseBranch(); got != "main" {
		t.Fatalf("blank BaseBranch() = %q, want main", got)
	}
	if got := (Repo{Base: " develop\t"}).BaseBranch(); got != "develop" {
		t.Fatalf("BaseBranch() = %q, want develop", got)
	}
	if DefaultBase != "main" {
		t.Fatalf("DefaultBase = %q", DefaultBase)
	}
}

// R2: a base with whitespace or a leading "-" is rejected, naming the app key and repo name,
// for enabled and disabled apps alike.
func TestBaseRejected(t *testing.T) {
	for _, enabled := range []string{"true", "false"} {
		for _, line := range []string{"    base: \"-x\"\n", "    base: \"dev branch\"\n", "    base: \"--upload-pack=x\"\n", "    base: \"dev\\tbranch\"\n"} {
			t.Run(enabled+"/"+strings.TrimSpace(line), func(t *testing.T) {
				_, err := loadBase(t, enabled, line)
				if err == nil {
					t.Fatal("want an error")
				}
				if !strings.Contains(err.Error(), `"shop"`) || !strings.Contains(err.Error(), `"api"`) || !strings.Contains(err.Error(), "base") {
					t.Fatalf("error should name the app key, repo and base: %v", err)
				}
			})
		}
	}
}

// R10: the example config shows base on shop-web; it parses and the other repo defaults to main.
func TestLoadExampleBase(t *testing.T) {
	c, err := Load("../../suites/example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	a := c.AppByChannel("C0000000001")
	if a.Repos[0].Base != "main" || a.Repos[1].Name != "shop-web" || a.Repos[1].BaseBranch() != "main" {
		t.Fatalf("repos: %+v", a.Repos)
	}
	b, _ := os.ReadFile("../../suites/example.yaml")
	if !strings.Contains(string(b), "base:") || !strings.Contains(string(b), "optional, default main") {
		t.Fatal("suites/example.yaml should show base with the comment \"optional, default main\"")
	}
}

// R10: docs/running.md describes base and its default.
func TestRunningDocDescribesBase(t *testing.T) {
	b, err := os.ReadFile("../../docs/running.md")
	if err != nil {
		t.Fatal(err)
	}
	var row string
	for _, l := range strings.Split(string(b), "\n") {
		if strings.Contains(l, "`base`") {
			row += l + "\n"
		}
	}
	if row == "" {
		t.Fatal("docs/running.md never mentions `base`")
	}
	for _, want := range []string{"main", "--base", "upstream/<base>"} {
		if !strings.Contains(row, want) && !strings.Contains(string(b), want) {
			t.Errorf("docs/running.md base description lacks %q", want)
		}
	}
	if !strings.Contains(row, "main") {
		t.Errorf("the `base` description should give its default (main): %q", row)
	}
}

func TestTimezoneAndDailyReport(t *testing.T) {
	base := "suite: x\nowners: [U1]\nlog_channel: {id: C1}\ndata_dir: /d\nrepos_dir: /r\n"
	load := func(extra string) (*Config, error) {
		p := filepath.Join(t.TempDir(), "s.yaml")
		os.WriteFile(p, []byte(base+extra), 0o644)
		return Load(p)
	}
	c, err := load("timezone: America/New_York\ndaily_report: \"08:00\"\n")
	if err != nil {
		t.Fatal(err)
	}
	if h, m, ok := c.DailyReportAt(); !ok || h != 8 || m != 0 || c.Location().String() != "America/New_York" {
		t.Fatalf("got %d:%d %v %s", h, m, ok, c.Location())
	}
	if c, err := load(""); err != nil || c.Location() != time.UTC || c.DailyReport != "" {
		t.Fatalf("defaults: %v %v", err, c)
	}
	for _, bad := range []string{"timezone: Mars/Olympus\n", "daily_report: \"8am\"\n", "daily_report: \"25:00\"\n"} {
		if _, err := load(bad); err == nil {
			t.Errorf("%q: want an error", bad)
		}
	}
}
