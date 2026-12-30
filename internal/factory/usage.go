package factory

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Phil-Win/software-factory/internal/config"
	"github.com/Phil-Win/software-factory/internal/provider"
)

// Usage windows: how full each provider's usage windows are, as its runs last reported them. The engine
// only records and shows the figures (in <data_dir>/state/usage.json and the status report); it never
// estimates one, and nothing is held back because of them.

const (
	usageSchemaVersion = 1
	usageFileName      = "usage.json"
	winFive            = "five_hour"
	winWeekly          = "weekly"
)

// usageWindow is a window's last figure and when it was read.
type usageWindow struct {
	PercentUsed float64
	ResetsAt    time.Time // zero = not given
	ReadAt      time.Time
}

// The file's shape (docs/running.md, "Usage windows").
type usageFileJSON struct {
	SchemaVersion int                         `json:"schema_version"`
	WrittenAt     string                      `json:"written_at"`
	Providers     []usageProviderJSON         `json:"providers"`
	Roles         map[string][]usageEntryJSON `json:"roles"`
}

type usageProviderJSON struct {
	Name         string            `json:"name"`
	AccountLabel string            `json:"account_label"`
	ReportsUsage bool              `json:"reports_usage"`
	Windows      *usageWindowsJSON `json:"windows,omitempty"`
}

type usageWindowsJSON struct {
	FiveHour usageWindowJSON `json:"five_hour"`
	Weekly   usageWindowJSON `json:"weekly"`
}

type usageWindowJSON struct {
	PercentUsed *float64 `json:"percent_used"`
	ResetsAt    *string  `json:"resets_at"`
	ReadAt      *string  `json:"read_at"`
	State       string   `json:"state"` // current, reset or unknown
}

type usageEntryJSON struct {
	Provider string `json:"provider"`
	Model    string `json:"model"`
}

// reportsUsage reports whether the provider named name is on and can report usage.
func (p *Providers) reportsUsage(name string) bool {
	pr := p.byName[name]
	return pr != nil && pr.Caps()[provider.ReportsUsage]
}

// recordUsage saves a run's windows: each reported window replaces the saved one only when it was read
// later; an unreported window keeps its figures. The file is rewritten only when something changed.
func (p *Providers) recordUsage(w provider.Windows) {
	if p == nil || !p.reportsUsage(w.Provider) {
		return
	}
	p.usageMu.Lock()
	defer p.usageMu.Unlock()
	saved := p.usage[w.Provider]
	if saved == nil {
		saved = map[string]*usageWindow{}
		p.usage[w.Provider] = saved
	}
	changed := false
	for name, uw := range map[string]*provider.UsageWindow{winFive: w.FiveHour, winWeekly: w.Weekly} {
		if uw == nil {
			continue
		}
		if cur := saved[name]; cur != nil && !w.ReadAt.After(cur.ReadAt) {
			continue // an older (or equal) figure never replaces a saved one
		}
		saved[name] = &usageWindow{PercentUsed: uw.PercentUsed, ResetsAt: uw.ResetsAt.UTC(), ReadAt: w.ReadAt.UTC()}
		changed = true
	}
	if changed {
		p.writeUsageLocked()
	}
}

// startUsage reloads the saved figures and writes the file (on start).
func (p *Providers) startUsage() {
	if p == nil {
		return
	}
	p.usageMu.Lock()
	defer p.usageMu.Unlock()
	p.loadUsageLocked()
	p.writeUsageLocked()
}

// refreshUsage rewrites the file when a window's state changed since it was written (a window passed its
// reset). No figure changes.
func (p *Providers) refreshUsage() {
	if p == nil {
		return
	}
	p.usageMu.Lock()
	defer p.usageMu.Unlock()
	if p.usageStates(p.now()) != p.usageWritten {
		p.writeUsageLocked()
	}
}

// loadUsageLocked puts back the figures from usage.json. A missing or bad file means no figures.
func (p *Providers) loadUsageLocked() {
	if p.usageDir == "" {
		return
	}
	b, err := os.ReadFile(filepath.Join(p.usageDir, usageFileName))
	if err != nil {
		if !os.IsNotExist(err) {
			log.Printf("usage: starting with no figures: %v", err)
		}
		return
	}
	var f usageFileJSON
	if err := json.Unmarshal(b, &f); err != nil {
		log.Printf("usage: starting with no figures: usage.json isn't valid: %v", err)
		return
	}
	if f.SchemaVersion != usageSchemaVersion {
		log.Printf("usage: starting with no figures: usage.json has schema version %d", f.SchemaVersion)
		return
	}
	for _, pr := range f.Providers {
		if pr.Windows == nil || !p.reportsUsage(pr.Name) {
			continue
		}
		saved := map[string]*usageWindow{}
		for name, w := range map[string]usageWindowJSON{winFive: pr.Windows.FiveHour, winWeekly: pr.Windows.Weekly} {
			if w.PercentUsed == nil || w.ReadAt == nil {
				continue
			}
			read, err := time.Parse(time.RFC3339, *w.ReadAt)
			if err != nil {
				continue
			}
			uw := &usageWindow{PercentUsed: *w.PercentUsed, ReadAt: read.UTC()}
			if w.ResetsAt != nil {
				if t, err := time.Parse(time.RFC3339, *w.ResetsAt); err == nil {
					uw.ResetsAt = t.UTC()
				}
			}
			saved[name] = uw
		}
		if len(saved) > 0 {
			p.usage[pr.Name] = saved
		}
	}
}

