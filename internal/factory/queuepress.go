package factory

import (
	"context"
	"log"

	"github.com/Phil-Win/software-factory/internal/runlog"
)

// Presses that set a request's place in the order (see presses.go for the intake): `next`, with no
// text, and `priority`, with the text exactly high, normal or low. They're applied by setNext and
// setPriority, the functions the thread replies `next` and `<level> priority` use, so the saved state,
// the run order and the message posted in the request's thread are the same as for the reply.

// The order kinds a press file may carry.
const (
	kindNext     = "next"
	kindPriority = "priority"
)

// decideQueuePress says whether a next/priority press is refused (and why) or already in place, and
// the level a priority press sets ("" for normal). found: the request is known; done: it has finished;
// current: its level now. Pure.
func decideQueuePress(p pressIn, isOwner, found, done bool, current string) (outcome, reason, level string) {
	_, _, keyOK := splitKey(p.Key)
	ok := keyOK
	switch p.Kind {
	case kindNext:
		ok = ok && p.Text == ""
	case kindPriority:
		switch p.Text {
		case prioHigh, prioLow:
			level = p.Text
		case prioNormal:
			level = ""
		default:
			ok = false
		}
	default:
		ok = false
	}
	switch {
	case !ok:
		return pressRefused, pressMalformed, ""
	case !isOwner:
		return pressRefused, pressNotOwner, ""
	case !found || done:
		return pressRefused, pressNotFound, ""
	case p.Kind == kindPriority && level == current:
		return pressAlready, "", level
	}
	return "", "", level
}

// requestByKey finds a request by owner/repo#n, or nil. Callers hold c.mu.
func (c *Coordinator) requestByKey(key string) *Request {
	for _, r := range c.reqs {
		if r.Key() == key {
			return r
		}
	}
	return nil
}

// applyQueuePress decides and, when it counts, applies one next/priority press.
func (c *Coordinator) applyQueuePress(ctx context.Context, p pressIn) runlog.PressRecord {
	rec := runlog.PressRecord{ID: p.ID, Kind: p.Kind, At: c.now()}
	if repo, issue, ok := splitKey(p.Key); ok {
		rec.IssueRepo, rec.Issue = repo, issue
	}
	c.mu.Lock()
	r := c.requestByKey(p.Key)
	found := r != nil
	done, current := false, ""
	if found {
		done, current = r.Stage == "done", r.Priority
	}
	c.mu.Unlock()
	outcome, reason, level := decideQueuePress(p, c.cfg.IsOwnerAccount(p.Account), found, done, current)
	if outcome == pressRefused {
		rec.Outcome, rec.Reason = outcome, reason
		return rec
	}
	if p.Kind == kindNext {
		rec.Outcome, rec.State = pressDone, c.setNext(ctx, r, "")
		return rec
	}
	// The same level again still posts the reply's "Already … priority." and changes nothing.
	c.setPriority(ctx, r, "", level)
	rec.Outcome, rec.State = pressDone, levelName(level)
	if outcome == pressAlready {
		rec.Outcome = pressAlready
	}
	log.Printf("presses: %s priority %s", p.Key, levelName(level))
	return rec
}
