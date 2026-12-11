#!/bin/sh
# The application of the soak test: it writes files under app/ of the synced directory, all the time, as an application
# would. Each change is one of: a new file, a line appended to a text file, a text file written again, a file renamed, a file
# deleted. Every file checks itself (writer-lib.sh), the number of files stays between SOAK_MIN_FILES and SOAK_MAX_FILES, and
# the history that the changes make in Git grows for ever. It writes nothing else to the directory: its counter is in a small
# file in /state, which is not synced.
#
# It runs in the pod of hack/soak/manifests/app.yaml, as a user that is not root, from a ConfigMap that hack/soak/up.sh makes
# of this file and of writer-lib.sh. It stops making changes while the file /state/pause is there, which is how
# hack/soak/compare.sh stops it without stopping the pod that has the measurer in it. It says one line a minute: the counter,
# the number of files and the number of errors.
#
# Environment:
#   SOAK_APP_ROOT          /data/app   where it writes
#   SOAK_STATE_DIR         /state      where its counter and the file pause are
#   SOAK_APP_INTERVAL      120         seconds between two changes
#   SOAK_APP_BURST_EVERY   900         seconds between two bursts, of 1 to 20 changes made one after the other, 0 for none
#   SOAK_HEARTBEAT         60          seconds between two lines
#   and those of writer-lib.sh: SOAK_SEED, SOAK_MIN_FILES, SOAK_MAX_FILES, SOAK_MAX_KIB, SOAK_BINARY_ONE_IN
set -u

here=$(dirname "$0")
# shellcheck source=hack/soak/writer-lib.sh
. "$here/writer-lib.sh"

ROOT="${SOAK_APP_ROOT:-/data/app}"
STATE="${SOAK_STATE_DIR:-/state}"
INTERVAL="${SOAK_APP_INTERVAL:-120}"
BURST_EVERY="${SOAK_APP_BURST_EVERY:-900}"
HEARTBEAT="${SOAK_HEARTBEAT:-60}"

# Files that the agent can write too: group-writable, as docs/pod-security.md says.
umask 0002
mkdir -p "$ROOT" "$STATE" || exit 1
# A file that a kill left half built.
find "$ROOT" -name '.soak-tmp.*' -exec rm -f {} + 2>/dev/null

# Continue from the highest number that the counter file or a file of the tree has, so that a new pod does not make a name
# that is there.
COUNTER=0
if [ -f "$STATE/counter" ]; then
  read -r COUNTER <"$STATE/counter" || COUNTER=0
fi
highest=$(highest_counter "$ROOT")
[ "$highest" -gt "$COUNTER" ] && COUNTER=$highest

stop=0
trap 'stop=1' TERM INT

files() { files_of "$ROOT" | wc -l; }

heartbeat() {
  paused=
  [ -f "$STATE/pause" ] && paused=' paused=1'
  printf 'heartbeat %s counter=%s files=%s errors=%s%s\n' "$(date -u +%Y-%m-%dT%H:%M:%SZ)" "$COUNTER" "$(files)" "$ERRORS" "$paused"
}

# step makes one change, and saves the counter.
step() {
  change "$ROOT" || true
  printf '%s\n' "$COUNTER" >"$STATE/counter.new" && mv "$STATE/counter.new" "$STATE/counter"
}

printf 'start %s root=%s counter=%s files=%s interval=%s burst_every=%s min=%s max=%s seed=%s\n' \
  "$(date -u +%Y-%m-%dT%H:%M:%SZ)" "$ROOT" "$COUNTER" "$(files)" "$INTERVAL" "$BURST_EVERY" "$MIN_FILES" "$MAX_FILES" "$SEED"

t=$(now)
next_change=$t
next_heartbeat=$((t + HEARTBEAT))
next_burst=$((t + BURST_EVERY))
while [ "$stop" -eq 0 ]; do
  t=$(now)
  if [ ! -f "$STATE/pause" ] && [ "$t" -ge "$next_change" ]; then
    n=$(files)
    if [ "$n" -lt "$MIN_FILES" ]; then
      # The first files, made one after the other: the tree starts with the least that it may have.
      failed_before=$ERRORS
      while [ "$n" -lt "$MIN_FILES" ] && [ "$stop" -eq 0 ] && [ ! -f "$STATE/pause" ] && [ $((ERRORS - failed_before)) -lt 20 ]; do
        step
        n=$(files)
      done
      printf 'filled %s counter=%s files=%s\n' "$(date -u +%Y-%m-%dT%H:%M:%SZ)" "$COUNTER" "$n"
    elif [ "$BURST_EVERY" -gt 0 ] && [ "$t" -ge "$next_burst" ]; then
      reseed $((COUNTER + 7919))
      pick 20
      burst=$((P + 1))
      printf 'burst %s changes=%s\n' "$(date -u +%Y-%m-%dT%H:%M:%SZ)" "$burst"
      while [ "$burst" -gt 0 ] && [ "$stop" -eq 0 ] && [ ! -f "$STATE/pause" ]; do
        step
        burst=$((burst - 1))
      done
      next_burst=$(($(now) + BURST_EVERY))
    else
      step
    fi
    next_change=$(($(now) + INTERVAL))
  fi
  if [ "$t" -ge "$next_heartbeat" ]; then
    heartbeat
    next_heartbeat=$((t + HEARTBEAT))
  fi
  # A second, which a signal ends at once.
  sleep 1 &
  wait $!
done
heartbeat
echo "stopped $(date -u +%Y-%m-%dT%H:%M:%SZ)"
