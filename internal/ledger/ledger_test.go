package ledger

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/Phil-Win/software-factory/internal/claude"
	"github.com/Phil-Win/software-factory/internal/runlog"
)

func at(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return t
}

func addRun(t *testing.T, l *runlog.Log, issue int, role, step, start string, usd float64) {
	t.Helper()
	r := &claude.Result{Started: at(start), Ended: at(start).Add(time.Minute), DurationMS: 60000, TotalCostUSD: usd,
		Usage: claude.Usage{OutputTokens: 1000}}
	if err := l.Run("cm", "o/core", issue, role, step, r, nil); err != nil {
		t.Fatal(err)
	}
}

func TestBuild(t *testing.T) {
	l, err := runlog.Open(t.TempDir(), "s")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()

	// #1: a feature with a fix round and a review revision, merged in December.
	must(t, l.AddRequest("cm", "o/core", 1, "https://github.com/o/core/issues/1", "Add | export", at("2026-12-01T10:00:00Z")))
	must(t, l.Plan("o/core", 1, "feature", "", 4, "small"))
	must(t, l.Approved("o/core", 1, at("2026-12-01T12:00:00Z")))
	must(t, l.Plan("o/core", 1, "feature", "", 40, "changed after approval: must be ignored"))
	addRun(t, l, 1, "business-analyst", "requirements", "2026-12-01T10:05:00Z", 1)
	addRun(t, l, 1, "engineer", "build", "2026-12-01T12:05:00Z", 4)
	addRun(t, l, 1, "engineer", "fix-1", "2026-12-01T12:30:00Z", 2)
	addRun(t, l, 1, "business-analyst", "final-check", "2026-12-01T12:40:00Z", 1)
	must(t, l.Estimate("o/core", 1, 5, "post-build"))
	addPRAt(t, l, 1, "https://github.com/o/core/pull/9", "2026-12-01T13:00:00Z")
	addRun(t, l, 1, "engineer", "revise", "2026-12-02T09:00:00Z", 2)
	must(t, l.Merged("o/core", 1, at("2026-12-03T10:00:00Z")))

	// #2: rework of #1, still open. All its spend counts as rework.
	must(t, l.AddRequest("cm", "o/core", 2, "https://github.com/o/core/issues/2", "Fix export", at("2026-12-05T10:00:00Z")))
	must(t, l.Plan("o/core", 2, "rework", "o/core#1", 1, "tiny"))
	addRun(t, l, 2, "engineer", "build", "2026-12-05T11:00:00Z", 2)

	// #3: from before the ledger: runs and a post-build estimate only.
	addRun(t, l, 3, "engineer", "build", "2026-11-20T11:00:00Z", 3)
	must(t, l.Estimate("o/core", 3, 2, ""))

	got, err := Build(l.DB(), "s", "v1", at("2026-12-10T00:00:00Z"), Options{Titles: true})
	if err != nil {
		t.Fatal(err)
	}
	byIssue := map[int]Request{}
	for _, r := range got.Requests {
		byIssue[r.Issue] = r
	}
	r1 := byIssue[1]
	if r1.Status != "merged" || r1.DeliveredHours != 4 || r1.EstimateSource != "upfront" || r1.FirstPass ||
		r1.FixRounds != 1 || r1.Revisions != 1 || r1.Spend.APIUSD != 10 || r1.Spend.Runs != 5 {
		t.Fatalf("#1: %+v", r1)
	}
	if r1.ByPhase["requirements"].APIUSD != 1 || r1.ByPhase["build"].APIUSD != 5 || r1.ByPhase["fix"].APIUSD != 2 || r1.ByPhase["revision"].APIUSD != 2 {
		t.Fatalf("#1 phases: %+v", r1.ByPhase)
	}
	if r1.LeadHours == nil || *r1.LeadHours != 48 || r1.OwnerTouches != nil {
		t.Fatalf("#1 lead/touches: %v %v", r1.LeadHours, r1.OwnerTouches)
	}
	if r3 := byIssue[3]; r3.Status != "open" || r3.CreatedAt != "2026-11-20T11:00:00Z" || r3.EstimateSource != "final" {
		t.Fatalf("#3: %+v", r3)
	}

	if len(got.Months) != 2 || got.Months[0].Month != "2026-11" {
		t.Fatalf("months: %+v", got.Months)
	}
	dec := got.Months[1]
	// December spend: #1 10 + #2 2 = 12; rework: fix 2 + revision 2 + #2 2 = 6.
	if dec.Merged != 1 || dec.DeliveredHours != 4 || dec.Spend.APIUSD != 12 || dec.ReworkUSD != 6 || dec.ReworkShare != 0.5 ||
		dec.USDPerHour == nil || *dec.USDPerHour != 3 || dec.FirstPassRate == nil || *dec.FirstPassRate != 0 {
		t.Fatalf("december: %+v", dec)
	}
	if len(got.Days) == 0 || got.Days[0].Date != "2026-11-20" {
		t.Fatalf("days: %+v", got.Days)
	}

	md := Markdown(got)
	for _, want := range []string{"[Add \\| export](https://github.com/o/core/issues/1)", "### 2026-12", "| 2026-12 | 1 | 4.0 |", "## Open", "o/core#3"} {
		if !strings.Contains(md, want) {
			t.Errorf("markdown lacks %q:\n%s", want, md)
		}
	}

	// Without titles, nothing names the request.
	pub, err := Build(l.DB(), "s", "v1", at("2026-12-10T00:00:00Z"), Options{})
	if err != nil {
		t.Fatal(err)
	}
	js, _ := json.Marshal(pub)
	if strings.Contains(string(js), "export") || strings.Contains(string(js), "pull/9") {
		t.Fatalf("titles leaked: %s", js)
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func addPRAt(t *testing.T, l *runlog.Log, issue int, url, opened string) {
	t.Helper()
	must(t, l.AddPR("o/core", issue, url))
	_, err := l.DB().Exec(`UPDATE prs SET opened_at=? WHERE url=?`, opened, url)
	must(t, err)
	_, err = l.DB().Exec(`UPDATE requests SET first_pr_at=? WHERE issue_repo='o/core' AND issue=?`, opened, issue)
	must(t, err)
}
