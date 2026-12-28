#!/usr/bin/env bash
# Toutes les vérifications du projet, en parallèle. Seule la sortie des échecs est affichée.
#   scripts/check.sh          avant chaque commit
#   scripts/check.sh --race   avec le détecteur d'accès concurrents (exige un compilateur C)
set -euo pipefail
cd "$(dirname "$0")/.."

race=()
case "${1:-}" in
  "") ;;
  --race) race=(-race) ;;
  *) sed -n '2,4s/^# *//p' "$0"; exit 2 ;;
esac

format() {
  local files
  files="$(gofmt -l cmd internal)" || return 1
  [[ -z "$files" ]] || { printf 'À formater avec gofmt -w :\n%s\n' "$files"; return 1; }
}
modules() { go mod tidy -diff; }
vet() { go vet ./...; }
tests() { go test -count=1 ${race[@]+"${race[@]}"} ./...; }

logs="$(mktemp -d)"
trap 'rm -rf "$logs"' EXIT
steps=(format modules vet tests)
pids=()
for step in "${steps[@]}"; do
  "$step" >"$logs/$step" 2>&1 &
  pids+=($!)
done
failed=0
for i in "${!steps[@]}"; do
  if wait "${pids[$i]}"; then
    echo "ok     ${steps[$i]}"
  else
    failed=1
    echo "ÉCHEC  ${steps[$i]}"
    cat "$logs/${steps[$i]}"
  fi
done
command -v pdftotext >/dev/null || echo "note   pdftotext absent : le test PDF est ignoré"
exit "$failed"
