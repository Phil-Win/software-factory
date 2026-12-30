package factory

// Acceptance tests for `factory rewrite-checks` (collectibles-hq#144, requirements R1–R19). They drive
// (*Coordinator).RewriteChecks with the fake Slack, the fake runner and a fake `gh` on PATH, as
// flow_test.go does. The data is made up. Nothing here calls the real GitHub, Slack or Claude.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Phil-Win/software-factory/internal/claude"
	"github.com/Phil-Win/software-factory/internal/runlog"
	"github.com/Phil-Win/software-factory/internal/slackbot"
)

const (
	legacyOne = `[{"do":"Open the widgets page and look at the list","expect":"The list shows"},{"do":"Press the export button","expect":"A file downloads"}]`
	legacyTwo = `[{"do":"Open the old gadgets page","expect":"It loads"}]`
)

type rwEnv struct {
	*flowEnv
	ghBin string
	ghLog string

	amu    sync.Mutex
	answer func(key string, o claude.Opts) (*claude.Result, error)
	seen   map[string]rwInputs // what each analyst run found in its folder
}

type rwInputs struct {
	files        map[string]string
	prompt, sys  string
	mode, resume string
}

func ownerStep(do, link string) map[string]any {
	m := map[string]any{"owner": "owner", "do": do, "expect": "It looks right"}
	if link != "" {
		m["link"] = link
	}
	return m
}

func adminStep(do string) map[string]any {
	return map[string]any{"owner": "admin", "do": do, "expect": "It runs"}
}

func rewriteAnswer(steps ...map[string]any) (*claude.Result, error) {
	return result(RoleBA, map[string]any{"notes": "rewritten", "check_steps": steps}), nil
}

// defaultAnswer: one owner step on the widgets page, one for the admin.
func defaultAnswer(string, claude.Opts) (*claude.Result, error) {
	return rewriteAnswer(ownerStep("Open the Widgets page", "https://app.example.com/widgets"), adminStep("Restart the service on the host"))
}

func newRW(t *testing.T) *rwEnv {
	t.Helper()
	e := &rwEnv{seen: map[string]rwInputs{}}
	e.answer = defaultAnswer
	e.flowEnv = newFlow(t, nil, func(o claude.Opts) (*claude.Result, error) {
		if o.Schema != schemaRewriteChecks {
			t.Errorf("unexpected role run with schema %q", o.Schema)
			return nil, errors.New("unexpected")
		}
		key := filepath.Base(o.Dir)
		in := rwInputs{files: map[string]string{}, prompt: o.Prompt, sys: o.SystemPrompt, mode: o.Mode, resume: o.Resume}
		ents, _ := os.ReadDir(o.Dir)
		for _, f := range ents {
			b, _ := os.ReadFile(filepath.Join(o.Dir, f.Name()))
			in.files[f.Name()] = string(b)
		}
		e.amu.Lock()
		e.seen[key] = in
		ans := e.answer
		e.amu.Unlock()
		return ans(key, o)
	})
	e.cfg.Apps[0].Repos[0].LiveURL = "https://app.example.com"

	// A fake gh that can fail on cue: a file `fail-issue-<n>` or `fail-pr-<n>` in its folder.
	e.ghBin = t.TempDir()
	e.ghLog = filepath.Join(e.ghBin, "rw-gh.log")
	script := `#!/bin/sh
echo "$@" >> ` + e.ghLog + `
cat > /dev/null 2>&1 &
case "$1 $2" in
  "issue view")
    if [ -e ` + e.ghBin + `/fail-issue-$3 ]; then echo "boom" >&2; exit 1; fi
    printf '%s\n' '{"body":"issue body '$3'","comments":[{"body":"an older comment"},{"body":"## Requirements\nR1. thing '$3'"},{"body":"a later chat comment"}]}' ;;
  "pr view") cat ` + e.ghBin + `/state-$(basename "$3") 2>/dev/null || echo "MERGED 2026-12-01T10:00:00Z" ;;
  "pr diff")
    if [ -e ` + e.ghBin + `/fail-pr-$(basename "$3") ]; then echo "boom" >&2; exit 1; fi
    case "$*" in
      *--name-only*) echo "src/widgets_$(basename "$3").go" ;;
      *) printf 'diff --git a/x b/x\n+change %s\n' "$(basename "$3")" ;;
    esac ;;
esac
`
	os.WriteFile(filepath.Join(e.ghBin, "gh"), []byte(script), 0o755)
	t.Setenv("PATH", e.ghBin+":"+os.Getenv("PATH"))
	return e
}

var seedClock = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

// seed adds a merged request n of app "t" (issue o/app1#n, thread 100.n, one PR) with the given steps and
// check state. Requests merge in order of n.
func (e *rwEnv) seed(n int, steps, state string) {
	e.seedApp(n, "t", steps, state)
}

func (e *rwEnv) seedApp(n int, app, steps, state string) {
	e.t.Helper()
	repo := "o/app1"
	url := fmt.Sprintf("https://github.com/o/app1/issues/%d", n)
	must := func(err error) {
		e.t.Helper()
		if err != nil {
			e.t.Fatal(err)
		}
	}
	must(e.rl.AddRequest(app, repo, n, url, fmt.Sprintf("Widgets %d", n), seedClock))
	must(e.rl.Merged(repo, n, seedClock.Add(time.Duration(n)*time.Hour)))
	must(e.rl.AddPR(repo, n, fmt.Sprintf("https://github.com/o/app1/pull/%d", n+100)))
	if steps != "" {
		must(e.rl.SetSteps(repo, n, steps, ownerStepsJSON(steps)))
	}
	if state != "" {
		must(e.rl.AskCheck(repo, n, "C1", fmt.Sprintf("100.%d", n), state))
	}
}

