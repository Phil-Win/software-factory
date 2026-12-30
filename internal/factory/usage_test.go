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
	"github.com/Phil-Win/software-factory/internal/config"
	"github.com/Phil-Win/software-factory/internal/provider"
	"github.com/Phil-Win/software-factory/internal/runlog"
)

// Acceptance tests for the usage windows (usage.json and the report section). Figures are made up.

type uWindow struct {
	Percent  *float64 `json:"percent_used"`
	ResetsAt *string  `json:"resets_at"`
	ReadAt   *string  `json:"read_at"`
	State    string   `json:"state"`
}
type uProvider struct {
	Name         string
	AccountLabel string                     `json:"account_label"`
	ReportsUsage bool                       `json:"reports_usage"`
	Windows      map[string]uWindow         `json:"windows"`
	Raw          map[string]json.RawMessage `json:"-"`
}
type uEntry struct{ Provider, Model string }
type uFile struct {
	SchemaVersion int                 `json:"schema_version"`
	WrittenAt     string              `json:"written_at"`
	Providers     []uProvider         `json:"providers"`
	Roles         map[string][]uEntry `json:"roles"`
}

func usagePath(dir string) string { return filepath.Join(dir, "state", "usage.json") }

func readUsage(t *testing.T, dir string) (uFile, []byte) {
	t.Helper()
	b, err := os.ReadFile(usagePath(dir))
	if err != nil {
		t.Fatal(err)
	}
	var f uFile
	if err := json.Unmarshal(b, &f); err != nil {
		t.Fatalf("usage.json isn't JSON: %v\n%s", err, b)
	}
	return f, b
}

func (f uFile) provider(name string) *uProvider {
	for i := range f.Providers {
		if f.Providers[i].Name == name {
			return &f.Providers[i]
		}
	}
	return nil
}

func ptime(t *testing.T, s *string) time.Time {
	t.Helper()
	if s == nil {
		return time.Time{}
	}
	v, err := time.Parse(time.RFC3339, *s)
	if err != nil {
		t.Fatalf("%q isn't RFC 3339: %v", *s, err)
	}
	if !strings.HasSuffix(*s, "Z") {
		t.Errorf("%q isn't in UTC", *s)
	}
	return v
}

var t0 = time.Date(2026, 12, 30, 17, 0, 0, 0, time.UTC)

type uclock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *uclock) now() time.Time  { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *uclock) set(t time.Time) { c.mu.Lock(); c.t = t; c.mu.Unlock() }

// usageEnv is a provider layer over a temp data folder with a fake clock.
func usageEnv(t *testing.T, mut func(*config.Config), extra ...provider.Provider) (*Providers, string, *uclock) {
	t.Helper()
	dir := t.TempDir()
	cfg := &config.Config{DataDir: dir, Timezone: "UTC"}
	if mut != nil {
		mut(cfg)
	}
	ps, err := NewProviders(cfg, append([]provider.Provider{provider.NewClaude(nil)}, extra...)...)
	if err != nil {
		t.Fatal(err)
	}
	clk := &uclock{t: t0}
	ps.now = clk.now
	return ps, dir, clk
}

func win(five, week float64, resetFive, resetWeek time.Time, readAt time.Time) provider.Windows {
	w := provider.Windows{Provider: "claude", ReadAt: readAt}
	if five >= 0 {
		w.FiveHour = &provider.UsageWindow{PercentUsed: five, ResetsAt: resetFive}
	}
	if week >= 0 {
		w.Weekly = &provider.UsageWindow{PercentUsed: week, ResetsAt: resetWeek}
	}
	return w
}

var (
	rFive = t0.Add(3 * time.Hour)
	rWeek = t0.Add(60 * time.Hour)
)

