package factory

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Phil-Win/software-factory/internal/claude"
)

// restart stops the coordinator and starts a new one on the same data dir, config and run log, as
// a deploy or crash would, with open as GitHub's open issues.
func (e *flowEnv) restart(open []openIssue) {
	e.t.Helper()
	b, _ := json.Marshal(open)
	if err := os.WriteFile(filepath.Join(filepath.Dir(e.ghLog), "issues.json"), b, 0o644); err != nil {
		e.t.Fatal(err)
	}
	e.cancel()
	time.Sleep(100 * time.Millisecond)
	ctx, cancel := context.WithCancel(context.Background())
	e.t.Cleanup(cancel)
	old := e.c
	e.c = New(ctx, e.cfg, e.fs, e.rl, old.prov, old.roles, old.rules)
	e.c.now, e.c.after = e.clk.now, e.clk.after
	e.ctx, e.cancel = ctx, cancel
	go e.c.Run(ctx)
}

func (e *flowEnv) writeState(st savedState) {
	e.t.Helper()
	b, _ := json.Marshal(st)
	dir := filepath.Join(e.cfg.DataDir, "state")
	os.MkdirAll(dir, 0o755)
	if err := os.WriteFile(filepath.Join(dir, "queue.json"), b, 0o644); err != nil {
		e.t.Fatal(err)
	}
}

// A restart during a usage-limit pause keeps the pause, the held job and Phil's note: nothing runs
// until the resume, then the job runs with the note.
func TestRestartKeepsPauseAndQueue(t *testing.T) {
	var mu sync.Mutex
	limited := true
	var limitAt time.Time
	e := newFlow(t, nil, func(o claude.Opts) (*claude.Result, error) {
		mu.Lock()
		l := limited
		mu.Unlock()
		if l {
			return limitRun("Claude AI usage limit reached|" + itoa(limitAt.Unix()))
		}
		return quietRun(o)
	})
	limitAt = e.clk.now().Add(2 * time.Hour)
	e.start()
	e.c.NewRequest("C1", "U1", "100.1", "Add an export")
	e.waitPost("pause post", pausePost("100.1"))
	e.clk.waitTimers(t, 1)
	e.c.Reply("C1", "100.1", "U1", "100.2", "Use the sold date")
	time.Sleep(200 * time.Millisecond)
	calls := len(e.snapshotCalls())

	e.restart([]openIssue{recovered(7, "100.1", "Add an export", "requirements")})
	r := e.waitReq("100.1")
	e.clk.waitTimers(t, 2) // the restored pause sets its resume timer
	if !e.c.waiting(r) {
		t.Fatalf("the restored request isn't held for the resume:\n%s", e.dump())
	}
	time.Sleep(200 * time.Millisecond)
	if n := len(e.snapshotCalls()); n != calls {
		t.Fatalf("%d run(s) during the restored pause", n-calls)
	}

	mu.Lock()
	limited = false
	mu.Unlock()
	e.clk.set(limitAt.Add(5 * time.Minute))
	e.clk.fire()
	e.waitPost("analyst after resume", inThread("100.1", "Which one?"))
	got := e.snapshotCalls()
	if last := got[len(got)-1]; !strings.Contains(last.prompt, "Use the sold date") {
		t.Errorf("the note didn't reach the run after the restart:\n%s", last.prompt)
	}
	if e.count(inThread("100.1", "restarted while this was building")) != 0 {
		t.Errorf("blocked by the restart:\n%s", e.dump())
	}
	var st savedState
	b, _ := os.ReadFile(e.c.stateFile())
	json.Unmarshal(b, &st)
	if len(st.Jobs) != 0 || !st.PausedUntil.IsZero() {
		t.Errorf("state after the job ran: %+v", st)
	}
}

// A build with a saved job isn't blocked by a restart: it stays in build, held for the pause.
func TestRestartKeepsHeldBuild(t *testing.T) {
	e := newFlow(t, []openIssue{recovered(4, "40.1", "Add widgets", "build")}, quietRun)
	e.writeState(savedState{PausedUntil: e.clk.now().Add(time.Hour),
		Jobs: []savedJob{{ID: 3, Kind: "build", Key: "o/app1#4", AfterLimit: true}}})
	e.start()
	r := e.waitReq("40.1")
	e.clk.waitTimers(t, 1)
	if !e.c.waiting(r) {
		t.Fatal("the build isn't held")
	}
	if got := e.c.stage(r); got != "build" {
		t.Errorf("stage = %q, want build", got)
	}
	if e.count(inThread("40.1", "restarted while this was building")) != 0 {
		t.Errorf("blocked:\n%s", e.dump())
	}
	if n := len(e.snapshotCalls()); n != 0 {
		t.Errorf("%d run(s) while paused", n)
	}
}

// Without a saved job, a build cut off by a restart still waits for `retry`, as before.
func TestRestartWithoutStateBlocksBuild(t *testing.T) {
	e := newFlow(t, []openIssue{recovered(4, "40.1", "Add widgets", "build")}, quietRun)
	e.start()
	e.waitPost("blocked", inThread("40.1", "restarted while this was building"))
}

// A job that was running when the factory stopped runs again, with a note in its thread.
func TestRestartRerunsRunningJob(t *testing.T) {
	e := newFlow(t, []openIssue{recovered(4, "40.1", "Add widgets", "requirements")}, quietRun)
	e.writeState(savedState{Jobs: []savedJob{{ID: 9, Kind: "ba", Key: "o/app1#4", Text: "Defaults.", Running: true}},
		Notes: map[string][]string{"o/app1#4": {"and the CSV"}}})
	e.start()
	e.waitPost("rerun note", inThread("40.1", "restarted during this step"))
	e.waitPost("analyst", inThread("40.1", "Which one?"))
	calls := e.snapshotCalls()
	if len(calls) != 1 || !strings.Contains(calls[0].prompt, "Defaults.") || !strings.Contains(calls[0].prompt, "and the CSV") {
		t.Fatalf("calls: %+v", calls)
	}
	// A new job after the restart doesn't reuse a saved id.
	e.c.mu.Lock()
	last := e.c.lastID
	e.c.mu.Unlock()
	if last < 9 {
		t.Errorf("lastID = %d after restoring id 9", last)
	}
}