func (e *rwEnv) check(n int) runlog.Checklist {
	e.t.Helper()
	k, _, err := e.rl.Checklist("o/app1", n)
	if err != nil {
		e.t.Fatal(err)
	}
	if want := ownerStepsJSON(k.Steps); k.OwnerSteps != want && (k.Steps != "" || k.OwnerSteps != "") { // what other pages show follows every rewrite; both empty: never saved
		e.t.Errorf("request %d: owner steps are %s, want %s", n, k.OwnerSteps, want)
	}
	return k
}

func (e *rwEnv) rewrite(confirm bool) string {
	e.t.Helper()
	return e.rewriteCtx(e.ctx, confirm)
}

func (e *rwEnv) rewriteCtx(ctx context.Context, confirm bool) string {
	e.t.Helper()
	var buf strings.Builder
	if err := e.c.RewriteChecks(ctx, &buf, RewriteOpts{Confirm: confirm}); err != nil && ctx.Err() == nil {
		e.t.Fatalf("RewriteChecks(confirm=%v): %v\n%s", confirm, err, buf.String())
	}
	return buf.String()
}

// runs lists the keys ("t-7") the analyst was asked about, in order.
func (e *rwEnv) runs() []string {
	var out []string
	for _, rc := range e.snapshotCalls() {
		if rc.schema == schemaRewriteChecks {
			out = append(out, rc.issue())
		}
	}
	return out
}

func (e *rwEnv) postsIn(n int) []slackbot.Message {
	var out []slackbot.Message
	for _, m := range e.fs.snapshot() {
		if m.Channel == "C1" && m.ThreadTS == fmt.Sprintf("100.%d", n) {
			out = append(out, m)
		}
	}
	return out
}

func (e *rwEnv) blocksJSON(m slackbot.Message) string {
	b, _ := json.Marshal(m.Blocks)
	return string(b)
}

// ghWrites lists the gh calls that aren't plain reads.
func (e *rwEnv) ghWrites() []string {
	b, _ := os.ReadFile(e.ghLog)
	var out []string
	for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		if l == "" {
			continue
		}
		if f := strings.Fields(l); len(f) >= 2 && (f[0]+" "+f[1] == "issue view" || f[0]+" "+f[1] == "pr view" || f[0]+" "+f[1] == "pr diff") {
			continue
		}
		out = append(out, l)
	}
	return out
}

func (e *rwEnv) planPath() string {
	return filepath.Join(e.cfg.DataDir, "rewrite-checks", "plan.json")
}

func has(s, sub string) bool { return strings.Contains(strings.ToLower(s), strings.ToLower(sub)) }

// section returns the text from the first occurrence of heading (any case) to the end.
func section(out, heading string) string {
	i := strings.Index(strings.ToLower(out), strings.ToLower(heading))
	if i < 0 {
		return ""
	}
	return out[i:]
}

// block returns one candidate's part of the preview: from "== key" to the next "== " or the end.
func block(out, key string) string {
	i := strings.Index(out, "== "+key)
	if i < 0 {
		return ""
	}
	rest := out[i+3:]
	if j := strings.Index(rest, "\n== "); j >= 0 {
		return out[i : i+3+j]
	}
	return rest
}

// snapshotChecks captures every seeded request's steps and state.
func (e *rwEnv) snapshotChecks(ns ...int) map[int]runlog.Checklist {
	m := map[int]runlog.Checklist{}
	for _, n := range ns {
		m[n] = e.check(n)
	}
	return m
}

func (e *rwEnv) sameChecks(before map[int]runlog.Checklist) {
	e.t.Helper()
	for n, was := range before {
		if got := e.check(n); got != was {
			e.t.Errorf("request %d changed:\n was %+v\n now %+v", n, was, got)
		}
	}
}

// --- R3 ---

func TestRewriteOnlyPendingAreCandidates(t *testing.T) {
	e := newRW(t)
	e.seed(7, legacyOne, runlog.CheckPending)
	e.seed(8, legacyOne, runlog.CheckWorks)
	e.seed(9, legacyOne, runlog.CheckWrong)
	e.seed(10, legacyOne, runlog.CheckFixing)
	e.seed(11, legacyOne, runlog.CheckNotNeeded)
	before := e.snapshotChecks(7, 8, 9, 10, 11)

	out := e.rewrite(false)
	if got := e.runs(); len(got) != 1 || got[0] != "t-7" {
		t.Fatalf("analyst runs = %v, want only t-7", got)
	}
	if !strings.Contains(out, "o/app1#7") {
		t.Errorf("preview misses the pending request:\n%s", out)
	}
	for _, n := range []int{8, 9, 10, 11} {
		if strings.Contains(out, fmt.Sprintf("o/app1#%d", n)) {
			t.Errorf("preview mentions request %d, which isn't pending:\n%s", n, out)
		}
	}
	e.sameChecks(before)

	e.rewrite(true)
	for _, n := range []int{8, 9, 10, 11} {
		if got := e.check(n); got != before[n] {
			t.Errorf("request %d changed by apply: %+v", n, got)
		}
		if p := e.postsIn(n); len(p) != 0 {
			t.Errorf("request %d's thread got %d post(s)", n, len(p))
		}
	}
	if got := e.runs(); len(got) != 1 {
		t.Errorf("apply asked Claude again: %v", got)
	}
}

