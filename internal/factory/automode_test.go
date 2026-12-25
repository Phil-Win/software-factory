package factory

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Phil-Win/software-factory/internal/claude"
	"github.com/Phil-Win/software-factory/internal/slackbot"
)

// A build that returns its output but exits non-zero because auto mode couldn't check a command is
// used (the coordinator runs the checks itself); any other failure with output still blocks.
func TestAutoModeUncheckedUsesOutput(t *testing.T) {
	for _, tc := range []struct {
		name, errText string
		ships         bool
	}{
		{"auto mode unchecked", "claude: exit status 1 (subtype success): Error: Auto mode could not check some actions Claude tried, so they did not run: Bash. To run them, try again or use another permission mode. [auto_mode_unchecked]", true},
		{"other failure", "claude: exit status 1 (subtype success): Error: something else", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newFlow(t, nil, func(o claude.Opts) (*claude.Result, error) {
				switch o.Schema {
				case schemaBA:
					return result(RoleBA, baOut{Status: "ready", Message: "- feature", Title: "Export",
						Requirements: "# Export\n\nR1. feature file.", Kind: "feature", EstimateHours: 2}), nil
				case schemaTester:
					return result(RoleTester, testerOut{Status: "ready", Summary: "1 test",
						Commands: []TestCommand{{Repo: "app1", Command: "test -f feature.txt"}}}), nil
				case schemaEngineer:
					if strings.Contains(o.Prompt, "Now build it") {
						writeNothingToDo(o)
						os.WriteFile(filepath.Join(o.Dir, "app1", "feature.txt"), []byte("done\n"), 0o644)
						return result(RoleEngineer, engOut{Status: "ready", Summary: "built"}), errors.New(tc.errText)
					}
					return result(RoleEngineer, engOut{Status: "ready", Summary: "spec"}), nil
				case schemaBACheck:
					return result(RoleBA, baCheckOut{Status: "pass", Notes: "R1 met", EstimateHours: 3}), nil
				}
				return nil, errors.New("unexpected")
			})
			e.start()
			e.c.NewRequest("C1", "U1", "100.1", "Add an export")
			e.waitPost("gate", inThread("100.1", "Requirements ready"))
			e.c.Action(actApprove, "o/app1#7", "U1", "C1", "100.1")
			if tc.ships {
				e.waitPost("pr", inThread("100.1", "PR ready"))
				if n := e.count(func(m slackbot.Message) bool { return strings.Contains(m.Text, "step failed") }); n != 0 {
					t.Fatalf("a step failed:\n%s", e.dump())
				}
			} else {
				e.waitPost("blocked", inThread("100.1", "The build step failed"))
			}
		})
	}
}
