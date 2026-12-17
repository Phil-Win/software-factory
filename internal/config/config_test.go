package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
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