// --- R4: the inputs and the run ---

func TestRewriteInputsAndRun(t *testing.T) {
	e := newRW(t)
	e.seed(7, legacyOne, runlog.CheckPending)
	e.rewrite(false)
	in, ok := e.seen["t-7"]
	if !ok {
		t.Fatal("no analyst run for t-7")
	}
	if in.mode != "dontAsk" {
		t.Errorf("the analyst must run read-only, got mode %q", in.mode)
	}
	if in.resume != "" {
		t.Errorf("the run resumed the old session %q", in.resume)
	}
	if in.sys == "" {
		t.Error("no system prompt: the analyst should get its role and suite rules")
	}
	if !strings.Contains(in.files["old-steps.json"], "Press the export button") {
		t.Errorf("old-steps.json = %q", in.files["old-steps.json"])
	}
	if r := in.files["requirements.md"]; !strings.Contains(r, "R1. thing 7") || strings.Contains(r, "later chat comment") {
		t.Errorf("requirements.md should be the newest '## Requirements' comment, got %q", r)
	}
	if !strings.Contains(in.files["pr-107.diff"], "+change 107") || !strings.Contains(in.files["pr-107.files"], "src/widgets_107.go") {
		t.Errorf("PR files missing: %v", in.files)
	}
	if !strings.Contains(in.prompt, "https://app.example.com") {
		t.Errorf("the prompt should give the live addresses:\n%s", in.prompt)
	}
	if k, _, _ := e.rl.Checklist("o/app1", 7); k.Steps != legacyOne {
		t.Error("a preview changed the saved steps")
	}
	// The run is recorded in the run log, and no session is saved over the request's own.
	if e.rl.Totals("o/app1", 7).Runs != 1 {
		t.Errorf("runs logged: %d", e.rl.Totals("o/app1", 7).Runs)
	}
}

// --- R6, R7: the preview ---

func TestRewritePreviewShowsProposalAndChangesNothing(t *testing.T) {
	e := newRW(t)
	e.seed(7, legacyOne, runlog.CheckPending)
	before := e.snapshotChecks(7)

	out := e.rewrite(false)
	for _, want := range []string{"o/app1#7", "Old steps", "Press the export button", "New steps", "Open the Widgets page", "https://app.example.com/widgets", "Left out"} {
		if !has(out, want) {
			t.Errorf("preview misses %q:\n%s", want, out)
		}
	}
	b, err := os.ReadFile(e.planPath())
	if err != nil {
		t.Fatalf("no plan file at %s: %v", e.planPath(), err)
	}
	if !strings.Contains(string(b), "Open the Widgets page") {
		t.Errorf("the plan file doesn't hold the proposal:\n%s", b)
	}
	e.sameChecks(before)
	if p := e.fs.snapshot(); len(p) != 0 {
		t.Errorf("a preview posted to Slack: %v", p)
	}
	if w := e.ghWrites(); len(w) != 0 {
		t.Errorf("a preview wrote to GitHub: %v", w)
	}
	if st := e.check(7).State; st != runlog.CheckPending {
		t.Errorf("state = %q", st)
	}

	// R7: again, with the same saved steps, reuses the proposal.
	e.rewrite(false)
	if got := e.runs(); len(got) != 1 {
		t.Errorf("the second preview asked Claude again: %v", got)
	}
	// Steps that changed since: ask again.
	if err := e.rl.SetSteps("o/app1", 7, legacyTwo, ownerStepsJSON(legacyTwo)); err != nil {
		t.Fatal(err)
	}
	e.rewrite(false)
	if got := e.runs(); len(got) != 2 {
		t.Errorf("changed steps should be proposed again, runs = %v", got)
	}
}

func TestRewritePreviewListsRequestsThatAskForNothing(t *testing.T) {
	e := newRW(t)
	e.answer = func(string, claude.Opts) (*claude.Result, error) {
		return rewriteAnswer(adminStep("Restart the service on the host"))
	}
	e.seed(7, legacyOne, runlog.CheckPending)
	out := e.rewrite(false)
	tail := section(out, "would ask Phil for nothing")
	if tail == "" {
		t.Fatalf("no 'would ask Phil for nothing' list:\n%s", out)
	}
	found := false
	for _, l := range strings.Split(tail, "\n") {
		if strings.Contains(l, "o/app1#7") && len(strings.TrimSpace(strings.SplitN(l, "o/app1#7", 2)[1])) > 3 {
			found = true // the key and a reason on the same line
		}
	}
	if !found {
		t.Errorf("the list should give request 7 with a reason:\n%s", tail)
	}
}

// --- R5, R18: what can't be rewritten ---

