package factory

// End-to-end acceptance tests for cleaning work folders (R1-R7), on the fake gh, fake runner and
// fake Slack of flow_test.go. Everything uses made-up apps and folders.

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Phil-Win/software-factory/internal/claude"
	"github.com/Phil-Win/software-factory/internal/slackbot"
)

// folderKept lists what must survive a cleanup in a folder made by depsFolder.
var folderKept = []string{"app1/src/main.go", "app1/.git", "requirements.md", "spec.md", "approved", "review/r.md"}

func (e *flowEnv) assertKept(work string) {
	e.t.Helper()
	for _, p := range folderKept {
		if !exists(filepath.Join(work, p)) {
			e.t.Errorf("%s was deleted from %s", p, filepath.Base(work))
		}
	}
}

// R1, R3, R5: a merge, a `close` in the thread and an issue closed on GitHub each clean the
// request's dependency directories, keep everything else, and log the request and bytes freed.
func TestFlowFinishedRequestIsCleaned(t *testing.T) {
	cases := []struct {
		name    string
		stage   string
		trigger func(e *flowEnv)
		await   func(e *flowEnv)
	}{
		{"merged", "pr", func(e *flowEnv) { e.c.enqueue(job{kind: "poll"}) },
			func(e *flowEnv) { e.waitPost("merged", inThread("40.1", ":rocket: Merged.")) }},
		{"slack close", "requirements", func(e *flowEnv) { e.c.Reply("C1", "40.1", "U1", "40.2", "close") },
			func(e *flowEnv) { e.waitPost("closed", closedConfirmation("40.1")) }},
		{"issue closed on GitHub", "requirements", func(e *flowEnv) {
			os.WriteFile(filepath.Join(e.binDir(), "issues.json"), []byte("[]"), 0o644)
			issueJSON(t, e, 4, "CLOSED")
			e.c.enqueue(job{kind: "poll"})
		}, func(e *flowEnv) { e.waitPost("closed", issueClosedPost("40.1")) }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newFlow(t, []openIssue{recovered(4, "40.1", "Add widgets", tc.stage)}, quietRun)
			e.rl.AddPR("o/app1", 4, "https://github.com/o/app1/pull/3") // the fake gh reports MERGED
			work := e.depsFolder("t", 4)
			var buf syncBuf
			captureLog(t, &buf)
			e.start()
			e.waitReq("40.1")
			if !e.depsPresent(work) {
				t.Fatal("dependencies gone before anything happened")
			}

			tc.trigger(e)
			tc.await(e)

			waitFor(t, "dependencies removed", func() bool {
				return !e.depsPresent(work) && !exists(filepath.Join(work, "app1/node_modules")) && !exists(filepath.Join(work, "app1/.venv"))
			})
			e.assertKept(work)
			waitFor(t, "log line", func() bool { return strings.Contains(buf.String(), "80 bytes freed") })
			if got := buf.String(); !strings.Contains(got, "o/app1#4 (t): removed") {
				t.Errorf("log should name the request:\n%s", got)
			}
		})
	}
}

