package factory

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/Phil-Win/software-factory/internal/gh"
)

// A finished request's work folder keeps its worktrees, branches and state files, but its installed
// dependencies (node_modules, .venv) are dead weight that can be rebuilt. Once a request is done they
// are removed (cleanFinished), the engine sweeps old folders once at start (sweepWork), and a request
// that runs again reinstalls what was removed before its next step (restoreDeps).

// depDirNames are the directory names cleanup removes, at any depth inside a repo worktree.
var depDirNames = map[string]bool{"node_modules": true, ".venv": true}

// depsRemovedFile, in a work folder, lists the dependency directories cleanup removed (one path per
// line, relative to the work folder), so a later step knows what to reinstall.
const depsRemovedFile = "deps-removed"

// cleanResult is what one cleanup removed: directories relative to the work folder, the bytes freed
// (apparent size of the directories removed completely) and the removals that failed.
type cleanResult struct {
	Removed []string
	Bytes   int64
	Errs    []error
}

// cleanDeps removes the node_modules and .venv directories inside each git worktree directly under
// workDir. Only real directories go: symlinks are never followed, and a symlink with one of those
// names is kept. .git is never entered. A failed removal is recorded and the rest go on.
func cleanDeps(workDir string) cleanResult {
	var res cleanResult
	entries, err := os.ReadDir(workDir)
	if err != nil {
		return res
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		root := filepath.Join(workDir, e.Name())
		if _, err := os.Lstat(filepath.Join(root, ".git")); err != nil {
			continue // not a worktree (review/, attachments, ...)
		}
		filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				if d != nil && d.IsDir() && p != root {
					return fs.SkipDir
				}
				return nil
			}
			if !d.IsDir() || p == root {
				return nil
			}
			if d.Name() == ".git" {
				return fs.SkipDir
			}
			if !depDirNames[d.Name()] {
				return nil
			}
			rel, _ := filepath.Rel(workDir, p)
			size := dirSize(p)
			if err := addRemoved(workDir, rel); err != nil {
				res.Errs = append(res.Errs, fmt.Errorf("%s: recording it: %w", rel, err))
				return fs.SkipDir // never remove what couldn't be recorded for the reinstall
			}
			if err := os.RemoveAll(p); err != nil {
				res.Errs = append(res.Errs, fmt.Errorf("%s: %w", rel, err))
				return fs.SkipDir
			}
			res.Removed = append(res.Removed, rel)
			res.Bytes += size
			return fs.SkipDir
		})
	}
	return res
}

// dirSize is the apparent size of the regular files and links under dir (links not followed).
func dirSize(dir string) int64 {
	var n int64
	filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if fi, err := d.Info(); err == nil {
			n += fi.Size()
		}
		return nil
	})
	return n
}

// readRemoved reads the work folder's deps-removed list (nil when there's none).
func readRemoved(workDir string) []string {
	b, err := os.ReadFile(filepath.Join(workDir, depsRemovedFile))
	if err != nil {
		return nil
	}
	var out []string
	for _, l := range strings.Split(string(b), "\n") {
		if l = strings.TrimSpace(l); l != "" {
			out = append(out, l)
		}
	}
	return out
}

// writeRemoved replaces the deps-removed list; an empty list deletes the file.
func writeRemoved(workDir string, lines []string) error {
	p := filepath.Join(workDir, depsRemovedFile)
	if len(lines) == 0 {
		if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	}
	return os.WriteFile(p, []byte(strings.Join(lines, "\n")+"\n"), 0o644)
}

// addRemoved adds rel to the deps-removed list, once.
func addRemoved(workDir, rel string) error {
	rel = filepath.ToSlash(rel)
	lines := readRemoved(workDir)
	for _, l := range lines {
		if l == rel {
			return nil
		}
	}
	return writeRemoved(workDir, append(lines, rel))
}

// installCommand is the command, run in parent, that rebuilds the dependency directory name from
// the lockfile there; "" when nothing there can rebuild it. The first match wins.
func installCommand(parent, name string) string {
	has := func(f string) bool {
		fi, err := os.Stat(filepath.Join(parent, f))
		return err == nil && !fi.IsDir()
	}
	switch name {
	case "node_modules":
		switch {
		case has("package-lock.json"), has("npm-shrinkwrap.json"):
			return "npm ci --no-audit --no-fund"
		case has("pnpm-lock.yaml"):
			return "pnpm install --frozen-lockfile"
		case has("yarn.lock"):
			return "yarn install --frozen-lockfile"
		case has("package.json"):
			return "npm install --no-audit --no-fund"
		}
	case ".venv":
		switch {
		case has("uv.lock"):
			return "uv sync --frozen"
		case has("requirements.txt"):
			return "python3 -m venv .venv && .venv/bin/pip install -q -r requirements.txt"
		case has("pyproject.toml"):
			return "python3 -m venv .venv && .venv/bin/pip install -q -e ."
		}
	}
	return ""
}