func TestRewriteUnavailableRequestsKeepTheirChecks(t *testing.T) {
	e := newRW(t)
	e.seed(7, "", runlog.CheckPending)        // no steps
	e.seed(8, legacyOne, runlog.CheckPending) // its PR can't be read
	e.seed(9, legacyOne, runlog.CheckPending) // its issue can't be read
	e.seed(10, legacyOne, runlog.CheckPending)
	e.seedApp(11, "gone", legacyOne, runlog.CheckPending) // its app isn't configured
	os.WriteFile(filepath.Join(e.ghBin, "fail-pr-108"), nil, 0o644)
	os.WriteFile(filepath.Join(e.ghBin, "fail-issue-9"), nil, 0o644)
	e.answer = func(key string, _ claude.Opts) (*claude.Result, error) {
		if key == "t-10" {
			return nil, errors.New("claude run ended with an error: boom")
		}
		return nil, errors.New("analyst should not run for " + key)
	}
	before := e.snapshotChecks(7, 8, 9, 10, 11)

	preview := e.rewrite(false)
	if got := e.runs(); len(got) != 1 || got[0] != "t-10" {
		t.Errorf("only request 10 reaches the analyst, runs = %v", got)
	}
	apply := e.rewrite(true)
	for name, out := range map[string]string{"preview": preview, "apply": apply} {
		list := section(out, "couldn't be rewritten")
		if list == "" {
			t.Errorf("%s: no 'couldn't be rewritten' list:\n%s", name, out)
			continue
		}
		for key, reason := range map[string]string{"o/app1#7": "no steps saved", "o/app1#8": "the merged PR couldn't be read",
			"o/app1#9": "the requirements couldn't be read", "o/app1#10": "the run failed",
			"o/app1#11": "its app is turned off or no longer configured"} {
			ok := false
			for _, l := range strings.Split(list, "\n") {
				if strings.Contains(l, key) && has(l, reason) {
					ok = true
				}
			}
			if !ok {
				t.Errorf("%s: no line with %s and %q:\n%s", name, key, reason, list)
			}
		}
	}
	e.sameChecks(before)
	if p := e.fs.snapshot(); len(p) != 0 {
		t.Errorf("posts: %v", p)
	}
}

func TestRewriteLeavesNewFormatStepsAlone(t *testing.T) {
	e := newRW(t)
	newFmt := `[{"owner":"owner","do":"Open the Widgets page","expect":"It looks right"}]`
	e.seed(7, newFmt, runlog.CheckPending)
	before := e.snapshotChecks(7)
	out := e.rewrite(true)
	if got := e.runs(); len(got) != 0 {
		t.Errorf("steps already in the new format were sent to Claude: %v", got)
	}
	if !has(out, "already in the new format") {
		t.Errorf("report should count them:\n%s", out)
	}
	e.sameChecks(before)
	if p := e.fs.snapshot(); len(p) != 0 {
		t.Errorf("posts: %v", p)
	}
}

// --- R8, R19: apply ---

func TestRewriteApply(t *testing.T) {
	e := newRW(t)
	e.answer = func(key string, _ claude.Opts) (*claude.Result, error) {
		if key == "t-8" {
			return rewriteAnswer(adminStep("Restart the service on the host"))
		}
		return defaultAnswer(key, claude.Opts{})
	}
	e.seed(7, legacyOne, runlog.CheckPending)
	e.seed(8, legacyOne, runlog.CheckPending)

	e.rewrite(false)
	calls := len(e.runs())
	out := e.rewrite(true)
	if got := len(e.runs()); got != calls {
		t.Errorf("apply asked Claude again for requests that had a proposal: %d -> %d", calls, got)
	}

	// 7: new steps saved, one new message with the buttons and the request's key.
	k := e.check(7)
	if k.State != runlog.CheckPending || !strings.Contains(k.Steps, "Open the Widgets page") || !strings.Contains(k.Steps, `"owner":"owner"`) {
		t.Errorf("request 7: %+v", k)
	}
	posts := e.postsIn(7)
	if len(posts) != 1 {
		t.Fatalf("thread 7 got %d posts, want exactly 1: %v", len(posts), posts)
	}
	if len(posts[0].Blocks) == 0 || !strings.Contains(e.blocksJSON(posts[0]), "o/app1#7") || !strings.Contains(e.blocksJSON(posts[0]), "Something's wrong") {
		t.Errorf("the new check needs the Works / Something's wrong buttons for o/app1#7: %s", e.blocksJSON(posts[0]))
	}
	if !has(posts[0].Text, "Open the Widgets page") || !has(posts[0].Text, "replace") {
		t.Errorf("the message should give the steps and say it replaces the earlier ones: %s", posts[0].Text)
	}
	un, err := e.rl.Unchecked()
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, u := range un {
		if u.Issue == 8 {
			t.Errorf("request 8 still waits for a check")
		}
		if u.Issue == 7 {
			found = strings.Contains(u.Steps, "Open the Widgets page")
		}
	}
	if !found {
		t.Errorf("Unchecked() should return request 7 with its new steps: %+v", un)
	}

	// 8: nothing for Phil: not_needed, a note, no buttons.
	if k := e.check(8); k.State != runlog.CheckNotNeeded {
		t.Errorf("request 8 state = %q, want not_needed", k.State)
	}
	posts = e.postsIn(8)
	if len(posts) != 1 || len(posts[0].Blocks) != 0 || !has(posts[0].Text, "Nothing for Phil to check") {
		t.Errorf("thread 8: %v", posts)
	}
	// R19: nothing was marked as working.
	for _, n := range []int{7, 8} {
		if e.check(n).State == runlog.CheckWorks {
			t.Errorf("request %d marked works", n)
		}
	}
	for _, w := range []string{"rewritten", "moved", "skipped", "couldn't be rewritten"} {
		if !has(out, w) {
			t.Errorf("the summary should mention %q (R17):\n%s", w, out)
		}
	}
	if w := e.ghWrites(); len(w) != 0 {
		t.Errorf("gh writes: %v", w)
	}
	// The old events: one per applied request.
	events := e.rl.DB()
	var n int
	events.QueryRow(`SELECT COUNT(*) FROM events WHERE kind IN ('steps-rewritten','steps-not-needed','steps-folded')`).Scan(&n)
	if n != 2 {
		t.Errorf("events logged = %d, want 2", n)
	}
}

