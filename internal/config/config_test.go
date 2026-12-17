package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadCollectibles(t *testing.T) {
	c, err := Load("../../suites/collectibles.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if !c.IsOwner("U0CUEHA3ECQ") || c.IsOwner("U999") {
		t.Fatal("owners")
	}
	a := c.AppByChannel("C0CTL1GKGKC")
	if a == nil || a.Key != "cm" || len(a.Repos) != 2 || a.Repos[0].Name != "fg-collect-core" {
		t.Fatalf("cm app: %+v", a)
	}
	if c.AppByChannel("C0CTL1JSM6E") != nil {
		t.Fatal("disabled tracker app should not match")
	}
	if c.LogChannel.Name != "factory-log" || c.MaxFixRounds != 3 {
		t.Fatalf("defaults: %+v", c)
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
