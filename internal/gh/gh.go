// Package gh wraps the GitHub CLI (`gh`), authenticated as the suite's machine user.
// Requests are issues; stages are labels (the machine user needs the Triage role).
package gh

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"time"
)

const LabelFactory = "factory"

// Stage labels, in order.
var Stages = []string{"requirements", "approval", "build", "pr", "blocked", "done"}

func StageLabel(stage string) string { return "factory:" + stage }

func run(ctx context.Context, stdin string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "gh", args...)
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("gh %s: %v: %s", args[0], err, strings.TrimSpace(errb.String()))
	}
	return strings.TrimSpace(out.String()), nil
}

// EnsureLabels creates the factory labels that are missing. Creating labels needs write access;
// the machine user only has Triage, so on a new repo someone with write creates them once.
func EnsureLabels(ctx context.Context, repo string) error {
	out, err := run(ctx, "", "label", "list", "--repo", repo, "--limit", "500", "--json", "name", "--jq", ".[].name")
	if err != nil {
		return err
	}
	have := map[string]bool{}
	for _, l := range strings.Split(out, "\n") {
		have[l] = true
	}
	colors := map[string]string{"requirements": "c5def5", "approval": "fbca04", "build": "1d76db",
		"pr": "0e8a16", "blocked": "d93f0b", "done": "5319e7"}
	want := [][3]string{{LabelFactory, "0052cc", "Request handled by the software factory"}}
	for _, s := range Stages {
		want = append(want, [3]string{StageLabel(s), colors[s], "Software factory stage: " + s})
	}
	for _, w := range want {
		if have[w[0]] {
			continue
		}
		if _, err := run(ctx, "", "label", "create", w[0], "--repo", repo, "--color", w[1], "--description", w[2]); err != nil {
			return fmt.Errorf("label %s is missing and couldn't be created (needs write access; create it once): %w", w[0], err)
		}
	}
	return nil
}

// CreateIssue opens an issue and returns its number and URL.
func CreateIssue(ctx context.Context, repo, title, body string, labels ...string) (int, string, error) {
	args := []string{"issue", "create", "--repo", repo, "--title", title, "--body-file", "-"}
	for _, l := range labels {
		args = append(args, "--label", l)
	}
	url, err := run(ctx, body, args...)
	if err != nil {
		return 0, "", err
	}
	n, err := strconv.Atoi(url[strings.LastIndex(url, "/")+1:])
	if err != nil {
		return 0, url, fmt.Errorf("gh issue create: unexpected output %q", url)
	}
	return n, url, nil
}

// Comment adds an issue comment and returns its URL.
func Comment(ctx context.Context, repo string, n int, body string) (string, error) {
	return run(ctx, body, "issue", "comment", strconv.Itoa(n), "--repo", repo, "--body-file", "-")
}

func SetTitle(ctx context.Context, repo string, n int, title string) error {
	_, err := run(ctx, "", "issue", "edit", strconv.Itoa(n), "--repo", repo, "--title", title)
	return err
}

// SetStage replaces the issue's factory:* stage label.
func SetStage(ctx context.Context, repo string, n int, stage string) error {
	args := []string{"issue", "edit", strconv.Itoa(n), "--repo", repo, "--add-label", StageLabel(stage)}
	for _, s := range Stages {
		if s != stage {
			args = append(args, "--remove-label", StageLabel(s))
		}
	}
	_, err := run(ctx, "", args...)
	return err
}

func Close(ctx context.Context, repo string, n int, comment string) error {
	_, err := run(ctx, "", "issue", "close", strconv.Itoa(n), "--repo", repo, "--comment", comment)
	return err
}

type Issue struct {
	Number    int       `json:"number"`
	Title     string    `json:"title"`
	Body      string    `json:"body"`
	URL       string    `json:"url"`
	State     string    `json:"state"`
	CreatedAt time.Time `json:"createdAt"`
	Labels    []struct {
		Name string `json:"name"`
	} `json:"labels"`
}

