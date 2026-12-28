package factory

import (
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"
)

// Set the order from a page, R6-R8, R11, R13, R14: the engine's side of `next` and `priority` presses and
// the run order saved for readers outside the engine. Fake Slack, fake gh and fake Claude only; made-up
// keys and accounts. The tests read queue.json as plain JSON so they build before the change does.

const (
	qpOwner = "owner@example.com"
	qpID    = "%032x"
)

func qpid(n int) string { return fmt.Sprintf(qpID, n) }

// qpEnv is newPrio with an owner account: requests "Item 1".."Item n" are o/app1#4.., the first one runs.
func qpEnv(t *testing.T, n int, st func(*savedState)) *prioEnv {
	p := newPrio(t, n, true, st)
	p.cfg.OwnerAccounts = []string{qpOwner}
	return p
}

func qpKey(k int) string { return fmt.Sprintf("o/app1#%d", 3+k) }

// qpPress drops one press file for request k and applies it, returning the result file.
func (p *prioEnv) qpPress(id, key, kind, text, account string) map[string]any {
	p.t.Helper()
	p.drop(id, pressFile{"v": 1, "id": id, "key": key, "kind": kind, "text": text, "account": account,
		"at": time.Now().UTC().Format(time.RFC3339)})
	p.runPresses()
	return p.pressResult(id)
}

func (p *prioEnv) queueFile() map[string]any {
	p.t.Helper()
	b, err := os.ReadFile(p.c.stateFile())
	if err != nil {
		p.t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		p.t.Fatal(err)
	}
	return m
}

// threadPosts are the texts posted in thread k, in order.
func (p *prioEnv) threadPosts(k int) []string {
	var out []string
	for _, m := range p.fs.snapshot() {
		if m.Channel == "C1" && m.ThreadTS == p.thread(k) {
			out = append(out, m.Text)
		}
	}
	return out
}

// R13: for each case, a press and the same reply leave the same state and the same thread messages.
func TestQueuePressParity(t *testing.T) {
	cases := []struct {
		name, reply, kind, text string
		want                    string // a piece of the thread message
	}{
		{"next on a queued request", "next", "next", "", "Moved up"},
		{"high", "high priority", "priority", "high", "Priority: *high*"},
		{"low", "low priority", "priority", "low", "Priority: *low*"},
		{"normal on a normal request", "normal priority", "priority", "normal", "Already normal priority"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			reply := qpEnv(t, 4, nil) // item 1 runs; items 2-4 queued
			reply.begin()
			reply.req(3)
			reply.say(3, tc.reply)
			reply.waitPost("reply", inThread(reply.thread(3), tc.want))

			press := qpEnv(t, 4, nil)
			press.begin()
			press.req(3)
			res := press.qpPress(qpid(1), qpKey(3), tc.kind, tc.text, qpOwner)
			if res["outcome"] != "done" && res["outcome"] != "already_answered" {
				t.Fatalf("R7: result %v", res)
			}
			press.waitPost("press", inThread(press.thread(3), tc.want))

			rr, pr := reply.req(3), press.req(3)
			if reply.levelOf(rr) != press.levelOf(pr) || (reply.nextOf(rr) != 0) != (press.nextOf(pr) != 0) {
				t.Errorf("R13: level %q/%q next %d/%d", reply.levelOf(rr), press.levelOf(pr), reply.nextOf(rr), press.nextOf(pr))
			}
			a, b := reply.queueFile(), press.queueFile()
			if a["order"] == nil || !reflect.DeepEqual(a["order"], b["order"]) || !reflect.DeepEqual(a["levels"], b["levels"]) ||
				!reflect.DeepEqual(a["requests"], b["requests"]) {
				t.Errorf("R13: saved queue differs:\nreply %v\npress %v", a, b)
			}
			if x, y := reply.threadPosts(3), press.threadPosts(3); !reflect.DeepEqual(x, y) {
				t.Errorf("R13: thread messages differ:\nreply %q\npress %q", x, y)
			}
		})
	}
}

