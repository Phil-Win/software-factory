package claude

import (
	"strconv"
	"testing"
	"time"
)

// R5, R6, R19: usage-limit detection and the resume time. Synthetic messages only.
func TestUsageLimit(t *testing.T) {
	ny, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	// 12:00 UTC is 07:00 in New York (EST) on this date.
	noon := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	// 21:00 UTC is 16:00 in New York: past 15:00 there.
	evening := time.Date(2026, 12, 18, 21, 0, 0, 0, time.UTC)
	unix := func(t time.Time) string { return strconv.FormatInt(t.Unix(), 10) }
	min := time.Minute

	cases := []struct {
		name   string
		text   string
		now    time.Time
		ok     bool
		resume time.Time // checked only when ok
	}{
		// Unix-seconds form.
		{"unix", "Claude AI usage limit reached|" + unix(noon.Add(2*time.Hour)), noon, true, noon.Add(2*time.Hour + min)},
		{"unix inside an error", "claude run ended with an error (subtype success): Claude AI usage limit reached|" + unix(noon.Add(3*time.Hour)),
			noon, true, noon.Add(3*time.Hour + min)},
		{"unix 6 days ahead", "Claude AI usage limit reached|" + unix(noon.Add(6*24*time.Hour)), noon, true, noon.Add(6*24*time.Hour + min)},
		{"unix in the past", "Claude AI usage limit reached|" + unix(noon.Add(-time.Hour)), noon, true, noon.Add(time.Hour)},
		{"unix more than 7 days ahead", "Claude AI usage limit reached|" + unix(noon.Add(8*24*time.Hour)), noon, true, noon.Add(time.Hour)},

		// The wording Claude Code printed on 2026-12-21: "hit your 5-hour limit".
		{"5-hour limit, 3:10pm UTC", "claude: exit status 1 (subtype success): You've hit your 5-hour limit · resets 3:10pm (UTC)", noon, true,
			time.Date(2026, 12, 18, 15, 11, 0, 0, time.UTC)},
		{"session limit", "You've hit your session limit · resets 3pm (UTC)", noon, true, time.Date(2026, 12, 18, 15, 1, 0, 0, time.UTC)},
		{"weekly limit, hit your", "You've hit your weekly limit · resets 3pm (UTC)", noon, true, time.Date(2026, 12, 18, 15, 1, 0, 0, time.UTC)},

		// "You've hit your limit · resets <time> (<zone>)".
		{"3pm New York, before 15:00 there", "You've hit your limit · resets 3pm (America/New_York)", noon, true,
			time.Date(2026, 12, 18, 15, 1, 0, 0, ny)},
		{"3pm New York, after 15:00 there", "You've hit your limit · resets 3pm (America/New_York)", evening, true,
			time.Date(2026, 12, 19, 15, 1, 0, 0, ny)},
		{"curly apostrophe and 3:30pm", "You’ve hit your limit · resets 3:30pm (America/New_York)", noon, true,
			time.Date(2026, 12, 18, 15, 31, 0, 0, ny)},
		{"24-hour clock", "You've hit your limit · resets 15:00 (America/New_York)", noon, true,
			time.Date(2026, 12, 18, 15, 1, 0, 0, ny)},
		{"resets at", "You've hit your usage limit · resets at 4pm (America/New_York)", noon, true,
			time.Date(2026, 12, 18, 16, 1, 0, 0, ny)},
		{"12am is midnight", "You've hit your limit · resets 12am (UTC)", noon, true, time.Date(2026, 12, 19, 0, 1, 0, 0, time.UTC)},
		{"DST: next 15:00 New York falls after the spring change", "You've hit your limit · resets 3pm (America/New_York)",
			time.Date(2027, 3, 13, 21, 0, 0, 0, time.UTC), true, time.Date(2027, 3, 14, 19, 1, 0, 0, time.UTC)},
		{"unknown zone", "You've hit your limit · resets 3pm (Mars/Olympus_Mons)", noon, true, noon.Add(time.Hour)},

		// "<n>-hour limit reached ∙ resets <time>": no zone means now's zone.
		{"5-hour, 9pm, no zone", "5-hour limit reached ∙ resets 9pm", noon, true, time.Date(2026, 12, 18, 21, 1, 0, 0, time.UTC)},
		{"5-hour, 9am, no zone, already past", "5-hour limit reached ∙ resets 9am", noon, true, time.Date(2026, 12, 19, 9, 1, 0, 0, time.UTC)},
		{"5-hour, no zone, now in New York", "5-hour limit reached ∙ resets 9pm", noon.In(ny), true, time.Date(2026, 12, 18, 21, 1, 0, 0, ny)},

		// No parseable time: now + 1 h.
		{"usage limit reached, no time", "Error: usage limit reached. Try again later.", noon, true, noon.Add(time.Hour)},
		{"case-insensitive", "CLAUDE USAGE LIMIT REACHED", noon, true, noon.Add(time.Hour)},
		{"weekly limit", "Weekly limit reached ∙ resets Mon", noon, true, noon.Add(time.Hour)},
		{"hit your limit, no time", "You've hit your limit", noon, true, noon.Add(time.Hour)},

		// Not the usage limit: handled as today.
		{"missing clone", "git fetch -q upstream (in /data/repos/app1): exit status 128: fatal: not a git repository", noon, false, time.Time{}},
		{"API rate limit", `API Error: 429 {"type":"error","error":{"type":"rate_limit_error","message":"Rate limit exceeded"}}`, noon, false, time.Time{}},
		{"timeout", "claude: signal: killed (subtype ): context deadline exceeded", noon, false, time.Time{}},
		{"empty", "", noon, false, time.Time{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := UsageLimit(tc.text, tc.now)
			if ok != tc.ok {
				t.Fatalf("UsageLimit(%q) ok = %v, want %v", tc.text, ok, tc.ok)
			}
			if ok && !got.Equal(tc.resume) {
				t.Fatalf("UsageLimit(%q) resume = %s, want %s", tc.text, got.UTC(), tc.resume.UTC())
			}
		})
	}
}

// R6: a parsed IANA zone is kept on the resume time, so messages can show it.
func TestUsageLimitKeepsZone(t *testing.T) {
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	got, ok := UsageLimit("You've hit your limit · resets 3pm (America/New_York)", now)
	if !ok {
		t.Fatal("not recognised")
	}
	if got.Location().String() != "America/New_York" {
		t.Fatalf("zone %q, want America/New_York", got.Location())
	}
}
