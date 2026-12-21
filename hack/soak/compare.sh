#!/usr/bin/env bash
# The check at the end of the soak test: is every file that the application and the remote writer made on the claim and in the
# repository, with the same bytes, and does every file still check itself?
#
# Usage: hack/soak/compare.sh          stops both writers, waits until the Treebind has settled, and compares
#        hack/soak/compare.sh --now    compares now, at once, with the writers running. A file that one of them changed in the
#                                      last minutes can be on one side only, so a difference is no failure of the sync then.
# It exits 0 only when the claim and the repository have the same files with the same contents, and no file of the writers fails
# its own checksum, on either side. It saves what it prints to $SOAK_DIR/compare-<time>.txt.
#
# Before it stops the writers it runs hack/soak/logs.sh, which keeps the logs of the pods in $SOAK_DIR/pod-logs-<time>, because
# the scale of the remote writer deletes its pod and its log. A failure of that is a warning, and the comparison goes on. It
# also keeps what it follows of the log of the remote writer, until the pod ends, in $SOAK_DIR/remote-writer-<time>.log, and
# takes the last line of the writer from it. With --now it does neither: nothing is stopped.
#
# It stops the application writer by creating the file /state/pause in its container, because the measurer that reads the claim
# is in the same pod, and a Deployment of no replicas would take it away. It stops the remote writer by scaling its Deployment
# to 0. The writers stay stopped. To start them again:
#   kubectl -n $SOAK_NAMESPACE exec deploy/soak-app -c app -- rm /state/pause
#   kubectl -n $SOAK_NAMESPACE scale deployment/soak-remote-writer --replicas=1
#
# Settled means that for three intervals of the Treebind (spec.sync.interval) nothing changed in: the head of the branch in the
# repository, the head of the checkout on the claim (.treebind/git/refs/heads/<branch>, which the agent keeps as a loose file),
# status.lastSyncedCommit, the condition Synced and the number of files of the claim, and that the three heads are one commit
# and Synced is True. A Treebind that is held back, for example by the limit of commits in an hour, does not settle: the script
# says so after SOAK_SETTLE_TIMEOUT and compares anyway.
#
# The repository side is read by exec in the pod of the remote, from `git archive` of the branch, with SOAK_REMOTE=local. With
# SOAK_REMOTE=github it is a shallow clone of the branch on this host, into a temporary directory that is deleted at the end, by
# the same ssh as up.sh used: SOAK_DEPLOY_KEY and SOAK_KNOWN_HOSTS, which soak.env has.
#
# Environment: SOAK_SETTLE_TIMEOUT (900 seconds), SOAK_SETTLE_POLL (5 seconds), and those of lib.sh.
set -uo pipefail

here="$(cd "$(dirname "$0")" && pwd)"
# shellcheck source=hack/soak/lib.sh
source "$here/lib.sh"

now_only=0
case "${1:-}" in
  "") ;;
  --now) now_only=1 ;;
  *) soak_fail "usage: hack/soak/compare.sh [--now]" ;;
esac
[ "$#" -le 1 ] || soak_fail "usage: hack/soak/compare.sh [--now]"
SOAK_SETTLE_TIMEOUT="${SOAK_SETTLE_TIMEOUT:-900}"
SOAK_SETTLE_POLL="${SOAK_SETTLE_POLL:-5}"
soak_connect || soak_fail "the kind cluster $SOAK_CLUSTER is not there"
if [ "$SOAK_REMOTE" = github ]; then
  [ -f "${SOAK_DEPLOY_KEY:-}" ] && [ -f "${SOAK_KNOWN_HOSTS:-}" ] || soak_fail "SOAK_DEPLOY_KEY and SOAK_KNOWN_HOSTS have to name the files that up.sh was given"
fi

