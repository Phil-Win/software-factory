package factory

import (
	"os"
	"strings"
	"testing"
)

// R20: docs/running.md describes the usage-limit pause and its run-log event kinds.
func TestRunningDocsCoverUsageLimit(t *testing.T) {
	b, err := os.ReadFile("../../docs/running.md")
	if err != nil {
		t.Fatal(err)
	}
	doc := string(b)
	for _, want := range []string{"Claude usage limit", "`usage-limit`", "`resume`", "per estimated hour"} {
		if !strings.Contains(doc, want) {
			t.Errorf("docs/running.md doesn't mention %s", want)
		}
	}
}
