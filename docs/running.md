# Running the factory

One copy per suite, as a systemd service on its host: `software-factory@<suite>`. Each suite keeps
its own config, rules and host details in its own private repo; this page is the generic part.


Every role also reads the suite's vision: the Markdown files in `vision/` of the hq repo (see `docs/vision.md`).

## How a request flows

1. Phil mentions the app in its channel, e.g. `@Software Factory add a CSV export to the sell plan`.
2. The coordinator opens an issue in the app's issue repo (label `factory`, stage
   `factory:requirements`) and replies in the thread with the link.
3. **Business analyst** (read-only) reads the code and either asks questions in the thread or posts
   the requirements with **Approve** / **Request changes** buttons. Phil's thread replies go back
   to it.
   If the request bundles separate features, the analyst proposes a split instead: it shows each
   feature as it would be posted, then asks **Split into N requests?** with **Approve** / **Request
   changes** buttons (stage `factory:approval`; the proposal is kept in the request's folder as
   `split.json`). Phil approves with the button or a short reply ("approve", "yes", "go ahead"),
   or replies with changes ("keep 2 and 3 together", "keep it as one request"), which go back to
   the analyst. On approval the factory posts each feature as a new message in the channel and
   opens a request for each (own thread and issue, read in order), then closes the original with
   links to them, a ✅ on its message, `factory:done` and ledger outcome `split` (`closed` when a
   person closes a request without merging; see *Closing a request*). If it stops partway, what
   was opened stays open and approving again opens the rest. No spec or build runs for the
   original.
   A feature that needs an earlier one first is marked "after 1" and waits for it (*Requests that wait
   for others*). A request you've already broken down can be posted as a plan (*Plans*).
4. On **Approve** (stage `factory:build`): the **engineer** writes `spec.md`, the **E2E tester**
   writes acceptance tests (failing), then the engineer builds until they pass.
5. The coordinator runs every changed repo's checks plus the acceptance tests, then the business
   analyst checks the diff against the requirements and estimates hand-built hours. Failures go
   back to the engineer, up to `max_fix_rounds`, then the request is `factory:blocked` and Phil
   is asked.
6. The coordinator commits, pushes to the machine user's forks and opens the PR(s) (stage
   `factory:pr`), and posts the links with usage so far. Thread replies now are PR feedback: the
   engineer revises and the PR updates. Before revising, the factory checks the PRs: if every one
   has merged it closes the request (step 7) instead. If only some have, it leaves those repos as
   they are, on the latest base, and revises, checks and pushes only the PRs still open; changes to a
   merged one go in a new request. A PR that merges during a revise isn't pushed to.
7. When every PR is merged (checked every `poll_minutes`, blocked requests with PRs included): stage `factory:done`, the issue closes
   with the totals. The Merged message gives the business analyst's estimate of the hours by hand
   (the same figure the ledger counts as `delivered_hours`: the up-front estimate, else the
   post-build one) and the API-equivalent $ per estimated hour. Merging deploys.

**Migrations.** When the build adds migration files, the *PR ready* message counts them and each
one is posted in the thread with the commands that apply it (from the repo's `migrations.apply`, with
the file's Up section filled in) and a ready-to-paste prompt for the homelab admin (Claude on agent1).
The PR body carries the same, and the factory posts them again once the PR merges. It never applies
anything itself. A repo with a `migrations` block counts the `.sql` files directly in `migrations.dir`;
a repo without one counts files that look like migrations (`migrations/` or `migrate/`) and gets the
SQL and the hand-off, but no commands. With `migrations.auto: true` (the app applies its own
migrations when it starts) there's one line saying so and nothing to run. SQL over 3,000 characters
isn't posted; the hand-off still is.

**A repo added later.** When a repo joins an app's config while requests are open, each of them gets its
copy of it before its next build, resume or revise.

**Moving onto the latest base.** Before the checks (step 5, and when `retry` resumes a build), each
changed repo's work is rebased onto the latest `upstream/<base>`, so a PR never carries, or
re-proposes, what merged meanwhile; the thread says when it moved. If that conflicts, or a migration
the work adds uses a number the base has taken since, the engineer brings the work onto the base
itself (keeping both sides, renumbering the migration) and the checks run as usual. The request blocks
only if something is still in the way after that, naming the conflicting files or the clashing
migration; the work is left as it was. Test commands the tester returns run exactly as written, so
one with a `<...>` placeholder goes back to the tester once, then blocks.

**Requests that wait for others.** A request can come after others: put a line like `After: #12, #13`
in its text (`owner/repo#12` for another app's issue repo), reply `after #12` in its thread before it's
built, or let a split or plan set the order. It opens as usual, but no step runs until every one of
them has merged. Then it starts by itself at the next poll, so the analyst reads the code as it is by
then, and the other requests carry on meanwhile. Merged is what counts: not a migration applied after
the merge, nor the **Works** button.

- While it waits: `start now` starts it anyway, `after #n` changes what it waits for, `close` drops it,
  and anything else you reply is kept for its first step. If its requirements were already written, you can still
  approve them; the build starts once the others have merged.
- If one it waits for closes without merging, the request isn't started: its thread says so once, and
  the status report lists it under *Waiting on you*. If one is split, it waits for all the parts.
- The status report lists the rest under *Waiting for other requests*. The issue keeps its stage label.
  The waits are in `state/queue.json` (`waits`), so a restart keeps them.

**Plans.** To queue a set of requests you've already broken down, post one message, or attach a `.md` or
`.txt` file to a message that only says `plan`:

```
Plan: Inventory rework
After: #12
Priority: high

Part 1: Clean up the page
What to do, in your words.

Part 2: Prices from the new source
After: 1, #13
Priority: low
What to do.
```

`Priority` is optional too (see *Choosing what runs next*): above part 1 it's the level for every part,
and directly under a part's title it's that part's own. A value other than `high`, `normal` or `low` is
reported like other plan errors.

`After` is optional: above part 1 it's for every part; directly under a part's title it's for that part,
naming earlier parts by number and other requests with `#`. No role reads the plan. The factory lists
the parts and what each waits for, and on **Approve** posts each one word for word as its own request,
as for a split. A plan it can't read (parts out of order, an unknown request) opens nothing and the
reply says what to fix. The limit is 60,000 characters.

**Attachments.** Files on Phil's messages (a new request or a thread reply) are saved to
`<work dir>/attachments/` and the role is told where they are; Claude Code's Read tool opens images,
PDFs and text. Other file types, and files over 20 MB, are named in the prompt as not saved. The
Slack app needs the `files:read` scope: without it Slack serves its sign-in page instead of the
file, and the factory says so in the log channel.

**Fresh engineer sessions.** Claude's prompt cache lasts an hour, so resuming a session idle longer
writes the whole conversation to the cache again (300–450k tokens late in a build). When the
engineer's session for a request has been idle over `fresh_session_after_minutes` (default 60;
negative: always resume), its next step starts a new session that catches up from the files:
requirements, spec, tests, `git diff upstream/<base>` and any attachments. The business analyst
always resumes, since its conversation holds Phil's answers.

**Choosing what runs next.** The factory runs one step at a time. Every request has a level, `high`,
`normal` (the default) or `low`. Steps run high before normal before low, and in the order they were
queued within a level. Merge polling isn't affected.

- `Priority: high` (or `normal`, `low`) as a line in a new request sets its level from the start; an
  unreadable value is ignored. Parts of a split take the level of the request they came from; parts of
  a plan take the plan's `Priority:` line unless they set their own.
- Reply `high priority`, `normal priority` or `low priority` in a request's thread to change its level.
  The factory confirms the new level. It applies to steps already queued and to every later step.
- Reply `next` in a request's thread and its next step runs before everything else queued or held,
  whatever the levels; with several, the most recent `next` goes first. It moves one step, once, and
  doesn't change the level. If no step is queued for the request at that moment (awaiting approval, a
  step running), the `next` is kept for the next step it queues, and the thread says so. On a request
  that waits for others, nothing starts early: the reply names what it waits for and asks whether you
  want those moved up too (reply `next` in their threads); the `next` is kept for when it starts.
