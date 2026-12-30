package claude

import (
	"context"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// Made-up figures only. The event shape is what Claude Code's stream-json prints.
const (
	evtBoth     = `{"type":"rate_limit_event","rate_limit_info":{"unifiedWindows":{"five_hour":{"utilization":0.42,"resetsAt":1798632000},"seven_day":{"utilization":0.61,"resetsAt":"2027-01-02T09:00:00Z"}}}}`
	evtFiveOnly = `{"type":"rate_limit_event","rate_limit_info":{"unifiedWindows":{"five_hour":{"utilization":0.5,"resetsAt":1798632000}}}}`
	evtWeekOnly = `{"type":"rate_limit_event","rate_limit_info":{"unifiedWindows":{"seven_day":{"utilization":0.7,"resetsAt":1799000000}}}}`
	initLine    = `{"type":"system","subtype":"init","session_id":"x"}`
	assistant   = `{"type":"assistant","message":{"content":[{"type":"text","text":"hi"}]}}`
	limitResult = `{"type":"result","subtype":"success","is_error":true,"session_id":"s-limit","result":"Claude AI usage limit reached|1798632000","total_cost_usd":0.1}`
)

func near(a, b float64) bool { return math.Abs(a-b) < 1e-6 }

// fakeClaude puts a `claude` on PATH that prints out, writes stderr and exits with code.
func fakeClaude(t *testing.T, out, stderr string, code int) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "out.txt"), []byte(out), 0o644); err != nil {
		t.Fatal(err)
	}
	sh := "#!/bin/sh\ncat > /dev/null\ncat '" + filepath.Join(dir, "out.txt") + "'\nprintf '%s' '" + stderr + "' >&2\nexit " + itoa(code) + "\n"
	if err := os.WriteFile(filepath.Join(dir, "claude"), []byte(sh), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	return string(rune('0' + n))
}

// R3 (parse): the event's windows, percent as 0–100, reset as a time.
func TestParseRateLimit(t *testing.T) {
	five := time.Unix(1798632000, 0).UTC()
	week := time.Date(2027, 1, 2, 9, 0, 0, 0, time.UTC)
	mk := func(w string) string {
		return `{"type":"rate_limit_event","rate_limit_info":{"unifiedWindows":{` + w + `}}}`
	}
	type want struct {
		five, week *Window
		nilAll     bool
	}
	for _, tc := range []struct {
		name string
		line string
		want want
	}{
		{"both windows, seconds and RFC 3339", evtBoth, want{five: &Window{42.0, five}, week: &Window{61.0, week}}},
		{"only five_hour", evtFiveOnly, want{five: &Window{50.0, five}}},
		{"resetsAt as digits in a string", mk(`"five_hour":{"utilization":0.1,"resetsAt":"1798632000"}`), want{five: &Window{10.0, five}}},
		{"resetsAt as RFC 3339 text", mk(`"seven_day":{"utilization":0.25,"resetsAt":"2027-01-02T09:00:00Z"}`), want{week: &Window{25.0, week}}},
		{"unusable resetsAt keeps the window, no reset time", mk(`"five_hour":{"utilization":0.3,"resetsAt":"soon"}`), want{five: &Window{30.0, time.Time{}}}},
		{"no resetsAt keeps the window", mk(`"five_hour":{"utilization":0.3}`), want{five: &Window{30.0, time.Time{}}}},
		{"zero utilization is reported", mk(`"five_hour":{"utilization":0,"resetsAt":1798632000}`), want{five: &Window{0, five}}},
		{"over 100% is not clamped", mk(`"five_hour":{"utilization":1.5,"resetsAt":1798632000}`), want{five: &Window{150.0, five}}},
		{"rounded to 0.1", mk(`"five_hour":{"utilization":0.12345,"resetsAt":1798632000}`), want{five: &Window{12.3, five}}},
		{"missing utilization", mk(`"five_hour":{"resetsAt":1798632000}`), want{nilAll: true}},
		{"null utilization", mk(`"five_hour":{"utilization":null,"resetsAt":1798632000}`), want{nilAll: true}},
		{"string utilization", mk(`"five_hour":{"utilization":"0.5","resetsAt":1798632000}`), want{nilAll: true}},
		{"negative utilization", mk(`"five_hour":{"utilization":-0.1,"resetsAt":1798632000}`), want{nilAll: true}},
		{"one bad window, one good", mk(`"five_hour":{"utilization":"x"},"seven_day":{"utilization":0.61,"resetsAt":"2027-01-02T09:00:00Z"}`), want{week: &Window{61.0, week}}},
		{"unknown windows ignored", mk(`"opus":{"utilization":0.9,"resetsAt":1798632000}`), want{nilAll: true}},
		{"no unifiedWindows", `{"type":"rate_limit_event","rate_limit_info":{}}`, want{nilAll: true}},
		{"no rate_limit_info", `{"type":"rate_limit_event"}`, want{nilAll: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := ParseRateLimit([]byte(tc.line))
			if tc.want.nilAll {
				if got != nil {
					t.Fatalf("want nil, got %+v %+v", got.FiveHour, got.SevenDay)
				}
				return
			}
			if got == nil {
				t.Fatal("want figures, got nil")
			}
			for _, c := range []struct {
				name      string
				got, want *Window
			}{{"five_hour", got.FiveHour, tc.want.five}, {"seven_day", got.SevenDay, tc.want.week}} {
				if (c.got == nil) != (c.want == nil) {
					t.Fatalf("%s: got %+v want %+v", c.name, c.got, c.want)
				}
				if c.got != nil && (!near(c.got.PercentUsed, c.want.PercentUsed) || !c.got.ResetsAt.Equal(c.want.ResetsAt)) {
					t.Errorf("%s: got %+v want %+v", c.name, *c.got, *c.want)
				}
			}
		})
	}
	if ParseRateLimit([]byte("not json")) != nil || ParseRateLimit(nil) != nil {
		t.Error("garbage must give nil")
	}
}

