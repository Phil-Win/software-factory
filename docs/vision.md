# Vision files

Each suite's hq repo (the apps' `issue_repo`) can hold a `vision/` folder of Markdown files: what
Phil is trying to achieve. Every role reads them in its system prompt (read from the default
branch, cached for 10 minutes, capped at 40,000 characters), so requirements, specs and the lead's
decisions follow them. They're Phil's: the factory proposes changes through a request like any
other, and only Phil approves them.

Write them with the business analyst. Post a request in the suite's #factory-dev, for example
"Write vision/tracker.md with me: …", answer its questions, and merge the PR.

## Layout

- `vision/README.md`: the suite in a page. What it's for, who uses it, and what success looks like
  this year.
- `vision/<product>.md`: one per product (tracker, pre-grader, admin, …).

## What a file covers

```
# <product>

## Purpose
What it's for, in a paragraph.

## Goals, in order
1. ...

## What good looks like
How Phil judges a change: numbers, behaviours, "it should feel like ...".

## Constraints
Rules that always hold (money, data, privacy, cost, which system owns what).

## Never
Things Phil doesn't want, even if asked in passing.

## Decided
Past decisions with the reason, so they aren't reopened ("the tracker owns all market data: one
source of truth for prices").

## Ask Phil
Areas where nobody decides for him.
```

Keep each file short and current. A stale vision misleads every role.
