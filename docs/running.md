# Running the factory

One copy per suite, as a systemd service on its host: `software-factory@<suite>`. Each suite keeps
its own config, rules and host details in its own private repo; this page is the generic part.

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

First start:

```bash
sudo -u <linux-user> bash -c 'cd /opt/software-factory && set -a && . /etc/software-factory/<suite>.env && ./factory -config /etc/software-factory/<suite>.yaml -roles roles -check'
sudo systemctl enable --now software-factory@<suite>
```

`-check` verifies the tokens, that each channel ID matches its name (and the app is in it), and
that the `factory:*` labels exist on each issue repo (it creates missing ones if it can; the
machine user has Triage, which can apply labels but not create them, so on a new repo someone
with write access runs it once or creates them), then exits.

## Operating

| Task | Command (on the host) |
| --- | --- |
| Status / logs | `systemctl status software-factory@<suite>`, `journalctl -u software-factory@<suite> -f` |
| Restart | `sudo systemctl restart software-factory@<suite>` (open requests are recovered from their issues; a build that was running is marked blocked, reply `retry`) |
| Run log | `sqlite3 ~<linux-user>/factory-data/factory.db 'select role, step, output_tokens, cost_usd from runs order by id desc limit 20'` |
| Request worktrees | `~<linux-user>/factory-data/work/<app>-<issue>/` |

Starts, stops and errors also go to `#factory-log`.

## Run log (SQLite)

`runs`: one row per role run: tokens (input, output, cache), API-equivalent cost, duration,
turns, permission denials, errors. `estimates`: the business analyst's hand-built hours per
request. `checks`: every check round. `prs`, `sessions`: bookkeeping. Append-only; it's the record
the periodic report is built from.
