package factory

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/Phil-Win/software-factory/internal/runlog"
)

// One check page, R17, R19: the steps the owner is shown are worked out once, by the factory, stored in
// checklists.owner_steps, and read as they are by the Command Center. Made-up steps only.

func ownerList(t *testing.T, s string) []map[string]string {
	t.Helper()
	var out []map[string]string
	if err := json.Unmarshal([]byte(s), &out); err != nil {
		t.Fatalf("not a JSON array of steps: %q (%v)", s, err)
	}
	return out
}

func TestOwnerStepsJSON(t *testing.T) {
	mixed := `[{"owner":"owner","do":"Open the Widgets page","expect":"A list","link":"https://app.example.com/widgets","changes":"Adds a widget","undo":"Delete it"},
	  {"owner":"admin","do":"Run the deploy","expect":"It starts"},
	  {"owner":"tests","do":"Sorting works","expect":"Sorted","test":"TestSort"}]`
	five := `[{"owner":"owner","do":"One","expect":"x"},{"owner":"owner","do":"Two","expect":"x"},{"owner":"owner","do":"Three","expect":"x"},
	  {"owner":"owner","do":"Four","expect":"x"},{"owner":"owner","do":"Five","expect":"x"}]`
	legacy := `[{"do":"Look at it","expect":"ok"},{"do":"Look again","expect":"ok"},{"do":"And again","expect":"ok"},{"do":"Once more","expect":"ok"}]`
	forbidden := `[{"owner":"owner","do":"Open the Widgets page","expect":"A list"},{"owner":"owner","do":"Read config.yaml","expect":"ok"},
	  {"owner":"owner","do":"Change the price to $5","expect":"saved"}]`

	for name, tc := range map[string]struct {
		stored string
		want   []string // the do texts, in order
	}{
		"owner, admin and tests steps": {mixed, []string{"Open the Widgets page"}},
		"over three":                   {five, []string{"One", "Two", "Three"}},
		"legacy shows everything":      {legacy, []string{"Look at it", "Look again", "And again", "Once more"}},
		"rules apply":                  {forbidden, []string{"Open the Widgets page"}},
		"empty":                        {"", nil},
		"only admin":                   {`[{"owner":"admin","do":"Run the deploy","expect":"ok"}]`, nil},
	} {
		got := ownerList(t, ownerStepsJSON(tc.stored))
		var dos []string
		for _, s := range got {
			dos = append(dos, s["do"])
		}
		if strings.Join(dos, "|") != strings.Join(tc.want, "|") {
			t.Errorf("%s: %v, want %v", name, dos, tc.want)
		}
		// The same steps the Slack check shows: planSteps decides.
		if p := planSteps(tc.stored); !p.empty && !p.legacy && len(p.owner) != len(got) {
			t.Errorf("%s: %d stored, planSteps says %d", name, len(got), len(p.owner))
		}
	}
	if got := ownerStepsJSON(""); strings.TrimSpace(got) != "[]" {
		t.Errorf("empty must be [], got %q", got)
	}
}

func TestOwnerStepsJSONFieldsAndOmission(t *testing.T) {
	got := ownerList(t, ownerStepsJSON(`[{"owner":"owner","do":"Open it","expect":"A page","link":"https://app.example.com/x","changes":"Adds one","undo":"Delete it"},
	  {"owner":"owner","do":"Look","expect":"Fine"}]`))
	if len(got) != 2 {
		t.Fatalf("%v", got)
	}
	if got[0]["do"] != "Open it" || got[0]["expect"] != "A page" || got[0]["link"] != "https://app.example.com/x" || got[0]["changes"] != "Adds one" || got[0]["undo"] != "Delete it" {
		t.Errorf("first: %v", got[0])
	}
	for _, k := range []string{"link", "changes", "undo"} {
		if _, ok := got[1][k]; ok {
			t.Errorf("empty %q was not left out: %v", k, got[1])
		}
	}
	if _, ok := got[0]["owner"]; ok {
		t.Error("the owner key is stored with the shown steps")
	}
}

func TestBackfillFillsOnlyRowsNotWorkedOutYet(t *testing.T) {
	e := newFlow(t, nil, checkRun(nil))
	stored := `[{"owner":"owner","do":"Open it","expect":"A page"},{"owner":"admin","do":"Run the deploy","expect":"ok"}]`
	e.rl.SetSteps("o/app1", 1, stored, "")
	e.rl.SetSteps("o/app1", 2, "", "")
	e.rl.SetSteps("o/app1", 3, stored, `[{"do":"kept as it was"}]`)
	e.c.backfillOwnerSteps()
	if got := ownerList(t, e.check(1).OwnerSteps); len(got) != 1 || got[0]["do"] != "Open it" {
		t.Errorf("#1: %q", e.check(1).OwnerSteps)
	}
	if got := strings.TrimSpace(e.check(2).OwnerSteps); got != "[]" {
		t.Errorf("#2 (no steps): %q", got)
	}
	if got := e.check(3).OwnerSteps; !strings.Contains(got, "kept as it was") {
		t.Errorf("#3 was rewritten: %q", got)
	}
	left, _ := e.rl.ChecklistsWithoutOwnerSteps()
	if len(left) != 0 {
		t.Errorf("still without: %+v", left)
	}
	e.c.backfillOwnerSteps() // again: nothing changes
	if got := e.check(3).OwnerSteps; !strings.Contains(got, "kept as it was") {
		t.Errorf("second pass: %q", got)
	}
}

func TestRunBackfillsAtStartUp(t *testing.T) {
	e := newFlow(t, nil, checkRun(nil))
	e.rl.SetSteps("o/app1", 5, `[{"owner":"owner","do":"Open it","expect":"A page"}]`, "")
	e.start()
	for i := 0; i < 500 && e.check(5).OwnerSteps == ""; i++ {
		time.Sleep(20 * time.Millisecond)
	}
	if len(ownerList(t, e.check(5).OwnerSteps)) != 1 {
		t.Errorf("not backfilled: %q", e.check(5).OwnerSteps)
	}
}

// A final check saves the shown steps beside the written ones.
func TestFinalCheckStoresTheOwnerSteps(t *testing.T) {
	steps := stepsJSON(`[{"owner":"owner","do":"Open Widgets","expect":"A widget appears","link":"https://app.example.com/widgets"},
		{"owner":"admin","do":"Run the deploy","expect":"It starts"},
		{"owner":"tests","do":"Sorting works","expect":"Sorted","test":"TestSort"}]`)
	e, _ := mergedFlow(t, steps)
	k := e.check(7)
	got := ownerList(t, k.OwnerSteps)
	if len(got) != 1 || got[0]["do"] != "Open Widgets" || got[0]["link"] != "https://app.example.com/widgets" {
		t.Errorf("owner steps: %q", k.OwnerSteps)
	}
	if !strings.Contains(k.Steps, "Run the deploy") || k.State != runlog.CheckPending {
		t.Errorf("stored steps or state changed: %+v", k)
	}
}
