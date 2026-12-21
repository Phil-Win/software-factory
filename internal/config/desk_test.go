package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadDesk(t *testing.T) {
	dir := t.TempDir()
	write := func(body string) string {
		p := filepath.Join(dir, "desk.yaml")
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	c, err := LoadDesk(write(`suite: s
owners: [U1]
channel: {id: C1, name: data-desk}
data_dir: /d
mcp_config: /m.json
allowed_tools: [mcp__core]
rules_file: rules.md
`))
	if err != nil {
		t.Fatal(err)
	}
	if c.RunTimeoutMinutes != 15 || c.RulesFile != filepath.Join(dir, "rules.md") || !c.IsOwner("U1") || c.IsOwner("U2") {
		t.Fatalf("%+v", c)
	}
	_, err = LoadDesk(write(`suite: s
owners: [phil]
channel: {id: C1}
data_dir: /d
mcp_config: /m.json
allowed_tools: [mcp__core, Bash]
`))
	if err == nil || !strings.Contains(err.Error(), `"phil" is not a Slack member ID`) || !strings.Contains(err.Error(), `"Bash" is not an MCP tool`) {
		t.Fatalf("err = %v", err)
	}
}