stamp="$(date -u +%Y%m%dT%H%M%SZ)"
report="$SOAK_DIR/compare-$stamp.txt"
writer_log="$SOAK_DIR/remote-writer-$stamp.log"
scratch="$(mktemp -d)"
trap 'rm -rf "$scratch"' EXIT
lib_text="$(cat "$here/writer-lib.sh")"

git_host() { GIT_TERMINAL_PROMPT=0 GIT_SSH_COMMAND="$(soak_host_ssh)" git "$@"; }

# What the branch of the repository is at.
remote_head() {
  if [ "$SOAK_REMOTE" = local ]; then
    soak_in_remote git -c safe.directory='*' -C /srv/sample.git rev-parse --verify -q "refs/heads/$SOAK_BRANCH" 2>/dev/null
  else
    git_host ls-remote --heads "$SOAK_REPO_URL" "refs/heads/$SOAK_BRANCH" 2>/dev/null | cut -f1
  fi
}

# What the checkout of the agent on the claim is at.
claim_head() { soak_in_measurer cat "/claim/.treebind/git/refs/heads/$SOAK_BRANCH" 2>/dev/null | tr -d '[:space:]'; }

tb_field() { k -n "$SOAK_NAMESPACE" get treebind "$SOAK_TREEBIND" -o "jsonpath=$1" 2>/dev/null; }

# seconds TEXT turns 30s, 1m or 1m30s into seconds.
seconds() {
  # A Go duration, such as 1m30s or 500ms. Units below a second count as their fraction of one, and the sum is rounded down.
  awk -v t="$1" 'BEGIN { s = 0; while (match(t, /^[0-9]+(\.[0-9]+)?(ns|us|ms|h|m|s)/)) { tok = substr(t, 1, RLENGTH); t = substr(t, RLENGTH + 1); match(tok, /^[0-9]+(\.[0-9]+)?/); n = substr(tok, 1, RLENGTH) + 0; u = substr(tok, RLENGTH + 1); s += n * (u == "h" ? 3600 : u == "m" ? 60 : u == "s" ? 1 : u == "ms" ? 0.001 : u == "us" ? 0.000001 : 0.000000001) } printf "%d", s }'
}

claim_files() { soak_in_measurer sh -c "find /claim/$SOAK_SUBPATH -type f | wc -l" 2>/dev/null | tr -d '[:space:]'; }

# keep_logs copies the logs of the pods out of the node, while the pod of the remote writer is there, and says so when it cannot.
# lib.sh exports SOAK_REPO_URL, and refuses to be sourced again by a script that finds it set with SOAK_REMOTE=local, so logs.sh,
# which does not use it, is started without it.
keep_logs() {
  echo "Keeping the logs of the pods."
  env -u SOAK_REPO_URL "$here/logs.sh" || echo "WARNING: hack/soak/logs.sh did not keep all of the logs of the pods, and the pod of the remote writer is deleted next, with its log. The comparison goes on."
}

stop_writers() {
  echo "Stopping the writers."
  k -n "$SOAK_NAMESPACE" exec "deploy/$SOAK_APP" -c app -- touch /state/pause || echo "WARNING: could not pause the application writer"
  # The pod and its log are gone after the scale, so the log is followed into a file of $SOAK_DIR until the pod ends: the writer
  # says a last line when it is told to stop. The follow starts at the start of the log that kubectl has, and not at its end.
  local wpod follow=""
  wpod="$(k -n "$SOAK_NAMESPACE" get pod -l "app.kubernetes.io/name=$SOAK_WRITER" -o name 2>/dev/null | head -n 1)"
  if [ -n "$wpod" ]; then
    k -n "$SOAK_NAMESPACE" logs -f "$wpod" >"$writer_log" 2>/dev/null &
    follow=$!
  fi
  k -n "$SOAK_NAMESPACE" scale "deployment/$SOAK_WRITER" --replicas=0 || echo "WARNING: could not scale the remote writer to 0"
  k -n "$SOAK_NAMESPACE" wait --for=delete pod -l "app.kubernetes.io/name=$SOAK_WRITER" --timeout=120s >/dev/null 2>&1 || true
  if [ -n "$follow" ]; then
    kill "$follow" 2>/dev/null || true
    wait "$follow" 2>/dev/null || true
  fi
  # The change that the application writer was making ends within a second or two. Its counter then stays where it is.
  local first second
  first="$(k -n "$SOAK_NAMESPACE" exec "deploy/$SOAK_APP" -c app -- cat /state/counter 2>/dev/null)"
  sleep 4
  second="$(k -n "$SOAK_NAMESPACE" exec "deploy/$SOAK_APP" -c app -- cat /state/counter 2>/dev/null)"
  if [ -z "$first" ] || [ "$first" != "$second" ]; then
    echo "WARNING: the counter of the application writer moved from '$first' to '$second' after it was paused"
  fi
  echo "The application writer is paused at change ${second:-?}; the remote writer is scaled to 0."
}

