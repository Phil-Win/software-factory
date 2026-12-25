package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// R8, R18, R19: per-setting digests on the shared vectors in testdata/digest (the command center has identical copies).

const digestDir = "../../testdata/digest"

type digestWant struct {
	Settings map[string]string `json:"settings"`
	Rules    string            `json:"rules_file.content"`
}

func wantDigests(t *testing.T) digestWant {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(digestDir, "expected.json"))
	if err != nil {
		t.Fatal(err)
	}
	var w digestWant
	if err := json.Unmarshal(b, &w); err != nil {
		t.Fatal(err)
	}
	return w
}

func TestDigestsMatchTheSharedVectors(t *testing.T) {
	got, err := Digests(filepath.Join(digestDir, "sample.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	w := wantDigests(t)
	for k, v := range w.Settings {
		if got[k] != v {
			t.Errorf("%s: got %q want %q", k, got[k], v)
		}
	}
	if got["rules_file.content"] != w.Rules {
		t.Errorf("rules_file.content: got %q want %q", got["rules_file.content"], w.Rules)
	}
	if len(got) != len(w.Settings)+1 {
		t.Errorf("extra keys: %v", got)
	}
}

func writeCopy(t *testing.T, edit func(string) string) string {
	t.Helper()
	dir := t.TempDir()
	b, _ := os.ReadFile(filepath.Join(digestDir, "sample.yaml"))
	r, _ := os.ReadFile(filepath.Join(digestDir, "sample.rules.md"))
	os.WriteFile(filepath.Join(dir, "sample.rules.md"), r, 0o644)
	p := filepath.Join(dir, "s.yaml")
	os.WriteFile(p, []byte(edit(string(b))), 0o644)
	return p
}

func TestDigestIgnoresCommentOnlyAndCRLFChanges(t *testing.T) {
	w := wantDigests(t)
	for name, edit := range map[string]func(string) string{
		"new comment lines": func(s string) string { return "# one\n" + s + "\n  # two\n" },
		"crlf":              func(s string) string { return strings.ReplaceAll(s, "\n", "\r\n") },
	} {
		got, err := Digests(writeCopy(t, edit))
		if err != nil {
			t.Fatal(err)
		}
		for k, v := range w.Settings {
			if got[k] != v {
				t.Errorf("%s: %s changed: %q", name, k, got[k])
			}
		}
	}
}

func TestDigestChangesOnlyForTheChangedKey(t *testing.T) {
	w := wantDigests(t)
	got, err := Digests(writeCopy(t, func(s string) string { return strings.Replace(s, "name: Shop", "name: Store", 1) }))
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range w.Settings {
		if (k == "apps") == (got[k] == v) {
			t.Errorf("%s: got %q (original %q)", k, got[k], v)
		}
	}
}

func TestDigestIncludesTheRulesFileContent(t *testing.T) {
	p := writeCopy(t, func(s string) string { return s })
	os.WriteFile(filepath.Join(filepath.Dir(p), "sample.rules.md"), []byte("Different rules.\n"), 0o644)
	got, err := Digests(p)
	if err != nil || got["rules_file.content"] == "" || got["rules_file.content"] == wantDigests(t).Rules {
		t.Fatalf("got %v %v", got, err)
	}
}

func TestDigestsWorkWhenDataAccessFilesAreMissing(t *testing.T) {
	// The sample's data_access points at files that don't exist; Load would refuse it, Digests must not.
	if _, err := Load(filepath.Join(digestDir, "sample.yaml")); err == nil {
		t.Log("Load accepted the sample; the point still stands: Digests doesn't validate")
	}
	if _, err := Digests(filepath.Join(digestDir, "sample.yaml")); err != nil {
		t.Fatal(err)
	}
}

func TestDigestsOfAMissingFileIsAnError(t *testing.T) {
	if _, err := Digests(filepath.Join(t.TempDir(), "nope.yaml")); err == nil {
		t.Fatal("want an error")
	}
}