// R1: with and without images, the result is field for field what Parse gives for the result line alone.
func TestRunResultIdenticalToParseOfResultLine(t *testing.T) {
	var want Result
	if err := Parse([]byte(sample), &want); err != nil {
		t.Fatal(err)
	}
	oneLine := strings.Join(strings.Fields(sample), " ")
	stream := strings.Join([]string{initLine, assistant, evtBoth, assistant, oneLine}, "\n") + "\n"
	for _, tc := range []struct {
		name   string
		images [][]byte
	}{{"no images", nil}, {"with images", [][]byte{{0x89, 'P', 'N', 'G'}}}} {
		t.Run(tc.name, func(t *testing.T) {
			fakeClaude(t, stream, "", 0)
			got, err := Run(context.Background(), Opts{Prompt: "p", Images: tc.images})
			if err != nil {
				t.Fatal(err)
			}
			if got.RateLimits == nil || got.RateLimits.FiveHour == nil || got.RateLimits.SevenDay == nil {
				t.Fatalf("figures not read: %+v", got.RateLimits)
			}
			if !near(got.RateLimits.FiveHour.PercentUsed, 42) || !near(got.RateLimits.SevenDay.PercentUsed, 61) {
				t.Errorf("figures %+v %+v", *got.RateLimits.FiveHour, *got.RateLimits.SevenDay)
			}
			g := *got
			g.RateLimits, g.Started, g.Ended = nil, time.Time{}, time.Time{}
			w := want
			w.Started, w.Ended = time.Time{}, time.Time{}
			if !reflect.DeepEqual(g, w) {
				t.Fatalf("result differs from Parse of the result line:\n got %+v\nwant %+v", g, w)
			}
			if got.Ended.IsZero() || got.Started.IsZero() {
				t.Error("Started/Ended must still be set")
			}
		})
	}
}

// R1/R3: a later event in a run replaces only the windows it reports; a run without events has nil figures.
func TestRunMergesEventsWithinARun(t *testing.T) {
	fakeClaude(t, strings.Join([]string{evtBoth, evtFiveOnly, strings.Join(strings.Fields(sample), " ")}, "\n")+"\n", "", 0)
	got, err := Run(context.Background(), Opts{Prompt: "p"})
	if err != nil {
		t.Fatal(err)
	}
	if got.RateLimits == nil || !near(got.RateLimits.FiveHour.PercentUsed, 50) || !near(got.RateLimits.SevenDay.PercentUsed, 61) {
		t.Fatalf("merged figures: %+v", got.RateLimits)
	}
	fakeClaude(t, assistant+"\n"+strings.Join(strings.Fields(sample), " ")+"\n", "", 0)
	got, err = Run(context.Background(), Opts{Prompt: "p"})
	if err != nil || got.RateLimits != nil {
		t.Fatalf("no event: %+v %v", got.RateLimits, err)
	}
}

