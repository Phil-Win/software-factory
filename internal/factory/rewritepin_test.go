package factory

import (
	"crypto/sha256"
	"encoding/hex"
	"testing"

	"github.com/Phil-Win/software-factory/internal/config"
)

// Existing behaviour the rewrite-checks change refactors (spec: "Risks", testing item 13): the final
// check's prompt and schema must stay byte-for-byte the same when their shared parts move out. These
// hashes were taken before the change.
func TestRewriteRefactorPinsFinalCheck(t *testing.T) {
	app := &config.App{Key: "t", Name: "Test", RolePrefix: "T", Enabled: true, IssueRepo: "o/app1",
		Repos: []config.Repo{{Name: "app1", Upstream: "o/app1", LiveURL: "https://app.example.com"}}}
	c := &Coordinator{cfg: &config.Config{Owners: []string{"U1"}, Apps: []config.App{*app}}}
	r := &Request{App: &c.cfg.Apps[0], Issue: 7, Title: "Add widgets"}
	h := func(s string) string { x := sha256.Sum256([]byte(s)); return hex.EncodeToString(x[:]) }
	if got, want := h(schemaBACheck), "ce1cc543a2b0ca70098aa17983469b3369ee0f627833ccebd02eddff811ab2b9"; got != want {
		t.Errorf("schemaBACheck changed: %s", got)
	}
	if got, want := h(c.finalCheckPrompt(r)), "36ea9d8fbc17987b59e33788224b76861fb16be02177e4e5fe72604ae52f47e8"; got != want {
		t.Errorf("finalCheckPrompt changed: %s", got)
	}
}
