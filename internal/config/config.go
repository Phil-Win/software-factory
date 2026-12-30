// Package config loads a suite's config: its Slack workspace, its apps (each a channel and
// a set of repos) and the people allowed to drive it. No secrets live here; tokens come from
// the environment.
package config

import (
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode"

	"gopkg.in/yaml.v3"
)

type Config struct {
	Suite      string            `yaml:"suite"`
	Owners     []string          `yaml:"owners"`      // Slack member IDs that may start requests and pass gates
	LogChannel Channel           `yaml:"log_channel"` // start, stop, errors
	DataDir    string            `yaml:"data_dir"`    // SQLite run log, per-request worktrees
	ReposDir   string            `yaml:"repos_dir"`   // clones: origin = fork, upstream = upstream
	RulesFile  string            `yaml:"rules_file"`  // suite-wide rules appended to every role; relative to this file
	Models     map[string]string `yaml:"models"`      // optional role -> model
	// Providers, optional: the providers turned on besides claude, which is always on.
	Providers []string `yaml:"providers"`
	// RoleProviders, optional: per role, the providers to use in order, each with its model. The first
	// usable entry runs a turn; a role without a list runs on claude with its model from models.
	RoleProviders map[string][]ProviderEntry `yaml:"role_providers"`
	// ProviderOptions, optional: per provider name (claude, or one in providers), settings for it.
	ProviderOptions   map[string]ProviderOptions `yaml:"provider_options"`
	MaxFixRounds      int                        `yaml:"max_fix_rounds"`
	PollMinutes       int                        `yaml:"poll_minutes"` // how often to check open PRs
	RunTimeoutMinutes int                        `yaml:"run_timeout_minutes"`
	// FreshSessionAfterMinutes: the engineer starts a new session, catching up from the files,
	// instead of resuming one idle this long. Claude's prompt cache lasts an hour, so resuming
	// later writes the whole conversation to the cache again. Default 60; negative: always resume.
	FreshSessionAfterMinutes int `yaml:"fresh_session_after_minutes"`
	// Timezone (IANA name, default UTC) for times in the status report and for daily_report.
	Timezone string `yaml:"timezone"`
	// DailyReport, "HH:MM" in timezone: post the status report to log_channel every day. Empty: off.
	DailyReport string `yaml:"daily_report"`
	Apps        []App  `yaml:"apps"`
	// BaseDomain, optional: a bare domain such as "example.com". When set, the business analyst
	// agrees a web address (<name>.<base_domain>) for a new app or site, or a repo's first address,
	// and the factory posts a routing hand-off for the admin once the request's PRs merge. Unset:
	// neither happens.
	BaseDomain string `yaml:"base_domain"`
	// DataAccess, optional: read-only MCP servers some roles get (e.g. GET-only views of the apps).
	DataAccess *DataAccess `yaml:"data_access"`
	// StepOwners, optional: the names a PR's "After merging" steps may give as who does them.
	// Unset: Owner and Admin. Check posts name the owner with the first and the admin with the second.
	StepOwners []string `yaml:"step_owners"`
	// OwnerAccounts, optional: the accounts (e-mail addresses) whose presses from another page (a file in
	// <data_dir>/state/presses/in) the factory applies. Unset: no such press is ever applied.
	OwnerAccounts []string `yaml:"owner_accounts"`
	// AutoChecks, optional: after a merge the factory checks the plain facts the business analyst wrote as
	// `factory` steps itself, read-only, and posts what it found in the request's thread. Unset or not
	// enabled: nothing of the kind happens, and a `factory` step is treated as an owner step.
	AutoChecks *AutoChecks `yaml:"auto_checks"`
}

// AutoChecks configures the checks the factory does itself after a merge. A missing credentials file or
// browser is never a config error: the checks that need them come back as "needs a person" instead.
type AutoChecks struct {
	Enabled         bool   `yaml:"enabled"`
	CredentialsFile string `yaml:"credentials_file"`  // host file of view-only accounts (JSON); optional
	Browser         string `yaml:"browser"`           // headless Chromium binary, for screenshots; optional
	LiveWaitMinutes int    `yaml:"live_wait_minutes"` // how long to wait for a merge to be live; default 60
	LivePollMinutes int    `yaml:"live_poll_minutes"` // how often to read the version addresses; default 3
	// Desk: the admin desk's read and browser after-merging steps, which the factory checks itself.
	Desk DeskChecks `yaml:"desk"`
}

