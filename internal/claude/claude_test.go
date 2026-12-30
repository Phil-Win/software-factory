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
	for _, want := range []string{"-p --output-format stream-json --verbose", "--permission-mode dontAsk", "--allowedTools Read,Bash(git log:*)", "--resume abc", "--json-schema {}"} {
		if !strings.Contains(a, want) {
			t.Errorf("args %q missing %q", a, want)
		}
	}
}

func TestArgsLockedDown(t *testing.T) {
	a := Args(Opts{Mode: "dontAsk", AllowedTools: []string{"mcp__core", "mcp__tracker"}, MCPConfig: "/opt/data-desk/mcp.json",
		StrictMCP: true, NoBuiltinTools: true, NoSkills: true, Restricted: true})
	j := strings.Join(a, "|")
	for _, want := range []string{"--mcp-config|/opt/data-desk/mcp.json", "--strict-mcp-config", "--tools|", "--disable-slash-commands", "--restricted",
		"--allowedTools|mcp__core,mcp__tracker"} {
		if !strings.Contains(j, want) {
			t.Errorf("args %q missing %q", j, want)
		}
	}
	// --tools takes an empty string as its own argument (no built-in tools), not the next flag.
	for i, x := range a {
		if x == "--tools" && (i+1 >= len(a) || a[i+1] != "") {
			t.Fatalf("--tools must be followed by \"\": %q", a)
		}
	}
}

func TestLastResultLine(t *testing.T) {
	out := []byte("{\"type\":\"system\"}\n{\"type\":\"assistant\"}\n{\"type\":\"result\",\"subtype\":\"success\",\"structured_output\":{\"a\":1}}\n\n")
	var r Result
	if err := Parse(LastResultLine(out), &r); err != nil || r.Subtype != "success" || string(r.StructuredOutput) != `{"a":1}` {
		t.Fatalf("got %+v %v", r, err)
	}
	if LastResultLine([]byte("{\"type\":\"system\"}\n")) != nil {
		t.Error("no result line should give nil")
	}
}

func TestImageMessage(t *testing.T) {
	b, err := imageMessage("look", [][]byte{{1, 2}})
	if err != nil || !strings.Contains(string(b), `"type":"image"`) || !strings.Contains(string(b), `"text":"look"`) || !strings.HasSuffix(string(b), "\n") {
		t.Fatalf("%s %v", b, err)
	}
}