// Stage returns the issue's factory stage, or "".
func (i Issue) Stage() string {
	for _, l := range i.Labels {
		if s, ok := strings.CutPrefix(l.Name, "factory:"); ok {
			return s
		}
	}
	return ""
}

func OpenIssues(ctx context.Context, repo string) ([]Issue, error) {
	out, err := run(ctx, "", "issue", "list", "--repo", repo, "--label", LabelFactory, "--state", "open",
		"--limit", "200", "--json", "number,title,body,url,labels,state,createdAt")
	if err != nil {
		return nil, err
	}
	var is []Issue
	return is, json.Unmarshal([]byte(out), &is)
}

// OpenIssueNumbers lists the numbers of the repo's open factory issues (a light listing, no bodies).
func OpenIssueNumbers(ctx context.Context, repo string) ([]int, error) {
	out, err := run(ctx, "", "issue", "list", "--repo", repo, "--label", LabelFactory, "--state", "open",
		"--limit", "1000", "--json", "number")
	if err != nil {
		return nil, err
	}
	var is []struct {
		Number int `json:"number"`
	}
	if err := json.Unmarshal([]byte(out), &is); err != nil {
		return nil, err
	}
	ns := make([]int, 0, len(is))
	for _, i := range is {
		ns = append(ns, i.Number)
	}
	return ns, nil
}

// CreatePR opens a PR from fork:branch into upstream's base branch and returns its URL.
func CreatePR(ctx context.Context, upstream, base, forkOwner, branch, title, body string) (string, error) {
	return run(ctx, body, "pr", "create", "--repo", upstream, "--base", base,
		"--head", forkOwner+":"+branch, "--title", title, "--body-file", "-")
}

// PRState returns OPEN, CLOSED or MERGED.
func PRState(ctx context.Context, url string) (string, error) {
	st, _, err := PRInfo(ctx, url)
	return st, err
}

// PRInfo returns the PR's state (OPEN, CLOSED, MERGED) and, once merged, when.
func PRInfo(ctx context.Context, url string) (state string, mergedAt time.Time, err error) {
	out, err := run(ctx, "", "pr", "view", url, "--json", "state,mergedAt", "--jq", `.state + " " + (.mergedAt // "")`)
	if err != nil {
		return "", time.Time{}, err
	}
	f := strings.Fields(out)
	if len(f) == 0 {
		return "", time.Time{}, fmt.Errorf("gh pr view %s: empty output", url)
	}
	if len(f) > 1 {
		mergedAt, _ = time.Parse(time.RFC3339, f[1])
	}
	return f[0], mergedAt, nil
}

// GetIssue reads one issue (any state).
func GetIssue(ctx context.Context, repo string, n int) (Issue, error) {
	var is Issue
	out, err := run(ctx, "", "issue", "view", strconv.Itoa(n), "--repo", repo, "--json", "number,title,body,url,labels,state,createdAt")
	if err != nil {
		return is, err
	}
	return is, json.Unmarshal([]byte(out), &is)
}

// PRChecks returns a one-line summary of the PR's CI checks, or "" if none are reported yet.
func PRChecks(ctx context.Context, url string) string {
	out, _ := run(ctx, "", "pr", "checks", url, "--json", "bucket", "--jq", `group_by(.bucket) | map("\(.[0].bucket): \(length)") | join(", ")`)
	return out
}

// AddedFiles lists the files a PR adds (not changes), from its URL.
func AddedFiles(ctx context.Context, url string) ([]string, error) {
	repo, n, ok := ParsePRURL(url)
	if !ok {
		return nil, fmt.Errorf("not a PR URL: %s", url)
	}
	out, err := run(ctx, "", "api", "--paginate", fmt.Sprintf("repos/%s/pulls/%d/files", repo, n),
		"--jq", `.[] | select(.status == "added") | .filename`)
	if err != nil {
		return nil, err
	}
	var files []string
	for _, l := range strings.Split(out, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			files = append(files, l)
		}
	}
	return files, nil
}

