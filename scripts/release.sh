#!/usr/bin/env bash
# The one way to put a new server version live. Do not deploy any other way:
# every regression that reached production so far skipped one of these steps.
#
#   scripts/release.sh status     what is live, what every consumer runs
#   scripts/release.sh build      tests, candidate image, FULL live suite
#   scripts/release.sh golive     switch :local to the tested candidate,
#                                 short live check, automatic rollback on failure
#           [--restart]           ... and restart the consumers (local.env)
#   scripts/release.sh rollback   back to the image that was live before
#
# Installation values (launcher, test space, restart commands) live in the
# git-ignored local.env next to this repository's root; see local.env.example.
# The candidate is tested through the production launcher itself, with
# ANYTYPE_MCP_IMAGE pointing at it, so the startup path is exactly the real one.

set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
cd "$ROOT"

[ -f local.env ] || { echo "release: local.env missing (copy local.env.example)" >&2; exit 1; }
AEM_RESTART=()
# shellcheck disable=SC1091
source local.env
: "${AEM_IMAGE_REPO:?local.env: AEM_IMAGE_REPO}" "${AEM_LAUNCHER:?local.env: AEM_LAUNCHER}"
: "${AEM_STATE_DIR:?local.env: AEM_STATE_DIR}"
: "${ANYTYPE_LIVETEST_SHARED_ROOT:?local.env}" "${ANYTYPE_LIVETEST_SPACE_ID:?local.env}"
export ANYTYPE_LIVETEST_SHARED_ROOT ANYTYPE_LIVETEST_SPACE_ID

LIVE="$AEM_IMAGE_REPO:local"
STATE="$AEM_STATE_DIR/release-state"
GOLIVE_SUITES="${AEM_GOLIVE_SUITES:-blocks objects usage file_properties}"

say () { printf '\n== %s\n' "$*"; }
fail () { printf 'release: %s\n' "$*" >&2; exit 1; }
image_id () { docker image inspect -f '{{.Id}}' "$1" 2>/dev/null; }
label () { docker image inspect -f "{{index .Config.Labels \"$2\"}}" "$1" 2>/dev/null | grep -v '^<no value>$' || true; }
# Images built before release.sh carry no version label; ask the server.
version_of () {
  local v; v=$(label "$1" org.opencontainers.image.version)
  if [ -z "$v" ]; then
    v=$(ANYTYPE_MCP_IMAGE="$1" ANYTYPE_MCP_LAUNCHER="$AEM_LAUNCHER" python3 -I -c '
import sys; sys.path.insert(0, "livetest"); import harness
c = harness.Client(); print(c.call("server-info").get("version", "")); c.close()' 2>/dev/null || true)
  fi
  echo "$v"
}
source_version () { sed -n 's/^[[:space:]]*serverVersion = "\(.*\)"/\1/p' main.go | head -1; }

# tools/list of an image, through the real launcher.
tool_names () {
  ANYTYPE_MCP_IMAGE="$1" ANYTYPE_MCP_LAUNCHER="$AEM_LAUNCHER" python3 -I -c '
import sys; sys.path.insert(0, "livetest"); import harness
c = harness.Client(); print("\n".join(sorted(c.tools))); c.close()'
}

consumers () {
  # Docker keeps the name a container was started with in .Config.Image, also
  # after the tag moved on, so this finds consumers still on an old image.
  local live; live=$(image_id "$LIVE")
  local cid ref id
  for cid in $(docker ps -q); do
    ref=$(docker inspect -f '{{.Config.Image}}' "$cid")
    case "$ref" in "$AEM_IMAGE_REPO":*) ;; *) continue ;; esac
    id=$(docker inspect -f '{{.Image}}' "$cid")
    if [ "$id" = "$live" ]; then
      echo "  $(docker inspect -f '{{.Name}}' "$cid")  live image"
    else
      echo "  $(docker inspect -f '{{.Name}}' "$cid")  OLD image ${id:7:12}: restart its consumer"
    fi
  done
}

status () {
  say "live"
  local id; id=$(image_id "$LIVE") || fail "$LIVE missing"
  echo "  $LIVE = ${id:7:12}  version $(version_of "$LIVE")  revision $(label "$LIVE" org.opencontainers.image.revision)"
  echo "  source: version $(source_version), HEAD $(git rev-parse --short HEAD)"
  say "running consumers"
  consumers
}

