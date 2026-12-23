package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Change 2026-12-23 (per-app data access): an app's own data_access replaces the suite's for that app.

const appDABase = "suite: x\nowners: [U1]\nlog_channel: {id: C1}\ndata_dir: /d\nrepos_dir: /r\napps:\n" +
	"- key: weather\n  name: Weather lab\n  enabled: true\n  channel: {id: C2}\n  issue_repo: o/wx\n  repos:\n" +
	"  - name: wx\n    upstream: o/wx\n    fork: f/wx\n%s" +
	"- key: compute\n  name: Compute lab\n  enabled: true\n  channel: {id: C3}\n  issue_repo: o/cx\n  repos:\n" +
	"  - name: cx\n    upstream: o/cx\n    fork: f/cx\n"

func appDA(mcp, tools, roles string) string {
	return "  data_access:\n" + mcp + "    allowed_tools: " + tools + "\n    roles: " + roles + "\n"
}

func TestAppDataAccessLoadsAndResolves(t *testing.T) {
	block := appDA("    mcp_config: mcp.json\n", "[mcp__core]", "[business-analyst, engineer]")
	c, dir, err := loadRaw(t, strings.Replace(appDABase, "%s", block, 1), daMCP)
	if err != nil {
		t.Fatal(err)
	}
	wx := c.Apps[0].DataAccess
	if wx == nil || wx.MCPConfig != filepath.Join(dir, "mcp.json") {
		t.Fatalf("app mcp_config should resolve next to the config: %+v", wx)
	}
	if c.Apps[1].DataAccess != nil || c.DataAccess != nil {
		t.Fatalf("only the weather app has a block: suite %+v, compute %+v", c.DataAccess, c.Apps[1].DataAccess)
	}
}

func TestAppDataAccessInvalidNamesTheApp(t *testing.T) {
	block := appDA("    mcp_config: mcp.json\n", "[mcp__nosuch]", "[engineer]")
	_, _, err := loadRaw(t, strings.Replace(appDABase, "%s", block, 1), daMCP)
	if err == nil || !strings.Contains(err.Error(), `app "weather": data_access:`) || !strings.Contains(err.Error(), `names server "nosuch"`) {
		t.Fatalf("err = %v", err)
	}
}

func TestDataAccessForApp(t *testing.T) {
	suite := &DataAccess{MCPConfig: "/suite.json", AllowedTools: []string{"mcp__all"}, Roles: []string{"business-analyst", "engineer"}}
	own := &DataAccess{MCPConfig: "/wx.json", AllowedTools: []string{"mcp__wx"}, Roles: []string{"business-analyst"}}
	wx := &App{Key: "weather", DataAccess: own}
	cx := &App{Key: "compute"}
	c := &Config{DataAccess: suite, Apps: []App{*wx, *cx}}

	if got := c.DataAccessForApp(wx, "business-analyst"); got != own {
		t.Fatalf("weather BA should get its own block, got %+v", got)
	}
	// The app's block replaces the suite's: a role it doesn't list gets nothing, not the suite's block.
	if got := c.DataAccessForApp(wx, "engineer"); got != nil {
		t.Fatalf("weather engineer should get no block, got %+v", got)
	}
	if got := c.DataAccessForApp(cx, "engineer"); got != suite {
		t.Fatalf("compute falls back to the suite's block, got %+v", got)
	}
	if got := c.DataAccessForApp(nil, "business-analyst"); got != suite {
		t.Fatalf("no app falls back to the suite's block, got %+v", got)
	}
	none := &Config{Apps: []App{*cx}}
	if got := none.DataAccessForApp(cx, "business-analyst"); got != nil {
		t.Fatalf("no blocks anywhere: got %+v", got)
	}
}

// loadRaw is loadDA for a whole config text instead of daBase plus a suite block.
func loadRaw(t *testing.T, cfg, mcp string) (*Config, string, error) {
	t.Helper()
	dir := t.TempDir()
	if mcp != "" {
		if err := os.WriteFile(filepath.Join(dir, "mcp.json"), []byte(mcp), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	p := filepath.Join(dir, "s.yaml")
	if err := os.WriteFile(p, []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	c, err := Load(p)
	return c, dir, err
}
