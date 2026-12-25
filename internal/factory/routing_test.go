package factory

// Acceptance tests for change 2026-12-24 (agree the web address): unit level. R-numbers refer to
// requirements.md in that change folder.

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/Phil-Win/software-factory/internal/config"
)

func shopApp(live ...string) *config.App {
	app := &config.App{Key: "shop", Name: "Widget Shop", Repos: []config.Repo{{Name: "shop-api"}, {Name: "shop-web"}}}
	for i, u := range live {
		app.Repos[i].LiveURL = u
	}
	return app
}

func containsAll(t *testing.T, label, s string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(s, w) {
			t.Errorf("%s: missing %q in:\n%s", label, w, s)
		}
	}
}

// R11: unset base_domain gives no address instruction. R10: nothing to say when every repo has an address.
func TestRoutingPromptOff(t *testing.T) {
	if got := routingPrompt(&config.Config{}, shopApp()); got != "" {
		t.Errorf("R11: base_domain unset: want no prompt, got:\n%s", got)
	}
	cfg := &config.Config{BaseDomain: "example.com"}
	if got := routingPrompt(cfg, shopApp("https://a.example.com", "https://b.example.com")); got != "" {
		t.Errorf("R10: every repo has live_url: want no prompt, got:\n%s", got)
	}
}

// R3, R4, R5, R6, R7, R9: the prompt for an app with a repo that has no address yet.
func TestRoutingPromptOn(t *testing.T) {
	cfg := &config.Config{BaseDomain: "example.com"}
	p := routingPrompt(cfg, shopApp("https://shop-api.example.com"))
	containsAll(t, "R3 prompt", p, "widget-shop.example.com", "only you, with Google sign-in", "public", "defaults", "5", "example.com")
	containsAll(t, "R4 prompt", p, "-api")
	containsAll(t, "R2 prompt: the repo with live_url is listed as addressed", p, "shop-api: https://shop-api.example.com", "shop-web")
	containsAll(t, "R6 prompt", p, "requirement", "setting")
	containsAll(t, "R7 prompt", p, "routing", "host_ip")
	containsAll(t, "R9 prompt", p, "DNS", "Cloudflare")
	containsAll(t, "R5 prompt", p, "valid host")
	// R10: the question is conditional on a new app or site, or a first address.
	if l := strings.ToLower(p); !strings.Contains(l, "only when") {
		t.Errorf("R10: prompt should make the question conditional (\"only when\"):\n%s", p)
	}
	// R12: engine code only ever shows example.com. (The name is split so a grep of this public repo
	// for the real domain finds nothing.)
	if strings.Contains(p, "futuregadget"+"labs") {
		t.Errorf("R12: real domain in prompt")
	}
}

