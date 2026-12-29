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
}

// NewProviders builds the provider layer from the settings and the providers the engine has. It
// refuses a provider listed for a role it can't serve, naming the role, provider and capability.
func NewProviders(cfg *config.Config, available ...provider.Provider) (*Providers, error) {
	p := &Providers{cfg: cfg, byName: map[string]provider.Provider{}, limited: map[string]time.Time{}}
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