// cleanLog logs one cleanup: a line naming the request and what was freed (only when something was
// removed), and a line per failure.
func (c *Coordinator) cleanLog(key, app string, res cleanResult) {
	if len(res.Removed) > 0 {
		log.Printf("%s (%s): removed %s (%s, %d bytes freed)", key, app, strings.Join(res.Removed, ", "), humanBytes(res.Bytes), res.Bytes)
	}
	for _, err := range res.Errs {
		log.Printf("%s: couldn't remove %v", key, err)
	}
}

// humanBytes shows a byte count in B, KB, MB or GB.
func humanBytes(n int64) string {
	const k = 1024
	switch {
	case n >= k*k*k:
		return fmt.Sprintf("%.1f GB", float64(n)/(k*k*k))
	case n >= k*k:
		return fmt.Sprintf("%.1f MB", float64(n)/(k*k))
	case n >= k:
		return fmt.Sprintf("%.1f KB", float64(n)/k)
	}
	return fmt.Sprintf("%d B", n)
}

// startCleaning claims dir for one cleanup, and registers it with the background work Run waits
// for. It's false when r isn't done, a step for it is running, dir is already being cleaned or the
// coordinator is stopping. check runs under c.mu (nil: no request to check).
func (c *Coordinator) startCleaning(dir string, check func() bool) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.stopping || c.cleaning[dir] || (check != nil && !check()) {
		return false
	}
	c.cleaning[dir] = true
	c.bg.Add(1)
	return true
}

func (c *Coordinator) doneCleaning(dir string) {
	c.mu.Lock()
	delete(c.cleaning, dir)
	c.mu.Unlock()
	c.bg.Done()
}

// cleanFinished removes a done request's dependency directories in the background. Nothing happens
// unless r is done and no step for it is running: done is final, so no step uses the folder again.
// A request closed during a step is cleaned when that step ends (do).
func (c *Coordinator) cleanFinished(r *Request) {
	if r == nil || r.App == nil || r.Issue == 0 {
		return
	}
	dir := c.WorkDir(r)
	if !c.startCleaning(dir, func() bool { return r.Stage == "done" && !r.running }) {
		return
	}
	go func() {
		defer c.doneCleaning(dir)
		c.cleanLog(r.Key(), r.App.Key, cleanDeps(dir))
	}()
}

// restoreDeps reinstalls, before a step, the dependency directories a cleanup removed from r's
// folder. Without a deps-removed list (never cleaned) it does nothing. A directory that's back is
// skipped; a failed install keeps its line for the next step and is reported, never fatal.
func (c *Coordinator) restoreDeps(ctx context.Context, r *Request) {
	work := c.WorkDir(r)
	lines := readRemoved(work)
	if len(lines) == 0 {
		return
	}
	var left []string
	for _, rel := range lines {
		if !filepath.IsLocal(rel) || !depDirNames[filepath.Base(rel)] {
			log.Printf("%s: ignoring %q in %s", r.Key(), rel, depsRemovedFile)
			continue
		}
		p := filepath.Join(work, filepath.FromSlash(rel))
		if _, err := os.Lstat(p); err == nil {
			continue // back already
		}
		parent := filepath.Dir(p)
		cmd := installCommand(parent, filepath.Base(p))
		if cmd == "" {
			log.Printf("%s: nothing in %s rebuilds %s; dropping it", r.Key(), filepath.Dir(rel), filepath.Base(rel))
			continue
		}
		log.Printf("%s: reinstalling %s (%s)", r.Key(), rel, cmd)
		if ok, out := runInstall(ctx, parent, cmd, 15*time.Minute); !ok {
			left = append(left, rel)
			log.Printf("%s: reinstalling %s failed: %s", r.Key(), rel, out)
			c.slack.Errorf(ctx, c.cfg.LogChannel.ID, "%s: reinstalling %s (`%s`) failed: %s", r.Key(), rel, cmd, tail(out, 500))
		}
	}
	if err := writeRemoved(work, left); err != nil {
		log.Printf("%s: updating %s: %v", r.Key(), depsRemovedFile, err)
	}
}

