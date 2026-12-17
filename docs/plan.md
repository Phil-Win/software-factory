# Software factory: plan

A coordinator takes a request from Slack and runs it through AI roles, each a defined Claude Code
agent, to a pull request. Phil approves the requirements and merges the PR. Merging deploys,
where the app supports it. Nothing here is built yet.

_Drafted 2026-12-17. Replaces phase 2 of fg-collect-infra's docs/discord-bots.md._

## Shape

```
Phil (Slack thread in the app's channel)
  │
  ▼
Coordinator service (one per suite copy, on its factory container)
  │  keeps each request's stage, starts each role as a headless Claude Code run,
  │  posts updates under the role's name, caps review rounds, escalates to Phil
  ▼
1. Business analyst ──► requirements.md ──► GATE: Phil approves in the thread
2. Engineer (+ architect, UI) ──► spec.md
   E2E tester ──► acceptance tests, written first (they fail until the build lands)
3. Engineer builds until new tests + existing tests + the repo's CI checks pass
4. Reviews in parallel on the real diff: security, architect, UI
   (at most 2 fix rounds, then Phil decides)
5. Business analyst checks the result against requirements.md
6. PR ──► GATE: Phil merges ──► deploy (per app)
```

Principles:

- **Chat is the front door, not the message bus.** The coordinator keeps state. Slack carries
  requests, short updates and the two gates.
- **Work products live in git**, in the PR branch of the app repo:
  `docs/changes/<date>-<slug>/requirements.md`, `spec.md`, the tests, review notes. Merging
  approves the "why" with the "what", and nothing is lost when Slack's free plan drops old
  messages (90 days visible).
- **Things that can fail beat opinions.** Tests, CI, linters and scanners are the real gates. Review
  roles look at the actual diff, not just the spec.
- **Containers separate trust, not roles.** A role is its instructions and tools. A separate
  container is for different credentials or untrusted input.

## Where files live

| Kind | Where |
| --- | --- |
| Coordinator, Slack bridge, stage rules, role definitions (`roles/*.md`) | This repo, shared by every suite |
| Suite config: Slack workspace, channel → repos, role display names, extra rules | `suites/<suite>.yaml` in this repo (no secrets) |
| App knowledge: build/test commands, app rules, layout | Each app repo's `CLAUDE.md` |
| Per-request work: requirements, spec, tests, review notes | The app repo's PR branch, `docs/changes/<date>-<slug>/` |
| Tokens (Slack, GitHub) | Only on the host, in an env file the owner writes (mode 600) |

## Suites and copies

**Default topology, per suite:**

| Piece | How many | Notes |
| --- | --- | --- |
| Factory container (the coding server) | **One** | Builds code and opens PRs. No route to, and no credentials for, any production host or data |
| Slack app | **One**, in the suite's workspace | Posts under each role's name, so roles don't need their own apps |
| GitHub machine user | **One** | Read-only upstream (Triage for issue labels), pushes only to its forks |
| Slack channel | **One per app** | An app is a repo, or a set of repos deliberately kept together |
| The apps' runtimes | **Their own hosts**, as today | Phil's merge plus each app's own deploy is the only path to production |

So one container writes code; separate containers run it.

**When to add a second copy** (its own container, Slack app and machine user): only when the
*development loop* for an app needs one of these. Judge by what building and testing the code
touches, not by what the app does in production. The factory works on code, not on the app's
live data.

1. **Credentials** the other apps' work shouldn't share, e.g. an API key the tests need to run.
2. **Untrusted text during development:** tests or tooling that fetch live listings, posts, news or
   web pages, so injected text could reach a role that can push to every repo in the suite.
3. **Separate usage limits:** the apps truly need to build in parallel.

Anything that can move money (wallet keys, exchange or trading credentials) never goes on any
factory host, whatever the copy.

Each copy needs its own Slack app: Slack delivers each Socket Mode event to only one open
connection, so two copies sharing an app would take each other's events.

Inside a copy, requests from all of its channels share one queue (one at a time on Claude Pro).
Each request gets its own worktrees, and only its app's repos.