# wait_until_settled sets SETTLED to 1 or 0 and says why.
wait_until_settled() {
  local interval_text interval hold deadline rh ch st cond files fp last_fp="" stable_since="" agree
  interval_text="$(tb_field '{.spec.sync.interval}')"
  interval="$(seconds "$interval_text")"
  [ "$interval" -gt 0 ] || interval=30
  hold=$((interval * 3))
  echo "Waiting until the Treebind has settled: the heads and the status unchanged and equal for $hold seconds (3 intervals of $interval_text), for at most $SOAK_SETTLE_TIMEOUT seconds."
  deadline=$((SECONDS + SOAK_SETTLE_TIMEOUT))
  SETTLED=0
  while true; do
    rh="$(remote_head)"
    ch="$(claim_head)"
    st="$(tb_field '{.status.lastSyncedCommit}')"
    cond="$(tb_field '{.status.conditions[?(@.type=="Synced")].status}')"
    files="$(claim_files)"
    fp="$rh $ch $st $cond $files"
    agree=0
    if [ -n "$rh" ] && [ "$rh" = "$st" ] && { [ -z "$ch" ] || [ "$ch" = "$rh" ]; } && [ "$cond" = True ]; then
      agree=1
    fi
    if [ "$agree" -eq 1 ]; then
      if [ -z "$stable_since" ] || [ "$fp" != "$last_fp" ]; then
        stable_since=$SECONDS
      fi
      if [ $((SECONDS - stable_since)) -ge "$hold" ]; then
        SETTLED=1
        SETTLE_TEXT="settled after $((SECONDS - deadline + SOAK_SETTLE_TIMEOUT)) seconds at ${rh:0:12}"
        return 0
      fi
    else
      stable_since=""
    fi
    last_fp="$fp"
    if [ "$SECONDS" -ge "$deadline" ]; then
      SETTLE_TEXT="NOT SETTLED after $SOAK_SETTLE_TIMEOUT seconds: repository ${rh:0:12}, checkout ${ch:0:12}, lastSyncedCommit ${st:0:12}, Synced '$cond', $files files on the claim"
      return 0
    fi
    sleep "$SOAK_SETTLE_POLL"
  done
}

# The manifest and the failed checks of the claim, and of the repository, as tree_report prints them.
read_claim() {
  soak_in_measurer sh -c "$lib_text
tree_report \"\$1\"" soak-tree "/claim/$SOAK_SUBPATH" >"$scratch/claim.report" 2>"$scratch/claim.err"
}

