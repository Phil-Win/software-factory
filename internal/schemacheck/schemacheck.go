// Package schemacheck checks an answer against a role's JSON Schema. It knows the keywords the
// role schemas use (type, properties, required, enum, items) and ignores every other one, so it
// can validate too little but never refuses an answer for a keyword it doesn't know. A null counts
// as a field left unset, and so does an empty string where a string is expected (it passes enum).
// A required string field that is missing is taken as empty too: the engine's own answer types
// leave empty strings out (omitempty) and decode a missing one as "".
package schemacheck

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strings"
)

type node struct {
	Type       string           `json:"type"`
	Properties map[string]*node `json:"properties"`
	Required   []string         `json:"required"`
	Enum       []any            `json:"enum"`
	Items      *node            `json:"items"`
}

// Check returns the first way answer doesn't fit schema, as a plain sentence, or nil.
func Check(schema string, answer json.RawMessage) error {
	if t := bytes.TrimSpace(answer); len(t) == 0 || string(t) == "null" {
		return fmt.Errorf("no answer in the required format")
	}
	var s node
	if err := json.Unmarshal([]byte(schema), &s); err != nil {
		return fmt.Errorf("the schema isn't valid JSON: %v", err)
	}
	dec := json.NewDecoder(bytes.NewReader(answer))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return fmt.Errorf("the answer isn't valid JSON: %v", err)
	}
	return check(&s, v, "")
}

func check(s *node, v any, path string) error {
	if s == nil {
		return nil
	}
	where := func() string {
		if path == "" {
			return "the answer"
		}
		return path
	}
	if v == nil {
		// A Go nil slice or map marshals to null; a present null is taken as empty.
		return nil
	}
	if s.Type != "" && !isType(s.Type, v) {
		return fmt.Errorf("%s: %s is not of type %s", where(), short(v), s.Type)
	}
	if str, ok := v.(string); ok && str == "" {
		// An empty string is a field left unset (Go's zero value), e.g. a questions answer's kind.
		return nil
	}
	if len(s.Enum) > 0 {
		ok := false
		for _, e := range s.Enum {
			if equal(e, v) {
				ok = true
				break
			}
		}
		if !ok {
			var names []string
			for _, e := range s.Enum {
				names = append(names, fmt.Sprint(e))
			}
			return fmt.Errorf("%s: %s is not one of %s", where(), short(v), strings.Join(names, ", "))
		}
	}
	switch x := v.(type) {
	case map[string]any:
		for _, r := range s.Required {
			if _, ok := x[r]; !ok && !isString(s.Properties[r]) {
				return fmt.Errorf("%smissing required field %s", prefix(path), r)
			}
		}
		keys := make([]string, 0, len(s.Properties))
		for k := range s.Properties {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if pv, ok := x[k]; ok {
				if err := check(s.Properties[k], pv, join(path, k)); err != nil {
					return err
				}
			}
		}
	case []any:
		for i, it := range x {
			if err := check(s.Items, it, fmt.Sprintf("%s[%d]", where(), i)); err != nil {
				return err
			}
		}
	}
	return nil
}

func isType(t string, v any) bool {
	switch t {
	case "object":
		_, ok := v.(map[string]any)
		return ok
	case "array":
		_, ok := v.([]any)
		return ok
	case "string":
		_, ok := v.(string)
		return ok
	case "boolean":
		_, ok := v.(bool)
		return ok
	case "number":
		_, ok := v.(json.Number)
		return ok
	case "integer":
		n, ok := v.(json.Number)
		if !ok {
			return false
		}
		f, err := n.Float64()
		return err == nil && f == math.Trunc(f)
	case "null":
		return v == nil
	}
	return true // a type it doesn't know
}

func equal(e, v any) bool {
	if n, ok := v.(json.Number); ok {
		f, err := n.Float64()
		ef, eok := e.(float64)
		return err == nil && eok && f == ef
	}
	return e == v
}

func short(v any) string {
	b, _ := json.Marshal(v)
	if len(b) > 60 {
		return string(b[:60]) + "…"
	}
	return string(b)
}

func join(path, k string) string {
	if path == "" {
		return k
	}
	return path + "." + k
}

func prefix(path string) string {
	if path == "" {
		return ""
	}
	return path + ": "
}

func isString(s *node) bool { return s != nil && s.Type == "string" }
