package factory

import (
	"strings"
	"testing"

	"github.com/Phil-Win/software-factory/internal/claude"
	"github.com/Phil-Win/software-factory/internal/config"
)

// Change 2026-12-23 (per-app data access): a request's app block replaces the suite's for that request.
func TestInvokeUsesTheAppsDataAccess(t *testing.T) {
	suite := &config.DataAccess{MCPConfig: "/suite.json", AllowedTools: []string{"mcp__all"}, Roles: []string{"business-analyst", "engineer"}}
	own := &config.DataAccess{MCPConfig: "/wx.json", AllowedTools: []string{"mcp__wx__get"}, Roles: []string{"business-analyst"}}
	for _, tc := range []struct {
		name, role, wantCfg, wantServer string
		appBlock                        *config.DataAccess
	}{
		{"app block, listed role", RoleBA, "/wx.json", "`mcp__wx`", own},
		{"app block, unlisted role gets nothing", RoleEngineer, "", "", own},
		{"no app block falls back to the suite", RoleEngineer, "/suite.json", "`mcp__all`", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got claude.Opts
			e := newFlow(t, nil, func(o claude.Opts) (*claude.Result, error) {
				got = o
				return result(tc.role, map[string]string{}), nil
			})
			e.cfg.DataAccess = suite
			e.cfg.Apps[0].DataAccess = tc.appBlock
			r := &Request{App: &e.cfg.Apps[0], Issue: 7, IssueURL: "https://github.com/o/app1/issues/7"}
			var out map[string]any
			if err := e.c.invoke(e.ctx, r, tc.role, "test", "p", "{}", &out); err != nil {
				t.Fatal(err)
			}
			cfg, strict := hasMCPFlags(got)
			if cfg != tc.wantCfg || (tc.wantCfg != "") != strict {
				t.Fatalf("mcp-config = %q strict=%v, want %q", cfg, strict, tc.wantCfg)
			}
			hasLine := strings.Contains(got.SystemPrompt, dataLine)
			if (tc.wantServer != "") != hasLine || (hasLine && !strings.Contains(got.SystemPrompt, tc.wantServer)) {
				t.Fatalf("system prompt data line wrong (want server %q):\n%s", tc.wantServer, got.SystemPrompt)
			}
			if tc.role == RoleBA && tc.appBlock == own && !strings.Contains(strings.Join(got.AllowedTools, ","), "mcp__wx__get") {
				t.Fatalf("BA allow-list lacks the app's tool: %v", got.AllowedTools)
			}
		})
	}
}