// R3, R9, R10: both windows saved with percent, reset and read time; file shape and mode.
func TestUsageRecordBothWindows(t *testing.T) {
	ps, dir, _ := usageEnv(t, nil)
	ps.recordUsage(win(42, 61, rFive, rWeek, t0.Add(-time.Minute)))
	f, _ := readUsage(t, dir)
	if f.SchemaVersion != 1 || f.WrittenAt == "" {
		t.Errorf("header: %+v", f)
	}
	ptime(t, &f.WrittenAt)
	c := f.provider("claude")
	if c == nil || !c.ReportsUsage || c.AccountLabel != "" {
		t.Fatalf("claude: %+v", c)
	}
	for name, want := range map[string]struct {
		pct   float64
		reset time.Time
	}{"five_hour": {42, rFive}, "weekly": {61, rWeek}} {
		w, ok := c.Windows[name]
		if !ok || w.Percent == nil || *w.Percent != want.pct || w.State != "current" ||
			!ptime(t, w.ResetsAt).Equal(want.reset) || !ptime(t, w.ReadAt).Equal(t0.Add(-time.Minute)) {
			t.Errorf("%s: %+v", name, w)
		}
	}
	fi, err := os.Stat(usagePath(dir))
	if err != nil || fi.Mode().Perm() != 0o644 {
		t.Errorf("mode: %v %v", fi, err)
	}
	if ents, _ := os.ReadDir(filepath.Join(dir, "state")); len(ents) != 1 {
		t.Errorf("temp files left behind: %v", ents)
	}
}

// R9: the file is written at start, before any run, with every window unknown.
func TestUsageFileWrittenAtStart(t *testing.T) {
	ps, dir, _ := usageEnv(t, nil)
	ps.startUsage()
	f, _ := readUsage(t, dir)
	c := f.provider("claude")
	if c == nil {
		t.Fatal("no claude entry")
	}
	for _, name := range []string{"five_hour", "weekly"} {
		w, ok := c.Windows[name]
		if !ok || w.State != "unknown" || w.Percent != nil || w.ResetsAt != nil || w.ReadAt != nil {
			t.Errorf("%s: %+v", name, w)
		}
	}
}

// R3: a run with no figures changes nothing: the file is byte-identical and the report age grows.
func TestUsageRunWithoutFiguresChangesNothing(t *testing.T) {
	ps, dir, clk := usageEnv(t, nil)
	ps.recordUsage(win(42, 61, rFive, rWeek, t0))
	_, before := readUsage(t, dir)
	clk.set(t0.Add(90 * time.Minute))
	ps.recordUsage(provider.Windows{Provider: "claude", ReadAt: clk.now()}) // an event-less run
	_, after := readUsage(t, dir)
	if string(before) != string(after) {
		t.Fatalf("file changed:\n%s\n%s", before, after)
	}
	loc := time.UTC
	if r := ps.usageReport(loc, t0.Add(time.Hour)); !strings.Contains(r, "read 1 h ago") {
		t.Errorf("report: %s", r)
	}
	if r := ps.usageReport(loc, t0.Add(2*time.Hour)); !strings.Contains(r, "read 2 h ago") || strings.Contains(r, "read 1 h ago") {
		t.Errorf("age didn't grow: %s", r)
	}
}

// R3: one window updates alone; the other keeps its figures and read time.
func TestUsageOneWindowUpdatesAlone(t *testing.T) {
	ps, dir, _ := usageEnv(t, nil)
	ps.recordUsage(win(42, 61, rFive, rWeek, t0))
	later := t0.Add(30 * time.Minute)
	ps.recordUsage(win(50, -1, rFive.Add(time.Hour), time.Time{}, later))
	c := func() *uProvider { f, _ := readUsage(t, dir); return f.provider("claude") }()
	fh, wk := c.Windows["five_hour"], c.Windows["weekly"]
	if *fh.Percent != 50 || !ptime(t, fh.ReadAt).Equal(later) || !ptime(t, fh.ResetsAt).Equal(rFive.Add(time.Hour)) {
		t.Errorf("five_hour: %+v", fh)
	}
	if *wk.Percent != 61 || !ptime(t, wk.ReadAt).Equal(t0) || !ptime(t, wk.ResetsAt).Equal(rWeek) {
		t.Errorf("weekly: %+v", wk)
	}
	// And the other way round.
	ps.recordUsage(win(-1, 70, time.Time{}, rWeek, later.Add(time.Minute)))
	c = func() *uProvider { f, _ := readUsage(t, dir); return f.provider("claude") }()
	if *c.Windows["five_hour"].Percent != 50 || *c.Windows["weekly"].Percent != 70 {
		t.Errorf("after weekly-only: %+v", c.Windows)
	}
}

