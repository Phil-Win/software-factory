package factory

// Acceptance tests for cleaning work folders after a request is done (R1-R7). Numbers refer to
// requirements.md of the change. Everything uses made-up apps, folders and files.

import (
	"bytes"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

// syncBuf is a log sink that is safe to write from the engine's goroutines.
type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// writeTree writes files (path -> content, relative to dir), creating parents.
func writeTree(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for rel, content := range files {
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func exists(p string) bool { _, err := os.Lstat(p); return err == nil }

func sorted(in []string) []string {
	out := append([]string{}, in...)
	for i := range out {
		out[i] = filepath.ToSlash(out[i])
	}
	sort.Strings(out)
	return out
}

// keptFiles are the files of a work folder that cleanup must never touch.
func keptFiles() map[string]string {
	return map[string]string{
		"requirements.md":                    "# req\n",
		"spec.md":                            "# spec\n",
		"tests.md":                           "# tests\n",
		"approved":                           "2026-12-25T10:00:00Z\n",
		"review/notes.md":                    "review notes\n",
		"app1/src/main.go":                   "package main\n",
		"app1/node_modules.txt":              "a file, not a directory\n",
		"app1/web/src/index.js":              "export {}\n",
		"app2/lib/code.py":                   "x = 1\n",
		"app2/.git/node_modules/keep.txt":    "inside .git\n",
		"app1/.git":                          "gitdir: /nowhere\n",
		"app1/docs/node_modules_notes.md":    "not a dep dir\n",
		"app1/web/package.json":              "{}\n",
		"app1/web/dist/bundle.js":            "build output stays\n",
		"app2/__pycache__/code.cpython.pyc":  "cache stays\n",
		"state-file-from-the-engine/note.md": "kept\n",
	}
}

// depFiles are the dependency directories of the same folder, and the bytes in them.
func depFiles() (map[string]string, int64) {
	f := map[string]string{
		"app1/node_modules/a/index.js":                strings.Repeat("a", 100),
		"app1/node_modules/a/node_modules/b/index.js": strings.Repeat("b", 50),
		"app1/web/node_modules/c/index.js":            strings.Repeat("c", 70),
		"app1/.venv/pyvenv.cfg":                       strings.Repeat("d", 30),
		"app2/node_modules/e/index.js":                strings.Repeat("e", 10),
		"app2/.venv/lib/site-packages/mod.py":         strings.Repeat("f", 200),
	}
	var n int64
	for _, v := range f {
		n += int64(len(v))
	}
	return f, n
}

// R1, R3, R5: only node_modules and .venv go, at any depth in each worktree; the rest stays byte
// for byte; the result names them and counts the bytes; deps-removed records them.
func TestCleanDepsRemovesOnlyDependencyDirs(t *testing.T) {
	work := t.TempDir()
	kept := keptFiles()
	writeTree(t, work, kept)
	deps, want := depFiles()
	writeTree(t, work, deps)

	res := cleanDeps(work)

	if len(res.Errs) != 0 {
		t.Fatalf("errors: %v", res.Errs)
	}
	wantDirs := []string{"app1/.venv", "app1/node_modules", "app1/web/node_modules", "app2/.venv", "app2/node_modules"}
	if got := sorted(res.Removed); strings.Join(got, ",") != strings.Join(wantDirs, ",") {
		t.Errorf("Removed = %v, want %v", got, wantDirs)
	}
	if res.Bytes != want {
		t.Errorf("Bytes = %d, want %d", res.Bytes, want)
	}
	for _, d := range wantDirs {
		if exists(filepath.Join(work, d)) {
			t.Errorf("%s still exists", d)
		}
	}
	for rel, content := range kept {
		b, err := os.ReadFile(filepath.Join(work, rel))
		if err != nil || string(b) != content {
			t.Errorf("%s changed or gone: %v %q", rel, err, b)
		}
	}
	// deps-removed lists what was removed (R4's record), one relative path per line.
	b, err := os.ReadFile(filepath.Join(work, "deps-removed"))
	if err != nil {
		t.Fatalf("deps-removed: %v", err)
	}
	lines := strings.Fields(string(b))
	if strings.Join(sorted(lines), ",") != strings.Join(wantDirs, ",") {
		t.Errorf("deps-removed = %v, want %v", lines, wantDirs)
	}
}

// R3: cleaning twice is harmless, and a folder with nothing to delete reports nothing.
func TestCleanDepsNothingToDelete(t *testing.T) {
	work := t.TempDir()
	writeTree(t, work, keptFiles())
	res := cleanDeps(work)
	if len(res.Removed) != 0 || res.Bytes != 0 || len(res.Errs) != 0 {
		t.Fatalf("result for a clean folder: %+v", res)
	}
	if exists(filepath.Join(work, "deps-removed")) {
		t.Error("deps-removed written although nothing was removed")
	}
	if res := cleanDeps(filepath.Join(work, "does-not-exist")); len(res.Removed) != 0 {
		t.Errorf("missing folder: %+v", res)
	}
}

// R3: a link inside node_modules is removed, never followed; the target outside survives. A
// symlink that is itself named node_modules is kept.
func TestCleanDepsNeverFollowsSymlinks(t *testing.T) {
	outside := t.TempDir()
	writeTree(t, outside, map[string]string{"precious/data.txt": "keep me\n", "top.txt": "keep me too\n"})
	work := t.TempDir()
	writeTree(t, work, map[string]string{"app1/.git": "gitdir: x\n", "app1/node_modules/real/index.js": "x"})
	if err := os.Symlink(filepath.Join(outside, "precious"), filepath.Join(work, "app1/node_modules/link-to-dir")); err != nil {
		t.Skip("symlinks unavailable:", err)
	}
	os.Symlink(filepath.Join(outside, "top.txt"), filepath.Join(work, "app1/node_modules/link-to-file"))
	// a symlinked node_modules in another worktree
	writeTree(t, work, map[string]string{"app2/.git": "gitdir: y\n"})
	os.Symlink(outside, filepath.Join(work, "app2/node_modules"))

	res := cleanDeps(work)

	if exists(filepath.Join(work, "app1/node_modules")) {
		t.Error("app1/node_modules still exists")
	}
	for _, p := range []string{"precious/data.txt", "top.txt"} {
		if b, err := os.ReadFile(filepath.Join(outside, p)); err != nil || len(b) == 0 {
			t.Errorf("outside %s damaged: %v", p, err)
		}
	}
	if fi, err := os.Lstat(filepath.Join(work, "app2/node_modules")); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Errorf("a symlink named node_modules should be kept: %v", err)
	}
	for _, r := range res.Removed {
		if strings.HasPrefix(filepath.ToSlash(r), "app2/") {
			t.Errorf("the symlinked node_modules was reported removed: %v", res.Removed)
		}
	}
}

// R5: a directory that can't be deleted is reported, the other directories are still removed and
// nothing panics.
func TestCleanDepsPermissionError(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	work := t.TempDir()
	writeTree(t, work, map[string]string{
		"app1/.git":                           "gitdir: x\n",
		"app1/locked/node_modules/a/index.js": "x",
		"app1/node_modules/b/index.js":        "y",
		"app1/.venv/pyvenv.cfg":               "z",
		"app2/.git":                           "gitdir: y\n",
		"app2/node_modules/c/index.js":        "w",
	})
	locked := filepath.Join(work, "app1/locked/node_modules/a")
	os.Chmod(locked, 0o555)
	t.Cleanup(func() { os.Chmod(locked, 0o755) })

	res := cleanDeps(work)

	if len(res.Errs) == 0 {
		t.Error("the undeletable directory was not reported")
	}
	for _, d := range []string{"app1/node_modules", "app1/.venv", "app2/node_modules"} {
		if exists(filepath.Join(work, d)) {
			t.Errorf("%s was not removed after the other failure", d)
		}
	}
	if !exists(filepath.Join(work, "app1/locked/node_modules/a/index.js")) {
		t.Error("the file in the locked directory is gone although it can't have been deleted")
	}
}

// R5: per-request log lines name the request and bytes; failures are logged; a request with
// nothing deleted isn't logged as cleaned.
func TestCleanLog(t *testing.T) {
	e := newFlow(t, nil, quietRun)
	var buf syncBuf
	captureLog(t, &buf)

	e.c.cleanLog("o/app1#4", "t", cleanResult{Removed: []string{"app1/node_modules", "app1/.venv"}, Bytes: 12345})
	got := buf.String()
	for _, want := range []string{"o/app1#4 (t): removed", "app1/node_modules", "app1/.venv", "12345 bytes freed"} {
		if !strings.Contains(got, want) {
			t.Errorf("log missing %q:\n%s", want, got)
		}
	}

	var buf2 syncBuf
	captureLog(t, &buf2)
	e.c.cleanLog("o/app1#5", "t", cleanResult{})
	if strings.Contains(buf2.String(), "o/app1#5") {
		t.Errorf("an empty cleanup was logged as cleaned:\n%s", buf2.String())
	}

	var buf3 syncBuf
	captureLog(t, &buf3)
	e.c.cleanLog("o/app1#6", "t", cleanResult{Errs: []error{os.ErrPermission}})
	if !strings.Contains(buf3.String(), "o/app1#6: couldn't remove") {
		t.Errorf("failure not logged:\n%s", buf3.String())
	}
}

// installCommand picks the reinstall from the lockfile in the parent folder (R4); first match wins.
func TestInstallCommand(t *testing.T) {
	cases := []struct {
		name  string
		files []string
		dep   string
		want  string
	}{
		{"npm lock", []string{"package-lock.json", "package.json"}, "node_modules", "npm ci --no-audit --no-fund"},
		{"npm shrinkwrap", []string{"npm-shrinkwrap.json"}, "node_modules", "npm ci --no-audit --no-fund"},
		{"npm lock beats yarn", []string{"package-lock.json", "yarn.lock"}, "node_modules", "npm ci --no-audit --no-fund"},
		{"pnpm", []string{"pnpm-lock.yaml", "package.json"}, "node_modules", "pnpm install --frozen-lockfile"},
		{"yarn", []string{"yarn.lock", "package.json"}, "node_modules", "yarn install --frozen-lockfile"},
		{"package.json only", []string{"package.json"}, "node_modules", "npm install --no-audit --no-fund"},
		{"uv", []string{"uv.lock", "pyproject.toml"}, ".venv", "uv sync --frozen"},
		{"uv beats requirements", []string{"uv.lock", "requirements.txt"}, ".venv", "uv sync --frozen"},
		{"requirements", []string{"requirements.txt"}, ".venv", "python3 -m venv .venv && .venv/bin/pip install -q -r requirements.txt"},
		{"requirements beats pyproject", []string{"requirements.txt", "pyproject.toml"}, ".venv", "python3 -m venv .venv && .venv/bin/pip install -q -r requirements.txt"},
		{"pyproject only", []string{"pyproject.toml"}, ".venv", "python3 -m venv .venv && .venv/bin/pip install -q -e ."},
		{"nothing for node", nil, "node_modules", ""},
		{"nothing for venv", []string{"README.md"}, ".venv", ""},
		{"python files don't rebuild node_modules", []string{"requirements.txt"}, "node_modules", ""},
		{"node files don't rebuild .venv", []string{"package-lock.json"}, ".venv", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			for _, f := range tc.files {
				os.WriteFile(filepath.Join(dir, f), []byte("x"), 0o644)
			}
			if got := installCommand(dir, tc.dep); got != tc.want {
				t.Errorf("installCommand = %q, want %q", got, tc.want)
			}
		})
	}
}

// R6: a work folder name is <app>-<issue>, split at the last dash.
func TestParseWorkFolder(t *testing.T) {
	cases := []struct {
		name  string
		app   string
		issue int
		ok    bool
	}{
		{"app1-7", "app1", 7, true},
		{"my-app-12", "my-app", 12, true},
		{"a-b-c-100", "a-b-c", 100, true},
		{"app1", "", 0, false},
		{"app1-", "", 0, false},
		{"app1-x", "", 0, false},
		{"app1-7x", "", 0, false},
		{"-5", "", 0, false},
		{"", "", 0, false},
	}
	for _, tc := range cases {
		app, issue, ok := parseWorkFolder(tc.name)
		if ok != tc.ok || (ok && (app != tc.app || issue != tc.issue)) {
			t.Errorf("parseWorkFolder(%q) = %q, %d, %v; want %q, %d, %v", tc.name, app, issue, ok, tc.app, tc.issue, tc.ok)
		}
	}
}

// R7: nothing is configured per suite: a Node-only app and one with a Python .venv are cleaned the
// same way by the same function.
func TestCleanDepsSameForEverySuite(t *testing.T) {
	for name, files := range map[string]map[string]string{
		"node-only": {"app1/.git": "x", "app1/node_modules/a/i.js": "1234", "app1/package-lock.json": "{}"},
		"python":    {"svc/.git": "x", "svc/.venv/pyvenv.cfg": "12", "svc/requirements.txt": "x", "svc/src/m.py": "y"},
	} {
		t.Run(name, func(t *testing.T) {
			work := t.TempDir()
			writeTree(t, work, files)
			res := cleanDeps(work)
			if len(res.Removed) != 1 || res.Bytes == 0 || len(res.Errs) != 0 {
				t.Fatalf("result: %+v", res)
			}
			for rel := range files {
				if strings.Contains(rel, "node_modules/") || strings.Contains(rel, ".venv/") {
					if exists(filepath.Join(work, rel)) {
						t.Errorf("%s survived", rel)
					}
				} else if !exists(filepath.Join(work, rel)) {
					t.Errorf("%s was deleted", rel)
				}
			}
		})
	}
}

// --- cleanFinished and restoreDeps need a coordinator ---

// depsFolder makes the work folder of request n with dependency directories and kept files.
func (e *flowEnv) depsFolder(app string, n int) string {
	e.t.Helper()
	work := WorkDir(e.cfg.DataDir, app, n)
	writeTree(e.t, work, map[string]string{
		"app1/.git": "gitdir: x\n", "app1/src/main.go": "package main\n", "app1/node_modules/a/index.js": strings.Repeat("a", 64),
		"app1/.venv/pyvenv.cfg": strings.Repeat("v", 16), "requirements.md": "# r\n", "spec.md": "# s\n", "approved": "x\n", "review/r.md": "r\n",
	})
	return work
}

func (e *flowEnv) depsPresent(work string) bool {
	return exists(filepath.Join(work, "app1/node_modules")) && exists(filepath.Join(work, "app1/.venv"))
}

func waitFor(t *testing.T, desc string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if ok() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out: %s", desc)
}

// R2: only a request in the done stage that isn't running is cleaned. Every other stage, running or
// waiting, leaves the folder unchanged.
func TestCleanFinishedGuard(t *testing.T) {
	for _, stage := range []string{"requirements", "approval", "build", "pr", "blocked", ""} {
		for _, running := range []bool{false, true} {
			name := stage + map[bool]string{true: "/running", false: ""}[running]
			t.Run(name, func(t *testing.T) {
				e := newFlow(t, nil, quietRun)
				work := e.depsFolder("t", 4)
				r := &Request{App: &e.cfg.Apps[0], Issue: 4, Stage: stage, running: running}
				e.c.cleanFinished(r)
				time.Sleep(200 * time.Millisecond)
				if !e.depsPresent(work) {
					t.Errorf("stage %q running=%v: dependencies deleted", stage, running)
				}
				if exists(filepath.Join(work, "deps-removed")) {
					t.Errorf("deps-removed written for a request that isn't done")
				}
			})
		}
	}
}

// R2: a request that is waiting on Phil, or held, is not cleaned even when its PRs are all merged or closed.
func TestCleanFinishedIgnoresWaitingAndHeld(t *testing.T) {
	e := newFlow(t, nil, quietRun)
	work := e.depsFolder("t", 4)
	r := &Request{App: &e.cfg.Apps[0], Issue: 4, Stage: "blocked", PRs: []string{"https://github.com/o/app1/pull/3"}, pending: 1}
	e.c.cleanFinished(r)
	time.Sleep(200 * time.Millisecond)
	if !e.depsPresent(work) {
		t.Error("a blocked request with a held job was cleaned")
	}
}

// R1, R3, R5: a done request that isn't running is cleaned in the background, keeping its sources
// and state files, and logging the request and the bytes freed. A done request whose step is still
// running is left alone until the step ends.
func TestCleanFinishedDone(t *testing.T) {
	e := newFlow(t, nil, quietRun)
	var buf syncBuf
	captureLog(t, &buf)
	work := e.depsFolder("t", 4)
	r := &Request{App: &e.cfg.Apps[0], Issue: 4, Stage: "done", running: true}

	e.c.cleanFinished(r)
	time.Sleep(200 * time.Millisecond)
	if !e.depsPresent(work) {
		t.Fatal("cleaned while a step was still running")
	}

	e.c.mu.Lock()
	r.running = false
	e.c.mu.Unlock()
	e.c.cleanFinished(r)
	waitFor(t, "dependencies removed", func() bool {
		return !exists(filepath.Join(work, "app1/node_modules")) && !exists(filepath.Join(work, "app1/.venv"))
	})
	for _, p := range []string{"app1/src/main.go", "requirements.md", "spec.md", "approved", "review/r.md", "app1/.git"} {
		if !exists(filepath.Join(work, p)) {
			t.Errorf("%s was deleted", p)
		}
	}
	waitFor(t, "log line", func() bool { return strings.Contains(buf.String(), "bytes freed") })
	if got := buf.String(); !strings.Contains(got, "o/app1#4 (t): removed") || !strings.Contains(got, "80 bytes freed") {
		t.Errorf("log:\n%s", got)
	}
}

// fakeInstallers puts fake npm/uv on PATH. They log "<cwd> <args>" and create what a real install would.
func fakeInstallers(t *testing.T) (callsLog string) {
	t.Helper()
	bin := t.TempDir()
	callsLog = filepath.Join(bin, "calls.log")
	script := `#!/bin/sh
echo "$(basename $0) $PWD $@" >> ` + callsLog + `
if [ -e ` + filepath.Join(bin, "fail") + ` ]; then echo "registry unreachable" >&2; exit 1; fi
mkdir -p node_modules && touch node_modules/.installed
`
	for _, n := range []string{"npm", "pnpm", "yarn", "uv"} {
		os.WriteFile(filepath.Join(bin, n), []byte(script), 0o755)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	return callsLog
}

func readCalls(p string) string { b, _ := os.ReadFile(p); return string(b) }

// R4: a request that was never cleaned (no deps-removed) is not reinstalled.
func TestRestoreDepsNothingWhenNeverCleaned(t *testing.T) {
	calls := fakeInstallers(t)
	e := newFlow(t, nil, quietRun)
	work := e.depsFolder("t", 4)
	writeTree(t, work, map[string]string{"app1/package-lock.json": "{}"})
	os.RemoveAll(filepath.Join(work, "app1/node_modules"))
	r := &Request{App: &e.cfg.Apps[0], Issue: 4}
	e.c.restoreDeps(e.ctx, r)
	if got := readCalls(calls); got != "" {
		t.Errorf("installed for a request that was never cleaned:\n%s", got)
	}
}

// R4: a cleaned request reinstalls what was removed, from the lockfile beside it, and the record
// is removed once everything is back.
func TestRestoreDepsReinstalls(t *testing.T) {
	calls := fakeInstallers(t)
	e := newFlow(t, nil, quietRun)
	work := WorkDir(e.cfg.DataDir, "t", 4)
	writeTree(t, work, map[string]string{"app1/.git": "x", "app1/web/package-lock.json": "{}", "app1/web/package.json": "{}",
		"deps-removed": "app1/web/node_modules\n"})
	r := &Request{App: &e.cfg.Apps[0], Issue: 4}

	e.c.restoreDeps(e.ctx, r)

	got := readCalls(calls)
	if !strings.Contains(got, filepath.Join(work, "app1/web")+" ci --no-audit --no-fund") {
		t.Errorf("npm ci not run in app1/web:\n%s", got)
	}
	if !exists(filepath.Join(work, "app1/web/node_modules/.installed")) {
		t.Error("node_modules not restored")
	}
	if exists(filepath.Join(work, "deps-removed")) {
		t.Error("deps-removed kept after everything was restored")
	}

	// a second call with nothing recorded does nothing
	before := readCalls(calls)
	e.c.restoreDeps(e.ctx, r)
	if readCalls(calls) != before {
		t.Error("reinstalled again")
	}
}

// R4: a failed install is reported (log channel), keeps its line for the next step, and doesn't panic.
func TestRestoreDepsFailureKeepsLine(t *testing.T) {
	calls := fakeInstallers(t)
	os.WriteFile(filepath.Join(filepath.Dir(calls), "fail"), nil, 0o644)
	e := newFlow(t, nil, quietRun)
	work := WorkDir(e.cfg.DataDir, "t", 4)
	writeTree(t, work, map[string]string{"app1/.git": "x", "app1/package-lock.json": "{}", "deps-removed": "app1/node_modules\n"})
	r := &Request{App: &e.cfg.Apps[0], Issue: 4}

	e.c.restoreDeps(e.ctx, r)

	e.fs.waitFor(t, "ERR")
	b, _ := os.ReadFile(filepath.Join(work, "deps-removed"))
	if !strings.Contains(string(b), "app1/node_modules") {
		t.Errorf("the line was dropped after a failed install: %q", b)
	}
}

// R4/R3: a recorded path that isn't local to the work folder is dropped without running anything.
func TestRestoreDepsRejectsPathsOutsideWorkFolder(t *testing.T) {
	calls := fakeInstallers(t)
	e := newFlow(t, nil, quietRun)
	work := WorkDir(e.cfg.DataDir, "t", 4)
	outside := filepath.Join(e.root, "outside")
	writeTree(t, outside, map[string]string{"package-lock.json": "{}"})
	writeTree(t, work, map[string]string{"app1/.git": "x",
		"deps-removed": "../../../outside/node_modules\n" + filepath.Join(outside, "node_modules") + "\n"})
	r := &Request{App: &e.cfg.Apps[0], Issue: 4}

	e.c.restoreDeps(e.ctx, r)

	if got := readCalls(calls); got != "" {
		t.Errorf("ran an install for an outside path:\n%s", got)
	}
	if exists(filepath.Join(outside, "node_modules")) {
		t.Error("created a directory outside the work folder")
	}
}

// R4: a recorded directory that is back already isn't reinstalled.
func TestRestoreDepsSkipsExisting(t *testing.T) {
	calls := fakeInstallers(t)
	e := newFlow(t, nil, quietRun)
	work := WorkDir(e.cfg.DataDir, "t", 4)
	writeTree(t, work, map[string]string{"app1/.git": "x", "app1/package-lock.json": "{}", "app1/node_modules/x/i.js": "1",
		"deps-removed": "app1/node_modules\n"})
	e.c.restoreDeps(e.ctx, &Request{App: &e.cfg.Apps[0], Issue: 4})
	if got := readCalls(calls); got != "" {
		t.Errorf("reinstalled an existing directory:\n%s", got)
	}
}

// captureLog sends the standard logger to buf until the test ends.
func captureLog(t *testing.T, buf *syncBuf) {
	t.Helper()
	old := logOut()
	logSet(buf)
	t.Cleanup(func() { logSet(old) })
}
