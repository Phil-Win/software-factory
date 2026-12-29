package main

// factory rewrite-checks rewrites the checks already waiting (internal/factory/rewrite.go):
//
//	factory rewrite-checks -config /etc/software-factory/<suite>.yaml -roles roles [-confirm]
//
// Without -confirm it's a preview: it writes its proposals to <data_dir>/rewrite-checks/plan.json and
// prints them, and changes nothing else. With -confirm it applies them. Run it by hand, as the suite's
// user with its environment file loaded, beside the running factory; stop it any time and run it again
// to carry on.

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/Phil-Win/software-factory/internal/config"
	"github.com/Phil-Win/software-factory/internal/factory"
	"github.com/Phil-Win/software-factory/internal/provider"
	"github.com/Phil-Win/software-factory/internal/runlog"
	"github.com/Phil-Win/software-factory/internal/slackbot"
)

func runRewriteChecks(args []string) error {
	fs := flag.NewFlagSet("rewrite-checks", flag.ContinueOnError)
	cfgPath := fs.String("config", "", "suite config, e.g. /etc/software-factory/<suite>.yaml")
	rolesDir := fs.String("roles", "roles", "folder with the role definitions")
	confirm := fs.Bool("confirm", false, "apply the plan; without it, a preview that changes nothing")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *cfgPath == "" {
		return fmt.Errorf("-config is required")
	}
	if os.Geteuid() == 0 {
		return fmt.Errorf("refusing to run as root: run as the suite's own user (see deploy/install.sh)")
	}
	// Claude is always on: its pay-per-use refusal comes before the config is read, as it always did.
	if err := provider.CheckPaidUse([]provider.Provider{provider.NewClaude(nil)}, os.Getenv); err != nil {
		return err
	}
	cfg, err := config.Load(*cfgPath)
	if err != nil {
		return err
	}
	prov, err := startProviders(cfg)
	if err != nil {
		return err
	}
	roles, err := factory.LoadRoles(*rolesDir)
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
	appTok, botTok := os.Getenv("SLACK_APP_TOKEN"), os.Getenv("SLACK_BOT_TOKEN")
	if !strings.HasPrefix(appTok, "xapp-") || !strings.HasPrefix(botTok, "xoxb-") {
		return fmt.Errorf("SLACK_APP_TOKEN (xapp-…) and SLACK_BOT_TOKEN (xoxb-…) must be set")
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	bot := slackbot.New(appTok, botTok)
	if _, err := bot.Auth(ctx); err != nil {
		return fmt.Errorf("slack auth: %w", err)
	}
	rl, err := runlog.Open(cfg.DataDir, cfg.Suite)
	if err != nil {
		return err
	}
	defer rl.Close()
	co := factory.New(ctx, cfg, bot, rl, prov, roles, rules)
	err = co.RewriteChecks(ctx, os.Stdout, factory.RewriteOpts{Confirm: *confirm})
	if ctx.Err() != nil {
		fmt.Println("Stopped. Run it again to carry on; nothing finished is repeated.")
		return nil
	}
	return err
}
