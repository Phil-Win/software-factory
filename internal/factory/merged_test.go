package factory

import (
	"testing"
	"time"

	"github.com/Phil-Win/software-factory/internal/runlog"
)

// R16: hours show whole when whole, otherwise with one decimal.
func TestFmtHours(t *testing.T) {
	for in, want := range map[float64]string{18: "18", 2.5: "2.5", 0.5: "0.5", 18.04: "18", 19.96: "20", 2.26: "2.3", 120: "120"} {
		if got := fmtHours(in); got != want {
			t.Errorf("fmtHours(%v) = %q, want %q", in, got, want)
		}
	}
}

// R15, R16, R17: the Merged line (thread adds the emoji and deploy sentence; the close comment
// uses it as is).
func TestMergedSummary(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	tot := runlog.Totals{Runs: 7, OutputTokens: 12300, Minutes: 42, CostUSD: 18.01}
	const usage = "7 role runs, 12.3k output tokens, 42 min of model time, ~$18.01 API-equivalent"
	cases := []struct {
		name           string
		upfront, final *float64
		want           string
	}{
		{"up-front and post-build differ", f(18), f(20),
			"Merged. About 18 h of engineering by hand (20 h by the post-build estimate). " + usage + " ($1.00 per estimated hour)."},
		{"up-front only", f(3), nil, "Merged. About 3 h of engineering by hand. " + usage + " ($6.00 per estimated hour)."},
		{"up-front, zero post-build", f(3), f(0), "Merged. About 3 h of engineering by hand. " + usage + " ($6.00 per estimated hour)."},
		{"post-build only", nil, f(2.5), "Merged. About 2.5 h of engineering by hand. " + usage + " ($7.20 per estimated hour)."},
		{"zero up-front, post-build", f(0), f(2.5), "Merged. About 2.5 h of engineering by hand. " + usage + " ($7.20 per estimated hour)."},
		{"equal as displayed: no parenthesis", f(18), f(18.04), "Merged. About 18 h of engineering by hand. " + usage + " ($1.00 per estimated hour)."},
		{"no estimate", nil, nil, "Merged. " + usage + "."},
		{"zero estimates", f(0), f(0), "Merged. " + usage + "."},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := mergedSummary(tot, tc.upfront, tc.final); got != tc.want {
				t.Fatalf("mergedSummary:\n got %q\nwant %q", got, tc.want)
			}
		})
	}
}

// R8: "in about N h/min", rounded up to whole minutes.
func TestAbout(t *testing.T) {
	cases := map[time.Duration]string{
		45 * time.Minute:                "45 min",
		30 * time.Second:                "1 min",
		59*time.Minute + 30*time.Second: "1 h",
		time.Hour:                       "1 h",
		61 * time.Minute:                "1 h 1 min",
		2*time.Hour + time.Minute:       "2 h 1 min",
		2*time.Hour + 59*time.Second:    "2 h 1 min",
		26*time.Hour + 30*time.Minute:   "26 h 30 min",
	}
	for d, want := range cases {
		if got := about(d); got != want {
			t.Errorf("about(%s) = %q, want %q", d, got, want)
		}
	}
}
