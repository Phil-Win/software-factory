package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"
)

// DeskConfig is one data desk: a Slack channel where Phil asks questions about a suite's data and
// Claude answers from read-only MCP servers only (no code, no files, no web). See `factory desk`.
type DeskConfig struct {
	Suite             string   `yaml:"suite"`
	Owners            []string `yaml:"owners"`      // Slack member IDs whose questions are answered
	Channel           Channel  `yaml:"channel"`     // e.g. #data-desk
	LogChannel        Channel  `yaml:"log_channel"` // optional: start, stop, errors
	DataDir           string   `yaml:"data_dir"`    // run log (desk.db) and an empty working directory
	MCPConfig         string   `yaml:"mcp_config"`  // MCP servers JSON; the only tools the desk has
	AllowedTools      []string `yaml:"allowed_tools"`
	Model             string   `yaml:"model"`      // "" = Claude Code's default
	RulesFile         string   `yaml:"rules_file"` // suite-specific notes appended to the role; relative to this file
	RunTimeoutMinutes int      `yaml:"run_timeout_minutes"`
}

func LoadDesk(path string) (*DeskConfig, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var c DeskConfig
	if err := yaml.Unmarshal(b, &c); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if c.RulesFile != "" && !filepath.IsAbs(c.RulesFile) {
		c.RulesFile = filepath.Join(filepath.Dir(path), c.RulesFile)
	}
	if c.RunTimeoutMinutes == 0 {
		c.RunTimeoutMinutes = 15
	}
	return &c, c.validate()
}

func (c *DeskConfig) validate() error {
	var errs []string
	if c.Suite == "" {
		errs = append(errs, "suite is required")
	}
	if len(c.Owners) == 0 {
		errs = append(errs, "owners needs at least one Slack member ID")
	}
	for _, o := range c.Owners {
		if !strings.HasPrefix(o, "U") && !strings.HasPrefix(o, "W") {
			errs = append(errs, fmt.Sprintf("owner %q is not a Slack member ID", o))
		}
	}
	if c.Channel.ID == "" {
		errs = append(errs, "channel.id is required")
	}
	if c.DataDir == "" {
		errs = append(errs, "data_dir is required")
	}
	if c.MCPConfig == "" {
		errs = append(errs, "mcp_config is required (the desk's only tools)")
	}
	if len(c.AllowedTools) == 0 {
		errs = append(errs, "allowed_tools is required, e.g. [mcp__core, mcp__tracker]")
	}
	for _, t := range c.AllowedTools {
		if !strings.HasPrefix(t, "mcp__") {
			errs = append(errs, fmt.Sprintf("allowed_tools: %q is not an MCP tool (mcp__<server>[__<tool>]); the desk gets no built-in tools", t))
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("desk config: %s", strings.Join(errs, "; "))
	}
	return nil
}

func (c *DeskConfig) IsOwner(user string) bool {
	for _, o := range c.Owners {
		if o == user {
			return true
		}
	}
	return false
}
