package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"time"

	"github.com/Phil-Win/software-factory/internal/config"
	"github.com/Phil-Win/software-factory/internal/factory"
	"github.com/Phil-Win/software-factory/internal/gh"
	"github.com/Phil-Win/software-factory/internal/ledger"
	"github.com/Phil-Win/software-factory/internal/runlog"
)

const exportUsage = `factory export -config <suite.yaml> -out <dir> [-titles=false] [-backfill]

Writes <dir>/ledger.json and <dir>/DELIVERED.md from the run log: what each request delivered
and what it spent. Safe to run while the factory is running.`

func runExport(args []string) error {
	fs := flag.NewFlagSet("export", flag.ExitOnError)
	fs.Usage = func() { fmt.Fprintln(fs.Output(), exportUsage); fs.PrintDefaults() }
	cfgPath := fs.String("config", "", "suite config")
	out := fs.String("out", "", "folder to write ledger.json and DELIVERED.md to")
	titles := fs.Bool("titles", true, "include request titles and links (turn off for a public sink)")
	backfill := fs.Bool("backfill", false, "first add ledger rows for requests from before the ledger, from GitHub (needs gh)")
	_ = fs.Parse(args)
	if *cfgPath == "" || *out == "" {
		fs.Usage()
		return fmt.Errorf("-config and -out are required")
	}
	if os.Geteuid() == 0 {
		return fmt.Errorf("refusing to run as root: run as the suite's own user")
	}
	cfg, err := config.Load(*cfgPath)
	if err != nil {
		return err
	}
	rl, err := runlog.Open(cfg.DataDir, cfg.Suite)
	if err != nil {
		return err
	}
	defer rl.Close()
	if *backfill {
		if err := backfillRequests(context.Background(), cfg.DataDir, rl); err != nil {
			return err
		}
	}
	l, err := ledger.Build(rl.DB(), cfg.Suite, version, time.Now(), ledger.Options{Titles: *titles})
	if err != nil {
		return err
	}
	js, err := json.MarshalIndent(l, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(*out, 0o755); err != nil {
		return err
	}
	if err := writeFile(filepath.Join(*out, "ledger.json"), append(js, '\n')); err != nil {
		return err
	}
	if err := writeFile(filepath.Join(*out, "DELIVERED.md"), []byte(ledger.Markdown(l))); err != nil {
		return err
	}
	log.Printf("export: %d requests, %d months, %d days → %s", len(l.Requests), len(l.Months), len(l.Days), *out)
	return nil
}

// backfillRequests adds ledger rows for requests that only have runs, using the GitHub issue
// (title, created, state), the PRs' merge times and the approval file in the work folder.
func backfillRequests(ctx context.Context, dataDir string, rl *runlog.Log) error {
	missing, err := rl.Untracked()
	if err != nil {
		return err
	}
	for _, u := range missing {
		is, err := gh.GetIssue(ctx, u.IssueRepo, u.Issue)
		if err != nil {
			return fmt.Errorf("backfill %s#%d: %w", u.IssueRepo, u.Issue, err)
		}
		if err := rl.AddRequest(u.App, u.IssueRepo, u.Issue, is.URL, is.Title, is.CreatedAt); err != nil {
			return err
		}
		if t, ok := factory.ApprovedAt(dataDir, u.App, u.Issue); ok {
			_ = rl.Approved(u.IssueRepo, u.Issue, t)
		}
		prs := rl.PRs(u.IssueRepo, u.Issue)
		merged, last := 0, time.Time{}
		for _, p := range prs {
			st, at, err := gh.PRInfo(ctx, p)
			if err != nil {
				return fmt.Errorf("backfill %s: %w", p, err)
			}
			if st == "MERGED" {
				merged++
				if at.After(last) {
					last = at
				}
			}
		}
		state := "open"
		if len(prs) > 0 && merged == len(prs) && !last.IsZero() {
			if err := rl.Merged(u.IssueRepo, u.Issue, last); err != nil {
				return err
			}
			state = "merged " + last.UTC().Format(time.RFC3339)
		}
		log.Printf("backfill %s#%d: %q, %s", u.IssueRepo, u.Issue, is.Title, state)
	}
	return nil
}

// writeFile replaces path atomically, so a reader never sees half a file.
func writeFile(path string, b []byte) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
