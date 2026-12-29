package factory

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// R20: docs/running.md describes the usage-limit pause and its run-log event kinds.
func TestRunningDocsCoverUsageLimit(t *testing.T) {
	b, err := os.ReadFile("../../docs/running.md")
	if err != nil {
		t.Fatal(err)
	}
	doc := string(b)
	for _, want := range []string{"Claude usage limit", "`usage-limit`", "`resume`", "per estimated hour"} {
		if !strings.Contains(doc, want) {
			t.Errorf("docs/running.md doesn't mention %s", want)
		}
	}
}

// R18: docs/running.md describes the four kinds, the hold, the retry interval and the sign-in step,
// and (the repo is public) carries no hostname, address or suite name.
func TestRunningDocsCoverHold(t *testing.T) {
	b, err := os.ReadFile("../../docs/running.md")
	if err != nil {
		t.Fatal(err)
	}
	doc := string(b)
	for _, want := range []string{"When Claude stops answering", "usage limit", "sign-in expired or refused", "plan ended", "outage", "held",
		"10 minutes", "6 hours", "sign in again by hand", "`holds`", "`held_until`", "`held`"} {
		if !strings.Contains(doc, want) {
			t.Errorf("docs/running.md doesn't mention %q", want)
		}
	}
	for name, re := range map[string]*regexp.Regexp{
		"an IP address": regexp.MustCompile(`\b\d{1,3}\.\d{1,3}\.\d{1,3}\.\d{1,3}\b`),
		"a hostname":    regexp.MustCompile(`(?i)\b[a-z0-9-]+\.(?:lan|local|internal|home|ts\.net)\b`),
		"a suite name":  regexp.MustCompile(`(?i)(?:fg-collect|collectibles-hq|future ?gadget|collector crypt)`),
	} {
		if m := re.FindString(doc); m != "" {
			t.Errorf("docs/running.md contains %s: %q", name, m)
		}
	}
}
