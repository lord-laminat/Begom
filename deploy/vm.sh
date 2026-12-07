#!/bin/bash
set -euo pipefail
cd "$(dirname "$0")/.."
set -a
source deploy/vm.env
set +a
unset COMPOSE_PROFILES
compose=(docker compose --env-file deploy/vm.env --project-name begom-vm -f docker-compose.yml -f deploy/compose.vm.yml)

case "${1:-up}" in
  init|up)
    if [ ! -f "$BEGOM_STATE_DIR/client.json" ]; then
      make build
      BEGOM_PUBLIC_ORIGIN=https://localhost:8447 bin/begomctl init --dir "$BEGOM_STATE_DIR" --remote-agents
    elif ! rg -q '"remote_agents": true' "$BEGOM_STATE_DIR/bootstrap/profile.json"; then
      echo "Expected a remote-agent profile at $BEGOM_STATE_DIR" >&2
      exit 1
    fi
    if [ "${1:-up}" = up ]; then
      "${compose[@]}" up -d --build --wait --wait-timeout 240
      echo "Begom: https://localhost:8447; login: admin; password file: $BEGOM_STATE_DIR/client-password"
    fi
    ;;
  down) "${compose[@]}" down ;;
  status) "${compose[@]}" ps -a ;;
  logs) "${compose[@]}" logs --tail 100 ;;
  *) echo 'Usage: bash deploy/vm.sh [init|up|down|status|logs]' >&2; exit 1 ;;
esac