// DeskChecks configures the checks of the admin desk's read and browser after-merging steps: how often and
// for how long a step whose result isn't there yet is tried again, and the weekly summary.
type DeskChecks struct {
	RetryHours     int    `yaml:"retry_hours"`     // between tries; default 6
	RetryDays      int    `yaml:"retry_days"`      // how long from the step's due time; default 3
	SummaryChannel string `yaml:"summary_channel"` // channel ID for the weekly summary; default the log channel
	SummaryDay     string `yaml:"summary_day"`     // monday..sunday; default monday
	SummaryTime    string `yaml:"summary_time"`    // HH:MM in the suite's time zone; default 08:00
}

// Retry is retry_hours with its default.
func (d DeskChecks) Retry() time.Duration {
	if d.RetryHours <= 0 {
		return 6 * time.Hour
	}
	return time.Duration(d.RetryHours) * time.Hour
}

// Window is retry_days with its default.
func (d DeskChecks) Window() time.Duration {
	if d.RetryDays <= 0 {
		return 72 * time.Hour
	}
	return time.Duration(d.RetryDays) * 24 * time.Hour
}

// Days is the window in whole days, for messages.
func (d DeskChecks) Days() int { return int(d.Window() / (24 * time.Hour)) }

var weekdays = map[string]time.Weekday{"sunday": time.Sunday, "monday": time.Monday, "tuesday": time.Tuesday,
	"wednesday": time.Wednesday, "thursday": time.Thursday, "friday": time.Friday, "saturday": time.Saturday}

var channelIDRE = regexp.MustCompile(`^[A-Z0-9]{8,12}$`)

// Summary is the weekly summary's day and time, with their defaults.
func (d DeskChecks) Summary() (day time.Weekday, hour, min int) {
	day, hour = time.Monday, 8
	if w, ok := weekdays[strings.ToLower(strings.TrimSpace(d.SummaryDay))]; ok {
		day = w
	}
	if t, err := time.Parse("15:04", strings.TrimSpace(d.SummaryTime)); err == nil {
		hour, min = t.Hour(), t.Minute()
	}
	return day, hour, min
}

func (d DeskChecks) validate() []string {
	var errs []string
	if d.RetryHours < 0 {
		errs = append(errs, "auto_checks: desk.retry_hours must not be negative")
	}
	if d.RetryDays < 0 {
		errs = append(errs, "auto_checks: desk.retry_days must not be negative")
	}
	if v := strings.TrimSpace(d.SummaryDay); v != "" {
		if _, ok := weekdays[strings.ToLower(v)]; !ok {
			errs = append(errs, fmt.Sprintf("auto_checks: desk.summary_day %q must be a day of the week (monday … sunday)", v))
		}
	}
	if v := strings.TrimSpace(d.SummaryTime); v != "" {
		if _, err := time.Parse("15:04", v); err != nil {
			errs = append(errs, fmt.Sprintf("auto_checks: desk.summary_time %q must be HH:MM", v))
		}
	}
	if v := d.SummaryChannel; v != "" && !channelIDRE.MatchString(v) {
		errs = append(errs, fmt.Sprintf("auto_checks: desk.summary_channel %q must be a channel ID", v))
	}
	return errs
}

// AutoChecksOn reports whether the suite turns on the factory's own checks.
func (c *Config) AutoChecksOn() bool { return c != nil && c.AutoChecks != nil && c.AutoChecks.Enabled }

// LiveWait is live_wait_minutes with its default.
func (a *AutoChecks) LiveWait() time.Duration {
	if a == nil || a.LiveWaitMinutes == 0 {
		return 60 * time.Minute
	}
	return time.Duration(a.LiveWaitMinutes) * time.Minute
}

// LivePoll is live_poll_minutes with its default.
func (a *AutoChecks) LivePoll() time.Duration {
	if a == nil || a.LivePollMinutes == 0 {
		return 3 * time.Minute
	}
	return time.Duration(a.LivePollMinutes) * time.Minute
}