// windowState is a window's state at now: unknown (never read), reset (its reset time has passed) or current.
func windowState(w *usageWindow, now time.Time) string {
	switch {
	case w == nil:
		return "unknown"
	case !w.ResetsAt.IsZero() && !w.ResetsAt.After(now):
		return "reset"
	}
	return "current"
}

// usageStates is every window's state at now, to tell whether the file is behind.
func (p *Providers) usageStates(now time.Time) string {
	var b strings.Builder
	for _, pr := range p.On() {
		if !pr.Caps()[provider.ReportsUsage] {
			continue
		}
		for _, n := range []string{winFive, winWeekly} {
			b.WriteString(pr.Name() + "." + n + "=" + windowState(p.usage[pr.Name()][n], now) + ";")
		}
	}
	return b.String()
}

func rfc(t time.Time) *string {
	if t.IsZero() {
		return nil
	}
	s := t.UTC().Format(time.RFC3339)
	return &s
}

// usageFile is the file's contents at now. Callers hold usageMu.
func (p *Providers) usageFile(now time.Time) usageFileJSON {
	f := usageFileJSON{SchemaVersion: usageSchemaVersion, WrittenAt: now.UTC().Format(time.RFC3339), Providers: []usageProviderJSON{},
		Roles: map[string][]usageEntryJSON{}}
	for _, pr := range p.On() {
		e := usageProviderJSON{Name: pr.Name(), AccountLabel: p.cfg.AccountLabel(pr.Name()), ReportsUsage: pr.Caps()[provider.ReportsUsage]}
		if e.ReportsUsage {
			one := func(n string) usageWindowJSON {
				w := p.usage[pr.Name()][n]
				out := usageWindowJSON{State: windowState(w, now)}
				if w != nil {
					pct := w.PercentUsed
					out.PercentUsed, out.ResetsAt, out.ReadAt = &pct, rfc(w.ResetsAt), rfc(w.ReadAt)
				}
				return out
			}
			e.Windows = &usageWindowsJSON{FiveHour: one(winFive), Weekly: one(winWeekly)}
		}
		f.Providers = append(f.Providers, e)
	}
	for _, role := range config.ProviderRoles {
		l := []usageEntryJSON{}
		for _, en := range p.cfg.Entries(role) {
			l = append(l, usageEntryJSON{Provider: en.Provider, Model: en.Model})
		}
		f.Roles[role] = l
	}
	return f
}

// writeUsageLocked replaces usage.json atomically. Errors are logged: the figures are only a report.
// Callers hold usageMu, so writes never overlap.
func (p *Providers) writeUsageLocked() {
	if p.usageDir == "" {
		return
	}
	now := p.now()
	b, err := json.MarshalIndent(p.usageFile(now), "", "  ")
	if err == nil {
		err = writeStateFile(p.usageDir, usageFileName, append(b, '\n'))
	}
	if err != nil {
		log.Printf("usage: %v", err)
		return
	}
	p.usageWritten = p.usageStates(now)
}

// usageReport is the status report's usage section: one block per provider that reports usage.
func (p *Providers) usageReport(loc *time.Location, now time.Time) string {
	if p == nil {
		return ""
	}
	p.usageMu.Lock()
	defer p.usageMu.Unlock()
	var b strings.Builder
	for _, pr := range p.On() {
		if !pr.Caps()[provider.ReportsUsage] {
			continue
		}
		head := pr.Display() + " usage"
		if l := p.cfg.AccountLabel(pr.Name()); l != "" {
			head += " · " + l
		}
		fmt.Fprintf(&b, "\n*%s*\n", head)
		for _, n := range []struct{ key, label string }{{winFive, "5-hour"}, {winWeekly, "Weekly"}} {
			w := p.usage[pr.Name()][n.key]
			fmt.Fprintf(&b, "• %s: %s\n", n.label, windowLine(w, loc, now))
		}
	}
	return b.String()
}

func windowLine(w *usageWindow, loc *time.Location, now time.Time) string {
	const layout = "Jan 2 15:04 MST"
	switch windowState(w, now) {
	case "unknown":
		return "no figure yet"
	case "reset":
		return fmt.Sprintf("reset at %s (no figure since; last read %s)", w.ResetsAt.In(loc).Format(layout), age(now.Sub(w.ReadAt)))
	}
	s := fmt.Sprintf("%.0f%% used", w.PercentUsed)
	if !w.ResetsAt.IsZero() {
		s += ", resets " + w.ResetsAt.In(loc).Format(layout)
	}
	return s + " · read " + age(now.Sub(w.ReadAt))
}

// age is how old a figure is, in words.
func age(d time.Duration) string {
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%d min ago", int(d/time.Minute))
	case d < 48*time.Hour:
		return fmt.Sprintf("%d h ago", int(d/time.Hour))
	}
	return fmt.Sprintf("%d d ago", int(d/(24*time.Hour)))
}
