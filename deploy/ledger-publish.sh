#!/usr/bin/env bash
# Publish a suite's ledger (ledger.json + DELIVERED.md) to a git repo, usually the suite's HQ.
#   ledger-publish.sh <suite>
# Run by software-factory-ledger@<suite>.timer as the suite's user. Settings come from
# /etc/software-factory/<suite>.ledger.env (see suites/example.ledger.env). Pushes with whatever
# credentials the remote URL implies: use an ssh alias whose deploy key can write to that one repo.
# Commits only when something besides the generation time changed.
set -euo pipefail
[[ $# -eq 1 ]] || { echo "usage: $0 <suite>"; exit 2; }
SUITE=$1
CONF=${FACTORY_CONF_DIR:-/etc/software-factory}
BIN=${FACTORY_BIN:-/opt/software-factory/factory}
# shellcheck disable=SC1090
. "$CONF/$SUITE.ledger.env"
: "${LEDGER_REMOTE:?LEDGER_REMOTE is not set}"
BRANCH=${LEDGER_BRANCH:-main}
DIR=${LEDGER_PATH:-ledger}
TITLES=${LEDGER_TITLES:-true}
CLONE=${LEDGER_CLONE:-$HOME/factory-data/ledger-publish}

if [[ ! -d $CLONE/.git ]]; then
  git clone -q --depth 1 --branch "$BRANCH" "$LEDGER_REMOTE" "$CLONE"
fi
cd "$CLONE"
git remote set-url origin "$LEDGER_REMOTE"
git fetch -q --depth 1 origin "$BRANCH"
git reset -q --hard "origin/$BRANCH"

"$BIN" export -config "$CONF/$SUITE.yaml" -out "$CLONE/$DIR" -titles="$TITLES"

git add -A -- "$DIR"
if git diff --cached --quiet -I '"generated_at"' -I '^Generated '; then
  git reset -q --hard
  echo "ledger unchanged"
  exit 0
fi
git -c user.name="software-factory ($SUITE)" -c user.email="${LEDGER_EMAIL:-software-factory@localhost}" \
  commit -q -m "Ledger: $SUITE, $(date -u +%Y-%m-%d)"
git push -q origin "HEAD:$BRANCH"
echo "ledger published to $DIR on $BRANCH"