// R7, R13: `next` on a request waiting for another has the reply's message and keeps the mark.
func TestQueuePressNextOnWaitingRequest(t *testing.T) {
	e := newFlow(t, nil, ask)
	e.cfg.OwnerAccounts = []string{qpOwner}
	e.dep(3, "Prices")
	e.start()
	e.c.NewRequest("C1", "U1", "100.1", "Add an export\nAfter: #3")
	e.waitPost("opened", inThread("100.1", "It waits for"))
	r := e.waitReq("100.1")
	key := r.Key()
	e.drop(qpid(2), pressFile{"v": 1, "id": qpid(2), "key": key, "kind": "next", "text": "", "account": qpOwner,
		"at": time.Now().UTC().Format(time.RFC3339)})
	e.runPresses()
	res := e.pressResult(qpid(2))
	if res["outcome"] != "done" || res["state"] != "waiting" {
		t.Fatalf("R7: %v", res)
	}
	p := e.waitPost("waiting message", inThread("100.1", "Your `next` is kept"))
	if !strings.Contains(p.Text, "Prices") || e.nextOf(r) == 0 {
		t.Errorf("R7, R18: %s next=%d", p.Text, e.nextOf(r))
	}
}

// R7: `next` result states.
func TestQueuePressNextResultState(t *testing.T) {
	p := qpEnv(t, 3, nil)
	p.begin()
	p.req(2)
	res := p.qpPress(qpid(1), qpKey(2), "next", "", qpOwner)
	if res["outcome"] != "done" || res["state"] != "queued" || res["key"] != qpKey(2) {
		t.Errorf("R7: %v", res)
	}
	if _, has := res["account"]; has {
		t.Error("results hold no account")
	}
	p.order(1, 2, 3)
}

// R7, R3: High on a queued request moves it ahead; Run next puts it first.
func TestQueuePressChangesRunOrder(t *testing.T) {
	p := qpEnv(t, 4, nil)
	p.begin()
	p.req(4)
	if res := p.qpPress(qpid(1), qpKey(3), "priority", "high", qpOwner); res["outcome"] != "done" || res["state"] != "high" {
		t.Fatalf("R7: %v", res)
	}
	if res := p.qpPress(qpid(2), qpKey(4), "next", "", qpOwner); res["outcome"] != "done" {
		t.Fatalf("R7: %v", res)
	}
	p.order(1, 4, 3, 2)
}

// R7: a press for the running request changes its level, which later steps use.
func TestQueuePressRunningRequestLevel(t *testing.T) {
	p := qpEnv(t, 2, nil)
	p.begin()
	r := p.req(1)
	res := p.qpPress(qpid(1), qpKey(1), "priority", "low", qpOwner)
	if res["outcome"] != "done" || res["state"] != "low" || p.levelOf(r) != "low" {
		t.Errorf("R7: %v level %q", res, p.levelOf(r))
	}
}

// R8: the same level again is "already" and changes nothing, but the thread reads as the reply does.
func TestQueuePressAlready(t *testing.T) {
	p := qpEnv(t, 3, func(st *savedState) { st.Requests = map[string]savedRequest{qpKey(2): {Priority: "high"}} })
	p.begin()
	r := p.req(2)
	res := p.qpPress(qpid(1), qpKey(2), "priority", "high", qpOwner)
	if res["outcome"] != "already_answered" || res["state"] != "high" || p.levelOf(r) != "high" {
		t.Errorf("R8: %v", res)
	}
	p.waitPost("already", inThread(p.thread(2), "Already high priority."))
	if res := p.qpPress(qpid(2), qpKey(3), "priority", "normal", qpOwner); res["outcome"] != "already_answered" {
		t.Errorf("R8: normal on normal: %v", res)
	}
}

// R8: refused presses post nothing and change nothing.
func TestQueuePressRefused(t *testing.T) {
	cases := []struct {
		name, key, kind, text, account, reason string
	}{
		{"not an owner", qpKey(2), "priority", "high", "someone@example.com", "not_owner"},
		{"unknown request", "o/app1#999", "next", "", qpOwner, "not_found"},
		{"finished request", "o/app1#3", "next", "", qpOwner, "not_found"},
		{"unknown level", qpKey(2), "priority", "urgent", qpOwner, "malformed"},
		{"level in capitals", qpKey(2), "priority", "High", qpOwner, "malformed"},
		{"no level", qpKey(2), "priority", "", qpOwner, "malformed"},
		{"next with text", qpKey(2), "next", "now", qpOwner, "malformed"},
		{"bad key", "item two", "next", "", qpOwner, "malformed"},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := qpEnv(t, 3, nil)
			p.begin()
			r := p.req(2)
			before := len(p.fs.snapshot())
			res := p.qpPress(qpid(i+1), tc.key, tc.kind, tc.text, tc.account)
			if res["outcome"] != "refused" || res["reason"] != tc.reason {
				t.Fatalf("R8: %v, want refused %s", res, tc.reason)
			}
			p.settle()
			if p.levelOf(r) != "" || p.nextOf(r) != 0 || len(p.fs.snapshot()) != before {
				t.Errorf("R8: something changed: level %q next %d posts %d->%d", p.levelOf(r), p.nextOf(r), before, len(p.fs.snapshot()))
			}
		})
	}
}

