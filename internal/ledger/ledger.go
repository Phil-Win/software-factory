// Package ledger turns the run log into a report of what the factory delivered and what it
// spent: one row per request, monthly totals and daily usage by role. `factory export` writes it
// as ledger.json (for dashboards such as the watchtower) and DELIVERED.md (a patch log people read).
package ledger

import (
	"database/sql"
	"fmt"
	"sort"
	"strings"
	"time"
)

const SchemaVersion = 1

// Tokens are summed over runs. Cache reads are cheap and dominate the count; compare cost with APIUSD.
type Tokens struct {
	Input      int64 `json:"input"`
	Output     int64 `json:"output"`
	CacheWrite int64 `json:"cache_write"`
	CacheRead  int64 `json:"cache_read"`
}

// Spend is what a set of role runs used.
type Spend struct {
	Runs   int     `json:"runs"`
	Errors int     `json:"errors"`
	Tokens Tokens  `json:"tokens"`
	APIUSD float64 `json:"api_usd"`
	// UnpricedRuns are runs by a provider that can't say what they'd cost at API prices: in Runs and
	// Tokens, not in APIUSD.
	UnpricedRuns int     `json:"unpriced_runs,omitempty"`
	ModelMinutes float64 `json:"model_minutes"`
}

func (s *Spend) add(r run) {
	s.Runs++
	if r.isError {
		s.Errors++
	}
	s.Tokens.Input += r.in
	s.Tokens.Output += r.out
	s.Tokens.CacheWrite += r.cacheW
	s.Tokens.CacheRead += r.cacheR
	s.APIUSD += r.usd
	if r.unpriced {
		s.UnpricedRuns++
	}
	s.ModelMinutes += float64(r.ms) / 60000
}

// Request is one request's row.
type Request struct {
	IssueRepo string   `json:"issue_repo"`
	Issue     int      `json:"issue"`
	URL       string   `json:"url,omitempty"`
	App       string   `json:"app"`
	Title     string   `json:"title,omitempty"`
	Kind      string   `json:"kind,omitempty"` // feature, fix, rework, chore; empty before it was recorded
	ReworkOf  string   `json:"rework_of,omitempty"`
	Status    string   `json:"status"` // open, merged, split, closed (by a person, without merging)
	PRs       []string `json:"prs,omitempty"`

	CreatedAt  string `json:"created_at,omitempty"`
	ApprovedAt string `json:"approved_at,omitempty"`
	FirstPRAt  string `json:"first_pr_at,omitempty"`
	MergedAt   string `json:"merged_at,omitempty"`

	// The business analyst's estimate of the hours by hand: up front (locked at approval) and
	// after the build (with the diff in view). DeliveredHours is the one counted once merged.
	EstimateUpfront *float64 `json:"estimate_hours_upfront,omitempty"`
	EstimateFinal   *float64 `json:"estimate_hours_final,omitempty"`
	DeliveredHours  float64  `json:"delivered_hours"`
	EstimateSource  string   `json:"estimate_source,omitempty"` // upfront, final

	Spend   Spend            `json:"spend"`
	ByPhase map[string]Spend `json:"by_phase"` // requirements, build, fix, revision
	ByRole  map[string]Spend `json:"by_role"`

	FixRounds    int  `json:"fix_rounds"`    // engineer fix rounds before the PR
	Revisions    int  `json:"revisions"`     // review rounds after the PR
	FirstPass    bool `json:"first_pass"`    // merged with no fix round and no revision
	OwnerTouches *int `json:"owner_touches"` // times a person had to act; null before events were recorded
	Retries      int  `json:"retries"`

	LeadHours         *float64 `json:"lead_hours"`          // request → merged
	ApprovalWaitHours *float64 `json:"approval_wait_hours"` // requirements posted → approved
	ReviewWaitHours   *float64 `json:"review_wait_hours"`   // last PR update → merged
}

// Month totals. Spend counts every run that started in the month; Merged and DeliveredHours
// count requests merged in it.
type Month struct {
	Month           string   `json:"month"` // YYYY-MM
	Merged          int      `json:"merged"`
	DeliveredHours  float64  `json:"delivered_hours"`
	Spend           Spend    `json:"spend"`
	ReworkUSD       float64  `json:"rework_api_usd"`
	ReworkShare     float64  `json:"rework_share"`
	USDPerHour      *float64 `json:"api_usd_per_delivered_hour"`
	FirstPassRate   *float64 `json:"first_pass_rate"`
	MedianLeadHours *float64 `json:"median_lead_hours"`
	OwnerTouches    *int     `json:"owner_touches"` // null when no merged request in the month has tracked events
}

