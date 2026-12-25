package ledger

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Phil-Win/software-factory/internal/runlog"
)

// R3: saving summaries changes neither ledger.json nor DELIVERED.md, byte for byte, with or
// without titles, and the summary text appears in neither.
func TestSummaryNeverReachesTheLedger(t *testing.T) {
	l, err := runlog.Open(t.TempDir(), "s")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	must(t, l.AddRequest("cm", "o/core", 1, "https://github.com/o/core/issues/1", "Add export", at("2026-12-01T10:00:00Z")))
	must(t, l.Plan("o/core", 1, "feature", "", 4, "small"))
	must(t, l.Approved("o/core", 1, at("2026-12-01T12:00:00Z")))
	addRun(t, l, 1, "engineer", "build", "2026-12-01T12:05:00Z", 4)
	must(t, l.Merged("o/core", 1, at("2026-12-03T10:00:00Z")))

	render := func(titles bool) (string, string) {
		got, err := Build(l.DB(), "s", "v1", at("2026-12-10T00:00:00Z"), Options{Titles: titles})
		if err != nil {
			t.Fatal(err)
		}
		js, err := json.Marshal(got)
		if err != nil {
			t.Fatal(err)
		}
		return string(js), Markdown(got)
	}
	jsA, mdA := render(true)
	pubA, _ := render(false)

	const secret = "Zebra-quartz summary sentence."
	must(t, l.SetSummary("o/core", 1, secret))
	jsB, mdB := render(true)
	pubB, _ := render(false)

	if jsA != jsB || mdA != mdB || pubA != pubB {
		t.Fatalf("ledger output changed after a summary was saved")
	}
	for _, s := range []string{jsB, mdB, pubB} {
		if strings.Contains(s, "Zebra-quartz") || strings.Contains(strings.ToLower(s), "\"summary\"") {
			t.Fatalf("summary leaked into output:\n%s", s)
		}
	}
}
