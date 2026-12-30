package factory

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
)

// Ready / Not ready tags, R4: the optional waits-for tag on a step. One parser reads it for After merging
// steps and check steps, and gives one canonical text. Made-up values only.

func TestParseWaits(t *testing.T) {
	for _, tc := range []struct {
		name, in, want string
		err            string // substring of the error, "" for none
	}{
		{"no tag is fine", "", "", ""},
		{"blank is no tag", "   ", "", ""},
		{"a date", "Not before 2027-01-05", "Not before 2027-01-05", ""},
		{"a date, any case", "not before 2027-01-05", "Not before 2027-01-05", ""},
		{"a step", "After step 2", "After step 2", ""},
		{"a step, any case", "after STEP 2", "After step 2", ""},
		{"migration", "After migration", "After migration", ""},
		{"deploy", "after deploy", "After deploy", ""},
		{"scheduled job", "After scheduled job", "After scheduled job", ""},
		{"event", "After event", "After event", ""},
		{"free text", "After the first nightly run", "After the first nightly run", ""},
		{"bare migration", "migration", "After migration", ""},
		{"bare deploy", "Deploy", "After deploy", ""},
		{"bare scheduled job", "scheduled job", "After scheduled job", ""},
		{"bare event", "event", "After event", ""},
		{"bad month", "Not before 2027-13-01", "", `"Not before 2027-13-01" isn't a valid date: write it as YYYY-MM-DD`},
		{"not a date", "Not before soon", "", "YYYY-MM-DD"},
		{"step zero", "After step 0", "", "needs a step number from 1"},
		{"step x", "After step x", "", "needs a step number from 1"},
		{"junk", "whenever you like", "", "*"}, // any error
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseWaits(tc.in)
			if tc.err != "" {
				if err == nil || (tc.err != "*" && !strings.Contains(err.Error(), tc.err)) {
					t.Fatalf("parseWaits(%q) = %q, %v; want an error with %q", tc.in, got, err, tc.err)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("parseWaits(%q) = %q, %v; want %q", tc.in, got, err, tc.want)
			}
		})
	}
}

// R4: check steps keep a good waits, normalise a bare kind word, and drop a bad one with one problem.
func TestCleanStepsWaits(t *testing.T) {
	e := newRW(t)
	app := &e.cfg.Apps[0]
	steps := stepsJSON(`[{"owner":"owner","do":"One","expect":"ok","waits":"Not before 2027-01-05"},
		{"owner":"owner","do":"Two","expect":"ok","waits":"deploy"},
		{"owner":"owner","do":"Three","expect":"ok","waits":"Not before 2027-13-01"},
		{"owner":"owner","do":"Four","expect":"ok"}]`)
	text, probs, err := cleanSteps(app, steps)
	if err != nil {
		t.Fatal(err)
	}
	var got []checkStep
	if err := json.Unmarshal([]byte(text), &got); err != nil || len(got) != 4 {
		t.Fatalf("saved %q (%v)", text, err)
	}
	for i, want := range []string{"Not before 2027-01-05", "After deploy", "", ""} {
		if got[i].Waits != want {
			t.Errorf("step %d waits = %q, want %q", i+1, got[i].Waits, want)
		}
	}
	if len(probs) != 1 || !strings.Contains(probs[0], "step 3") || !strings.Contains(probs[0], "waits-for tag") || !strings.Contains(probs[0], "was left out") {
		t.Errorf("want one problem naming step 3, got %v", probs)
	}
	// an old step with no waits is saved without the field
	if strings.Count(text, `"waits"`) != 2 {
		t.Errorf("only the two good tags should be stored: %s", text)
	}
}

// R4: a bad tag is refused with a message in the request's thread, and the steps are still saved.
func TestSaveStepsSaysAboutABadWaits(t *testing.T) {
	e := newRW(t)
	r := &Request{App: &e.cfg.Apps[0], Issue: 7, Title: "Add widgets", Channel: "C1", ThreadTS: "100.1"}
	steps := stepsJSON(`[{"owner":"owner","do":"Open the page","expect":"A list","waits":"Not before 2027-13-01"}]`)
	e.c.saveSteps(context.Background(), r, steps)
	if got := e.check(7).Steps; !strings.Contains(got, "Open the page") || strings.Contains(got, "2027-13-01") {
		t.Errorf("the step should be saved without its bad tag: %s", got)
	}
	m := e.fs.waitFor(t, "waits-for tag")
	if m.ThreadTS != "100.1" || !strings.Contains(m.Text, "2027-13-01") {
		t.Errorf("message = %+v", m)
	}
}

// R4: the report the Command Center reads carries each step's waits, and nothing for a step without one.
func TestOwnerStepsJSONCarriesWaits(t *testing.T) {
	stored := `[{"owner":"owner","do":"Open it","expect":"A page","waits":"After step 1"},{"owner":"owner","do":"Then this","expect":"ok"}]`
	got := ownerList(t, ownerStepsJSON(stored))
	if len(got) != 2 || got[0]["waits"] != "After step 1" {
		t.Fatalf("owner steps: %v", got)
	}
	if _, has := got[1]["waits"]; has {
		t.Errorf("a step with no tag should have no waits key: %v", got[1])
	}
}

// R3/R4: the Slack check shows a step's waits-for tag under it.
func TestStepPartsShowWaits(t *testing.T) {
	stored := `[{"owner":"owner","do":"Open it","expect":"A page","waits":"Not before 2027-01-05"},{"owner":"owner","do":"Then this","expect":"ok"}]`
	parts := stepParts(stored, "https://example.test/issues/1")
	if len(parts) != 2 || !strings.Contains(parts[0], "_Waits:_ Not before 2027-01-05") || strings.Contains(parts[1], "Waits") {
		t.Errorf("parts: %#v", parts)
	}
}

// R4: the checker's schemas offer waits and require it, and stay valid JSON.
func TestWaitsInSchemas(t *testing.T) {
	for name, s := range map[string]string{"check": schemaBACheck, "routing": schemaBACheckRouting, "rewrite": schemaRewriteChecks} {
		var v map[string]any
		if err := json.Unmarshal([]byte(s), &v); err != nil {
			t.Fatalf("%s: not JSON: %v", name, err)
		}
		if !strings.Contains(s, `"waits":{"type":"string"`) {
			t.Errorf("%s: no waits property", name)
		}
		if !strings.Contains(s, `"waits"`) || !requiredHasWaits(s) {
			t.Errorf("%s: waits is not in a required list", name)
		}
	}
	if !strings.Contains(checkStepItemSchema, `"waits"`) {
		t.Error("checkStepItemSchema has no waits")
	}
}

func requiredHasWaits(schema string) bool {
	var walk func(v any) bool
	walk = func(v any) bool {
		switch x := v.(type) {
		case map[string]any:
			if req, ok := x["required"].([]any); ok {
				for _, r := range req {
					if r == "waits" {
						return true
					}
				}
			}
			for _, c := range x {
				if walk(c) {
					return true
				}
			}
		case []any:
			for _, c := range x {
				if walk(c) {
					return true
				}
			}
		}
		return false
	}
	var v any
	_ = json.Unmarshal([]byte(schema), &v)
	return walk(v)
}

// R4: the engineer's role file and the running guide list the new timing forms (generic wording, no suite names).
func TestDocsListTheWaitsForms(t *testing.T) {
	for _, f := range []string{"../../roles/engineer.md", "../../docs/running.md"} {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{"After step <N>", "After migration", "After deploy", "After scheduled job", "After event"} {
			if !strings.Contains(string(b), want) {
				t.Errorf("%s doesn't mention %q", f, want)
			}
		}
	}
}
