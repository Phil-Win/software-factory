package factory

import (
	"context"
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Phil-Win/software-factory/internal/runlog"
)

// Presses from another page. A page the owner signs in to (outside this program) can answer a merged
// request's check: Works, or Something's wrong with what's wrong. Whatever delivers its presses drops
// each one as a file, <data_dir>/state/presses/in/<id>.json (see `factory press-drop`); the engine reads
// the folder every minute, applies each press once, by the same functions as the Slack buttons and typed
// replies, and writes what became of it to <data_dir>/state/presses/results/<id>.json. A press counts
// only from an account in owner_accounts, and only while the check is waiting. Results hold no account
// and no text, and are kept 14 days.
//
// A press can also set a request's place in the order (queuepress.go): `next` (no text) and `priority`
// (text high, normal or low), applied by the same functions as the thread replies `next` and
// `<level> priority`.

const (
	pressMaxBytes  = 8192
	pressMaxText   = 2000
	pressKeep      = 14 * 24 * time.Hour
	pressDone      = "done"
	pressAlready   = "already_answered"
	pressRefused   = "refused"
	pressNotOwner  = "not_owner"
	pressNotWait   = "not_waiting"
	pressMalformed = "malformed"
	pressFixFailed = "fix_failed"
	pressNotFound  = "not_found"
)

// PressIDRE is what a press id looks like: 32 lowercase hex characters.
var PressIDRE = regexp.MustCompile(`^[0-9a-f]{32}$`)

// PressDirs are the intake and results folders under a data folder.
func PressDirs(dataDir string) (in, results string) {
	base := filepath.Join(dataDir, "state", "presses")
	return filepath.Join(base, "in"), filepath.Join(base, "results")
}

// pressIn is a press file. Fields it doesn't know are ignored.
type pressIn struct {
	V       int    `json:"v"`
	ID      string `json:"id"`
	Key     string `json:"key"`
	Kind    string `json:"kind"`
	Text    string `json:"text"`
	Account string `json:"account"`
	At      string `json:"at"`
}

// pressOut is a result file.
type pressOut struct {
	V       int    `json:"v"`
	ID      string `json:"id"`
	Key     string `json:"key"`
	Outcome string `json:"outcome"`
	State   string `json:"state"`
	Reason  string `json:"reason"`
	FixURL  string `json:"fix_url"`
	At      string `json:"at"`
}

// readPresses handles every press file waiting in the intake folder, oldest first, then removes results
// older than 14 days. One run at a time: a call while another runs returns at once.
func (c *Coordinator) readPresses(ctx context.Context) {
	if !c.pressMu.TryLock() {
		return
	}
	defer c.pressMu.Unlock()
	in, results := PressDirs(c.cfg.DataDir)
	entries, err := os.ReadDir(in)
	if err != nil && !os.IsNotExist(err) {
		log.Printf("presses: %v", err)
	}
	type file struct {
		path string
		mod  time.Time
	}
	var files []file
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		files = append(files, file{filepath.Join(in, e.Name()), info.ModTime()})
	}
	sort.Slice(files, func(i, j int) bool { return files[i].mod.Before(files[j].mod) })
	for _, f := range files {
		if ctx.Err() != nil {
			return
		}
		c.handlePress(ctx, f.path, results)
	}
	c.pruneResults(results)
}

// handlePress handles one intake file and removes it.
func (c *Coordinator) handlePress(ctx context.Context, path, results string) {
	defer os.Remove(path)
	p, ok := c.usablePress(path)
	if !ok {
		log.Printf("presses: ignored %s (not a usable press)", filepath.Base(path))
		return
	}
	if rec, ok, err := c.log.PressResult(p.ID); err != nil {
		log.Printf("runlog: %v", err)
		return
	} else if ok { // delivered again: it was applied once already
		if _, err := os.Stat(filepath.Join(results, p.ID+".json")); err != nil {
			c.writeResult(results, p.Key, rec)
		}
		return
	}
	rec := c.applyPress(ctx, p)
	if ok, err := c.log.RecordPress(rec); err != nil {
		log.Printf("runlog: %v", err)
	} else if !ok {
		if got, found, _ := c.log.PressResult(p.ID); found {
			rec = got
		}
	}
	c.writeResult(results, p.Key, rec)
	log.Printf("presses: %s %s for %s: %s %s%s", p.ID, p.Kind, p.Key, rec.Outcome, rec.State, rec.Reason)
}