read_repository() {
  if [ "$SOAK_REMOTE" = local ]; then
    soak_in_remote sh -c "$lib_text
d=\$(mktemp -d) || exit 1
git -c safe.directory='*' -C /srv/sample.git archive \"refs/heads/$SOAK_BRANCH\" | tar -x -C \"\$d\" || { rm -rf \"\$d\"; echo 'git archive failed' >&2; exit 1; }
tree_report \"\$d\"
rm -rf \"\$d\"" soak-tree >"$scratch/repo.report" 2>"$scratch/repo.err"
  else
    git_host clone -q --depth 1 --branch "$SOAK_BRANCH" --single-branch --no-tags "$SOAK_REPO_URL" "$scratch/clone" 2>"$scratch/repo.err" || return 1
    sh -c "$lib_text
tree_report \"\$1\"" soak-tree "$scratch/clone" >"$scratch/repo.report" 2>>"$scratch/repo.err"
  fi
}

# list TITLE FILE prints the lines of a file, the first 50, under a title with their number.
list() {
  local count
  count="$(grep -c '' "$2" || true)"
  echo "$1: $count"
  head -n 50 "$2" | sed 's/^/    /'
  [ "$count" -le 50 ] || echo "    ... and $((count - 50)) more"
}

commit_counts() {
  local total agent writer other
  if [ "$SOAK_REMOTE" = local ]; then
    local out
    out="$(soak_in_remote sh -c "g='git -c safe.directory=* -C /srv/sample.git'; b=refs/heads/$SOAK_BRANCH; \$g rev-list --count \$b; \$g rev-list --count --author=treebind-bot \$b; \$g rev-list --count --author='soak remote writer' \$b" 2>/dev/null)"
    total="$(sed -n 1p <<<"$out")"
    agent="$(sed -n 2p <<<"$out")"
    writer="$(sed -n 3p <<<"$out")"
  else
    # The history without the files, so that it costs little: a server that cannot filter sends all of it.
    git_host clone -q --bare --filter=blob:none --single-branch --branch "$SOAK_BRANCH" --no-tags "$SOAK_REPO_URL" "$scratch/history" 2>/dev/null || true
    total="$(git -C "$scratch/history" rev-list --count "refs/heads/$SOAK_BRANCH" 2>/dev/null)"
    agent="$(git -C "$scratch/history" rev-list --count --author=treebind-bot "refs/heads/$SOAK_BRANCH" 2>/dev/null)"
    writer="$(git -C "$scratch/history" rev-list --count --author='soak remote writer' "refs/heads/$SOAK_BRANCH" 2>/dev/null)"
  fi
  if [[ "$total" =~ ^[0-9]+$ ]] && [[ "$agent" =~ ^[0-9]+$ ]] && [[ "$writer" =~ ^[0-9]+$ ]]; then
    other=$((total - agent - writer))
    echo "Commits on the branch $SOAK_BRANCH: $total, of them $agent by the agent (treebind-bot), $writer by the remote writer, $other by others"
  else
    echo "Commits on the branch $SOAK_BRANCH: not available"
  fi
  echo "Application writer, its last line: $(k -n "$SOAK_NAMESPACE" logs "deploy/$SOAK_APP" -c app --tail=300 2>/dev/null | grep '^heartbeat' | tail -n 1)"
  if [ "$now_only" -eq 0 ]; then
    echo "Remote writer, its last line:      $(grep 'heartbeat' "$writer_log" 2>/dev/null | tail -n 1)"
  else
    echo "Remote writer, its last line:      $(k -n "$SOAK_NAMESPACE" logs "deploy/$SOAK_WRITER" --tail=300 2>/dev/null | grep 'heartbeat' | tail -n 1)"
  fi
}

