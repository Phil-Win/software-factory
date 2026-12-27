// Command factory runs one copy of the software factory for one suite.
//
//	factory -config /etc/software-factory/<suite>.yaml -roles roles
//	factory export -config /etc/software-factory/<suite>.yaml -out <dir>   (the ledger; see export.go)
//	factory desk -config /etc/data-desk/<suite>.yaml -roles roles          (the data desk; see desk.go)
//	factory info -config <file>    (the build commit and a digest per setting, as in <data_dir>/state/engine.json)
//	factory rewrite-checks -config /etc/software-factory/<suite>.yaml -roles roles [-confirm]   (see rewrite.go)
//	factory press-drop -config <file> <id>   (one press from another page, on stdin; see pressdrop.go)
//
// The suite config (and its rules file) is private to each suite and lives on the host, not in
// this repo; suites/example.yaml shows the format.
//
// Tokens come from the environment (systemd EnvironmentFile): SLACK_APP_TOKEN (xapp-…,
// Socket Mode) and SLACK_BOT_TOKEN (xoxb-…). GitHub access is the host's `gh` login.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"strings"
	"syscall"
	_ "time/tzdata" // the report's timezone works on hosts without zoneinfo

	"github.com/Phil-Win/software-factory/internal/claude"
	"github.com/Phil-Win/software-factory/internal/config"
	"github.com/Phil-Win/software-factory/internal/factory"
	"github.com/Phil-Win/software-factory/internal/gh"
	"github.com/Phil-Win/software-factory/internal/runlog"
	"github.com/Phil-Win/software-factory/internal/slackbot"
)

var version = "dev" // set at build time

