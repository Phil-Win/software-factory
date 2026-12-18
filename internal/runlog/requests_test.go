package runlog

import (
	"testing"
	"time"
)

// R15: the up-front estimate the Merged message reads.
func TestUpfrontEstimate(t *testing.T) {
	l, err := Open(t.TempDir(), "s")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if err := l.AddRequest("a", "o/app", 1, "https://github.com/o/app/issues/1", "One", time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, ok := l.UpfrontEstimate("o/app", 1); ok {
		t.Fatal("no plan recorded yet: want ok == false")
	}
	if _, ok := l.UpfrontEstimate("o/app", 99); ok {
		t.Fatal("unknown request: want ok == false")
	}
	if err := l.Plan("o/app", 1, "feature", "", 18, "medium"); err != nil {
		t.Fatal(err)
	}
	if h, ok := l.UpfrontEstimate("o/app", 1); !ok || h != 18 {
		t.Fatalf("UpfrontEstimate = %v, %v; want 18, true", h, ok)
	}
}
