package factory

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/Phil-Win/software-factory/internal/config"
)

// WorkDir is a request's folder: one git worktree per app repo, side by side.
func (c *Coordinator) WorkDir(r *Request) string { return WorkDir(c.cfg.DataDir, r.App.Key, r.Issue) }

// WorkDir is where a request's worktrees and state files live.
func WorkDir(dataDir, app string, issue int) string {
	return filepath.Join(dataDir, "work", fmt.Sprintf("%s-%d", app, issue))
}

// ApprovedAt reads when a request's requirements were approved, if they were.
func ApprovedAt(dataDir, app string, issue int) (time.Time, bool) {
	b, err := os.ReadFile(filepath.Join(WorkDir(dataDir, app, issue), "approved"))
	if err != nil {
		return time.Time{}, false
	}
	t, err := time.Parse(time.RFC3339, strings.TrimSpace(string(b)))
	return t, err == nil
}

func (c *Coordinator) repoDir(r *Request, repo config.Repo) string {
	return filepath.Join(c.WorkDir(r), repo.Name)
}

func git(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	s := strings.TrimSpace(out.String())
	if err != nil {
		return s, fmt.Errorf("git %s (in %s): %v: %s", strings.Join(args, " "), dir, err, s)
	}
	return s, nil
}

// prepare creates the request's worktrees, detached at the latest upstream/<base> of each repo.
func (c *Coordinator) prepare(ctx context.Context, r *Request) error {
	if err := os.MkdirAll(c.WorkDir(r), 0o755); err != nil {
		return err
	}
	for _, repo := range r.App.Repos {
		clone := filepath.Join(c.cfg.ReposDir, repo.Name)
		dst := c.repoDir(r, repo)
		if _, err := os.Stat(dst); err == nil {
			continue
		}
		if _, err := git(ctx, clone, "fetch", "-q", "upstream"); err != nil {
			return err
		}
		if _, err := git(ctx, clone, "worktree", "add", "-q", "--detach", dst, "upstream/"+repo.BaseBranch()); err != nil {
			return err
		}
	}
	return nil
}

// startBranch moves every worktree to the latest upstream/<base> of its repo on the request's branch.
func (c *Coordinator) startBranch(ctx context.Context, r *Request) error {
	for _, repo := range r.App.Repos {
		dir := c.repoDir(r, repo)
		if _, err := git(ctx, dir, "fetch", "-q", "upstream"); err != nil {
			return err
		}
		if _, err := git(ctx, dir, "checkout", "-q", "-B", r.Branch(), "upstream/"+repo.BaseBranch()); err != nil {
			return err
		}
	}
	return nil
}

// changed reports whether a repo has commits or edits beyond upstream/<base>.
func changed(ctx context.Context, dir, base string) bool {
	if s, _ := git(ctx, dir, "status", "--porcelain"); s != "" {
		return true
	}
	n, _ := git(ctx, dir, "rev-list", "--count", "upstream/"+base+"..HEAD")
	k, _ := strconv.Atoi(n)
	return k > 0
}

// commitAll commits any remaining edits.
func commitAll(ctx context.Context, dir, msg string) error {
	if _, err := git(ctx, dir, "add", "-A"); err != nil {
		return err
	}
	if _, err := git(ctx, dir, "diff", "--cached", "--quiet"); err == nil {
		return nil // nothing staged
	}
	_, err := git(ctx, dir, "commit", "-q", "-m", msg)
	return err
}

// runShell runs a check command in dir and returns pass/fail and the tail of its output.
func runShell(ctx context.Context, dir, command string, timeout time.Duration) (bool, string) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "bash", "-lc", command)
	cmd.Dir = dir
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	return err == nil, tail(out.String(), 3000)
}

func tail(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) <= n {
		return s
	}
	return "…" + s[len(s)-n:]
}
