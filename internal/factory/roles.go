package factory

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const (
	RoleBA       = "business-analyst"
	RoleEngineer = "engineer"
	RoleTester   = "e2e-tester"
)

var roleDisplay = map[string]string{
	RoleBA:       "Business Analyst",
	RoleEngineer: "Software Engineer",
	RoleTester:   "E2E Tester",
}

var roleIcon = map[string]string{
	RoleBA:       ":clipboard:",
	RoleEngineer: ":hammer_and_wrench:",
	RoleTester:   ":test_tube:",
}

// The business analyst only reads; anything not listed is denied (permission mode dontAsk).
var baTools = []string{"Read", "Grep", "Glob", "Bash(git log:*)", "Bash(git show:*)", "Bash(git diff:*)",
	"Bash(git status:*)", "Bash(ls:*)"}

// LoadRoles reads roles/<role>.md for each role.
func LoadRoles(dir string) (map[string]string, error) {
	out := map[string]string{}
	for _, r := range []string{RoleBA, RoleEngineer, RoleTester} {
		b, err := os.ReadFile(filepath.Join(dir, r+".md"))
		if err != nil {
			return nil, fmt.Errorf("role %s: %w", r, err)
		}
		out[r] = strings.TrimSpace(string(b))
	}
	return out, nil
}

// Structured outputs each step must return (claude --json-schema).
const (
	schemaBA = `{"type":"object","properties":{
"status":{"type":"string","enum":["questions","ready"]},
"message":{"type":"string","description":"For questions: the questions for Phil. For ready: a short summary of the requirements for Slack."},
"title":{"type":"string","description":"A short title for the request (under 70 characters)."},
"requirements_markdown":{"type":"string","description":"When ready: the full requirements document in Markdown. Empty for questions."}},
"required":["status","message","title","requirements_markdown"]}`

	schemaBACheck = `{"type":"object","properties":{
"status":{"type":"string","enum":["pass","fail"]},
"notes":{"type":"string","description":"For fail: each unmet requirement and what's missing. For pass: one or two sentences."},
"estimate_hours":{"type":"number","description":"Engineering hours this change would have taken a competent engineer by hand, including requirements, spec, tests and review."},
"estimate_reasoning":{"type":"string"}},
"required":["status","notes","estimate_hours","estimate_reasoning"]}`

	schemaEngineer = `{"type":"object","properties":{
"status":{"type":"string","enum":["ready","blocked"]},
"summary":{"type":"string","description":"What you did, briefly. For blocked: what's blocking and what you need from Phil."}},
"required":["status","summary"]}`

	schemaTester = `{"type":"object","properties":{
"status":{"type":"string","enum":["ready","blocked"]},
"summary":{"type":"string"},
"test_commands":{"type":"array","items":{"type":"object","properties":{
  "repo":{"type":"string","description":"Repo folder name."},
  "command":{"type":"string","description":"Shell command, run from the repo root, that runs the new acceptance tests."}},
  "required":["repo","command"]}}},
"required":["status","summary","test_commands"]}`
)

type baOut struct {
	Status       string `json:"status"`
	Message      string `json:"message"`
	Title        string `json:"title"`
	Requirements string `json:"requirements_markdown"`
}

type baCheckOut struct {
	Status        string  `json:"status"`
	Notes         string  `json:"notes"`
	EstimateHours float64 `json:"estimate_hours"`
	Reasoning     string  `json:"estimate_reasoning"`
}

type engOut struct {
	Status  string `json:"status"`
	Summary string `json:"summary"`
}

type testerOut struct {
	Status   string        `json:"status"`
	Summary  string        `json:"summary"`
	Commands []TestCommand `json:"test_commands"`
}
