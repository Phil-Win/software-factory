package runlog

// Acceptance tests for "Sort every after-merging step by the access it needs", R12: a follow-up is opened once.

import (
	"testing"
)

func TestClaimFollowUpOnceAndRelease(t *testing.T) {
	dir := t.TempDir()
	l, err := Open(dir, "s")
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := l.ClaimFollowUp("o/r", 1, "web", 0, "web", "Add a badge."); err != nil || !ok {
		t.Fatalf("first claim: %v %v", ok, err)
	}
	if ok, _ := l.ClaimFollowUp("o/r", 1, "web", 0, "web", "Add a badge."); ok {
		t.Fatal("R12: the same follow-up must not be claimed twice")
	}
	if ok, _ := l.ClaimFollowUp("o/r", 1, "web", 1, "web", "Another."); !ok {
		t.Fatal("a different follow-up is claimable")
	}
	if err := l.ReleaseFollowUp("o/r", 1, "web", 0); err != nil {
		t.Fatal(err)
	}
	if ok, _ := l.ClaimFollowUp("o/r", 1, "web", 0, "web", "Add a badge."); !ok {
		t.Fatal("a released follow-up can be claimed again")
	}
	l.Close()
	l2, err := Open(dir, "s") // a restart keeps the claims
	if err != nil {
		t.Fatal(err)
	}
	defer l2.Close()
	if ok, _ := l2.ClaimFollowUp("o/r", 1, "web", 1, "web", "Another."); ok {
		t.Fatal("R12: the claim should survive a restart")
	}
}