// runInstall runs an install command in dir like a check (a login shell, so the user's tools are
// found), with the engine's own PATH first, as the checks' tools resolve for the engine.
func runInstall(ctx context.Context, dir, command string, timeout time.Duration) (bool, string) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "bash", "-lc", `PATH="$FACTORY_ENGINE_PATH:$PATH"; `+command)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "FACTORY_ENGINE_PATH="+os.Getenv("PATH"))
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	return err == nil, tail(out.String(), 3000)
}

// parseWorkFolder reads a work folder name, <app>-<issue>, split at the last dash.
func parseWorkFolder(name string) (app string, issue int, ok bool) {
	i := strings.LastIndex(name, "-")
	if i <= 0 || i == len(name)-1 {
		return "", 0, false
	}
	num := name[i+1:]
	for _, ch := range num {
		if ch < '0' || ch > '9' {
			return "", 0, false
		}
	}
	n, err := strconv.Atoi(num)
	if err != nil || n <= 0 {
		return "", 0, false
	}
	return name[:i], n, true
}

// sweepTotals is what one startup sweep did.
type sweepTotals struct {
	Requests, Dirs                int
	Bytes                         int64
	Unknown, Unreadable, OpenOnes int
}

// sweepWork cleans, once at start, every work folder whose issue GitHub confirms is closed,
// including requests from before cleanup existed and ones no longer in memory. A folder it can't map
// to a configured app, or whose issue it can't read, is left for the next start; so is one whose
// request is in memory and not done (the in-memory close cleans it). It ends with one total line.
func (c *Coordinator) sweepWork(ctx context.Context) sweepTotals {
	defer close(c.sweepDone)
	var tot sweepTotals
	entries, err := os.ReadDir(filepath.Join(c.cfg.DataDir, "work"))
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			log.Printf("sweeping work folders: %v", err)
		}
		return tot
	}
	apps := map[string]int{}
	for i := range c.cfg.Apps {
		apps[c.cfg.Apps[i].Key] = i
	}
	openByRepo := map[string]map[int]bool{} // nil value: the listing failed
	for _, e := range entries {
		if ctx.Err() != nil {
			return tot
		}
		if !e.IsDir() {
			continue
		}
		key, n, ok := parseWorkFolder(e.Name())
		i, known := apps[key]
		if !ok || !known {
			log.Printf("sweeping work folders: skipping %s (no configured app)", e.Name())
			tot.Unknown++
			continue
		}
		app := &c.cfg.Apps[i]
		open, listed := openByRepo[app.IssueRepo]
		if !listed {
			if nums, err := gh.OpenIssueNumbers(ctx, app.IssueRepo); err != nil {
				log.Printf("sweeping work folders: listing open issues in %s: %v", app.IssueRepo, err)
			} else {
				open = map[int]bool{}
				for _, m := range nums {
					open[m] = true
				}
			}
			openByRepo[app.IssueRepo] = open
		}
		ref := fmt.Sprintf("%s#%d", app.IssueRepo, n)
		if open == nil {
			tot.Unreadable++
			continue
		}
		if open[n] {
			tot.OpenOnes++
			continue
		}
		is, err := gh.GetIssue(ctx, app.IssueRepo, n)
		if err != nil {
			log.Printf("sweeping work folders: reading %s: %v", ref, err)
			tot.Unreadable++
			continue
		}
		if !strings.EqualFold(is.State, "CLOSED") {
			tot.OpenOnes++
			continue
		}
		dir := filepath.Join(c.cfg.DataDir, "work", e.Name())
		if !c.startCleaning(dir, func() bool { return c.sweepable(app.IssueRepo, n) }) {
			continue
		}
		res := cleanDeps(dir)
		c.doneCleaning(dir)
		c.cleanLog(ref, app.Key, res)
		if len(res.Removed) > 0 {
			tot.Requests++
			tot.Dirs += len(res.Removed)
			tot.Bytes += res.Bytes
		}
	}
	log.Printf("work sweep: cleaned %d request(s), %d director%s, %s freed (%d bytes; skipped: %d unknown, %d unreadable, %d open)",
		tot.Requests, tot.Dirs, map[bool]string{true: "y", false: "ies"}[tot.Dirs == 1], humanBytes(tot.Bytes), tot.Bytes,
		tot.Unknown, tot.Unreadable, tot.OpenOnes)
	return tot
}

// sweepable reports whether the sweep may clean issue n of repo: the request isn't in memory, or it
// is done with no step running. Callers hold c.mu.
func (c *Coordinator) sweepable(repo string, n int) bool {
	for _, r := range c.reqs {
		if r.App != nil && r.App.IssueRepo == repo && r.Issue == n {
			return r.Stage == "done" && !r.running
		}
	}
	return true
}
