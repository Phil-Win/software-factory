package factory

import (
	"encoding/json"
	"os"
	"path/filepath"
	"time"

	"github.com/Phil-Win/software-factory/internal/config"
)

// EngineInfo is what the engine reports about itself, read-only, in <data_dir>/state/engine.json:
// its build commit, process and a digest per config setting. No values, paths or tokens.
type EngineInfo struct {
	Commit    string            `json:"commit"`
	PID       int               `json:"pid"`
	StartedAt string            `json:"started_at"`
	Settings  map[string]string `json:"settings"`
}

// ReadEngineInfo builds the report for the config file at cfgPath.
func ReadEngineInfo(version, cfgPath string) (EngineInfo, error) {
	d, err := config.Digests(cfgPath)
	if err != nil {
		return EngineInfo{}, err
	}
	return EngineInfo{Commit: version, PID: os.Getpid(), StartedAt: time.Now().UTC().Format(time.RFC3339), Settings: d}, nil
}

// WriteEngineInfo writes the report to <dataDir>/state/engine.json, replacing it atomically.
func WriteEngineInfo(dataDir, version, cfgPath string) error {
	info, err := ReadEngineInfo(version, cfgPath)
	if err != nil {
		return err
	}
	b, err := json.MarshalIndent(info, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Join(dataDir, "state")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "engine-*.json.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(append(b, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o644); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), filepath.Join(dir, "engine.json"))
}
