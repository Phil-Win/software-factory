package schemacheck

import (
	"encoding/json"
	"strings"
	"testing"
)

const schema = `{"type":"object","properties":{
"status":{"type":"string","enum":["questions","ready","split"]},
"message":{"type":"string"},
"estimate_hours":{"type":"number"},
"count":{"type":"integer"},
"ok":{"type":"boolean"},
"features":{"type":"array","items":{"type":"object","properties":{"title":{"type":"string"},"after":{"type":"array","items":{"type":"integer"}}},"required":["title","after"]}}},
"required":["status","message","estimate_hours"]}`

// R8: the engine checks the answer itself, whatever the provider claims.
func TestCheck(t *testing.T) {
	for _, tc := range []struct {
		name, answer string
		wantErr      string // "" = accepted
	}{
		{"valid", `{"status":"ready","message":"m","estimate_hours":2.5}`, ""},
		{"valid with optional parts", `{"status":"split","message":"m","estimate_hours":0,"count":3,"ok":true,"features":[{"title":"t","after":[1,2]}]}`, ""},
		{"extra property", `{"status":"ready","message":"m","estimate_hours":1,"extra":"x"}`, ""},
		{"wrong enum", `{"status":"done","message":"m","estimate_hours":1}`, "status"},
		{"missing required", `{"status":"ready","message":"m"}`, "estimate_hours"},
		{"wrong type", `{"status":"ready","message":5,"estimate_hours":1}`, "message"},
		{"number as string", `{"status":"ready","message":"m","estimate_hours":"2"}`, "estimate_hours"},
		{"fraction as integer", `{"status":"ready","message":"m","estimate_hours":1,"count":1.5}`, "count"},
		{"bad array item", `{"status":"ready","message":"m","estimate_hours":1,"features":[{"title":"t"}]}`, "after"},
		{"array item of the wrong type", `{"status":"ready","message":"m","estimate_hours":1,"features":[{"title":"t","after":["x"]}]}`, "after"},
		{"not an array", `{"status":"ready","message":"m","estimate_hours":1,"features":{}}`, "features"},
		{"not an object", `[1]`, "object"},
		{"null answer", `null`, "no answer in the required format"},
		{"empty answer", ``, "no answer in the required format"},
		// A Go nil slice marshals to null; today's fake answers (and so every existing flow test) rely on it.
		{"null for an optional property", `{"status":"ready","message":"m","estimate_hours":1,"features":null}`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := Check(schema, json.RawMessage(tc.answer))
			switch {
			case tc.wantErr == "" && err != nil:
				t.Fatalf("rejected a good answer: %v", err)
			case tc.wantErr != "" && err == nil:
				t.Fatalf("accepted a bad answer")
			case tc.wantErr != "" && !strings.Contains(err.Error(), tc.wantErr):
				t.Fatalf("error %q doesn't mention %q", err, tc.wantErr)
			}
		})
	}
}

// The check never fails on what it doesn't know: unknown keywords are ignored, and an empty schema accepts anything.
func TestCheckIgnoresWhatItDoesNotKnow(t *testing.T) {
	for _, s := range []string{`{}`, `{"type":"object","additionalProperties":false,"properties":{"a":{"type":"string","minLength":9,"description":"x"}}}`} {
		if err := Check(s, json.RawMessage(`{"a":"x","b":1}`)); err != nil {
			t.Errorf("schema %s: %v", s, err)
		}
	}
}
