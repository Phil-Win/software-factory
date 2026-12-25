package factory

import (
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/Phil-Win/software-factory/internal/claude"
)

// R1: the stored summary is one line of at most 300 runes.
func TestOneLine(t *testing.T) {
	long := strings.Repeat("word ", 100) // 500 chars
	cases := []struct {
		name, in string
		max      int
		want     string
	}{
		{"empty", "", 300, ""},
		{"blank", " \n\t ", 300, ""},
		{"short", "Adds an export.", 300, "Adds an export."},
		{"lines joined", "Adds an export.\n\nIt is CSV.\r\n  Done.", 300, "Adds an export. It is CSV. Done."},
		{"cut with ellipsis", "abcdefghij", 5, "abcd…"},
		{"exactly max", "abcde", 5, "abcde"},
		{"multibyte", "héllo wörld ünïcode", 8, "héllo w…"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := oneLine(tc.in, tc.max); got != tc.want {
				t.Fatalf("oneLine(%q, %d) = %q, want %q", tc.in, tc.max, got, tc.want)
			}
		})
	}
	got := oneLine(long, 300)
	if n := utf8.RuneCountInString(got); n > 300 || n < 290 || strings.ContainsAny(got, "\n\r") || !strings.HasSuffix(got, "…") {
		t.Fatalf("long input: %d runes, %q", n, got)
	}
}

// R1/R2: a ready reply saves a one-line summary of at most 300 characters; a questions reply and a
// split reply leave it alone; a later ready replaces it.
func TestSummarySavedKeptAndReplaced(t *testing.T) {
	var mu sync.Mutex
	n := 0
	long := "Line one of the summary.\n" + strings.Repeat("More words here. ", 30) // > 300 chars, multi-line
	run := func(o claude.Opts) (*claude.Result, error) {
		mu.Lock()
		n++
		k := n
		mu.Unlock()
		ready := func(summary string) *claude.Result {
			return result(RoleBA, baOut{Status: "ready", Message: "- export", Title: "Export", Summary: summary,
				Requirements: "# Export\n\nR1. A file.", Kind: "feature", EstimateHours: 1})
		}
		switch k {
		case 1:
			return ready(long), nil
		case 2:
			return result(RoleBA, baOut{Status: "questions", Message: "Which format?", Title: "Export"}), nil
		case 3:
			return result(RoleBA, baOut{Status: "split", Message: "Two things.", Title: "Export", Features: []splitFeature{
				{Title: "A", Request: "Do A"}, {Title: "B", Request: "Do B"}}}), nil
		default:
			return ready("A newer, shorter summary."), nil
		}
	}
	e := newFlow(t, nil, run)
	e.start()
	e.c.NewRequest("C1", "U1", "100.1", "Add an export")
	e.waitPost("gate", inThread("100.1", "Requirements ready"))

	got := e.rl.Summary("o/app1", 7)
	if got == "" || strings.ContainsAny(got, "\n\r") || utf8.RuneCountInString(got) > 300 || !strings.HasPrefix(got, "Line one of the summary. More words") {
		t.Fatalf("R1: stored summary %q (%d runes)", got, utf8.RuneCountInString(got))
	}

	e.c.Reply("C1", "100.1", "U1", "100.2", "what about json?")
	e.waitPost("questions", inThread("100.1", "Which format?"))
	if now := e.rl.Summary("o/app1", 7); now != got {
		t.Fatalf("R2: a questions reply changed the summary: %q", now)
	}

	e.c.Reply("C1", "100.1", "U1", "100.3", "also do two things")
	e.waitPost("split", inThread("100.1", "Two things."))
	if now := e.rl.Summary("o/app1", 7); now != got {
		t.Fatalf("R2: a split reply changed the summary: %q", now)
	}
}

// R2: a revised ready replaces the summary.
func TestRevisedReadyReplacesSummary(t *testing.T) {
	var mu sync.Mutex
	n := 0
	e := newFlow(t, nil, func(o claude.Opts) (*claude.Result, error) {
		mu.Lock()
		n++
		k := n
		mu.Unlock()
		s := map[int]string{1: "The first summary."}[k]
		if k > 1 {
			s = "The revised summary."
		}
		return result(RoleBA, baOut{Status: "ready", Message: "- export", Title: "Export", Summary: s,
			Requirements: "# Export\n\nR1. A file.", Kind: "feature", EstimateHours: 1}), nil
	})
	e.start()
	e.c.NewRequest("C1", "U1", "100.1", "Add an export")
	e.waitPost("gate", inThread("100.1", "Requirements ready"))
	if got := e.rl.Summary("o/app1", 7); got != "The first summary." {
		t.Fatalf("first: %q", got)
	}
	e.c.Reply("C1", "100.1", "U1", "100.2", "make it json")
	for i := 0; i < 500 && e.rl.Summary("o/app1", 7) != "The revised summary."; i++ {
		sleepMS(20)
	}
	if got := e.rl.Summary("o/app1", 7); got != "The revised summary." {
		t.Fatalf("R2: revised ready did not replace: %q", got)
	}
}

// R4: a ready reply with no summary is not an error and leaves the request without one.
func TestReadyWithoutSummaryIsFine(t *testing.T) {
	e := newFlow(t, nil, func(o claude.Opts) (*claude.Result, error) {
		return result(RoleBA, baOut{Status: "ready", Message: "- export", Title: "Export",
			Requirements: "# Export\n\nR1. A file.", Kind: "feature", EstimateHours: 1}), nil
	})
	e.start()
	e.c.NewRequest("C1", "U1", "100.1", "Add an export")
	e.waitPost("gate", inThread("100.1", "Requirements ready"))
	if got := e.rl.Summary("o/app1", 7); got != "" {
		t.Fatalf("want empty, got %q", got)
	}
}

func sleepMS(n int) { time.Sleep(time.Duration(n) * time.Millisecond) }
