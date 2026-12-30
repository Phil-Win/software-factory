// Package claude runs one headless Claude Code turn (`claude -p`) and parses its JSON result,
// including the token usage the run log records.
package claude

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os/exec"
	"sort"
	"strings"
	"time"
)

type Opts struct {
	Dir          string   // working directory
	Prompt       string   // sent on stdin
	SystemPrompt string   // appended to Claude Code's system prompt
	Model        string   // "" = default
	Mode         string   // permission mode: dontAsk (read-only roles), auto (builders)
	AllowedTools []string // with dontAsk, everything else is denied
	Schema       string   // JSON Schema for structured_output
	Resume       string   // session ID to continue
	Timeout      time.Duration

	// Locked-down runs (the data desk): only the MCP servers in MCPConfig, no built-in tools
	// (no Bash, file or web access) and no skills or slash commands.
	MCPConfig      string // path to an MCP config JSON
	StrictMCP      bool   // ignore every MCP server not in MCPConfig
	NoBuiltinTools bool   // --tools ""
	NoSkills       bool   // --disable-slash-commands
	Restricted     bool   // --restricted: also ignore user/project/local settings files and plugins

	// Images (PNG) go inline with the prompt, as one stream-json user message, so a run with no tools can
	// still look at them. The output is always stream-json; Run reads its final result line and usage windows.
	Images [][]byte
}

// Window is one usage window as a run reported it.
type Window struct {
	PercentUsed float64   // 0–100 (the event's 0–1 utilization × 100)
	ResetsAt    time.Time // zero when the event gave none
}

// RateLimits are the usage windows a run's rate_limit_event(s) reported; a nil window wasn't reported.
type RateLimits struct {
	FiveHour, SevenDay *Window
}

type Usage struct {
	InputTokens              int64 `json:"input_tokens"`
	OutputTokens             int64 `json:"output_tokens"`
	CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
	CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
}

type Result struct {
	Subtype           string                     `json:"subtype"`
	IsError           bool                       `json:"is_error"`
	SessionID         string                     `json:"session_id"`
	NumTurns          int                        `json:"num_turns"`
	DurationMS        int64                      `json:"duration_ms"`
	TotalCostUSD      float64                    `json:"total_cost_usd"` // API-equivalent; Pro isn't billed per run
	Usage             Usage                      `json:"usage"`
	Result            string                     `json:"result"`
	StructuredOutput  json.RawMessage            `json:"structured_output"`
	ModelUsage        map[string]json.RawMessage `json:"modelUsage"`
	PermissionDenials []json.RawMessage          `json:"permission_denials"`
	Started           time.Time                  `json:"-"`
	Ended             time.Time                  `json:"-"`

	// StepCostUSD is this run's own cost. total_cost_usd covers the whole session, so a resumed
	// session reports earlier runs again; the run log sets this to the difference when it records the run.
	StepCostUSD float64 `json:"-"`

	// RateLimits are the usage windows the run's stream reported; nil when it printed no usable event.
	RateLimits *RateLimits `json:"-"`
}

// Models lists the models the run used, comma-separated.
func (r *Result) Models() string {
	var m []string
	for k := range r.ModelUsage {
		m = append(m, k)
	}
	sort.Strings(m)
	return strings.Join(m, ",")
}

// Decode unmarshals structured_output into v.
func (r *Result) Decode(v any) error {
	if len(r.StructuredOutput) == 0 || string(r.StructuredOutput) == "null" {
		return fmt.Errorf("run returned no structured output (subtype %s): %.300s", r.Subtype, r.Result)
	}
	return json.Unmarshal(r.StructuredOutput, v)
}

