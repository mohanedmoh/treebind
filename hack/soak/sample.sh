#!/usr/bin/env bash
# The record of the soak test. It runs on the host until it is killed, and every SOAK_SAMPLE_INTERVAL seconds it appends one line
# of JSON to $SOAK_DIR/samples.jsonl, and a line of text to $SOAK_DIR/events.log for each change since the line before.
#
# Usage: nohup hack/soak/sample.sh >/dev/null 2>&1 &
# It keeps no state of its own: the line before is the last line of samples.jsonl, so a new run of the script goes on where the
# last stopped, and a gap in the record is said in events.log. A command that fails leaves its field null and puts the reason in
# the list "err" of the line, and the loop goes on.
#
# A line has: t, the time (UTC); c, one entry for each container of the operator (operator-1, operator-2), the sync pod (sync),
# the application (app), the remote writer (writer) and, with SOAK_REMOTE=local, the Git remote (remote): r the role, n the
# container, p the pod, cpu the millicores and mem the MiB that metrics-server says, rs the restart count, rdy false when the
# container is not ready, and last, for a container whose last state is terminated, the reason, the exit code and the time it
# ended; tb, the status of the Treebind: its conditions as [status, reason] by type, lastSyncedCommit (commit) and lastSyncTime
# (at); claim, in KiB, the size of .treebind (tb) and of the synced directory (sub), the number of its files, and the size and the
# free space of the volume; repo, with SOAK_REMOTE=local, the head, the number of commits and the size in KiB of the remote's
# repository; node, the CPU and the memory of the node by metrics-server, and dk the MiB that docker says the node container
# uses, which is what the host pays; err.
#
# The CPU and the memory are those of the metrics API of metrics-server, which `kubectl top pod --containers` prints rounded to
# whole millicores and MiB; this reads the API itself (kubectl get --raw) for the unrounded figures.
#
# Environment: SOAK_SAMPLE_INTERVAL (60), and those of lib.sh. SOAK_DIR is where the files are (./soak-data).
set -uo pipefail

here="$(cd "$(dirname "$0")" && pwd)"
# shellcheck source=hack/soak/lib.sh
source "$here/lib.sh"

SOAK_SAMPLE_INTERVAL="${SOAK_SAMPLE_INTERVAL:-60}"
[[ "$SOAK_SAMPLE_INTERVAL" =~ ^[1-9][0-9]*$ ]] || soak_fail "SOAK_SAMPLE_INTERVAL is '$SOAK_SAMPLE_INTERVAL': a number of seconds"
samples="$SOAK_DIR/samples.jsonl"
events="$SOAK_DIR/events.log"
# The kubectl of the samples: one cluster, and an end to a call that hangs.
K=("$KUBECTL" --kubeconfig "$SOAK_KUBECONFIG" --context "kind-$SOAK_CLUSTER" --request-timeout=30s)

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

# try NAME FILE COMMAND... runs the command with its output in the file, and notes why when it fails.
try() {
  local name="$1" file="$2"
  shift 2
  if ! timeout 60 "$@" >"$tmp/$file" 2>"$tmp/$file.err"; then
    printf '%s: %s\n' "$name" "$(head -c 160 "$tmp/$file.err" | tr '\n' ' ')" >>"$tmp/errors"
    : >"$tmp/$file"
  fi
}

# number VALUE prints it when it is a whole number, and null when it is not.
number() { [[ "$1" =~ ^[0-9]+$ ]] && printf '%s' "$1" || printf 'null'; }

# value FILE KEY prints the text after KEY= on a line of the file.
value() { sed -n "s/^$2=//p" "$tmp/$1" | head -n 1; }

# docker_mib prints the memory in MiB that a line of docker stats says, such as 735.2MiB / 7.7GiB.
docker_mib() {
  awk '{ n = $1; u = n; sub(/^[0-9.]+/, "", u); sub(/[A-Za-z]+$/, "", n)
    f = (u == "KiB") ? 1 / 1024 : (u == "MiB") ? 1 : (u == "GiB") ? 1024 : (u == "B") ? 1 / 1048576 : 0
    if (f > 0 && n != "") printf "%.1f", n * f; else printf "null"; exit }' <<<"$1"
}