func TestCleanRouting(t *testing.T) {
	app := shopApp("", "https://shop-web.example.com")
	good := routeEntry{Address: "widget-shop.example.com", Repo: "shop-api", Access: "google", Port: "8080", HealthPath: "/healthz",
		Settings: []string{"PUBLIC_URL"}, HostIP: "192.0.2.10"}
	t.Run("kept as is", func(t *testing.T) {
		got := cleanRouting(app, []routeEntry{good})
		if !reflect.DeepEqual(got, []routeEntry{good}) {
			t.Errorf("got %+v", got)
		}
	})
	t.Run("address normalised (R5)", func(t *testing.T) {
		e := good
		e.Address = " https://Tools.Example.com/ "
		got := cleanRouting(app, []routeEntry{e})
		if len(got) != 1 || got[0].Address != "tools.example.com" {
			t.Errorf("got %+v", got)
		}
	})
	t.Run("dropped", func(t *testing.T) {
		bad := func(f func(*routeEntry)) routeEntry { e := good; f(&e); return e }
		in := []routeEntry{
			bad(func(e *routeEntry) { e.Address = "not a host" }),
			bad(func(e *routeEntry) { e.Address = "nodots" }),
			bad(func(e *routeEntry) { e.Repo = "elsewhere" }),                  // not in the app
			bad(func(e *routeEntry) { e.Repo = "shop-web" }),                   // R2/R10: has live_url
			bad(func(e *routeEntry) { e.Address = "widget-shop.example.com" }), // keep one
		}
		got := cleanRouting(app, in)
		if len(got) != 1 || got[0].Repo != "shop-api" {
			t.Errorf("want only the last entry, got %+v", got)
		}
	})
	t.Run("duplicates by address", func(t *testing.T) {
		got := cleanRouting(app, []routeEntry{good, good})
		if len(got) != 1 {
			t.Errorf("got %+v", got)
		}
	})
	t.Run("access normalised", func(t *testing.T) {
		a, b := good, good
		a.Access, b.Access = "PUBLIC", "whatever"
		b.Address = "b.example.com"
		a.Access = "public"
		got := cleanRouting(app, []routeEntry{a, b})
		if len(got) != 2 || got[0].Access != "public" || got[1].Access != "google" {
			t.Errorf("got %+v", got)
		}
	})
	t.Run("bad values cleared, never the entry", func(t *testing.T) {
		e := good
		e.Port, e.HealthPath, e.Settings, e.HostIP = "99999", "healthz now", []string{"PUBLIC_URL", "bad name", "TOKEN=abc123", "OK_2"}, "not an ip!"
		got := cleanRouting(app, []routeEntry{e})
		if len(got) != 1 {
			t.Fatalf("got %+v", got)
		}
		g := got[0]
		if g.Port != "" || g.HealthPath != "" || g.HostIP != "" || !reflect.DeepEqual(g.Settings, []string{"PUBLIC_URL", "OK_2"}) {
			t.Errorf("got %+v", g)
		}
		e.Port = "0"
		if got := cleanRouting(app, []routeEntry{e}); got[0].Port != "" {
			t.Errorf("port 0 kept: %+v", got[0])
		}
	})
	t.Run("host IP may be a host name", func(t *testing.T) {
		e := good
		e.HostIP = "homelab.example.com"
		if got := cleanRouting(app, []routeEntry{e}); len(got) != 1 || got[0].HostIP != "homelab.example.com" {
			t.Errorf("got %+v", got)
		}
	})
	t.Run("static site clears port and path", func(t *testing.T) {
		e := good
		e.StaticSite = true
		got := cleanRouting(app, []routeEntry{e})
		if len(got) != 1 || got[0].Port != "" || got[0].HealthPath != "" {
			t.Errorf("got %+v", got)
		}
	})
	t.Run("empty fields are fine (R7)", func(t *testing.T) {
		got := cleanRouting(app, []routeEntry{{Address: "widget-shop.example.com", Repo: "shop-api"}})
		if len(got) != 1 || got[0].Port != "" || got[0].HealthPath != "" || len(got[0].Settings) != 0 || got[0].Access != "google" {
			t.Errorf("got %+v", got)
		}
	})
	t.Run("nil in, nothing out", func(t *testing.T) {
		if got := cleanRouting(app, nil); len(got) != 0 {
			t.Errorf("got %+v", got)
		}
	})
}

// R7: the final check fills in what was built, and nothing Phil confirmed changes.
func TestMergeRouting(t *testing.T) {
	saved := []routeEntry{
		{Address: "widget-shop.example.com", Repo: "shop-web", Access: "public"},
		{Address: "widget-shop-api.example.com", Repo: "shop-api", Access: "google", HostIP: "192.0.2.10"},
	}
	built := []routeEntry{
		{Address: "widget-shop.example.com", Repo: "other", Access: "google", Port: "3000", HealthPath: "/", Settings: []string{"PUBLIC_URL"}, StaticSite: false, GoogleSignIn: true},
		{Address: "widget-shop-api.example.com", Port: "8080", HealthPath: "/healthz", Settings: []string{"API_URL"}},
		{Address: "unknown.example.com", Port: "1"},
	}
	got := mergeRouting(saved, built)
	if len(got) != 2 {
		t.Fatalf("ignores unknown addresses: %+v", got)
	}
	if g := got[0]; g.Repo != "shop-web" || g.Access != "public" || g.Port != "3000" || g.HealthPath != "/" || !g.GoogleSignIn ||
		!reflect.DeepEqual(g.Settings, []string{"PUBLIC_URL"}) {
		t.Errorf("first: %+v", g)
	}
	if g := got[1]; g.Port != "8080" || g.HealthPath != "/healthz" || g.HostIP != "192.0.2.10" || g.Access != "google" ||
		!reflect.DeepEqual(g.Settings, []string{"API_URL"}) {
		t.Errorf("second (empty built host_ip keeps the saved one): %+v", g)
	}
	// An empty value from the check doesn't erase what's known.
	got = mergeRouting([]routeEntry{{Address: "a.example.com", Repo: "r", Port: "80", HealthPath: "/h"}}, []routeEntry{{Address: "a.example.com"}})
	if got[0].Port != "80" || got[0].HealthPath != "/h" {
		t.Errorf("empty built value erased saved: %+v", got[0])
	}
}

