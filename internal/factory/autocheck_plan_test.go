package factory

// Acceptance tests for change 2026-12-26 (let the factory do the checks it can): R1, R2, R3 at the planning step.
// Assumed (the spec's): planStepsFor(stored string, ac *autoCtx) stepPlan; stepPlan.auto holds accepted factory steps;
// autoCtx{enabled bool, repos []config.Repo} (the changed repos). The flow tests for R7-R20 extend flow_test.go in the build.

import (
	"encoding/json"
	"testing"

	"github.com/Phil-Win/software-factory/internal/config"
)

func factoryStepsJSON(t *testing.T, steps ...map[string]any) string {
	t.Helper()
	b, err := json.Marshal(steps)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func fstep(do, path string) map[string]any {
	return map[string]any{"owner": "factory", "do": do, "expect": "It answers 200 and shows Items",
		"probe": map[string]any{"kind": "page", "repo": "web", "path": path, "status": 200, "text": "Items"}}
}

func autoOn() *autoCtx {
	return &autoCtx{enabled: true, repos: []config.Repo{{Name: "web", LiveURL: "https://web.example"}}}
}

// R1/R2: an accepted factory step is automatic and not an owner step.
func TestFactoryStepIsAutomaticNotOwner(t *testing.T) {
	p := planStepsFor(factoryStepsJSON(t, fstep("Open the items page", "/items")), autoOn())
	if len(p.auto) != 1 || len(p.owner) != 0 {
		t.Errorf("R1: auto=%d owner=%d", len(p.auto), len(p.owner))
	}
}

// R2: a path off the live address or a changing verb is not run automatically.
func TestFactoryStepRejectedIsNotAutomatic(t *testing.T) {
	for _, path := range []string{"/../admin", "//evil.example/x", "/orders/delete"} {
		p := planStepsFor(factoryStepsJSON(t, fstep("Open a page", path)), autoOn())
		if len(p.auto) != 0 {
			t.Errorf("R2: %q was accepted for automatic checking", path)
		}
	}
	p := planStepsFor(factoryStepsJSON(t, fstep("Delete the first item", "/items")), autoOn())
	if len(p.auto) != 0 {
		t.Error("R2: a changing step was accepted")
	}
}

// R3: with the feature off (nil context, or enabled false) a factory step is handled as an owner step, as before.
func TestFactoryStepWithFeatureOffGoesToOwner(t *testing.T) {
	for name, ac := range map[string]*autoCtx{"nil": nil, "disabled": {enabled: false, repos: autoOn().repos}} {
		p := planStepsFor(factoryStepsJSON(t, fstep("Open the items page", "/items")), ac)
		if len(p.auto) != 0 || len(p.owner) != 1 {
			t.Errorf("R3 %s: auto=%d owner=%d", name, len(p.auto), len(p.owner))
		}
	}
	// planSteps keeps today's meaning.
	a := planSteps(factoryStepsJSON(t, fstep("Open the items page", "/items")))
	b := planStepsFor(factoryStepsJSON(t, fstep("Open the items page", "/items")), nil)
	if len(a.owner) != len(b.owner) || len(a.auto) != 0 {
		t.Errorf("R3: planSteps differs from planStepsFor(nil)")
	}
}