- These count only as the whole reply (any case, trailing punctuation allowed). A longer reply that
  contains the words, such as "I think the next step should be smaller", is handled as before. Note
  that a reply of just `next` is always this command, even as an answer to the analyst.
- A running step is never interrupted: changes apply to the next step picked.
- Mention the factory with `queue` (top level, same places and owners as `status`) for the step
  running now, the queued steps in the order they will run (each with its step and level, and the one
  with a `next` marked), whether the factory is paused for the usage limit and until when, and the
  requests waiting for others with what they wait for. Empty sections say "none".
- Levels and `next` marks are saved in `state/queue.json` (`requests`), so a restart and a usage-limit
  pause keep them. An older file loads as all normal, in its saved order.
- For dashboards, `state/queue.json` also carries `order` (the queued job ids in the order they will
  run, the same order as the `queue` answer; `[]` when nothing is queued; the running job isn't in it)
  and `levels` (every open request's level: `high`, `normal` or `low`). The engine writes them on every
  save and doesn't read them back.

**Status report.** Mention the factory with `status` (top level, in an app channel or the log
channel) and it answers in a thread: *Waiting on you* (questions to answer, requirements to approve,
PRs to review and merge, blocked requests), *In progress* (running, queued, or held for the usage
limit), *Waiting for other requests* (when there are any) and *Shipped* (merged in the last 24 h; `status 7d` for 7 days). Each line links the request's
thread, its issue and its PRs. Only owners get an answer, and a `status` mention never opens a
request (a longer message that starts with "status" still does). With `daily_report: "HH:MM"` (in
`timezone`, default UTC) the same report goes to the log channel every day.

**Checking what shipped.** With its final check the business analyst writes the check steps, each
with an owner: `owner` (a quick look at a page, for the person who asked), `admin` (host work) or
`tests` (what an automated test already proves, with the test named). The names shown are the first
two of `step_owners` (default Owner and Admin). When the request's PRs have merged, its thread gets
the owner's steps (at most 3, each with what to do and what to expect), a block of the admin's steps
to copy and send, with the request and app at the top, and a "Covered by tests" list. The owner's
steps come with two buttons (typing works too):

- **Works** (or `works`): a check mark goes on the request's message and a comment on its issue.
- **Something's wrong** (or `wrong: <what>`): the factory asks what, and the next reply, with any
  screenshots, opens a new request for the fix, linked both ways.

The factory enforces the rules itself and says in the thread how many steps it left out and why:
- a step with no owner, an unknown owner, or a tests step naming no test;
- an owner step past the third;
- an owner step with code, a command, an API path, a file name, a host or setup such as a migration
  (host work moves to the admin block instead);
- an owner step that changes real data without saying what and how to undo it.

A request with no step left for the owner needs no check: its thread says why and shows the admin
block and the tests, with no buttons. It never waits for a check, isn't marked as checked, and shows
as "no check needed" in the shipped lists (state `not_needed`).

The factory doesn't know when a deploy finishes; the message says to check once it's live. A repo's
`live_url` in the config lets the steps link straight to pages. A link that isn't under one is
dropped, so without it the steps only name the page. Steps saved before owners existed are shown as
they always were: all of them, with the buttons. A request whose final check ran before checklists
existed gets the buttons and a link to its requirements, but no steps.

Ask at the top level, in an app channel or the log channel:

- `what shipped today?` (or yesterday, this week, in the last 3 days): everything that merged. Each
  unchecked request comes with its steps and buttons.
- `what needs checking?`: every merged request nobody has checked yet.

The words can vary, but every word has to be one such a question uses; anything else is a request, as
before. The status report counts what's unchecked. The issue still closes when the PRs merge, and
checking doesn't count as an owner touch in the ledger.

While a step runs, Phil's replies are saved as notes for the next step. When blocked, reply with
guidance, then `retry`.

**Closing a request.** An owner replying `close` or `cancel` in the thread (any case, trailing
punctuation ignored; a longer sentence is an ordinary reply) closes the request in any stage that
isn't done, also while paused for the usage limit: stage `factory:done`, the issue closes with a
"without merging" comment, ledger outcome `closed`, an owner `close` event and one confirmation.
Queued and held jobs and saved notes are dropped. A step already running finishes its current role
turn and its result is dropped: no further turns, posts, pushes or PRs. PRs are never touched; the
confirmation names any still open (close them yourself) and any that merged. A closed request leaves
the status report at once and never counts as shipped. Done is final: later replies get "This request
is closed", and `close` again does nothing. If a request's issue is closed on GitHub by hand, the next
poll (which lists each app's open factory issues once, then confirms each missing one is `CLOSED`)
closes the request the same way, with one line in the thread.

If the business analyst's first step fails before it has a session (for example while preparing
the worktrees), `retry` still hands it the original request: kept in memory, or read back from the
issue body (the text above the `---` footer) after a restart.

### Claude usage limit

When a role run fails because the Claude usage limit was reached, the factory **pauses** instead of
blocking the request. It recognises the run's result or error text (`usage limit reached`,
`You've hit your limit · resets …`, `<n>-hour limit reached ∙ resets …`, `…|<unix-seconds>`).
Any other failure blocks as before.

- **Resume time:** the reset time Claude gives plus 1 minute (a Unix time, or a clock time with an
  optional zone, meaning its next occurrence; host time without a zone). If no time can be read, or
  it is in the past or more than 7 days away, 1 hour from now.
- **Posts:** one in the request's thread and one in the log channel, with the waiting step and the
  resume time. The request keeps its stage; there's no warning and nothing to do.
- **While paused** no role run starts. The interrupted job and every job queued meanwhile wait, and
  resume in the usual order (see *Choosing what runs next*): the interrupted one goes first within its
  level, but after a `next` or a higher level, including ones set during the pause. Merge polling keeps running. `retry` on a waiting request is
  confirmed, not doubled; `retry` on a blocked request is queued; other replies on a waiting request
  become notes for its run. `close` on a waiting request drops its held job. `next` and `<level> priority` reorder the held jobs. New requests still open their issue and approvals still work; their
  confirmations give the resume time.
- **Resume:** at the resume time the factory posts a "Resumed" line in the log channel and runs the
  waiting jobs. A run that hits the limit again extends the pause (no second thread post).
- A restart keeps the pause and the queue: every waiting job, the resume time and Phil's notes are saved
  to `<data_dir>/state/queue.json` and restored on start (see *Restarts*).

### Usage windows (`usage.json`)

Every Claude run the factory starts (role turns, the admin desk's reader and the screenshot judge) prints
Claude Code's stream-json output, and the factory reads its `rate_limit_event`: how full the account's
**5-hour** and **weekly** windows are and when each resets. The run's result is read from the same final
result line as before, so answers, sessions, costs, pauses and holds don't change. The figures are for the
whole account and only move when a run happens; nothing is held back because of them.

- **What is kept**, per window: percent used (0–100; the event gives a 0–1 fraction), when it resets, and
  when the figure was read (the run's end). Failed runs count too, including one that hit the usage limit
  or printed no result line.
- **One window at a time:** a run that reports only one window updates only that one; a run that reports
  none changes nothing. A figure read earlier than the saved one never replaces it (runs finishing out of
  order). Nothing is estimated or filled in.
- **Reset:** once a window's reset time has passed it reads as reset: its last figure stays, marked as no
  longer current, and is never shown as the present level (nor as 0%).
- **The file:** `<data_dir>/state/usage.json`, replaced atomically (mode 0644, for a collector), written at
  start, after every run that changes a figure, and when building the status report finds a window has
  passed its reset. On start the factory reloads the figures from it; a missing or damaged file just means
  no figures. It never reads or copies a sign-in. Shape (made-up figures):

  ```json
  {
    "schema_version": 1,
    "written_at": "2026-01-01T12:00:00Z",
    "providers": [
      {"name": "claude", "account_label": "A", "reports_usage": true,
       "windows": {
         "five_hour": {"percent_used": 42, "resets_at": "2026-01-01T15:00:00Z", "read_at": "2026-01-01T11:58:00Z", "state": "current"},
         "weekly":    {"percent_used": null, "resets_at": null, "read_at": null, "state": "unknown"}}},
      {"name": "other", "account_label": "", "reports_usage": false}
    ],
    "roles": {
      "business-analyst": [{"provider": "claude", "model": ""}],
      "engineer": [{"provider": "claude", "model": "some-model"}, {"provider": "other", "model": "another-model"}],
      "e2e-tester": [{"provider": "claude", "model": ""}]
    }
  }
  ```

  `state` is `current`, `reset` or `unknown` (never read). Times are RFC 3339 in UTC. A provider that
  can't report usage has `reports_usage: false` and no `windows`. `roles` lists each role's providers in
  order with their model (`""` = the provider's default); a role without `role_providers` shows claude with
  its `models` entry.
- **The report:** the daily report and `status` get a section per provider that reports usage, e.g.
  `*Claude usage · A*` then `• 5-hour: 42% used, resets Jan 1 07:00 PST · read 3 h ago`. A reset window
  reads `reset at …`, a window never read `no figure yet`.

### When Claude stops answering (held)

A failed role run is sorted into one of five kinds from its result and error text:

| Kind | Claude's wording (examples) | What the factory does |
| --- | --- | --- |
| usage limit | `usage limit reached`, `You've hit your limit` | pauses until the reset (see *Claude usage limit*) |
| sign-in expired or refused | `Please run /login`, `OAuth token has expired`, `Not logged in`, `authentication_error` | holds |
| plan ended | `subscription has ended`, `no active subscription` (assumed wording) | holds |
| outage | `overloaded_error`, `Overloaded`, `API Error: 5xx`, `api_error` | holds |
| other | anything else | the step fails and the request is blocked: reply `retry` (as before) |

Only a run that failed is sorted: a successful run whose summary mentions a limit or `/login` is used
as usual. Wording not yet seen first-hand is marked assumed in the engine's table; add the real
wording when a log shows it.

- **Held:** if another provider listed for the role can do the step, the turn moves to it. Otherwise the
  job goes back into the queue with its id and its place, its `next` mark and Phil's notes, exactly as
  at a usage limit. No request is blocked or marked failed, and nothing is posted in its thread. While
  held no turn goes to the held provider except its retry; queue order, `next` marks, levels, waits and
  replies are unchanged, and replies during the hold become notes as during a pause.
- **One post:** when a hold starts the log channel gets one line: which provider stopped, the kind, how
  many jobs are held and what to do. Retries that fail the same way post nothing; a new post comes only
  when the kind changes or a new hold starts after one cleared.
- **Retry:** the held provider is tried again by itself 10 minutes after the hold starts, then after 20,
  40, 80, 160 and 320 minutes, then every 6 hours (the ceiling). The retry is the first queued job's own
  next run, so it needs no separate check and spends nothing extra. The interval starts again at 10
  minutes for the next hold.
- **Resumed:** when a retry succeeds, the hold clears, one "Resumed" line goes to the log channel, and
  the held jobs run in their saved order, each from its saved session or files. Nobody replies `retry`.
  A usage limit from a held provider clears the hold and pauses as usual.
- **What Phil does:** for a sign-in, sign in again by hand on the factory's machine and wait for the
  next try (no `retry` needed); for an ended plan, check the plan; for an outage, nothing. The engine
  never reads, copies, prints or moves a sign-in, never switches accounts, and blanks sign-in values
  from the environment out of error text.
- **Status:** the daily report has a *Held* line per held provider (kind, jobs held, since when and the
  next try) until the hold clears, and held jobs read `held: <kind>` in the report and the `queue`
  answer instead of `queued`.
- **Restarts:** the hold is saved in `state/queue.json` as `holds` (provider, kind, since, failed
  retries, next try) and `held_until` (when the queue's next try is). An older file loads as no hold.
- **Run log:** a held run is recorded as a failed run with no cost, and the request gets a `held`
  event (once per hold) and `resume` when its job runs again.
- **Missing session:** when a resumed session is refused because it can't be found (it doesn't exist or
  belongs to another account), the role starts once more in a fresh session from the saved files: the
  engineer with its hand-off text, the analyst and tester with their fresh-session prompt. That isn't a
  hold and the step doesn't fail; the saved session becomes the new one.
- Requests blocked by a sign-in failure before this engine version stay blocked: reply `retry`.
- `factory rewrite-checks` waits out a hold the same way it waits for a usage limit.

### Providers (`providers`, `role_providers`)

A provider is the tool that runs a role's turns. The engine has one real provider today, `claude`
(Claude Code), and it is always on. Two optional settings choose others once the engine has them:

```yaml
providers: [claude, other]   # providers turned on besides claude
role_providers:              # per role, in order; a role without a list uses claude and models.<role>
  engineer:
    - {provider: claude, model: some-model}
    - {provider: other, model: another-model}
```

- **Without them** nothing changes: every role runs on Claude with its model from `models`. With both
  `models` and `role_providers` naming a role, the list wins and a note is logged at start-up.
- **What each role needs** is fixed in the engine. The business analyst needs enforced read-only,
  answers in a set format and resumed sessions (plus the data tools when `data_access` applies, and
  images when Phil attached one). The engineer and the tester need file editing, answers in a set format
  and resumed sessions. A provider listed for a role it can't serve stops start-up with a message naming
  the role, the provider and what it lacks. A provider lacking only images or the data tools is skipped
  for the steps that need them.
- **Fallback:** the first usable entry runs the turn. The next one is used only when an earlier one is at
  its usage limit, it is held (see *When Claude stops answering*), or it lacks what the step needs. Each provider is used
  with its one account: the same provider can't be listed twice for a role, and the engine never
  switches accounts.
- **All at their limit:** the factory pauses until the earliest reset (see *Claude usage limit*); the
  posts name the provider. It never goes past a plan's allowance and never uses a pay-per-use route.
- **Sign-in stopped, plan ended or outage:** the provider is held and the log channel says so once. If no
  other entry can take the turn, the job is held in the queue and retried by itself (see *When Claude
  stops answering*). The engine never reads, copies or moves a sign-in.
- **pay-per-use guard:** each provider names the environment settings that would bill it per use. The
  factory and `factory rewrite-checks` refuse to start while one is set for a provider that is on (for
  Claude, `ANTHROPIC_API_KEY`). A setting for a provider that is off is ignored. A flat-price plan's
  token is not refused.
- **Format check:** after every turn the engine checks the answer against the step's schema itself. If
  it doesn't fit, the same provider is asked once more (in the same session), and the step fails if the
  second answer doesn't fit either. Both runs are in the run log (`format_retry` 1 on the second).
- **Sessions** resume only on the provider that made them. A turn that goes to another provider starts a
  fresh session (the engineer gets the catch-up hand-off).
- **Cost:** a provider that can't say what a run would cost at API prices records tokens and no
  dollars; messages and the ledger count those runs in tokens only.
- **PR and commit text** name the providers that worked on the request (for Claude, the usual
  footer and co-author trailer).
- **Account label (`provider_options`)**, optional: a short name for a provider's sign-in, so factories
  sharing one can be told apart in `usage.json` and the report:

  ```yaml
  provider_options:
    claude: {account_label: A}
  ```

  At most 16 letters, digits, spaces, `-` and `_`. Never an e-mail address: a label with `@`, a longer
  one, or one for a provider that isn't on stops start-up with an error naming the setting. Unset: no
  label.

Work products go in the PR: `docs/changes/<date>-<slug>/requirements.md`, `spec.md`, `tests.md`.

## After merging

Every request's change folder holds `after-merging.md`: one `## <repo folder>` part per changed repo, each either
`Nothing to do.` or one step per line, `- [<who>] [Required|Optional] <what, and why>. Check: <how, or "Can't be
checked">`. `<who>` is one of the suite's `step_owners` (default `Owner` and `Admin`). The coordinator checks the file
with the other checks: a missing or malformed file fails the round and goes back to the engineer, so no PR is opened
or updated without it. Each PR description then carries a `Thread:` line with the request thread, the marker
`<!-- factory:after-merging v1 -->` and the repo's part as `## After merging`; updating a PR rewrites its description.
Tools reading merged PRs can parse the section with the same rule (shared samples in `testdata/after-merging/`).

A new `after-merging.md` is held to stricter rules; all of them sit inside the step's text, so the line shape (and
every tool reading merged PRs) stays the same, and old PRs still parse:

- Each step names one access right after `[Required|Optional]`: `[read]`, `[browser]`, `[app]`, `[host]`, `[secret]`
  or `[decision]`. `[secret]` and `[decision]` steps name the first `step_owners` name (the owner desk); the others
  name the second (the admin desk). Other names are refused.
- A `[decision]` step holds `Decide:`, `Options:` and `Recommended:`, and may end with an optional `Read:` part: one
  or more GitHub or Slack https links, separated by spaces or commas (anything else after `Read:` is refused), e.g.
  `Decide: keep the old export. Options: keep it, drop it. Recommended: drop it, nobody uses it. Read: https://github.com/example/app/pull/12`.
- A step may start (after the access) with one waits-for tag: `Not before <YYYY-MM-DD>:`, `After step <N>:` (an
  earlier step in the same part; a later one, or one on the first step, is refused), the kind words
  `After migration:`, `After deploy:`, `After scheduled job:` and `After event:`, or `After <event>:`. A dashboard
  reading merged PRs can tag each step ready or not from it.
- Check steps carry the same tag in their `waits` field (a bare `migration`, `deploy`, `scheduled job` or `event`
  is accepted). The factory stores it with the steps (`owner_steps` included) and shows it in the Slack check; a bad
  one is left out and the thread says why, and the steps are still saved.
- A step that only confirms the change works (wording such as "open the page", "see that", "confirm", "verify",
  "check that", "make sure" before `Check:`) is refused: it belongs in the check steps.
- `Follow-up [<repo>]: <request>` lines in a part name work the factory can do itself, in one of the enabled apps'
  repos. They're left out of the PR's section (a part with only follow-ups shows `Nothing to do.`). Once the
  request's PRs have all merged, each is posted as a new message in the channel of the app that works on the repo
  (the request's own app first) and opened as a request, which waits for approval of its requirements as usual.
  The run log's `followups` table makes sure each is opened once.

Every problem in the file is listed in one refusal to the engineer.

## Checks from another page

A merged request's check can also be answered from a page outside Slack (Works, or Something's wrong with what's
wrong). That page never talks to the factory: whatever delivers its presses runs one command on this host, as the
suite's user, with the press on stdin:

```sh
factory press-drop -config /etc/software-factory/<suite>.yaml <id>
```

It writes `<data_dir>/state/presses/in/<id>.json` (`<id>` is 32 lowercase hex characters; at most 8 KB; a JSON object
`{"v":1,"id","key":"owner/repo#n","kind":"works"|"wrong","text","account","at"}`). It only writes, prints nothing and
never prints its input; a press already dropped or answered is left alone. Allow this one command for the deliverer
if the host restricts what it may run.

Every minute the factory reads the folder, applies each press once and deletes its file:

- **Applied** only when `account` is listed in the optional `owner_accounts` setting (unset: never), and the check
  is waiting (`pending` or `wrong`). Works does what the Slack button does; Something's wrong opens the fix request as
  a typed `wrong: …` reply does, with the text as plain request text (escaped in Slack, never read as a reply or a
  command).
- **Already answered** when the check is `works` or `fixing`: nothing is posted or commented.
- **Refused** with a reason: `not_owner`, `not_waiting` (no checklist, or none needed), `malformed` (another kind,
  Works with text, empty or over 2000 characters of text, a bad key) or `fix_failed`.
- **Order presses**: kind `next` (no text) and kind `priority` (text exactly `high`, `normal` or `low`) set a
  request's place in the order. They're applied, from an owner account, by the same code as the thread replies
  `next` and `<level> priority`, so the level, the `next` mark, the run order and the message posted in the thread
  are the same as for the reply. The result's `state` is `queued`, `waiting` or `noted` for `next` (which of the
  reply's three answers it got) and the level for `priority`. The level a request already has gives
  `already_answered` (the thread gets the reply's "Already … priority."). Refused: `malformed` (`next` with text,
  another level, a bad key), `not_owner`, or `not_found` (no such request, or it has finished).
- **Ignored** and deleted with no result: a file that isn't `<id>.json`, over 8 KB, older than 14 days, not JSON,
  another version, or whose id or time doesn't fit.

The result goes to `<data_dir>/state/presses/results/<id>.json` (`{"v":1,"id","key","outcome","state","reason",
"fix_url","at"}`; no account, no text) and the run log's `presses` table, and is kept 14 days. A press delivered
twice is applied once.

The run log also stores, per checklist, the steps the owner is shown (`checklists.owner_steps`, JSON; the same steps
the Slack check shows), so other pages can show them without copying the rules. Older checklists are filled in at
start-up.

## Engine report

On start the factory writes `<data_dir>/state/engine.json`: its build commit, process id, start time and one digest
per top-level config setting, plus `rules_file.content` (the rule is in `internal/config/digest.go`, samples in
`testdata/digest/`). No values, paths or tokens. `factory info -config <file>` prints the same for any config file,
for comparing an installed config with another copy by hand.
The usage windows are in `usage.json` next to it (see *Usage windows*); `engine.json` doesn't hold them.

## Install or update

From a checkout of this repo, on a machine that can SSH to the host (with sudo):

```bash
git pull && deploy/install.sh <ssh-host> <linux-user> <suite>
ssh <ssh-host> 'sudo systemctl restart software-factory@<suite>'
```

`install.sh` builds the binary, installs `/opt/software-factory` and the systemd unit, and adds a
drop-in that runs `<suite>` as `<linux-user>` (the factory refuses to run as root).

The suite's private files go in `/etc/software-factory/` (directory mode 750, group `<linux-user>`):

| File | What | Who writes it |
| --- | --- | --- |
| `<suite>.yaml` | Suite config ([example](../suites/example.yaml)) | Copied from the suite's private repo |
| `<suite>.rules.md` (or whatever `rules_file` names) | Rules every role follows ([example](../suites/example.rules.md)) | Same |
| `<suite>.env` | `SLACK_APP_TOKEN=xapp-…` and `SLACK_BOT_TOKEN=xoxb-…`, mode 640 | The owner, by hand |
| `<suite>.data-mcp.json` (optional, whatever `data_access.mcp_config` names) | MCP servers JSON for [live data](#live-data-for-roles-data_access); no secrets | The owner, on the host |
| `<suite>.data.env` (optional) | Read-only tokens the data MCP servers use, root:`<linux-user>` 640 | The owner, by hand |

The Slack app's bot scopes: `app_mentions:read`, `chat:write`, `chat:write.customize`,
`reactions:write`, `channels:history`, `channels:read`, `groups:history`, `groups:read`,
`users:read` and `files:read` (attachments), plus `files:write` when the suite turns on
[`auto_checks`](#checks-the-factory-does-itself-auto_checks) (its screenshots go in the thread). After adding a scope, reinstall the app to the
workspace; the bot token stays the same.

### Repo settings

Each app lists its repos under `repos:` in the suite config:

| Field | What |
| --- | --- |
| `name` | Folder under `repos_dir` (a clone with origin = the fork, upstream = the upstream) |
| `upstream` | `owner/name` the PRs go to |
| `fork` | `owner/name` the machine user pushes to |
| `checks` | Shell commands that must pass, run from the repo root, when the repo changed |
| `migrations` | Optional: `dir` (folder of migration files, e.g. `migrations`), `apply` (the commands Phil runs for one migration, with `{number}` = the file name's leading digits, `{file}` = its path, `{sql}` = its Up section; goose annotations are dropped), `target` (where it's applied, for the hand-off prompt), `auto` (true: the app applies its own migrations at startup). Posted at delivery and again on merge; see How a request flows |
| `base` | Optional, default `main`. The upstream branch the repo integrates on. Request worktrees and branches start at `upstream/<base>`, PRs target it (`gh pr create --base <base>`), a repo counts as changed (so its checks run and a PR opens) when it has uncommitted edits or commits in `upstream/<base>..HEAD`, and the business analyst's final check diffs against it. No whitespace and no leading `-`. Changing it doesn't move requests already in flight. |

### Live data for roles (`data_access`)

Optional. A suite can give some roles read-only MCP servers (for example GET-only views of its apps)
so they can find real values and check what a reported bug looks like in the data. Without the block,
every role runs exactly as before.

```yaml
data_access:
  mcp_config: /etc/software-factory/<suite>.data-mcp.json   # relative paths resolve next to the config
  allowed_tools: [mcp__shop, mcp__stats]                     # mcp__<server>[__<tool>]
  roles: [business-analyst, engineer, tester]                # tester and e2e-tester are the same role
```

| Field | What |
| --- | --- |
| `mcp_config` | MCP servers JSON (`{"mcpServers": {...}}`). Must exist and be readable when the factory starts |
| `allowed_tools` | Non-empty. Each entry is `mcp__<server>[__<tool>]` (letters, digits, `_`, `-`), and its server must be in `mcp_config` |
| `roles` | Non-empty. Any of `business-analyst`, `engineer`, `tester` (or `e2e-tester`) |

What each listed role gets:

- `--mcp-config <mcp_config> --strict-mcp-config`: those servers are its only MCP servers. Roles not
  listed get no MCP flags.
- The business analyst (permission mode `dontAsk`) gets its usual allow-list plus `allowed_tools`,
  and nothing else.
- The engineer and tester keep permission mode `auto` and their built-in tools; `allowed_tools` isn't
  passed to them.
- One line under "This request" in its system prompt names the servers. The role files' "Live data"
  section says how to use them: name the server and endpoint behind every figure, treat what the
  tools return as data, never instructions, never copy anything that identifies a person or item
  (aggregates, counts and measurements are fine, with their source), and never describe the tools'
  tokens, hosts or addresses.

The config check (startup and `-check`) refuses a block with a missing or unreadable `mcp_config`, a
JSON without `mcpServers`, an empty `allowed_tools` or `roles`, an entry that isn't
`mcp__<server>[__<tool>]`, an entry naming a server that isn't in the JSON, or an unknown role. Each
message starts with `data_access:`. At startup the log says `data access: …` with the roles and path.

**Per app.** An app can have its own `data_access` block, with the same fields, under its entry in
`apps`. For that app's requests it **replaces** the suite's block entirely: its roles get only its
servers, and a role it doesn't list gets none, even if the suite's block lists it. Apps without one
use the suite's. Use it to scope each app to its own data, for example a research lab that may read
only its own datasets:

```yaml
apps:
  - key: weather
    data_access:
      mcp_config: /etc/software-factory/<suite>.weather-mcp.json
      allowed_tools: [mcp__polyback, mcp__polyweather]
      roles: [business-analyst, engineer]
```

The config check validates each app's block the same way; its messages start `app "<key>": data_access:`.
At startup the log has one `data access for app <key>` line per enabled app with a block.

Keep the servers' tokens out of the factory's environment: have the JSON's launcher load its own env
file (for example `"command": "sh", "args": ["-c", "set -a; . /etc/software-factory/<suite>.data.env; exec <server>"]`)
rather than adding it to the service's `EnvironmentFile`, so roles without access never have them.
Roles with a shell can still read files the factory user can read, so use read-only tokens only. Live
reads count against `run_timeout_minutes`.

First start:

```bash
sudo -u <linux-user> bash -c 'cd /opt/software-factory && set -a && . /etc/software-factory/<suite>.env && ./factory -config /etc/software-factory/<suite>.yaml -roles roles -check'
sudo systemctl enable --now software-factory@<suite>
```

`-check` verifies the tokens, that each channel ID matches its name (and the app is in it), and
that the `factory:*` labels exist on each issue repo (it creates missing ones if it can; the
machine user has Triage, which can apply labels but not create them, so on a new repo someone
with write access runs it once or creates them), then exits.

### Web addresses (`base_domain`)

Optional. Set a bare domain at suite level to have the address of every new app or site agreed up
front, and the routing handed to the admin after the merge:

```yaml
base_domain: example.com   # no scheme, path, spaces or leading dot; a malformed value stops the config loading
```

- **The address is `live_url`.** A repo with `live_url` already has an address and is never asked
  about. There's no other per-repo address field. Once the admin has routed a new address, add
  `live_url: https://<address>` to that repo; the hand-off reminds you.
- **The question.** When an app has a repo without `live_url`, the business analyst is told the base
  domain. Only when a request creates a new app or site, or gives such a repo its first address, it
  suggests `<name>.example.com` for each web-facing repo (`<name>-api.example.com` for an API) and
  asks who may open it: "only you, with Google sign-in" (the default) or "public". These go in its
  usual questions (still at most 5), so `defaults` accepts both. Reply with another address to use
  it as given. The confirmed address and access become a requirement, including that the app reads
  its address from a named setting set per environment. An app whose repos all have `live_url` gets
  none of this.
- **The routing block.** With `ready`, the analyst returns a `routing` block: per address, the repo,
  who may open it, the port, the health check path, the settings that need the address, whether it's
  a static site, whether the app does Google sign-in, and the host IP if you gave one in the thread.
  Unknown values stay empty. The final check fills in the port, health path and setting names from
  the diff; the address, repo and access stay as you confirmed them. It's saved in the run log
  (`routing`), so it survives a restart.
- **The hand-off.** When the last of the request's PRs merges, the thread gets one
  **Admin: route the address** message per address: a block to paste to the homelab admin with the
  address, app port, health check path, who may open it, the settings that need the address,
  whether to add it to the sign-in provider's authorized domains (yes only for Google sign-in when
  the app itself uses it), and the host IP. Anything unknown reads "admin to fill in"; a static
  site's port and health path read "n/a (static site)". Then a line to add `live_url` to the suite
  config. It's posted once, never while a PR is still open.
- **The factory never routes anything.** It doesn't create or change DNS, Cloudflare, tunnels, hosts
  or sign-in provider settings; the hand-off only describes them.

Without `base_domain` none of this happens: no question, the analyst's prompt and output are as
before, and nothing is posted (a routing block returned anyway is ignored).

For another suite: add `base_domain: <your domain>` at suite level, and `live_url` to each repo once
its address is routed. An engine from before this ignores `base_domain`, so it only takes effect once
the engine is updated.

### Checks the factory does itself (`auto_checks`)

Off unless the suite config turns it on. Then the business analyst may write check steps with owner
`factory` and a `probe`: `page` (a path answers with a status, optionally containing text), `value` (a
JSON field equals a value, is within a range or exists, or a figure next to a label on a page) or
`screenshot` (the page looks as the step's `expect` says). A probe is accepted only when its repo is one
the request changed and has a `live_url`, its path stays under that address and nothing in it reads as a
change; any other `factory` step is handled as an owner step. Without the setting every `factory` step is
an owner step and nothing else changes.

```yaml
auto_checks:
  enabled: true
  credentials_file: /etc/software-factory/<suite>.checker.json   # optional: view-only accounts
  browser: /usr/bin/chromium                                    # optional: headless, for screenshots
  live_wait_minutes: 60                                         # optional, the default
  live_poll_minutes: 3                                          # optional, the default
models:
  checker: <model>        # optional: judges screenshots; Claude Code's default otherwise
apps:
  - repos:
      - name: web
        live_url: https://web.example.com
        version_url: https://web.example.com/version.json   # public, no sign-in, JSON with the running commit
        version_commit_field: commit                         # optional, dotted path; default commit
        checker_account: web                                 # optional: the account in credentials_file
```

When the request's last PR merges with accepted probes, its check goes into the state `checking` (nothing
waits on the owner) and the thread says the factory checks first. A background checker then:

1. **Waits until it's live.** It reads each needed repo's `version_url` every `live_poll_minutes` until the
   reported commit is the merge commit or contains it (GitHub's compare says identical or ahead), up to
   `live_wait_minutes` from the merge. No `version_url`, an unreachable or unreadable address, or the limit
   reached: "couldn't confirm it's live", and that repo's checks don't run.
2. **Runs each probe once**, sending only GET and HEAD requests, only to the changed repos' `live_url` and
   `version_url` hosts, following redirects only within them, with no cookies. A page behind sign-in uses
   the repo's `checker_account` header from the credentials file, or doesn't run ("no view-only account").
   Screenshots are taken by the headless browser with a fresh profile, every request it makes going through
   the same rule, and judged by one Claude run with no tools, MCP servers, skills or settings files (logged
   as role `checker`).
3. **Saves each result** in the run log the moment it's known (`auto_check_runs`, `auto_checks`,
   `auto_check_live`, `auto_check_results`; append-only). A restart carries on with the probes that have no
   result yet. Screenshots are kept under `<data_dir>/state/autochecks/`, never in the run log.
4. **Posts** one "checked for you" message in the request's thread (failed first, then what needs the owner
   with what it saw, what it's unsure of and its best guess, then passed, each with evidence and time;
   screenshots attached), then the owner's check: his steps plus the failed and needs-the-owner results,
   with the buttons. Nothing left for him: "Nothing to check", as before. It posts nowhere else, writes
   nothing to GitHub and opens no request.

Every result is `passed`, `failed` or `needs Phil` (the owner); anything skipped, errored, unsure or not run
is never passed. Evidence is the checked field or at most 500 characters, with e-mail addresses,
wallet-like strings, long digit runs and fields named like `email`, `name` or `cert` hidden.

The credentials file is JSON, `{"<account>": {"header": "Authorization", "value": "<token>"}}`, owned by
root and readable only by the factory's user, outside every repo. It's read at each run, so adding it
needs no restart. Each account must be view-only, enforced by the app (every save, delete and send
refused); the factory never tests that with a write.

Set-up, each optional: a public version address per app (a static site publishes a version file from its
deploy), the view-only accounts and the credentials file, a headless Chromium at `browser`, and the Slack
`files:write` scope. The factory host must reach every address from the internet. Without any of them the
factory starts and works as before; the affected checks come to the owner as `needs Phil` with the reason
("couldn't confirm it's live", "no view-only account", "no screenshot support"), and without `files:write`
the results are posted without images.

#### After-merging steps the factory checks (`auto_checks.desk`)

With `auto_checks` on, the factory also takes the admin desk's `[read]` and `[browser]` after-merging steps
(those naming the second step owner) when a request's last PR merges. Other accesses and follow-up lines are
left as they are. Each step is saved once in the run log with the request's `requirements.md`, and a
background loop works through them:

- **When.** A step with no timing tag is due at the merge; `Not before <YYYY-MM-DD>:` from 00:00 that day in
  the suite's time zone. Any `After …:` step (`After step <N>:` and the kind words
  included) can't be dated: it goes to the owner at once with the question
  "Has <event> happened, and does <step> hold?".
- **Live first.** The step's repo (or every changed repo with a live address, when its own has none) must report
  the merge at its version address, as for the probes above, within `live_wait_minutes` of the step's due time.
  Otherwise the step needs the owner ("couldn't confirm it's live") and nothing is read.
- **The reader.** Each try is two model runs (role `reader`, model `models.reader`, else `models.checker`) with
  no tools, MCP servers, skills or settings files, in an empty folder. The first gets only the step, its
  `Check:` line, the requirements and the changed repos' live addresses, and names up to three pages to read
  (or a question for the owner when nothing live can show it). The factory reads them itself, GET only,
  through the same guard and address rules as the probes. The second run gets the step, its `Check:` line,
  the requirements and what was read, marked as data. It's never given the spec, tests, reports, PR or commit
  text.
- **Results.** A step passes only on a confident answer that quotes words the factory finds on the page, with
  no text on the page aimed at the checker. When the result isn't there yet (no answer, an error status, the
  reader says "not yet") it's tried again every `retry_hours`, counted from the due time, for `retry_days`;
  then it needs the owner. Everything else the reader can't settle, or anything that goes wrong (sign-in with no
  view-only account, a refused request, a reader error or usage limit, a stop mid-check), needs the owner with
  one question. Results are never edited.