// Day is one day's usage for one app and role (UTC dates).
type Day struct {
	Date string `json:"date"`
	App  string `json:"app"`
	Role string `json:"role"`
	Spend
}

type Ledger struct {
	SchemaVersion int               `json:"schema_version"`
	GeneratedAt   string            `json:"generated_at"`
	Suite         string            `json:"suite"`
	Engine        string            `json:"engine"`
	Method        map[string]string `json:"method"`
	Requests      []Request         `json:"requests"`
	Months        []Month           `json:"months"`
	Days          []Day             `json:"days"`
}

var method = map[string]string{
	"timezone":        "UTC",
	"api_usd":         "What the role runs would have cost at Anthropic API prices (Claude Code's total_cost_usd). The suite runs on a Claude subscription, so this is a yardstick, not a bill.",
	"delivered_hours": "The business analyst's estimate of the hours a competent engineer would need by hand. The up-front estimate (locked when Phil approves the requirements) is used when there is one; requests from before it existed use the post-build estimate.",
	"phases":          "requirements: business analyst before approval. build: spec, acceptance tests, build, final check. fix: engineer fix rounds before the PR. revision: everything after the first PR opened (review feedback, retries).",
	"rework":          "Rework spend is fix and revision runs, plus every run of a request the business analyst classified as rework (redoing something delivered in the last 30 days).",
	"first_pass":      "A merged request that needed no fix round and no revision.",
	"owner_touches":   "Times a person acted on a request: the request, answers, approvals, change requests, notes, reviews and retries. Message text is never recorded.",
}

// methodFor is the method notes, with the note on unpriced runs only when there are some (so a
// Claude-only ledger is unchanged).
func methodFor(runs []run) map[string]string {
	for _, r := range runs {
		if r.unpriced {
			m := map[string]string{}
			for k, v := range method {
				m[k] = v
			}
			m["unpriced_runs"] = "Runs by a tool that can't say what a run would cost at API prices: counted in runs and tokens, not in api_usd."
			return m
		}
	}
	return method
}

type run struct {
	repo, app, role, step string
	issue                 int
	started               time.Time
	ms                    int64
	in, out, cacheW       int64
	cacheR                int64
	usd                   float64
	unpriced              bool
	isError               bool
}

type key struct {
	repo  string
	issue int
}

type event struct {
	actor, kind string
	at          time.Time
}

// Options control what the export includes.
type Options struct {
	// Titles includes request titles and URLs. Leave them out for a public sink.
	Titles bool
}

