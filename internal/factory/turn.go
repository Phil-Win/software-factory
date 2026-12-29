package factory

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/Phil-Win/software-factory/internal/provider"
	"github.com/Phil-Win/software-factory/internal/schemacheck"
)

// turnReq is one role turn as the coordinator asks for it; turn picks the provider.
type turnReq struct {
	r                 *Request // nil for a turn that belongs to no open request (the check rewrite)
	appKey, issueRepo string
	issue             int
	role, step        string
	prompt, schema    string
	system, dir       string
	// freshPrompt is the prompt when the role's saved session was made by another provider, so the
	// turn starts a new one; nil: prompt as is (the engineer gets the hand-off instead).
	freshPrompt func() string
	sessions    bool // resume the role's saved session and save the new one
	readOnly    bool
	tools       []string
	dataTools   string
	needs       []provider.Capability // this step's needs beyond the role's
}

// formatRetryPrompt asks for the answer again after one that didn't fit its format.
func formatRetryPrompt(problem string) string {
	return "Your last answer didn't fit the required format: " + problem + ". Answer again, in the required format only."
}

// turn runs one role turn on the first usable entry of the role's provider list: one that has every
// capability the step needs, isn't at its usage limit and isn't held (a held provider whose next try
// is due is asked: that run is its retry). A limit or a hold moves on to the next entry; when none
// can run, the earlier of the limit's reset and the hold's next try decides the error. A resume the
// provider refuses because the session is gone starts once more in a fresh session. The answer is checked against the schema here, whatever the provider says, with
// one more turn on the same provider when it doesn't fit. Every run is recorded.
func (c *Coordinator) turn(ctx context.Context, q turnReq) (*provider.Result, error) {
	needs := append(append([]provider.Capability{}, roleNeeds[q.role]...), q.needs...)
	var (
		earliest  time.Time
		limitedBy string
		limitErr  error
		heldNext  time.Time
		held      *provider.HoldError
		notify    *provider.HoldError // a hold that started in this turn, still to announce
		lacking   provider.Capability
	)
	holding := func(he *provider.HoldError, next time.Time) {
		if heldNext.IsZero() || next.Before(heldNext) {
			heldNext, held = next, he
		}
	}
	limited := func(name string, until time.Time, err error) {
		if earliest.IsZero() || until.Before(earliest) {
			earliest, limitedBy, limitErr = until, name, err
		}
	}
	for _, e := range c.cfg.Entries(q.role) {
		p := c.prov.get(e.Provider)
		if p == nil {
			continue
		}
		if miss := missing(p, needs); miss != "" {
			if lacking == "" {
				lacking = miss
			}
			continue
		}
		if until := c.prov.limitedUntil(p.Name(), c.now()); !until.IsZero() {
			limited(p.Name(), until, fmt.Errorf("%s is at its usage limit", p.Display()))
			continue
		}
		if next := c.prov.heldUntil(p.Name(), c.now()); !next.IsZero() {
			kind := provider.SignIn
			for _, h := range c.prov.holds() {
				if h.Provider == p.Name() {
					kind = h.Kind
				}
			}
			holding(&provider.HoldError{Provider: p.Name(), Display: p.Display(), Kind: kind,
				Err: fmt.Errorf("%s is held until its next try", p.Display())}, next)
			continue
		}
		t := provider.Turn{Dir: q.dir, Prompt: q.prompt, SystemPrompt: q.system, Model: e.Model, ReadOnly: q.readOnly,
			AllowedTools: q.tools, Schema: q.schema, Timeout: time.Duration(c.cfg.RunTimeoutMinutes) * time.Minute,
			DataTools: q.dataTools}
		if q.sessions && q.r != nil {
			t.Resume, t.Prompt = c.sessionFor(q, p.Name())
		}
		res, err := c.runTurn(ctx, q, p, t, false)
		var sm *provider.SessionMissingError
		if errors.As(err, &sm) && t.Resume != "" {
			log.Printf("%s %s (%s): %s couldn't resume the session; starting fresh from the files", q.issueRepo, q.role, q.step, p.Display())
			t.Resume, t.Prompt = "", c.freshTurnPrompt(q, handoffMissing)
			res, err = c.runTurn(ctx, q, p, t, false)
		}
		var le *provider.LimitError
		var he *provider.HoldError
		switch {
		case errors.As(err, &le):
			c.prov.clearHold(p.Name()) // it answered: the pause takes over, with its own post
			c.prov.setLimited(p.Name(), le.Resume)
			log.Printf("%s %s (%s): %s usage limit reached; resets %s", q.issueRepo, q.role, q.step, p.Display(), le.Resume.Format(time.RFC3339))
			limited(p.Name(), le.Resume, err)
			continue
		case errors.As(err, &he):
			h, isNew := c.prov.markHeld(p.Name(), he.Kind, c.now())
			log.Printf("%s %s (%s): %s is held (%s); next try %s", q.issueRepo, q.role, q.step, p.Display(), he.Kind.Text(), h.NextTry.Format(time.RFC3339))
			if isNew && notify == nil {
				notify = he
			}
			holding(he, h.NextTry)
			continue
		case err != nil:
			return res, err
		}
		if h, ok := c.prov.clearHold(p.Name()); ok && q.r != nil {
			c.holdCleared(ctx, p, h)
		}
		if notify != nil && q.r != nil {
			// A hold started on an earlier entry and this one took the turn: announced once, no job held.
			c.logPost(ctx, holdText(notify.Display, notify.Kind, "0 jobs held; turns go to "+p.Display(), c.resumesAt(heldNext)))
			notify = nil
		}
		problem := schemacheck.Check(q.schema, res.Answer)
		if problem == nil {
			return res, nil
		}
		if q.r != nil && c.isDone(q.r) {
			return res, errClosed
		}
		log.Printf("%s %s (%s): the answer didn't fit its format (%v); asking once more", q.issueRepo, q.role, q.step, problem)
		retry := t
		retry.Prompt = formatRetryPrompt(problem.Error())
		if p.Caps()[provider.Resume] && res.SessionID != "" {
			retry.Resume = res.SessionID
		} else {
			retry.Prompt = t.Prompt + "\n\n" + retry.Prompt
		}
		res, err = c.runTurn(ctx, q, p, retry, true)
		if err != nil {
			if errors.As(err, &le) {
				c.prov.setLimited(p.Name(), le.Resume)
			}
			if errors.As(err, &he) {
				h, isNew := c.prov.markHeld(p.Name(), he.Kind, c.now())
				out := *he
				out.NextTry, out.Notify = h.NextTry, isNew
				return res, &out
			}
			return res, err
		}
		if problem = schemacheck.Check(q.schema, res.Answer); problem != nil {
			return res, fmt.Errorf("run returned an answer that doesn't fit the format: %v", problem)
		}
		return res, nil
	}
	switch {
	case !earliest.IsZero() && (held == nil || !heldNext.Before(earliest)):
		return nil, &provider.LimitError{Provider: limitedBy, Resume: earliest, Err: limitErr}
	case held != nil:
		out := *held
		out.NextTry, out.Notify = heldNext, notify != nil
		return nil, &out
	case lacking != "":
		return nil, fmt.Errorf("no provider listed for the %s can do this step (needs %q)", roleDisplay[q.role], lacking)
	}
	return nil, fmt.Errorf("no provider listed for the %s", roleDisplay[q.role])
}

