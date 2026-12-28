package factory

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

// The factory owner and its probe are offered only through withAutoSteps, and every schema stays valid JSON.
func TestWithAutoStepsSchema(t *testing.T) {
	for name, s := range map[string]string{"check": schemaBACheck, "routing": schemaBACheckRouting} {
		got := withAutoSteps(s)
		var v map[string]any
		if err := json.Unmarshal([]byte(got), &v); err != nil {
			t.Fatalf("%s: not JSON: %v", name, err)
		}
		if !strings.Contains(got, `"factory"`) || !strings.Contains(got, `"probe":{`) || !strings.Contains(got, `"undo","probe"`) {
			t.Errorf("%s: factory owner or probe missing", name)
		}
		if strings.Contains(s, `"factory"`) || strings.Contains(s, `"probe"`) {
			t.Errorf("%s: today's schema changed", name)
		}
	}
}

// R7: the checker writes nothing to GitHub and opens no request.
func TestCheckerHasNoGitHubWrites(t *testing.T) {
	b, err := os.ReadFile("autocheck.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range []string{"gh.Comment", "gh.CreateIssue", "gh.Close", "gh.SetStage", "openRequest", "openFix", "gh.EditPRBody", "gh.CreatePR"} {
		if strings.Contains(string(b), w) {
			t.Errorf("R7: autocheck.go calls %s", w)
		}
	}
}
