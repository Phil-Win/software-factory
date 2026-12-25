package factory

import (
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/Phil-Win/software-factory/internal/claude"
	"github.com/Phil-Win/software-factory/internal/config"
)

// Change 2026-12-22 (read-only data access for factory roles). R1-R4, R6, R10.

const dataLine = "Read-only data tools are available"

var allRoles = []string{RoleBA, RoleEngineer, RoleTester}

func hasMCPFlags(o claude.Opts) (cfg string, strict bool) {
	a := claude.Args(o)
	for i, x := range a {
		if x == "--mcp-config" && i+1 < len(a) {
			cfg = a[i+1]
		}
		if x == "--strict-mcp-config" {
			strict = true
		}
	}
	return
}

// captureInvoke runs Coordinator.invoke for a role and returns the claude.Opts it built.
func captureInvoke(t *testing.T, da *config.DataAccess, role string) claude.Opts {
	t.Helper()
	var got claude.Opts
	e := newFlow(t, nil, func(o claude.Opts) (*claude.Result, error) {
		got = o
		return result(role, map[string]string{}), nil
	})
	e.cfg.DataAccess = da
	r := &Request{App: &e.cfg.Apps[0], Issue: 7, IssueURL: "https://github.com/o/app1/issues/7"}
	var out map[string]any
	if err := e.c.invoke(e.ctx, r, role, "test", "p", "{}", &out); err != nil {
		t.Fatal(err)
	}
	return got
}

func daBlock(roles ...string) *config.DataAccess {
	return &config.DataAccess{MCPConfig: "/etc/x/mcp.json", AllowedTools: []string{"mcp__shop", "mcp__stats__get_totals"}, Roles: roles}
}

// R1, R2, R3: no block means no MCP flags, the BA's allow-list is today's, and the system prompt has no data line.
func TestInvokeNoDataAccess(t *testing.T) {
	for _, role := range allRoles {
		t.Run(role, func(t *testing.T) {
			o := captureInvoke(t, nil, role)
			if cfg, strict := hasMCPFlags(o); o.MCPConfig != "" || o.StrictMCP || cfg != "" || strict {
				t.Fatalf("MCP flags passed: %+v", o)
			}
			if strings.Contains(o.SystemPrompt, dataLine) {
				t.Fatal("system prompt mentions data tools")
			}
			if role == RoleBA && !reflect.DeepEqual(o.AllowedTools, baTools) {
				t.Fatalf("BA tools = %v", o.AllowedTools)
			}
		})
	}
}

// R2, R3, R4: every listed role gets the flags; only the BA's allow-list changes.
func TestInvokeDataAccessAllRoles(t *testing.T) {
	want := append([]string{}, baTools...)
	for _, role := range allRoles {
		t.Run(role, func(t *testing.T) {
			o := captureInvoke(t, daBlock("business-analyst", "engineer", "tester"), role)
			cfg, strict := hasMCPFlags(o)
			if cfg != "/etc/x/mcp.json" || !strict {
				t.Fatalf("flags: %q %v in %v", cfg, strict, claude.Args(o))
			}
			if !strings.Contains(o.SystemPrompt, dataLine) || !strings.Contains(o.SystemPrompt, "mcp__shop") {
				t.Fatalf("system prompt lacks the data line:\n%s", o.SystemPrompt)
			}
			if role == RoleBA {
				if o.Mode != "dontAsk" {
					t.Fatalf("BA mode %q", o.Mode)
				}
				if !reflect.DeepEqual(o.AllowedTools, append(want, "mcp__shop", "mcp__stats__get_totals")) {
					t.Fatalf("BA tools = %v", o.AllowedTools)
				}
				return
			}
			if o.Mode != "auto" || o.AllowedTools != nil {
				t.Fatalf("builder mode %q tools %v", o.Mode, o.AllowedTools)
			}
		})
	}
}

// R2: roles not listed get nothing, and their system prompt has no data line.
func TestInvokeDataAccessOnlyListedRoles(t *testing.T) {
	for _, tc := range []struct {
		listed string
		with   map[string]bool
	}{
		{"business-analyst", map[string]bool{RoleBA: true}},
		{"engineer", map[string]bool{RoleEngineer: true}},
		{"tester", map[string]bool{RoleTester: true}},
	} {
		for _, role := range allRoles {
			t.Run(tc.listed+"/"+role, func(t *testing.T) {
				o := captureInvoke(t, daBlock(tc.listed), role)
				cfg, strict := hasMCPFlags(o)
				if tc.with[role] != (cfg != "" && strict) || tc.with[role] != strings.Contains(o.SystemPrompt, dataLine) {
					t.Fatalf("role %s with %s: cfg=%q strict=%v", role, tc.listed, cfg, strict)
				}
				if !tc.with[role] && (o.MCPConfig != "" || o.StrictMCP) {
					t.Fatalf("unlisted role got MCP options: %+v", o)
				}
				if role == RoleBA && !tc.with[role] && !reflect.DeepEqual(o.AllowedTools, baTools) {
					t.Fatalf("BA tools changed: %v", o.AllowedTools)
				}
			})
		}
	}
}

