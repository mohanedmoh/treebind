#!/bin/sh
# The people of the soak test who push to the repository: every SOAK_REMOTE_INTERVAL seconds it makes a change under remote/ of
# a clone of the branch, commits it and pushes it, as a developer would. It pulls with a rebase before and after a push that the
# host refuses, and tries up to five times. Each change is one of those of writer-lib.sh, and every file checks itself. It
# writes nothing outside remote/, and the application writes nothing there, so a pull of the sync agent never meets a conflict.
#
# It runs in the pod of hack/soak/manifests/remote-writer.yaml, from a ConfigMap that hack/soak/up.sh makes of this file and
# of writer-lib.sh, and the pod installs Git and OpenSSH before it starts this. A new pod clones the branch again and goes on
# from the highest number that the files of remote/ or the message of the last commit of the writer have, so a restart loses
# nothing. A branch that is not there is made only when SOAK_CREATE_BRANCH is 1, which is for the repository of the cluster,
# whose branch is empty at first. It says one line a minute: the counter, the number of files, the errors and the pushes.
#
# Environment:
#   SOAK_REPO_URL           the ssh:// address of the repository
#   SOAK_BRANCH             the branch, which has to exist unless SOAK_CREATE_BRANCH is 1
#   SOAK_CREATE_BRANCH      0
#   SOAK_SSH_KEY            /etc/soak/ssh/id_ed25519
#   SOAK_KNOWN_HOSTS_FILE   /etc/soak/known-hosts/known_hosts
#   SOAK_WORK               /work/repo   where it clones
#   SOAK_REMOTE_INTERVAL    180          seconds between two commits
#   SOAK_REMOTE_BURST_EVERY 900          seconds between two bursts, of 1 to 20 changes in one commit, 0 for none
#   SOAK_HEARTBEAT          60           seconds between two lines
#   and those of writer-lib.sh: SOAK_SEED, SOAK_MIN_FILES, SOAK_MAX_FILES, SOAK_MAX_KIB, SOAK_BINARY_ONE_IN
set -u

here=$(dirname "$0")
# shellcheck source=hack/soak/writer-lib.sh
. "$here/writer-lib.sh"

URL="${SOAK_REPO_URL:?SOAK_REPO_URL is not set}"
BRANCH="${SOAK_BRANCH:?SOAK_BRANCH is not set}"
CREATE_BRANCH="${SOAK_CREATE_BRANCH:-0}"
KEY="${SOAK_SSH_KEY:-/etc/soak/ssh/id_ed25519}"
KNOWN_HOSTS="${SOAK_KNOWN_HOSTS_FILE:-/etc/soak/known-hosts/known_hosts}"
WORK="${SOAK_WORK:-/work/repo}"
INTERVAL="${SOAK_REMOTE_INTERVAL:-180}"
BURST_EVERY="${SOAK_REMOTE_BURST_EVERY:-900}"
HEARTBEAT="${SOAK_HEARTBEAT:-60}"
ERRF="${WORK}.err"

# The host key is checked against the known hosts of the Treebind, and nothing is trusted on first use.
export GIT_SSH_COMMAND="ssh -i $KEY -o IdentitiesOnly=yes -o UserKnownHostsFile=$KNOWN_HOSTS -o GlobalKnownHostsFile=/dev/null -o StrictHostKeyChecking=yes -o BatchMode=yes"
export GIT_TERMINAL_PROMPT=0

stop=0
trap 'stop=1' TERM INT

stamp() { date -u +%Y-%m-%dT%H:%M:%SZ; }
say() { printf '%s %s\n' "$(stamp)" "$*"; }
# nap SECONDS sleeps, and a signal ends it at once.
nap() {
  sleep "$1" &
  wait $!
}

# clone makes the working copy, and waits for the repository when it cannot be reached.
clone() {
  mkdir -p "$(dirname "$WORK")"
  while [ "$stop" -eq 0 ]; do
    rm -rf "$WORK"
    if heads=$(git ls-remote --heads "$URL" "refs/heads/$BRANCH" 2>"$ERRF"); then
      if [ -n "$heads" ]; then
        if git clone -q --branch "$BRANCH" --single-branch "$URL" "$WORK" 2>"$ERRF"; then
          return 0
        fi
      elif [ "$CREATE_BRANCH" = 1 ]; then
        git init -q -b "$BRANCH" "$WORK" && git -C "$WORK" remote add origin "$URL" && return 0
      else
        say "ERROR the branch $BRANCH is not in the repository, and this writer does not make it"
        nap 30
        continue
      fi
    fi
    say "waiting for the repository: $(head -c 300 "$ERRF" | tr '\n' ' ')"
    nap 10
  done
  return 1
}

