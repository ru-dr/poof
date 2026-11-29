#!/usr/bin/env bash
# ship the current code to the vps and (re)start poof. needs deploy/.env filled in.
#   POOF_HOST=1.2.3.4 deploy/push.sh
set -euo pipefail
cd "$(dirname "$0")/.."
: "${POOF_HOST:?set POOF_HOST to the vps ip}"
PORT="${SSH_PORT:-22022}"
KEY="${SSH_KEY:-$HOME/.ssh/poof_vps}"
SSH="ssh -p $PORT -i $KEY -o IdentitiesOnly=yes"
VERSION="${VERSION:-$(git describe --tags --always --dirty 2>/dev/null || echo dev)}"

[ -f deploy/.env ] || { echo "deploy/.env missing (copy deploy/.env.example)"; exit 1; }
# sudo rsync: the searxng container takes ownership of its config folder on the server
rsync -az --delete --rsync-path="sudo rsync" -e "$SSH" \
  --exclude .git --exclude bin --exclude .run --exclude 'deploy/.env' \
  ./ "poof@$POOF_HOST:poof/"
rsync -az --rsync-path="sudo rsync" --chown=poof:poof -e "$SSH" --chmod=F600 deploy/.env "poof@$POOF_HOST:poof/deploy/.env"
$SSH "poof@$POOF_HOST" "cd poof && VERSION=$VERSION docker compose -f deploy/compose.yml up -d --build --remove-orphans && docker image prune -f >/dev/null && docker compose -f deploy/compose.yml ps"
