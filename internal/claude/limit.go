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

// Kind is what a failed run's text says went wrong.
type Kind string

const (
	KindOther  Kind = ""            // anything not recognised: today's handling
	KindLimit  Kind = "usage limit" // the usage limit (UsageLimit gives the reset)
	KindSignIn Kind = "sign-in"     // sign-in expired or refused
	KindPlan   Kind = "plan ended"  // the plan or subscription ended
	KindOutage Kind = "outage"      // an outage at the company
)

// failurePhrases is Claude Code's wording per kind, checked in order: a limit first, then sign-in
// (so a 401's text never reads as an outage), plan ended, outage. Assumed wording hasn't been seen
// first-hand in the tool's output yet; add the real wording when a log shows it.
var failurePhrases = []struct {
	kind    Kind
	re      *regexp.Regexp
	assumed bool
}{
	{KindLimit, limitRe, false},
	{KindSignIn, regexp.MustCompile(`(?i)(please run /login|oauth token has expired|not logged in|authentication_error)`), false},
	{KindSignIn, regexp.MustCompile(`(?i)oauth token (?:was |has been )?revoked`), true},
	{KindPlan, regexp.MustCompile(`(?i)(subscription (?:has )?(?:ended|expired|been cancell?ed)|no active subscription|plan (?:has )?ended|credit balance is too low)`), true},
	{KindOutage, regexp.MustCompile(`(?i)(overloaded_error|\boverloaded\b|api error: 5\d\d\b|\bapi_error\b)`), false},
	{KindOutage, regexp.MustCompile(`(?i)(internal server error|service unavailable|api error: connection error)`), true},
}

// Classify returns the kind of failure a failed run's text (result and error text joined) shows.
// Only call it for a run that failed: a summary that mentions a limit is not a failure.
func Classify(text string) Kind {
	for _, p := range failurePhrases {
		if p.re.MatchString(text) {
			return p.kind
		}
	}
	return KindOther
}

var sessionMissingRe = regexp.MustCompile(`(?i)no conversation found with session id`)

// SessionMissing reports whether a resume was refused because the session isn't there (it doesn't
// exist, or belongs to another account).
func SessionMissing(text string) bool { return sessionMissingRe.MatchString(text) }