// R2: an open request is never touched, whatever else is cleaned in the same poll: a request in the
// PR stage with an open PR, and one blocked because its PR was closed without merging.
func TestFlowOnlyFinishedRequestsAreCleaned(t *testing.T) {
	e := newFlow(t, []openIssue{
		recovered(4, "40.1", "Open widgets", "pr"),
		recovered(5, "50.1", "Merged gizmos", "pr"),
		recovered(6, "60.1", "Closed gadgets", "pr"),
	}, quietRun)
	e.rl.AddPR("o/app1", 4, "https://github.com/o/app1/pull/3")
	e.rl.AddPR("o/app1", 5, "https://github.com/o/app1/pull/5")
	e.rl.AddPR("o/app1", 6, "https://github.com/o/app1/pull/6")
	os.WriteFile(filepath.Join(e.binDir(), "state-3"), []byte("OPEN\n"), 0o644)
	os.WriteFile(filepath.Join(e.binDir(), "state-5"), []byte("MERGED\n"), 0o644)
	os.WriteFile(filepath.Join(e.binDir(), "state-6"), []byte("CLOSED\n"), 0o644)
	w4, w5, w6 := e.depsFolder("t", 4), e.depsFolder("t", 5), e.depsFolder("t", 6)
	e.start()
	e.waitReq("40.1")

	for i := 0; i < 3; i++ {
		e.c.enqueue(job{kind: "poll"})
	}
	e.waitPost("merged", inThread("50.1", ":rocket: Merged."))
	waitFor(t, "merged request cleaned", func() bool {
		return !exists(filepath.Join(w5, "app1/node_modules")) && !exists(filepath.Join(w5, "app1/.venv"))
	})
	e.waitPost("blocked", inThread("60.1", "closed without merging"))
	e.c.enqueue(job{kind: "poll"})
	time.Sleep(400 * time.Millisecond)

	if !e.depsPresent(w4) {
		t.Error("the request with an open PR lost its dependencies")
	}
	if !e.depsPresent(w6) {
		t.Error("the request blocked on a closed PR lost its dependencies")
	}
	if got := e.stage("60.1"); got != "blocked" {
		t.Errorf("stage = %q, want blocked", got)
	}
	for _, w := range []string{w4, w6} {
		if exists(filepath.Join(w, "deps-removed")) {
			t.Errorf("deps-removed in %s", w)
		}
	}
	e.assertKept(w5)
}

// R5, R6: on start the engine sweeps old folders. Closed ones (including requests it no longer holds)
// are cleaned; an open issue, an unknown app and a failed GitHub lookup are left alone; one total line
// reports the count. Taking requests isn't held up.
func TestFlowStartupSweep(t *testing.T) {
	e := newFlow(t, []openIssue{recovered(4, "40.1", "Open widgets", "requirements")}, quietRun)
	for _, n := range []int{11, 12, 13} {
		issueJSON(t, e, n, "CLOSED")
	}
	issueJSON(t, e, 4, "OPEN")
	// no issue-15.json: the fake gh prints nothing for it, a failed lookup
	work := map[string]string{}
	for _, n := range []int{11, 12, 13, 4, 15} {
		work[fmt.Sprint(n)] = e.depsFolder("t", n)
	}
	ghost := e.depsFolder("ghost", 4)
	// a stray file in work/ isn't a folder
	os.WriteFile(filepath.Join(e.cfg.DataDir, "work", "notes.txt"), []byte("x"), 0o644)
	var buf syncBuf
	captureLog(t, &buf)

	e.start()
	e.c.NewRequest("C1", "U1", "200.1", "Add gizmos") // taken while the sweep runs
	select {
	case <-e.c.sweepDone:
	case <-time.After(20 * time.Second):
		t.Fatal("the sweep never finished")
	}
	e.waitPost("new request taken", inThread("200.1", "Which one?"))

	for _, n := range []string{"11", "12", "13"} {
		if e.depsPresent(work[n]) || exists(filepath.Join(work[n], "app1/node_modules")) || exists(filepath.Join(work[n], "app1/.venv")) {
			t.Errorf("closed folder t-%s not cleaned", n)
		}
		e.assertKept(work[n])
	}
	for name, w := range map[string]string{"open t-4": work["4"], "failed lookup t-15": work["15"], "unknown app": ghost} {
		if !e.depsPresent(w) {
			t.Errorf("%s was cleaned", name)
		}
	}
	got := buf.String()
	if !strings.Contains(got, "work sweep: cleaned 3 request(s), 6 director") {
		t.Errorf("total line missing or wrong:\n%s", got)
	}
	if n := strings.Count(got, "work sweep:"); n != 1 {
		t.Errorf("%d sweep total lines, want 1", n)
	}
	if !strings.Contains(got, "240 bytes") { // 3 folders x 80 bytes
		t.Errorf("total line should report 240 bytes freed:\n%s", got)
	}
}