func main() {
	log.SetFlags(log.LstdFlags | log.Lmsgprefix)
	if len(os.Args) > 1 && os.Args[1] == "export" {
		if err := runExport(os.Args[2:]); err != nil {
			log.Fatal(err)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "info" {
		if err := runInfo(os.Args[2:]); err != nil {
			log.Fatal(err)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "rewrite-checks" {
		if err := runRewriteChecks(os.Args[2:]); err != nil {
			log.Fatal(err)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "press-drop" {
		if err := runPressDrop(os.Args[2:]); err != nil {
			log.Fatal(err)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "desk" {
		if err := runDesk(os.Args[2:]); err != nil {
			log.Fatal(err)
		}
		return
	}
	cfgPath := flag.String("config", "", "suite config, e.g. /etc/software-factory/<suite>.yaml")
	rolesDir := flag.String("roles", "roles", "folder with the role definitions")
	check := flag.Bool("check", false, "check the config, Slack channels and GitHub labels, then exit")
	flag.Parse()
	log.SetFlags(log.LstdFlags | log.Lmsgprefix)

	if err := run(*cfgPath, *rolesDir, *check); err != nil {
		log.Fatal(err)
	}
}

func run(cfgPath, rolesDir string, checkOnly bool) error {
	if cfgPath == "" {
		return fmt.Errorf("-config is required")
	}
	if os.Geteuid() == 0 {
		return fmt.Errorf("refusing to run as root: run as the suite's own user (see deploy/install.sh)")
	}
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return err
	}
	roles, err := factory.LoadRoles(rolesDir)
	if err != nil {
		return err
	}
	rules := ""
	if cfg.RulesFile != "" {
		b, err := os.ReadFile(cfg.RulesFile)
		if err != nil {
			return fmt.Errorf("rules_file: %w", err)
		}
		rules = strings.TrimSpace(string(b))
	}
	if os.Getenv("ANTHROPIC_API_KEY") != "" {
		return fmt.Errorf("ANTHROPIC_API_KEY is set: role runs would bill the API instead of the Claude subscription; unset it")
	}
	appTok, botTok := os.Getenv("SLACK_APP_TOKEN"), os.Getenv("SLACK_BOT_TOKEN")
	if !strings.HasPrefix(appTok, "xapp-") || !strings.HasPrefix(botTok, "xoxb-") {
		return fmt.Errorf("SLACK_APP_TOKEN (xapp-…) and SLACK_BOT_TOKEN (xoxb-…) must be set")
	}
	if err := os.MkdirAll(cfg.DataDir, 0o755); err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	bot := slackbot.New(appTok, botTok)
	team, err := bot.Auth(ctx)
	if err != nil {
		return fmt.Errorf("slack auth: %w", err)
	}
	// Refuse to start if a channel ID doesn't match its configured name.
	chans := append([]config.Channel{cfg.LogChannel}, func() (cs []config.Channel) {
		for _, a := range cfg.Apps {
			if a.Enabled {
				cs = append(cs, a.Channel)
			}
		}
		return
	}()...)
	for _, ch := range chans {
		name, err := bot.ChannelName(ctx, ch.ID)
		if err != nil {
			return fmt.Errorf("slack channel %s (%s): %w (is the app invited to it?)", ch.ID, ch.Name, err)
		}
		if ch.Name != "" && name != ch.Name {
			return fmt.Errorf("slack channel %s is #%s, config says #%s", ch.ID, name, ch.Name)
		}
	}
	for _, a := range cfg.Apps {
		if a.Enabled {
			if err := gh.EnsureLabels(ctx, a.IssueRepo); err != nil {
				return fmt.Errorf("labels on %s: %w", a.IssueRepo, err)
			}
		}
	}
	log.Printf("factory %s: config ok: suite %s, Slack team %s, %d channels checked", version, cfg.Suite, team, len(chans))
	if da := cfg.DataAccess; da != nil {
		log.Printf("data access: %d MCP tool rules for roles %s from %s", len(da.AllowedTools), strings.Join(da.Roles, ", "), da.MCPConfig)
	}
	for _, a := range cfg.Apps {
		if da := a.DataAccess; da != nil && a.Enabled {
			log.Printf("data access for app %s (replaces the suite's): %d MCP tool rules for roles %s from %s", a.Key, len(da.AllowedTools), strings.Join(da.Roles, ", "), da.MCPConfig)
		}
	}
	if checkOnly {
		return nil
	}
	if err := factory.WriteEngineInfo(cfg.DataDir, version, cfgPath); err != nil {
		log.Printf("engine info: %v", err) // only the report is missing; the factory still runs
	}

	rl, err := runlog.Open(cfg.DataDir, cfg.Suite)
	if err != nil {
		return err
	}
	defer rl.Close()

	co := factory.New(ctx, cfg, bot, rl, claude.Run, roles, rules)
	var names []string
	for _, a := range cfg.Apps {
		if a.Enabled {
			names = append(names, "#"+a.Channel.Name)
		}
	}
	_, _ = bot.Post(ctx, slackbot.Message{Channel: cfg.LogChannel.ID,
		Text: fmt.Sprintf("Factory %s up (suite %s). Listening in %s.", version, cfg.Suite, strings.Join(names, ", "))})

	go co.Run(ctx)
	err = bot.Run(ctx, co)
	_, _ = bot.Post(context.Background(), slackbot.Message{Channel: cfg.LogChannel.ID, Text: "Factory stopping."})
	if ctx.Err() != nil {
		return nil
	}
	return err
}

// runInfo prints what the engine reports about itself for a config file: its build commit and a
// digest per setting (no values). It starts nothing and doesn't validate the config.
func runInfo(args []string) error {
	fs := flag.NewFlagSet("info", flag.ContinueOnError)
	cfgPath := fs.String("config", "", "suite config, e.g. /etc/software-factory/<suite>.yaml")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *cfgPath == "" {
		return fmt.Errorf("-config is required")
	}
	info, err := factory.ReadEngineInfo(version, *cfgPath)
	if err != nil {
		return err
	}
	b, err := json.MarshalIndent(info, "", "  ")
	if err != nil {
		return err
	}
	fmt.Println(string(b))
	return nil
}
