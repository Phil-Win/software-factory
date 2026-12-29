package ledger

import (
	"fmt"
	"sort"
	"strings"
)

// Markdown renders the ledger as a patch log: monthly totals, then each merged request, newest
// first, then what's still open.
func Markdown(l *Ledger) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Delivered by the software factory: %s\n\n", l.Suite)
	fmt.Fprintf(&b, "Generated %s by `factory export` (engine %s). Don't edit by hand.\n\n", l.GeneratedAt, l.Engine)
	b.WriteString("- **Est. hours**: the business analyst's estimate of the same change done by hand, made before the build.\n")
	b.WriteString("- **API-equiv.**: what the runs would cost at API prices. The suite runs on a Claude subscription.\n")
	b.WriteString("- **Rework**: the share of that cost spent on fix rounds, review revisions and requests that redo recent work.\n")
	b.WriteString("- **First pass**: merged without a fix round or a revision.\n\n")

	b.WriteString("## By month\n\n")
	b.WriteString("| Month | Merged | Est. hours | Model time | Output tokens | API-equiv. | Per est. hour | Rework | First pass | Median lead time | Your touches |\n")
	b.WriteString("| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |\n")
	for i := len(l.Months) - 1; i >= 0; i-- {
		m := l.Months[i]
		fmt.Fprintf(&b, "| %s | %d | %.1f | %s | %s | %s | %s | %.0f%% | %s | %s | %s |\n",
			m.Month, m.Merged, m.DeliveredHours, minutes(m.Spend.ModelMinutes), human(m.Spend.Tokens.Output), usd(m.Spend),
			optUSD(m.USDPerHour), m.ReworkShare*100, optPct(m.FirstPassRate), optHours(m.MedianLeadHours), optInt(m.OwnerTouches))
	}

	var merged, open, split, closed []Request
	for _, r := range l.Requests {
		switch r.Status {
		case "merged":
			merged = append(merged, r)
		case "split":
			split = append(split, r)
		case "closed":
			closed = append(closed, r)
		default:
			open = append(open, r)
		}
	}
	sort.SliceStable(merged, func(i, j int) bool { return merged[i].MergedAt > merged[j].MergedAt })

	b.WriteString("\n## Merged\n")
	cur := ""
	for _, r := range merged {
		if m := short(r.MergedAt)[:min(7, len(short(r.MergedAt)))]; m != cur {
			cur = m
			fmt.Fprintf(&b, "\n### %s\n\n", m)
			b.WriteString("| Merged | App | Request | Kind | Est. hours | Runs | Output tokens | API-equiv. | Fix rounds | Revisions | Lead time |\n")
			b.WriteString("| --- | --- | --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |\n")
		}
		fmt.Fprintf(&b, "| %s | %s | %s | %s | %.1f | %d | %s | %s | %d | %d | %s |\n",
			short(r.MergedAt), r.App, name(r), dash(r.Kind), r.DeliveredHours, r.Spend.Runs, human(r.Spend.Tokens.Output),
			usd(r.Spend), r.FixRounds, r.Revisions, optHours(r.LeadHours))
	}
	if len(merged) == 0 {
		b.WriteString("\nNothing merged yet.\n")
	}

	if len(split) > 0 {
		b.WriteString("\n## Split into separate requests\n\n| Opened | App | Request | Runs | API-equiv. |\n| --- | --- | --- | ---: | ---: |\n")
		for _, r := range split {
			fmt.Fprintf(&b, "| %s | %s | %s | %d | %s |\n", short(r.CreatedAt), r.App, name(r), r.Spend.Runs, usd(r.Spend))
		}
	}
	if len(closed) > 0 {
		b.WriteString("\n## Closed without merging\n\n| Opened | App | Request | Runs | API-equiv. |\n| --- | --- | --- | ---: | ---: |\n")
		for _, r := range closed {
			fmt.Fprintf(&b, "| %s | %s | %s | %d | %s |\n", short(r.CreatedAt), r.App, name(r), r.Spend.Runs, usd(r.Spend))
		}
	}
	if len(open) > 0 {
		b.WriteString("\n## Open\n\n| Opened | App | Request | Kind | Runs | API-equiv. so far |\n| --- | --- | --- | --- | ---: | ---: |\n")
		for _, r := range open {
			fmt.Fprintf(&b, "| %s | %s | %s | %s | %d | %s |\n", short(r.CreatedAt), r.App, name(r), dash(r.Kind), r.Spend.Runs, usd(r.Spend))
		}
	}
	return b.String()
}

func name(r Request) string {
	ref := fmt.Sprintf("%s#%d", r.IssueRepo, r.Issue)
	t := strings.ReplaceAll(r.Title, "|", "\\|")
	switch {
	case t != "" && r.URL != "":
		return fmt.Sprintf("[%s](%s)", t, r.URL)
	case t != "":
		return t + " (" + ref + ")"
	}
	return ref
}

func short(ts string) string {
	if len(ts) >= 10 {
		return ts[:10]
	}
	return ts
}

func dash(s string) string {
	if s == "" {
		return "–"
	}
	return s
}

func human(n int64) string {
	switch {
	case n >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(n)/1e6)
	case n >= 1_000:
		return fmt.Sprintf("%.1fk", float64(n)/1e3)
	}
	return fmt.Sprint(n)
}

func minutes(m float64) string {
	if m >= 90 {
		return fmt.Sprintf("%.1f h", m/60)
	}
	return fmt.Sprintf("%.0f min", m)
}

func optUSD(v *float64) string {
	if v == nil {
		return "–"
	}
	return fmt.Sprintf("$%.2f", *v)
}

func optPct(v *float64) string {
	if v == nil {
		return "–"
	}
	return fmt.Sprintf("%.0f%%", *v*100)
}

func optHours(v *float64) string {
	if v == nil {
		return "–"
	}
	if *v >= 48 {
		return fmt.Sprintf("%.1f d", *v/24)
	}
	return fmt.Sprintf("%.1f h", *v)
}

func optInt(v *int) string {
	if v == nil {
		return "–"
	}
	return fmt.Sprint(*v)
}

// usd is a spend's API-equivalent cell: dollars, plus how many runs had no price when there are some.
func usd(s Spend) string {
	v := fmt.Sprintf("$%.2f", s.APIUSD)
	if s.UnpricedRuns > 0 {
		v += fmt.Sprintf(" + %d tokens-only", s.UnpricedRuns)
	}
	return v
}
