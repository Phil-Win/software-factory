package claude

// Acceptance tests for change 2026-12-26: the judge run gets its image inline (stream-json), no tools.

import (
	"strings"
	"testing"
)

func TestArgsWithImagesUseStreamJSON(t *testing.T) {
	a := strings.Join(Args(Opts{Prompt: "p", Images: [][]byte{{1, 2, 3}}, NoBuiltinTools: true}), " ")
	for _, want := range []string{"--input-format stream-json", "--output-format stream-json", "--verbose"} {
		if !strings.Contains(a, want) {
			t.Errorf("R12: args lack %q: %s", want, a)
		}
	}
	if strings.Contains(a, "--output-format json") {
		t.Errorf("R12: plain json output kept with images: %s", a)
	}
}

func TestArgsWithoutImagesUnchanged(t *testing.T) {
	a := strings.Join(Args(Opts{Prompt: "p", Model: "m", Mode: "dontAsk"}), " ")
	if !strings.HasPrefix(a, "-p --output-format json") || strings.Contains(a, "stream-json") || strings.Contains(a, "--verbose") {
		t.Errorf("existing runs changed: %s", a)
	}
}
