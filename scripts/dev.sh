#!/usr/bin/env bash
# Instance locale jetable, avec un espace « demo » déjà peuplé. Tout vit dans .dev/ (ignoré par Git) :
# ni data/ ni secrets/ ne sont touchés.
set -euo pipefail
cd "$(dirname "$0")/.."
umask 077

dev="$PWD/.dev"
port="${DEV_PORT:-18080}"
console_port="${DEV_CONSOLE_PORT:-18081}"
bin="$dev/gitdrive"
export GITDRIVE_ADDR="127.0.0.1:$port" GITDRIVE_CONSOLE_ADDR="127.0.0.1:$console_port"
export GITDRIVE_DB_DIR="$dev/db" GITDRIVE_REPOS_DIR="$dev/repos" GITDRIVE_KEY_FILE="$dev/secrets/gitdrive.key"
export GITDRIVE_SYNC_INTERVAL=1s

usage() {
  cat <<'USAGE'
Usage : scripts/dev.sh COMMANDE
  start               compile, crée l'espace demo au premier lancement, démarre en arrière-plan
  stop                arrête le serveur, conserve les données
  reset               arrête et supprime .dev/
  call OUTIL [JSON]   appelle un outil MCP, par exemple : call search '{"query":"reconduction"}'
  cli ARGS...         commande d'administration sur cette instance, par exemple : cli token list
  logs                affiche le journal
Variables : DEV_PORT (18080), DEV_CONSOLE_PORT (18081)
USAGE
}

# Le PID peut avoir été réutilisé : vérifier qu'il s'agit bien de notre binaire.
running() {
  [[ -f "$dev/pid" ]] && [[ "$(ps -ww -p "$(cat "$dev/pid")" -o args= 2>/dev/null)" == "$bin serve"* ]]
}

stop() {
  if running; then
    local pid
    pid="$(cat "$dev/pid")"
    kill "$pid"
    for _ in $(seq 100); do running || break; sleep 0.1; done
    if running; then echo "Le serveur $pid ne s'arrête pas" >&2; return 1; fi
  fi
  rm -f "$dev/pid"
}

seed() {
  "$bin" workspace init demo >/dev/null
  local repo="$dev/repos/demo"
  printf '# Contrat\n\n## Durée\n\nLe contrat est renouvelé par tacite reconduction.\n' >"$repo/Documents/contrat.md"
  sed -i.bak '/path: \/Documents/,/mcp:/ s/mcp: "off"/mcp: excerpts/' "$repo/.gitdrive.yaml"
  rm "$repo/.gitdrive.yaml.bak"
  git -C "$repo" add -A
  git -C "$repo" -c user.name=dev -c user.email=dev@localhost commit -qm "Données de démonstration"
  "$bin" workspace approve demo >/dev/null
  "$bin" token create -workspace demo -name dev | tail -n 1 >"$dev/token"
  "$bin" console key | tail -n 1 >"$dev/console-key"
}

start() {
  stop
  mkdir -p "$dev"
  go build -o "$bin" ./cmd/gitdrive
  # Le jeton et la clé sont écrits en dernier : sans eux, la préparation est incomplète.
  if [[ ! -s "$dev/console-key" ]]; then
    rm -rf "$dev/db" "$dev/repos"
    seed
  fi
  nohup "$bin" serve >"$dev/server.log" 2>&1 </dev/null &
  echo $! >"$dev/pid"
  for _ in $(seq 100); do
    if ! running; then break; fi
    if curl -fsS -o /dev/null "http://127.0.0.1:$port/readyz" 2>/dev/null; then
      echo "MCP      http://127.0.0.1:$port/mcp       (jeton : .dev/token)"
      echo "Console  http://127.0.0.1:$console_port           (clé : .dev/console-key)"
      return
    fi
    sleep 0.1
  done
  echo "Le serveur n'a pas démarré :" >&2
  tail -n 20 "$dev/server.log" >&2
  stop
  return 1
}

call() {
  local tool="${1:?outil manquant}" args="${2:-}"
  [[ -n "$args" ]] || args='{}'
  # Le jeton passe par l'entrée standard, pour ne pas figurer dans la liste des processus.
  printf 'header = "Authorization: Bearer %s"\n' "$(cat "$dev/token")" |
    curl -sS --fail-with-body --config - "http://127.0.0.1:$port/mcp" \
      -H 'Content-Type: application/json' -H 'Accept: application/json, text/event-stream' \
      -H 'MCP-Protocol-Version: 2025-06-18' \
      --data-binary "{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"tools/call\",\"params\":{\"name\":\"$tool\",\"arguments\":$args}}"
  echo
}

case "${1:-}" in
  start) start ;;
  stop) stop ;;
  reset) stop; rm -rf "$dev" ;;
  call) shift; call "$@" ;;
  cli) shift; "$bin" "$@" ;;
  logs) cat "$dev/server.log" ;;
  *) usage; [[ "${1:-}" =~ ^(help|-h|--help)$ ]] ;;
esac
