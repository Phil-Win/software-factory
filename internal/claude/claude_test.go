package claude

import (
	"strings"
	"testing"
)

// Trimmed from a real `claude -p --output-format json --json-schema …` run.
const sample = `{"type":"result","subtype":"success","is_error":false,"num_turns":2,"duration_ms":8437,
"result":"{\"status\":\"ready\",\"message\":\"hello\"}","structured_output":{"status":"ready","message":"hello"},
"session_id":"e015caa8-eab0-45e9-ad96-d9ce03be1b49","total_cost_usd":0.0048,
"usage":{"input_tokens":2,"cache_creation_input_tokens":24048,"cache_read_input_tokens":0,"output_tokens":74},
"modelUsage":{"claude-haiku-5-5":{"inputTokens":2}},"permission_denials":[]}`

func TestParse(t *testing.T) {
	var r Result
	if err := Parse([]byte(sample), &r); err != nil {
		t.Fatal(err)
	}
	if r.SessionID == "" || r.Usage.OutputTokens != 74 || r.Usage.CacheCreationInputTokens != 24048 || r.NumTurns != 2 {
		t.Fatalf("parsed %+v", r)
	}
	if r.Models() != "claude-haiku-5-5" {
		t.Fatalf("models %q", r.Models())
	}
	var out struct{ Status, Message string }
	if err := r.Decode(&out); err != nil || out.Status != "ready" || out.Message != "hello" {
		t.Fatalf("decode %+v %v", out, err)
	}
}

func TestDecodeMissing(t *testing.T) {
	r := Result{Subtype: "error_max_turns", Result: "ran out"}
	if err := r.Decode(&struct{}{}); err == nil || !strings.Contains(err.Error(), "no structured output") {
		t.Fatalf("want error, got %v", err)
	}
}

func TestArgs(t *testing.T) {
	a := strings.Join(Args(Opts{Mode: "dontAsk", AllowedTools: []string{"Read", "Bash(git log:*)"}, Resume: "abc", Schema: "{}"}), " ")
	for _, want := range []string{"-p --output-format json", "--permission-mode dontAsk", "--allowedTools Read,Bash(git log:*)", "--resume abc", "--json-schema {}"} {
		if !strings.Contains(a, want) {
			t.Errorf("args %q missing %q", a, want)
		}
	}
}