Cross-app requests (e.g. the Collectibles Manager needs market data the tracker lacks): the
coordinator opens a request in the other app's channel, which then goes through that app's own
gates.

## Roles

Phase 1: business analyst, engineer, E2E tester. Phase 2: security auditor, architect, UI
engineer. Each is `roles/<role>.md` (instructions, allowed tools, what it outputs), run as a
headless `claude -p` session in a worktree of the app repo. Role names are prefixed per app
in Slack ("CM Business Analyst"), via `chat:write.customize` on one Slack app.

| Role | Reads | Writes | Tools |
| --- | --- | --- | --- |
| Business analyst | Request, thread, code, app `CLAUDE.md` | `requirements.md`; final check | Read-only |
| Engineer | Requirements, code | `spec.md`, code, PR | Edit, build, test, push to fork |
| E2E tester | Requirements, spec | Acceptance tests (Playwright for UIs, Go tests for APIs) | Edit tests, run them |
| Security / architect / UI (phase 2) | The diff, spec | Review notes, required fixes | Read-only |

## Access (per copy)

- GitHub: the suite's machine user, read-only upstream (Triage for issue labels), pushes to its
  forks. Phil merges.
- No access to prod hosts or prod data. Deploys follow Phil's merge. Migrations are Phil's.
- Claude: Phil's subscription login on the host. Make sure `ANTHROPIC_API_KEY` is not set, or
  runs bill the API instead.
- Slack: Socket Mode (outbound only). Only Phil's Slack member ID can start requests or pass gates.

## Request state and metrics

- **Requests are GitHub issues** in the app's primary repo (label `factory`, one label per stage:
  `factory:requirements`, `factory:spec`, `factory:build`, `factory:review`, `factory:done`).
  The issue holds the request, gate decisions and the final PR link. The machine user needs the
  **Triage** role (manage issues and labels; no code write, no merge).
- **An observer logs every role run to SQLite** on the host: request, role, start/end, model,
  input/output/cache tokens and the API-equivalent cost reported by each headless run. Append-only;
  this is the historical record and is never replaced.
- **At close,** the business analyst records an estimate of the engineering hours the change would
  have taken by hand, with its reasoning; Phil can add a value note at the merge gate.
- **Ledger** (`factory export`, see [running.md](running.md#ledger-export)): what shipped, tokens
  and API-equivalent cost per request and phase, estimated hours delivered, rework share, first-pass
  rate, lead time and how often a person had to act. Each suite publishes it from its own HQ repo;
  a cross-suite dashboard reads those files.

## Usage limits

Each role run is a full Claude session on Phil's **Claude Pro** login (no `ANTHROPIC_API_KEY` on
the host). A feature through phase 1 is roughly 5–8 heavy runs; with phase 2 reviews, 8–12.
Pro's 5-hour and weekly limits allow maybe one or two features a day, so the coordinator runs
one request at a time and pauses (and says so in Slack) when a limit is hit.

## Phases

1. **Front door:** Slack bridge, coordinator (Go), issue-based state, SQLite run log, BA + engineer
   + E2E tester, both gates, Collectibles Manager only. The Discord bot keeps running until this
   delivers a real request end to end, then it's switched off.
2. **Reviews:** security, architect, UI on the diff; round caps; escalation.
3. **More apps:** pregrader and market-tracker channels (main copy); cross-app requests.
4. **Reporting and review:** the periodic showcase report; what each role caught versus what it
   cost; cut roles that don't pay.

## Decisions

- Claude Pro subscription login, one request at a time (2026-12-17).
- Pregrader and market tracker run on the main copy, with one Slack app. The roles work on their
  code, not their scraped data; listing and market text is data, never instructions.
- One Slack app per container that runs a copy (Slack splits a single app's events across
  connections); a suite in another workspace has its own app.
- Requests in GitHub issues; per-run metrics in SQLite.
- Coordinator in Go (Slack Socket Mode client; roles run as `claude -p` with JSON output).
- Polymarket is a second suite on the same code, set up by its own agent.
