package ledger

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Phil-Win/software-factory/internal/runlog"
)

// R9: a request closed without merging has status "closed" and counts toward no delivery total.
func TestBuildClosedRequest(t *testing.T) {
	l, err := runlog.Open(t.TempDir(), "s")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()

	// #1 merged; #2 closed after some work; #3 merged then (wrongly) marked closed: stays merged.
	must(t, l.AddRequest("cm", "o/core", 1, "https://github.com/o/core/issues/1", "Shipped", at("2026-12-01T10:00:00Z")))
	must(t, l.Plan("o/core", 1, "feature", "", 4, "small"))
	must(t, l.Approved("o/core", 1, at("2026-12-01T12:00:00Z")))
	addRun(t, l, 1, "engineer", "build", "2026-12-01T12:05:00Z", 4)
	must(t, l.Merged("o/core", 1, at("2026-12-03T10:00:00Z")))

	must(t, l.AddRequest("cm", "o/core", 2, "https://github.com/o/core/issues/2", "Dropped", at("2026-12-05T10:00:00Z")))
	must(t, l.Plan("o/core", 2, "feature", "", 6, "medium"))
	must(t, l.Approved("o/core", 2, at("2026-12-05T11:00:00Z")))
	addRun(t, l, 2, "engineer", "build", "2026-12-05T11:05:00Z", 3)
	must(t, l.Outcome("o/core", 2, "closed"))

	must(t, l.Outcome("o/core", 1, "closed"))

	got, err := Build(l.DB(), "s", "v1", at("2026-12-10T00:00:00Z"), Options{Titles: true})
	if err != nil {
		t.Fatal(err)
	}
	by := map[int]Request{}
	for _, r := range got.Requests {
		by[r.Issue] = r
	}
	if r := by[2]; r.Status != "closed" || r.DeliveredHours != 0 || r.Spend.APIUSD != 3 {
		t.Fatalf("closed row: %+v", r)
	}
	if r := by[1]; r.Status != "merged" || r.DeliveredHours != 4 {
		t.Fatalf("merged row changed: %+v", r)
	}
	var dec *Month
	for i := range got.Months {
		if got.Months[i].Month == "2026-12" {
			dec = &got.Months[i]
		}
	}
	if dec == nil || dec.Merged != 1 || dec.DeliveredHours != 4 {
		t.Fatalf("december must count only the merged request: %+v", dec)
	}

	if _, err := json.Marshal(got); err != nil {
		t.Fatal(err)
	}
	md := Markdown(got)
	i := strings.Index(md, "## Closed without merging")
	if i < 0 {
		t.Fatalf("markdown lacks the closed section:\n%s", md)
	}
	closed := md[i:]
	if !strings.Contains(closed, "Dropped") {
		t.Errorf("closed request not under its section:\n%s", md)
	}
	if strings.Contains(md, "## Open") {
		t.Errorf("closed request filed under Open:\n%s", md)
	}
	if strings.Contains(md[:i], "Dropped") {
		t.Errorf("closed request listed before its section:\n%s", md)
	}
}
