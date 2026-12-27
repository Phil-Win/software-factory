package factory

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/Phil-Win/software-factory/internal/claude"
	"github.com/Phil-Win/software-factory/internal/slackbot"
)

// R16, R17 end to end: the fake runner writes (or doesn't write) the change's after-merging.md; gh is a fake that keeps what
// each `pr create` / `pr edit` was given on stdin. Nothing real is called.
//
// NOTE for the engineer: the older flow tests' fake runners don't write after-merging.md; they need the same small addition
// (see writeAfterMerging) or they will be blocked by the new check.

var changesDirRe = regexp.MustCompile(`docs/changes/[^/\s]+`)

const validPart = "# After merging\n\n## app1\n- [Admin] [Required] [host] Apply the new file so the feature works. Check: The page shows it.\n" +
	"- [Admin] [Optional] [app] Add the version address so deploys can be checked. Check: Can't be checked\n"

// writeAfterMerging puts text at <repo>/<changes dir>/after-merging.md, the changes dir being the one the prompt names.
func writeAfterMerging(o claude.Opts, text string) {
	rel := changesDirRe.FindString(o.Prompt)
	if rel == "" {
		return
	}
	dir := filepath.Join(o.Dir, "app1", rel)
	os.MkdirAll(dir, 0o755)
	os.WriteFile(filepath.Join(dir, "after-merging.md"), []byte(text), 0o644)
}

// capturing swaps the flow's fake gh for one that saves stdin of `pr create` and `pr edit`.
func capturing(e *flowEnv) (bodyOf func(verb string) string) {
	bin := filepath.Dir(e.ghLog)
	b, _ := os.ReadFile(filepath.Join(bin, "gh"))
	s := strings.Replace(string(b), "cat > /dev/null 2>&1 &", `cat > `+bin+`/stdin-"$1-$2" 2>/dev/null`, 1)
	s = strings.Replace(s, `"pr create") echo`, `"pr edit") echo ok ;;`+"\n"+`  "pr create") echo`, 1)
	os.WriteFile(filepath.Join(bin, "gh"), []byte(s), 0o755)
	return func(verb string) string {
		out, _ := os.ReadFile(filepath.Join(bin, "stdin-pr-"+verb))
		return string(out)
	}
}

func amFlow(t *testing.T, onBuild func(o claude.Opts, built bool)) (*flowEnv, func(string) string) {
	e := newFlow(t, nil, func(o claude.Opts) (*claude.Result, error) {
		switch o.Schema {
		case schemaBA:
			return result(RoleBA, baOut{Status: "ready", Message: "- export", Title: "Export", Requirements: "# Export\n\nR1. feature file.", Kind: "feature", EstimateHours: 2}), nil
		case schemaTester:
			return result(RoleTester, testerOut{Status: "ready", Summary: "1 test", Commands: []TestCommand{{Repo: "app1", Command: "test -f feature.txt"}}}), nil
		case schemaEngineer:
			built := strings.Contains(o.Prompt, "Now build it")
			if built {
				os.WriteFile(filepath.Join(o.Dir, "app1", "feature.txt"), []byte("done\n"), 0o644)
			}
			onBuild(o, built)
			return result(RoleEngineer, engOut{Status: "ready", Summary: "ok"}), nil
		case schemaBACheck:
			return result(RoleBA, baCheckOut{Status: "pass", Notes: "R1 met", EstimateHours: 3}), nil
		}
		return nil, os.ErrInvalid
	})
	return e, capturing(e)
}

func approve(e *flowEnv) {
	e.start()
	e.c.NewRequest("C1", "U1", "100.1", "Add an export")
	e.waitPost("gate", inThread("100.1", "Requirements ready"))
	e.c.Action(actApprove, "o/app1#7", "U1", "C1", "100.1")
}

func TestPRBodyCarriesTheMarkerThreadAndSection(t *testing.T) {
	e, body := amFlow(t, func(o claude.Opts, built bool) {
		if built {
			writeAfterMerging(o, validPart)
		}
	})
	approve(e)
	e.waitPost("pr", inThread("100.1", "PR ready"))
	b := body("create")
	for _, want := range []string{AfterMergingMarker, "Thread: https://slack/x", "## After merging",
		"- [Admin] [Required] [host] Apply the new file so the feature works. Check: The page shows it.",
		"- [Admin] [Optional] [app] Add the version address so deploys can be checked. Check: Can't be checked", "Generated with [Claude Code]"} {
		if !strings.Contains(b, want) {
			t.Errorf("PR body lacks %q:\n%s", want, b)
		}
	}
	if strings.Index(b, AfterMergingMarker) > strings.Index(b, "## After merging") || strings.Index(b, "Thread:") > strings.Index(b, AfterMergingMarker) {
		t.Errorf("order should be Thread, marker, section:\n%s", b)
	}
	if strings.Contains(b, "Nothing to do.") {
		t.Errorf("the repo's part only:\n%s", b)
	}
}

