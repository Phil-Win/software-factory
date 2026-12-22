package config

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
)

// MCPServers reads an MCP config JSON and returns its mcpServers.
func MCPServers(path string) (map[string]json.RawMessage, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("mcp_config: %w", err)
	}
	var m struct {
		Servers map[string]json.RawMessage `json:"mcpServers"`
	}
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, fmt.Errorf("mcp_config %s: %w", path, err)
	}
	if len(m.Servers) == 0 {
		return nil, fmt.Errorf("mcp_config %s: no mcpServers", path)
	}
	return m.Servers, nil
}

// CheckMCPTools makes sure every tool (mcp__<server>[__<tool>]) names a server in the MCP config.
func CheckMCPTools(path string, tools []string) error {
	servers, err := MCPServers(path)
	if err != nil {
		return err
	}
	for _, t := range tools {
		if s := mcpServer(t); !hasKey(servers, s) {
			return fmt.Errorf("allowed_tools: %s names server %q, which isn't in %s", t, s, path)
		}
	}
	return nil
}

// mcpServer is the server part of an MCP tool name.
func mcpServer(tool string) string {
	return strings.SplitN(strings.TrimPrefix(tool, "mcp__"), "__", 2)[0]
}

// validMCPTool reports whether t is mcp__<server>[__<tool>] with only letters, digits, _ and -.
func validMCPTool(t string) bool {
	rest, ok := strings.CutPrefix(t, "mcp__")
	if !ok || rest == "" || strings.ContainsFunc(rest, func(r rune) bool {
		return !(r == '_' || r == '-' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z')
	}) {
		return false
	}
	server, tool, hasTool := strings.Cut(rest, "__")
	return server != "" && (!hasTool || tool != "")
}

func hasKey(m map[string]json.RawMessage, k string) bool {
	_, ok := m[k]
	return ok
}
