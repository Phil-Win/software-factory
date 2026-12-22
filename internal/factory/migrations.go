package factory

import (
	"context"
	"fmt"
	"log"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/Phil-Win/software-factory/internal/config"
	"github.com/Phil-Win/software-factory/internal/gh"
)

// A migration a merged PR added.
type migration struct {
	Repo   config.Repo
	PR     string // URL
	File   string // path in the repo
	Number string // the file name's leading digits
	SQL    string // its Up section; "" if it couldn't be read
}

var leadingDigits = regexp.MustCompile(`^\d+`)

// maxMigrationPost keeps one hand-off message under Slack's limit; longer SQL is left to Claude.
const maxMigrationPost = 3000

// mergedMigrations finds the migration files r's merged PRs added, in apply order.
func (c *Coordinator) mergedMigrations(ctx context.Context, r *Request) []migration {
	var out []migration
	for _, url := range r.PRs {
		for _, repo := range r.App.Repos {
			if !strings.Contains(url, "github.com/"+repo.Upstream+"/pull/") {
				continue
			}
			files, err := gh.AddedFiles(ctx, url)
			if err != nil {
				log.Printf("%s: listing %s's files: %v", r.Key(), url, err)
				continue
			}
			for _, m := range c.migrationsIn(r, repo, url, files) {
				if repo.Migrations == nil || !repo.Migrations.Auto {
					out = append(out, m)
				}
			}
		}
	}
	sortMigrations(out)
	return out
}

// branchMigrations finds the migration files the request's branch adds in repo (against its base),
// for the delivery message before the PR exists. pr is "" until it does.
func (c *Coordinator) branchMigrations(ctx context.Context, r *Request, repo config.Repo, pr string) []migration {
	out, err := git(ctx, c.repoDir(r, repo), "diff", "--name-only", "--diff-filter=A", "upstream/"+repo.BaseBranch()+"...HEAD")
	if err != nil {
		log.Printf("%s: listing %s's new files: %v", r.Key(), repo.Name, err)
		return nil
	}
	var files []string
	for _, l := range strings.Split(out, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			files = append(files, l)
		}
	}
	return c.migrationsIn(r, repo, pr, files)
}

// guessMigration matches a migration file in a repo with no migrations config: a file directly in a
// folder named migrations (or migrate), in any of the usual languages.
var guessMigration = regexp.MustCompile(`(^|/)(migrations?|migrate)/[^/]+\.(sql|py|go|js|ts|rb)$`)

// migrationsIn picks the migrations out of files a change added in repo. With a migrations config,
// those are the .sql files directly in its dir; without one, files that look like migrations
// (guessMigration), which get a hand-off line but no commands.
func (c *Coordinator) migrationsIn(r *Request, repo config.Repo, pr string, files []string) []migration {
	var out []migration
	for _, f := range files {
		if repo.Migrations != nil {
			dir := strings.Trim(repo.Migrations.Dir, "/ ") + "/"
			if !strings.HasPrefix(f, dir) || strings.Contains(strings.TrimPrefix(f, dir), "/") || !strings.HasSuffix(f, ".sql") {
				continue
			}
		} else if !guessMigration.MatchString(f) || strings.Contains(f, "/test") || strings.HasPrefix(f, "test") {
			continue
		}
		m := migration{Repo: repo, PR: pr, File: f, Number: leadingDigits.FindString(path.Base(f))}
		if strings.HasSuffix(f, ".sql") {
			if b, err := os.ReadFile(filepath.Join(c.repoDir(r, repo), filepath.FromSlash(f))); err == nil {
				m.SQL = upSQL(string(b))
			}
		}
		out = append(out, m)
	}
	return out
}

func sortMigrations(ms []migration) {
	sort.SliceStable(ms, func(i, j int) bool {
		if ms[i].Repo.Name != ms[j].Repo.Name {
			return ms[i].Repo.Name < ms[j].Repo.Name
		}
		return ms[i].File < ms[j].File
	})
}

