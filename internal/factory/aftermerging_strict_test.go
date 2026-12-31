package factory

import (
	"os"
	"strings"
	"testing"
)

// Acceptance tests for "Sort every after-merging step by the access it needs" (R1-R15). Made-up names only.

var allAccesses = []string{"[read]", "[browser]", "[app]", "[host]", "[secret]", "[decision]"}

func strict(owners []string, lines ...string) string {
	return strings.Join(CheckAfterMerging("## web\n"+strings.Join(lines, "\n")+"\n", []string{"web"}, owners, []string{"web", "api"}), "\n")
}

func TestStrictConfirmOnlyIsACheckStep(t *testing.T) { // R1, R2
	got := strict(nil, "- [Admin] [Required] [browser] Open the page and see that the new column shows. Check: The column shows.")
	if !strings.Contains(got, "check step") {
		t.Fatalf("R2: want a refusal saying it is a check step, got %q", got)
	}
	if !strings.Contains(got, "Open the page") {
		t.Errorf("R2: the refusal should name the step: %q", got)
	}
	for _, w := range []string{"Confirm the export works", "Verify the totals", "Check that it loads", "Make sure the job ran", "Make sure that it ran"} {
		if got := strict(nil, "- [Admin] [Required] [app] "+w+" so it is right. Check: Can't be checked"); !strings.Contains(got, "check step") {
			t.Errorf("R2: %q should be refused, got %q", w, got)
		}
	}
	if got := strict(nil, "- [Admin] [Required] [host] Apply the migration. Check: The page shows the new column."); got != "" {
		t.Errorf("R2: wording only after Check: is fine, got %q", got)
	}
	if got := strict(nil, "- [Admin] [Required] [host] Apply the migration. Check: Open the page and see that it shows; confirm it."); got != "" {
		t.Errorf("R2: confirm wording in Check: is fine, got %q", got)
	}
}

func TestStrictAccessIsRequiredAndSingle(t *testing.T) { // R4, R5
	for name, line := range map[string]string{
		"none":    "- [Admin] [Required] Apply the migration. Check: It shows.",
		"two":     "- [Admin] [Required] [host] [app] Apply the migration. Check: It shows.",
		"unknown": "- [Admin] [Required] [teleport] Apply the migration. Check: It shows.",
	} {
		got := strict(nil, line)
		if got == "" {
			t.Errorf("R5 %s: should be refused", name)
		}
		for _, a := range allAccesses {
			if !strings.Contains(got, a) {
				t.Errorf("R5 %s: message should list %s: %q", name, a, got)
			}
		}
	}
	for _, a := range []string{"read", "browser", "app", "host"} {
		if got := strict(nil, "- [Admin] [Required] ["+a+"] Apply the migration so it works. Check: It shows."); got != "" {
			t.Errorf("R4 [%s] by the admin desk: %q", a, got)
		}
	}
}

func TestStrictDesks(t *testing.T) { // R6, default and custom names
	for _, names := range [][]string{nil, {"Lead", "Ops"}} {
		owner, admin := "Owner", "Admin"
		if names != nil {
			owner, admin = names[0], names[1]
		}
		for _, a := range []string{"read", "browser", "app", "host"} {
			got := strict(names, "- ["+owner+"] [Required] ["+a+"] Apply the file so it works. Check: It shows.")
			if !strings.Contains(got, "admin desk") || !strings.Contains(got, admin) {
				t.Errorf("R6 %s [%s] naming %s: want an admin desk refusal, got %q", owner, a, owner, got)
			}
		}
		for _, line := range []string{
			"- [" + owner + "] [Required] [secret] Create the token so the job can sign in. Check: Can't be checked",
			"- [" + owner + "] [Required] [decision] Decide: the plan. Options: a, b. Recommended: a, it is simpler. Check: Can't be checked",
		} {
			if got := strict(names, line); got != "" {
				t.Errorf("R6: %q should pass, got %q", line, got)
			}
		}
		if got := strict(names, "- ["+admin+"] [Required] [secret] Create the token so the job can sign in. Check: Can't be checked"); got == "" {
			t.Errorf("R6: a [secret] step naming %s should be refused", admin)
		}
		if got := strict(names, "- ["+admin+"] [Required] [decision] Decide: x. Options: a, b. Recommended: a. Check: Can't be checked"); got == "" {
			t.Errorf("R6: a [decision] step naming %s should be refused", admin)
		}
	}
}

