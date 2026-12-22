package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Change 2026-12-22 (read-only data access for factory roles). R1 and R5.

const daBase = "suite: x\nowners: [U1]\nlog_channel: {id: C1}\ndata_dir: /d\nrepos_dir: /r\napps:\n" +
	"- key: shop\n  name: Shop\n  enabled: true\n  channel: {id: C2}\n  issue_repo: o/api\n  repos:\n" +
	"  - name: api\n    upstream: o/api\n    fork: f/api\n"

const daMCP = `{"mcpServers":{"core":{"command":"x"},"tracker":{"command":"y"}}}`

// loadDA writes a config next to an MCP JSON (content mcp; "" means no file) and loads it.
func loadDA(t *testing.T, block, mcp string) (*Config, string, error) {
	t.Helper()
	dir := t.TempDir()
	if mcp != "" {
		if err := os.WriteFile(filepath.Join(dir, "mcp.json"), []byte(mcp), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	p := filepath.Join(dir, "s.yaml")
	if err := os.WriteFile(p, []byte(daBase+block), 0o644); err != nil {
		t.Fatal(err)
	}
	c, err := Load(p)
	return c, dir, err
}

func da(mcp, tools, roles string) string {
	return fmt.Sprintf("data_access:\n%s  allowed_tools: %s\n  roles: %s\n", mcp, tools, roles)
}

// R1: no block means nil and no role has access.
func TestDataAccessAbsent(t *testing.T) {
	c, _, err := loadDA(t, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if c.DataAccess != nil {
		t.Fatalf("DataAccess = %+v", c.DataAccess)
	}
	for _, r := range []string{"business-analyst", "engineer", "e2e-tester", "tester", "other"} {
		if c.DataAccessFor(r) != nil {
			t.Errorf("DataAccessFor(%q) should be nil", r)
		}
	}
}

// R1, R5: a valid block loads; a relative mcp_config resolves next to the config file.
func TestDataAccessValid(t *testing.T) {
	c, dir, err := loadDA(t, da("  mcp_config: mcp.json\n", "[mcp__core, mcp__tracker__get_x]", "[business-analyst, engineer, tester]"), daMCP)
	if err != nil {
		t.Fatal(err)
	}
	if c.DataAccess == nil || c.DataAccess.MCPConfig != filepath.Join(dir, "mcp.json") {
		t.Fatalf("mcp_config should resolve next to the config: %+v", c.DataAccess)
	}
	if strings.Join(c.DataAccess.AllowedTools, ",") != "mcp__core,mcp__tracker__get_x" {
		t.Fatalf("allowed_tools: %v", c.DataAccess.AllowedTools)
	}
}

// R1, R2: DataAccessFor returns the block for listed roles; tester and e2e-tester are the same role.
func TestDataAccessFor(t *testing.T) {
	for _, tc := range []struct {
		name  string
		roles []string
		want  map[string]bool
	}{
		{"ba only", []string{"business-analyst"}, map[string]bool{"business-analyst": true}},
		{"tester alias", []string{"tester"}, map[string]bool{"e2e-tester": true, "tester": true}},
		{"e2e-tester name", []string{"e2e-tester"}, map[string]bool{"e2e-tester": true, "tester": true}},
		{"all", []string{"business-analyst", "engineer", "tester"}, map[string]bool{"business-analyst": true, "engineer": true, "e2e-tester": true, "tester": true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Built without Load, as coordinator tests do.
			c := &Config{DataAccess: &DataAccess{MCPConfig: "/m.json", AllowedTools: []string{"mcp__core"}, Roles: tc.roles}}
			for _, r := range []string{"business-analyst", "engineer", "e2e-tester", "tester"} {
				got := c.DataAccessFor(r)
				if (got != nil) != tc.want[r] {
					t.Errorf("DataAccessFor(%q) = %v, want listed=%v", r, got, tc.want[r])
				}
				if got != nil && got.MCPConfig != "/m.json" {
					t.Errorf("wrong block for %q: %+v", r, got)
				}
			}
		})
	}
}

// R5: each bad block fails with a message that starts data_access: and names the problem.
func TestDataAccessInvalid(t *testing.T) {
	ok := "  mcp_config: mcp.json\n"
	for _, tc := range []struct {
		name, block, mcp, want string
	}{
		{"missing mcp_config", da("", "[mcp__core]", "[engineer]"), daMCP, "mcp_config is required"},
		{"unreadable", da("  mcp_config: nope.json\n", "[mcp__core]", "[engineer]"), "", "mcp_config"},
		{"bad json", da(ok, "[mcp__core]", "[engineer]"), "{not json", "mcp_config"},
		{"no servers", da(ok, "[mcp__core]", "[engineer]"), `{"mcpServers":{}}`, "no mcpServers"},
		{"empty tools", da(ok, "[]", "[engineer]"), daMCP, "allowed_tools is required"},
		{"builtin tool", da(ok, "[Read]", "[engineer]"), daMCP, "is not an MCP tool"},
		{"bare prefix", da(ok, "[mcp__]", "[engineer]"), daMCP, "is not an MCP tool"},
		{"empty tool part", da(ok, "[mcp__core__]", "[engineer]"), daMCP, "is not an MCP tool"},
		{"comma", da(ok, `["mcp__core,Bash"]`, "[engineer]"), daMCP, "is not an MCP tool"},
		{"space", da(ok, `["mcp__core Bash"]`, "[engineer]"), daMCP, "is not an MCP tool"},
		{"unknown server", da(ok, "[mcp__nosuch]", "[engineer]"), daMCP, `names server "nosuch"`},
		{"empty roles", da(ok, "[mcp__core]", "[]"), daMCP, "roles is required"},
		{"unknown role", da(ok, "[mcp__core]", "[admin]"), daMCP, `unknown role "admin"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := loadDA(t, tc.block, tc.mcp)
			if err == nil {
				t.Fatal("expected an error")
			}
			if !strings.Contains(err.Error(), "data_access:") || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want data_access: … %s", err, tc.want)
			}
		})
	}
}

// R5: the shared MCP helpers the desk check also uses.
func TestMCPHelpers(t *testing.T) {
	p := filepath.Join(t.TempDir(), "m.json")
	os.WriteFile(p, []byte(daMCP), 0o644)
	m, err := MCPServers(p)
	if err != nil || len(m) != 2 {
		t.Fatalf("MCPServers: %v %v", m, err)
	}
	if err := CheckMCPTools(p, []string{"mcp__core", "mcp__tracker__x"}); err != nil {
		t.Fatal(err)
	}
	err = CheckMCPTools(p, []string{"mcp__core", "mcp__zzz__x"})
	if err == nil || !strings.Contains(err.Error(), `names server "zzz", which isn't in `+p) {
		t.Fatalf("got %v", err)
	}
	if _, err := MCPServers(filepath.Join(t.TempDir(), "missing.json")); err == nil {
		t.Fatal("missing file should fail")
	}
	os.WriteFile(p, []byte(`{"mcpServers":{}}`), 0o644)
	if _, err := MCPServers(p); err == nil || !strings.Contains(err.Error(), "no mcpServers") {
		t.Fatalf("got %v", err)
	}
}
