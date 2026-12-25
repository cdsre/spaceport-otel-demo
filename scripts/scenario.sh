#!/usr/bin/env bash
# Runs one named scenario with one-shot ships. COMPOSE overrides the compose command.
set -euo pipefail
cd "$(dirname "$0")/.."
read -ra dc <<<"${COMPOSE:-docker compose}"

fly() { "${dc[@]}" --progress quiet run --rm --no-deps -T scenario-ship ship "$@"; }

free_bays() { curl -fsS "http://localhost:${PINHOLE_PORT:-28081}/bays" | jq .free; }

# Pinhole has one bay, so wait for the previous scenario to give it back.
wait_free_bays() {
  for _ in $(seq 120); do
    [[ "$(free_bays)" == "$1" ]] && return
    sleep 0.25
  done
  echo "Pinhole never reached $1 free bays" >&2
  return 1
}

case "${1:-}" in
  landed)
    wait_free_bays 1
    fly -id test-wren -station pinhole -approach "${APPROACH:-1s}" -expect landed ;;
  alliance)
    fly -id test-finch -station anchorage -expect denied ;;
  oversize)
    fly -id test-behemoth -station pinhole -cargo ore -cargo-mass 1200 -passengers 0 -expect denied ;;
  full)
    wait_free_bays 1
    fly -id test-finch -station pinhole -approach 300ms -stay "${HOLD:-8s}" -expect landed &
    holder=$!
    wait_free_bays 0
    fly -id test-wren -station pinhole -expect denied
    wait "$holder" ;;
  expired)
    wait_free_bays 1
    fly -id test-wren -station pinhole -approach "${EXPIRED_APPROACH:-12s}" -expect expired ;;
  wrong-bay)
    wait_free_bays 1
    fly -id test-wren -station pinhole -approach "${APPROACH:-1s}" -bay P9 -expect refused ;;
  mayday)
    wait_free_bays 1
    fly -id test-wren -station pinhole -approach "${VICTIM_APPROACH:-6s}" -expect bumped &
    victim=$!
    wait_free_bays 0
    fly -id test-finch -station pinhole -approach 500ms -stay 5s -mayday -expect landed
    wait "$victim" ;;
  storm)
    wait_free_bays 1
    fly -id test-wren -station pinhole -approach "${APPROACH:-1s}" -storm ;;
  turnaround)
    wait_free_bays 1
    fly -id test-wren -station pinhole -approach "${APPROACH:-1s}" -services -expect landed ;;
  station-down)
    trap '"${dc[@]}" --progress quiet up -d --no-deps --wait pinhole' EXIT
    "${dc[@]}" --progress quiet stop pinhole
    fly -id test-wren -station pinhole -expect failed ;;
  *)
    echo "usage: $0 landed|alliance|oversize|full|expired|wrong-bay|mayday|storm|turnaround|station-down" >&2
    exit 2 ;;
esac