func TestRewriteApplyWithoutPreviewProposesFirst(t *testing.T) {
	e := newRW(t)
	e.seed(7, legacyOne, runlog.CheckPending)
	e.rewrite(true)
	if got := e.runs(); len(got) != 1 {
		t.Errorf("runs = %v", got)
	}
	if !strings.Contains(e.check(7).Steps, "Open the Widgets page") || len(e.postsIn(7)) != 1 {
		t.Errorf("apply without a plan: %+v, posts %v", e.check(7), e.postsIn(7))
	}
}

// --- R9 ---

func TestRewriteApplySkipsRequestsMarkedMeanwhile(t *testing.T) {
	e := newRW(t)
	e.seed(7, legacyOne, runlog.CheckPending)
	e.seed(8, legacyOne, runlog.CheckPending)
	e.rewrite(false)
	if ok, err := e.rl.MoveCheck("o/app1", 7, runlog.CheckPending, runlog.CheckWorks); !ok || err != nil {
		t.Fatalf("MoveCheck: %v %v", ok, err)
	}
	out := e.rewrite(true)
	if k := e.check(7); k.State != runlog.CheckWorks || k.Steps != legacyOne {
		t.Errorf("request 7 should be untouched: %+v", k)
	}
	if p := e.postsIn(7); len(p) != 0 {
		t.Errorf("posts in thread 7: %v", p)
	}
	if !has(out, "skipped") || !strings.Contains(out, "o/app1#7") {
		t.Errorf("report should list 7 as skipped:\n%s", out)
	}
	if !strings.Contains(e.check(8).Steps, "Open the Widgets page") {
		t.Errorf("request 8 should still be rewritten: %+v", e.check(8))
	}
}

// --- R10–R12: folding ---

func foldAnswer(extra ...map[string]any) func(string, claude.Opts) (*claude.Result, error) {
	return func(key string, _ claude.Opts) (*claude.Result, error) {
		if key == "t-8" { // the later one
			return rewriteAnswer(ownerStep("Open the Widgets page", "https://app.example.com/widgets"))
		}
		folded := ownerStep("Open the Widgets page", "https://app.example.com/widgets")
		folded["fold_into"] = "o/app1#8"
		folded["fold_page"] = "Widgets page"
		return rewriteAnswer(append([]map[string]any{folded}, extra...)...)
	}
}

func TestRewriteFoldsIntoLaterPendingRequest(t *testing.T) {
	e := newRW(t)
	e.answer = foldAnswer()
	e.seed(7, legacyOne, runlog.CheckPending)
	e.seed(8, legacyTwo, runlog.CheckPending)

	out := e.rewrite(false)
	if b := block(out, "o/app1#7"); !has(b, "fold") || !strings.Contains(b, "o/app1#8") {
		t.Errorf("the preview should show the fold into o/app1#8:\n%s", out)
	}
	if !strings.Contains(e.runs()[0], "t-8") {
		t.Errorf("the later request is proposed first (newest first): %v", e.runs())
	}
	if !has(e.seen["t-7"].prompt+e.seen["t-7"].files["later.md"], "o/app1#8") {
		t.Errorf("the analyst for 7 should be offered 8 as a fold target")
	}
	e.rewrite(true)
	if k := e.check(8); k.State != runlog.CheckPending || !strings.Contains(k.Steps, "Open the Widgets page") {
		t.Errorf("the later request keeps the check: %+v", k)
	}
	if k := e.check(7); k.State != runlog.CheckNotNeeded {
		t.Errorf("the earlier request should be not_needed: %+v", k)
	}
	posts := e.postsIn(7)
	if len(posts) != 1 || len(posts[0].Blocks) != 0 || !strings.Contains(posts[0].Text, "https://slack/x") || !strings.Contains(posts[0].Text, "o/app1#8") {
		t.Errorf("thread 7 should get one note linking the later request: %v", posts)
	}
	for _, p := range e.postsIn(8) {
		if len(p.Blocks) == 0 {
			t.Errorf("thread 8 got a note without buttons: %s", p.Text)
		}
	}
}

func TestRewriteFoldKeepsStepsNotCoveredByTheLaterRequest(t *testing.T) {
	e := newRW(t)
	e.answer = foldAnswer(ownerStep("Open the Gadgets page", "https://app.example.com/gadgets"))
	e.seed(7, legacyOne, runlog.CheckPending)
	e.seed(8, legacyTwo, runlog.CheckPending)
	e.rewrite(true)
	k := e.check(7)
	if k.State != runlog.CheckPending || !strings.Contains(k.Steps, "Open the Gadgets page") || strings.Contains(k.Steps, "Open the Widgets page") {
		t.Errorf("request 7 should keep only the unfolded step: %+v", k)
	}
	if p := e.postsIn(7); len(p) != 1 || len(p[0].Blocks) == 0 || !strings.Contains(p[0].Text, "o/app1#8") {
		t.Errorf("thread 7: %v", p)
	}
}

