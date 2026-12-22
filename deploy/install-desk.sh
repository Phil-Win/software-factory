#!/usr/bin/env bash
# Build the factory binary and install a suite's data desk on its host.
#   deploy/install-desk.sh <ssh-host> <linux-user> <suite>
# <ssh-host> is an ~/.ssh/config alias with sudo; <linux-user> runs the desk and owns its Claude
# login. Installs /opt/software-factory (binary, roles) and data-desk@.service with a drop-in for
# <suite>. It doesn't install the desk config, the MCP servers or tokens: copy the private config
# to /etc/data-desk/<suite>.yaml (suites/example.desk.yaml) and write /etc/data-desk/<suite>.env.
# Restarts the desk if it is running.
set -euo pipefail
[[ $# -eq 3 ]] || { echo "usage: $0 <ssh-host> <linux-user> <suite>"; exit 2; }
HOST=$1 USER_=$2 SUITE=$3
cd "$(dirname "$0")/.."
B=$(mktemp -d)
GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=$(git rev-parse --short HEAD)" -o "$B/factory" ./cmd/factory
tar -czf "$B/bundle.tgz" roles suites deploy -C "$B" factory
scp -q "$B/bundle.tgz" "$HOST":/tmp/data-desk-engine.tgz
rm -rf "$B"
ssh "$HOST" "U=$USER_ S=$SUITE bash -s" <<'REMOTE'
set -euo pipefail
id "$U" >/dev/null
H=$(getent passwd "$U" | cut -d: -f6)
sudo mkdir -p /opt/software-factory /etc/data-desk "/etc/systemd/system/data-desk@$S.service.d"
sudo rm -rf /opt/software-factory/roles /opt/software-factory/suites /opt/software-factory/deploy
sudo tar -xzf /tmp/data-desk-engine.tgz -C /opt/software-factory
sudo chown -R root:root /opt/software-factory
sudo install -m 0644 /opt/software-factory/deploy/data-desk@.service /etc/systemd/system/
P="$H/.local/bin:/usr/local/bin:/usr/bin:/bin"
printf '[Service]\nUser=%s\nEnvironment=PATH=%s HOME=%s\n' "$U" "$P" "$H" | sudo tee "/etc/systemd/system/data-desk@$S.service.d/host.conf" >/dev/null
# Several desks can share a host: the folder is root's and can't be listed (0711), and each suite's
# own files (<suite>.yaml, <suite>.env, backups) are readable by that desk's user only.
sudo chown root:root /etc/data-desk && sudo chmod 0711 /etc/data-desk
for f in /etc/data-desk/"$S".*; do
  [[ -e $f ]] && sudo chown root:"$U" "$f" && sudo chmod 0640 "$f"
done
sudo systemctl daemon-reload
rm -f /tmp/data-desk-engine.tgz
echo "installed to /opt/software-factory; unit data-desk@$S runs as $U"
missing=0
for f in "$S.yaml" "$S.env"; do sudo test -e "/etc/data-desk/$f" || { echo "missing: /etc/data-desk/$f"; missing=1; }; done
if systemctl is-active -q "data-desk@$S"; then
  sudo systemctl restart "data-desk@$S" && echo "restarted data-desk@$S"
elif [[ $missing -eq 0 ]]; then
  echo "start it with: sudo systemctl enable --now data-desk@$S"
fi
REMOTE
