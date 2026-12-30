package factory

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// A step's optional waits-for tag: what it waits for before it can be done. After merging steps carry it as
// their timing tag ("Not before <YYYY-MM-DD>:" or "After …:"); check steps in their waits field. Tools that
// read the steps (a dashboard, for one) tag each step ready or not from it. The canonical forms:
//
//	Not before 2027-01-05   a date (from that day on)
//	After step 2            an earlier step in the same list
//	After migration         the change's migration being applied
//	After deploy            the change being live
//	After scheduled job     a scheduled job having run
//	After event             some real event
//	After <free text>       a real event, in a few words
var (
	waitsDate = regexp.MustCompile(`(?i)^not before\s+(\S+)$`)
	waitsStep = regexp.MustCompile(`(?i)^after step\b\s*(.*)$`)
	waitsWord = regexp.MustCompile(`(?i)^after\s+(\S.*)$`)
	stepRef   = regexp.MustCompile(`(?i)^After step (\d+)$`)
)

// waitsKinds are the kind words, lower case, as they're written after "After ".
var waitsKinds = []string{"migration", "deploy", "scheduled job", "event"}

func waitsKind(s string) string {
	s = strings.ToLower(strings.Join(strings.Fields(s), " "))
	for _, k := range waitsKinds {
		if s == k {
			return k
		}
	}
	return ""
}

// parseWaits normalises a waits-for tag to its canonical form ("" for none). A bare kind word
// ("deploy") is accepted and becomes "After deploy".
func parseWaits(s string) (string, error) {
	s = strings.Join(strings.Fields(s), " ")
	if s == "" {
		return "", nil
	}
	if m := waitsDate.FindStringSubmatch(s); m != nil {
		if _, err := time.Parse("2006-01-02", m[1]); err != nil {
			return "", fmt.Errorf("\"Not before %s\" isn't a valid date: write it as YYYY-MM-DD", m[1])
		}
		return "Not before " + m[1], nil
	}
	if m := waitsStep.FindStringSubmatch(s); m != nil {
		n, err := strconv.Atoi(strings.TrimSpace(m[1]))
		if err != nil || n < 1 {
			return "", fmt.Errorf("\"%s\" needs a step number from 1", s)
		}
		return fmt.Sprintf("After step %d", n), nil
	}
	if k := waitsKind(s); k != "" {
		return "After " + k, nil
	}
	if m := waitsWord.FindStringSubmatch(s); m != nil {
		if k := waitsKind(m[1]); k != "" {
			return "After " + k, nil
		}
		return "After " + m[1], nil
	}
	return "", fmt.Errorf("%q isn't a waits-for tag: use Not before YYYY-MM-DD, After step N, migration, deploy, scheduled job, event or After <event>", s)
}

// stepRefOf is N of an "After step N" timing tag, or 0.
func stepRefOf(when string) int {
	if m := stepRef.FindStringSubmatch(strings.TrimSpace(when)); m != nil {
		n, _ := strconv.Atoi(m[1])
		return n
	}
	return 0
}