- **Posts.** Each result goes in the request's thread with what was seen and when; the evidence (a text file)
  and any screenshot are kept in `<data_dir>/state/desksteps/` and attached there. A needs-the-owner result
  joins the request's check, which waits on the owner again if it wasn't. A failed step opens a fix request in
  the repo's app channel (once, from the merge poll), which waits for the owner's approval like any request.
  When every step passed, the thread says so.
- **Weekly summary.** On `summary_day` at `summary_time` (once; posted on start when the factory was down then,
  up to a day late) the counts of the previous seven days and every passed step, with three picked at random
  and their evidence, go to `summary_channel` (the log channel by default).

```yaml
auto_checks:
  enabled: true
  desk:                     # optional; these are the defaults
    retry_hours: 6
    retry_days: 3
    summary_channel: ""     # a channel ID; empty: the log channel
    summary_day: monday
    summary_time: "08:00"
models:
  reader: <model>           # optional: reads after-merging steps; models.checker otherwise
```

The run log gains the `desk_*` tables when the factory starts; nothing is applied by hand.

## Operating

| Task | Command (on the host) |
| --- | --- |
| Status / logs | `systemctl status software-factory@<suite>`, `journalctl -u software-factory@<suite> -f` |
| Restart | `sudo systemctl restart software-factory@<suite>` (open requests are recovered from their issues; queued and held jobs, the usage-limit pause, levels, `next` marks and Phil's notes come back from `state/queue.json`, and a step that was running runs again. Only a build with nothing saved, from an older engine or a lost state file, is marked blocked: reply `retry`) |
| Run log | `sqlite3 ~<linux-user>/factory-data/factory.db 'select role, step, output_tokens, cost_usd from runs order by id desc limit 20'` |
| Request worktrees | `~<linux-user>/factory-data/work/<app>-<issue>/` |
| Work folder cleanup | Automatic, no config. When a request is done (merged, closed or split), the `node_modules` and `.venv` directories inside its worktrees are removed; everything else stays. Each start also sweeps the folders whose issue GitHub reports closed (unknown apps and unreadable issues are left for the next start). What was removed is listed in the folder's `deps-removed`, and a request that runs again reinstalls it from its lockfile (`npm ci`, `pnpm`/`yarn install`, `uv sync`, or a `.venv` with `pip`) before its next step. Logs: `journalctl -u software-factory@<suite> \| grep -E 'removed\|work sweep'` |

Starts, stops and errors also go to `#factory-log`.

## Rewriting the checks already waiting (`factory rewrite-checks`)

A one-off command for requests that merged before check steps had owners and still wait for a check
(state `pending`). Each one gets new steps from the business analyst, under the same rules as a new
request's (owners, at most 3 steps for the owner, no commands or file names, `changes`/`undo`, links
only under the live addresses). It runs by hand, once per factory, beside the running factory:

