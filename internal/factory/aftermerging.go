package factory

import (
	"fmt"
	"regexp"
	"strings"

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
)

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

// CheckAfterMerging returns one message per problem with after-merging.md for the changed repos.
// owners empty means the defaults.
func CheckAfterMerging(text string, repos []string, owners []string) []string {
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
	allowed := map[string]bool{}
	for _, o := range owners {
		allowed[o] = true
	}
	var probs []string
	for _, repo := range repos {
		part, ok := parts[repo]
		if !ok {
			probs = append(probs, fmt.Sprintf("no \"## %s\" part for the changed repo %s", repo, repo))
			continue
		}
		steps, _, err := ParseSection(part)
		if err != nil {
			probs = append(probs, fmt.Sprintf("part %s: %v", repo, err))
			continue
		}
		for _, s := range steps {
			if !allowed[s.Who] {
				probs = append(probs, fmt.Sprintf("part %s: [%s] isn't an accepted name; use one of: %s", repo, s.Who, strings.Join(owners, ", ")))
			}
		}
	}
	return probs
}

// RenderSection is a repo's part as the PR's "## After merging" section.
func RenderSection(part []string) string {
	var lines []string
	for _, l := range part {
		if t := strings.TrimRight(l, " \t\r"); strings.TrimSpace(t) != "" {
			lines = append(lines, t)
		}
	}
	return "## After merging\n\n" + strings.Join(lines, "\n")
}