// upSQL is a migration's Up section: for goose files, the lines between "-- +goose Up" and
// "-- +goose Down" without the goose annotations; any other file whole.
func upSQL(s string) string {
	if !strings.Contains(s, "+goose Up") {
		return strings.TrimSpace(s)
	}
	var lines []string
	in := false
	for _, l := range strings.Split(s, "\n") {
		switch {
		case strings.Contains(l, "+goose Up"):
			in = true
		case strings.Contains(l, "+goose Down"):
			in = false
		case in && !strings.Contains(l, "+goose "):
			lines = append(lines, strings.TrimRight(l, " \t\r"))
		}
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

// migrationNote is the thread message for one migration: the commands to run it, and a prompt to
// hand it to the homelab admin (Claude on agent1) instead. merged: the PR has merged (else it's
// part of the delivery, to apply once it merges).
func migrationNote(m migration, merged bool) string {
	var cfg config.Migrations
	if m.Repo.Migrations != nil {
		cfg = *m.Repo.Migrations
	}
	label := "migration " + m.Number
	if m.Number == "" {
		label = "migration " + path.Base(m.File)
	}
	target := cfg.Target
	if target == "" {
		target = "the " + m.Repo.Name + " database"
	}
	pr := "the " + m.Repo.Name + " PR"
	if m.PR != "" {
		pr = "<" + m.PR + "|" + pr + ">"
	}
	var b strings.Builder
	if merged {
		fmt.Fprintf(&b, ":card_file_box: *Apply %s* to finish this request: %s added `%s`. It isn't applied yet; the "+
			"code that needs it may wait for it.\n", label, pr, m.File)
	} else {
		fmt.Fprintf(&b, ":card_file_box: *%s to apply after you merge* %s: `%s`.\n", upperFirst(label), pr, m.File)
	}
	run := ""
	switch {
	case cfg.Apply != "" && m.SQL != "":
		run = strings.NewReplacer("{number}", m.Number, "{file}", m.File, "{sql}", m.SQL).Replace(cfg.Apply)
	case m.SQL != "":
		run = m.SQL
	}
	switch {
	case run != "" && len(run) > maxMigrationPost:
		fmt.Fprintf(&b, "\nThe SQL is too long to post here: it's the Up section of `%s`.\n", m.File)
	case cfg.Apply != "" && run != "":
		b.WriteString("\n*Run it yourself:*\n```" + strings.TrimSpace(run) + "```\n")
	case run != "":
		fmt.Fprintf(&b, "\n*The SQL* (no apply commands are configured for %s, so apply it to %s by hand):\n```%s```\n", m.Repo.Name, target, run)
	default:
		fmt.Fprintf(&b, "\nNo apply commands are configured for %s; the admin can work out how it's applied.\n", m.Repo.Name)
	}
	src := m.Repo.Upstream
	if m.PR != "" {
		src += ", " + m.PR
	}
	when := ""
	if !merged {
		when = "Once it's merged, a"
	} else {
		when = "A"
	}
	fmt.Fprintf(&b, "\n*Or hand it to the homelab admin* (Claude on agent1):\n```%spply %s (%s in %s) to %s and check it went in.```", when, label, m.File, src, target)
	return b.String()
}

func upperFirst(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// prMigration is one migration in a PR body (GitHub Markdown): the commands, then the admin hand-off.
func prMigration(m migration) string {
	if m.Repo.Migrations != nil && m.Repo.Migrations.Auto {
		return fmt.Sprintf("`%s`: applied automatically when %s restarts after the deploy. Nothing to run.", m.File, m.Repo.Name)
	}
	note := migrationNote(m, false)
	note = strings.TrimPrefix(note, ":card_file_box: ")
	// Slack mrkdwn → GitHub: *bold* → **bold**, <url|text> → [text](url).
	note = mdLink.ReplaceAllString(note, "[$2]($1)")
	note = slackBold.ReplaceAllString(note, "**$1**")
	return strings.ReplaceAll(note, "```", "\n```\n")
}

var (
	mdLink    = regexp.MustCompile(`<(https?://[^|>]+)\|([^>]+)>`)
	slackBold = regexp.MustCompile(`\*([^*\n]+)\*`)
)