func TestRewriteNoFoldIntoALaterRequestThatIsNotWaiting(t *testing.T) {
	for _, tc := range []struct{ name, steps, state string }{
		{"works", legacyTwo, runlog.CheckWorks},
		{"wrong", legacyTwo, runlog.CheckWrong},
		{"fixing", legacyTwo, runlog.CheckFixing},
		{"no steps", "", runlog.CheckPending},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newRW(t)
			e.answer = foldAnswer() // the analyst folds anyway
			e.seed(7, legacyOne, runlog.CheckPending)
			e.seed(8, tc.steps, tc.state)
			out := e.rewrite(false)
			if has(block(out, "o/app1#7"), "Folded") {
				t.Errorf("the preview shows a fold:\n%s", out)
			}
			e.rewrite(true)
			k := e.check(7)
			if k.State != runlog.CheckPending || !strings.Contains(k.Steps, "Open the Widgets page") {
				t.Errorf("request 7 keeps its own check: %+v", k)
			}
			if p := e.postsIn(7); len(p) != 1 || len(p[0].Blocks) == 0 {
				t.Errorf("thread 7: %v", p)
			}
		})
	}
}

func TestRewriteDropsAFoldWhenTheLaterRequestIsMarkedBeforeApply(t *testing.T) {
	e := newRW(t)
	e.answer = foldAnswer()
	e.seed(7, legacyOne, runlog.CheckPending)
	e.seed(8, legacyTwo, runlog.CheckPending)
	e.rewrite(false)
	runs := len(e.runs())
	if _, err := e.rl.MoveCheck("o/app1", 8, runlog.CheckPending, runlog.CheckWorks); err != nil {
		t.Fatal(err)
	}
	out := e.rewrite(true)
	if k := e.check(7); k.State != runlog.CheckPending || !strings.Contains(k.Steps, "Open the Widgets page") {
		t.Errorf("request 7 should keep its check: %+v", k)
	}
	if got := len(e.runs()); got != runs {
		t.Errorf("dropping a fold must not ask Claude again: %d -> %d", runs, got)
	}
	if !has(out, "no longer waiting") {
		t.Errorf("the report should say the fold was dropped:\n%s", out)
	}
	if e.check(8).State != runlog.CheckWorks {
		t.Error("request 8 changed")
	}
}

// --- R13 ---

