package factory

// Acceptance tests for change 2026-12-24 (agree the web address): end to end, with the fake gh,
// fake Claude runner and fake Slack. R-numbers refer to requirements.md in that change folder.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Phil-Win/software-factory/internal/claude"
	"github.com/Phil-Win/software-factory/internal/config"
	"github.com/Phil-Win/software-factory/internal/slackbot"
)

const handoff = "Admin: route the address"

// routeRunner is a fake analyst/tester/engineer that records what the analyst was given.
type routeRunner struct {
	mu        sync.Mutex
	ask       bool         // first BA run asks questions
	routing   []routeEntry // what the BA returns with ready
	check     []routeEntry // what the final check returns
	baSchemas []string
	baSystems []string
	baCalls   int
	repos     []string // repos the engineer writes feature.txt into
}

func (rr *routeRunner) run(o claude.Opts) (*claude.Result, error) {
	switch o.Schema {
	case schemaBA, schemaBARouting:
		rr.mu.Lock()
		rr.baCalls++
		n := rr.baCalls
		rr.baSchemas = append(rr.baSchemas, o.Schema)
		rr.baSystems = append(rr.baSystems, o.SystemPrompt)
		rr.mu.Unlock()
		if rr.ask && n == 1 {
			return result(RoleBA, baOut{Status: "questions", Message: "1. Address? 2. Who may open it?", Title: "Site"}), nil
		}
		return result(RoleBA, baOut{Status: "ready", Message: "- site", Title: "Site", Kind: "feature", EstimateHours: 2,
			Requirements: "# Site\n\nR1. There is a feature file.", Routing: rr.routing}), nil
	case schemaTester:
		return result(RoleTester, testerOut{Status: "ready", Summary: "1 test", Commands: []TestCommand{{Repo: "app1", Command: "test -f feature.txt"}}}), nil
	case schemaEngineer:
		if strings.Contains(o.Prompt, "Now build it") {
			writeNothingToDo(o)
			for _, r := range rr.repos {
				os.WriteFile(filepath.Join(o.Dir, r, "feature.txt"), []byte("done\n"), 0o644)
			}
		}
		return result(RoleEngineer, engOut{Status: "ready", Summary: "did it"}), nil
	case schemaBACheck, schemaBACheckRouting:
		return result(RoleBA, baCheckOut{Status: "pass", Notes: "R1 met", EstimateHours: 2, Reasoning: "x", Routing: rr.check}), nil
	}
	return nil, fmt.Errorf("unexpected schema %q", o.Schema)
}

func (rr *routeRunner) schemas() []string {
	rr.mu.Lock()
	defer rr.mu.Unlock()
	return append([]string{}, rr.baSchemas...)
}

func (rr *routeRunner) systems() []string {
	rr.mu.Lock()
	defer rr.mu.Unlock()
	return append([]string{}, rr.baSystems...)
}

// routeFlow sets up a flow for app "Widget Shop" with base_domain set (or not), then lets tweak
// change the config before the factory starts.
func routeFlow(t *testing.T, rr *routeRunner, baseDomain string, tweak func(e *flowEnv)) *flowEnv {
	t.Helper()
	if rr.repos == nil {
		rr.repos = []string{"app1"}
	}
	e := newFlow(t, nil, rr.run)
	e.cfg.Apps[0].Name = "Widget Shop"
	e.cfg.BaseDomain = baseDomain
	if tweak != nil {
		tweak(e)
	}
	e.start()
	return e
}

// ship runs a request to its merge and returns once the "Merged." message is in the thread.
func (e *flowEnv) ship(text string, reply string) {
	e.t.Helper()
	e.c.NewRequest("C1", "U1", "100.1", text)
	if reply != "" {
		e.waitPost("questions", inThread("100.1", "Who may open it"))
		e.c.Reply("C1", "100.1", "U1", "100.2", reply)
	}
	e.waitPost("requirements gate", inThread("100.1", "Requirements ready"))
	e.c.Action(actApprove, "o/app1#7", "U1", "C1", "100.1")
	e.waitPost("PR ready", inThread("100.1", "PR ready"))
	e.c.enqueue(job{kind: "poll"})
	e.waitPost("merged", inThread("100.1", ":rocket: Merged."))
}

