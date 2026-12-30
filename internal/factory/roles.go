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
"status":{"type":"string","enum":["questions","ready","split"]},
"message":{"type":"string","description":"For questions: the questions for Phil. For ready: a short summary of the requirements for Slack. For split: one or two sentences on why these are separate requests."},
"title":{"type":"string","description":"A short title for the request (under 70 characters)."},
"requirements_markdown":{"type":"string","description":"When ready: the full requirements document in Markdown. Empty for questions."},
"kind":{"type":"string","enum":["feature","fix","rework","chore"],"description":"feature: new behaviour. fix: a defect in older behaviour. rework: redoing or repairing something delivered in the last 30 days. chore: upkeep with no behaviour change."},
"rework_of":{"type":"string","description":"For rework: the issue(s) or PR(s) being redone, as owner/repo#123. Otherwise empty."},
"estimate_hours":{"type":"number","description":"When ready: hours a competent engineer who knows this codebase would need to deliver these requirements by hand. 0 for questions."},
"estimate_reasoning":{"type":"string","description":"When ready: the pieces and roughly how long each takes. Empty for questions."},
"summary":{"type":"string","description":"When ready: one or two plain sentences on what changes for the person who asked. No requirement numbers, file names or jargon. Empty otherwise."},
"features":{"type":"array","description":"For split: two or more separate requests, each opened in its own thread once Phil approves. Empty otherwise.","items":{"type":"object","properties":{
  "title":{"type":"string","description":"A short title for this feature (under 70 characters)."},
  "request":{"type":"string","description":"The request text the factory posts as a new request once Phil approves the split, written so it stands on its own: what he asked for this feature, in his terms, with any detail from the original request that applies to it."},
  "after":{"type":"array","items":{"type":"integer"},"description":"The numbers (from 1, in this list) of the earlier features that must be merged before this one is started. Empty if it can be built without them."}},
  "required":["title","request","after"]}}},
"required":["status","message","title","requirements_markdown","kind","rework_of","estimate_hours","estimate_reasoning","summary","features"]}`

	// checkStepItemSchema is one check step's schema up to its last property, left open: the final check
	// closes it as is, and the check rewrite (rewrite.go) adds the fold fields first.
	checkStepItemSchema = `{"type":"object","properties":{
  "owner":{"type":"string","enum":["owner","admin","tests"],"description":"Who does it. owner: the person who asked opens a page, looks and says if it's right, in a minute or less (at most 3 such steps). admin: host work (commands allowed). tests: an automated test already proves it."},
  "do":{"type":"string","description":"One sentence: where to go and what to click or type. For owner: no commands, code, API paths, file names or host names."},
  "expect":{"type":"string","description":"One sentence: what they should see if it works."},
  "link":{"type":"string","description":"Full address of the page, under one of the live addresses given in the prompt. Empty if there is none."},
  "test":{"type":"string","description":"For tests: the test that covers it (its name, and file if useful). Empty otherwise."},
  "changes":{"type":"string","description":"For owner: the real data, live listing or price the step changes, only when that change is the feature itself. Empty if the step only looks."},
  "undo":{"type":"string","description":"When changes is set: how to undo it. Empty otherwise."},
  ` + waitsProp

	schemaBACheck = `{"type":"object","properties":{
"status":{"type":"string","enum":["pass","fail"]},
"notes":{"type":"string","description":"For fail: each unmet requirement and what's missing. For pass: one or two sentences."},
"estimate_hours":{"type":"number","description":"Engineering hours this change would have taken a competent engineer by hand, including requirements, spec, tests and review."},
"estimate_reasoning":{"type":"string"},
"check_steps":{"type":"array","description":"For pass: the steps that check it after the merge, most important first: at most 3 for the owner (the person who asked) to look at on the live app, plus host steps for the admin and what the tests already prove. Empty for fail.","items":` + checkStepItemSchema + `},
  "required":["owner","do","expect","link","test","changes","undo","waits"]}}},
"required":["status","notes","estimate_hours","estimate_reasoning","check_steps"]}`

	// schemaRewriteChecks is the check rewrite's output (rewrite.go): the same steps, each of which may
	// be folded into a later request that checks the same page.
	schemaRewriteChecks = `{"type":"object","properties":{
"notes":{"type":"string","description":"One or two sentences on what changed in the steps and why."},
"check_steps":{"type":"array","description":"The rewritten steps, most important first: at most 3 for the owner (the person who asked) to look at on the live app, plus host steps for the admin and what the tests already prove.","items":` + checkStepItemSchema + `,
  "fold_into":{"type":"string","description":"For an owner step whose page a later request listed in the prompt replaced or changed: that request's key (owner/repo#n), so the page is checked once, there. Empty otherwise."},
  "fold_page":{"type":"string","description":"When fold_into is set: the page, in a few words. Empty otherwise."}},
  "required":["owner","do","expect","link","test","changes","undo","waits","fold_into","fold_page"]}}},
