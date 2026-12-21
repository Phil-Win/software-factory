package main

// factory desk runs a suite's data desk (internal/desk):
//
//	factory desk -config /etc/data-desk/<suite>.yaml -roles roles [-check]
//
// Tokens come from the environment (systemd EnvironmentFile /etc/data-desk/<suite>.env):
// SLACK_APP_TOKEN and SLACK_BOT_TOKEN for the Data Desk Slack app, and whatever tokens the MCP
// servers in mcp_config read (Claude Code passes its environment to them).

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/Phil-Win/software-factory/internal/claude"
	"github.com/Phil-Win/software-factory/internal/config"
	"github.com/Phil-Win/software-factory/internal/desk"
	"github.com/Phil-Win/software-factory/internal/runlog"
	"github.com/Phil-Win/software-factory/internal/slackbot"
)

func runDesk(args []string) error {
	fs := flag.NewFlagSet("desk", flag.ExitOnError)
	cfgPath := fs.String("config", "", "desk config, e.g. /etc/data-desk/<suite>.yaml")
	rolesDir := fs.String("roles", "roles", "folder with the role definitions")
	check := fs.Bool("check", false, "check the config, MCP servers file and Slack channels, then exit")
	_ = fs.Parse(args)
	if *cfgPath == "" {
		return fmt.Errorf("-config is required")
	}
	if os.Geteuid() == 0 {
		return fmt.Errorf("refusing to run as root: run as the desk's own user (see deploy/install-desk.sh)")
	}
	cfg, err := config.LoadDesk(*cfgPath)
	if err != nil {
		return err
	}
	role, err := os.ReadFile(filepath.Join(*rolesDir, desk.Role+".md"))
	if err != nil {
		return fmt.Errorf("role: %w", err)
	}
	rules := ""
	if cfg.RulesFile != "" {
		b, err := os.ReadFile(cfg.RulesFile)
		if err != nil {
			return fmt.Errorf("rules_file: %w", err)
		}
		rules = string(b)
	}
	if err := checkMCPConfig(cfg); err != nil {
		return err
	}
	if os.Getenv("ANTHROPIC_API_KEY") != "" {
		return fmt.Errorf("ANTHROPIC_API_KEY is set: runs would bill the API instead of the Claude subscription; unset it")
	}
	appTok, botTok := os.Getenv("SLACK_APP_TOKEN"), os.Getenv("SLACK_BOT_TOKEN")
	if !strings.HasPrefix(appTok, "xapp-") || !strings.HasPrefix(botTok, "xoxb-") {
		return fmt.Errorf("SLACK_APP_TOKEN (xapp-…) and SLACK_BOT_TOKEN (xoxb-…) must be set")
	}
	if err := os.MkdirAll(cfg.DataDir, 0o700); err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	bot := slackbot.New(appTok, botTok)
	team, err := bot.Auth(ctx)
	if err != nil {
		return fmt.Errorf("slack auth: %w", err)
	}
	chans := []config.Channel{cfg.Channel}
	if cfg.LogChannel.ID != "" {
		chans = append(chans, cfg.LogChannel)
	}
	for _, ch := range chans {
		name, err := bot.ChannelName(ctx, ch.ID)
		if err != nil {
			return fmt.Errorf("slack channel %s (%s): %w (is the app invited to it?)", ch.ID, ch.Name, err)
		}
		if ch.Name != "" && name != ch.Name {
			return fmt.Errorf("slack channel %s is #%s, config says #%s", ch.ID, name, ch.Name)
		}
	}
	log.Printf("desk %s: config ok: suite %s, Slack team %s, channel #%s", version, cfg.Suite, team, cfg.Channel.Name)
	if *check {
		return nil
	}

	rl, err := runlog.Open(cfg.DataDir, cfg.Suite)
	if err != nil {
		return err
	}
	defer rl.Close()
	d, err := desk.New(cfg, bot, rl, claude.Run, string(role), rules)
	if err != nil {
		return err
	}
	if cfg.LogChannel.ID != "" {
		_, _ = bot.Post(ctx, slackbot.Message{Channel: cfg.LogChannel.ID,
			Text: fmt.Sprintf("Data desk %s up (suite %s). Listening in #%s.", version, cfg.Suite, cfg.Channel.Name)})
	}
	go d.Run(ctx)
	err = bot.Run(ctx, d)
	if cfg.LogChannel.ID != "" {
		_, _ = bot.Post(context.Background(), slackbot.Message{Channel: cfg.LogChannel.ID, Text: "Data desk stopping."})
	}
	if ctx.Err() != nil {
		return nil
	}
	return err
}

// checkMCPConfig makes sure every allowed tool names a server in the MCP config.
func checkMCPConfig(cfg *config.DeskConfig) error {
	b, err := os.ReadFile(cfg.MCPConfig)
	if err != nil {
		return fmt.Errorf("mcp_config: %w", err)
	}
	var m struct {
		Servers map[string]json.RawMessage `json:"mcpServers"`
	}
	if err := json.Unmarshal(b, &m); err != nil {
		return fmt.Errorf("mcp_config %s: %w", cfg.MCPConfig, err)
	}
	if len(m.Servers) == 0 {
		return fmt.Errorf("mcp_config %s: no mcpServers", cfg.MCPConfig)
	}
	for _, t := range cfg.AllowedTools {
		server := strings.SplitN(strings.TrimPrefix(t, "mcp__"), "__", 2)[0]
		if _, ok := m.Servers[server]; !ok {
			return fmt.Errorf("allowed_tools: %s names server %q, which isn't in %s", t, server, cfg.MCPConfig)
		}
	}
	return nil
}