# The program that builds the containers of the line, from the pods and the metrics. The operator has two pods, which are
# numbered by the time they were made.
containers_jq='
def parse_cpu: capture("^(?<n>[0-9.]+)(?<u>[a-z]*)$") | (.n | tonumber) * ({"n": 0.000001, "u": 0.001, "m": 1, "": 1000}[.u] // 1);
def parse_mem: capture("^(?<n>[0-9.]+)(?<u>[A-Za-z]*)$") | (.n | tonumber) * ({"": 1, "Ki": 1024, "Mi": 1048576, "Gi": 1073741824, "K": 1000, "M": 1000000, "G": 1000000000}[.u] // 1);
def r1: (. * 10 | round) / 10;
($pods[0] // {items: []}) as $p
| ($metrics[0] // {items: []}) as $m
| ([ $m.items[]? | .metadata.namespace as $ns | .metadata.name as $pn | .containers[]? | {key: ($ns + "/" + $pn + "/" + .name), value: .usage} ] | from_entries) as $usage
| [ $p.items[]?
    | .metadata.namespace as $pns | .metadata.name as $pn
    | (if ($pns == $opns and ($pn | startswith("treebind-controller-manager-"))) then "operator"
       elif ($pns == $ns and ($pn | startswith($tb + "-sync-"))) then "sync"
       elif ($pns == $ns and ($pn | startswith("soak-app-"))) then "app"
       elif ($pns == $ns and ($pn | startswith("soak-remote-writer-"))) then "writer"
       elif ($pns == $rns and ($pn | startswith("git-remote-ssh-"))) then "remote"
       else empty end) as $role
    | {role: $role, pod: $pn, ns: $pns, uid: ((.metadata.uid // "")[0:8]), made: .metadata.creationTimestamp, statuses: [.status.containerStatuses[]?]} ] as $pods
| ([ $pods[] | select(.role == "operator") ] | sort_by(.made, .pod) | map(.pod)) as $operators
| [ $pods[] as $o | $o.statuses[]
    | ($usage[$o.ns + "/" + $o.pod + "/" + .name]) as $u
    | {r: (if $o.role == "operator" then "operator-" + (($operators | index($o.pod)) + 1 | tostring) else $o.role end),
       n: .name, p: $o.pod, u: $o.uid,
       cpu: (if $u then ($u.cpu | parse_cpu | r1) else null end),
       mem: (if $u then ($u.memory | parse_mem | . / 1048576 | r1) else null end),
       rs: .restartCount}
      + (if .ready then {} else {rdy: false} end)
      + (if .lastState.terminated then {last: {reason: .lastState.terminated.reason, exit: .lastState.terminated.exitCode, at: .lastState.terminated.finishedAt}} else {} end) ]
| sort_by(.r, .n)'

# The program that builds the line.
line_jq='
def parse_cpu: capture("^(?<n>[0-9.]+)(?<u>[a-z]*)$") | (.n | tonumber) * ({"n": 0.000001, "u": 0.001, "m": 1, "": 1000}[.u] // 1);
def parse_mem: capture("^(?<n>[0-9.]+)(?<u>[A-Za-z]*)$") | (.n | tonumber) * ({"": 1, "Ki": 1024, "Mi": 1048576, "Gi": 1073741824, "K": 1000, "M": 1000000, "G": 1000000000}[.u] // 1);
def r1: (. * 10 | round) / 10;
($treebind[0]) as $t
| ($nodes[0] // {items: []}) as $n
| {t: $t_now,
   c: $containers[0],
   tb: (if $t == null then null else {
         gen: $t.metadata.generation,
         cond: ([ $t.status.conditions[]? | {key: .type, value: [.status, .reason]} ] | from_entries),
         commit: $t.status.lastSyncedCommit,
         at: $t.status.lastSyncTime } end),
   claim: $claim,
   repo: $repo,
   node: (if ($n.items | length) > 0 then {cpu: ($n.items[0].usage.cpu | parse_cpu | r1), mem: ($n.items[0].usage.memory | parse_mem | . / 1048576 | r1)} else null end),
   dk: $dk,
   err: $err}'

sample_once() {
  local t_now errors claim_script
  t_now="$(soak_now)"
  : >"$tmp/errors"
  try pods pods.json "${K[@]}" get pods -A -o json
  try metrics metrics.json "${K[@]}" get --raw /apis/metrics.k8s.io/v1beta1/pods
  try node-metrics nodes.json "${K[@]}" get --raw /apis/metrics.k8s.io/v1beta1/nodes
  try treebind treebind.json "${K[@]}" -n "$SOAK_NAMESPACE" get treebind "$SOAK_TREEBIND" -o json
  claim_script="echo tb=\$(du -sk /claim/.treebind | cut -f1); echo sub=\$(du -sk /claim/$SOAK_SUBPATH | cut -f1); echo files=\$(find /claim/$SOAK_SUBPATH -type f | wc -l); df -Pk /claim | awk 'NR==2 {print \"size=\" \$2; print \"avail=\" \$4}'"
  # du and find can say that a file went while they ran, and what they printed is still good, so the status is not asked about.
  try claim claim.txt "${K[@]}" -n "$SOAK_NAMESPACE" exec "deploy/$SOAK_APP" -c measurer -- sh -c "{ $claim_script; } 2>/dev/null; true"
  if [ "$SOAK_REMOTE" = local ]; then
    try repo repo.txt "${K[@]}" -n "$SOAK_REMOTE_NAMESPACE" exec "deploy/$SOAK_REMOTE_DEPLOY" -c sshd -- sh -c \
      "g='git -c safe.directory=* -C /srv/sample.git'; echo head=\$(\$g rev-parse -q --verify refs/heads/$SOAK_BRANCH | cut -c1-12); echo commits=\$(\$g rev-list --count refs/heads/$SOAK_BRANCH); echo kib=\$(du -sk /srv/sample.git | cut -f1)"
  else
    : >"$tmp/repo.txt"
  fi
  try docker docker.txt docker stats --no-stream --format '{{.MemUsage}}' "$SOAK_CLUSTER-control-plane"

  local claim=null repo=null dk
  if [ -s "$tmp/claim.txt" ]; then
    claim="{\"tb\":$(number "$(value claim.txt tb)"),\"sub\":$(number "$(value claim.txt sub)"),\"files\":$(number "$(value claim.txt files)"),\"size\":$(number "$(value claim.txt size)"),\"avail\":$(number "$(value claim.txt avail)")}"
  fi
  if [ -s "$tmp/repo.txt" ]; then
    repo="{\"head\":$(jq -Rn --arg v "$(value repo.txt head)" 'if $v == "" then null else $v end'),\"commits\":$(number "$(value repo.txt commits)"),\"kib\":$(number "$(value repo.txt kib)")}"
  fi
  dk="null"
  [ -s "$tmp/docker.txt" ] && dk="$(docker_mib "$(head -n 1 "$tmp/docker.txt")")"
  [[ "$dk" =~ ^[0-9.]+$ ]] || dk=null

  local file
  for file in pods metrics nodes treebind; do
    [ -s "$tmp/$file.json" ] && jq -e . "$tmp/$file.json" >/dev/null 2>&1 || : >"$tmp/$file.json"
  done
  jq -c -n --slurpfile pods "$tmp/pods.json" --slurpfile metrics "$tmp/metrics.json" \
    --arg opns "$SOAK_OPERATOR_NAMESPACE" --arg ns "$SOAK_NAMESPACE" --arg rns "$SOAK_REMOTE_NAMESPACE" --arg tb "$SOAK_TREEBIND" \
    "$containers_jq" >"$tmp/containers.json" 2>>"$tmp/errors" || {
    echo "containers: jq failed" >>"$tmp/errors"
    echo null >"$tmp/containers.json"
  }
  errors="$(jq -Rn '[inputs | select(length > 0)]' <"$tmp/errors")"
  jq -c -n --slurpfile treebind "$tmp/treebind.json" --slurpfile nodes "$tmp/nodes.json" --slurpfile containers "$tmp/containers.json" \
    --arg t_now "$t_now" --argjson claim "$claim" --argjson repo "$repo" --argjson dk "$dk" --argjson err "$errors" \
    "$line_jq" >"$tmp/line.json" || return 1
  record_events
  # One write, so that a kill leaves a whole line or none.
  printf '%s\n' "$(cat "$tmp/line.json")" >>"$samples"
}

# The program that says what changed between two lines, as lines of text, a unit separator and what to ask the cluster for. The
# containers and the conditions are compared with the last line that had them: a line in which the cluster could not be read has
# none, and a restart or a change in that time would be lost if the next line were compared with it.
events_jq='
def key: .r + "/" + .n;
def cond_text: if . == null then "none" else (.[0] + "/" + .[1]) end;
($prev[0]) as $a | ($prevc[0]) as $ac | ($prevtb[0]) as $at | ($cur[0]) as $b
| if $a == null then ["\($b.t) START record: first sample of this run, " + (($b.c // []) | length | tostring) + " containers\u001f"]
  else
    ( (($b.t | fromdateiso8601) - ($a.t | fromdateiso8601)) as $gap
      | if $gap > $gapmax then ["\($b.t) SAMPLER-GAP no sample between \($a.t) and \($b.t) (\($gap) seconds)\u001f"] else [] end )
    + ( [ ($b.c // [])[] as $n
          | (($ac.c // []) | map(select(key == ($n | key))) | .[0]) as $o
          | if $o == null then
              (if $ac == null then empty else "\($b.t) APPEARED \($n | key) pod=\($n.p) restarts=\($n.rs)\u001f" end)
            elif $o.p != $n.p then
              "\($b.t) POD-REPLACED \($n | key) \($o.p) -> \($n.p), restarts of the new pod \($n.rs)\u001f\($o.p)"
            elif $o.u != null and $n.u != null and $o.u != $n.u then
              "\($b.t) POD-REPLACED \($n | key) \($o.p) made again with the same name, restarts of the new pod \($n.rs)\u001f\($o.p)"
            elif $n.rs > $o.rs then
              "\($b.t) RESTART \($n | key) pod=\($n.p) restarts=\($o.rs)->\($n.rs) reason=\($n.last.reason // "unknown") exit=\($n.last.exit // "unknown") finished=\($n.last.at // "unknown")\u001f\($n.p)"
            elif ($o.rdy == false) != ($n.rdy == false) then
              "\($b.t) READY \($n | key) pod=\($n.p) " + (if $n.rdy == false then "became not ready" else "became ready again" end) + "\u001f"
            else empty end ] )
    + ( [ ($ac.c // [])[] as $o | select((($b.c // []) | map(select(key == ($o | key))) | length) == 0 and ($b.c // []) != [])
          | "\($b.t) DISAPPEARED \($o | key) pod=\($o.p)\u001f\($o.p)" ] )
    + ( if ($a.tb == null) != ($b.tb == null) then ["\($b.t) TREEBIND " + (if $b.tb == null then "cannot be read" else "can be read again" end) + "\u001f"] else [] end )
    + ( if $b.tb == null or $at == null then []
        else
          ( [ ((($at.tb.cond // {}) | keys) + (($b.tb.cond // {}) | keys) | unique)[] as $type
              | (($at.tb.cond // {})[$type]) as $x | (($b.tb.cond // {})[$type]) as $y
              | select($x != $y)
              | "\($b.t) CONDITION \($type) \($x | cond_text) -> \($y | cond_text)\u001f" ] )
          + ( if $at.tb.gen != $b.tb.gen then ["\($b.t) SPEC-CHANGED generation \($at.tb.gen) -> \($b.tb.gen)\u001f"] else [] end )
        end )
    + ( ((($a.err // []) | map(split(":")[0]) | unique) as $x | (($b.err // []) | map(split(":")[0]) | unique) as $y
          | if $x != $y then ["\($b.t) SAMPLE-ERRORS now \($y | join(",") | if . == "" then "none" else . end) (before \($x | join(",") | if . == "" then "none" else . end))\u001f"] else [] end) )
  end
| .[]'

# record_events writes to events.log what changed between the line before and the line of this sample.
record_events() {
  local prev_line out text pod
  prev_line="$(tail -n 1 "$samples" 2>/dev/null || true)"
  if [ -n "$prev_line" ] && printf '%s' "$prev_line" | jq -e . >/dev/null 2>&1; then
    printf '%s' "$prev_line" >"$tmp/prev.json"
  else
    : >"$tmp/prev.json"
  fi
  tac "$samples" 2>/dev/null | grep -m1 '"c":\[{' >"$tmp/prevc.json" || true
  tac "$samples" 2>/dev/null | grep -m1 '"tb":{' >"$tmp/prevtb.json" || true
  out="$(jq -r -n --slurpfile prev "$tmp/prev.json" --slurpfile prevc "$tmp/prevc.json" --slurpfile prevtb "$tmp/prevtb.json" --slurpfile cur "$tmp/line.json" --argjson gapmax $((SOAK_SAMPLE_INTERVAL * 3 + 30)) "$events_jq" 2>&1)" || {
    echo "events: jq failed: $(printf '%s' "$out" | head -c 200 | tr '\n' ' ')" >>"$tmp/errors"
    return 0
  }
  [ -n "$out" ] || return 0
  while IFS=$'\x1f' read -r text pod; do
    printf '%s\n' "$text" >>"$events"
    # The cause of a restart or of a replaced pod is what Kubernetes says of the pod: its last events.
    if [ -n "$pod" ]; then
      "${K[@]}" get events -A --field-selector "involvedObject.name=$pod" -o json 2>/dev/null |
        jq -r '[.items[]? | select(.reason != "Scheduled" and .reason != "Pulled" and .reason != "Created" and .reason != "Started")] | sort_by(.lastTimestamp // .eventTime) | .[-4:][] | "    event: \(.reason): \(.message | gsub("\n"; " ") | .[0:200])"' >>"$events" 2>/dev/null || true
    fi
  done <<<"$out"
}

while true; do
  started=$SECONDS
  soak_connect >/dev/null 2>&1 || true
  sample_once || echo "$(soak_now) sample failed" >&2
  spent=$((SECONDS - started))
  if [ "$spent" -lt "$SOAK_SAMPLE_INTERVAL" ]; then
    sleep $((SOAK_SAMPLE_INTERVAL - spent))
  fi
done