build () {
  local v rev tag
  v=$(source_version); [ -n "$v" ] || fail "no serverVersion in main.go"
  tag="$AEM_IMAGE_REPO:v$v"
  say "1/5 source"
  if [ -n "$(git status --porcelain --untracked-files=no)" ]; then
    fail "uncommitted changes. Commit first (the hooks check it), so the image matches a revision"
  fi
  rev=$(git rev-parse --short HEAD)
  if [ "$(version_of "$LIVE")" = "$v" ] && [ "$(label "$LIVE" org.opencontainers.image.revision)" != "$rev" ]; then
    fail "v$v is already live from another revision. Raise serverVersion in main.go"
  fi
  echo "  v$v from $rev"
  say "2/5 private-data check over all tracked files"
  scripts/check-private.sh --all
  say "3/5 vet and unit tests"
  GOMAXPROCS=2 go vet ./...
  GOMAXPROCS=2 go test -p 2 ./...
  say "4/5 candidate image $tag"
  docker build -q --label org.opencontainers.image.version="$v" \
    --label org.opencontainers.image.revision="$rev" -t "$tag" . >/dev/null
  echo "  $(image_id "$tag" | cut -c8-19)"
  say "5/5 FULL live suite against the candidate (about 30 minutes)"
  ANYTYPE_MCP_IMAGE="$tag" ANYTYPE_MCP_LAUNCHER="$AEM_LAUNCHER" \
    timeout 3600 python3 livetest/run.py < /dev/null || fail "live suite failed; v$v is NOT tested"
  mkdir -p "$AEM_STATE_DIR"
  printf 'TESTED_TAG=%q\nTESTED_ID=%q\nTESTED_REV=%q\nTESTED_AT=%q\n' \
    "$tag" "$(image_id "$tag")" "$rev" "$(date -u +%FT%TZ)" > "$STATE.tested"
  echo; echo "v$v tested. Next: scripts/release.sh golive [--restart]"
}

restart_consumers () {
  [ "${#AEM_RESTART[@]}" -gt 0 ] || { echo "  no AEM_RESTART commands in local.env"; return; }
  local cmd
  for cmd in "${AEM_RESTART[@]}"; do
    echo "  $cmd"
    bash -c "$cmd" || echo "  FAILED: $cmd (restart it by hand)"
  done
  sleep 15
}

golive () {
  [ -f "$STATE.tested" ] || fail "nothing tested. Run scripts/release.sh build first"
  # shellcheck disable=SC1090
  source "$STATE.tested"
  [ "$(image_id "$TESTED_TAG")" = "$TESTED_ID" ] || fail "$TESTED_TAG changed after its test. Build again"
  local prev prev_v
  prev=$(image_id "$LIVE") || fail "$LIVE missing"
  [ "$prev" != "$TESTED_ID" ] || fail "$TESTED_TAG is already live"
  prev_v=$(version_of "$LIVE")
  local prev_tag="$AEM_IMAGE_REPO:prev-v${prev_v:-${prev:7:12}}"
  say "1/4 keep the live image"
  docker tag "$prev" "$prev_tag"
  printf 'PREV_ID=%q\nPREV_VERSION=%q\nSWITCHED=%q\nNEW_TAG=%q\n' "$prev" "${prev_v:-?}" "$(date -u +%FT%TZ)" "$TESTED_TAG" > "$STATE"
  echo "  $prev_tag = ${prev:7:12}"
  say "2/4 $LIVE = $TESTED_TAG"
  docker tag "$TESTED_TAG" "$LIVE"
  say "3/4 live check through the production launcher: $GOLIVE_SUITES"
  # shellcheck disable=SC2086
  if ! ANYTYPE_MCP_LAUNCHER="$AEM_LAUNCHER" timeout 2700 python3 livetest/run.py $GOLIVE_SUITES < /dev/null; then
    echo "live check failed: rolling back"
    docker tag "$prev" "$LIVE"
    rm -f "$STATE"
    fail "rolled back to ${prev:7:12}"
  fi
  say "4/4 tool list"
  # A failed read must not pass for "unchanged": that is the one answer that
  # would leave the ChatGPT connector stale without anyone noticing.
  local old_tools new_tools
  if old_tools=$(tool_names "$prev_tag") && new_tools=$(tool_names "$LIVE") \
     && [ -n "$old_tools" ] && [ -n "$new_tools" ]; then
    if diff <(printf '%s\n' "$old_tools") <(printf '%s\n' "$new_tools") > "$STATE.tools.diff"; then
      echo "  unchanged ($(printf '%s\n' "$new_tools" | wc -l) tools)"
    else
      sed 's/^/  /' "$STATE.tools.diff"
      echo "  TOOLS CHANGED: refresh the ChatGPT connector, start a new chat"
    fi
  else
    echo "  COULD NOT READ the tool lists: compare them by hand and refresh the"
    echo "  ChatGPT connector if in doubt"
  fi
  if [ "${1:-}" = "--restart" ]; then
    say "restarting consumers"
    restart_consumers
  else
    say "consumers keep the old image until restarted"
    printf '  %s\n' "${AEM_RESTART[@]:-}"
    echo "  (or: scripts/release.sh golive --restart next time)"
  fi
  status
  echo; echo "Undo: scripts/release.sh rollback"
}

rollback () {
  [ -f "$STATE" ] || fail "no release to roll back"
  # shellcheck disable=SC1090
  source "$STATE"
  image_id "$PREV_ID" >/dev/null || fail "previous image ${PREV_ID:7:12} is gone"
  docker tag "$PREV_ID" "$LIVE"
  rm -f "$STATE"
  echo "$LIVE back at v$PREV_VERSION (${PREV_ID:7:12}). Restart the consumers:"
  printf '  %s\n' "${AEM_RESTART[@]:-}"
}

case "${1:-}" in
  status) status ;;
  build) build ;;
  golive) golive "${2:-}" ;;
  rollback) rollback ;;
  *) sed -n '2,13p' "$0"; exit 2 ;;
esac
