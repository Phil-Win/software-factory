#!/usr/bin/env bash
# Build the factory and install it on the host (CT 138). Run from a checkout on agent1:
#   deploy/install.sh [host]        (default host: cm-engineer, an ~/.ssh/config alias with sudo)
# Installs /opt/software-factory (binary, roles, suites) and the systemd template unit. It
# doesn't touch tokens: Phil writes /etc/software-factory/<suite>.env himself.
set -euo pipefail
HOST=${1:-cm-engineer}
cd "$(dirname "$0")/.."
mkdir -p /tmp/software-factory-build
GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=$(git rev-parse --short HEAD)" -o /tmp/software-factory-build/factory ./cmd/factory
tar -czf /tmp/software-factory-build/bundle.tgz roles suites deploy -C /tmp/software-factory-build factory
scp -q /tmp/software-factory-build/bundle.tgz "$HOST":/tmp/software-factory.tgz
ssh "$HOST" 'set -e
sudo mkdir -p /opt/software-factory /etc/software-factory
sudo tar -xzf /tmp/software-factory.tgz -C /opt/software-factory
sudo chown -R root:root /opt/software-factory
sudo install -m 0644 /opt/software-factory/deploy/software-factory@.service /etc/systemd/system/
sudo chmod 750 /etc/software-factory && sudo chgrp cm-engineer /etc/software-factory
sudo -u cm-engineer mkdir -p /home/cm-engineer/factory-data
sudo systemctl daemon-reload
rm -f /tmp/software-factory.tgz
echo "installed to /opt/software-factory"'