func TestStrictDecisionFormat(t *testing.T) { // R7
	for _, tc := range []struct{ line, missing string }{
		{"- [Owner] [Required] [decision] Decide: the plan. Recommended: a. Check: Can't be checked", "Options:"},
		{"- [Owner] [Required] [decision] Decide: the plan. Options: a, b. Check: Can't be checked", "Recommended:"},
		{"- [Owner] [Required] [decision] Pick the plan. Options: a, b. Recommended: a. Check: Can't be checked", "Decide:"},
	} {
		if got := strict(nil, tc.line); !strings.Contains(got, tc.missing) {
			t.Errorf("R7: want a refusal naming %s, got %q", tc.missing, got)
		}
	}
}

func TestStrictTiming(t *testing.T) { // R8, R9
	ok := []string{
		"- [Admin] [Required] [host] Not before 2027-01-03: Apply the file so it works. Check: It shows.",
		"- [Admin] [Required] [app] After the first nightly run: Press the button so the job starts. Check: Can't be checked",
	}
	if got := strict(nil, ok...); got != "" {
		t.Errorf("R8: should pass, got %q", got)
	}
	for name, line := range map[string]string{
		"bad date": "- [Admin] [Required] [host] Not before 2027-02-30: Apply the file so it works. Check: It shows.",
		"both":     "- [Admin] [Required] [host] Not before 2027-01-03: After the run: Apply the file so it works. Check: It shows.",
	} {
		if got := strict(nil, line); got == "" {
			t.Errorf("R8 %s: should be refused", name)
		}
	}
	got := RenderSection([]string{ok[0], ok[1]})
	for _, l := range ok {
		if !strings.Contains(got, l) {
			t.Errorf("R8: the rendered section should keep %q:\n%s", l, got)
		}
	}
}

func TestStrictFollowUps(t *testing.T) { // R10, R11
	two := []string{
		"- [Admin] [Required] [host] Apply the file so it works. Check: It shows.",
		"- [Admin] [Optional] [app] Press the button so the job starts. Check: Can't be checked",
	}
	fu := "Follow-up [api]: Add a badge to the export page."
	if got := strict(nil, append(two, fu)...); got != "" {
		t.Fatalf("R10: should pass, got %q", got)
	}
	sec := RenderSection(append(append([]string{}, two...), fu))
	if strings.Contains(sec, "Follow-up") || !strings.Contains(sec, two[0]) || !strings.Contains(sec, two[1]) {
		t.Errorf("R11: section should hold the two steps only:\n%s", sec)
	}
	if got := strict(nil, fu); got != "" {
		t.Errorf("R11: only a follow-up is valid, got %q", got)
	}
	if sec := RenderSection([]string{fu}); !strings.HasSuffix(sec, "Nothing to do.") || strings.Contains(sec, "Follow-up") {
		t.Errorf("R11: want Nothing to do., got:\n%s", sec)
	}
	for name, line := range map[string]string{
		"unknown repo": "Follow-up [nowhere]: Add a badge.",
		"empty text":   "Follow-up [api]:   ",
		"malformed":    "Follow-up api: Add a badge.",
	} {
		if got := strict(nil, line); got == "" {
			t.Errorf("R10 %s: should be refused", name)
		}
	}
	if got := FollowUps([]string{two[0], fu}); len(got) != 1 || got[0].Repo != "api" || got[0].Text != "Add a badge to the export page." {
		t.Errorf("FollowUps: %+v", got)
	}
}

func TestStrictReportsEveryProblemAtOnce(t *testing.T) { // R14
	got := CheckAfterMerging("## web\n"+
		"- [Admin] [Required] [browser] Open the page and see that it shows. Check: It shows.\n"+
		"- [Admin] [Required] Apply the migration. Check: It shows.\n"+
		"- [Owner] [Required] [read] Look at the job result. Check: It is there.\n", []string{"web"}, nil, []string{"web"})
	j := strings.Join(got, "\n")
	for _, want := range []string{"check step", "access", "admin desk"} {
		if !strings.Contains(j, want) {
			t.Errorf("R14: want %q among the problems: %v", want, got)
		}
	}
	if len(got) < 3 {
		t.Errorf("R14: want at least 3 problems, got %v", got)
	}
	if got := CheckAfterMerging("## web\nNothing to do.\n", []string{"web"}, nil, []string{"web"}); len(got) != 0 {
		t.Errorf("R14: Nothing to do. stays valid: %v", got)
	}
}