// usablePress reads a press file, or reports false for one to ignore: a name that isn't <id>.json, over
// 8 KB, older than 14 days, not JSON, another version, an id that isn't the file's or a time that's
// missing or too old.
func (c *Coordinator) usablePress(path string) (pressIn, bool) {
	var p pressIn
	name := filepath.Base(path)
	id, ok := strings.CutSuffix(name, ".json")
	if !ok || !PressIDRE.MatchString(id) {
		return p, false
	}
	info, err := os.Stat(path)
	now := c.now()
	if err != nil || info.Size() > pressMaxBytes || now.Sub(info.ModTime()) > pressKeep {
		return p, false
	}
	b, err := os.ReadFile(path)
	if err != nil || len(b) > pressMaxBytes || json.Unmarshal(b, &p) != nil {
		return p, false
	}
	at, err := time.Parse(time.RFC3339, p.At)
	if p.V != 1 || p.ID != id || err != nil || now.Sub(at) > pressKeep {
		return p, false
	}
	return p, true
}

// decidePress says whether a press is refused (and why), already answered, or to be applied, given the
// request's checklist (found: it has one). Pure.
func decidePress(p pressIn, isOwner bool, k runlog.Checklist, found bool) (outcome, reason string) {
	text := strings.TrimSpace(p.Text)
	_, _, keyOK := splitKey(p.Key)
	switch {
	case !keyOK, p.Kind != kindWorks && p.Kind != kindWrong,
		p.Kind == kindWorks && p.Text != "",
		p.Kind == kindWrong && (text == "" || utf8.RuneCountInString(text) > pressMaxText):
		return pressRefused, pressMalformed
	case !isOwner:
		return pressRefused, pressNotOwner
	case found && (k.State == runlog.CheckWorks || k.State == runlog.CheckFixing):
		return pressAlready, ""
	case !found || (k.State != runlog.CheckPending && k.State != runlog.CheckWrong):
		return pressRefused, pressNotWait
	}
	return "", ""
}

// The kinds a press file may carry.
const (
	kindWorks = "works"
	kindWrong = "wrong"
)

// applyPress decides and, when it's waiting, applies one press.
func (c *Coordinator) applyPress(ctx context.Context, p pressIn) runlog.PressRecord {
	if p.Kind == kindNext || p.Kind == kindPriority {
		return c.applyQueuePress(ctx, p)
	}
	rec := runlog.PressRecord{ID: p.ID, Kind: p.Kind, At: c.now()}
	repo, issue, keyOK := splitKey(p.Key)
	var k runlog.Checklist
	found := false
	if keyOK {
		rec.IssueRepo, rec.Issue = repo, issue
		var err error
		if k, found, err = c.log.Checklist(repo, issue); err != nil {
			log.Printf("runlog: %v", err)
		}
	}
	outcome, reason := decidePress(p, c.cfg.IsOwnerAccount(p.Account), k, found)
	if found {
		rec.State = k.State
	}
	if outcome != "" {
		rec.Outcome, rec.Reason = outcome, reason
		if outcome == pressAlready {
			rec.FixURL = k.Followup
		}
		return rec
	}
	already := func() runlog.PressRecord {
		if now, ok, _ := c.log.Checklist(repo, issue); ok {
			rec.State, rec.FixURL = now.State, now.Followup
		}
		rec.Outcome = pressAlready
		return rec
	}
	if p.Kind == kindWorks {
		if !c.markWorks(ctx, k, k.Channel, k.ThreadTS) {
			return already()
		}
		rec.Outcome, rec.State = pressDone, runlog.CheckWorks
		return rec
	}
	text := strings.TrimSpace(p.Text)
	url, moved, err := c.openFix(ctx, k, "", fixText{slack: slackEscape.Replace(text), issue: text}, nil)
	switch {
	case !moved:
		return already()
	case err != nil:
		rec.Outcome, rec.Reason, rec.State = pressRefused, pressFixFailed, runlog.CheckWrong
	default:
		rec.Outcome, rec.State, rec.FixURL = pressDone, runlog.CheckFixing, url
	}
	return rec
}

// writeResult writes a press's result file, replacing it atomically.
func (c *Coordinator) writeResult(dir, key string, rec runlog.PressRecord) {
	if key == "" && rec.IssueRepo != "" {
		key = rec.IssueRepo + "#" + strconv.Itoa(rec.Issue)
	}
	if _, _, ok := splitKey(key); !ok {
		key = ""
	}
	at := rec.At
	if at.IsZero() {
		at = c.now()
	}
	b, err := json.Marshal(pressOut{V: 1, ID: rec.ID, Key: key, Outcome: rec.Outcome, State: rec.State, Reason: rec.Reason,
		FixURL: rec.FixURL, At: at.UTC().Format(time.RFC3339)})
	if err != nil {
		return
	}
	if err := writeAtomic(dir, rec.ID+".json", append(b, '\n'), 0o644); err != nil {
		log.Printf("presses: writing a result: %v", err)
	}
}

// writeAtomic writes name in dir through a temp file and a rename.
func writeAtomic(dir, name string, b []byte, mode os.FileMode) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), filepath.Join(dir, name))
}

// pruneResults removes result files older than 14 days.
func (c *Coordinator) pruneResults(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	now := c.now()
	for _, e := range entries {
		if info, err := e.Info(); err == nil && !e.IsDir() && now.Sub(info.ModTime()) > pressKeep {
			os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}
