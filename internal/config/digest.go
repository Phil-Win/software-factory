package config

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// The digest rule, shared with tools that compare an installed config with the merged one (they
// keep a copy of testdata/digest). Each top-level setting's text block is digested on its own, so
// the rule needs no YAML parser and never validates the file:
//   - read as UTF-8, CRLF to LF; drop blank lines and lines whose first non-space character is #;
//     strip trailing whitespace;
//   - a setting starts at a line matching ^([A-Za-z_][A-Za-z0-9_-]*):(\s|$) and runs to the next
//     one; lines before the first setting and "---" / "..." lines are ignored;
//   - digest = the first 16 hex characters of SHA-256 of the setting's lines joined with "\n";
//   - "rules_file.content" = the same over the rules file's bytes (CRLF to LF), when rules_file is
//     set and the file exists (relative to the config file).

var settingLine = regexp.MustCompile(`^([A-Za-z_][A-Za-z0-9_-]*):(\s|$)`)

// RulesContentKey is the digest key of the rules file's content.
const RulesContentKey = "rules_file.content"

func digest(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])[:16]
}

// SettingDigests returns one digest per top-level setting of a YAML text, by the rule above.
func SettingDigests(text string) map[string]string {
	blocks := map[string][]string{}
	var order []string
	cur := ""
	for _, line := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		line = strings.TrimRight(line, " \t\r")
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") || line == "---" || line == "..." {
			continue
		}
		if m := settingLine.FindStringSubmatch(line); m != nil {
			cur = m[1]
			if _, ok := blocks[cur]; !ok {
				order = append(order, cur)
			}
			blocks[cur] = append(blocks[cur], line)
			continue
		}
		if cur != "" {
			blocks[cur] = append(blocks[cur], line)
		}
	}
	out := map[string]string{}
	for _, k := range order {
		out[k] = digest(strings.Join(blocks[k], "\n"))
	}
	return out
}

var rulesFileLine = regexp.MustCompile(`(?m)^rules_file:[ \t]*(.*)$`)

// RulesFileOf returns the rules_file value of a YAML text, read without a parser, or "".
func RulesFileOf(text string) string {
	m := rulesFileLine.FindStringSubmatch(strings.ReplaceAll(text, "\r\n", "\n"))
	if m == nil {
		return ""
	}
	v := strings.TrimSpace(m[1])
	if v != "" && (v[0] == '"' || v[0] == '\'') {
		if end := strings.IndexByte(v[1:], v[0]); end >= 0 {
			return v[1 : end+1]
		}
	}
	if i := strings.Index(v, " #"); i >= 0 {
		v = v[:i]
	}
	return strings.TrimSpace(v)
}

// Digests returns the per-setting digests of the config file at path, plus rules_file.content.
// It doesn't load or validate the config.
func Digests(path string) (map[string]string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	out := SettingDigests(string(b))
	if rf := RulesFileOf(string(b)); rf != "" {
		if !filepath.IsAbs(rf) {
			rf = filepath.Join(filepath.Dir(path), rf)
		}
		if r, err := os.ReadFile(rf); err == nil {
			out[RulesContentKey] = digest(strings.ReplaceAll(string(r), "\r\n", "\n"))
		}
	}
	return out, nil
}
