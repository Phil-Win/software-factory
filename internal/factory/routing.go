package factory

// Web addresses. With base_domain set in the suite config, the business analyst agrees a web
// address for a new app or site (or a repo's first address) and who may open it, and returns a
// routing block with it. The block is saved in the run log, the final check fills in what was built
// (port, health path, setting names), and once every PR has merged the factory posts one
// "Admin: route the address" message per address for the homelab admin. The factory itself never
// changes DNS, tunnels, hosts or sign-in settings: the hand-off only describes them.

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/Phil-Win/software-factory/internal/config"
)

// routeEntry is one agreed address: what the admin needs to route it.
type routeEntry struct {
	Address      string   `json:"address"`        // host name, e.g. widget-shop.example.com
	Repo         string   `json:"repo"`           // repo folder name in the app
	Access       string   `json:"access"`         // accessGoogle or accessPublic
	Port         string   `json:"port"`           // "" when unknown
	HealthPath   string   `json:"health_path"`    // "" when unknown
	Settings     []string `json:"settings"`       // names of the settings that hold the address; empty when unknown
	StaticSite   bool     `json:"static_site"`    // a static site has no port or health path
	GoogleSignIn bool     `json:"google_sign_in"` // the app itself does Google sign-in
	HostIP       string   `json:"host_ip"`        // only when the owner gave one; "" otherwise
}

const (
	accessGoogle = "google" // only the owner, with Google sign-in (the default)
	accessPublic = "public"
)

// routingItemSchema is one routeEntry in the analyst's structured output.
const routingItemSchema = `{"type":"object","properties":{
  "address":{"type":"string","description":"The host name, e.g. widget-shop.example.com: no scheme, path or port."},
  "repo":{"type":"string","description":"The repo folder name it serves."},
  "access":{"type":"string","enum":["google","public"],"description":"google: only the owner, with Google sign-in. public: anyone."},
  "port":{"type":"string","description":"The port the app listens on, digits only. Empty if unknown or a static site."},
  "health_path":{"type":"string","description":"The health check path, e.g. /healthz. Empty if unknown or a static site."},
  "settings":{"type":"array","items":{"type":"string"},"description":"Names (never values) of the settings that hold the address. Empty if unknown."},
  "static_site":{"type":"boolean","description":"True for a static site (no port or health check)."},
  "google_sign_in":{"type":"boolean","description":"True if the app itself does Google sign-in."},
  "host_ip":{"type":"string","description":"The host IP, only if the owner gave one in the thread. Otherwise empty."}},
  "required":["address","repo","access","port","health_path","settings","static_site","google_sign_in","host_ip"]}`

// withRouting adds an optional routing property to a role's schema; the schema without it is left
// as it is, so suites without base_domain run with exactly the schema they had.
func withRouting(schema, description string) string {
	i := strings.LastIndex(schema, "},\n\"required\":")
	if i < 0 {
		panic("withRouting: schema has no top-level required list")
	}
	prop := fmt.Sprintf(",\n\"routing\":{\"type\":\"array\",\"description\":%q,\"items\":%s}", description, routingItemSchema)
	return schema[:i] + prop + schema[i:]
}

var (
	schemaBARouting = withRouting(schemaBA, "When ready and this request agrees new web addresses (see \"Web addresses\"): one entry per "+
		"address, unknown values empty. Otherwise empty.")
	schemaBACheckRouting = withRouting(schemaBACheck, "The saved routing block, updated from what was built: the same addresses, "+
		"with port, health path, setting names, static site, Google sign-in and host IP filled in where the change shows them.")
)

