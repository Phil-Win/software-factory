package config

// Acceptance tests for change 2026-12-27 (the admin desk's read and browser steps): the auto_checks.desk
// block and models.reader. Uses loadAuto from autochecks_test.go.

import (
	"strings"
	"testing"
	"time"
)

// Defaults: 6 hours between tries, a 3-day window, Monday 08:00 (R4, R13).
func TestDeskChecksDefaults(t *testing.T) {
	c, err := loadAuto(t, "auto_checks: {enabled: true}\n", "")
	if err != nil {
		t.Fatal(err)
	}
	d := c.AutoChecks.Desk
	if d.Retry() != 6*time.Hour || d.Window() != 72*time.Hour {
		t.Errorf("R4: retry %v window %v, want 6h and 72h", d.Retry(), d.Window())
	}
	day, h, m := d.Summary()
	if day != time.Monday || h != 8 || m != 0 {
		t.Errorf("R13: summary %v %d:%d, want Monday 08:00", day, h, m)
	}
}

// The numbers, day, time and channel come from the config (R4, R13).
func TestDeskChecksFromConfig(t *testing.T) {
	c, err := loadAuto(t, "auto_checks:\n  enabled: true\n  desk: {retry_hours: 2, retry_days: 1, summary_channel: C0123ABCD, summary_day: friday, summary_time: \"17:30\"}\n", "")
	if err != nil {
		t.Fatal(err)
	}
	d := c.AutoChecks.Desk
	if d.Retry() != 2*time.Hour || d.Window() != 24*time.Hour {
		t.Errorf("R4: retry %v window %v", d.Retry(), d.Window())
	}
	day, h, m := d.Summary()
	if day != time.Friday || h != 17 || m != 30 {
		t.Errorf("R13: %v %d:%d", day, h, m)
	}
	if d.SummaryChannel != "C0123ABCD" {
		t.Errorf("R13: channel %q", d.SummaryChannel)
	}
}

func TestDeskChecksValidation(t *testing.T) {
	for _, tc := range []struct{ name, desk, want string }{
		{"negative hours", "{retry_hours: -1}", "retry_hours"},
		{"negative days", "{retry_days: -2}", "retry_days"},
		{"unknown day", "{summary_day: someday}", "summary_day"},
		{"bad time", "{summary_time: \"8am\"}", "summary_time"},
		{"time out of range", "{summary_time: \"25:00\"}", "summary_time"},
		{"bad channel", "{summary_channel: \"not a channel\"}", "summary_channel"},
	} {
		_, err := loadAuto(t, "auto_checks:\n  enabled: true\n  desk: "+tc.desk+"\n", "")
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: want an error naming %s, got %v", tc.name, tc.want, err)
		}
	}
}