// R4: a figure older than the saved one never replaces it, per window; an equal read time doesn't either.
func TestUsageOlderFigureIgnored(t *testing.T) {
	ps, dir, _ := usageEnv(t, nil)
	newer := t0.Add(10 * time.Minute)
	ps.recordUsage(win(60, 70, rFive, rWeek, newer))
	_, before := readUsage(t, dir)
	ps.recordUsage(win(10, 20, rFive, rWeek, t0)) // arrives late
	ps.recordUsage(win(11, 21, rFive, rWeek, newer))
	f, after := readUsage(t, dir)
	if string(before) != string(after) {
		t.Fatalf("file changed:\n%s\n%s", before, after)
	}
	c := f.provider("claude")
	if *c.Windows["five_hour"].Percent != 60 || *c.Windows["weekly"].Percent != 70 {
		t.Errorf("%+v", c.Windows)
	}
	// A window newer in one and older in the other: each decided on its own.
	ps.recordUsage(win(5, 6, rFive, rWeek, newer.Add(time.Minute)))
	ps.recordUsage(win(99, -1, rFive, time.Time{}, newer)) // older than 5
	f, _ = readUsage(t, dir)
	if *f.provider("claude").Windows["five_hour"].Percent != 5 {
		t.Errorf("late figure replaced a newer one: %+v", f.provider("claude").Windows)
	}
}

// R5: a window past its reset keeps its last figure and read time, marked reset; the report says
// reset and shows no percent; it's never made up as 0%.
func TestUsageWindowPastResetIsMarkedReset(t *testing.T) {
	ps, dir, clk := usageEnv(t, nil)
	ps.recordUsage(win(42, 61, rFive, rWeek, t0))
	clk.set(rFive.Add(time.Minute))
	ps.refreshUsage()
	f, _ := readUsage(t, dir)
	c := f.provider("claude")
	fh, wk := c.Windows["five_hour"], c.Windows["weekly"]
	if fh.State != "reset" || fh.Percent == nil || *fh.Percent != 42 || !ptime(t, fh.ReadAt).Equal(t0) {
		t.Errorf("five_hour: %+v", fh)
	}
	if wk.State != "current" || *wk.Percent != 61 {
		t.Errorf("weekly: %+v", wk)
	}
	r := ps.usageReport(time.UTC, clk.now())
	if !strings.Contains(r, "reset") || strings.Contains(r, "42% used") || strings.Contains(r, "0% used") || !strings.Contains(r, "61% used") {
		t.Errorf("report: %s", r)
	}
	// The state is computed when the file is written, too (a reset at exactly now counts as passed).
	clk.set(rWeek)
	ps.recordUsage(win(-1, -1, time.Time{}, time.Time{}, rWeek))
	ps.recordUsage(win(7, -1, rWeek.Add(5*time.Hour), time.Time{}, rWeek))
	f, _ = readUsage(t, dir)
	if f.provider("claude").Windows["weekly"].State != "reset" || f.provider("claude").Windows["five_hour"].State != "current" {
		t.Errorf("states: %+v", f.provider("claude").Windows)
	}
}

// R5: a window with no reset time stays current (nothing to compare), and is never marked reset.
func TestUsageWindowWithoutResetTime(t *testing.T) {
	ps, dir, clk := usageEnv(t, nil)
	ps.recordUsage(win(42, -1, time.Time{}, time.Time{}, t0))
	clk.set(t0.Add(100 * time.Hour))
	ps.refreshUsage()
	f, _ := readUsage(t, dir)
	w := f.provider("claude").Windows["five_hour"]
	if w.State != "current" || w.ResetsAt != nil || *w.Percent != 42 {
		t.Errorf("%+v", w)
	}
}