// routingPrompt is the "Web addresses" section of the business analyst's system prompt: empty when
// base_domain is unset or every repo in the app already has an address (live_url).
func routingPrompt(cfg *config.Config, app *config.App) string {
	if cfg == nil || cfg.BaseDomain == "" || app == nil {
		return ""
	}
	var have, none []string
	for _, r := range app.Repos {
		if r.LiveURL != "" {
			have = append(have, r.Name+": "+r.LiveURL)
		} else {
			none = append(none, r.Name)
		}
	}
	if len(none) == 0 {
		return ""
	}
	base := cfg.BaseDomain
	name := Slugify(app.Name)
	var b strings.Builder
	fmt.Fprintf(&b, "\n## Web addresses\n\nThis suite's base domain is `%s`. ", base)
	if len(have) > 0 {
		fmt.Fprintf(&b, "Repos that already have an address (never ask about these): %s. ", strings.Join(have, "; "))
	}
	fmt.Fprintf(&b, "Repos without one: %s.\n\n", strings.Join(none, ", "))
	fmt.Fprintf(&b, "Ask about a web address only when this request creates a new app or site, or gives one of the repos "+
		"without an address its first web address. For any other request don't ask, and leave `routing` empty.\n\n"+
		"When it does:\n"+
		"- Suggest `<name>.%[1]s` for each web-facing repo, where `<name>` is the new app's or site's short name in lowercase "+
		"words joined by hyphens (for this app: `%[2]s.%[1]s`). An app with an API and a UI gets one address per web-facing "+
		"repo, e.g. `%[2]s.%[1]s` for the UI and `%[2]s-api.%[1]s` for the API. Repos that aren't web-facing get none.\n"+
		"- Ask who may open it: \"only you, with Google sign-in\" (the default) or \"public\".\n"+
		"- Put both in the same numbered questions as any others; they count toward the 5-question limit. Replying "+
		"\"defaults\" accepts the suggested addresses and Google sign-in.\n"+
		"- Phil may reply with a different address: use it as given. If it isn't a valid host name (like `tools.%[1]s`: "+
		"no scheme, path, port or spaces), ask again.\n"+
		"- Write the confirmed addresses and access into a dedicated requirement with acceptance criteria, including that "+
		"the app reads its address from a named setting, set per environment and never hardcoded.\n"+
		"- With `ready`, return `routing`: one entry per address with its repo and access. Fill in the port, health check "+
		"path, setting names, static site and Google sign-in only if you know them, and `host_ip` only if Phil gave one in "+
		"the thread; leave anything unknown empty. The final check fills in the rest from what was built.\n"+
		"- The factory never creates or changes DNS, Cloudflare, host or sign-in provider settings: after the merge it posts "+
		"a hand-off describing them for the admin. Don't write requirements that change them.\n", base, name)
	return b.String()
}

var (
	settingName  = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.-]*$`)
	schemePrefix = regexp.MustCompile(`(?i)^https?://`)
	badPathChars = "<>|`*\"'"
)

// maxRouteItems caps the hand-offs one request can post.
const maxRouteItems = 10

// normAddress trims an address, drops an http(s):// prefix and a trailing slash, and lower-cases
// it; "" if what's left isn't a host name.
func normAddress(s string) string {
	s = strings.TrimSuffix(schemePrefix.ReplaceAllString(strings.TrimSpace(s), ""), "/")
	s = strings.ToLower(s)
	if !config.ValidHost(s) {
		return ""
	}
	return s
}

// cleanFields keeps only values that are safe and well formed: an unknown or malformed value is
// cleared, never posted.
func cleanFields(e routeEntry) routeEntry {
	e.Repo = strings.TrimSpace(e.Repo)
	if strings.EqualFold(strings.TrimSpace(e.Access), accessPublic) {
		e.Access = accessPublic
	} else {
		e.Access = accessGoogle
	}
	e.Port = strings.TrimSpace(e.Port)
	if n, err := strconv.Atoi(e.Port); err != nil || n < 1 || n > 65535 {
		e.Port = ""
	} else {
		e.Port = strconv.Itoa(n)
	}
	e.HealthPath = strings.TrimSpace(e.HealthPath)
	if !strings.HasPrefix(e.HealthPath, "/") || strings.ContainsFunc(e.HealthPath, func(r rune) bool {
		return r <= ' ' || strings.ContainsRune(badPathChars, r)
	}) {
		e.HealthPath = ""
	}
	var settings []string
	for _, s := range e.Settings {
		if s = strings.TrimSpace(s); settingName.MatchString(s) && !slices.Contains(settings, s) {
			settings = append(settings, s)
		}
	}
	e.Settings = settings
	e.HostIP = strings.TrimSpace(e.HostIP)
	if net.ParseIP(e.HostIP) == nil && !config.ValidHost(e.HostIP) {
		e.HostIP = ""
	}
	if e.StaticSite {
		e.Port, e.HealthPath = "", ""
	}
	return e
}

