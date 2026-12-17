#!/usr/bin/env bash
# Build the factory and install it on a suite's host.
#   deploy/install.sh <ssh-host> <linux-user> <suite>
# <ssh-host> is an ~/.ssh/config alias with sudo; <linux-user> is the unprivileged user the suite
# runs as (it owns the repos, the gh login and the Claude login).
# Installs /opt/software-factory (binary, roles, example suite) and the systemd units with drop-ins
# for <suite>: the factory, and the nightly ledger publish (enabled when <suite>.ledger.env exists). It doesn't install the suite config or tokens: copy the private config to
# /etc/software-factory/<suite>.yaml (+ its rules file) and write /etc/software-factory/<suite>.env.
set -euo pipefail
[[ $# -eq 3 ]] || { echo "usage: $0 <ssh-host> <linux-user> <suite>"; exit 2; }
HOST=$1 USER_=$2 SUITE=$3
cd "$(dirname "$0")/.."
B=$(mktemp -d)
GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=$(git rev-parse --short HEAD)" -o "$B/factory" ./cmd/factory
tar -czf "$B/bundle.tgz" roles suites deploy -C "$B" factory
scp -q "$B/bundle.tgz" "$HOST":/tmp/software-factory.tgz
rm -rf "$B"
ssh "$HOST" "U=$USER_ S=$SUITE bash -s" <<'REMOTE'
set -euo pipefail
id "$U" >/dev/null
H=$(getent passwd "$U" | cut -d: -f6)
sudo mkdir -p /opt/software-factory /etc/software-factory "/etc/systemd/system/software-factory@$S.service.d"
sudo rm -rf /opt/software-factory/roles /opt/software-factory/suites /opt/software-factory/deploy
sudo tar -xzf /tmp/software-factory.tgz -C /opt/software-factory
sudo chown -R root:root /opt/software-factory
sudo install -m 0644 /opt/software-factory/deploy/software-factory@.service \
  /opt/software-factory/deploy/software-factory-ledger@.service /opt/software-factory/deploy/software-factory-ledger@.timer \
  /etc/systemd/system/
P="$H/.local/bin:$H/bin:$H/.bun/bin:/usr/local/go/bin:$H/go/bin:/usr/local/bin:/usr/bin:/bin"
printf '[Service]\nUser=%s\nEnvironment=PATH=%s\n' "$U" "$P" | sudo tee "/etc/systemd/system/software-factory@$S.service.d/host.conf" >/dev/null
sudo mkdir -p "/etc/systemd/system/software-factory-ledger@$S.service.d"
printf '[Service]\nUser=%s\nEnvironment=PATH=%s HOME=%s\n' "$U" "$P" "$H" | sudo tee "/etc/systemd/system/software-factory-ledger@$S.service.d/host.conf" >/dev/null
sudo chgrp "$U" /etc/software-factory && sudo chmod 750 /etc/software-factory
sudo -u "$U" mkdir -p "$H/factory-data"
sudo systemctl daemon-reload
rm -f /tmp/software-factory.tgz
echo "installed to /opt/software-factory; unit software-factory@$S runs as $U"
for f in "$S.yaml" "$S.env"; do sudo test -e "/etc/software-factory/$f" || echo "missing: /etc/software-factory/$f"; done
if sudo test -e "/etc/software-factory/$S.ledger.env"; then
  sudo systemctl enable -q --now "software-factory-ledger@$S.timer"
  echo "ledger publish: software-factory-ledger@$S.timer enabled"
else
  echo "ledger publish off: write /etc/software-factory/$S.ledger.env to turn it on (suites/example.ledger.env)"
fi
REMOTE
