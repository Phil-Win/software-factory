package factory

import (
	"testing"
	"time"

	"github.com/Phil-Win/software-factory/internal/provider"
)

func holdProviders(t *testing.T) *Providers {
	t.Helper()
	cfg := cfgWith(nil)
	ps, err := NewProviders(cfg, provider.NewClaude(nil))
	if err != nil {
		t.Fatal(err)
	}
	return ps
}

// R8: the retry interval starts at 10 minutes, doubles, stops at 6 hours, and starts again after the hold clears.
func TestHoldIntervalGrowsAndResets(t *testing.T) {
	ps := holdProviders(t)
	now := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	h, notify := ps.markHeld("claude", provider.SignIn, now)
	if !notify || h.Attempts != 0 || !h.NextTry.Equal(now.Add(10*time.Minute)) {
		t.Fatalf("new hold: %+v notify=%t", h, notify)
	}
	if ps.heldUntil("claude", now).IsZero() {
		t.Fatal("a hold with its next try in the future must report it")
	}
	if !ps.heldUntil("claude", now.Add(10*time.Minute)).IsZero() {
		t.Fatal("a due try may run: heldUntil is zero")
	}
	want := []time.Duration{20, 40, 80, 160, 320, 360, 360}
	for i, w := range want {
		now = h.NextTry
		h, notify = ps.markHeld("claude", provider.SignIn, now)
		if notify {
			t.Errorf("retry %d with the same kind must not notify", i+1)
		}
		if got := h.NextTry.Sub(now); got != w*time.Minute {
			t.Errorf("after failed retry %d: next try in %s, want %s", i+1, got, w*time.Minute)
		}
	}
	if old, ok := ps.clearHold("claude"); !ok || old.Provider != "claude" {
		t.Fatalf("clearHold: %+v %t", old, ok)
	}
	if _, ok := ps.clearHold("claude"); ok {
		t.Fatal("clearing a hold that's gone must say so")
	}
	h, notify = ps.markHeld("claude", provider.SignIn, now)
	if !notify || h.NextTry.Sub(now) != 10*time.Minute {
		t.Fatalf("a hold after a clear starts again at 10 minutes: %+v notify=%t", h, notify)
	}
}

// R8: the interval, its ceiling are settable in tests.
func TestHoldBackoffIsSettable(t *testing.T) {
	ps := holdProviders(t)
	ps.setHoldBackoff(time.Second, 3*time.Second)
	now := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	h, _ := ps.markHeld("claude", provider.Outage, now)
	var gaps []time.Duration
	for i := 0; i < 4; i++ {
		gaps = append(gaps, h.NextTry.Sub(now))
		now = h.NextTry
		h, _ = ps.markHeld("claude", provider.Outage, now)
	}
	if gaps[0] != time.Second || gaps[1] != 2*time.Second || gaps[2] != 3*time.Second || gaps[3] != 3*time.Second {
		t.Fatalf("gaps %v", gaps)
	}
}

// R6: a post is wanted at the start and when the kind changes, and the back-off goes on after a change.
func TestMarkHeldNotifiesOnKindChange(t *testing.T) {
	ps := holdProviders(t)
	now := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	h, _ := ps.markHeld("claude", provider.SignIn, now)
	now = h.NextTry
	h, _ = ps.markHeld("claude", provider.SignIn, now) // attempts 1
	now = h.NextTry
	h, notify := ps.markHeld("claude", provider.Outage, now)
	if !notify || h.Kind != provider.Outage {
		t.Fatalf("kind change: %+v notify=%t", h, notify)
	}
	if h.Attempts != 2 || h.NextTry.Sub(now) != 40*time.Minute {
		t.Fatalf("the back-off goes on after a change: %+v", h)
	}
	now = h.NextTry
	if _, notify := ps.markHeld("claude", provider.Outage, now); notify {
		t.Fatal("the same kind again must not notify")
	}
}

// R5: holds are listed (Claude first) and put back from a saved list.
func TestHoldsSnapshotAndRestore(t *testing.T) {
	ps := holdProviders(t)
	now := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	ps.markHeld("claude", provider.PlanEnded, now)
	hs := ps.holds()
	if len(hs) != 1 || hs[0].Provider != "claude" || hs[0].Kind != provider.PlanEnded || !hs[0].Since.Equal(now) {
		t.Fatalf("holds: %+v", hs)
	}
	other := holdProviders(t)
	other.restoreHolds(hs)
	if got := other.heldUntil("claude", now); !got.Equal(now.Add(10 * time.Minute)) {
		t.Fatalf("restored hold's next try: %v", got)
	}
}