func isHandoff(m slackbot.Message) bool { return strings.Contains(m.Text, handoff) }

// settle gives a (wrongly) pending post time to appear before a test says there is none.
func settle() { time.Sleep(400 * time.Millisecond) }

func entry(addr string) routeEntry {
	return routeEntry{Address: addr, Repo: "app1", Access: "google"}
}

// R3, R6, R7, R8: a new app, "defaults": the analyst is asked for an address, the routing block is saved,
// the final check fills in port and health path, and one hand-off is posted after merge.
func TestRoutingNewAppDefaults(t *testing.T) {
	rr := &routeRunner{ask: true,
		routing: []routeEntry{entry("widget-shop.example.com")},
		check:   []routeEntry{{Address: "widget-shop.example.com", Port: "8080", HealthPath: "/healthz", Settings: []string{"PUBLIC_URL"}, GoogleSignIn: true}}}
	e := routeFlow(t, rr, "example.com", nil)
	e.ship("Build a widget shop site", "defaults")

	for _, s := range rr.schemas() {
		if s != schemaBARouting {
			t.Errorf("R7: analyst ran with the plain schema while base_domain is set")
		}
	}
	for _, sys := range rr.systems() {
		containsAll(t, "R3: BA system prompt", sys, "widget-shop.example.com", "only you, with Google sign-in", "defaults")
	}
	// R7: saved with the request; the final check's port and health path are in the saved block.
	saved, err := e.rl.Routing("o/app1", 7)
	if err != nil || saved == "" {
		t.Fatalf("R7: nothing saved: %q %v", saved, err)
	}
	var es []routeEntry
	if err := json.Unmarshal([]byte(saved), &es); err != nil || len(es) != 1 || es[0].Port != "8080" || es[0].HealthPath != "/healthz" ||
		es[0].Address != "widget-shop.example.com" || es[0].Access != "google" {
		t.Fatalf("R7: saved block %s (%v)", saved, err)
	}

	m := e.waitPost("hand-off", isHandoff)
	containsAll(t, "R8", m.Text, "widget-shop.example.com", "8080", "/healthz", "PUBLIC_URL", "authorized domains: yes",
		"Host IP: admin to fill in", "live_url: https://widget-shop.example.com")
	if m.Channel != "C1" || m.ThreadTS != "100.1" {
		t.Errorf("R8: posted in %s/%s, want the request thread", m.Channel, m.ThreadTS)
	}
	settle()
	if n := e.count(isHandoff); n != 1 {
		t.Errorf("R8: %d hand-offs, want exactly 1:\n%s", n, e.dump())
	}
	if n := e.count(badPost); n != 0 {
		t.Errorf("warning posts:\n%s", e.dump())
	}
}

// R3 (existing repo, first address), R5 (custom address, public): the reply's address is used as given.
func TestRoutingCustomAddressPublic(t *testing.T) {
	custom := entry("tools.example.com")
	custom.Access = "public"
	rr := &routeRunner{ask: true, routing: []routeEntry{custom},
		check: []routeEntry{{Address: "tools.example.com", Port: "3000", HealthPath: "/", GoogleSignIn: true}}}
	e := routeFlow(t, rr, "example.com", nil)
	e.ship("Give the shop app its first web address", "use tools.example.com, public")

	// The reply reaches the analyst.
	e.waitCall("BA run with the custom reply", func(rc runCall) bool { return strings.Contains(rc.prompt, "use tools.example.com, public") })
	m := e.waitPost("hand-off", isHandoff)
	containsAll(t, "R5", m.Text, "tools.example.com", "Who may open it: public", "authorized domains: no")
	if strings.Contains(m.Text, "widget-shop.example.com") {
		t.Errorf("R5: the suggestion leaked into the custom hand-off:\n%s", m.Text)
	}
}

