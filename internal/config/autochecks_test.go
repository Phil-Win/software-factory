package config

// Acceptance tests for change 2026-12-26 (let the factory do the checks it can): R3, R19, R20.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func loadAuto(t *testing.T, top, repoExtra string) (*Config, error) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "s.yaml")
	y := "suite: x\nowners: [U1]\nlog_channel: {id: C1}\ndata_dir: /d\nrepos_dir: /r\n" + top +
		"apps:\n- key: shop\n  name: Shop\n  enabled: true\n  channel: {id: C2}\n  issue_repo: o/api\n  repos:\n" +
		"  - name: api\n    upstream: o/api\n    fork: f/api\n    live_url: https://shop.example\n" + repoExtra
	if err := os.WriteFile(p, []byte(y), 0o644); err != nil {
		t.Fatal(err)
	}
	return Load(p)
}

// R3: off unless the block says enabled; an engine config without it behaves as before.
func TestAutoChecksOffByDefault(t *testing.T) {
	c, err := loadAuto(t, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if c.AutoChecksOn() {
		t.Error("R3: on without a block")
	}
	c, err = loadAuto(t, "auto_checks: {enabled: false}\n", "")
	if err != nil || c.AutoChecksOn() {
		t.Errorf("R3: enabled:false: on=%v err=%v", c != nil && c.AutoChecksOn(), err)
	}
}

// R19/R20: on, with defaults; a missing credentials file or browser is not a config error.
func TestAutoChecksOnAndMissingFilesAreFine(t *testing.T) {
	c, err := loadAuto(t, "auto_checks: {enabled: true, credentials_file: /nonexistent/c.json, browser: /nonexistent/chromium}\n",
		"    version_url: https://shop.example/version\n    version_commit_field: build.sha\n    checker_account: admin\n")
	if err != nil {
		t.Fatalf("R20: %v", err)
	}
	if !c.AutoChecksOn() {
		t.Fatal("R3: not on")
	}
	r := c.Apps[0].Repos[0]
	if r.VersionURL != "https://shop.example/version" || r.VersionCommitField != "build.sha" || r.CheckerAccount != "admin" {
		t.Errorf("repo fields: %+v", r)
	}
	if c.AutoChecks.LiveWaitMinutes != 60 && c.AutoChecks.LiveWaitMinutes != 0 {
		t.Errorf("wait default: %d", c.AutoChecks.LiveWaitMinutes)
	}
}

func TestAutoChecksValidation(t *testing.T) {
	for _, tc := range []struct{ name, top, repo, want string }{
		{"version url scheme", "", "    version_url: ftp://x.example/v\n", "version_url"},
		{"version url relative", "", "    version_url: /version\n", "version_url"},
		{"version url user info", "", "    version_url: https://u:p@x.example/v\n", "version_url"},
		{"account chars", "", "    checker_account: \"a b/c\"\n", "checker_account"},
		{"negative wait", "auto_checks: {enabled: true, live_wait_minutes: -1}\n", "", "live_wait_minutes"},
		{"negative poll", "auto_checks: {enabled: true, live_poll_minutes: -3}\n", "", "live_poll_minutes"},
	} {
		_, err := loadAuto(t, tc.top, tc.repo)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: want an error naming %s, got %v", tc.name, tc.want, err)
		}
	}
}
