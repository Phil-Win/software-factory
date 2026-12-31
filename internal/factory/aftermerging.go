package factory

import (
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/Phil-Win/software-factory/internal/config"
)

// The "After merging" section every PR carries: what is left to do once it merges, who does it and
// how to tell it's done. The engineer writes after-merging.md in the change folder, one part per
// repo ("## <repo folder>"); each PR gets its repo's part. Tools that read merged PRs parse the
// same rule (they keep a copy of testdata/after-merging):
//
//	the section is the lines after "## After merging" until a line starting with "#", "---" or
//	"<!--", or the end; blank lines are ignored; the content is exactly the line "Nothing to do.",
//	or one or more step lines and nothing else:
//	- [<who>] [Required|Optional] <what to do, and why it matters>. Check: <how to tell, or "Can't be checked">
//
// A new after-merging.md is held to stricter rules (CheckAfterMerging), all inside <what> so the line
// shape above stays the same for every reader:
//
//   - [<who>] [Required|Optional] [<access>] <what, and why>. Check: <how, or "Can't be checked">
//
// <access> is exactly one of read, browser, app, host, secret, decision. [secret] and [decision] name the
// owner desk (the first step owner); the others name the admin desk (the second). A [decision] step holds
// "Decide:", "Options:" and "Recommended:", and may end with "Read: <link> [<link> …]": one or more https
// links to GitHub or Slack, separated by spaces or commas (readLinks). The text may start with one timing tag, "Not before
// <YYYY-MM-DD>:", "After step <N>:" (an earlier step in the same part), one of the kind words "After
// migration:", "After deploy:", "After scheduled job:", "After event:", or "After <event>:" (stepwaits.go).
// A step that only confirms the change works (wording such as "see
// that" or "verify" before "Check:") is a check step, not an after-merging step. Work the factory can do
// itself is a "Follow-up [<repo>]: <request>" line in a repo's part: it's never part of the PR's section,
// and it's opened as a new request once the PRs merge (followups.go).
const (
	AfterMergingMarker = "<!-- factory:after-merging v1 -->"
	AfterMergingFile   = "after-merging.md"
	maxAfterSteps      = 20
	nothingToDo        = "Nothing to do."
)

// Step is one line of an "After merging" section. Check is "" when it can't be checked.
type Step struct{ Who, Need, What, Check string }

var (
	stepLine  = regexp.MustCompile(`^- \[([^\[\]\n]+)\] \[(Required|Optional)\] (\S.*?)\s+Check:\s*(\S.*)$`)
	cantCheck = regexp.MustCompile(`(?i)^can['’]t be checked\.?$`)

	leadTags     = regexp.MustCompile(`^((?:\[[^\[\]\n]*\]\s*)*)`)
	oneTag       = regexp.MustCompile(`\[([^\[\]\n]*)\]`)
	notBeforeTag = regexp.MustCompile(`^Not before (\S+?):\s*`)
	afterTag     = regexp.MustCompile(`^After ([^:\n]+?):\s*`)
	confirmOnly  = regexp.MustCompile(`(?i)\b(?:open the page|see that|confirm(?:s|ed|ing)?|verif(?:y|ies|ied|ying)|check that|make sure(?: that)?)\b`)
	followUpLine = regexp.MustCompile(`^Follow-up \[([^\[\]\n]+)\]:(.*)$`)
	decisionPart = map[string]*regexp.Regexp{
		"Decide:":      regexp.MustCompile(`\bDecide:\s*\S`),
		"Options:":     regexp.MustCompile(`\bOptions:\s*\S`),
		"Recommended:": regexp.MustCompile(`\bRecommended:\s*\S`),
	}
	readPart  = regexp.MustCompile(`\bRead:(.*)$`)
	slackHost = regexp.MustCompile(`(?i)^[a-z0-9-]+\.slack\.com$`)
)

// accesses are the access tags a step may name, in the order messages list them.
var accesses = []string{"read", "browser", "app", "host", "secret", "decision"}

// ownerAccess are the accesses for the owner desk; every other access is the admin desk's.
var ownerAccess = map[string]bool{"secret": true, "decision": true}

// stepText is a step's <what>, split into its access tag, its timing tag ("" when none, else e.g.
// "Not before 2027-01-03" or "After the first nightly run") and the rest.
type stepText struct{ Access, When, Rest string }

// FollowUp is a "Follow-up [<repo>]: <text>" line from a repo's part.
type FollowUp struct{ Repo, Text string }