// R4, R8: an API repo and a UI repo: one hand-off per address.
func TestRoutingAPIAndUI(t *testing.T) {
	web := routeEntry{Address: "widget-shop.example.com", Repo: "web", Access: "google"}
	api := routeEntry{Address: "widget-shop-api.example.com", Repo: "app1", Access: "google"}
	rr := &routeRunner{ask: true, routing: []routeEntry{web, api}, repos: []string{"app1", "web"},
		check: []routeEntry{{Address: "widget-shop-api.example.com", Port: "8080", HealthPath: "/healthz"}, {Address: "widget-shop.example.com", StaticSite: true}}}
	e := routeFlow(t, rr, "example.com", func(e *flowEnv) {
		seedRepo(t, e.root, "web", false)
		e.cfg.Apps[0].Repos = append(e.cfg.Apps[0].Repos, config.Repo{Name: "web", Upstream: "o/web", Fork: "bot/web", Checks: []string{"true"}})
		b, err := os.ReadFile(filepath.Join(e.bin(), "gh"))
		if err != nil {
			t.Fatal(err)
		}
		script := strings.Replace(string(b), `"pr create") echo https://github.com/o/app1/pull/3 ;;`,
			`"pr create") case "$*" in *"--repo o/web "*) echo https://github.com/o/web/pull/4 ;; *) echo https://github.com/o/app1/pull/3 ;; esac ;;`, 1)
		os.WriteFile(filepath.Join(e.bin(), "gh"), []byte(script), 0o755)
	})
	e.ship("Build a widget shop with an API and a UI", "defaults")
	e.waitPost("first hand-off", func(m slackbot.Message) bool {
		return isHandoff(m) && strings.Contains(m.Text, "widget-shop-api.example.com")
	})
	e.waitPost("second hand-off", func(m slackbot.Message) bool {
		return isHandoff(m) && strings.Contains(m.Text, "Address: widget-shop.example.com")
	})
	settle()
	if n := e.count(isHandoff); n != 2 {
		t.Errorf("R4/R8: %d hand-offs, want 2:\n%s", n, e.dump())
	}
	p := e.waitPost("static", func(m slackbot.Message) bool {
		return isHandoff(m) && strings.Contains(m.Text, "Address: widget-shop.example.com")
	})
	containsAll(t, "R8 static site", p.Text, "n/a (static site)")
}

// R10: an ordinary change to an app whose repos all have live_url: no address section, the plain
// schema, and no hand-off even if the analyst returns routing.
func TestRoutingOrdinaryChangeToAddressedApp(t *testing.T) {
	rr := &routeRunner{routing: []routeEntry{entry("widget-shop.example.com")}}
	e := routeFlow(t, rr, "example.com", func(e *flowEnv) {
		e.cfg.Apps[0].Repos[0].LiveURL = "https://widget-shop.example.com"
	})
	e.ship("Add an export", "")
	for _, s := range rr.schemas() {
		if s != schemaBA {
			t.Errorf("R10: schema %q used, want the plain schemaBA", s)
		}
	}
	for _, sys := range rr.systems() {
		if strings.Contains(sys, "Web addresses") || strings.Contains(sys, "widget-shop.example.com") {
			t.Errorf("R10: the analyst was given an address section:\n%s", sys)
		}
	}
	settle()
	if n := e.count(isHandoff); n != 0 {
		t.Errorf("R10: %d hand-offs for an ordinary change:\n%s", n, e.dump())
	}
	if got, _ := e.rl.Routing("o/app1", 7); got != "" && got != "[]" {
		t.Errorf("R10: routing saved for an addressed repo: %s", got)
	}
}

