// Package claude runs one headless Claude Code turn (`claude -p`) and parses its JSON result,
// including the token usage the run log records.
package claude

import (
	"bytes"
	"context"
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
	a := []string{"-p", "--output-format", "json"}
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
	cmd.Stdin = strings.NewReader(o.Prompt)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	r := &Result{Started: time.Now()}
	runErr := cmd.Run()
	r.Ended = time.Now()
	if perr := Parse(out.Bytes(), r); perr != nil {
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
