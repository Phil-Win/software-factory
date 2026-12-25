package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// R16a, R17: step_owners is a new optional setting; the defaults are Owner and Admin. Made-up names only.

const stepBase = "suite: x\nowners: [U1]\nlog_channel: {id: C1}\ndata_dir: /d\nrepos_dir: /r\n%sapps:\n" +
	"- key: shop\n  name: Shop\n  enabled: true\n  channel: {id: C2}\n  issue_repo: o/api\n  repos:\n  - name: api\n    upstream: o/api\n    fork: f/api\n"

func loadSteps(t *testing.T, extra string) (*Config, error) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "s.yaml")
	os.WriteFile(p, []byte(strings.Replace(stepBase, "%s", extra, 1)), 0o644)
	return Load(p)
}

func TestStepOwnersDefaultToOwnerAndAdmin(t *testing.T) {
	c, err := loadSteps(t, "")
	if err != nil {
		t.Fatal(err)
	}
	if got := c.StepOwnerNames(); !reflect.DeepEqual(got, []string{"Owner", "Admin"}) {
		t.Fatalf("defaults: %v", got)
	}
}

func TestStepOwnersCanBeSet(t *testing.T) {
	c, err := loadSteps(t, "step_owners: [Lead, Ops team]\n")
	if err != nil {
		t.Fatal(err)
	}
	if got := c.StepOwnerNames(); !reflect.DeepEqual(got, []string{"Lead", "Ops team"}) || !reflect.DeepEqual(c.StepOwners, got) {
		t.Fatalf("names: %v", got)
	}
}

func TestStepOwnersAreValidated(t *testing.T) {
	for name, line := range map[string]string{
		"empty name":      "step_owners: [Lead, \"  \"]\n",
		"duplicate":       "step_owners: [Lead, lead]\n",
		"bracket":         "step_owners: [\"Le[ad\"]\n",
		"closing bracket": "step_owners: [\"Lead]\"]\n",
		"newline":         "step_owners: [\"Lead\\nOps\"]\n",
	} {
		t.Run(name, func(t *testing.T) {
			_, err := loadSteps(t, line)
			if err == nil || !strings.Contains(err.Error(), "step_owners") {
				t.Fatalf("want a step_owners error, got %v", err)
			}
		})
	}
}

func TestExampleDocumentsStepOwners(t *testing.T) {
	b, err := os.ReadFile("../../suites/example.yaml")
	if err != nil || !strings.Contains(string(b), "step_owners") {
		t.Fatalf("suites/example.yaml should document step_owners (%v)", err)
	}
}