// runTurn runs t on p, records it, and saves the session it made. A held run is recorded as a failed
// run without output (no cost, no session).
func (c *Coordinator) runTurn(ctx context.Context, q turnReq, p provider.Provider, t provider.Turn, formatRetry bool) (*provider.Result, error) {
	res, err := p.Run(ctx, t)
	if errors.As(err, new(*provider.HoldError)) && res != nil {
		started, ended := res.Started, res.Ended
		res = nil
		if !started.IsZero() {
			res = &provider.Result{Started: started, Ended: ended}
			if p.Name() == "claude" {
				zero := 0.0
				res.SessionCostUSD = &zero
			}
		}
	}
	if res == nil {
		now := time.Now()
		res = &provider.Result{Started: now, Ended: now}
		if p.Name() == "claude" {
			zero := 0.0
			res.SessionCostUSD = &zero // as a failed Claude run without output was always logged
		}
	}
	if res.Provider == "" {
		res.Provider = p.Name()
	}
	if lerr := c.log.Turn(q.appKey, q.issueRepo, q.issue, q.role, q.step, res, err, formatRetry); lerr != nil {
		log.Printf("runlog: %v", lerr)
	}
	if q.sessions && res.SessionID != "" {
		_ = c.log.SetSessionWith(q.issueRepo, q.issue, q.role, res.SessionID, p.Name())
	}
	if res.Warning != "" {
		log.Printf("%s %s (%s): %s", q.issueRepo, q.role, q.step, res.Warning)
	}
	return res, err
}

// sessionFor is the session to resume on prov and the prompt to send. A session made by another
// provider is never resumed: the turn starts fresh (the engineer with the hand-off). So does an
// engineer session idle too long (staleSession).
func (c *Coordinator) sessionFor(q turnReq, prov string) (resume, prompt string) {
	r := q.r
	id, made := c.log.SessionWith(q.issueRepo, q.issue, q.role)
	switch {
	case id == "":
		return "", q.prompt
	case made != prov:
		log.Printf("%s %s (%s): session made by %s; starting fresh on %s", r.Key(), q.role, q.step, made, prov)
		return "", c.freshTurnPrompt(q, handoffOtherTool)
	case c.staleSession(r, q.role):
		log.Printf("%s %s (%s): session idle over %d min; starting fresh from the files", r.Key(), q.role, q.step, c.cfg.FreshSessionAfter())
		return "", c.handoff(r, handoffStale) + q.prompt
	}
	return id, q.prompt
}

// freshTurnPrompt is the prompt for a turn that can't resume the role's saved session: the engineer
// gets the hand-off (why says why the old session was set aside), the analyst its fresh-session
// prompt when the step has one, and others the prompt as is.
func (c *Coordinator) freshTurnPrompt(q turnReq, why string) string {
	if q.role == RoleEngineer && q.r != nil {
		return c.handoff(q.r, why) + q.prompt
	}
	if q.freshPrompt != nil {
		return q.freshPrompt()
	}
	return q.prompt
}

func missing(p provider.Provider, needs []provider.Capability) provider.Capability {
	caps := p.Caps()
	for _, n := range needs {
		if !caps[n] {
			return n
		}
	}
	return ""
}