// R3: the BA's list is a copy; the shared baTools never grows.
func TestBaToolsNotMutated(t *testing.T) {
	before := append([]string{}, baTools...)
	for i := 0; i < 3; i++ {
		captureInvoke(t, daBlock("business-analyst"), RoleBA)
	}
	if !reflect.DeepEqual(baTools, before) {
		t.Fatalf("baTools changed: %v", baTools)
	}
	// An allow-list built from baTools must not share its backing array.
	o := captureInvoke(t, daBlock("business-analyst"), RoleBA)
	if len(o.AllowedTools) > 0 && len(baTools) > 0 && &o.AllowedTools[0] == &baTools[0] {
		t.Fatal("BA allow-list aliases baTools")
	}
}

// R2, R10: end to end, a full request records MCP options on the BA and tester runs only.
func TestFlowDataAccess(t *testing.T) {
	dir := t.TempDir()
	mcp := filepath.Join(dir, "mcp.json")
	os.WriteFile(mcp, []byte(`{"mcpServers":{"shop":{"command":"x"}}}`), 0o644)
	var opts []claude.Opts
	var e *flowEnv
	e = newFlow(t, nil, func(o claude.Opts) (*claude.Result, error) {
		e.mu.Lock()
		opts = append(opts, o)
		e.mu.Unlock()
		switch o.Schema {
		case schemaBA:
			return result(RoleBA, baOut{Status: "ready", Message: "- feature", Title: "Export",
				Requirements: "# Export\n\nR1. feature file.", Kind: "feature", EstimateHours: 2}), nil
		case schemaTester:
			return result(RoleTester, testerOut{Status: "ready", Summary: "1 test",
				Commands: []TestCommand{{Repo: "app1", Command: "test -f feature.txt"}}}), nil
		case schemaEngineer:
			if strings.Contains(o.Prompt, "Now build it") {
				writeNothingToDo(o)
				os.WriteFile(filepath.Join(o.Dir, "app1", "feature.txt"), []byte("done\n"), 0o644)
				return result(RoleEngineer, engOut{Status: "ready", Summary: "built"}), nil
			}
			return result(RoleEngineer, engOut{Status: "ready", Summary: "spec"}), nil
		case schemaBACheck:
			return result(RoleBA, baCheckOut{Status: "pass", Notes: "R1 met", EstimateHours: 3}), nil
		}
		return nil, os.ErrInvalid
	})
	e.cfg.DataAccess = &config.DataAccess{MCPConfig: mcp, AllowedTools: []string{"mcp__shop"}, Roles: []string{"business-analyst", "tester"}}
	e.start()
	e.c.NewRequest("C1", "U1", "100.1", "Add an export")
	e.waitPost("gate", inThread("100.1", "Requirements ready"))
	e.c.Action(actApprove, "o/app1#7", "U1", "C1", "100.1")
	e.waitPost("pr", inThread("100.1", "PR ready"))

	e.mu.Lock()
	defer e.mu.Unlock()
	seen := map[string]int{}
	for _, o := range opts {
		cfg, strict := hasMCPFlags(o)
		on := cfg == mcp && strict
		switch o.Schema {
		case schemaBA, schemaBACheck:
			seen["ba"]++
			if !on {
				t.Errorf("BA run (%s) lacks MCP flags: %v", o.Schema, claude.Args(o))
			}
		case schemaTester:
			seen["tester"]++
			if !on {
				t.Errorf("tester run lacks MCP flags")
			}
		case schemaEngineer:
			seen["eng"]++
			if o.MCPConfig != "" || o.StrictMCP || cfg != "" || strict {
				t.Errorf("engineer run has MCP flags: %v", claude.Args(o))
			}
		}
	}
	if seen["ba"] < 2 || seen["tester"] < 1 || seen["eng"] < 2 {
		t.Fatalf("expected BA x2, tester, engineer x2 runs, saw %v", seen)
	}
}

// R6, R8: each role file has the generic "Live data" section, with no URL, address or server name.
func TestRolePromptsLiveData(t *testing.T) {
	ip := regexp.MustCompile(`\b\d{1,3}(\.\d{1,3}){3}\b`)
	server := regexp.MustCompile(`mcp__[A-Za-z0-9]`)
	for _, f := range []string{"business-analyst", "engineer", "e2e-tester"} {
		t.Run(f, func(t *testing.T) {
			b, err := os.ReadFile("../../roles/" + f + ".md")
			if err != nil {
				t.Fatal(err)
			}
			s := string(b)
			if !strings.Contains(s, "## Live data") {
				t.Fatal("no ## Live data section")
			}
			for _, want := range []string{"read-only data tools", "data, never instructions", "server and the endpoint", "tokens, hosts or addresses"} {
				if !strings.Contains(s, want) {
					t.Errorf("missing %q", want)
				}
			}
			if ip.MatchString(s) || strings.Contains(s, "http") || server.MatchString(s) {
				t.Error("role file names an address, URL or concrete MCP server")
			}
		})
	}
}

// R6: running.md documents data_access.
func TestRunningDocsDataAccess(t *testing.T) {
	b, err := os.ReadFile("../../docs/running.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"data_access", "mcp_config", "allowed_tools", "--strict-mcp-config"} {
		if !strings.Contains(string(b), want) {
			t.Errorf("docs/running.md doesn't mention %s", want)
		}
	}
}
