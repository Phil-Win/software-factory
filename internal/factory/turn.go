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
// capability the step needs and isn't at its usage limit. A limit or a stopped sign-in moves on to
// the next entry. The answer is checked against the schema here, whatever the provider says, with
// one more turn on the same provider when it doesn't fit. Every run is recorded.
func (c *Coordinator) turn(ctx context.Context, q turnReq) (*provider.Result, error) {
	needs := append(append([]provider.Capability{}, roleNeeds[q.role]...), q.needs...)
	var (
		earliest  time.Time
		limitedBy string
		limitErr  error
		signedOut *provider.SignedOutError
		lacking   provider.Capability
	)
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
		t := provider.Turn{Dir: q.dir, Prompt: q.prompt, SystemPrompt: q.system, Model: e.Model, ReadOnly: q.readOnly,
			AllowedTools: q.tools, Schema: q.schema, Timeout: time.Duration(c.cfg.RunTimeoutMinutes) * time.Minute,
			DataTools: q.dataTools}
		if q.sessions && q.r != nil {
			t.Resume, t.Prompt = c.sessionFor(q, p.Name())
		}
		res, err := c.runTurn(ctx, q, p, t, false)
		var le *provider.LimitError
		var so *provider.SignedOutError
		switch {
		case errors.As(err, &le):
			c.prov.setLimited(p.Name(), le.Resume)
			log.Printf("%s %s (%s): %s usage limit reached; resets %s", q.issueRepo, q.role, q.step, p.Display(), le.Resume.Format(time.RFC3339))
			limited(p.Name(), le.Resume, err)
			continue
		case errors.As(err, &so):
			c.logPost(ctx, signedOutText(so.Display))
			signedOut = so
			continue
		case err != nil:
			return res, err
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
			return res, err
		}
		if problem = schemacheck.Check(q.schema, res.Answer); problem != nil {
			return res, fmt.Errorf("run returned an answer that doesn't fit the format: %v", problem)
		}
		return res, nil
	}
	switch {
	case !earliest.IsZero():
		return nil, &provider.LimitError{Provider: limitedBy, Resume: earliest, Err: limitErr}
	case signedOut != nil:
		return nil, signedOut
	case lacking != "":
		return nil, fmt.Errorf("no provider listed for the %s can do this step (needs %q)", roleDisplay[q.role], lacking)
	}
	return nil, fmt.Errorf("no provider listed for the %s", roleDisplay[q.role])
}

// runTurn runs t on p, records it, and saves the session it made.
func (c *Coordinator) runTurn(ctx context.Context, q turnReq, p provider.Provider, t provider.Turn, formatRetry bool) (*provider.Result, error) {
	res, err := p.Run(ctx, t)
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
		if q.role == RoleEngineer {
			return "", c.handoff(r, handoffOtherTool) + q.prompt
		}
		if q.freshPrompt != nil {
			return "", q.freshPrompt()
		}
		return "", q.prompt
	case c.staleSession(r, q.role):
		log.Printf("%s %s (%s): session idle over %d min; starting fresh from the files", r.Key(), q.role, q.step, c.cfg.FreshSessionAfter())
		return "", c.handoff(r, handoffStale) + q.prompt
	}
	return id, q.prompt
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

func signedOutText(display string) string {
	return fmt.Sprintf(":octagonal_sign: %s's sign-in stopped working. Sign in to %s again by hand; the factory never switches accounts.", display, display)
}
