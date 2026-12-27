package main

import (
	"os"
	"strings"
	"testing"
)

// R1: `factory rewrite-checks` needs -config, and refuses when ANTHROPIC_API_KEY is set (the same
// refusal as the factory itself). The root refusal can't be run in CI.
func TestRunRewriteChecksRefusals(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("running as root: the command refuses before anything else")
	}
	t.Setenv("SLACK_APP_TOKEN", "")
	t.Setenv("SLACK_BOT_TOKEN", "")
	t.Run("no config", func(t *testing.T) {
		t.Setenv("ANTHROPIC_API_KEY", "")
		err := runRewriteChecks(nil)
		if err == nil || !strings.Contains(err.Error(), "-config") {
			t.Errorf("err = %v, want one naming -config", err)
		}
	})
	t.Run("api key set", func(t *testing.T) {
		t.Setenv("ANTHROPIC_API_KEY", "sk-test-not-real")
		err := runRewriteChecks([]string{"-config", "../../suites/example.yaml", "-roles", "../../roles"})
		if err == nil || !strings.Contains(err.Error(), "ANTHROPIC_API_KEY") {
			t.Errorf("err = %v, want the API key refusal", err)
		}
	})
	t.Run("unknown flag", func(t *testing.T) {
		if err := runRewriteChecks([]string{"-nope"}); err == nil {
			t.Error("an unknown flag should be an error")
		}
	})
}