func TestLenientReaderStillAcceptsOldAndTaggedLines(t *testing.T) { // R15
	steps, _, err := ParseSection([]string{
		"- [Owner] [Required] Apply the file by hand so it works. Check: It shows.",
		"- [Admin] [Optional] [app] Press the button so it starts. Check: Can't be checked",
	})
	if err != nil || len(steps) != 2 || steps[1].What != "[app] Press the button so it starts." || steps[1].Check != "" {
		t.Fatalf("steps=%+v err=%v", steps, err)
	}
}

// An optional "Read:" part at the end of a [decision] step: GitHub or Slack https links only (R18).
func TestStrictDecisionReadPart(t *testing.T) { // R18
	const base = "- [Owner] [Optional] [decision] Decide: the plan. Options: a, b. Recommended: a, it is simpler. "
	ok := []string{
		"", // no Read: stays valid
		"Read: https://github.com/o/r/pull/1 ",
		"Read: https://github.com/o/r/pull/1. ",
		"Read: https://team.slack.com/archives/C1/p1 ",
		"Read: https://github.com/o/r/pull/1, https://team.slack.com/archives/C1/p1 ",
		"Read: https://github.com/o/r/pull/1 https://github.com/o/r/issues/2 ",
		"Read: https://github.com/o/r/pull/1,https://github.com/o/r/issues/2. ",
		"Read: https://Team-2.Slack.com/archives/C1/p1 ",
	}
	for _, read := range ok {
		if got := strict(nil, base+read+"Check: Can't be checked"); got != "" {
			t.Errorf("R18: %q should pass, got %q", read, got)
		}
	}
	bad := map[string]string{
		"other host":     "Read: https://example.com/x ",
		"http":           "Read: http://github.com/o/r ",
		"empty":          "Read: ",
		"user info":      "Read: https://user:pw@github.com/o/r ",
		"prose":          "Read: see the PR ",
		"lookalike host": "Read: https://github.com.evil.example/o/r ",
		"one bad of two": "Read: https://github.com/o/r/pull/1 https://example.com/x ",
		"bare slack":     "Read: https://slack.com/archives/C1 ",
	}
	for name, read := range bad {
		got := strict(nil, base+read+"Check: Can't be checked")
		if got == "" || !strings.Contains(got, "Read:") {
			t.Errorf("R18 %s: want a problem naming Read:, got %q", name, got)
		}
	}
	if got := strict(nil, "- [Admin] [Required] [host] Apply the file so it works. Read: https://example.com/x Check: It shows."); got != "" {
		t.Errorf("R18: Read: on a [host] step isn't checked, got %q", got)
	}
	// Read: sits inside what, before Check:, so the line still parses the same way.
	steps, _, err := ParseSection([]string{base + "Read: https://github.com/o/r/pull/1. Check: Can't be checked"})
	if err != nil || len(steps) != 1 || !strings.HasSuffix(steps[0].What, "Read: https://github.com/o/r/pull/1.") || steps[0].Check != "" {
		t.Errorf("R18: Read: should stay in what: %+v %v", steps, err)
	}
}

func TestStrictDecisionReadReportedWithOtherProblems(t *testing.T) { // R18, R14
	got := strict(nil, "- [Owner] [Optional] [decision] Decide: the plan. Options: a, b. Read: https://example.com/x Check: Can't be checked")
	if !strings.Contains(got, "Recommended:") || !strings.Contains(got, "Read:") {
		t.Errorf("both problems should be reported at once: %q", got)
	}
}

func TestEngineerRoleAndRunningDocsMentionTheReadPart(t *testing.T) { // R20
	// Role files hold no URL at all (TestRolePromptsLiveData), so only running.md carries the example link.
	for f, example := range map[string]string{"../../roles/engineer.md": "Read: <", "../../docs/running.md": "https://github.com/example/app/pull/12"} {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(b), "Read:") || !strings.Contains(string(b), example) {
			t.Errorf("R20: %s should describe the optional Read: part with an example (%q)", f, example)
		}
	}
}