// R8, R14: a check press for a request with no checklist is still refused as before.
func TestQueuePressKeepsCheckRefusals(t *testing.T) {
	p := qpEnv(t, 2, nil)
	p.begin()
	p.req(1)
	res := p.qpPress(qpid(1), qpKey(1), "works", "", qpOwner)
	if res["outcome"] != "refused" || res["reason"] != "not_waiting" {
		t.Errorf("R14: %v", res)
	}
}

// Applied once: the same press delivered twice has one effect and one thread message.
func TestQueuePressAppliedOnce(t *testing.T) {
	p := qpEnv(t, 3, nil)
	p.begin()
	p.req(2)
	first := p.qpPress(qpid(1), qpKey(2), "priority", "high", qpOwner)
	p.runPresses()
	p.drop(qpid(1), pressFile{"v": 1, "id": qpid(1), "key": qpKey(2), "kind": "priority", "text": "high", "account": qpOwner,
		"at": time.Now().UTC().Format(time.RFC3339)})
	p.runPresses()
	second := p.pressResult(qpid(1))
	p.settle()
	if first["outcome"] != "done" || second["outcome"] != "done" {
		t.Errorf("results %v %v", first, second)
	}
	if n := p.count(inThread(p.thread(2), "Priority: *high*")); n != 1 {
		t.Errorf("applied %d times", n)
	}
}

// R11: queue.json carries the run order (queued job ids, never null) and every open request's level.
func TestQueueFileHasOrderAndLevels(t *testing.T) {
	p := qpEnv(t, 3, nil) // job 1 runs; jobs 2 and 3 queue
	p.begin()
	p.req(3)
	p.say(3, "high priority")
	p.waitPost("high", inThread(p.thread(3), "high"))
	f := p.queueFile()
	if !reflect.DeepEqual(f["order"], []any{float64(3), float64(2)}) {
		t.Errorf("R11: order = %v", f["order"])
	}
	lv, _ := f["levels"].(map[string]any)
	if lv[qpKey(3)] != "high" || lv[qpKey(2)] != "normal" || lv[qpKey(1)] != "normal" {
		t.Errorf("R11: levels = %v", f["levels"])
	}
	if reqs, _ := f["requests"].(map[string]any); len(reqs) != 1 {
		t.Errorf("R11: the requests map keeps only requests with a level or mark: %v", reqs)
	}
}

// R11: with nothing queued, order is an empty list, not null.
func TestQueueFileOrderEmptyList(t *testing.T) {
	e := newFlow(t, nil, ask)
	e.start()
	e.c.persist()
	if b, _ := os.ReadFile(e.c.stateFile()); !strings.Contains(string(b), `"order": []`) {
		t.Errorf("R11: %s", b)
	}
}

// R11: a file with the new fields loads after a restart and gives the same order; an old one still loads.
func TestQueueFileRestoresWithNewFields(t *testing.T) {
	p := newPrio(t, 4, false, func(st *savedState) {
		st.Requests = map[string]savedRequest{qpKey(4): {Priority: "high"}}
	})
	p.begin()
	p.order(4, 1, 2, 3)
	if f := p.queueFile(); f["order"] == nil {
		t.Errorf("R11: no order after a restart: %v", f)
	}
}

// R14: the docs say what the two press kinds do.
func TestRunningDocsCoverQueuePresses(t *testing.T) {
	b, err := os.ReadFile("../../docs/running.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"`next`", "`priority`", "not_found", "`order`", "`levels`"} {
		if !strings.Contains(string(b), want) {
			t.Errorf("docs/running.md doesn't mention %s", want)
		}
	}
}