// Build reads the run log database and builds the ledger.
func Build(db *sql.DB, suite, engine string, now time.Time, o Options) (*Ledger, error) {
	runs, err := loadRuns(db)
	if err != nil {
		return nil, err
	}
	reqs := map[key]*Request{}
	var order []key
	get := func(k key, app string) *Request {
		if r := reqs[k]; r != nil {
			return r
		}
		r := &Request{IssueRepo: k.repo, Issue: k.issue, App: app, Status: "open",
			ByPhase: map[string]Spend{}, ByRole: map[string]Spend{}}
		reqs[k] = r
		order = append(order, k)
		return r
	}

	rows, err := db.Query(`SELECT issue_repo, issue, app, COALESCE(url,''), COALESCE(title,''), COALESCE(kind,''),
		COALESCE(rework_of,''), estimate_hours, created_at, COALESCE(approved_at,''), COALESCE(first_pr_at,''),
		COALESCE(merged_at,''), outcome FROM requests ORDER BY created_at`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var k key
		var app, url, title, kind, rework, created, approved, firstPR, merged, outcome string
		var est sql.NullFloat64
		if err := rows.Scan(&k.repo, &k.issue, &app, &url, &title, &kind, &rework, &est, &created, &approved, &firstPR, &merged, &outcome); err != nil {
			rows.Close()
			return nil, err
		}
		r := get(k, app)
		r.URL, r.Title, r.Kind, r.ReworkOf, r.Status = url, title, kind, rework, outcome
		r.CreatedAt, r.ApprovedAt, r.FirstPRAt, r.MergedAt = created, approved, firstPR, merged
		if est.Valid && est.Float64 > 0 {
			v := est.Float64
			r.EstimateUpfront = &v
		}
	}
	rows.Close()

	// Requests seen only in runs (from before the ledger existed).
	// Runs are in start order, so the first one dates such a request.
	for _, rn := range runs {
		if r := get(key{rn.repo, rn.issue}, rn.app); r.CreatedAt == "" {
			r.CreatedAt = rn.started.UTC().Format(time.RFC3339)
		}
	}

	if err := eachRow(db, `SELECT issue_repo, issue, url, opened_at FROM prs ORDER BY opened_at`, func(s func(...any) error) error {
		var k key
		var url, opened string
		if err := s(&k.repo, &k.issue, &url, &opened); err != nil {
			return err
		}
		if r := reqs[k]; r != nil {
			r.PRs = append(r.PRs, url)
			if r.FirstPRAt == "" {
				r.FirstPRAt = opened
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	if err := eachRow(db, `SELECT issue_repo, issue, hours FROM estimates`, func(s func(...any) error) error {
		var k key
		var h float64
		if err := s(&k.repo, &k.issue, &h); err != nil {
			return err
		}
		if r := reqs[k]; r != nil && h > 0 {
			r.EstimateFinal = &h
		}
		return nil
	}); err != nil {
		return nil, err
	}
	events := map[key][]event{}
	if err := eachRow(db, `SELECT issue_repo, issue, actor, kind, at FROM events ORDER BY at, id`, func(s func(...any) error) error {
		var k key
		var e event
		var at string
		if err := s(&k.repo, &k.issue, &e.actor, &e.kind, &at); err != nil {
			return err
		}
		e.at = parse(at)
		events[k] = append(events[k], e)
		return nil
	}); err != nil {
		return nil, err
	}

	// Runs → per-request spend by phase and role, monthly spend and rework, daily usage.
	months := map[string]*Month{}
	month := func(m string) *Month {
		if months[m] == nil {
			months[m] = &Month{Month: m}
		}
		return months[m]
	}
	days := map[[3]string]*Day{}
	for _, rn := range runs {
		r := reqs[key{rn.repo, rn.issue}]
		ph := phase(rn, r.FirstPRAt)
		r.Spend.add(rn)
		s := r.ByPhase[ph]
		s.add(rn)
		r.ByPhase[ph] = s
		s = r.ByRole[rn.role]
		s.add(rn)
		r.ByRole[rn.role] = s
		if strings.HasPrefix(rn.step, "fix-") && ph == "fix" {
			r.FixRounds++
		}
		if rn.step == "revise" {
			r.Revisions++
		}
		m := month(rn.started.UTC().Format("2006-01"))
		m.Spend.add(rn)
		if ph == "fix" || ph == "revision" || r.Kind == "rework" {
			m.ReworkUSD += rn.usd
		}
		dk := [3]string{rn.started.UTC().Format("2006-01-02"), rn.app, rn.role}
		if days[dk] == nil {
			days[dk] = &Day{Date: dk[0], App: dk[1], Role: dk[2]}
		}
		days[dk].Spend.add(rn)
	}

	leads := map[string][]float64{}
	firstPass := map[string][2]int{}
	l := &Ledger{SchemaVersion: SchemaVersion, GeneratedAt: now.UTC().Format(time.RFC3339), Suite: suite, Engine: engine, Method: methodFor(runs)}
	for _, k := range order {
		r := reqs[k]
		hours, src := DeliveredHours(r.EstimateUpfront, r.EstimateFinal)
		r.EstimateSource = src
		if evs, ok := events[k]; ok {
			n := 0
			for _, e := range evs {
				// Checking it after the merge isn't a touch: touches measure how hands-off delivery was.
				if e.actor == "owner" && !strings.HasPrefix(e.kind, "check_") {
					n++
					if e.kind == "retry" {
						r.Retries++
					}
				}
			}
			r.OwnerTouches = &n
			r.ApprovalWaitHours = since(lastBefore(evs, "stage:approval", parse(r.ApprovedAt)), parse(r.ApprovedAt))
			r.ReviewWaitHours = since(lastBefore(evs, "stage:pr", parse(r.MergedAt)), parse(r.MergedAt))
		}
		if r.Status == "merged" {
			r.DeliveredHours = hours
			r.FirstPass = r.ByPhase["fix"].Runs == 0 && r.ByPhase["revision"].Runs == 0
			r.LeadHours = since(parse(r.CreatedAt), parse(r.MergedAt))
			mk := parse(r.MergedAt).UTC().Format("2006-01")
			m := month(mk)
			m.Merged++
			m.DeliveredHours += r.DeliveredHours
			if r.OwnerTouches != nil {
				if m.OwnerTouches == nil {
					m.OwnerTouches = new(int)
				}
				*m.OwnerTouches += *r.OwnerTouches
			}
			if r.LeadHours != nil {
				leads[mk] = append(leads[mk], *r.LeadHours)
			}
			fp := firstPass[mk]
			fp[1]++
			if r.FirstPass {
				fp[0]++
			}
			firstPass[mk] = fp
		}
		if !o.Titles {
			r.Title, r.URL, r.PRs = "", "", nil
		}
		l.Requests = append(l.Requests, *r)
	}
	for _, m := range months {
		if m.Spend.APIUSD > 0 {
			m.ReworkShare = round(m.ReworkUSD / m.Spend.APIUSD)
		}
		if m.DeliveredHours > 0 {
			v := round(m.Spend.APIUSD / m.DeliveredHours)
			m.USDPerHour = &v
		}
		if fp := firstPass[m.Month]; fp[1] > 0 {
			v := round(float64(fp[0]) / float64(fp[1]))
			m.FirstPassRate = &v
		}
		m.MedianLeadHours = median(leads[m.Month])
		l.Months = append(l.Months, *m)
	}
	sort.Slice(l.Months, func(i, j int) bool { return l.Months[i].Month < l.Months[j].Month })
	for _, d := range days {
		l.Days = append(l.Days, *d)
	}
	sort.Slice(l.Days, func(i, j int) bool {
		a, b := l.Days[i], l.Days[j]
		if a.Date != b.Date {
			return a.Date < b.Date
		}
		if a.App != b.App {
			return a.App < b.App
		}
		return a.Role < b.Role
	})
	return l, nil
}

// DeliveredHours is the hours a merged request counts for: the up-front estimate when there is
// one (> 0), otherwise the post-build estimate (> 0). source is "upfront", "final" or "".
// The coordinator's Merged message uses it too, so the two can't disagree.
func DeliveredHours(upfront, final *float64) (hours float64, source string) {
	switch {
	case upfront != nil && *upfront > 0:
		return *upfront, "upfront"
	case final != nil && *final > 0:
		return *final, "final"
	}
	return 0, ""
}

// phase sorts a run into requirements, build, fix or revision.
func phase(rn run, firstPR string) string {
	switch {
	case firstPR != "" && rn.started.After(parse(firstPR)): // timestamps are to the second
		return "revision"
	case rn.step == "requirements":
		return "requirements"
	case strings.HasPrefix(rn.step, "fix-"):
		return "fix"
	}
	return "build"
}

func loadRuns(db *sql.DB) ([]run, error) {
	var out []run
	err := eachRow(db, `SELECT issue_repo, issue, app, role, step, started_at, COALESCE(duration_ms,0), COALESCE(input_tokens,0),
		COALESCE(output_tokens,0), COALESCE(cache_creation_tokens,0), COALESCE(cache_read_tokens,0), COALESCE(cost_usd,0), cost_usd IS NULL, is_error
		FROM runs ORDER BY started_at, id`, func(s func(...any) error) error {
		var r run
		var started string
		if err := s(&r.repo, &r.issue, &r.app, &r.role, &r.step, &started, &r.ms, &r.in, &r.out, &r.cacheW, &r.cacheR, &r.usd, &r.unpriced, &r.isError); err != nil {
			return err
		}
		r.started = parse(started)
		out = append(out, r)
		return nil
	})
	return out, err
}

func eachRow(db *sql.DB, q string, f func(scan func(...any) error) error) error {
	rows, err := db.Query(q)
	if err != nil {
		return fmt.Errorf("%s: %w", strings.Fields(q)[3], err)
	}
	defer rows.Close()
	for rows.Next() {
		if err := f(rows.Scan); err != nil {
			return err
		}
	}
	return rows.Err()
}

func parse(s string) time.Time {
	t, _ := time.Parse(time.RFC3339, s)
	return t
}

// lastBefore is the time of the last event of kind at or before t.
func lastBefore(evs []event, kind string, t time.Time) time.Time {
	var last time.Time
	if t.IsZero() {
		return last
	}
	for _, e := range evs {
		if e.kind == kind && !e.at.After(t) {
			last = e.at
		}
	}
	return last
}

func since(from, to time.Time) *float64 {
	if from.IsZero() || to.IsZero() || to.Before(from) {
		return nil
	}
	v := round(to.Sub(from).Hours())
	return &v
}

func median(xs []float64) *float64 {
	if len(xs) == 0 {
		return nil
	}
	s := append([]float64{}, xs...)
	sort.Float64s(s)
	v := s[len(s)/2]
	if len(s)%2 == 0 {
		v = (s[len(s)/2-1] + s[len(s)/2]) / 2
	}
	v = round(v)
	return &v
}

func round(v float64) float64 { return float64(int64(v*100+0.5)) / 100 }
