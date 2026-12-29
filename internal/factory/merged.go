package factory

import (
	"fmt"
	"math"

	"github.com/Phil-Win/software-factory/internal/ledger"
	"github.com/Phil-Win/software-factory/internal/runlog"
)

// mergedSummary is the Merged line without the emoji and the deploy sentence: the issue-close
// comment uses it as is. The hours follow the ledger's delivered_hours rule.
func mergedSummary(t runlog.Totals, upfront, final *float64) string {
	h, src := ledger.DeliveredHours(upfront, final)
	s := "Merged. "
	if h > 0 {
		s += fmt.Sprintf("About %s h of engineering by hand", fmtHours(h))
		if src == "upfront" && final != nil && *final > 0 && fmtHours(*final) != fmtHours(h) {
			s += fmt.Sprintf(" (%s h by the post-build estimate)", fmtHours(*final))
		}
		s += ". "
	}
	s += fmt.Sprintf("%d role runs, %s output tokens, %.0f min of model time, %s",
		t.Runs, humanInt(t.OutputTokens), t.Minutes, costText(t))
	if h > 0 && t.UnpricedRuns == 0 {
		s += fmt.Sprintf(" ($%.2f per estimated hour)", t.CostUSD/h)
	}
	return s + "."
}

// fmtHours shows hours with one decimal, dropped when it's .0.
func fmtHours(h float64) string {
	r := math.Round(h*10) / 10
	if r == math.Trunc(r) {
		return fmt.Sprintf("%.0f", r)
	}
	return fmt.Sprintf("%.1f", r)
}

// costText is a request's cost at API prices for messages. Runs by a provider that can't price them
// are counted in tokens only, and said so.
func costText(t runlog.Totals) string {
	if t.UnpricedRuns == 0 {
		return fmt.Sprintf("~$%.2f API-equivalent", t.CostUSD)
	}
	return fmt.Sprintf("~$%.2f API-equivalent for the priced runs, %s counted in tokens only", t.CostUSD, plural(t.UnpricedRuns, "run"))
}