// R6: figures and read times come back from the file on start; a missing, damaged or wrong-version
// file gives no figures and no error.
func TestUsageReloadedOnStart(t *testing.T) {
	ps, dir, _ := usageEnv(t, nil)
	ps.recordUsage(win(42, 61, rFive, rWeek, t0))

	ps2, err := NewProviders(&config.Config{DataDir: dir}, provider.NewClaude(nil))
	if err != nil {
		t.Fatal(err)
	}
	ps2.now = func() time.Time { return t0.Add(time.Hour) }
	ps2.startUsage()
	f, _ := readUsage(t, dir)
	c := f.provider("claude")
	if *c.Windows["five_hour"].Percent != 42 || !ptime(t, c.Windows["weekly"].ReadAt).Equal(t0) || *c.Windows["weekly"].Percent != 61 {
		t.Fatalf("not restored: %+v", c.Windows)
	}
	if r := ps2.usageReport(time.UTC, t0.Add(time.Hour)); !strings.Contains(r, "42% used") || !strings.Contains(r, "read 1 h ago") {
		t.Errorf("report: %s", r)
	}
	// An older figure than the reloaded one is still ignored (R4 holds across a restart).
	ps2.recordUsage(win(5, 6, rFive, rWeek, t0.Add(-time.Hour)))
	if f, _ = readUsage(t, dir); *f.provider("claude").Windows["five_hour"].Percent != 42 {
		t.Error("an older figure replaced a reloaded one")
	}
}