// ParsePRURL splits https://github.com/<owner>/<repo>/pull/<n>.
func ParsePRURL(url string) (repo string, n int, ok bool) {
	rest, found := strings.CutPrefix(url, "https://github.com/")
	if !found {
		return "", 0, false
	}
	f := strings.Split(strings.TrimRight(rest, "/"), "/")
	if len(f) != 4 || f[2] != "pull" {
		return "", 0, false
	}
	n, err := strconv.Atoi(f[3])
	if err != nil || n <= 0 {
		return "", 0, false
	}
	return f[0] + "/" + f[1], n, true
}

// DocFile is one Markdown file read from a repo's default branch.
type DocFile struct {
	Name, Text string
}

// DirDocs reads the Markdown files directly under dir on repo's default branch, in name order.
// A missing dir is no files and no error.
func DirDocs(ctx context.Context, repo, dir string) ([]DocFile, error) {
	out, err := run(ctx, "", "api", fmt.Sprintf("repos/%s/contents/%s", repo, dir))
	if err != nil {
		if strings.Contains(err.Error(), "404") || strings.Contains(err.Error(), "Not Found") {
			return nil, nil
		}
		return nil, err
	}
	var entries []struct {
		Name, Path, Type string
	}
	if out == "" {
		return nil, nil
	}
	if err := json.Unmarshal([]byte(out), &entries); err != nil {
		return nil, nil // a file, not a dir, or something unexpected: no docs
	}
	var docs []DocFile
	for _, e := range entries {
		if e.Type != "file" || !strings.HasSuffix(strings.ToLower(e.Name), ".md") {
			continue
		}
		text, err := run(ctx, "", "api", fmt.Sprintf("repos/%s/contents/%s", repo, e.Path), "-H", "Accept: application/vnd.github.raw")
		if err != nil {
			return nil, err
		}
		docs = append(docs, DocFile{Name: e.Name, Text: text})
	}
	sort.Slice(docs, func(i, j int) bool { return docs[i].Name < docs[j].Name })
	return docs, nil
}

// EditPRBody replaces a PR's description.
func EditPRBody(ctx context.Context, url, body string) error {
	_, err := run(ctx, body, "pr", "edit", url, "--body-file", "-")
	return err
}

// IssueWithComments reads an issue's body and its comments' bodies, oldest first.
func IssueWithComments(ctx context.Context, repo string, n int) (body string, comments []string, err error) {
	out, err := run(ctx, "", "issue", "view", strconv.Itoa(n), "--repo", repo, "--json", "body,comments")
	if err != nil {
		return "", nil, err
	}
	var is struct {
		Body     string `json:"body"`
		Comments []struct {
			Body string `json:"body"`
		} `json:"comments"`
	}
	if err := json.Unmarshal([]byte(out), &is); err != nil {
		return "", nil, err
	}
	for _, c := range is.Comments {
		comments = append(comments, c.Body)
	}
	return is.Body, comments, nil
}

// PRDiff returns a PR's diff, or with nameOnly the names of the files it changes, one per line.
func PRDiff(ctx context.Context, url string, nameOnly bool) (string, error) {
	args := []string{"pr", "diff", url}
	if nameOnly {
		args = append(args, "--name-only")
	}
	return run(ctx, "", args...)
}

// PRMergeCommit returns a merged PR's merge commit.
func PRMergeCommit(ctx context.Context, url string) (string, error) {
	out, err := run(ctx, "", "pr", "view", url, "--json", "mergeCommit", "--jq", `.mergeCommit.oid // ""`)
	if err != nil {
		return "", err
	}
	if out == "" {
		return "", fmt.Errorf("gh pr view %s: no merge commit", url)
	}
	return out, nil
}

// CompareStatus compares two commits of repo: identical, ahead (head contains base), behind or diverged.
func CompareStatus(ctx context.Context, repo, base, head string) (string, error) {
	return run(ctx, "", "api", "repos/"+repo+"/compare/"+base+"..."+head, "--jq", ".status")
}