func accessList() string {
	var l []string
	for _, a := range accesses {
		l = append(l, "["+a+"]")
	}
	return strings.Join(l, " ")
}

// parseStepText splits a step's <what> and returns every problem with its tags.
func parseStepText(what string) (stepText, []string) {
	var st stepText
	var probs []string
	lead := leadTags.FindString(what)
	rest := strings.TrimSpace(what[len(lead):])
	tags := oneTag.FindAllStringSubmatch(lead, -1)
	switch {
	case len(tags) == 0:
		probs = append(probs, "has no access: add one of "+accessList())
	case len(tags) > 1:
		probs = append(probs, fmt.Sprintf("has more than one access (%s): use exactly one of %s", strings.TrimSpace(lead), accessList()))
	case !slices.Contains(accesses, tags[0][1]):
		probs = append(probs, fmt.Sprintf("[%s] isn't an access: use one of %s", tags[0][1], accessList()))
	default:
		st.Access = tags[0][1]
	}
	timing := func(s string) (when, left string, ok bool) {
		if m := notBeforeTag.FindStringSubmatch(s); m != nil {
			if _, err := time.Parse("2006-01-02", m[1]); err != nil {
				probs = append(probs, fmt.Sprintf("\"Not before %s\" isn't a valid date: write it as YYYY-MM-DD", m[1]))
			}
			return "Not before " + m[1], s[len(m[0]):], true
		}
		if m := afterTag.FindStringSubmatch(s); m != nil {
			return "After " + strings.TrimSpace(m[1]), s[len(m[0]):], true
		}
		return "", s, false
	}
	if when, left, ok := timing(rest); ok {
		st.When, rest = when, left
		if _, _, again := timing(rest); again {
			probs = append(probs, "has two timing tags: use only one \"Not before <YYYY-MM-DD>:\" or \"After <event>:\"")
		}
	}
	st.Rest = strings.TrimSpace(rest)
	return st, probs
}

// splitFollowUps takes the follow-up lines out of a part: the remaining lines, the valid follow-ups,
// and a problem per malformed or empty one.
func splitFollowUps(part []string) (lines []string, fus []FollowUp, probs []string) {
	for _, l := range part {
		t := strings.TrimSpace(l)
		if m := followUpLine.FindStringSubmatch(t); m != nil {
			fu := FollowUp{Repo: strings.TrimSpace(m[1]), Text: strings.TrimSpace(m[2])}
			if fu.Text == "" {
				probs = append(probs, fmt.Sprintf("Follow-up [%s] has no request text", fu.Repo))
				continue
			}
			fus = append(fus, fu)
			continue
		}
		if strings.HasPrefix(t, "Follow-up") {
			probs = append(probs, fmt.Sprintf("%q isn't a follow-up line: write \"Follow-up [<repo>]: <request text>\"", t))
			continue
		}
		lines = append(lines, l)
	}
	return lines, fus, probs
}

// FollowUps returns a part's valid follow-up lines.
func FollowUps(part []string) []FollowUp {
	_, fus, _ := splitFollowUps(part)
	return fus
}

// deskNames are the owner desk (the first step owner) and the admin desk (the second); a missing one
// falls back to the default.
func deskNames(owners []string) (owner, admin string) {
	owner, admin = config.DefaultStepOwners[0], config.DefaultStepOwners[1]
	if len(owners) > 0 {
		owner = owners[0]
	}
	if len(owners) > 1 {
		admin = owners[1]
	}
	return owner, admin
}

// blank reports whether a part has nothing but blank lines.
func blank(lines []string) bool {
	for _, l := range lines {
		if strings.TrimSpace(l) != "" {
			return false
		}
	}
	return true
}

// shorten is the start of a step's text, for a message.
func shorten(s string) string {
	if r := []rune(s); len(r) > 60 {
		return string(r[:60]) + "…"
	}
	return s
}

