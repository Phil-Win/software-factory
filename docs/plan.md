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
Coordinator service (one per trust zone, e.g. CT 138)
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

One codebase, one config per suite. Each suite has its own Slack workspace. Inside a suite, each
app (a repo or an intentionally separated set of repos) gets its own channel.

Collectibles suite (first config):

| Channel | Repos | Copy |
| --- | --- | --- |
| #collectibles-manager | fg-collect-core, fg-collect-admin | Main (CT 138) |
| #pregrader | the pregrader's repos | Main, unless it handles untrusted outside content |
| #market-tracker | the tracker's repos | Tracker copy: own container, own machine user, no access to other repos (it reads scraped pages) |
| #factory-log | none | Start, stop, errors |

Polymarket can be a second suite: its own workspace, container(s), machine user and
`suites/polymarket.yaml`, on the same code. Its owner adds that config.

Cross-app requests (e.g. the Collectibles Manager needs market data the tracker lacks): the
coordinator opens a request in the other app's channel, which then goes through that app's
own gates.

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

## Access (main copy, CT 138)

- GitHub: machine user `fgl-cm-engineer`, read-only upstream, pushes to its forks (the same
  setup the Discord bot uses). Phil merges.
- No access to prod hosts or prod data. Deploys follow Phil's merge. Migrations are Phil's.
- Claude: Phil's subscription login on the host. Make sure `ANTHROPIC_API_KEY` is not set, or
  runs bill the API instead.
- Slack: Socket Mode (outbound only). Only Phil's Slack member ID can start requests or pass gates.

## Usage limits

Each role run is a full Claude session. A feature through phase 1 is roughly 5–8 heavy runs;
with phase 2 reviews, 8–12. Pro's 5-hour and weekly limits allow maybe one or two features a day.
Options: stay on Pro and run one request at a time; move to Max; or use an API key (metered).
The coordinator runs one request at a time by default (configurable).

## Phases

1. **Front door:** Slack bridge, coordinator, request state, BA + engineer + E2E tester, both
   gates, Collectibles Manager only. The Discord bot keeps running until this delivers a real
   request end to end, then it's switched off.
2. **Reviews:** security, architect, UI on the diff; round caps; escalation.
3. **More apps:** pregrader channel; tracker copy in its own container; cross-app requests.
4. **Review:** what each role caught versus what it cost; cut roles that don't pay.

## Open decisions

- [ ] Pro, Max or API key once phase 2 runs.
- [ ] Does the pregrader handle untrusted outside content (own copy) or not (main copy)?
- [ ] Where request state lives: SQLite on the host (proposed) or GitHub issues.
- [ ] Coordinator language: TypeScript with Slack's Bolt and the Claude Agent SDK (proposed), or Go.
