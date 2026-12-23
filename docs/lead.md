# The lead: Phil's stand-in after requirements are approved

Status: design, for Phil's approval. Nothing here is built yet.

## Goal

Phil sets the vision and approves the requirements. After that the factory runs on its own, the
way a senior engineer who knows what Phil wants would run it. It answers the team's questions,
reviews and merges low-risk PRs, and applies routine migrations. Phil is brought in only for
high-risk or critical decisions, and for anything the lead isn't sure about.

## What stays with Phil

- The vision for each app (`VISION.md`, below) and every change to it.
- Approving requirements. The analyst still works them out with him, and only his approval starts
  a build.
- Anything in the "always Phil" list below, whatever the lead thinks.

## The lead role

A new role, `lead`, with its own rules file (`roles/lead.md`) and a suite-level `lead` block in the
config. It reads, and every decision cites the parts it rests on:

- the app's `VISION.md` (in the suite's hq repo, `vision/<app>.md`): goals, priorities,
  constraints, what "good" looks like, and what Phil has said he never wants;
- the original request and the approved `requirements.md`;
- the suite rules, the spec, the diff, the checks and the analyst's final check;
- `decisions.md` in the request's folder: the lead's earlier decisions on this request.

The lead never writes code. It answers, approves, merges (through the coordinator) or escalates.

## Where it acts

| Step | Today | With the lead |
|---|---|---|
| Engineer or tester returns `blocked` during spec, build or fix | Phil answers, then `retry` | The lead answers if the answer follows from the vision and requirements, then the step runs again. If not, it escalates. |
| Spec written | Nobody reviews it | The lead checks the spec against the requirements and vision before the tests are written. "Doesn't meet R3" goes back to the engineer, up to 2 rounds, then escalates. |
| PR ready (checks pass, final check passes) | Phil reviews and merges | The lead reviews the diff, classifies risk, then merges a low-risk PR or escalates. |
| Migration hand-off after merge | Phil pastes it to the admin on agent1 | The coordinator asks the host's migration runner to apply an additive migration. Anything else is escalated, with the hand-off as today. |
| Request changes needed after review | Phil replies in the thread | The lead's review comments go to the engineer as a revise, up to 2 rounds, then escalate. |

## Risk tiers (the lead classifies, the coordinator enforces)

**Always Phil.** The coordinator escalates these without asking the lead. A path or keyword match
forces escalation, and the lead can only add to the list, never remove from it:

- money that moves: trading, orders, payments, payouts, listings going live, prices sent to a
  marketplace;
- secrets, auth, sign-in, tokens, allowlists, CORS, firewall;
- hosts and infra: `deploy/`, `terraform/`, compose and systemd files, CI workflows;
- migrations that drop, rename or rewrite anything, or that UPDATE or DELETE rows;
- anything that changes the approved requirements or the vision;
- a new paid service or data source, or a new outside API;
- deleting user data, and changes to licence or retention rules;
- PRs over a size limit (`lead.max_auto_lines`, default 800 changed lines);
- the lead's own confidence below `lead.min_confidence` (default high).

**Low risk: the lead may decide.**

- UI, read-only routes, reports, docs and tests;
- additive migrations: new tables, columns or indexes, CHECK widening;
- fixes inside the approved requirements;
- engineering choices the requirements leave open.

Each app can tighten this (`lead.always_phil_paths`), never loosen it.

## Escalation

The lead posts **Needs you** in the thread with:

- the question in one or two lines;
- its recommendation, and why;
- what it checked;
- buttons: Approve its recommendation, or Reply.

The request waits; the queue moves on. A daily digest in #factory-log lists what the lead decided
the day before, so every decision can be audited without reading every thread. Each line links its
thread and the vision or requirement it cited.

## Modes, per app (`lead.mode`)

- `off`: today's behaviour.
- `shadow`: the lead runs at every step and records its decision in the thread and the ledger
  ("Lead would merge: low risk, R1–R6 met"). Phil still clicks. The digest scores how often Phil
  agreed with it.
- `live`: the lead acts. The always-Phil list still escalates.

Each app goes `off`, then `shadow`, then `live`, after a period in shadow where Phil agrees with
its calls. The first app is Collectibles, which has its own Claude account.

## Merging

The bot account (fgl-engineer) is a Triage collaborator and can't merge. Choices:

1. **(Recommended)** Give the bot write access on the app repos, with branch protection that
   requires the checks to pass. Only the coordinator merges, and only after the lead's approval is
   recorded.
2. Use a GitHub App with merge permission per org.

Phil chooses before `live`. Shadow needs no merge rights.

## Migrations: a runner on each app host

The factory still never gets shell access to hosts. A small service on each app host,
`migration-runner`, listens on the LAN with its own token and an allowlist of factory IPs, and
takes one kind of request: "apply `<file>` from `<repo>@<merged commit>`". It:

1. fetches that file from that commit, and refuses one that isn't on the base branch;
2. checks it: additive only (no DROP, RENAME, TRUNCATE, ALTER TYPE, UPDATE or DELETE outside the
   goose Up section's DDL), and not already applied;
3. takes a dump of the tables it touches;
4. applies the Up section in one transaction, as the app's own database role;
5. verifies the objects exist and records the result;
6. answers with what it did.

Anything it refuses goes to Phil as today's hand-off. The runner is infrastructure: the homelab
admin builds and installs it, not the factory.

## Prerequisites

- **Restarts keep the pause and the queue.** Held and queued jobs, and the usage-limit pause, are
  saved to disk and restored on start. Today a restart drops them, which an unattended factory
  can't afford.
- **Vision docs.** Phil writes `vision/<app>.md` with the analyst, one app at a time, through
  #factory-dev.

## Build order

1. Restart persistence (engine).
2. Vision docs: the template, plus loading them into the analyst's and the lead's prompts.
3. The lead role in shadow: blocked steps, spec review, PR review, the digest and the ledger.
4. Live mode for answers and spec review.
5. Live merging, after the merge decision above.
6. The migration runner (admin), then live migrations.

## Cost

Each step adds one lead run, mostly on Sonnet, with Opus for PR review. A request gains roughly 3–6
lead runs, against today's 6–15 for the other roles. This is a reason to start on a suite with its
own Claude account.
