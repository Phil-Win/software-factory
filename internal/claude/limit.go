package claude

import (
	"regexp"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata" // zones in "resets 3pm (Zone/City)" load even on a host without zoneinfo
)

var (
	limitRe = regexp.MustCompile(`(?i)(usage limit reached|hit your (?:[\w-]+ )?limit|\b\d+-hour limit reached|weekly limit reached)`)
	unixRe  = regexp.MustCompile(`\|\s*(\d{9,11})\b`)
	clockRe = regexp.MustCompile(`(?i)\bresets\s+(?:at\s+)?(\d{1,2})(?::(\d{2}))?\s*(am|pm)?(?:\s*\(([^)\s]+)\))?`)
)

// UsageLimit reports whether a failed run's text (result and error text joined) says the Claude
// usage limit was reached, and when to resume: one minute after the reset time Claude gives, or
// an hour from now when there is none, it can't be parsed, it is in the past or it is more than
// 7 days away. A clock time without a zone is read in now's location.
func UsageLimit(text string, now time.Time) (resume time.Time, ok bool) {
	if !limitRe.MatchString(text) {
		return time.Time{}, false
	}
	reset, found := resetTime(text, now)
	if !found || reset.Before(now) || reset.Sub(now) > 7*24*time.Hour {
		return now.Add(time.Hour), true
	}
	return reset.Add(time.Minute), true
}

func resetTime(text string, now time.Time) (time.Time, bool) {
	if m := unixRe.FindStringSubmatch(text); m != nil {
		sec, err := strconv.ParseInt(m[1], 10, 64)
		if err == nil {
			return time.Unix(sec, 0), true
		}
	}
	m := clockRe.FindStringSubmatch(text)
	if m == nil {
		return time.Time{}, false
	}
	hour, _ := strconv.Atoi(m[1])
	minute := 0
	if m[2] != "" {
		minute, _ = strconv.Atoi(m[2])
	}
	switch strings.ToLower(m[3]) {
	case "am", "pm":
		if hour < 1 || hour > 12 {
			return time.Time{}, false
		}
		hour %= 12
		if strings.EqualFold(m[3], "pm") {
			hour += 12
		}
	default:
		if hour > 23 {
			return time.Time{}, false
		}
	}
	if minute > 59 {
		return time.Time{}, false
	}
	loc := now.Location()
	if m[4] != "" {
		l, err := time.LoadLocation(m[4])
		if err != nil {
			return time.Time{}, false
		}
		loc = l
	}
	n := now.In(loc)
	t := time.Date(n.Year(), n.Month(), n.Day(), hour, minute, 0, 0, loc)
	if !t.After(n) {
		t = time.Date(n.Year(), n.Month(), n.Day()+1, hour, minute, 0, 0, loc)
	}
	return t, true
}

var signedOutRe = regexp.MustCompile(`(?i)(please run /login|oauth token has expired|not logged in|authentication_error)`)

// SignedOut reports whether a failed run's text says Claude Code's sign-in stopped working.
func SignedOut(text string) bool { return signedOutRe.MatchString(text) }
