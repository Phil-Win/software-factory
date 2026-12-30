package factory

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Phil-Win/software-factory/internal/config"
	"github.com/Phil-Win/software-factory/internal/provider"
)

// roleNeeds is what each role needs from a provider, whatever the step (fixed in the engine). A
// step may need more: the data tools, or images (stepNeeds).
var roleNeeds = map[string][]provider.Capability{
	RoleBA:       {provider.ReadOnly, provider.Structured, provider.Resume},
	RoleEngineer: {provider.EditFiles, provider.Structured, provider.Resume},
	RoleTester:   {provider.EditFiles, provider.Structured, provider.Resume},
}

// Providers is the provider layer: the providers that are on, checked against the roles they're
// listed for, and which of them are at their usage limit.
type Providers struct {
	cfg    *config.Config
	byName map[string]provider.Provider

	mu      sync.Mutex
	limited map[string]time.Time // provider -> when it may be asked again (in memory)

	// Providers that stopped answering (sign-in, plan, outage), saved with the queue (persist.go), and
	// the retry back-off: the first try after holdFirst, doubling up to holdMax.
	held               map[string]*providerHold
	holdFirst, holdMax time.Duration

	// Usage windows (usage.go): per provider, per window, the last figure; written to usageDir/usage.json.
	usageMu      sync.Mutex
	usage        map[string]map[string]*usageWindow
	usageDir     string // <data_dir>/state; "" = no file (tests without a data folder)
	usageWritten string // the window states the file was last written with
	now          func() time.Time
}

// providerHold is a held provider: why, since when, how many retries failed and when it's tried next.
type providerHold struct {
	Provider string        `json:"provider"`
	Kind     provider.Kind `json:"kind"`
	Since    time.Time     `json:"since"`
	Attempts int           `json:"attempts"` // failed retries since the hold started
	NextTry  time.Time     `json:"next_try"`
}

// NewProviders builds the provider layer from the settings and the providers the engine has. It
// refuses a provider listed for a role it can't serve, naming the role, provider and capability.
func NewProviders(cfg *config.Config, available ...provider.Provider) (*Providers, error) {
	p := &Providers{cfg: cfg, byName: map[string]provider.Provider{}, limited: map[string]time.Time{},
		held: map[string]*providerHold{}, holdFirst: 10 * time.Minute, holdMax: 6 * time.Hour,
		usage: map[string]map[string]*usageWindow{}, now: time.Now}
	if cfg.DataDir != "" {
		p.usageDir = filepath.Join(cfg.DataDir, "state")
	}
	have := map[string]provider.Provider{}
	for _, a := range available {
		have[a.Name()] = a
	}
	var errs []string
	for name, a := range have {
		if cfg.ProviderOn(name) {
			p.byName[name] = a
		}
	}
	for _, name := range cfg.Providers {
		if have[name] == nil {
			errs = append(errs, fmt.Sprintf("providers: the engine has no provider %q", name))
		}
	}
	for _, role := range []string{RoleBA, RoleEngineer, RoleTester} {
		for _, e := range cfg.Entries(role) {
			pr := p.byName[e.Provider]
			if pr == nil {
				if have[e.Provider] == nil {
					errs = append(errs, fmt.Sprintf("role %s: the engine has no provider %q", role, e.Provider))
				} else {
					errs = append(errs, fmt.Sprintf("role %s: provider %q is not turned on", role, e.Provider))
				}
				continue
			}
			caps := pr.Caps()
			for _, need := range roleNeeds[role] {
				if !caps[need] {
					errs = append(errs, fmt.Sprintf("role %s: provider %q can't serve it (needs %q)", role, e.Provider, need))
				}
			}
		}
	}
	if len(errs) > 0 {
		sort.Strings(errs)
		return nil, fmt.Errorf("providers: %s", strings.Join(dedupe(errs), "; "))
	}
	if c := p.claude(); c != nil {
		c.SetUsageSink(p.recordUsage)
	}
	return p, nil
}

func dedupe(l []string) []string {
	var out []string
	for i, s := range l {
		if i == 0 || s != l[i-1] {
			out = append(out, s)
		}
	}
	return out
}

// On lists the providers that are turned on, claude first, then by name.
func (p *Providers) On() []provider.Provider {
	var names []string
	for n := range p.byName {
		names = append(names, n)
	}
	sortProviders(names)
	out := make([]provider.Provider, 0, len(names))
	for _, n := range names {
		out = append(out, p.byName[n])
	}
	return out
}

func sortProviders(names []string) {
	sort.Slice(names, func(i, j int) bool {
		if (names[i] == "claude") != (names[j] == "claude") {
			return names[i] == "claude"
		}
		return names[i] < names[j]
	})
}

func (p *Providers) get(name string) provider.Provider { return p.byName[name] }

