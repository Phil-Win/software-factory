package factory

import (
	"crypto/sha256"
	"encoding/hex"
	"testing"

	"github.com/Phil-Win/software-factory/internal/config"
)

// Existing behaviour the rewrite-checks change refactors (spec: "Risks", testing item 13): the final
// check's prompt and schema must stay byte-for-byte the same when their shared parts move out. These
// hashes were taken before the change, and taken again when check steps got their optional waits field
// (Ready / Not ready tags).
func TestRewriteRefactorPinsFinalCheck(t *testing.T) {
	app := &config.App{Key: "t", Name: "Test", RolePrefix: "T", Enabled: true, IssueRepo: "o/app1",
		Repos: []config.Repo{{Name: "app1", Upstream: "o/app1", LiveURL: "https://app.example.com"}}}
	c := &Coordinator{cfg: &config.Config{Owners: []string{"U1"}, Apps: []config.App{*app}}}
	r := &Request{App: &c.cfg.Apps[0], Issue: 7, Title: "Add widgets"}
	h := func(s string) string { x := sha256.Sum256([]byte(s)); return hex.EncodeToString(x[:]) }
	if got, want := h(schemaBACheck), "f1bbadec59390d162cb3d25b848a32fc85f8dd121b3effb7b1e437ebfdc3d005"; got != want {
		t.Errorf("schemaBACheck changed: %s", got)
	}
	if got, want := h(c.finalCheckPrompt(r)), "828dcce3dd53dc3e9412fb9247fa173bdb39e596c4f98764aaccdf9ec0482f00"; got != want {
		t.Errorf("finalCheckPrompt changed: %s", got)
	}
}
