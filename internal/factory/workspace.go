package factory

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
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

// addMissing adds the worktree of any repo the request doesn't have yet, on the request's branch. The
// analyst's first step makes them all (prepare), but a repo can join the app's config after that. A
// branch that already exists is checked out as it is, never reset. Worktrees already there aren't touched.
func (c *Coordinator) addMissing(ctx context.Context, r *Request) error {
	var missing []config.Repo
	for _, repo := range r.App.Repos {
		if _, err := os.Stat(c.repoDir(r, repo)); os.IsNotExist(err) {
			missing = append(missing, repo)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	if err := c.prepare(ctx, r); err != nil {
		return err
	}
	for _, repo := range missing {
		dir := c.repoDir(r, repo)
		args := []string{"checkout", "-q", "-b", r.Branch()}
		if _, err := git(ctx, dir, "rev-parse", "-q", "--verify", "refs/heads/"+r.Branch()); err == nil {
			args = []string{"checkout", "-q", r.Branch()}
		}
		if _, err := git(ctx, dir, args...); err != nil {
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
// ReviewDir is the folder, inside a request's working directory, where the coordinator writes what the
// business analyst reviews: each repo's diff and recent history. The analyst reads these files instead of
// running git (its Bash allowlist can't run git in a repo folder).
const ReviewDir = "review"

// worktreeDiff is the repo's change against upstream/<base>, new (untracked) files included, as a
// --stat summary and a full patch. It stages into a temporary index, so the worktree's own index is
// never touched.
func worktreeDiff(ctx context.Context, dir, base string) (stat, patch string, err error) {
	f, err := os.CreateTemp("", "factory-index-*")
	if err != nil {
		return "", "", err
	}
	idx := f.Name()
	f.Close()
	os.Remove(idx) // git read-tree writes a fresh index here
	defer os.Remove(idx)
	run := func(args ...string) (string, error) {
		cmd := exec.CommandContext(ctx, "git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_INDEX_FILE="+idx)
		var out, errb bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &errb
		if err := cmd.Run(); err != nil {
			return "", fmt.Errorf("git %s (in %s): %v: %s", strings.Join(args, " "), dir, err, strings.TrimSpace(errb.String()))
		}
		return out.String(), nil
	}
	if _, err = run("read-tree", "HEAD"); err != nil {
		return "", "", err
	}
	if _, err = run("add", "-A"); err != nil {
		return "", "", err
	}
	if stat, err = run("diff", "--cached", "--stat=200", "upstream/"+base); err != nil {
		return "", "", err
	}
	patch, err = run("diff", "--cached", "upstream/"+base)
	return stat, patch, err
}

// recentHistory is the base branch's last 60 days: one line per commit and the files it touched.
func recentHistory(ctx context.Context, dir, base string) (string, error) {
	return git(ctx, dir, "log", "upstream/"+base, "--since=60.days", "--date=short", "--format=%h %ad %s", "--name-only")
}

// writeReview writes, for each repo, review/<repo>.history and (withDiff) review/<repo>.stat and
// review/<repo>.diff into the request's working directory. Missing pieces are noted in the file, not fatal.
func (c *Coordinator) writeReview(ctx context.Context, r *Request, withDiff bool) error {
	dir := filepath.Join(c.WorkDir(r), ReviewDir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	write := func(name, body string) error { return os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644) }
	for _, repo := range r.App.Repos {
		rd := c.repoDir(r, repo)
		h, err := recentHistory(ctx, rd, repo.BaseBranch())
		if err != nil {
			h = "history unavailable: " + err.Error()
		}
		if err := write(repo.Name+".history", h+"\n"); err != nil {
			return err
		}
		if !withDiff {
			continue
		}
		stat, patch, err := worktreeDiff(ctx, rd, repo.BaseBranch())
		if err != nil {
			stat, patch = "diff unavailable: "+err.Error(), ""
		}
		if strings.TrimSpace(stat) == "" {
			stat = "no changes against upstream/" + repo.BaseBranch()
		}
		if err := write(repo.Name+".stat", stat); err != nil {
			return err
		}
		if err := write(repo.Name+".diff", patch); err != nil {
			return err
		}
	}
	return nil
}

func changed(ctx context.Context, dir, base string) bool {
	if s, _ := git(ctx, dir, "status", "--porcelain"); s != "" {
		return true
	}
	n, _ := git(ctx, dir, "rev-list", "--count", "upstream/"+base+"..HEAD")
	k, _ := strconv.Atoi(n)
	return k > 0
}

// syncBase moves a worktree's work onto the latest upstream/<base> when the base has moved
// since the work started, so a PR never carries (or re-proposes) what has merged meanwhile.
// Uncommitted edits ride along in a temporary commit and come back uncommitted. On a conflict
// the worktree is put back as it was and an error says so. moved reports whether it rebased.
func syncBase(ctx context.Context, dir, base string) (moved bool, err error) {
	if _, err := git(ctx, dir, "fetch", "-q", "upstream"); err != nil {
		return false, err
	}
	if _, err := git(ctx, dir, "merge-base", "--is-ancestor", "upstream/"+base, "HEAD"); err == nil {
		return false, nil
	}
	wip := false
	if s, _ := git(ctx, dir, "status", "--porcelain"); s != "" {
		if _, err := git(ctx, dir, "add", "-A"); err != nil {
			return false, err
		}
		if _, err := git(ctx, dir, "commit", "-q", "--no-verify", "-m", "factory: work in progress"); err != nil {
			return false, err
		}
		wip = true
	}
	unwip := func() {
		if wip {
			git(ctx, dir, "reset", "-q", "--soft", "HEAD~1")
			git(ctx, dir, "reset", "-q")
		}
	}
	if _, rerr := git(ctx, dir, "rebase", "-q", "upstream/"+base); rerr != nil {
		files, _ := git(ctx, dir, "diff", "--name-only", "--diff-filter=U")
		git(ctx, dir, "rebase", "--abort")
		unwip()
		return false, &baseConflict{Base: base, Files: strings.Fields(files)}
	}
	unwip()
	return true, nil
}

// baseConflict is syncBase's error when the work doesn't apply onto the moved base: Files are the
// ones git couldn't merge.
type baseConflict struct {
	Base  string
	Files []string
}

func (e *baseConflict) Error() string {
	return fmt.Sprintf("the work conflicts with upstream/%s in %s", e.Base, firstLines(strings.Join(e.Files, "\n"), 15))
}

// rebaseInProgress reports whether a rebase was left unfinished in dir.
func rebaseInProgress(ctx context.Context, dir string) bool {
	for _, d := range []string{"rebase-merge", "rebase-apply"} {
		p, err := git(ctx, dir, "rev-parse", "--git-path", d)
		if err != nil {
			continue
		}
		if !filepath.IsAbs(p) {
			p = filepath.Join(dir, p)
		}
		if _, err := os.Stat(p); err == nil {
			return true
		}
	}
	return false
}

var migrationNumber = regexp.MustCompile(`^(\d+)`)

// migrationClashes lists the migrations the work adds directly in migDir (committed, staged or
// untracked) whose leading number upstream/<base> already uses for another file, as
// "<new file> (upstream/<base> has <its file>)". Duplicates already on the base aren't the work's.
func migrationClashes(ctx context.Context, dir, base, migDir string) []string {
	migDir = strings.Trim(migDir, "/ ")
	if migDir == "" {
		return nil
	}
	have := map[string][]string{} // number -> base files
	list, _ := git(ctx, dir, "ls-tree", "--name-only", "upstream/"+base, migDir+"/")
	for _, f := range strings.Fields(list) {
		name := filepath.Base(f)
		if m := migrationNumber.FindString(name); m != "" {
			have[m] = append(have[m], name)
		}
	}
	added := map[string]bool{}
	for _, args := range [][]string{
		{"diff", "--name-only", "--diff-filter=A", "upstream/" + base + "...HEAD"},
		{"diff", "--cached", "--name-only", "--diff-filter=A", "HEAD"},
		{"ls-files", "--others", "--exclude-standard"},
	} {
		out, _ := git(ctx, dir, args...)
		for _, f := range strings.Fields(out) {
			if filepath.Dir(f) == migDir {
				added[f] = true
			}
		}
	}
	var out []string
	for f := range added {
		name := filepath.Base(f)
		m := migrationNumber.FindString(name)
		for _, b := range have[m] {
			if m != "" && b != name {
				out = append(out, fmt.Sprintf("%s (upstream/%s has %s)", f, base, b))
				break
			}
		}
	}
	sort.Strings(out)
	return out
}

// firstLines joins up to n lines of s with ", ", noting how many more there were.
func firstLines(s string, n int) string {
	l := strings.Fields(s)
	if len(l) > n {
		return strings.Join(l[:n], ", ") + fmt.Sprintf(" and %d more", len(l)-n)
	}
	return strings.Join(l, ", ")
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