// ProviderEntry is one entry in a role's provider list.
type ProviderEntry struct {
	Provider string `yaml:"provider"`
	Model    string `yaml:"model"`
}

// ProviderOptions are one provider's settings.
type ProviderOptions struct {
	// AccountLabel: a short name the owner picks so factories on the same sign-in can be told apart
	// (at most 16 letters, digits, spaces, - and _). Empty: no label.
	AccountLabel string `yaml:"account_label"`
}

// AccountLabel is a provider's account label, trimmed; "" when unset.
func (c *Config) AccountLabel(provider string) string {
	if c == nil {
		return ""
	}
	return strings.TrimSpace(c.ProviderOptions[provider].AccountLabel)
}

// validateProviderOptions checks provider_options. Errors never repeat a label's value, so a mistyped
// e-mail address doesn't reach the start-up log.
func (c *Config) validateProviderOptions() []string {
	var errs []string
	names := make([]string, 0, len(c.ProviderOptions))
	for n := range c.ProviderOptions {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		if !c.ProviderOn(n) {
			errs = append(errs, fmt.Sprintf("provider_options: provider %q is not turned on (claude, or one in providers)", n))
			continue
		}
		l := c.AccountLabel(n)
		switch {
		case strings.Contains(l, "@"):
			errs = append(errs, fmt.Sprintf("provider_options.%s.account_label must not be an e-mail address", n))
		case len([]rune(l)) > 16:
			errs = append(errs, fmt.Sprintf("provider_options.%s.account_label is longer than 16 characters", n))
		case strings.IndexFunc(l, func(r rune) bool {
			return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != ' ' && r != '-' && r != '_'
		}) >= 0:
			errs = append(errs, fmt.Sprintf("provider_options.%s.account_label may only hold letters, digits, spaces, - and _", n))
		}
	}
	return errs
}

// ProviderRoles are the roles role_providers may name.
var ProviderRoles = []string{"business-analyst", "engineer", "e2e-tester"}

// Entries returns a role's provider list: role_providers when it has one, else claude with the
// role's model from models.
func (c *Config) Entries(role string) []ProviderEntry {
	if l := c.RoleProviders[role]; len(l) > 0 {
		return l
	}
	return []ProviderEntry{{Provider: "claude", Model: c.Models[role]}}
}

// ProviderOn reports whether a provider is turned on: claude always, others when in providers.
func (c *Config) ProviderOn(name string) bool {
	return name == "claude" || slices.Contains(c.Providers, name)
}

// Notes are start-up notes about the settings: a role named in both models and role_providers.
func (c *Config) Notes() []string {
	var out []string
	for _, role := range ProviderRoles {
		if _, ok := c.Models[role]; ok && len(c.RoleProviders[role]) > 0 {
			out = append(out, fmt.Sprintf("role %s: role_providers is used; models.%s is ignored", role, role))
		}
	}
	return out
}

func (c *Config) validateProviders() []string {
	var errs []string
	roles := make([]string, 0, len(c.RoleProviders))
	for r := range c.RoleProviders {
		roles = append(roles, r)
	}
	sort.Strings(roles)
	for _, role := range roles {
		if !slices.Contains(ProviderRoles, role) {
			errs = append(errs, fmt.Sprintf("role_providers: unknown role %q (roles: %s)", role, strings.Join(ProviderRoles, ", ")))
			continue
		}
		seen := map[string]bool{}
		for _, e := range c.RoleProviders[role] {
			switch {
			case strings.TrimSpace(e.Provider) == "":
				errs = append(errs, fmt.Sprintf("role_providers.%s: an entry has no provider", role))
			case !c.ProviderOn(e.Provider):
				errs = append(errs, fmt.Sprintf("role_providers.%s: provider %q is not in providers", role, e.Provider))
			case seen[e.Provider]:
				errs = append(errs, fmt.Sprintf("role_providers.%s: provider %q is listed twice (one account per provider)", role, e.Provider))
			}
			seen[e.Provider] = true
		}
	}
	return errs
}

