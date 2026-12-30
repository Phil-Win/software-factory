package claude

import (
	"bytes"
	"encoding/json"
	"math"
	"strconv"
	"strings"
	"time"
)

// maxOther caps the non-stream text kept for a failure's error message.
const maxOther = 4 << 10

// streamScanner reads claude's stream-json stdout line by line as it arrives and keeps only the last
// result line, the usage windows from rate_limit_event lines and a little text that isn't stream-json
// (for today's error messages). Everything else (assistant messages, tool output) is dropped, so a long
// run's stream isn't held in memory.
type streamScanner struct {
	line   []byte
	result []byte
	limits *RateLimits
	other  bytes.Buffer
}

func (s *streamScanner) Write(p []byte) (int, error) {
	n := len(p)
	for len(p) > 0 {
		i := bytes.IndexByte(p, '\n')
		if i < 0 {
			s.line = append(s.line, p...)
			break
		}
		s.line = append(s.line, p[:i]...)
		s.take()
		p = p[i+1:]
	}
	return n, nil
}

// flush handles a last line without a trailing newline.
func (s *streamScanner) flush() { s.take() }

func (s *streamScanner) take() {
	l := bytes.TrimSpace(s.line)
	defer func() {
		if cap(s.line) > 1<<20 {
			s.line = nil // don't keep a huge tool result's buffer around
		} else {
			s.line = s.line[:0]
		}
	}()
	if len(l) == 0 {
		return
	}
	var t struct {
		Type string `json:"type"`
	}
	if l[0] == '{' && json.Unmarshal(l, &t) == nil && t.Type != "" {
		switch t.Type {
		case "result":
			s.result = append([]byte(nil), l...)
		case "rate_limit_event":
			s.merge(ParseRateLimit(l))
		}
		return
	}
	if s.other.Len()+len(l)+1 <= maxOther {
		s.other.Write(l)
		s.other.WriteByte('\n')
	}
}

// merge applies a later event: only the windows it reports replace earlier ones.
func (s *streamScanner) merge(r *RateLimits) {
	if r == nil {
		return
	}
	if s.limits == nil {
		s.limits = &RateLimits{}
	}
	if r.FiveHour != nil {
		s.limits.FiveHour = r.FiveHour
	}
	if r.SevenDay != nil {
		s.limits.SevenDay = r.SevenDay
	}
}

// ParseRateLimit reads a rate_limit_event line's rate_limit_info.unifiedWindows five_hour and seven_day.
// A window counts as reported when its utilization is a number of 0 or more (×100, rounded to 0.1, never
// clamped); resetsAt is Unix seconds (a number or a string of digits) or RFC 3339 text, else zero. nil
// when neither window is reported.
func ParseRateLimit(line []byte) *RateLimits {
	var ev struct {
		Info struct {
			Windows map[string]map[string]json.RawMessage `json:"unifiedWindows"`
		} `json:"rate_limit_info"`
	}
	if json.Unmarshal(line, &ev) != nil {
		return nil
	}
	r := &RateLimits{FiveHour: window(ev.Info.Windows["five_hour"]), SevenDay: window(ev.Info.Windows["seven_day"])}
	if r.FiveHour == nil && r.SevenDay == nil {
		return nil
	}
	return r
}

func window(m map[string]json.RawMessage) *Window {
	u, ok := number(m["utilization"])
	if !ok || u < 0 || math.IsNaN(u) || math.IsInf(u, 0) {
		return nil
	}
	return &Window{PercentUsed: math.Round(u*1000) / 10, ResetsAt: resetsAt(m["resetsAt"])}
}

// number reads a JSON number (not a string, not null).
func number(raw json.RawMessage) (float64, bool) {
	s := strings.TrimSpace(string(raw))
	if s == "" || (s[0] != '-' && (s[0] < '0' || s[0] > '9')) {
		return 0, false
	}
	f, err := strconv.ParseFloat(s, 64)
	return f, err == nil
}

func resetsAt(raw json.RawMessage) time.Time {
	if f, ok := number(raw); ok {
		if f <= 0 {
			return time.Time{}
		}
		return time.Unix(int64(f), 0).UTC()
	}
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return time.Time{}
	}
	s = strings.TrimSpace(s)
	if s != "" && strings.Trim(s, "0123456789") == "" {
		if sec, err := strconv.ParseInt(s, 10, 64); err == nil && sec > 0 {
			return time.Unix(sec, 0).UTC()
		}
		return time.Time{}
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.UTC()
	}
	return time.Time{}
}