// R8: the hand-off message.
func TestRoutingNote(t *testing.T) {
	full := routeEntry{Address: "widget-shop.example.com", Repo: "widget-shop-web", Access: "google", Port: "8080", HealthPath: "/healthz",
		Settings: []string{"PUBLIC_URL", "OAUTH_REDIRECT_URL"}, GoogleSignIn: true, HostIP: "192.0.2.10"}
	t.Run("everything known", func(t *testing.T) {
		n := routingNote(full)
		containsAll(t, "R8", n, "Admin: route the address", "```", "Address: widget-shop.example.com", "App port: 8080",
			"Health check path: /healthz", "Who may open it: only the owner, with Google sign-in",
			"Settings that need the address: PUBLIC_URL, OAUTH_REDIRECT_URL",
			"authorized domains: yes", "Host IP: 192.0.2.10", "widget-shop-web",
			"live_url: https://widget-shop.example.com", "doesn't change DNS, Cloudflare, hosts or sign-in settings")
		if strings.Contains(n, "admin to fill in") || strings.Contains(n, "n/a (static site)") {
			t.Errorf("nothing should be unknown:\n%s", n)
		}
	})
	t.Run("unknowns", func(t *testing.T) {
		n := routingNote(routeEntry{Address: "widget-shop.example.com", Repo: "widget-shop-web", Access: "google"})
		containsAll(t, "R8 unknowns", n, "App port: admin to fill in", "Health check path: admin to fill in",
			"Settings that need the address: admin to fill in", "Host IP: admin to fill in", "authorized domains: no")
	})
	t.Run("static site", func(t *testing.T) {
		e := full
		e.StaticSite, e.Port, e.HealthPath = true, "", ""
		containsAll(t, "R8 static", routingNote(e), "App port: n/a (static site)", "Health check path: n/a (static site)")
	})
	t.Run("public", func(t *testing.T) {
		e := full
		e.Access = "public"
		n := routingNote(e)
		containsAll(t, "R8 public", n, "Who may open it: public", "authorized domains: no")
		if strings.Contains(n, "only the owner") {
			t.Errorf("public note mentions the owner only:\n%s", n)
		}
	})
	t.Run("google access but the app has no sign-in", func(t *testing.T) {
		e := full
		e.GoogleSignIn = false
		containsAll(t, "R8", routingNote(e), "authorized domains: no")
	})
}

// R6/R7: the final check and the engineer are told about the saved block.
func TestRoutingCheckAndEngineerPrompts(t *testing.T) {
	es := []routeEntry{{Address: "widget-shop.example.com", Repo: "shop-web", Access: "google"}}
	containsAll(t, "R7 check prompt", routingCheckPrompt(es), "widget-shop.example.com", "routing", "port", "health")
	containsAll(t, "R6 engineer note", routingEngineerNote(es), "widget-shop.example.com", "setting", "hardcoded")
}

// R9, R12: no network or provider code for routing, and only example.com in the engine's files.
func TestRoutingHasNoNetworkCode(t *testing.T) {
	b, err := os.ReadFile("routing.go")
	if err != nil {
		t.Fatalf("R9: routing.go: %v", err)
	}
	src := string(b)
	for _, bad := range []string{`"net/http"`, `"os/exec"`, "api.cloudflare.com"} {
		if strings.Contains(src, bad) {
			t.Errorf("R9: routing.go contains %s", bad)
		}
	}
	// No engine file calls Cloudflare or a DNS API.
	files, _ := filepath.Glob("*.go")
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, _ := os.ReadFile(f)
		for _, bad := range []string{"api.cloudflare.com", "cloudflared ", "dns.google"} {
			if strings.Contains(string(b), bad) {
				t.Errorf("R9: %s contains %s", f, bad)
			}
		}
	}
}

// R13: the docs and example config describe the feature.
func TestRunningDocsCoverBaseDomain(t *testing.T) {
	b, err := os.ReadFile("../../docs/running.md")
	if err != nil {
		t.Fatal(err)
	}
	doc := string(b)
	for _, want := range []string{"base_domain", "live_url", "Admin: route the address", "routing", "example.com"} {
		if !strings.Contains(doc, want) {
			t.Errorf("R13: docs/running.md doesn't mention %s", want)
		}
	}
}