// R11: no base_domain: original schema and prompt, a routing block is ignored and nothing is posted.
func TestRoutingNoBaseDomain(t *testing.T) {
	rr := &routeRunner{routing: []routeEntry{entry("widget-shop.example.com")},
		check: []routeEntry{{Address: "widget-shop.example.com", Port: "8080"}}}
	e := routeFlow(t, rr, "", nil)
	e.ship("Build a widget shop site", "")
	for _, s := range rr.schemas() {
		if s != schemaBA {
			t.Errorf("R11: schema %q used, want schemaBA", s)
		}
	}
	for _, sys := range rr.systems() {
		if strings.Contains(sys, "base domain") || strings.Contains(sys, "Web addresses") || strings.Contains(sys, "example.com") {
			t.Errorf("R11: address instruction in the prompt:\n%s", sys)
		}
	}
	settle()
	if n := e.count(isHandoff); n != 0 {
		t.Errorf("R11: %d hand-offs with base_domain unset:\n%s", n, e.dump())
	}
	if got, _ := e.rl.Routing("o/app1", 7); got != "" {
		t.Errorf("R11: routing saved with base_domain unset: %s", got)
	}
}

// R7, R8: a block saved before a restart is available at merge time, and a hand-off waits for the
// last PR and is posted only once.
func TestRoutingRestartAndHalfMerged(t *testing.T) {
	e := newFlow(t, []openIssue{recovered(4, "40.1", "Build a widget shop site", "pr")}, (&routeRunner{}).run)
	e.cfg.Apps[0].Name = "Widget Shop"
	e.cfg.BaseDomain = "example.com"
	b, _ := json.Marshal([]routeEntry{{Address: "widget-shop.example.com", Repo: "app1", Access: "google", Port: "8080", HealthPath: "/healthz"}})
	if err := e.rl.SetRouting("o/app1", 4, string(b)); err != nil {
		t.Fatal(err)
	}
	e.rl.AddPR("o/app1", 4, "https://github.com/o/app1/pull/3")
	e.rl.AddPR("o/app1", 4, "https://github.com/o/app1/pull/4")
	e.prState("3", "MERGED")
	e.prState("4", "OPEN")
	e.start()
	e.waitReq("40.1")

	e.c.enqueue(job{kind: "poll"})
	settle()
	if n := e.count(isHandoff); n != 0 {
		t.Fatalf("R8: hand-off posted with a PR still open:\n%s", e.dump())
	}
	e.prState("4", "MERGED")
	e.c.enqueue(job{kind: "poll"})
	m := e.waitPost("hand-off", isHandoff)
	containsAll(t, "R7 after restart", m.Text, "widget-shop.example.com", "8080", "/healthz")
	e.c.enqueue(job{kind: "poll"})
	settle()
	if n := e.count(isHandoff); n != 1 {
		t.Errorf("R8: %d hand-offs, want exactly 1", n)
	}
	// A second close (e.g. after a restart where closing the issue failed) posts nothing more.
	if r := e.c.lookup("C1", "40.1"); r != nil {
		e.c.closeMerged(e.ctx, r, time.Time{}, "")
		settle()
		if n := e.count(isHandoff); n != 1 {
			t.Errorf("R8: second close posted again: %d", n)
		}
	}
}

// R11 on the merge side: a block saved earlier is not posted when base_domain is unset.
func TestRoutingSavedButBaseDomainUnset(t *testing.T) {
	e := newFlow(t, []openIssue{recovered(4, "40.1", "Build a widget shop site", "pr")}, (&routeRunner{}).run)
	b, _ := json.Marshal([]routeEntry{entry("widget-shop.example.com")})
	e.rl.SetRouting("o/app1", 4, string(b))
	e.rl.AddPR("o/app1", 4, "https://github.com/o/app1/pull/3")
	e.prState("3", "MERGED")
	e.start()
	e.waitReq("40.1")
	e.c.enqueue(job{kind: "poll"})
	e.waitPost("merged", inThread("40.1", ":rocket: Merged."))
	settle()
	if n := e.count(isHandoff); n != 0 {
		t.Errorf("R11: hand-off with base_domain unset:\n%s", e.dump())
	}
}