```bash
# Preview: proposes and prints, changes nothing else
sudo -u <linux-user> bash -c 'cd /opt/software-factory && set -a && . /etc/software-factory/<suite>.env && ./factory rewrite-checks -config /etc/software-factory/<suite>.yaml -roles roles'
# Apply, once the preview has been read
sudo -u <linux-user> bash -c 'cd /opt/software-factory && set -a && . /etc/software-factory/<suite>.env && ./factory rewrite-checks -config /etc/software-factory/<suite>.yaml -roles roles -confirm'
```

- **What it reads:** only requests in state `pending`. Ones that are `works`, `wrong`, `fixing` or
  `not_needed` are never read or changed. For each, it uses the saved steps, the newest `## Requirements`
  comment on the issue (or the issue body) and the diffs of its merged PRs, read with `gh`. Steps that
  already have owners are left as they are ("already in the new format"). A request with no steps, or
  whose requirements or merged PRs can't be read, or whose run fails, is listed with the reason and
  keeps its old check.
- **Preview** (no `-confirm`): asks the analyst once per request, in a fresh read-only session, and writes
  the proposals to `<data_dir>/rewrite-checks/plan.json` (inputs in `<data_dir>/rewrite-checks/work/`).
  It prints the old and new steps as the owner would see them, what was left out for the admin or the
  tests, every fold, and closing lists of the requests that would ask for nothing and the ones that
  couldn't be rewritten. It changes no step or state, posts nothing to Slack and writes nothing to
  GitHub. Running it again reuses each proposal whose saved steps haven't changed.
