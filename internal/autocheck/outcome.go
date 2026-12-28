package autocheck

import (
	"strings"
	"time"
)

// Outcome is how a check ended. There are three, and nothing that was skipped, failed to run, errored or
// is unsure is ever Passed.
type Outcome string

const (
	Passed    Outcome = "passed"     // it ran and the expectation was clearly met
	Failed    Outcome = "failed"     // it ran and the expectation was clearly not met
	NeedsPhil Outcome = "needs_phil" // it couldn't check, or isn't sure: a person looks
)

// Result is one check's outcome with its evidence. Image is a screenshot's PNG, which the caller stores
// as a file and posts; it never goes in the run log.
type Result struct {
	Outcome  Outcome
	Reason   string // what went wrong, or why it needs a person
	Saw      string // needs a person: what the checker saw
	Unsure   string // needs a person: what it is unsure about
	Guess    string // needs a person: its best guess (pass or fail, and why)
	Evidence string // the checked field, or a short excerpt (at most maxEvidence bytes)
	Status   int
	Image    []byte
	At       time.Time
}

// Valid reports whether r is complete: a known outcome with a time, and a needs-a-person result carries
// what was seen, what is unsure and a best guess.
func (r Result) Valid() bool {
	switch r.Outcome {
	case Passed, Failed:
		return !r.At.IsZero()
	case NeedsPhil:
		return !r.At.IsZero() && r.Saw != "" && r.Unsure != "" && r.Guess != ""
	}
	return false
}

// needsPhil is the result of every path that couldn't check or isn't sure. Empty parts get a plain default,
// so the result always says what was seen, what is unsure and a best guess.
func needsPhil(at time.Time, reason, saw, unsure, guess string) Result {
	if saw = strings.TrimSpace(saw); saw == "" {
		saw = "Nothing I could read."
	}
	if unsure = strings.TrimSpace(unsure); unsure == "" {
		unsure = reason
	}
	if unsure == "" {
		unsure = "Whether it works."
	}
	if guess = strings.TrimSpace(guess); guess == "" {
		guess = "Unknown: it couldn't be checked."
	}
	return Result{Outcome: NeedsPhil, Reason: reason, Saw: cap500(Redact(saw)), Unsure: cap500(Redact(unsure)), Guess: cap500(Redact(guess)), At: at}
}

func failed(at time.Time, reason, evidence string, status int) Result {
	return Result{Outcome: Failed, Reason: reason, Evidence: cap500(evidence), Status: status, At: at}
}

// passed is built only by the comparisons, once a check has run and got a readable answer.
func passed(at time.Time, evidence string, status int) Result {
	return Result{Outcome: Passed, Evidence: cap500(evidence), Status: status, At: at}
}

// Verdict is the judge's answer about a screenshot.
type Verdict struct {
	Pass       bool   `json:"pass"`
	Confidence string `json:"confidence"` // high | medium | low
	Saw        string `json:"saw"`
	Unsure     string `json:"unsure"`
	Why        string `json:"why"`
}

// FromVerdict turns the judge's answer into a result: only a highly confident verdict passes or fails;
// anything else, or an error, needs a person, with the verdict as the best guess.
func FromVerdict(v Verdict, err error, at time.Time) Result {
	if err != nil {
		return needsPhil(at, "the screenshot couldn't be judged: "+firstLine(err.Error()), "A screenshot was taken.", "Whether it shows what it should.", "")
	}
	why := strings.TrimSpace(v.Why)
	if strings.EqualFold(strings.TrimSpace(v.Confidence), "high") {
		ev := Redact(strings.TrimSpace(v.Saw))
		if v.Pass {
			return passed(at, ev, 0)
		}
		if why == "" {
			why = "the screenshot doesn't show what it should"
		}
		return failed(at, Redact(why), ev, 0)
	}
	guess := "fail"
	if v.Pass {
		guess = "pass"
	}
	if why != "" {
		guess += ": " + why
	}
	unsure := v.Unsure
	if strings.TrimSpace(unsure) == "" {
		unsure = "The judgement of the screenshot wasn't confident."
	}
	return needsPhil(at, "the screenshot's judgement wasn't confident", v.Saw, unsure, guess)
}

func firstLine(s string) string {
	s, _, _ = strings.Cut(strings.TrimSpace(s), "\n")
	return oneLine(s, 200)
}

// NotRun is the result of a check that wasn't run (its app wasn't confirmed live, say): always needs a person.
func NotRun(at time.Time, reason, saw, unsure string) Result {
	return needsPhil(at, reason, saw, unsure, "")
}