// DefaultStepOwners are the step owner names of a suite that sets none.
var DefaultStepOwners = []string{"Owner", "Admin"}

// StepOwnerNames returns the names an "After merging" step may name: step_owners, or the defaults.
func (c *Config) StepOwnerNames() []string {
	if c == nil || len(c.StepOwners) == 0 {
		return append([]string{}, DefaultStepOwners...)
	}
	return append([]string{}, c.StepOwners...)
}

// DataAccess gives some roles read-only MCP servers. Without it, no role gets any.
type DataAccess struct {
	MCPConfig    string   `yaml:"mcp_config"`    // MCP servers JSON; relative to the config file
	AllowedTools []string `yaml:"allowed_tools"` // mcp__<server>[__<tool>]; added to the analyst's allow-list
	Roles        []string `yaml:"roles"`         // business-analyst, engineer, tester (or e2e-tester)
}

// dataRoles maps the role names data_access.roles accepts to the engine's role names.
var dataRoles = map[string]string{
	"business-analyst": "business-analyst",
	"engineer":         "engineer",
	"tester":           "e2e-tester",
	"e2e-tester":       "e2e-tester",
}

// DataAccessFor returns the suite's data_access block when role (business-analyst, engineer,
// e2e-tester; tester also works) is listed in it, or nil.
func (c *Config) DataAccessFor(role string) *DataAccess {
	if c == nil {
		return nil
	}
	return c.DataAccess.forRole(role)
}

// DataAccessForApp is DataAccessFor for one app's requests: the app's own data_access when it
// has one (the suite's is then ignored for it, even for roles the app's block doesn't list),
// otherwise the suite's.
func (c *Config) DataAccessForApp(app *App, role string) *DataAccess {
	if app != nil && app.DataAccess != nil {
		return app.DataAccess.forRole(role)
	}
	return c.DataAccessFor(role)
}

func (d *DataAccess) forRole(role string) *DataAccess {
	if d == nil {
		return nil
	}
	want, ok := dataRoles[role]
	if !ok {
		return nil
	}
	for _, r := range d.Roles {
		if dataRoles[r] == want {
			return d
		}
	}
	return nil
}

func (d *DataAccess) validate() []string {
	var errs []string
	add := func(f string, a ...any) { errs = append(errs, "data_access: "+fmt.Sprintf(f, a...)) }
	if d.MCPConfig == "" {
		add("mcp_config is required")
	}
	if len(d.AllowedTools) == 0 {
		add("allowed_tools is required (e.g. [mcp__shop])")
	}
	valid := true
	for _, t := range d.AllowedTools {
		if !validMCPTool(t) {
			add("allowed_tools: %q is not an MCP tool (mcp__<server>[__<tool>])", t)
			valid = false
		}
	}
	if d.MCPConfig != "" {
		if _, err := MCPServers(d.MCPConfig); err != nil {
			add("%v", err)
		} else if valid {
			if err := CheckMCPTools(d.MCPConfig, d.AllowedTools); err != nil {
				add("%v", err)
			}
		}
	}
	if len(d.Roles) == 0 {
		add("roles is required (business-analyst, engineer, tester)")
	}
	for _, r := range d.Roles {
		if _, ok := dataRoles[r]; !ok {
			add("roles: unknown role %q (business-analyst, engineer, tester)", r)
		}
	}
	return errs
}

type Channel struct {
	ID   string `yaml:"id"`
	Name string `yaml:"name"` // checked against Slack at startup
}

// App is one channel and the repos it works on.
type App struct {
	Key        string  `yaml:"key"`
	Name       string  `yaml:"name"`
	RolePrefix string  `yaml:"role_prefix"` // "CM" -> "CM Business Analyst"
	Enabled    bool    `yaml:"enabled"`
	Channel    Channel `yaml:"channel"`
	IssueRepo  string  `yaml:"issue_repo"` // owner/name where request issues live
	Repos      []Repo  `yaml:"repos"`      // the first repo holds docs/changes/
	// DataAccess, optional: this app's own read-only MCP servers. When set, it replaces the
	// suite's data_access for this app's requests (no merging), so each app can be scoped to
	// its own data.
	DataAccess *DataAccess `yaml:"data_access"`
}