// checkSteps applies the strict rules to a part's steps.
func checkSteps(repo string, steps []Step, owners []string) []string {
	owner, admin := deskNames(owners)
	var probs []string
	for i, s := range steps {
		label := fmt.Sprintf("part %s, step %d (%q)", repo, i+1, shorten(s.What))
		add := func(p string) { probs = append(probs, label+" "+p) }
		st, ps := parseStepText(s.What)
		for _, p := range ps {
			add(p)
		}
		if n := stepRefOf(st.When); n > 0 {
			switch {
			case i == 0:
				add(fmt.Sprintf("\"After step %d\" can't be on the first step: it must name an earlier step in this part", n))
			case n > i:
				add(fmt.Sprintf("\"After step %d\" must name an earlier step in this part (1 to %d)", n, i))
			}
		}
		if confirmOnly.MatchString(st.Rest) {
			add("only confirms the change works: that's a check step. Move it to the request's check steps; " +
				"After merging holds only work that has to be done")
		}
		switch {
		case s.Who != owner && s.Who != admin:
			add(fmt.Sprintf("[%s] isn't an accepted name; use one of: %s, %s", s.Who, owner, admin))
		case st.Access == "":
		case ownerAccess[st.Access] && s.Who != owner:
			add(fmt.Sprintf("a [%s] step names %s (only %s can do it), not %s", st.Access, owner, owner, s.Who))
		case !ownerAccess[st.Access] && s.Who != admin:
			add(fmt.Sprintf("a [%s] step belongs to the admin desk: name %s, not %s", st.Access, admin, s.Who))
		}
		if st.Access == "decision" {
			var missing []string
			for _, k := range []string{"Decide:", "Options:", "Recommended:"} {
				if !decisionPart[k].MatchString(st.Rest) {
					missing = append(missing, k)
				}
			}
			if len(missing) > 0 {
				add("is a [decision] step: it needs Decide:, Options: and Recommended:; missing: " + strings.Join(missing, ", "))
			}
			if m := readPart.FindStringSubmatch(st.Rest); m != nil {
				for _, p := range readLinks(m[1]) {
					add(p)
				}
			}
		}
	}
	return probs
}

// readLinks checks the text after a [decision] step's "Read:": one or more https links to GitHub or
// Slack, separated by spaces or commas (a trailing ".", ";" or ")" is trimmed). It returns a problem
// per part that isn't such a link, or one when there's no link at all.
func readLinks(text string) []string {
	parts := strings.FieldsFunc(text, func(r rune) bool { return r == ',' || r == ' ' || r == '\t' })
	var probs []string
	n := 0
	for _, p := range parts {
		p = strings.TrimRight(p, ".;)")
		if p == "" {
			continue
		}
		n++
		u, err := url.Parse(p)
		host := ""
		if err == nil {
			host = strings.ToLower(u.Hostname())
		}
		if err != nil || !strings.EqualFold(u.Scheme, "https") || u.User != nil || u.Port() != "" ||
			(host != "github.com" && !slackHost.MatchString(host)) {
			probs = append(probs, fmt.Sprintf("Read: %q isn't a GitHub or Slack https link", shorten(p)))
		}
	}
	if n == 0 {
		probs = append(probs, "Read: has no link: list one or more GitHub or Slack https links, or leave Read: out")
	}
	return probs
}

// sectionEnd reports whether a line ends a section.
func sectionEnd(line string) bool {
	t := strings.TrimSpace(line)
	return strings.HasPrefix(t, "#") || strings.HasPrefix(t, "---") || strings.HasPrefix(t, "<!--")
}

// ParseSection parses a section's lines (without its heading).
func ParseSection(lines []string) (steps []Step, nothing bool, err error) {
	var body []string
	for _, l := range lines {
		if sectionEnd(l) {
			break
		}
		if t := strings.TrimSpace(l); t != "" {
			body = append(body, strings.TrimRight(l, " \t\r"))
		}
	}
	if len(body) == 0 {
		return nil, false, fmt.Errorf("empty: write %q or one step per line", nothingToDo)
	}
	if len(body) == 1 && strings.TrimSpace(body[0]) == nothingToDo {
		return nil, true, nil
	}
	for _, l := range body {
		m := stepLine.FindStringSubmatch(l)
		if m == nil {
			return nil, false, fmt.Errorf("%q isn't %q or a step: - [<who>] [Required|Optional] <what, and why>. Check: <how, or \"Can't be checked\">", l, nothingToDo)
		}
		s := Step{Who: strings.TrimSpace(m[1]), Need: m[2], What: strings.TrimSpace(m[3]), Check: strings.TrimSpace(m[4])}
		if cantCheck.MatchString(s.Check) {
			s.Check = ""
		}
		steps = append(steps, s)
	}
	if len(steps) > maxAfterSteps {
		return nil, false, fmt.Errorf("%d steps; at most %d", len(steps), maxAfterSteps)
	}
	return steps, false, nil
}

