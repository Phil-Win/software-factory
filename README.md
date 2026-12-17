# software-factory

A self-hosted software factory: a coordinator that takes requests from Slack and runs them
through AI roles (business analyst, engineer, tester, reviewers) to a pull request. A person
approves the requirements and merges the PR.

One codebase, one config per suite (a Slack workspace and its repos). See
[docs/plan.md](docs/plan.md).

No secrets in this repo, ever. Tokens live only on the host that runs the factory.