type Repo struct {
	Name     string   `yaml:"name"`     // folder under repos_dir
	Upstream string   `yaml:"upstream"` // owner/name, read-only for the machine user
	Fork     string   `yaml:"fork"`     // owner/name the machine user pushes to
	Checks   []string `yaml:"checks"`   // shell commands that must pass, run in the repo
	Base     string   `yaml:"base"`     // branch on upstream that work starts from and PRs target; default main

	// LiveURL is where the deployed app is opened, e.g. "https://shop.example.com". The business
	// analyst links the steps for checking a merged change to pages under it. It's posted in Slack
	// and given to the role, so it must hold no secret. It is also the repo's public address: with
	// base_domain set, a repo without it may be offered one when a request gives it a web address.
	LiveURL string `yaml:"live_url"`

	// Migrations, when set: once a request's PRs merge, each migration file the PR added is posted
	// in the thread with the commands that apply it, and a line to hand it to Claude instead.
	Migrations *Migrations `yaml:"migrations"`

	// VersionURL, optional: a public address (no sign-in) that answers with JSON holding the commit the
	// deployed app runs. The factory's own checks wait until it reports a request's merge commit.
	VersionURL string `yaml:"version_url"`
	// VersionCommitField is the JSON field (dotted path) of the commit at version_url; default "commit".
	VersionCommitField string `yaml:"version_commit_field"`
	// CheckerAccount, optional: the name of the view-only account (in auto_checks.credentials_file) the
	// factory's own checks use for this repo's pages behind sign-in.
	CheckerAccount string `yaml:"checker_account"`
}

// CommitField is version_commit_field with its default.
func (r Repo) CommitField() string {
	if f := strings.TrimSpace(r.VersionCommitField); f != "" {
		return f
	}
	return "commit"
}

// Migrations says where a repo's database migrations live and how Phil applies one. The factory
// only posts these; it never runs them.
type Migrations struct {
	Dir string `yaml:"dir"` // folder in the repo, e.g. "migrations"
	// Apply is the commands that apply one migration, posted as is with {number} (the file name's
	// leading digits), {file} (its path in the repo) and {sql} (its Up section) filled in.
	Apply string `yaml:"apply"`
	// Target names where it's applied, for the hand-off line, e.g. "the production core database on CT 114".
	Target string `yaml:"target"`
	// Auto: the app applies its own migrations when it starts, so there's nothing to run: the
	// delivery message only says so, and nothing is posted on merge.
	Auto bool `yaml:"auto"`
}

// DefaultBase is a repo's base branch when its config leaves base blank.
const DefaultBase = "main"

// BaseBranch returns the repo's base branch on its upstream: base, trimmed, or DefaultBase.
func (r Repo) BaseBranch() string {
	if b := strings.TrimSpace(r.Base); b != "" {
		return b
	}
	return DefaultBase
}

func Load(path string) (*Config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var c Config
	if err := yaml.Unmarshal(b, &c); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	for i := range c.Apps {
		for j := range c.Apps[i].Repos {
			c.Apps[i].Repos[j].Base = c.Apps[i].Repos[j].BaseBranch()
		}
	}
	c.BaseDomain = strings.ToLower(strings.TrimSpace(c.BaseDomain))
	if c.RulesFile != "" && !filepath.IsAbs(c.RulesFile) {
		c.RulesFile = filepath.Join(filepath.Dir(path), c.RulesFile)
	}
	blocks := []*DataAccess{c.DataAccess}
	for i := range c.Apps {
		blocks = append(blocks, c.Apps[i].DataAccess)
	}
	for _, d := range blocks {
		if d != nil && d.MCPConfig != "" && !filepath.IsAbs(d.MCPConfig) {
			d.MCPConfig = filepath.Join(filepath.Dir(path), d.MCPConfig)
		}
	}
	if c.MaxFixRounds == 0 {
		c.MaxFixRounds = 3
	}
	if c.PollMinutes == 0 {
		c.PollMinutes = 10
	}
	if c.RunTimeoutMinutes == 0 {
		c.RunTimeoutMinutes = 120
	}

	return &c, c.validate()
}