func TestUsageStartWithBadFile(t *testing.T) {
	for name, content := range map[string]string{
		"damaged":         "{",
		"empty":           "",
		"not an object":   "[1,2]",
		"wrong version":   `{"schema_version":99,"providers":[{"name":"claude","reports_usage":true,"windows":{"five_hour":{"percent_used":42,"resets_at":"2027-01-01T00:00:00Z","read_at":"2026-12-30T17:00:00Z","state":"current"}}}]}`,
		"no version":      `{"providers":[]}`,
		"percent missing": `{"schema_version":1,"providers":[{"name":"claude","reports_usage":true,"windows":{"five_hour":{"read_at":"2026-12-30T17:00:00Z","state":"current"}}}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			ps, dir, _ := usageEnv(t, nil)
			os.MkdirAll(filepath.Join(dir, "state"), 0o755)
			os.WriteFile(usagePath(dir), []byte(content), 0o644)
			ps.startUsage() // must not panic or stop
			f, _ := readUsage(t, dir)
			c := f.provider("claude")
			for _, w := range c.Windows {
				if w.State != "unknown" || w.Percent != nil {
					t.Errorf("figures from a bad file: %+v", c.Windows)
				}
			}
			if r := ps.usageReport(time.UTC, t0); !strings.Contains(r, "no figure yet") {
				t.Errorf("report: %s", r)
			}
		})
	}
	// A missing file, and a missing state folder.
	ps, dir, _ := usageEnv(t, nil)
	ps.startUsage()
	if _, err := os.Stat(usagePath(dir)); err != nil {
		t.Fatal(err)
	}
	var nilPS *Providers
	nilPS.startUsage() // nil-safe
}

// R7: a provider that can't report usage is listed with reports_usage false, no windows, no report section.
func TestUsageProviderWithoutUsage(t *testing.T) {
	other := newStandin("other", nil) // allCaps has no usage capability
	ps, dir, _ := usageEnv(t, func(c *config.Config) { c.Providers = []string{"other"} }, other)
	ps.recordUsage(win(42, 61, rFive, rWeek, t0))
	f, b := readUsage(t, dir)
	if len(f.Providers) != 2 || f.Providers[0].Name != "claude" || f.Providers[1].Name != "other" {
		t.Fatalf("providers: %+v", f.Providers)
	}
	o := f.Providers[1]
	if o.ReportsUsage || len(o.Windows) != 0 {
		t.Errorf("other: %+v", o)
	}
	var raw struct {
		Providers []map[string]json.RawMessage `json:"providers"`
	}
	json.Unmarshal(b, &raw)
	if _, has := raw.Providers[1]["windows"]; has {
		t.Errorf("a provider without usage has a windows key: %s", b)
	}
	if r := ps.usageReport(time.UTC, t0); strings.Contains(r, "Other") || !strings.Contains(r, "Claude usage") {
		t.Errorf("report: %s", r)
	}
	// Figures for a provider that can't report are never kept.
	ps.recordUsage(provider.Windows{Provider: "other", ReadAt: t0, FiveHour: &provider.UsageWindow{PercentUsed: 5}})
	f, _ = readUsage(t, dir)
	if len(f.Providers[1].Windows) != 0 || f.Providers[1].ReportsUsage {
		t.Errorf("other got figures: %+v", f.Providers[1])
	}
}

// R8: the label is in the file and in the report heading; none when unset.
func TestUsageAccountLabel(t *testing.T) {
	ps, dir, _ := usageEnv(t, func(c *config.Config) {
		c.ProviderOptions = map[string]config.ProviderOptions{"claude": {AccountLabel: "A"}}
	})
	ps.recordUsage(win(42, 61, rFive, rWeek, t0))
	f, _ := readUsage(t, dir)
	if f.provider("claude").AccountLabel != "A" {
		t.Errorf("label %q", f.provider("claude").AccountLabel)
	}
	if r := ps.usageReport(time.UTC, t0); !strings.Contains(r, "*Claude usage · A*") {
		t.Errorf("heading: %s", r)
	}
	ps, _, _ = usageEnv(t, nil)
	if r := ps.usageReport(time.UTC, t0); !strings.Contains(r, "*Claude usage*") || strings.Contains(r, "·") {
		t.Errorf("heading without a label: %s", r)
	}
}

// R9, R10: roles list each entry in order; a role with no list shows claude with its models entry.
func TestUsageRolesListed(t *testing.T) {
	other := newStandin("other", nil)
	ps, dir, _ := usageEnv(t, func(c *config.Config) {
		c.Providers = []string{"other"}
		c.RoleProviders = map[string][]config.ProviderEntry{
			"engineer": {{Provider: "other", Model: "m-2"}, {Provider: "claude", Model: "m-1"}},
		}
		c.Models = map[string]string{"e2e-tester": "m-t"}
	}, other)
	ps.startUsage()
	f, _ := readUsage(t, dir)
	want := map[string][]uEntry{
		"business-analyst": {{"claude", ""}},
		"engineer":         {{"other", "m-2"}, {"claude", "m-1"}},
		"e2e-tester":       {{"claude", "m-t"}},
	}
	if len(f.Roles) != 3 {
		t.Fatalf("roles: %+v", f.Roles)
	}
	for role, w := range want {
		g := f.Roles[role]
		if len(g) != len(w) {
			t.Errorf("%s: %+v", role, g)
			continue
		}
		for i := range w {
			if g[i] != w[i] {
				t.Errorf("%s[%d]: %+v want %+v", role, i, g[i], w[i])
			}
		}
	}
}

// R10: nothing identifying in the file (no paths, tokens, hosts, e-mail addresses).
func TestUsageFileHoldsNothingPrivate(t *testing.T) {
	ps, dir, _ := usageEnv(t, nil)
	ps.recordUsage(win(42, 61, rFive, rWeek, t0))
	_, b := readUsage(t, dir)
	for _, bad := range []string{dir, "@", "token", "/home", "http"} {
		if strings.Contains(string(b), bad) {
			t.Errorf("usage.json contains %q:\n%s", bad, b)
		}
	}
}

// R9: a reader always sees complete JSON while runs finish (run with -race).
func TestUsageFileAlwaysCompleteJSON(t *testing.T) {
	ps, dir, _ := usageEnv(t, nil)
	ps.startUsage()
	var wg sync.WaitGroup
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 1; i <= 60; i++ {
				ps.recordUsage(win(float64(i%100), float64(g), rFive, rWeek, t0.Add(time.Duration(i*4+g)*time.Second)))
			}
		}(g)
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	reads := 0
loop:
	for {
		select {
		case <-done:
			break loop
		default:
			b, err := os.ReadFile(usagePath(dir))
			if err != nil {
				t.Fatalf("read: %v", err)
			}
			var f uFile
			if err := json.Unmarshal(b, &f); err != nil {
				t.Fatalf("partial file after %d reads: %v\n%q", reads, err, b)
			}
			reads++
		}
	}
	if reads == 0 {
		t.Error("never read")
	}
	f, _ := readUsage(t, dir)
	if got := ptime(t, f.provider("claude").Windows["five_hour"].ReadAt); !got.Equal(t0.Add(243*time.Second)) && got.Before(t0.Add(237*time.Second)) {
		t.Errorf("the newest figure should win, got %s", got)
	}
}

// R11: the report lists both windows with percent, reset time (in the factory's zone) and age.
func TestUsageReportText(t *testing.T) {
	ps, _, _ := usageEnv(t, func(c *config.Config) {
		c.ProviderOptions = map[string]config.ProviderOptions{"claude": {AccountLabel: "A"}}
	})
	pst := time.FixedZone("PST", -8*3600)
	now := t0.Add(3 * time.Hour)
	ps.recordUsage(win(42.4, 61, time.Date(2026, 12, 30, 20, 30, 0, 0, time.UTC), // after now: a reset at now has passed (see above)
		time.Date(2027, 1, 2, 17, 0, 0, 0, time.UTC), t0))
	r := ps.usageReport(pst, now)
	for _, want := range []string{"*Claude usage · A*", "5-hour: 42% used", "resets Dec 30 12:30 PST", "read 3 h ago", "Weekly: 61% used", "resets Jan 2 09:00 PST"} {
		if !strings.Contains(r, want) {
			t.Errorf("report lacks %q:\n%s", want, r)
		}
	}
	for _, tc := range []struct {
		age  time.Duration
		want string
	}{{20 * time.Second, "just now"}, {5 * time.Minute, "5 min ago"}, {47 * time.Hour, "47 h ago"}, {50 * time.Hour, "2 d ago"}} {
		if r := ps.usageReport(pst, t0.Add(tc.age)); !strings.Contains(r, "read "+tc.want) {
			t.Errorf("age %s: want %q in:\n%s", tc.age, tc.want, r)
		}
	}
}

// R11: with no figures, both windows read "no figure yet"; one window never read says so alone.
func TestUsageReportNoFigure(t *testing.T) {
	ps, _, _ := usageEnv(t, nil)
	r := ps.usageReport(time.UTC, t0)
	if strings.Count(r, "no figure yet") != 2 || strings.Contains(r, "% used") {
		t.Errorf("report: %s", r)
	}
	ps.recordUsage(win(42, -1, rFive, time.Time{}, t0))
	r = ps.usageReport(time.UTC, t0)
	if strings.Count(r, "no figure yet") != 1 || !strings.Contains(r, "42% used") {
		t.Errorf("report: %s", r)
	}
}

// --- flow: through the real coordinator, report and provider wiring ---

func usageFlow(t *testing.T, five, week float64, wrap func(o claude.Opts, r *claude.Result, err error) (*claude.Result, error)) *flowEnv {
	t.Helper()
	return newFlow(t, nil, func(o claude.Opts) (*claude.Result, error) {
		var r *claude.Result
		var err error
		switch o.Schema {
		case schemaBA:
			r = result(RoleBA, baOut{Status: "questions", Message: "Which?", Title: "X"})
		default:
			r = result(RoleChecker, map[string]any{"x": 1})
		}
		r.RateLimits = &claude.RateLimits{FiveHour: &claude.Window{PercentUsed: five, ResetsAt: time.Now().Add(2 * time.Hour)},
			SevenDay: &claude.Window{PercentUsed: week, ResetsAt: time.Now().Add(50 * time.Hour)}}
		if wrap != nil {
			return wrap(o, r, err)
		}
		return r, err
	})
}

func fiveHourPercent(t *testing.T, dir string) float64 {
	t.Helper()
	f, _ := readUsage(t, dir)
	w := f.provider("claude").Windows["five_hour"]
	if w.Percent == nil {
		return -1
	}
	return *w.Percent
}

// R1, R9: the file exists as soon as the coordinator starts, and a role turn updates the figures.
func TestFlowRoleTurnSavesFigures(t *testing.T) {
	e := usageFlow(t, 11, 22, nil)
	e.start()
	e.waitUntil("usage.json written at start", func() bool { _, err := os.Stat(usagePath(e.cfg.DataDir)); return err == nil })
	if got := fiveHourPercent(t, e.cfg.DataDir); got != -1 {
		t.Fatalf("figures before any run: %v", got)
	}
	e.c.NewRequest("C1", "U1", "100.1", "Add an export")
	e.waitUntil("figures after a role turn", func() bool { return fiveHourPercent(t, e.cfg.DataDir) == 11 })
	f, _ := readUsage(t, e.cfg.DataDir)
	if *f.provider("claude").Windows["weekly"].Percent != 22 {
		t.Errorf("weekly: %+v", f.provider("claude").Windows)
	}
	// The same report builds on a status mention's path.
	if rep := e.c.statusReport(e.ctx, 1); !strings.Contains(rep, "Claude usage") || !strings.Contains(rep, "11% used") || !strings.Contains(rep, "22% used") {
		t.Errorf("status report lacks the usage section:\n%s", rep)
	}
}

// R1: the data desk's reader and the screenshot judge are recorded too.
func TestFlowDeskReaderAndJudgeSaveFigures(t *testing.T) {
	percent := 0.0
	var mu sync.Mutex
	e := newFlow(t, nil, func(o claude.Opts) (*claude.Result, error) {
		mu.Lock()
		defer mu.Unlock()
		r := result(RoleChecker, map[string]any{"x": 1})
		r.RateLimits = &claude.RateLimits{FiveHour: &claude.Window{PercentUsed: percent, ResetsAt: time.Now().Add(time.Hour)}}
		return r, nil
	})
	app := &e.cfg.Apps[0]
	set := func(p float64) { mu.Lock(); percent = p; mu.Unlock() }

	set(33)
	e.c.deskReader(e.ctx, app, runlog.DeskRun{AppKey: app.Key, IssueRepo: "o/app1", Issue: 7}, "plan", schemaDeskPlan, "p", nil)
	if got := fiveHourPercent(t, e.cfg.DataDir); got != 33 {
		t.Fatalf("after the desk reader: %v", got)
	}
	time.Sleep(5 * time.Millisecond)
	set(44)
	if j := e.c.judge(app, runlog.AutoRun{IssueRepo: "o/app1", Issue: 7}); j != nil {
		j(e.ctx, []byte{0x89, 'P', 'N', 'G'}, "a page")
	}
	if got := fiveHourPercent(t, e.cfg.DataDir); got != 44 {
		t.Fatalf("after the screenshot judge: %v", got)
	}
}

// R2: a usage-limit failure that printed an event pauses with the same resume time as today and saves the figures.
func TestFlowLimitFailureSavesFiguresAndPausesAsBefore(t *testing.T) {
	var e *flowEnv
	var limitAt time.Time
	e = newFlow(t, nil, func(o claude.Opts) (*claude.Result, error) {
		r, err := limitRun("Claude AI usage limit reached|" + itoa64(limitAt.Unix()))
		r.RateLimits = &claude.RateLimits{FiveHour: &claude.Window{PercentUsed: 100, ResetsAt: limitAt}}
		return r, err
	})
	limitAt = e.clk.now().Add(2 * time.Hour)
	e.start()
	e.c.NewRequest("C1", "U1", "100.1", "Add an export")
	e.waitPost("thread pause post", pausePost("100.1"))
	d := e.clk.waitTimers(t, 1)
	if d < 2*time.Hour || d > 2*time.Hour+2*time.Minute {
		t.Errorf("resume timer %s, want about 2h1m as before", d)
	}
	e.waitUntil("figures saved", func() bool { return fiveHourPercent(t, e.cfg.DataDir) == 100 })
}

func itoa64(n int64) string {
	b, _ := json.Marshal(n)
	return string(b)
}

// R11: with no figures the report says so.
func TestFlowStatusReportNoFigure(t *testing.T) {
	e := usageFlow(t, 1, 2, nil)
	e.start()
	rep := e.c.statusReport(context.Background(), 1)
	if !strings.Contains(rep, "Claude usage") || !strings.Contains(rep, "no figure yet") {
		t.Errorf("report:\n%s", rep)
	}
}
