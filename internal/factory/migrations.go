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
			if repo.Migrations == nil || !strings.Contains(url, "github.com/"+repo.Upstream+"/pull/") {
				continue
			}
			files, err := gh.AddedFiles(ctx, url)
			if err != nil {
				log.Printf("%s: listing %s's files: %v", r.Key(), url, err)
				continue
			}
			dir := strings.Trim(repo.Migrations.Dir, "/ ") + "/"
			for _, f := range files {
				if !strings.HasPrefix(f, dir) || strings.Contains(strings.TrimPrefix(f, dir), "/") || !strings.HasSuffix(f, ".sql") {
					continue
				}
				m := migration{Repo: repo, PR: url, File: f, Number: leadingDigits.FindString(path.Base(f))}
				if b, err := os.ReadFile(filepath.Join(c.repoDir(r, repo), filepath.FromSlash(f))); err == nil {
					m.SQL = upSQL(string(b))
				}
				out = append(out, m)
			}
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].File < out[j].File })
	return out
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

// migrationNote is the thread message for one migration: the commands to run it, and a line to
// hand it to Claude instead.
func migrationNote(m migration) string {
	cfg := m.Repo.Migrations
	label := "migration " + m.Number
	if m.Number == "" {
		label = "migration " + path.Base(m.File)
	}
	target := cfg.Target
	if target == "" {
		target = "the database"
	}
	var b strings.Builder
	fmt.Fprintf(&b, ":card_file_box: *Apply %s* to finish this request: <%s|the %s PR> added `%s`. It isn't applied yet; the "+
		"code that needs it may wait for it.\n", label, m.PR, m.Repo.Name, m.File)
	run := ""
	switch {
	case m.SQL == "":
		// Couldn't read it: Claude can.
	case cfg.Apply != "":
		run = strings.NewReplacer("{number}", m.Number, "{file}", m.File, "{sql}", m.SQL).Replace(cfg.Apply)
	default:
		run = m.SQL
	}
	if run != "" && len(run) <= maxMigrationPost {
		if cfg.Apply != "" {
			b.WriteString("\n*Run it yourself:*\n```" + strings.TrimSpace(run) + "```\n")
		} else {
			fmt.Fprintf(&b, "\n*The SQL* (apply it to %s):\n```%s```\n", target, run)
		}
	} else if run != "" {
		fmt.Fprintf(&b, "\nThe SQL is too long to post here: it's the Up section of `%s`.\n", m.File)
	}
	fmt.Fprintf(&b, "\n*Or hand it to Claude:*\n```Apply %s (%s in %s, merged in %s) to %s and check it went in.```",
		label, m.File, m.Repo.Upstream, m.PR, target)
	return b.String()
}
