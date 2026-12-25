package factory

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// R19: the engine reports its build commit and a digest per setting, and nothing else.

func TestWriteEngineInfo(t *testing.T) {
	dir := t.TempDir()
	cfg := filepath.Join(dir, "s.yaml")
	os.WriteFile(cfg, []byte("suite: demo\nslack_token: xoxb-fake-secret-1234\nowners: [U0001]\n"), 0o644)
	if err := WriteEngineInfo(dir, "abc1234", cfg); err != nil {
		t.Fatal(err)
	}
	f := filepath.Join(dir, "state", "engine.json")
	st, err := os.Stat(f)
	if err != nil || st.Mode().Perm() != 0o644 {
		t.Fatalf("engine.json: %v %v", st, err)
	}
	b, _ := os.ReadFile(f)
	var got struct {
		Commit    string            `json:"commit"`
		PID       int               `json:"pid"`
		StartedAt string            `json:"started_at"`
		Settings  map[string]string `json:"settings"`
	}
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	if got.Commit != "abc1234" || got.PID != os.Getpid() || got.StartedAt == "" || len(got.Settings) != 3 || got.Settings["suite"] == "" {
		t.Fatalf("info: %+v", got)
	}
	for _, secret := range []string{"xoxb-fake-secret-1234", "demo", "U0001", dir} {
		if strings.Contains(string(b), secret) {
			t.Errorf("engine.json contains %q:\n%s", secret, b)
		}
	}
	if leftovers, _ := filepath.Glob(filepath.Join(dir, "state", "*.tmp")); len(leftovers) != 0 {
		t.Errorf("temp files left: %v", leftovers)
	}
}

func TestWriteEngineInfoReplacesTheOldFile(t *testing.T) {
	dir := t.TempDir()
	cfg := filepath.Join(dir, "s.yaml")
	os.WriteFile(cfg, []byte("suite: demo\n"), 0o644)
	WriteEngineInfo(dir, "one1111", cfg)
	if err := WriteEngineInfo(dir, "two2222", cfg); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(dir, "state", "engine.json"))
	if !strings.Contains(string(b), "two2222") || strings.Contains(string(b), "one1111") {
		t.Fatalf("not replaced: %s", b)
	}
}