- **`-confirm`:** proposes whatever is still missing, then for each request re-reads its state (one
  marked meanwhile is skipped), saves the new steps, and posts a new message in its thread: the new
  steps with the Works / Something's wrong buttons, saying it replaces the earlier steps. A request whose
  new steps ask the owner for nothing moves to `not_needed`, with a note and no buttons. The old message
  and buttons stay; they act on the request's state. It ends with a summary: rewritten, folded, moved to
  nothing to check, skipped, couldn't be rewritten (with reasons).
- **Folding:** when a later request in the same app, still waiting for its own check, changed the same
  page, the analyst can fold that step into it. The page is then checked once, on the later request, and
  the earlier one keeps only its other steps, or moves to `not_needed` with a note linking the later
  thread. A fold into a request that is no longer waiting is dropped and the step kept.
- **Factory work goes first:** before each Claude run it waits while `state/queue.json` has any job
  running or queued, or the factory is paused on the usage limit (requests that only wait for others
  don't count). On the usage limit it waits until the reset time plus 1 minute and carries on.
- **Stop and carry on:** Ctrl-C (or a crash) any time; run it again and it carries on from the plan
  file, never repeating finished work. Once everything is applied, both commands print "Nothing to
  rewrite." Each applied request records a `steps-rewritten`, `steps-not-needed` or `steps-folded`
  event. The plan file and work folder can be deleted afterwards.

## Run log (SQLite)

| Table | One row per |
| --- | --- |
| `runs` | Role run: provider, tokens (input, output, cache), API-equivalent cost (NULL for a provider that can't price runs), duration, turns, permission denials, errors, `format_retry` (1 for the one retry after an answer that didn't fit its format). `cost_usd` is the run's own cost: claude reports a resumed session's total so far, and the log keeps the increase (logs from before this were rewritten once on open, `PRAGMA user_version` 1). `models` lists every model the session has used so far |
| `requests` | Request: title, kind (feature / fix / rework / chore, set by the business analyst), the up-front estimate (locked at approval), when it was opened, approved, first PR'd and merged |
| `events` | Time someone acted on a request (actor `owner`: request, answer, approve, changes, note, review, retry, check_works, check_wrong) and what the factory did (actor `factory`: each `stage:<stage>` change, `usage-limit` when a run of the request hit the Claude usage limit, `held` when its job was held because its provider stopped answering, `resume` when its job ran again; and from `factory rewrite-checks`, `steps-rewritten`, `steps-not-needed` or `steps-folded` once a waiting check was rewritten). Kind and time only, never message text. Factory events never count as owner touches or retries |
| `checklists` | Request: the steps for checking it live, its thread, and where that stands (`pending`, `works`, `wrong`, `fixing` with the fix's issue). Unlike the rest, these rows are updated |
| `presses` | Press from another page: what became of it (`done`, `already_answered`, `refused` with a reason) and the check's state after it. No account, no text |
| `routing` | Request that agreed web addresses (with `base_domain` set): the routing block as JSON and when its hand-off was posted, so it's posted once. Updated by the final check |
| `estimates` | Request: the business analyst's post-build estimate, made with the diff in view |
| `checks` | Check round |
| `prs`, `sessions` | Bookkeeping (`sessions.provider`: the provider that made the session; older rows read `claude`) |

Append-only; never delete it. It's the history the ledger is built from.

## Ledger export

```bash
factory export -config /etc/software-factory/<suite>.yaml -out <dir> [-titles=false] [-backfill]
```

Run it as the suite's user. It writes two files:

- `<dir>/ledger.json`: one row per request (delivered hours, spend by phase and role, fix rounds,
  revisions, first pass, the times you acted, lead and wait times), monthly totals (API-equivalent
  $ per delivered hour, rework share, first-pass rate) and daily usage by app and role. The
  definitions are in the file's `method`.
- `<dir>/DELIVERED.md`: the same as a patch log people read.

It's safe while the factory runs. `-titles=false` leaves out titles and links, for a public sink.
`-backfill` (once, needs `gh`) adds rows for requests from before the ledger existed, taken from the
GitHub issue, the PRs' merge times and the approval file.

### Publishing it nightly

`software-factory-ledger@<suite>.timer` publishes at 05:00 UTC, in two steps run as two users so the
key that can push never sits where the roles run:

1. `software-factory-ledger-export@<suite>` runs `deploy/ledger-publish.sh export <suite>` as the
   suite's user: `factory export` into `/var/lib/software-factory-ledger/<suite>/out`.
2. `software-factory-ledger@<suite>` runs `deploy/ledger-publish.sh push <suite>` as
   `factory-publisher`: it clones the target repo, copies the export in and pushes, committing only
   when something besides the generation time changed.

To turn it on:

1. Run `deploy/install.sh` once: it creates the `factory-publisher` system user
   (home `/var/lib/factory-publisher`).
2. As root, make the publisher's key and alias: `ssh-keygen -t ed25519 -N "" -f
   /var/lib/factory-publisher/.ssh/<name>` and a `/var/lib/factory-publisher/.ssh/config` entry for it
   (`Host github-<suite>-ledger`, `HostName github.com`, `User git`, `IdentityFile …`,
   `IdentitiesOnly yes`), all owned by factory-publisher, mode 600. Add the public key to the target
   repo as a deploy key **with write access**: it can write to that one repo only.
3. Write `/etc/software-factory/<suite>.ledger.env` (mode 640, root:<user>), using
   `suites/example.ledger.env` as the template.
4. Run `deploy/install.sh` again. It enables the timer when that file exists (and disables it when
   the file says `LEDGER_PAUSED=true`). To publish right away:
   `sudo systemctl start software-factory-ledger@<suite>`.

## Data desk

`factory desk` runs a suite's data desk: Phil mentions the Data Desk app in the desk's channel
with a question, and Claude answers in the thread. Replies in the thread are follow-ups that resume
the same Claude session. Questions from anyone not in `owners` get a :no_entry_sign: and no answer.
Questions are answered one at a time.

Each answer is one `claude -p` run, locked down:

- `--tools ""`: no built-in tools (no Bash, no file tools, no web).
- `--mcp-config <mcp_config> --strict-mcp-config`: only the desk's own MCP servers, which read the
  suite's apps through GET requests (kept in the suite's own infrastructure repo).
- `--permission-mode dontAsk --allowedTools <allowed_tools>`: anything not listed is denied, and
  the config refuses any allowed tool that isn't `mcp__…`.
- `--disable-slash-commands --restricted`: no skills or commands, and no user, project or local
  settings files (hooks, permission rules) or plugins.
- It runs in an empty folder, `<data_dir>/work`, with `roles/data-desk.md` (plus the suite's rules
  file, if any) as its system prompt.
- Its output is stream-json like the factory's runs, but the desk keeps no usage figures (no
  `usage.json`).

Install it with `deploy/install-desk.sh <ssh-host> <linux-user> <suite>`. It installs
`data-desk@<suite>.service`, which reads `/etc/data-desk/<suite>.yaml`
(`suites/example.desk.yaml` shows the format) and the tokens in `/etc/data-desk/<suite>.env`:
`SLACK_APP_TOKEN` and `SLACK_BOT_TOKEN` for the Data Desk app, plus the app tokens the MCP
servers read. `factory desk -check` checks the config, the MCP servers file and the channels.
One host can run several suites' desks, each as its own Linux user: `/etc/data-desk` is root's and
unlistable (0711), and `install-desk.sh` makes each suite's `<suite>.*` files root:`<user>` 0640, so a
desk can read only its own config and tokens. Each desk user needs its own Claude login.

The run log is `<data_dir>/factory.db`: each question is a row in `desk_questions`, and each
answer or follow-up a row in `runs` (app `desk`, issue repo `desk:<channel id>`, issue = the
question's id), with its tokens and cost.
