package factory

import (
	"context"
	"fmt"
	"log"
	"strings"

	"github.com/Phil-Win/software-factory/internal/config"
)

// Revising a request when some of its PRs have merged: the merged repos are set to the latest base
// and left alone, and only the PRs still open are changed, checked and pushed.

// markMerged records which of r's repos have a merged PR. Only the job loop calls it.
func (c *Coordinator) markMerged(r *Request, urls []string) {
	r.merged = map[string]bool{}
	for _, repo := range r.App.Repos {
		for _, u := range urls {
			if strings.Contains(u, "github.com/"+repo.Upstream+"/pull/") {
				r.merged[repo.Name] = true
			}
		}
	}
}

func (r *Request) mergedRepos() []config.Repo {
	var out []config.Repo
	for _, repo := range r.App.Repos {
		if r.merged[repo.Name] {
			out = append(out, repo)
		}
	}
	return out
}

func repoNames(repos []config.Repo) string {
	var l []string
	for _, repo := range repos {
		l = append(l, repo.Name)
	}
	return strings.Join(l, ", ")
}

// settleMerged puts each merged repo's worktree on the latest upstream/<base>, off the request's
// branch, so nothing there counts as this request's work any more. The branch keeps its commits, and
// edits found in a worktree go to the clone's git stash. aside names the repos that had any.
func (c *Coordinator) settleMerged(ctx context.Context, r *Request) (aside []string, err error) {
	for _, repo := range r.mergedRepos() {
		dir := c.repoDir(r, repo)
		if rebaseInProgress(ctx, dir) {
			if _, err := git(ctx, dir, "rebase", "--abort"); err != nil {
				return aside, err
			}
		}
		s, err := git(ctx, dir, "status", "--porcelain")
		if err != nil {
			return aside, err
		}
		if s != "" {
			if _, err := git(ctx, dir, "stash", "push", "-q", "-u", "-m", "factory: "+r.Key()+" edits after its PR merged"); err != nil {
				return aside, err
			}
			log.Printf("%s: stashed edits in %s, whose PR has merged", r.Key(), repo.Name)
			aside = append(aside, repo.Name)
		}
		if _, err := git(ctx, dir, "fetch", "-q", "upstream"); err != nil {
			return aside, err
		}
		if _, err := git(ctx, dir, "checkout", "-q", "--detach", "upstream/"+repo.BaseBranch()); err != nil {
			return aside, err
		}
	}
	return aside, nil
}

// keepMergedOut runs settleMerged and tells the thread about edits it left out. ok is false when it
// failed and the request blocked (err is the step's error).
func (c *Coordinator) keepMergedOut(ctx context.Context, r *Request) (ok bool, err error) {
	if len(r.merged) == 0 {
		return true, nil
	}
	aside, err := c.settleMerged(ctx, r)
	if len(aside) > 0 {
		c.say(ctx, r, "", fmt.Sprintf("I left out edits to %s: the PR there has already merged, so it can't take them. "+
			"Mention me in a new message if you want them.", strings.Join(aside, ", ")))
	}
	if err != nil {
		return false, c.blocked(ctx, r, RoleEngineer, fmt.Sprintf("I couldn't bring the merged repos up to date: %v. Reply `retry` once that's sorted.", err))
	}
	return true, nil
}

// mergedNote tells the engineer which repos to leave alone; "" when none has merged.
func mergedNote(r *Request) string {
	repos := r.mergedRepos()
	if len(repos) == 0 {
		return ""
	}
	return fmt.Sprintf("\n\nThis request's PR has already merged in: %s. Those folders are at the latest base now, for reading "+
		"only: don't change them. Change only the other repos. If the work needs a change in a merged one, say so in your summary.",
		repoNames(repos))
}

// mergedCheckNote is mergedNote for the business analyst's final check.
func mergedCheckNote(r *Request) string {
	repos := r.mergedRepos()
	if len(repos) == 0 {
		return ""
	}
	return fmt.Sprintf("\n\nThis request's PR has already merged in: %s. That part is on the base now, so its .diff is empty: "+
		"read the files in its folder instead, and don't fail the change because the diff is empty.", repoNames(repos))
}

// mergedMeanwhile names the repos whose PR merged while the current step ran, and records them, so
// ship doesn't push to a branch that has merged.
func (c *Coordinator) mergedMeanwhile(ctx context.Context, r *Request) []config.Repo {
	if len(r.PRs) == 0 {
		return nil
	}
	before := r.merged
	c.markMerged(r, c.prStatuses(ctx, r).merged)
	var late []config.Repo
	for _, repo := range r.mergedRepos() {
		if !before[repo.Name] {
			late = append(late, repo)
		}
	}
	for name := range before { // a failed gh call reads as open: once merged, always merged
		r.merged[name] = true
	}
	return late
}
