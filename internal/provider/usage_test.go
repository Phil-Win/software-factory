package provider

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/Phil-Win/software-factory/internal/claude"
)

func rl(five, week float64, reset time.Time) *claude.RateLimits {
	r := &claude.RateLimits{}
	if five >= 0 {
		r.FiveHour = &claude.Window{PercentUsed: five, ResetsAt: reset}
	}
	if week >= 0 {
		r.SevenDay = &claude.Window{PercentUsed: week, ResetsAt: reset.Add(48 * time.Hour)}
	}
	return r
}

type sinkLog struct {
	mu  sync.Mutex
	got []Windows
}

func (s *sinkLog) add(w Windows) { s.mu.Lock(); s.got = append(s.got, w); s.mu.Unlock() }

// R1, R3: the sink gets the windows after a good run, through Run and RunClaude, read at the run's end.
func TestUsageSinkAfterGoodRun(t *testing.T) {
	ended := time.Date(2026, 12, 30, 17, 4, 51, 0, time.FixedZone("x", 3600))
	reset := time.Date(2026, 12, 30, 20, 0, 0, 0, time.UTC)
	cr := &claude.Result{SessionID: "s", Subtype: "success", TotalCostUSD: 1, Ended: ended, RateLimits: rl(42, 61, reset)}
	for _, via := range []string{"Run", "RunClaude"} {
		t.Run(via, func(t *testing.T) {
			p := claudeAt(time.Now(), fakeRun(cr, nil, nil))
			var s sinkLog
			p.SetUsageSink(s.add)
			var res *Result
			var err error
			if via == "Run" {
				res, err = p.Run(context.Background(), Turn{Prompt: "p"})
			} else {
				var c *claude.Result
				c, err = p.RunClaude(context.Background(), claude.Opts{Prompt: "p"})
				if c != cr {
					t.Error("RunClaude must return the run's result untouched")
				}
			}
			if err != nil {
				t.Fatal(err)
			}
			if via == "Run" && (res.SessionID != "s" || res.Subtype != "success") {
				t.Errorf("result changed: %+v", res)
			}
			if len(s.got) != 1 {
				t.Fatalf("sink calls: %d", len(s.got))
			}
			w := s.got[0]
			if w.Provider != "claude" || !w.ReadAt.Equal(ended) || w.ReadAt.Location() != time.UTC {
				t.Errorf("provider/read time: %+v", w)
			}
			if w.FiveHour == nil || w.Weekly == nil || w.FiveHour.PercentUsed != 42 || w.Weekly.PercentUsed != 61 ||
				!w.FiveHour.ResetsAt.Equal(reset) || !w.Weekly.ResetsAt.Equal(reset.Add(48*time.Hour)) {
				t.Errorf("windows: %+v %+v", w.FiveHour, w.Weekly)
			}
		})
	}
}

// R3: a window the run didn't report is nil, so the engine leaves it alone.
func TestUsageSinkOneWindow(t *testing.T) {
	p := claudeAt(time.Now(), fakeRun(&claude.Result{Ended: time.Now(), RateLimits: rl(10, -1, time.Now())}, nil, nil))
	var s sinkLog
	p.SetUsageSink(s.add)
	if _, err := p.Run(context.Background(), Turn{}); err != nil {
		t.Fatal(err)
	}
	if len(s.got) != 1 || s.got[0].FiveHour == nil || s.got[0].Weekly != nil {
		t.Fatalf("got %+v", s.got)
	}
}

// R3: a run with no figures never calls the sink.
func TestUsageSinkNotCalledWithoutFigures(t *testing.T) {
	p := claudeAt(time.Now(), fakeRun(&claude.Result{Ended: time.Now()}, nil, nil))
	var s sinkLog
	p.SetUsageSink(s.add)
	p.Run(context.Background(), Turn{})
	p.RunClaude(context.Background(), claude.Opts{})
	if len(s.got) != 0 {
		t.Fatalf("sink called: %+v", s.got)
	}
}

// R2, R12: a failed run still gives its figures, and the error, limit and result are unchanged by the sink.
func TestUsageSinkOnFailedRunLeavesErrorsAlone(t *testing.T) {
	now := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	mkRes := func() *claude.Result {
		return &claude.Result{SessionID: "s", IsError: true, Result: "Claude AI usage limit reached|1798632000", Ended: now, RateLimits: rl(99, 70, now.Add(time.Hour))}
	}
	err0 := errors.New("claude run ended with an error (subtype success): Claude AI usage limit reached|1798632000")

	var with sinkLog
	pw := claudeAt(now, fakeRun(mkRes(), err0, nil))
	pw.SetUsageSink(with.add)
	rw, ew := pw.Run(context.Background(), Turn{})

	po := claudeAt(now, fakeRun(mkRes(), err0, nil)) // no sink
	ro, eo := po.Run(context.Background(), Turn{})

	if len(with.got) != 1 || with.got[0].FiveHour == nil || with.got[0].FiveHour.PercentUsed != 99 {
		t.Fatalf("sink: %+v", with.got)
	}
	var le, leo *LimitError
	if !errors.As(ew, &le) || !errors.As(eo, &leo) || !le.Resume.Equal(leo.Resume) || le.Resume.IsZero() {
		t.Fatalf("limit errors differ: %v / %v", ew, eo)
	}
	if !reflect.DeepEqual(rw, ro) {
		t.Fatalf("results differ:\n%+v\n%+v", rw, ro)
	}
	// The same for a run that failed some other way.
	var s2 sinkLog
	other := mkRes()
	other.Result = "something else went wrong" // not a limit: a limit text would (rightly) give a LimitError
	p2 := claudeAt(now, fakeRun(other, errors.New("claude: exit status 1: boom"), nil))
	p2.SetUsageSink(s2.add)
	if _, err := p2.Run(context.Background(), Turn{}); err == nil || err.Error() != "claude: exit status 1: boom" || len(s2.got) != 1 {
		t.Fatalf("err %v, sink %d", err, len(s2.got))
	}
}

// R1: with a zero Ended (a test fake), the provider's clock is the read time.
func TestUsageSinkReadTimeFallsBackToClock(t *testing.T) {
	now := time.Date(2026, 12, 30, 10, 0, 0, 0, time.FixedZone("x", -3600))
	p := claudeAt(now, fakeRun(&claude.Result{RateLimits: rl(5, 6, now)}, nil, nil))
	var s sinkLog
	p.SetUsageSink(s.add)
	p.Run(context.Background(), Turn{})
	if len(s.got) != 1 || !s.got[0].ReadAt.Equal(now) {
		t.Fatalf("got %+v", s.got)
	}
}

// No sink, nil result and nil figures never panic.
func TestUsageNoSinkNoPanic(t *testing.T) {
	claudeAt(time.Now(), fakeRun(&claude.Result{RateLimits: rl(1, 2, time.Now())}, nil, nil)).Run(context.Background(), Turn{})
	p := claudeAt(time.Now(), fakeRun(nil, errors.New("x"), nil))
	var s sinkLog
	p.SetUsageSink(s.add)
	p.Run(context.Background(), Turn{})
	p.RunClaude(context.Background(), claude.Opts{})
	if len(s.got) != 0 {
		t.Fatal("sink called for a nil result")
	}
}
