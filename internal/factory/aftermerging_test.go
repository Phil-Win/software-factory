package factory

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
)

// R16, R16a, R17, R18: the shared "After merging" rule on the shared sample sections in testdata/after-merging
// (the command center keeps identical copies and cases.json says what each must give). Made-up names only.

const amDir = "../../testdata/after-merging"

type amCase struct {
	Strict  string `json:"strict"` // R15: "ok" or "refused" by the strict check on a new file
	Nothing bool   `json:"nothing"`
	Error   bool   `json:"error"`
	Steps   []struct {
		Who   string `json:"who"`
		Need  string `json:"need"`
		What  string `json:"what"`
		Check string `json:"check"`
	} `json:"steps"`
}

func amLines(t *testing.T, name string) []string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(amDir, name))
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimRight(string(b), "\n"), "\n")
}

func TestAfterMergingSharedSamples(t *testing.T) {
	var cases map[string]amCase
	b, err := os.ReadFile(filepath.Join(amDir, "cases.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &cases); err != nil {
		t.Fatal(err)
	}
	files, _ := filepath.Glob(filepath.Join(amDir, "*.md"))
	var names []string
	for _, f := range files {
		names = append(names, filepath.Base(f))
	}
	var listed []string
	for n := range cases {
		listed = append(listed, n)
	}
	sort.Strings(names)
	sort.Strings(listed)
	if !reflect.DeepEqual(names, listed) {
		t.Fatalf("cases.json lists %v, files are %v", listed, names)
	}
	for name, want := range cases {
		t.Run(name, func(t *testing.T) {
			steps, nothing, err := ParseSection(amLines(t, name))
			if want.Error {
				if err == nil || len(steps) != 0 {
					t.Fatalf("want an error, got steps=%v nothing=%v err=%v", steps, nothing, err)
				}
				return
			}
			if err != nil || nothing != want.Nothing || len(steps) != len(want.Steps) {
				t.Fatalf("steps=%v nothing=%v err=%v, want %+v", steps, nothing, err, want)
			}
			for i, s := range steps {
				w := want.Steps[i]
				if s.Who != w.Who || s.Need != w.Need || s.What != w.What || s.Check != w.Check {
					t.Errorf("step %d = %+v, want %+v", i, s, w)
				}
			}
		})
	}
}

// R15: the strict check on a new file, run on each shared sample as the only part of a one-repo file.
func TestAfterMergingSharedSamplesStrict(t *testing.T) {
	var cases map[string]amCase
	b, err := os.ReadFile(filepath.Join(amDir, "cases.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &cases); err != nil {
		t.Fatal(err)
	}
	for name, want := range cases {
		t.Run(name, func(t *testing.T) {
			if want.Strict != "ok" && want.Strict != "refused" {
				t.Fatalf(`cases.json needs "strict": "ok" or "refused" for %s, got %q`, name, want.Strict)
			}
			got := CheckAfterMerging("## web\n"+strings.Join(amLines(t, name), "\n")+"\n", []string{"web"}, nil, []string{"web"})
			if want.Strict == "ok" && len(got) != 0 {
				t.Fatalf("want accepted, got %v", got)
			}
			if want.Strict == "refused" && len(got) == 0 {
				t.Fatal("want refused")
			}
		})
	}
	// The old samples are refused for having no access, and the tagged one is read with its tags kept in what.
	old := CheckAfterMerging("## web\n"+strings.Join(amLines(t, "ok-two-steps.md"), "\n")+"\n", []string{"web"}, nil, []string{"web"})
	if !strings.Contains(strings.Join(old, "\n"), "access") {
		t.Errorf("R5: old sample should be refused for no access: %v", old)
	}
	steps, _, err := ParseSection(amLines(t, "ok-access-tags.md"))
	if err != nil || len(steps) != 2 || !strings.HasPrefix(steps[0].What, "[host] Not before 2027-01-03:") || !strings.HasPrefix(steps[1].What, "[decision] Decide:") {
		t.Errorf("tagged lines should be read with the tags in what: %+v %v", steps, err)
	}
}

func TestParseSectionLimits(t *testing.T) {
	step := "- [Owner] [Optional] Do a thing so it works. Check: Look."
	var twenty, twentyOne []string
	for i := 0; i < 21; i++ {
		if i < 20 {
			twenty = append(twenty, step)
		}
		twentyOne = append(twentyOne, step)
	}
	if s, _, err := ParseSection(twenty); err != nil || len(s) != 20 {
		t.Fatalf("20 steps: %d %v", len(s), err)
	}
	if _, _, err := ParseSection(twentyOne); err == nil {
		t.Fatal("21 steps should be refused")
	}
	for _, c := range []string{"Can't be checked", "can't be checked.", "Can’t be checked"} {
		s, _, err := ParseSection([]string{"- [Admin] [Optional] Add the address so deploys work. Check: " + c})
		if err != nil || len(s) != 1 || s[0].Check != "" {
			t.Errorf("%q: %+v %v", c, s, err)
		}
	}
}

const twoRepos = "# After merging\n\n## api\nNothing to do.\n\n## web\n- [Admin] [Required] [host] Apply the file so it works. Check: The page shows it.\n"

func TestParseAfterMergingFileSplitsPerRepo(t *testing.T) {
	parts, err := ParseAfterMergingFile(twoRepos)
	if err != nil {
		t.Fatal(err)
	}
	if len(parts) != 2 || strings.TrimSpace(strings.Join(parts["api"], "\n")) != "Nothing to do." || !strings.Contains(strings.Join(parts["web"], "\n"), "[Admin] [Required] [host]") {
		t.Fatalf("parts: %#v", parts)
	}
}

func TestCheckAfterMerging(t *testing.T) {
	defaults := []string{"Owner", "Admin"}
	for _, tc := range []struct {
		name, text string
		repos      []string
		owners     []string
		want       string // substring of the one problem, "" for none
	}{
		{"both parts fine, default names", twoRepos, []string{"api", "web"}, defaults, ""},
		{"no step_owners set uses the defaults", twoRepos, []string{"web"}, nil, ""},
		{"custom names accepted", "## web\n- [Lead] [Required] [decision] Decide: the rollout. Options: now, later. Recommended: now. Check: The plan is marked approved.\n- [Ops] [Optional] [host] Rotate the shared key so old copies stop working. Check: Can't be checked\n", []string{"web"}, []string{"Lead", "Ops"}, ""},
		{"unknown name lists the accepted ones", "## web\n" + strings.Join(amLines(t, "ok-custom-names.md"), "\n") + "\n", []string{"web"}, defaults, "Owner"},
		{"a changed repo with no part", twoRepos, []string{"api", "web", "docs"}, defaults, "docs"},
		{"a part for an unchanged repo is ignored", twoRepos + "\n## other\nnot valid at all\n", []string{"api", "web"}, defaults, ""},
		{"a part that doesn't parse", "## web\n- [Owner] Do it. Check: x\n", []string{"web"}, defaults, "web"},
		{"file missing", "", []string{"web"}, defaults, "after-merging"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := CheckAfterMerging(tc.text, tc.repos, tc.owners, []string{"api", "web", "docs"})
			if tc.want == "" && len(got) != 0 {
				t.Fatalf("want no problems, got %v", got)
			}
			if tc.want != "" && !strings.Contains(strings.Join(got, "\n"), tc.want) {
				t.Fatalf("want a problem naming %q, got %v", tc.want, got)
			}
		})
	}
}

func TestCheckAfterMergingRefusesMoreThanTwentySteps(t *testing.T) {
	step := "- [Admin] [Optional] [host] Do a thing so it works. Check: Look.\n"
	if got := CheckAfterMerging("## web\n"+strings.Repeat(step, 21), []string{"web"}, nil, []string{"web"}); len(got) == 0 {
		t.Fatal("21 steps should be a problem")
	}
}

func TestRenderSection(t *testing.T) {
	got := RenderSection([]string{"", "- [Owner] [Required] Do it so it works. Check: Look.", ""})
	if !strings.HasPrefix(got, "## After merging\n\n") || !strings.Contains(got, "- [Owner] [Required] Do it so it works. Check: Look.") {
		t.Fatalf("section:\n%q", got)
	}
	if AfterMergingMarker != "<!-- factory:after-merging v1 -->" || AfterMergingFile != "after-merging.md" {
		t.Fatalf("constants: %q %q", AfterMergingMarker, AfterMergingFile)
	}
}

// Ready / Not ready tags, R4: the new timing forms, and "After step N" must point at an earlier step.
func TestCheckAfterMergingWaitsTags(t *testing.T) {
	line := func(who, text string) string {
		return "- [" + who + "] [Required] [host] " + text + " Check: Look at it.\n"
	}
	for _, tc := range []struct {
		name, text, want string // want: substring of the one problem, "" for none
	}{
		{"after step 1 on step 2", line("Admin", "Run it.") + line("Admin", "After step 1: Then this so it works."), ""},
		{"after step 2 on step 2", line("Admin", "Run it.") + line("Admin", "After step 2: Then this so it works."), "earlier step"},
		{"after step 1 on step 1", line("Admin", "After step 1: Run it so it works."), "first step"},
		{"after step 5 on step 2", line("Admin", "Run it.") + line("Admin", "After step 5: Then this so it works."), "earlier step"},
		{"after migration", line("Admin", "After migration: Run it so it works."), ""},
		{"after deploy", line("Admin", "After deploy: Run it so it works."), ""},
		{"after scheduled job", line("Admin", "After scheduled job: Run it so it works."), ""},
		{"after event", line("Admin", "After event: Run it so it works."), ""},
		{"bad date is still refused", line("Admin", "Not before 2027-13-01: Run it so it works."), "valid date"},
		{"no tag is fine", line("Admin", "Run it so it works."), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := CheckAfterMerging("## web\n"+tc.text, []string{"web"}, nil, []string{"web"})
			if tc.want == "" && len(got) != 0 {
				t.Fatalf("want no problems, got %v", got)
			}
			if tc.want != "" && !strings.Contains(strings.Join(got, "\n"), tc.want) {
				t.Fatalf("want a problem with %q, got %v", tc.want, got)
			}
		})
	}
}

// Ready / Not ready tags, R4: an old section with no waits tag is read as before, and the shared tag sample
// keeps each tag in the step's text.
func TestWaitsTagsSample(t *testing.T) {
	steps, nothing, err := ParseSection(amLines(t, "ok-waits-tags.md"))
	if err != nil || nothing || len(steps) < 4 {
		t.Fatalf("steps=%v nothing=%v err=%v", steps, nothing, err)
	}
	all := ""
	for _, s := range steps {
		all += s.What + "\n"
	}
	for _, want := range []string{"After step 1:", "After migration:", "After deploy:", "After scheduled job:", "After event:"} {
		if !strings.Contains(all, want) {
			t.Errorf("the sample should hold %q: %s", want, all)
		}
	}
}