"required":["notes","check_steps"]}`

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
	Status            string         `json:"status"`
	Message           string         `json:"message"`
	Title             string         `json:"title"`
	Requirements      string         `json:"requirements_markdown"`
	Kind              string         `json:"kind"`
	ReworkOf          string         `json:"rework_of"`
	EstimateHours     float64        `json:"estimate_hours"`
	EstimateReasoning string         `json:"estimate_reasoning"`
	Summary           string         `json:"summary"`
	Features          []splitFeature `json:"features"`
	Routing           []routeEntry   `json:"routing,omitempty"` // only with base_domain set (routing.go)
}

// splitFeature is one of the separate requests the business analyst split a request into.
type splitFeature struct {
	Title   string   `json:"title"`
	Request string   `json:"request"`
	After   []int    `json:"after,omitempty"` // the features (from 1) that must merge before this one starts
	Refs    []string `json:"refs,omitempty"`  // other requests that must (a plan's; the analyst doesn't set it)

	Priority string `json:"priority,omitempty"` // a plan part's own level (the analyst doesn't set it)
}

type baCheckOut struct {
	Status        string       `json:"status"`
	Notes         string       `json:"notes"`
	EstimateHours float64      `json:"estimate_hours"`
	Reasoning     string       `json:"estimate_reasoning"`
	Steps         []checkStep  `json:"check_steps"`
	Routing       []routeEntry `json:"routing,omitempty"` // only when a routing block is saved (routing.go)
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

// waitsProp is a check step's optional waits-for tag (stepwaits.go): the last property of checkStepItemSchema.
const waitsProp = `"waits":{"type":"string","description":"Usually empty. When the step can only be done later: Not before YYYY-MM-DD, After step N (an earlier step in this list), migration, deploy, scheduled job, event, or After <a real event, in a few words>."}`

// probeSchema is a factory step's probe (autocheck.Probe): every field required, empty when not used.
const probeSchema = `"probe":{"type":"object","description":"For factory: what the factory checks itself. For any other owner: every field empty, 0 or false.","properties":{
    "kind":{"type":"string","description":"page: a page or API path answers with a status, optionally showing text. value: a JSON field (or a figure on a page next to a label) equals, is within a range, or exists. screenshot: the page looks as expect says, judged from a screenshot. Empty for other owners."},
    "repo":{"type":"string","description":"The repo folder whose live address the path is under; one this request changes."},
    "path":{"type":"string","description":"The path (and optional query) under that live address, starting with /. Read-only: never a path that changes anything."},
    "status":{"type":"integer","description":"page: the expected status (0 means 200)."},
    "text":{"type":"string","description":"page: text the answer must contain (optional). value with no field: the label next to the figure."},
    "field":{"type":"string","description":"value: the JSON field, dots and [n] (items[0].price). Empty for a figure on a page."},
    "equals":{"type":"string","description":"value: the expected value. Empty when min/max or exists is used."},
    "min":{"type":"string","description":"value: the lowest allowed (inclusive), or empty."},
    "max":{"type":"string","description":"value: the highest allowed (inclusive), or empty."},
    "exists":{"type":"boolean","description":"value: true to check only that the field is there and not null."},
    "signin":{"type":"boolean","description":"true when the path is behind sign-in (the factory uses its view-only account)."}},
    "required":["kind","repo","path","status","text","field","equals","min","max","exists","signin"]}`

// withAutoSteps is a check schema that also offers the factory owner and its probe (only when the suite
// turns auto_checks on; otherwise the schemas are exactly as they were).
func withAutoSteps(schema string) string {
	r := strings.NewReplacer(
		`"enum":["owner","admin","tests"],"description":"Who does it.`, `"enum":["owner","admin","tests","factory"],"description":"Who does it.`,
		`tests: an automated test already proves it."`, `tests: an automated test already proves it. factory: the factory checks it itself after the merge, read-only (fill in probe)."`,
		waitsProp+`},`, waitsProp+`,`+"\n  "+probeSchema+`},`,
		`"required":["owner","do","expect","link","test","changes","undo"`, `"required":["owner","do","expect","link","test","changes","undo","probe"`)
	return r.Replace(schema)
}