// R6: a closed issue whose folder is in memory and not done (closed on GitHub during a build) isn't
// cleaned by the sweep; the in-memory close path does it.
func TestFlowSweepLeavesInMemoryOpenRequest(t *testing.T) {
	e := newFlow(t, []openIssue{recovered(4, "40.1", "Open widgets", "pr")}, quietRun)
	issueJSON(t, e, 4, "CLOSED") // GitHub says closed, but the list still shows it open
	work := e.depsFolder("t", 4)
	e.start()
	select {
	case <-e.c.sweepDone:
	case <-time.After(20 * time.Second):
		t.Fatal("the sweep never finished")
	}
	if !e.depsPresent(work) {
		t.Error("the sweep cleaned a request that is still open in memory")
	}
}

// R4: a request that was cleaned and runs again (here: a revise after its PR was open) reinstalls
// its dependencies before the engineer, tester or checks need them; a request never cleaned doesn't.
func TestFlowCleanedRequestReinstallsBeforeItsNextStep(t *testing.T) {
	calls := fakeInstallers(t)
	var e *flowEnv
	var callsAtRevise string
	reviseRan := make(chan struct{}, 1)
	e = newFlow(t, nil, func(o claude.Opts) (*claude.Result, error) {
		switch o.Schema {
		case schemaBA:
			return result(RoleBA, baOut{Status: "ready", Message: "- widgets", Title: "Widgets",
				Requirements: "# Widgets\n\nR1. feature file.", Kind: "feature", EstimateHours: 2}), nil
		case schemaTester:
			return result(RoleTester, testerOut{Status: "ready", Summary: "1 test",
				Commands: []TestCommand{{Repo: "app1", Command: "test -f feature.txt"}}}), nil
		case schemaEngineer:
			if strings.Contains(o.Prompt, "Now build it") {
				writeNothingToDo(o)
				os.WriteFile(filepath.Join(o.Dir, "app1", "feature.txt"), []byte("done\n"), 0o644)
			}
			if strings.Contains(o.Prompt, "Phil's feedback") {
				callsAtRevise = readCalls(calls)
				select {
				case reviseRan <- struct{}{}:
				default:
				}
			}
			return result(RoleEngineer, engOut{Status: "ready", Summary: "did it"}), nil
		}
		return result(RoleBA, baCheckOut{Status: "pass", Notes: "R1 met", EstimateHours: 3}), nil
	})
	e.prState("3", "OPEN")
	e.start()
	e.c.NewRequest("C1", "U1", "100.1", "Add widgets")
	e.waitPost("gate", inThread("100.1", "Requirements ready"))
	e.c.Action(actApprove, "o/app1#7", "U1", "C1", "100.1")
	e.waitPost("pr", inThread("100.1", "PR ready"))

	if got := readCalls(calls); got != "" {
		t.Fatalf("a request that was never cleaned installed dependencies:\n%s", got)
	}

	// The request was cleaned earlier: its worktree has a lockfile, and the record says what went.
	work := WorkDir(e.cfg.DataDir, "t", 7)
	writeTree(t, work, map[string]string{"app1/package-lock.json": "{}", "app1/package.json": "{}", "deps-removed": "app1/node_modules\n"})

	e.c.Reply("C1", "100.1", "U1", "100.5", "please also add a readme")
	select {
	case <-reviseRan:
	case <-time.After(20 * time.Second):
		t.Fatalf("the revise never ran:\n%s", e.dump())
	}
	if !strings.Contains(callsAtRevise, filepath.Join(work, "app1")+" ci") {
		t.Errorf("dependencies were not reinstalled before the engineer's revise turn; installs by then:\n%q", callsAtRevise)
	}
	waitFor(t, "deps-removed gone", func() bool { return !exists(filepath.Join(work, "deps-removed")) })
	if !exists(filepath.Join(work, "app1/node_modules/.installed")) {
		t.Error("node_modules not restored")
	}
	if n := strings.Count(readCalls(calls), "\n"); n != 1 {
		t.Errorf("%d installs, want 1:\n%s", n, readCalls(calls))
	}
	if e.count(func(m slackbot.Message) bool { return strings.HasPrefix(m.Text, "ERR") }) != 0 {
		t.Errorf("error posts:\n%s", e.dump())
	}
}