// Args builds the claude command line (exported for tests).
func Args(o Opts) []string {
	// Always stream-json, so the run's rate_limit_event can be read; the final result line is the same
	// object --output-format json prints.
	a := []string{"-p", "--output-format", "stream-json", "--verbose"}
	if len(o.Images) > 0 {
		a = []string{"-p", "--input-format", "stream-json", "--output-format", "stream-json", "--verbose"}
	}
	if o.Model != "" {
		a = append(a, "--model", o.Model)
	}
	if o.Mode != "" {
		a = append(a, "--permission-mode", o.Mode)
	}
	if len(o.AllowedTools) > 0 {
		a = append(a, "--allowedTools", strings.Join(o.AllowedTools, ","))
	}
	if o.SystemPrompt != "" {
		a = append(a, "--append-system-prompt", o.SystemPrompt)
	}
	if o.Schema != "" {
		a = append(a, "--json-schema", o.Schema)
	}
	if o.Resume != "" {
		a = append(a, "--resume", o.Resume)
	}
	if o.MCPConfig != "" {
		a = append(a, "--mcp-config", o.MCPConfig)
	}
	if o.StrictMCP {
		a = append(a, "--strict-mcp-config")
	}
	if o.NoBuiltinTools {
		a = append(a, "--tools", "")
	}
	if o.NoSkills {
		a = append(a, "--disable-slash-commands")
	}
	if o.Restricted {
		a = append(a, "--restricted")
	}
	return a
}

// Run executes one turn. A run that times out or exits non-zero still returns whatever
// result it printed, so its usage can be logged.
func Run(ctx context.Context, o Opts) (*Result, error) {
	if o.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, o.Timeout)
		defer cancel()
	}
	cmd := exec.CommandContext(ctx, "claude", Args(o)...)
	cmd.Dir = o.Dir
	stdin := o.Prompt
	if len(o.Images) > 0 {
		b, err := imageMessage(o.Prompt, o.Images)
		if err != nil {
			return &Result{}, err
		}
		stdin = string(b)
	}
	cmd.Stdin = strings.NewReader(stdin)
	var errb bytes.Buffer
	scan := &streamScanner{}
	cmd.Stdout, cmd.Stderr = scan, &errb
	r := &Result{Started: time.Now()}
	runErr := cmd.Run()
	r.Ended = time.Now()
	scan.flush()
	r.RateLimits = scan.limits // set first, so every return below carries the figures
	out := scan.result
	if out == nil {
		// No result line: parse what wasn't stream-json, so the error reads as it did before.
		out = scan.other.Bytes()
	}
	if perr := Parse(out, r); perr != nil {
		if runErr != nil {
			return r, fmt.Errorf("claude: %v: %.500s", runErr, errb.String())
		}
		return r, perr
	}
	if runErr != nil {
		return r, fmt.Errorf("claude: %v (subtype %s): %.500s", runErr, r.Subtype, errb.String())
	}
	if r.IsError {
		return r, fmt.Errorf("claude run ended with an error (subtype %s): %.500s", r.Subtype, r.Result)
	}
	return r, nil
}

// Parse fills r from claude's JSON output.
func Parse(b []byte, r *Result) error {
	b = bytes.TrimSpace(b)
	if len(b) == 0 {
		return fmt.Errorf("claude printed nothing")
	}
	started, ended := r.Started, r.Ended
	if err := json.Unmarshal(b, r); err != nil {
		return fmt.Errorf("claude output isn't JSON: %w: %.300s", err, b)
	}
	r.Started, r.Ended = started, ended
	return nil
}

// imageMessage is one stream-json user message: the images (base64 PNG), then the prompt text.
func imageMessage(prompt string, images [][]byte) ([]byte, error) {
	type source struct {
		Type      string `json:"type"`
		MediaType string `json:"media_type"`
		Data      string `json:"data"`
	}
	type block struct {
		Type   string  `json:"type"`
		Text   string  `json:"text,omitempty"`
		Source *source `json:"source,omitempty"`
	}
	var content []block
	for _, img := range images {
		content = append(content, block{Type: "image", Source: &source{Type: "base64", MediaType: "image/png", Data: base64.StdEncoding.EncodeToString(img)}})
	}
	content = append(content, block{Type: "text", Text: prompt})
	b, err := json.Marshal(map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": content}})
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

// LastResultLine returns the last line of stream-json output whose type is "result" (nil when none).
func LastResultLine(out []byte) []byte {
	lines := bytes.Split(out, []byte("\n"))
	for i := len(lines) - 1; i >= 0; i-- {
		l := bytes.TrimSpace(lines[i])
		if len(l) == 0 {
			continue
		}
		var t struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(l, &t) == nil && t.Type == "result" {
			return l
		}
	}
	return nil
}