func TestRewriteStopAndCarryOn(t *testing.T) {
	e := newRW(t)
	for n := 7; n <= 11; n++ {
		e.seed(n, legacyOne, runlog.CheckPending)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var n atomic.Int32
	e.answer = func(key string, o claude.Opts) (*claude.Result, error) {
		if n.Add(1) == 3 {
			cancel()
			return nil, context.Canceled
		}
		return defaultAnswer(key, o)
	}
	e.rewriteCtx(ctx, false)
	first := e.runs()
	if len(first) != 3 {
		t.Fatalf("the first run asked %v", first)
	}
	e.answer = defaultAnswer
	e.rewrite(false)
	second := e.runs()[len(first):]
	done := map[string]bool{first[0]: true, first[1]: true}
	if len(second) != 3 {
		t.Fatalf("the second run asked %v, want the remaining 3", second)
	}
	for _, k := range second {
		if done[k] {
			t.Errorf("%s was asked again", k)
		}
	}
	e.rewrite(true)
	if len(e.runs()) != 6 {
		t.Errorf("apply asked Claude again: %v", e.runs())
	}
	for n := 7; n <= 11; n++ { // R18
		if !strings.Contains(e.check(n).Steps, `"owner":"owner"`) {
			t.Errorf("request %d not rewritten", n)
		}
	}
}

// --- R14 ---

type queueFile struct {
	Jobs        []map[string]any `json:"jobs"`
	PausedUntil time.Time        `json:"paused_until,omitzero"`
	Waits       map[string]any   `json:"waits,omitempty"`
}

func (e *rwEnv) writeQueue(q queueFile) {
	dir := filepath.Join(e.cfg.DataDir, "state")
	os.MkdirAll(dir, 0o755)
	b, _ := json.Marshal(q)
	if err := os.WriteFile(filepath.Join(dir, "queue.json"), b, 0o644); err != nil {
		e.t.Fatal(err)
	}
}

func TestRewriteWaitsWhileTheFactoryIsBusy(t *testing.T) {
	old := rewriteBusyInterval
	rewriteBusyInterval = time.Millisecond
	t.Cleanup(func() { rewriteBusyInterval = old })

	e := newRW(t)
	e.seed(7, legacyOne, runlog.CheckPending)
	states := []queueFile{
		{Jobs: []map[string]any{{"id": 1, "kind": "build", "key": "o/app1#99", "running": true}}},
		{Jobs: []map[string]any{{"id": 2, "kind": "build", "key": "o/app1#99"}}},
		{Jobs: []map[string]any{}, PausedUntil: e.clk.now().Add(time.Hour)},
		{Jobs: []map[string]any{}},
	}
	e.writeQueue(states[0])
	var waits int
	e.c.after = func(d time.Duration) <-chan time.Time {
		if got := len(e.runs()); got != 0 {
			t.Errorf("Claude ran while the factory was busy (wait %d)", waits)
		}
		waits++
		if waits < len(states) {
			e.writeQueue(states[waits])
		}
		ch := make(chan time.Time, 1)
		ch <- time.Now()
		return ch
	}
	e.rewrite(false)
	if waits != 3 {
		t.Errorf("waited %d times, want 3 (running job, queued job, pause)", waits)
	}
	if got := e.runs(); len(got) != 1 {
		t.Errorf("runs = %v", got)
	}
}

func TestRewriteIgnoresRequestsOnlyWaitingForOthers(t *testing.T) {
	e := newRW(t)
	e.seed(7, legacyOne, runlog.CheckPending)
	e.writeQueue(queueFile{Jobs: []map[string]any{}, Waits: map[string]any{"o/app1#99": map[string]any{}}})
	waits := 0
	e.c.after = func(time.Duration) <-chan time.Time {
		waits++
		ch := make(chan time.Time, 1)
		ch <- time.Now()
		return ch
	}
	e.rewrite(false)
	if waits != 0 || len(e.runs()) != 1 {
		t.Errorf("a request waiting for another must not hold it: waits=%d runs=%v", waits, e.runs())
	}
}

// --- R15 ---

func TestRewriteWaitsOutTheUsageLimit(t *testing.T) {
	e := newRW(t)
	e.seed(8, legacyOne, runlog.CheckPending)
	e.seed(9, legacyOne, runlog.CheckPending)
	reset := e.clk.now().Add(2 * time.Hour)
	hit := false
	e.answer = func(key string, o claude.Opts) (*claude.Result, error) {
		if key == "t-8" && !hit {
			hit = true
			return nil, fmt.Errorf("claude run ended with an error (subtype success): Claude AI usage limit reached|%d", reset.Unix())
		}
		return defaultAnswer(key, o)
	}
	var mu sync.Mutex
	var waited []time.Duration
	e.c.after = func(d time.Duration) <-chan time.Time {
		mu.Lock()
		waited = append(waited, d)
		mu.Unlock()
		ch := make(chan time.Time, 1)
		ch <- time.Now()
		return ch
	}
	out := e.rewrite(false)
	if len(waited) != 1 || waited[0] != 2*time.Hour+time.Minute {
		t.Errorf("waits = %v, want [2h1m]", waited)
	}
	if got := e.runs(); fmt.Sprint(got) != "[t-9 t-8 t-8]" {
		t.Errorf("runs = %v: the limit should repeat the same request and keep the earlier one", got)
	}
	if has(out, "the run failed") {
		t.Errorf("a usage limit isn't a failure:\n%s", out)
	}
	if p := e.fs.snapshot(); len(p) != 0 {
		t.Errorf("posts: %v", p)
	}
	b, _ := os.ReadFile(e.planPath())
	if strings.Count(string(b), "Open the Widgets page") < 2 {
		t.Errorf("both proposals should be in the plan:\n%s", b)
	}
}

// --- R16 ---

func TestRewriteIsSafeToRepeat(t *testing.T) {
	e := newRW(t)
	e.answer = func(key string, o claude.Opts) (*claude.Result, error) {
		if key == "t-8" {
			return rewriteAnswer(adminStep("Restart the service on the host"))
		}
		return defaultAnswer(key, o)
	}
	e.seed(7, legacyOne, runlog.CheckPending)
	e.seed(8, legacyOne, runlog.CheckPending)
	e.rewrite(false)
	e.rewrite(true)
	runs, posts := len(e.runs()), len(e.fs.snapshot())
	before := e.snapshotChecks(7, 8)

	check := func(label string) {
		t.Helper()
		for _, confirm := range []bool{false, true} {
			out := e.rewrite(confirm)
			if !strings.Contains(out, "Nothing to rewrite.") {
				t.Errorf("%s confirm=%v: want 'Nothing to rewrite.':\n%s", label, confirm, out)
			}
			if len(e.runs()) != runs || len(e.fs.snapshot()) != posts {
				t.Errorf("%s confirm=%v: runs %d->%d, posts %d->%d", label, confirm, runs, len(e.runs()), posts, len(e.fs.snapshot()))
			}
			e.sameChecks(before)
		}
	}
	check("second run")
	// Even with the plan file gone, rewritten steps are recognised by their new format.
	if err := os.Remove(e.planPath()); err != nil {
		t.Fatal(err)
	}
	check("no plan file")
}

// A post that fails leaves the steps saved; the next apply posts once and doesn't save or ask again.
func TestRewriteRetriesAFailedSlackPost(t *testing.T) {
	e := newRW(t)
	e.seed(7, legacyOne, runlog.CheckPending)
	fl := &failSlack{fakeSlack: e.fs}
	fl.fail.Store(true)
	e.c.slack = fl
	out := e.rewrite(true)
	if !has(out, "Slack post failed") {
		t.Errorf("report should say the post failed:\n%s", out)
	}
	if !strings.Contains(e.check(7).Steps, "Open the Widgets page") {
		t.Error("the new steps should be saved")
	}
	fl.fail.Store(false)
	e.rewrite(true)
	if p := e.postsIn(7); len(p) != 1 || len(p[0].Blocks) == 0 {
		t.Errorf("thread 7: %v", p)
	}
	if len(e.runs()) != 1 {
		t.Errorf("runs = %v", e.runs())
	}
	e.rewrite(true)
	if len(e.postsIn(7)) != 1 {
		t.Error("posted again")
	}
}

type failSlack struct {
	*fakeSlack
	fail atomic.Bool
}

func (f *failSlack) Post(ctx context.Context, m slackbot.Message) (string, error) {
	if f.fail.Load() {
		return "", errors.New("channel_not_found")
	}
	return f.fakeSlack.Post(ctx, m)
}

// --- the shared pieces the change refactors ---

func TestRewriteSharedSchemaAndRules(t *testing.T) {
	if checkStepItemSchema == "" || !strings.Contains(schemaBACheck, checkStepItemSchema) || !strings.Contains(schemaRewriteChecks, checkStepItemSchema) {
		t.Error("schemaBACheck and schemaRewriteChecks should share checkStepItemSchema")
	}
	for _, want := range []string{"check_steps", "notes", "fold_into", "fold_page"} {
		if !strings.Contains(schemaRewriteChecks, want) {
			t.Errorf("schemaRewriteChecks misses %q", want)
		}
	}
	if strings.Contains(schemaBACheck, "fold_into") {
		t.Error("the final check's schema must not offer folds")
	}
	var v map[string]any
	if err := json.Unmarshal([]byte(schemaRewriteChecks), &v); err != nil {
		t.Errorf("schemaRewriteChecks isn't JSON: %v", err)
	}
}

func TestRewriteStepsRulesAreSharedWithTheFinalCheck(t *testing.T) {
	e := newRW(t)
	r := &Request{App: &e.cfg.Apps[0], Issue: 7, Title: "Add widgets"}
	rules := stepsRules(r.App)
	if rules == "" || !strings.Contains(rules, "https://app.example.com") {
		t.Errorf("stepsRules: %q", rules)
	}
	if !strings.Contains(e.c.finalCheckPrompt(r), rules) {
		t.Error("finalCheckPrompt should contain stepsRules")
	}
}

func TestCleanStepsMatchesSaveSteps(t *testing.T) {
	e := newRW(t)
	r := &Request{App: &e.cfg.Apps[0], Issue: 7, Title: "Add widgets"}
	steps := stepsJSON(`[{"owner":" Owner ","do":"Open   the page\nnow","expect":"It  works","link":"https://app.example.com/x"},
		{"owner":"admin","do":"Do host work","expect":"ok","link":"https://elsewhere.test/x"},{"do":"","expect":"dropped"}]`)
	want, _, err := cleanSteps(r.App, steps)
	if err != nil {
		t.Fatal(err)
	}
	e.c.saveSteps(context.Background(), r, steps)
	if got := e.check(7).Steps; got != want {
		t.Errorf("saveSteps saved\n%s\ncleanSteps gave\n%s", got, want)
	}
	if !strings.Contains(want, `"owner":"owner"`) || strings.Contains(want, "elsewhere") || !strings.Contains(want, "Open the page now") {
		t.Errorf("cleanSteps output: %s", want)
	}
}

// --- docs ---

func TestRunningDocsCoverRewriteChecks(t *testing.T) {
	b, err := os.ReadFile("../../docs/running.md")
	if err != nil {
		t.Fatal(err)
	}
	doc := string(b)
	for _, want := range []string{"rewrite-checks", "-confirm", "steps-rewritten", "steps-not-needed", "steps-folded"} {
		if !strings.Contains(doc, want) {
			t.Errorf("docs/running.md doesn't mention %s", want)
		}
	}
}

// R17: a hold (here a refused sign-in) in the rewrite run waits for the retry like a limit does, then
// carries on; no failure is reported and nothing is posted.
func TestRewriteWaitsOutAHold(t *testing.T) {
	e := newRW(t)
	e.seed(8, legacyOne, runlog.CheckPending)
	e.seed(9, legacyOne, runlog.CheckPending)
	hit := false
	e.answer = func(key string, o claude.Opts) (*claude.Result, error) {
		if key == "t-8" && !hit {
			hit = true
			return &claude.Result{IsError: true, Result: "Please run /login"}, fmt.Errorf("claude run ended with an error (subtype success): Please run /login")
		}
		return defaultAnswer(key, o)
	}
	var mu sync.Mutex
	var waited []time.Duration
	e.c.after = func(d time.Duration) <-chan time.Time {
		mu.Lock()
		waited = append(waited, d)
		mu.Unlock()
		e.clk.set(e.clk.now().Add(d)) // the retry is due when the wait ends
		ch := make(chan time.Time, 1)
		ch <- time.Now()
		return ch
	}
	out := e.rewrite(false)
	if len(waited) != 1 || waited[0] != 10*time.Minute {
		t.Errorf("waits = %v, want [10m]", waited)
	}
	if got := e.runs(); fmt.Sprint(got) != "[t-9 t-8 t-8]" {
		t.Errorf("runs = %v: the hold should repeat the same request and keep the earlier one", got)
	}
	if has(out, "the run failed") || has(out, "failed") {
		t.Errorf("a hold isn't a failure:\n%s", out)
	}
	if p := e.fs.snapshot(); len(p) != 0 {
		t.Errorf("posts: %v", p)
	}
}