// R1: the last result line wins, a result without a trailing newline is read, and a very large
// non-result line (a big tool result) neither breaks the run nor is kept.
func TestRunStreamEdgeCases(t *testing.T) {
	big := `{"type":"user","message":"` + strings.Repeat("x", 3<<20) + `"}`
	first := strings.Replace(strings.Join(strings.Fields(sample), " "), `"session_id":"e015caa8-eab0-45e9-ad96-d9ce03be1b49"`, `"session_id":"first"`, 1)
	last := strings.Join(strings.Fields(sample), " ")
	fakeClaude(t, strings.Join([]string{evtFiveOnly, first, big, last}, "\n"), "", 0) // no trailing newline
	got, err := Run(context.Background(), Opts{Prompt: "p"})
	if err != nil {
		t.Fatal(err)
	}
	if got.SessionID != "e015caa8-eab0-45e9-ad96-d9ce03be1b49" || got.RateLimits == nil || got.RateLimits.FiveHour == nil {
		t.Fatalf("got %+v %+v", got, got.RateLimits)
	}
}

// R2: a failed run with a usage-limit result still gives its figures, and the error and result are today's.
func TestRunFailedLimitKeepsFiguresAndError(t *testing.T) {
	for _, images := range [][][]byte{nil, {{0x89}}} {
		fakeClaude(t, strings.Join([]string{initLine, evtBoth, limitResult}, "\n")+"\n", "boom", 1)
		got, err := Run(context.Background(), Opts{Prompt: "p", Images: images})
		if err == nil || err.Error() != "claude: exit status 1 (subtype success): boom" {
			t.Fatalf("error: %v", err)
		}
		if got == nil || !strings.Contains(got.Result, "usage limit reached|1798632000") || !got.IsError || got.SessionID != "s-limit" {
			t.Fatalf("result: %+v", got)
		}
		if Classify(err.Error()+got.Result) != KindLimit {
			t.Error("a limit failure must still classify as a limit")
		}
		if got.RateLimits == nil || got.RateLimits.FiveHour == nil || got.RateLimits.SevenDay == nil {
			t.Fatalf("figures lost on a failed run: %+v", got.RateLimits)
		}
	}
	// Exit 0 with an error result: today's error text.
	fakeClaude(t, evtFiveOnly+"\n"+limitResult+"\n", "", 0)
	got, err := Run(context.Background(), Opts{Prompt: "p"})
	if err == nil || !strings.HasPrefix(err.Error(), "claude run ended with an error (subtype success): Claude AI usage limit reached") {
		t.Fatalf("error: %v", err)
	}
	if got.RateLimits == nil || got.RateLimits.FiveHour == nil || got.RateLimits.SevenDay != nil {
		t.Fatalf("figures: %+v", got.RateLimits)
	}
}

// R2: an event and no result line still gives the figures, with today's errors.
func TestRunEventWithoutResultLine(t *testing.T) {
	fakeClaude(t, initLine+"\n"+evtWeekOnly+"\n", "boom", 1)
	got, err := Run(context.Background(), Opts{Prompt: "p"})
	if err == nil || err.Error() != "claude: exit status 1: boom" {
		t.Fatalf("error: %v", err)
	}
	if got == nil || got.RateLimits == nil || got.RateLimits.SevenDay == nil || got.RateLimits.FiveHour != nil || !near(got.RateLimits.SevenDay.PercentUsed, 70) {
		t.Fatalf("figures: %+v", got)
	}
	// Exit 0 and nothing but an event: "claude printed nothing", as before.
	fakeClaude(t, evtWeekOnly+"\n", "", 0)
	got, err = Run(context.Background(), Opts{Prompt: "p"})
	if err == nil || !strings.Contains(err.Error(), "claude printed nothing") || got.RateLimits == nil {
		t.Fatalf("got %v %+v", err, got)
	}
	// Plain non-JSON output with no result line keeps today's message.
	fakeClaude(t, "Segmentation fault\n", "", 0)
	_, err = Run(context.Background(), Opts{Prompt: "p"})
	if err == nil || !strings.Contains(err.Error(), "claude output isn't JSON") || !strings.Contains(err.Error(), "Segmentation fault") {
		t.Fatalf("error: %v", err)
	}
}