func TestNothingToDoSectionIsRendered(t *testing.T) {
	e, body := amFlow(t, func(o claude.Opts, built bool) {
		if built {
			writeAfterMerging(o, "## app1\nNothing to do.\n")
		}
	})
	approve(e)
	e.waitPost("pr", inThread("100.1", "PR ready"))
	if b := body("create"); !strings.Contains(b, "## After merging\n\nNothing to do.") || !strings.Contains(b, AfterMergingMarker) {
		t.Errorf("body:\n%s", b)
	}
}

func TestRevisingRewritesTheSectionWithPrEdit(t *testing.T) {
	var revised bool
	e, body := amFlow(t, func(o claude.Opts, built bool) {
		switch {
		case built:
			writeAfterMerging(o, validPart)
		case strings.Contains(o.Prompt, "Phil's feedback"):
			revised = true
			writeAfterMerging(o, "## app1\n- [Admin] [Required] [host] Install the new settings file so it takes effect. Check: The status page shows version 3.\n")
		}
	})
	approve(e)
	e.waitPost("pr", inThread("100.1", "PR ready"))
	os.WriteFile(filepath.Join(filepath.Dir(e.ghLog), "pr-state"), []byte("OPEN\n"), 0o644)
	e.c.Reply("C1", "100.1", "U1", "100.9", "Also add the settings step")
	e.waitPost("updated", inThread("100.1", "PR updated"))
	logged, _ := os.ReadFile(e.ghLog)
	if !revised || !strings.Contains(string(logged), "pr edit") || !strings.Contains(string(logged), "--body-file -") {
		t.Fatalf("revised=%v, gh log:\n%s", revised, logged)
	}
	b := body("edit")
	if !strings.Contains(b, "Install the new settings file so it takes effect.") || strings.Contains(b, "Apply the new file so") || !strings.Contains(b, AfterMergingMarker) {
		t.Errorf("edited body:\n%s", b)
	}
	if strings.Count(string(logged), "pr create") != 1 {
		t.Errorf("the PR should be created once:\n%s", logged)
	}
}

func TestAMissingFileFailsTheRoundAndTheEngineerIsAsked(t *testing.T) {
	e, body := amFlow(t, func(o claude.Opts, built bool) {
		if !built && strings.Contains(o.Prompt, "after-merging") {
			writeAfterMerging(o, validPart) // the fix round writes it
		}
	})
	approve(e)
	e.waitPost("fixing", inThread("100.1", "[after-merging]"))
	e.waitPost("pr", inThread("100.1", "PR ready"))
	fix := e.waitCall("fix prompt", func(c runCall) bool {
		return strings.Contains(c.prompt, "These failed; fix them") && strings.Contains(c.prompt, "[after-merging]")
	})
	if !strings.Contains(fix.prompt, "after-merging.md") {
		t.Errorf("the fix prompt should name the file:\n%s", fix.prompt)
	}
	if !strings.Contains(body("create"), AfterMergingMarker) {
		t.Error("the PR opened after the fix should carry the section")
	}
}

func TestAMalformedFileNeverReachesGitHubAndBlocksAfterTheFixRounds(t *testing.T) {
	e, _ := amFlow(t, func(o claude.Opts, built bool) {
		writeAfterMerging(o, "## app1\n- [Owner] Do it without the flag. Check: nothing\n")
	})
	approve(e)
	e.waitPost("blocked", func(m slackbot.Message) bool {
		return strings.Contains(m.Text, "Blocked") && strings.Contains(m.Text, "[after-merging]")
	})
	logged, _ := os.ReadFile(e.ghLog)
	if strings.Contains(string(logged), "pr create") || strings.Contains(string(logged), "pr edit") {
		t.Fatalf("no PR may be created or edited:\n%s", logged)
	}
	if st := e.stage("100.1"); st != "blocked" {
		t.Fatalf("stage %s", st)
	}
}

func TestAnUnknownOwnerNameIsRefusedWithTheAcceptedNames(t *testing.T) {
	e, _ := amFlow(t, func(o claude.Opts, built bool) {
		writeAfterMerging(o, "## app1\n- [Phil] [Required] [host] Do the thing so it works. Check: Look.\n")
	})
	e.cfg.StepOwners = []string{"Lead", "Ops"}
	approve(e)
	p := e.waitPost("blocked", func(m slackbot.Message) bool { return strings.Contains(m.Text, "Blocked") })
	if !strings.Contains(p.Text, "Lead") || !strings.Contains(p.Text, "Ops") {
		t.Errorf("the accepted names should be listed:\n%s", p.Text)
	}
}

func TestEngineerRoleDocumentsAfterMerging(t *testing.T) {
	b, err := os.ReadFile("../../roles/engineer.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"After merging", "after-merging.md", "Nothing to do.", "Check:", "Required", "Optional",
		"[read]", "[browser]", "[app]", "[host]", "[secret]", "[decision]", "Decide:", "Options:", "Recommended:", "Not before", "Follow-up [", "check steps"} {
		if !strings.Contains(string(b), want) {
			t.Errorf("roles/engineer.md lacks %q", want)
		}
	}
}

