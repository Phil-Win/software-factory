#!/usr/bin/env bash
# Publish a suite's ledger (ledger.json + DELIVERED.md) to a git repo, usually the suite's HQ, in two
# steps run as two different users, so the key that can push never sits where the roles run:
#
#   ledger-publish.sh export <suite>   as the suite's user (software-factory-ledger-export@<suite>):
#                                       factory export into the outbox, $LEDGER_OUTBOX
#   ledger-publish.sh push <suite>     as factory-publisher (software-factory-ledger@<suite>): copy the
#                                       outbox into a clone of LEDGER_REMOTE and push
#
# Settings come from the environment: the units load /etc/software-factory/<suite>.ledger.env
# (see suites/example.ledger.env). The push uses whatever credentials the remote URL implies: an
# ssh alias in factory-publisher's ~/.ssh/config whose deploy key can write to that one repo.
# Commits only when something besides the generation time changed. LEDGER_PAUSED=true skips both.
set -euo pipefail
[[ $# -eq 2 && ( $1 == export || $1 == push ) ]] || { echo "usage: $0 export|push <suite>"; exit 2; }
MODE=$1 SUITE=$2
CONF=${FACTORY_CONF_DIR:-/etc/software-factory}
BIN=${FACTORY_BIN:-/opt/software-factory/factory}
OUTBOX=${LEDGER_OUTBOX:-/var/lib/software-factory-ledger/$SUITE}
if [[ ${LEDGER_PAUSED:-false} == true ]]; then
  echo "ledger publish for $SUITE is paused (LEDGER_PAUSED=true)"
  exit 0
fi

if [[ $MODE == export ]]; then
  rm -rf "$OUTBOX/next"
  mkdir -p "$OUTBOX/next"
  "$BIN" export -config "$CONF/$SUITE.yaml" -out "$OUTBOX/next" -titles="${LEDGER_TITLES:-true}"
  rm -rf "$OUTBOX/out"
  mv "$OUTBOX/next" "$OUTBOX/out"
  echo "ledger exported to $OUTBOX/out"
  exit 0
fi

: "${LEDGER_REMOTE:?LEDGER_REMOTE is not set}"
BRANCH=${LEDGER_BRANCH:-main}
DIR=${LEDGER_PATH:-ledger}
CLONE=${LEDGER_CLONE:-$HOME/$SUITE}
[[ -f $OUTBOX/out/ledger.json ]] || { echo "no export in $OUTBOX/out"; exit 1; }

if [[ ! -d $CLONE/.git ]]; then
  git clone -q --depth 1 --branch "$BRANCH" "$LEDGER_REMOTE" "$CLONE"
fi
cd "$CLONE"
git remote set-url origin "$LEDGER_REMOTE"
git fetch -q --depth 1 origin "$BRANCH"
git reset -q --hard "origin/$BRANCH"

mkdir -p "$DIR"
cp "$OUTBOX/out/ledger.json" "$OUTBOX/out/DELIVERED.md" "$DIR/"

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
