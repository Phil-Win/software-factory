# Running the factory

One copy per suite, as a systemd service on its host. The Collectibles suite runs on CT 138
(`cm-engineer`, 192.168.86.230) as `software-factory@collectibles`.

## How a request flows

1. Phil mentions the app in its channel, e.g. `@Software Factory add a CSV export to the sell plan`.
2. The coordinator opens an issue in the app's issue repo (label `factory`, stage
   `factory:requirements`) and replies in the thread with the link.
3. **Business analyst** (read-only) reads the code and either asks questions in the thread or posts
   the requirements with **Approve** / **Request changes** buttons. Phil's thread replies go back
   to it.
4. On **Approve** (stage `factory:build`): the **engineer** writes `spec.md`, the **E2E tester**
   writes acceptance tests (failing), then the engineer builds until they pass.
5. The coordinator runs every changed repo's checks plus the acceptance tests, then the business
   analyst checks the diff against the requirements and estimates hand-built hours. Failures go
   back to the engineer, up to `max_fix_rounds`, then the request is `factory:blocked` and Phil
   is asked.
6. The coordinator commits, pushes to the machine user's forks and opens the PR(s) (stage
   `factory:pr`), and posts the links with usage so far. Thread replies now are PR feedback: the
   engineer revises and the PR updates.
7. When every PR is merged (checked every `poll_minutes`): stage `factory:done`, the issue closes
   with the totals. Merging deploys.

While a step runs, Phil's replies are saved as notes for the next step. When blocked, reply with
guidance, then `retry`.

Work products go in the PR: `docs/changes/<date>-<slug>/requirements.md`, `spec.md`, `tests.md`.

## Install or update (from agent1)

```bash
cd ~/code/software-factory && git pull && deploy/install.sh   # builds, copies to CT 138
ssh cm-engineer 'sudo systemctl restart software-factory@collectibles'
```

First install only, on CT 138 (Phil): write the Slack tokens, then enable the service.

```bash
sudo install -m 640 -o root -g cm-engineer /dev/null /etc/software-factory/collectibles.env
sudo nano /etc/software-factory/collectibles.env
#   SLACK_APP_TOKEN=xapp-...
#   SLACK_BOT_TOKEN=xoxb-...
sudo -u cm-engineer bash -c 'cd /opt/software-factory && set -a && . /etc/software-factory/collectibles.env && ./factory -config suites/collectibles.yaml -roles roles -check'
sudo systemctl enable --now software-factory@collectibles
```

`-check` verifies the tokens, that each channel ID matches its name (and the app is in it), and
creates the `factory:*` labels (the machine user needs the **Triage** role), then exits.

## Operating

| Task | Command (on CT 138) |
| --- | --- |
| Status / logs | `systemctl status software-factory@collectibles`, `journalctl -u software-factory@collectibles -f` |
| Restart | `sudo systemctl restart software-factory@collectibles` (open requests are recovered from their issues; a build that was running is marked blocked, reply `retry`) |
| Run log | `sqlite3 ~cm-engineer/factory-data/factory.db 'select role, step, output_tokens, cost_usd from runs order by id desc limit 20'` |
| Request worktrees | `~cm-engineer/factory-data/work/<app>-<issue>/` |

Starts, stops and errors also go to `#factory-log`.

## Run log (SQLite)

`runs`: one row per role run: tokens (input, output, cache), API-equivalent cost, duration,
turns, permission denials, errors. `estimates`: the business analyst's hand-built hours per
request. `checks`: every check round. `prs`, `sessions`: bookkeeping. Append-only; it's the record
the periodic report is built from.