// cleanRouting is the analyst's routing block made safe to save: each address normalised, and
// entries dropped when the address isn't a host name, the repo isn't in the app, the repo already
// has an address (live_url), or the address repeats one before it.
func cleanRouting(app *config.App, in []routeEntry) []routeEntry {
	var out []routeEntry
	seen := map[string]bool{}
	for _, e := range in {
		addr := normAddress(e.Address)
		if addr == "" || seen[addr] || len(out) >= maxRouteItems {
			continue
		}
		e = cleanFields(e)
		repo := repoNamed(app, e.Repo)
		if repo == nil || repo.LiveURL != "" {
			continue
		}
		e.Address = addr
		seen[addr] = true
		out = append(out, e)
	}
	return out
}

func repoNamed(app *config.App, name string) *config.Repo {
	if app == nil {
		return nil
	}
	for i := range app.Repos {
		if app.Repos[i].Name == name {
			return &app.Repos[i]
		}
	}
	return nil
}

// cleanBuilt is the final check's routing block with each entry's fields cleaned; entries without
// a host name are dropped. Repos aren't checked: mergeRouting keeps the saved ones.
func cleanBuilt(in []routeEntry) []routeEntry {
	var out []routeEntry
	for _, e := range in {
		if addr := normAddress(e.Address); addr != "" {
			e = cleanFields(e)
			e.Address = addr
			out = append(out, e)
		}
	}
	return out
}

// mergeRouting fills the saved (confirmed) entries in from what the final check found was built.
// Address, repo and access stay as confirmed; an empty value from the check keeps the saved one;
// entries for other addresses are ignored.
func mergeRouting(saved, built []routeEntry) []routeEntry {
	out := make([]routeEntry, 0, len(saved))
	for _, s := range saved {
		for _, b := range built {
			if !strings.EqualFold(b.Address, s.Address) {
				continue
			}
			if b.Port != "" {
				s.Port = b.Port
			}
			if b.HealthPath != "" {
				s.HealthPath = b.HealthPath
			}
			if len(b.Settings) > 0 {
				s.Settings = b.Settings
			}
			if b.HostIP != "" {
				s.HostIP = b.HostIP
			}
			s.StaticSite, s.GoogleSignIn = b.StaticSite, b.GoogleSignIn
			break
		}
		if s.StaticSite {
			s.Port, s.HealthPath = "", ""
		}
		out = append(out, s)
	}
	return out
}

// saveRouting saves a request's routing block, replacing an earlier one.
func (c *Coordinator) saveRouting(r *Request, entries []routeEntry) {
	if entries == nil {
		entries = []routeEntry{}
	}
	b, err := json.Marshal(entries)
	if err == nil {
		err = c.log.SetRouting(r.App.IssueRepo, r.Issue, string(b))
	}
	if err != nil {
		log.Printf("%s: saving the routing block: %v", r.Key(), err)
	}
}

// routing returns a request's saved routing block (nil when there's none).
func (c *Coordinator) routing(r *Request) []routeEntry {
	s, err := c.log.Routing(r.App.IssueRepo, r.Issue)
	if err != nil {
		log.Printf("%s: reading the routing block: %v", r.Key(), err)
		return nil
	}
	if s == "" {
		return nil
	}
	var es []routeEntry
	if err := json.Unmarshal([]byte(s), &es); err != nil {
		log.Printf("%s: reading the routing block: %v", r.Key(), err)
		return nil
	}
	return es
}