// claude is the Claude provider, which is always on; nil when there's no provider layer (tests).
func (p *Providers) claude() *provider.Claude {
	if p == nil {
		return nil
	}
	c, _ := p.byName["claude"].(*provider.Claude)
	return c
}

// limitedUntil returns when a provider at its limit may be asked again (zero: it may now).
func (p *Providers) limitedUntil(name string, now time.Time) time.Time {
	p.mu.Lock()
	defer p.mu.Unlock()
	t := p.limited[name]
	if !t.After(now) {
		return time.Time{}
	}
	return t
}

func (p *Providers) setLimited(name string, until time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.limited[name] = until
}

// setHoldBackoff sets the retry interval's start and ceiling (tests).
func (p *Providers) setHoldBackoff(first, max time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.holdFirst, p.holdMax = first, max
}

// holdInterval is the wait before the next try after attempts failed retries. Callers hold p.mu.
func (p *Providers) holdInterval(attempts int) time.Duration {
	d := p.holdFirst
	for i := 0; i < attempts && d < p.holdMax; i++ {
		d *= 2
	}
	return min(d, p.holdMax)
}

// heldUntil returns a held provider's next try while it is still ahead (zero: not held, or its try is
// due and it may be asked now).
func (p *Providers) heldUntil(name string, now time.Time) time.Time {
	if p == nil {
		return time.Time{}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	h := p.held[name]
	if h == nil || !h.NextTry.After(now) {
		return time.Time{}
	}
	return h.NextTry
}

// markHeld records that name failed with kind: a new hold, or a failed retry of one, which moves the
// next try out. notify is true when the hold is new or its kind changed (it is announced then).
func (p *Providers) markHeld(name string, kind provider.Kind, now time.Time) (h providerHold, notify bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	cur := p.held[name]
	if cur == nil {
		cur = &providerHold{Provider: name, Kind: kind, Since: now, NextTry: now.Add(p.holdInterval(0))}
		p.held[name] = cur
		return *cur, true
	}
	cur.Attempts++
	cur.NextTry = now.Add(p.holdInterval(cur.Attempts))
	notify = cur.Kind != kind
	cur.Kind = kind
	return *cur, notify
}

// clearHold ends name's hold and returns what it was.
func (p *Providers) clearHold(name string) (providerHold, bool) {
	if p == nil {
		return providerHold{}, false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	h := p.held[name]
	if h == nil {
		return providerHold{}, false
	}
	delete(p.held, name)
	return *h, true
}

// holds lists the held providers, claude first, then by name.
func (p *Providers) holds() []providerHold {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	var names []string
	for n := range p.held {
		names = append(names, n)
	}
	sortProviders(names)
	out := make([]providerHold, 0, len(names))
	for _, n := range names {
		out = append(out, *p.held[n])
	}
	return out
}

// restoreHolds puts saved holds back (on start).
func (p *Providers) restoreHolds(hs []providerHold) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, h := range hs {
		h := h
		p.held[h.Provider] = &h
	}
}

// display is a provider's name in messages ("Claude" for an unknown one: today's wording).
func (p *Providers) display(name string) string {
	if pr := p.byName[name]; pr != nil {
		return pr.Display()
	}
	return "Claude"
}

// attribution is the PR footer and commit trailer for the providers that worked on a request: one
// line each, claude first, then by name. With no runs recorded it is Claude's.
func (c *Coordinator) attribution(r *Request) (footer, trailer string) {
	var names []string
	if c.log != nil && c.prov != nil && r != nil && r.App != nil {
		names = c.log.RunProviders(r.App.IssueRepo, r.Issue)
	}
	sortProviders(names)
	var foot, trail []string
	seen := map[string]bool{}
	for _, n := range names {
		pr := c.prov.get(n)
		if pr == nil {
			continue
		}
		a := pr.Attribution()
		if a.Footer != "" && !seen["f"+a.Footer] {
			foot = append(foot, a.Footer)
			seen["f"+a.Footer] = true
		}
		if a.Trailer != "" && !seen["t"+a.Trailer] {
			trail = append(trail, a.Trailer)
			seen["t"+a.Trailer] = true
		}
	}
	if len(foot) == 0 && len(trail) == 0 {
		a := provider.NewClaude(nil).Attribution()
		return a.Footer, a.Trailer
	}
	return strings.Join(foot, "\n"), strings.Join(trail, "\n")
}

var imageExts = map[string]bool{".png": true, ".jpg": true, ".jpeg": true, ".gif": true, ".webp": true}

// hasImages reports whether the request's attachments folder holds an image.
func (c *Coordinator) hasImages(r *Request) bool {
	ents, err := os.ReadDir(filepath.Join(c.WorkDir(r), AttachmentsDir))
	if err != nil {
		return false
	}
	for _, e := range ents {
		if !e.IsDir() && imageExts[strings.ToLower(filepath.Ext(e.Name()))] {
			return true
		}
	}
	return false
}