// R16: the analyst's role says confirm-only work goes in the check steps and not under After merging.
func TestAnalystRoleKeepsConfirmOnlyWorkInCheckSteps(t *testing.T) {
	b, err := os.ReadFile("../../roles/business-analyst.md")
	if err != nil {
		t.Fatal(err)
	}
	txt := string(b)
	for _, want := range []string{"After merging", "check steps", "confirm"} {
		if !strings.Contains(txt, want) {
			t.Errorf("roles/business-analyst.md lacks %q", want)
		}
	}
}

// R17: the engineer role's sample for a page-only change shows Nothing to do.
func TestEngineerRolePageOnlyChangeIsNothingToDo(t *testing.T) {
	b, err := os.ReadFile("../../roles/engineer.md")
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`(?is)page.{0,400}Nothing to do\.|Nothing to do\..{0,400}page`).Match(b) {
		t.Error("R17: roles/engineer.md should tie a page-only change to Nothing to do.")
	}
}

// R14: a confirm-only step, a step with no access and a [read] step naming the owner reach the engineer in one fix prompt.
func TestEveryProblemReachesTheEngineerInOneFixPrompt(t *testing.T) {
	bad := "## app1\n" +
		"- [Admin] [Required] [browser] Open the page and see that the column shows. Check: It shows.\n" +
		"- [Admin] [Required] Apply the migration. Check: The page shows it.\n" +
		"- [Owner] [Required] [read] Look at the job result so it is known. Check: It is there.\n"
	e, _ := amFlow(t, func(o claude.Opts, built bool) {
		if !built && strings.Contains(o.Prompt, "These failed; fix them") {
			writeAfterMerging(o, validPart)
			return
		}
		writeAfterMerging(o, bad)
	})
	approve(e)
	fix := e.waitCall("fix prompt", func(c runCall) bool {
		return strings.Contains(c.prompt, "These failed; fix them") && strings.Contains(c.prompt, "[after-merging]")
	})
	for _, want := range []string{"check step", "[read]", "[browser]", "[decision]", "admin desk"} {
		if !strings.Contains(fix.prompt, want) {
			t.Errorf("R14: the fix prompt lacks %q:\n%s", want, fix.prompt)
		}
	}
}

// R11: a follow-up line never reaches the PR body; a part with only a follow-up renders Nothing to do.
func TestFollowUpLinesAreNotInThePRBody(t *testing.T) {
	e, body := amFlow(t, func(o claude.Opts, built bool) {
		if built {
			writeAfterMerging(o, "## app1\n- [Admin] [Required] [host] Apply the new file so the feature works. Check: The page shows it.\nFollow-up [app1]: Add a status badge to the export page.\n")
		}
	})
	approve(e)
	e.waitPost("pr", inThread("100.1", "PR ready"))
	b := body("create")
	if strings.Contains(b, "Follow-up") || !strings.Contains(b, "Apply the new file so the feature works.") {
		t.Errorf("R11: body:\n%s", b)
	}
}

// R12: when the PR carrying a follow-up merges, a new request is opened in the app's channel and waits for approval;
// seeing the merge again opens nothing more.
func TestFollowUpIsOpenedOnceAfterTheMerge(t *testing.T) {
	e, _ := amFlow(t, func(o claude.Opts, built bool) {
		if built {
			writeAfterMerging(o, "## app1\nFollow-up [app1]: Add a status badge to the export page.\n")
		}
	})
	approve(e)
	e.waitPost("pr", inThread("100.1", "PR ready"))
	e.c.enqueue(job{kind: "poll"})
	e.waitPost("merged", inThread("100.1", ":rocket: Merged."))
	e.waitPost("follow-up announced", inThread("100.1", "follow-up request"))
	deadline := time.Now().Add(5 * time.Second)
	for len(e.topLevel()) < 1 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	top := e.topLevel()
	if len(top) != 1 || !strings.Contains(top[0].Text, "Add a status badge to the export page.") {
		t.Fatalf("R12: want one new top-level message:\n%s", e.dump())
	}
	ts := e.topTS(0)
	e.waitPost("requirements gate", inThread(ts, "Requirements ready"))
	if st := e.stage(ts); st != "approval" && st != "requirements" {
		t.Errorf("R12: the new request must wait for approval, stage %s", st)
	}
	logged, _ := os.ReadFile(e.ghLog)
	if strings.Count(string(logged), "pr create") != 1 {
		t.Errorf("R12: nothing may be built for the follow-up:\n%s", logged)
	}
	// The merge seen again opens nothing more.
	if r := e.c.lookup("C1", "100.1"); r != nil {
		e.c.closeMerged(e.ctx, r, time.Time{}, "")
		settle()
	}
	if n := len(e.topLevel()); n != 1 {
		t.Errorf("R12: %d follow-up messages after a second merge event, want 1", n)
	}
}