# highest counter that the clone shows: the files of remote/, and the message of the last commit of this writer, which says the
# numbers of its changes ("remote-writer: changes 12-15").
resume_counter() {
  rc_files=$(highest_counter "$WORK/remote")
  rc_message=$(git -C "$WORK" log -1 --format=%s --grep='^remote-writer: changes ' 2>/dev/null || true)
  rc_message=${rc_message##*-}
  case "$rc_message" in
    '' | *[!0-9]*) rc_message=0 ;;
  esac
  COUNTER=$rc_files
  [ "$rc_message" -gt "$COUNTER" ] && COUNTER=$rc_message
  return 0
}

has_commits() { git -C "$WORK" rev-parse -q --verify HEAD >/dev/null 2>&1; }

# pull brings in what the agent pushed. The two never change the same path, so a rebase needs no decision.
pull() {
  has_commits || return 0
  if ! git -C "$WORK" pull -q --rebase origin "$BRANCH" 2>"$ERRF"; then
    git -C "$WORK" rebase --abort >/dev/null 2>&1
    say "ERROR pull failed: $(head -c 300 "$ERRF" | tr '\n' ' ')"
    return 1
  fi
}

# push sends the branch, and pulls and tries again when the host does not take it, up to five times.
push() {
  p_tries=0
  while [ "$p_tries" -lt 5 ]; do
    if git -C "$WORK" push -q origin "HEAD:refs/heads/$BRANCH" 2>"$ERRF"; then
      PUSHES=$((PUSHES + 1))
      return 0
    fi
    say "push refused or failed, try $((p_tries + 1)) of 5: $(head -c 300 "$ERRF" | tr '\n' ' ')"
    pull || true
    p_tries=$((p_tries + 1))
    # The agent pushes too, and a quick retry meets its next push: wait a little longer each time.
    nap "$p_tries"
  done
  return 1
}

# commit_changes COUNT makes COUNT changes in the clone, commits them as one commit and pushes.
commit_changes() {
  cc_count=$1
  pull || ERRORS=$((ERRORS + 1))
  cc_first=$((COUNTER + 1))
  while [ "$cc_count" -gt 0 ]; do
    change "$WORK/remote" || true
    cc_count=$((cc_count - 1))
  done
  git -C "$WORK" add -A -- remote 2>"$ERRF" || {
    ERRORS=$((ERRORS + 1))
    say "ERROR git add failed: $(head -c 300 "$ERRF" | tr '\n' ' ')"
    return 1
  }
  if git -C "$WORK" diff --cached --quiet; then
    say "nothing to commit after changes $cc_first-$COUNTER"
  else
    git -C "$WORK" commit -q -m "remote-writer: changes $cc_first-$COUNTER" 2>"$ERRF" || {
      ERRORS=$((ERRORS + 1))
      say "ERROR git commit failed: $(head -c 300 "$ERRF" | tr '\n' ' ')"
      return 1
    }
  fi
  # Also the commits that an earlier try could not send.
  push || {
    ERRORS=$((ERRORS + 1))
    say "ERROR the push failed five times: the commit waits for the next change"
  }
}

PUSHES=0
clone || exit 1
git -C "$WORK" config user.name "soak remote writer"
git -C "$WORK" config user.email "soak-remote-writer@example.invalid"
resume_counter
say "start url=$URL branch=$BRANCH counter=$COUNTER files=$(files_of "$WORK/remote" | wc -l) interval=$INTERVAL burst_every=$BURST_EVERY min=$MIN_FILES max=$MAX_FILES seed=$SEED"

t=$(now)
next_change=$t
next_heartbeat=$((t + HEARTBEAT))
next_burst=$((t + BURST_EVERY))
while [ "$stop" -eq 0 ]; do
  t=$(now)
  if [ "$t" -ge "$next_change" ]; then
    n=$(files_of "$WORK/remote" | wc -l)
    if [ "$n" -lt "$MIN_FILES" ]; then
      # The first files, 20 to a commit, one commit after the other.
      while [ "$n" -lt "$MIN_FILES" ] && [ "$stop" -eq 0 ]; do
        commit_changes 20
        n=$(files_of "$WORK/remote" | wc -l)
        [ "$ERRORS" -lt 20 ] || break
      done
      say "filled counter=$COUNTER files=$n"
    elif [ "$BURST_EVERY" -gt 0 ] && [ "$t" -ge "$next_burst" ]; then
      reseed $((COUNTER + 7919))
      pick 20
      say "burst changes=$((P + 1))"
      commit_changes $((P + 1))
      next_burst=$(($(now) + BURST_EVERY))
    else
      commit_changes 1
    fi
    next_change=$(($(now) + INTERVAL))
  fi
  if [ "$t" -ge "$next_heartbeat" ]; then
    say "heartbeat counter=$COUNTER files=$(files_of "$WORK/remote" | wc -l) errors=$ERRORS pushes=$PUSHES"
    next_heartbeat=$((t + HEARTBEAT))
  fi
  nap 1
done
say "heartbeat counter=$COUNTER files=$(files_of "$WORK/remote" | wc -l) errors=$ERRORS pushes=$PUSHES"
say "stopped"