main() {
  local rc=0
  echo "Soak comparison, $(soak_now)"
  echo "Treebind $SOAK_NAMESPACE/$SOAK_TREEBIND in the cluster $SOAK_CLUSTER, repository: $(soak_repo_label), branch $SOAK_BRANCH, directory $SOAK_SUBPATH"
  SETTLED=0
  SETTLE_TEXT="not waited for (--now)"
  if [ "$now_only" -eq 1 ]; then
    echo "WARNING: --now: the writers are running. A file that one of them changed in the last minutes can be on one side only, or have two versions, and that is no failure of the sync. Run without --now to stop the writers and wait."
  else
    keep_logs
    stop_writers
    wait_until_settled
  fi
  echo "Settled: $SETTLE_TEXT"
  if [ "$now_only" -eq 0 ] && [ "$SETTLED" -eq 0 ]; then
    echo "The Treebind did not settle. The comparison below is of what is there now, and a difference can be a change that has not travelled yet."
  fi
  : >"$scratch/claim.report"
  : >"$scratch/repo.report"
  read_claim || { echo "FAIL: the claim could not be read: $(head -c 300 "$scratch/claim.err")"; rc=1; }
  read_repository || { echo "FAIL: the repository could not be read: $(head -c 300 "$scratch/repo.err")"; rc=1; }
  if [ "$rc" -ne 0 ]; then
    echo "RESULT: FAIL (a side could not be read)"
    return 1
  fi

  awk -F'\t' -v OFS='\t' '
    FNR == NR { if ($1 == "M") claim[$2] = $3; next }
    $1 == "M" { repo[$2] = $3 }
    END {
      for (p in claim) { if (!(p in repo)) print "ONLYCLAIM", p; else if (claim[p] != repo[p]) print "DIFF", p, claim[p], repo[p] }
      for (p in repo) if (!(p in claim)) print "ONLYREPO", p
    }' "$scratch/claim.report" "$scratch/repo.report" | LC_ALL=C sort >"$scratch/diff"
  awk -F'\t' '$1 == "ONLYCLAIM" { print $2 }' "$scratch/diff" >"$scratch/only-claim"
  awk -F'\t' '$1 == "ONLYREPO" { print $2 }' "$scratch/diff" >"$scratch/only-repo"
  awk -F'\t' '$1 == "DIFF" { print $2 "  claim " substr($3, 1, 12) "  repository " substr($4, 1, 12) }' "$scratch/diff" >"$scratch/differ"
  awk -F'\t' '$1 == "B" { print $2 ": " $3 }' "$scratch/claim.report" >"$scratch/bad-claim"
  awk -F'\t' '$1 == "B" { print $2 ": " $3 }' "$scratch/repo.report" >"$scratch/bad-repo"

  local n_claim n_repo
  n_claim="$(grep -c '^M' "$scratch/claim.report" || true)"
  n_repo="$(grep -c '^M' "$scratch/repo.report" || true)"
  echo
  echo "Files on the claim: $n_claim. Files in the repository: $n_repo."
  list "Files only on the claim" "$scratch/only-claim"
  list "Files only in the repository" "$scratch/only-repo"
  list "Files that differ" "$scratch/differ"
  list "Files of the writers that fail their own checksum on the claim" "$scratch/bad-claim"
  list "Files of the writers that fail their own checksum in the repository" "$scratch/bad-repo"
  echo
  commit_counts

  local bad=0 f
  for f in only-claim only-repo differ bad-claim bad-repo; do
    [ ! -s "$scratch/$f" ] || bad=1
  done
  echo
  if [ "$bad" -eq 0 ] && [ "$n_claim" -gt 0 ]; then
    echo "RESULT: PASS: the claim and the repository have the same $n_claim files, and every file of the writers checks itself."
    rc=0
  else
    echo "RESULT: FAIL: see the lists above."
    rc=1
  fi
  if [ "$now_only" -eq 0 ]; then
    echo
    echo "The writers are stopped. To start them again:"
    echo "  kubectl --kubeconfig $SOAK_KUBECONFIG -n $SOAK_NAMESPACE exec deploy/$SOAK_APP -c app -- rm /state/pause"
    echo "  kubectl --kubeconfig $SOAK_KUBECONFIG -n $SOAK_NAMESPACE scale deployment/$SOAK_WRITER --replicas=1"
  fi
  return $rc
}

main 2>&1 | tee "$report"
status=${PIPESTATUS[0]}
echo "Saved to $report"
exit "$status"
