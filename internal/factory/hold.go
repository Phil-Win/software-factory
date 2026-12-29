package factory

import (
	"context"
	"fmt"
	"log"
	"time"

	"github.com/Phil-Win/software-factory/internal/provider"
	"github.com/Phil-Win/software-factory/internal/runlog"
)

// The hold: a provider that stopped answering (its sign-in expired or was refused, its plan ended, or
// it has an outage) holds the work instead of blocking it. The job goes back into the queue in its
// place, the factory waits until the provider's next try (heldUntil gates pick, as the usage-limit
// pause does), says so once in the log channel, and carries on by itself: the next try is the first
// queued job's own run, at a growing interval (Providers.markHeld). When it answers, the hold clears
// with one "Resumed" line.

// HoldError is a role run that failed because no provider listed for the role could answer, and at
// least one of them is held. The coordinator holds the job instead of blocking the request.
type HoldError struct {
	Role, Step string
	Provider   string // the held provider's name in messages
	Kind       provider.Kind
	NextTry    time.Time
	Notify     bool // the hold is new or changed kind: announce it
	Err        error
}

func (e *HoldError) Error() string {
	return fmt.Sprintf("%s (%s): %s is held (%s), next try at %s: %v", roleDisplay[e.Role], e.Step, e.Provider, e.Kind.Text(),
		e.NextTry.Format(time.RFC3339), e.Err)
}

func (e *HoldError) Unwrap() error { return e.Err }

// hold puts j back into the queue in its place and closes the gate until the held provider's next
// try. Nothing goes to the request's thread and its stage stays; the log channel hears of a hold
// once (when it starts or changes kind).
func (c *Coordinator) hold(ctx context.Context, j job, he *HoldError) {
	r := j.req
	j.afterLimit = true // records "resume" when it runs again
	until := he.NextTry
	if now := c.now(); until.Before(now) {
		until = now
	}
	c.mu.Lock()
	c.heldUntil = until
	c.heldBy, c.heldKind = he.Provider, he.Kind
	c.holdSeq++
	n := c.requeue(j)
	again := r.holdNotified
	r.holdNotified = true
	c.mu.Unlock()
	c.persist()
	if !again {
		c.event(r, runlog.ActorFactory, "held")
	}
	log.Printf("%s %s: held, %s %s; next try at %s", r.Key(), j.kind, he.Provider, he.Kind.Text(), until.Format(time.RFC3339))
	if he.Notify {
		c.logPost(ctx, holdText(he.Provider, he.Kind, plural(n, "job")+" held in their places", c.resumesAt(until)))
	}
}

// holdText is the log channel's one post when a hold starts or changes kind.
func holdText(display string, kind provider.Kind, held, next string) string {
	return fmt.Sprintf(":octagonal_sign: Held: %s stopped answering (%s). %s. To do: %s. Next try at %s; the factory carries on by itself.",
		display, kind.Text(), held, kind.Action(display), next)
}

// openHold runs when the hold's timer fires: the gate opens (no post) and the first queued job runs.
// Its run is the held provider's retry.
func (c *Coordinator) openHold() {
	c.mu.Lock()
	c.heldUntil = time.Time{}
	c.mu.Unlock()
	c.persist()
	c.signal()
}

// holdCleared ends p's hold after it answered: one "Resumed" line, and the queue runs on in its order.
func (c *Coordinator) holdCleared(ctx context.Context, p provider.Provider, h providerHold) {
	c.mu.Lock()
	c.heldUntil = time.Time{}
	n := len(c.queue)
	c.mu.Unlock()
	c.persist()
	log.Printf("%s answers again after the hold (%s)", p.Display(), h.Kind.Text())
	c.logPost(ctx, fmt.Sprintf("Resumed: %s answers again after the hold (%s). %s waiting.", p.Display(), h.Kind.Text(), plural(n, "job")))
	c.signal()
}

// heldGate returns the next try while the factory is held, and why in messages ("held: Claude's
// sign-in expired or refused").
func (c *Coordinator) heldGate() (time.Time, string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.heldUntil.IsZero() {
		return time.Time{}, "", false
	}
	return c.heldUntil, fmt.Sprintf("held: %s %s", c.heldBy, c.heldKind.Text()), true
}

// gated reports whether request jobs are kept waiting (paused or held), the time they carry on, and
// the confirmation's wording: today's for the pause, the hold's otherwise. Callers must not hold c.mu.
func (c *Coordinator) gated() (until time.Time, why string, ok bool) {
	if until, ok := c.paused(); ok {
		return until, "the factory is paused for the " + c.limitName() + " usage limit and resumes at " + c.resumesAt(until), true
	}
	if until, h, ok := c.heldGate(); ok {
		return until, "the factory is " + h + " and tries again at " + c.resumesAt(until), true
	}
	return time.Time{}, "", false
}