func (c *Config) validate() error {
	var errs []string
	if c.Suite == "" {
		errs = append(errs, "suite is required")
	}
	if len(c.Owners) == 0 {
		errs = append(errs, "owners needs at least one Slack member ID")
	}
	for _, o := range c.Owners {
		if !strings.HasPrefix(o, "U") && !strings.HasPrefix(o, "W") {
			errs = append(errs, fmt.Sprintf("owner %q is not a Slack member ID", o))
		}
	}
	if c.LogChannel.ID == "" {
		errs = append(errs, "log_channel.id is required")
	}
	if c.DataDir == "" || c.ReposDir == "" {
		errs = append(errs, "data_dir and repos_dir are required")
	}
	if _, err := time.LoadLocation(c.Timezone); err != nil {
		errs = append(errs, fmt.Sprintf("timezone %q: %v", c.Timezone, err))
	}
	if c.DailyReport != "" {
		if _, _, ok := c.DailyReportAt(); !ok {
			errs = append(errs, fmt.Sprintf("daily_report %q must be HH:MM (24-hour)", c.DailyReport))
		}
	}
	if c.BaseDomain != "" && !ValidHost(c.BaseDomain) {
		errs = append(errs, fmt.Sprintf("base_domain %q must be a bare domain such as example.com (no scheme, path, spaces or leading dot)", c.BaseDomain))
	}
	seen := map[string]bool{}
	for _, a := range c.Apps {
		if seen[a.Channel.ID] {
			errs = append(errs, fmt.Sprintf("channel %s is used by more than one app", a.Channel.ID))
		}
		seen[a.Channel.ID] = true
		for _, r := range a.Repos {
			// base goes into git and gh arguments: no spaces, and never readable as an option.
			if b := r.BaseBranch(); strings.ContainsFunc(b, unicode.IsSpace) || strings.HasPrefix(b, "-") {
				errs = append(errs, fmt.Sprintf("app %q: repo %q: base %q must not contain whitespace or start with \"-\"", a.Key, r.Name, b))
			}
			if r.VersionURL != "" && !validVersionURL(r.VersionURL) {
				errs = append(errs, fmt.Sprintf("app %q: repo %q: version_url %q must be an absolute http(s) address without a user name", a.Key, r.Name, r.VersionURL))
			}
			if r.CheckerAccount != "" && !accountNameRE.MatchString(r.CheckerAccount) {
				errs = append(errs, fmt.Sprintf("app %q: repo %q: checker_account %q may hold only letters, digits, - and _", a.Key, r.Name, r.CheckerAccount))
			}
			if m := r.Migrations; m != nil && strings.Trim(m.Dir, "/ ") == "" {
				errs = append(errs, fmt.Sprintf("app %q: repo %q: migrations.dir is required", a.Key, r.Name))
			}
		}
		if !a.Enabled {
			continue
		}
		if a.Key == "" || a.Name == "" || a.Channel.ID == "" || a.IssueRepo == "" {
			errs = append(errs, fmt.Sprintf("app %q: key, name, channel.id and issue_repo are required", a.Key))
		}
		if len(a.Repos) == 0 {
			errs = append(errs, fmt.Sprintf("app %q: at least one repo is required", a.Key))
		}
		for _, r := range a.Repos {
			if r.Name == "" || r.Upstream == "" || r.Fork == "" {
				errs = append(errs, fmt.Sprintf("app %q: repo needs name, upstream and fork", a.Key))
			}
		}
	}
	ownerSeen := map[string]bool{}
	for _, n := range c.StepOwners {
		switch {
		case strings.TrimSpace(n) == "":
			errs = append(errs, "step_owners: names must not be empty")
		case strings.ContainsAny(n, "[]\n\r"):
			errs = append(errs, fmt.Sprintf("step_owners: %q must not contain brackets or line breaks", n))
		case ownerSeen[strings.ToLower(strings.TrimSpace(n))]:
			errs = append(errs, fmt.Sprintf("step_owners: %q is listed twice", n))
		}
		ownerSeen[strings.ToLower(strings.TrimSpace(n))] = true
	}
	for _, a := range c.OwnerAccounts {
		if !validAccount(a) {
			errs = append(errs, fmt.Sprintf("owner_accounts: %q must be an e-mail address", a))
		}
	}
	if a := c.AutoChecks; a != nil {
		if a.LiveWaitMinutes < 0 {
			errs = append(errs, "auto_checks: live_wait_minutes must not be negative")
		}
		if a.LivePollMinutes < 0 {
			errs = append(errs, "auto_checks: live_poll_minutes must not be negative")
		}
		errs = append(errs, a.Desk.validate()...)
	}
	errs = append(errs, c.validateProviders()...)
	errs = append(errs, c.validateProviderOptions()...)
	if c.DataAccess != nil {
		errs = append(errs, c.DataAccess.validate()...)
	}
	for _, a := range c.Apps {
		if a.DataAccess != nil {
			for _, e := range a.DataAccess.validate() {
				errs = append(errs, fmt.Sprintf("app %q: %s", a.Key, e))
			}
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("config: %s", strings.Join(errs, "; "))
	}
	return nil
}

// AppByChannel returns the enabled app for a channel, or nil.
func (c *Config) AppByChannel(id string) *App {
	for i := range c.Apps {
		if c.Apps[i].Enabled && c.Apps[i].Channel.ID == id {
			return &c.Apps[i]
		}
	}
	return nil
}

var accountNameRE = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// validVersionURL reports whether u is an absolute http(s) address with a host and no user info.
func validVersionURL(u string) bool {
	p, err := url.Parse(strings.TrimSpace(u))
	return err == nil && (p.Scheme == "https" || p.Scheme == "http") && p.Host != "" && p.User == nil
}

// validAccount reports whether a looks like an e-mail address: one @ with text on both sides, no spaces.
func validAccount(a string) bool {
	user, host, ok := strings.Cut(a, "@")
	return ok && user != "" && host != "" && !strings.Contains(host, "@") && !strings.ContainsFunc(a, unicode.IsSpace)
}

// IsOwnerAccount reports whether addr is one of owner_accounts (exact match, ignoring case and outer spaces).
func (c *Config) IsOwnerAccount(addr string) bool {
	addr = strings.ToLower(strings.TrimSpace(addr))
	if c == nil || addr == "" {
		return false
	}
	for _, a := range c.OwnerAccounts {
		if strings.ToLower(strings.TrimSpace(a)) == addr {
			return true
		}
	}
	return false
}

func (c *Config) IsOwner(user string) bool {
	for _, o := range c.Owners {
		if o == user {
			return true
		}
	}
	return false
}

// Location is the configured timezone (UTC when unset or unknown).
func (c *Config) Location() *time.Location {
	if loc, err := time.LoadLocation(c.Timezone); err == nil {
		return loc
	}
	return time.UTC
}

// DailyReportAt parses daily_report ("HH:MM").
func (c *Config) DailyReportAt() (hour, min int, ok bool) {
	t, err := time.Parse("15:04", strings.TrimSpace(c.DailyReport))
	if err != nil {
		return 0, 0, false
	}
	return t.Hour(), t.Minute(), true
}

// FreshSessionAfter is fresh_session_after_minutes with its default (60); negative means never.
func (c *Config) FreshSessionAfter() int {
	if c.FreshSessionAfterMinutes == 0 {
		return 60
	}
	return c.FreshSessionAfterMinutes
}

// Model returns the configured model for a role, or "" for Claude Code's default.
func (c *Config) Model(role string) string { return c.Models[role] }

// ValidHost reports whether s is a host name with two or more labels, such as example.com: each
// label 1–63 letters, digits or hyphens, not starting or ending with a hyphen, 253 characters at
// most, and no scheme, path, port, spaces or leading or trailing dot.
func ValidHost(s string) bool {
	if len(s) == 0 || len(s) > 253 {
		return false
	}
	labels := strings.Split(s, ".")
	if len(labels) < 2 {
		return false
	}
	for _, l := range labels {
		if len(l) == 0 || len(l) > 63 || l[0] == '-' || l[len(l)-1] == '-' {
			return false
		}
		for _, r := range l {
			if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-') {
				return false
			}
		}
	}
	return true
}
