package autocheck

import (
	"encoding/json"
	"fmt"
	"os"
)

// LoadAccounts reads the view-only accounts file: {"<account>": {"header": "...", "value": "..."}}. It lives
// on the host, outside every repo. A missing file means no accounts (not an error); an unreadable one is an
// error that never includes the file's content. Values are never logged, posted or stored.
func LoadAccounts(path string) (map[string]Header, error) {
	out := map[string]Header{}
	if path == "" {
		return out, nil
	}
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return out, nil
	}
	if err != nil {
		return out, fmt.Errorf("view-only accounts file: %w", err)
	}
	var raw map[string]Header
	if err := json.Unmarshal(b, &raw); err != nil {
		return out, fmt.Errorf("view-only accounts file isn't the expected JSON")
	}
	for name, h := range raw {
		if h.Header != "" && h.Value != "" {
			out[name] = h
		}
	}
	return out, nil
}