// ParseAfterMergingFile splits after-merging.md into its per-repo parts ("## <repo>" headings).
// A "# ..." title line is ignored.
func ParseAfterMergingFile(text string) (map[string][]string, error) {
	parts := map[string][]string{}
	cur := ""
	for _, l := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		t := strings.TrimSpace(l)
		if strings.HasPrefix(t, "## ") {
			cur = strings.TrimSpace(strings.TrimPrefix(t, "## "))
			if _, dup := parts[cur]; dup {
				return nil, fmt.Errorf("repo %q has two parts", cur)
			}
			parts[cur] = []string{}
			continue
		}
		if strings.HasPrefix(t, "# ") || t == "#" {
			continue
		}
		if cur == "" {
			if t != "" {
				return nil, fmt.Errorf("%q comes before the first \"## <repo>\" heading", t)
			}
			continue
		}
		parts[cur] = append(parts[cur], l)
	}
	if len(parts) == 0 {
		return nil, fmt.Errorf("no \"## <repo>\" parts")
	}
	return parts, nil
}

// CheckAfterMerging returns one message per problem with after-merging.md for the changed repos: the
// shared line rule plus the strict rules for a new file. owners empty means the defaults; appRepos are
// the repos a follow-up may name.
func CheckAfterMerging(text string, repos []string, owners []string, appRepos []string) []string {
	if len(owners) == 0 {
		owners = config.DefaultStepOwners
	}
	if strings.TrimSpace(text) == "" {
		return []string{fmt.Sprintf("%s is missing or empty: write one \"## <repo>\" part per changed repo (%s)", AfterMergingFile, strings.Join(repos, ", "))}
	}
	parts, err := ParseAfterMergingFile(text)
	if err != nil {
		return []string{fmt.Sprintf("%s: %v", AfterMergingFile, err)}
	}
	var probs []string
	for _, repo := range repos {
		part, ok := parts[repo]
		if !ok {
			probs = append(probs, fmt.Sprintf("no \"## %s\" part for the changed repo %s", repo, repo))
			continue
		}
		lines, fus, fps := splitFollowUps(part)
		for _, p := range fps {
			probs = append(probs, fmt.Sprintf("part %s: %s", repo, p))
		}
		for _, fu := range fus {
			if !slices.Contains(appRepos, fu.Repo) {
				probs = append(probs, fmt.Sprintf("part %s: Follow-up [%s]: %s isn't one of the suite's app repos (%s)", repo, fu.Repo, fu.Repo, strings.Join(appRepos, ", ")))
			}
		}
		if blank(lines) && (len(fus) > 0 || len(fps) > 0) {
			continue
		}
		steps, _, err := ParseSection(lines)
		if err != nil {
			probs = append(probs, fmt.Sprintf("part %s: %v", repo, err))
			continue
		}
		probs = append(probs, checkSteps(repo, steps, owners)...)
	}
	return probs
}

// RenderSection is a repo's part as the PR's "## After merging" section.
// Follow-up lines are left out; a part with nothing else is "Nothing to do.".
func RenderSection(part []string) string {
	var lines []string
	for _, l := range part {
		t := strings.TrimRight(l, " \t\r")
		if strings.TrimSpace(t) == "" || followUpLine.MatchString(strings.TrimSpace(t)) {
			continue
		}
		lines = append(lines, t)
	}
	if len(lines) == 0 {
		lines = []string{nothingToDo}
	}
	return "## After merging\n\n" + strings.Join(lines, "\n")
}

// DeskStep is an admin desk's read or browser after-merging step, which the factory checks itself
// (desksteps.go). What is the step's text without its access and timing tags; When is its timing tag.
type DeskStep struct {
	Part, Access, Who, What, Check, When string
	Idx                                  int
}

// deskAccess are the accesses the factory checks itself.
var deskAccess = map[string]bool{"read": true, "browser": true}

// DeskStepsOf returns the read and browser steps that name the admin desk in the parts of after-merging.md
// for repos, in order, and how many other steps and follow-up lines those parts have.
func DeskStepsOf(text string, repos []string, admin string) (steps []DeskStep, other int) {
	parts, err := ParseAfterMergingFile(text)
	if err != nil {
		return nil, 0
	}
	for _, repo := range repos {
		part, ok := parts[repo]
		if !ok {
			continue
		}
		lines, fus, _ := splitFollowUps(part)
		other += len(fus)
		if blank(lines) {
			continue
		}
		ss, _, err := ParseSection(lines)
		if err != nil {
			continue
		}
		for i, s := range ss {
			st, _ := parseStepText(s.What)
			if !deskAccess[st.Access] || s.Who != admin || st.Rest == "" {
				other++
				continue
			}
			steps = append(steps, DeskStep{Part: repo, Idx: i, Access: st.Access, Who: s.Who, What: st.Rest, Check: s.Check, When: st.When})
		}
	}
	return steps, other
}