const toFill = "admin to fill in"
const notStatic = "n/a (static site)"

// routingNote is the "Admin: route the address" message for one address: a block to paste to the
// homelab admin, and a line telling the owner to add live_url once it's routed.
func routingNote(e routeEntry) string {
	or := func(v string) string {
		if e.StaticSite {
			return notStatic
		}
		if v == "" {
			return toFill
		}
		return v
	}
	who := "only the owner, with Google sign-in"
	if e.Access == accessPublic {
		who = "public"
	}
	settings := toFill
	if len(e.Settings) > 0 {
		settings = strings.Join(e.Settings, ", ")
	}
	authorized := "no"
	if e.Access != accessPublic && e.GoogleSignIn {
		authorized = "yes"
	}
	host := e.HostIP
	if host == "" {
		host = toFill
	}
	var b strings.Builder
	fmt.Fprintf(&b, ":globe_with_meridians: *Admin: route the address* `%s` (%s). Paste this to the homelab admin:\n", e.Address, e.Repo)
	fmt.Fprintf(&b, "```Route %s to the %s app.\n", e.Address, e.Repo)
	fmt.Fprintf(&b, "- Address: %s\n", e.Address)
	fmt.Fprintf(&b, "- App port: %s\n", or(e.Port))
	fmt.Fprintf(&b, "- Health check path: %s\n", or(e.HealthPath))
	fmt.Fprintf(&b, "- Who may open it: %s\n", who)
	fmt.Fprintf(&b, "- Settings that need the address: %s\n", settings)
	fmt.Fprintf(&b, "- Add to the sign-in provider's authorized domains: %s\n", authorized)
	fmt.Fprintf(&b, "- Host IP: %s\n", host)
	b.WriteString("The factory doesn't change DNS, Cloudflare, hosts or sign-in settings: set these up yourself.```\n")
	fmt.Fprintf(&b, "Once it's routed, add `live_url: https://%s` to the %s repo in the suite config.", e.Address, e.Repo)
	return b.String()
}

// routingCheckPrompt asks the final check to fill the saved routing block in from what was built.
func routingCheckPrompt(entries []routeEntry) string {
	b, _ := json.Marshal(entries)
	return "\n\nThis request agreed these web addresses (the saved routing block):\n```" + string(b) + "```\n" +
		"Return `routing` with the same entries, updated from the change: the port each app listens on, its health check " +
		"path, the names of the settings that hold the address, whether it's a static site, and whether the app itself does " +
		"Google sign-in. Keep each address, repo and access as they are. Leave a value empty if the change doesn't show it."
}

// routingEngineerNote tells the engineer which addresses the request agreed.
func routingEngineerNote(entries []routeEntry) string {
	var addrs []string
	for _, e := range entries {
		addrs = append(addrs, fmt.Sprintf("`%s` (%s, %s)", e.Address, e.Repo, map[bool]string{true: "public", false: "only the owner, with Google sign-in"}[e.Access == accessPublic]))
	}
	return "\nWeb addresses agreed for this request: " + strings.Join(addrs, "; ") + ". The spec names the setting each app " +
		"reads its address from, set per environment and never hardcoded. The factory doesn't route them: the admin does, " +
		"after the merge.\n"
}

// routingHandoff posts the "Admin: route the address" messages once every PR has merged: one per
// saved address, only with base_domain set, and only the first time.
func (c *Coordinator) routingHandoff(ctx context.Context, r *Request) {
	if c.cfg.BaseDomain == "" {
		return
	}
	es := c.routing(r)
	if len(es) == 0 {
		return
	}
	if ok, err := c.log.MarkRoutingPosted(r.App.IssueRepo, r.Issue); err != nil || !ok {
		if err != nil {
			log.Printf("%s: marking the routing hand-off: %v", r.Key(), err)
		}
		return
	}
	for _, e := range es {
		c.say(ctx, r, "", routingNote(e))
	}
}
