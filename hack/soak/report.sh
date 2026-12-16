#!/usr/bin/env bash
# Prints the Markdown for the issue, from the record of a soak test: $SOAK_DIR/samples.jsonl and $SOAK_DIR/events.log, which
# hack/soak/sample.sh writes, and the files compare-*.txt of hack/soak/compare.sh. It needs jq, awk and sort, and no cluster.
#
# Usage: hack/soak/report.sh > report.md
# It says: the period and the number of samples; the restarts of each container and what caused them; the CPU in millicores and
# the memory in MiB of each container, the node and the node container: the first sample, the median, the 95th percentile (the
# value at the rank that is 95 percent of the samples, rounded up) and the maximum of the run, and the median of the first and of
# the last tenth of the samples, which is what shows a leak; the size of .treebind at the start and at the end and the growth in a
# day; the files; and the time that a condition of the Treebind spent in a state that is not the good one. The time of a state is
# the sum of the gaps between the samples that found it, and a gap is counted for at most 10 minutes.
#
# Environment: SOAK_DIR, where the record is, ./soak-data when unset.
set -uo pipefail

SOAK_DIR="${SOAK_DIR:-./soak-data}"
samples="$SOAK_DIR/samples.jsonl"
events="$SOAK_DIR/events.log"
[ -s "$samples" ] || {
  echo "FAIL: $samples is not there or is empty" >&2
  exit 1
}
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

# The lines that are whole JSON, which a kill of the sampler in the middle of a write can leave one short of.
jq -cR 'fromjson? // empty' "$samples" >"$tmp/s.jsonl"

# dhms SECONDS prints a time as 13d 23h 5m 2s.
dhms() {
  awk -v s="$1" 'BEGIN { s = int(s); d = int(s / 86400); h = int((s % 86400) / 3600); m = int((s % 3600) / 60); r = s % 60
    out = ""; if (d) out = out d "d "; if (d || h) out = out h "h "; if (d || h || m) out = out m "m "; printf "%s%ds", out, r }'
}

# median and percentile of the numbers that are on the standard input, sorted by sort -n.
median() { sort -n | awk '{ a[NR] = $1 } END { if (!NR) { printf "-"; exit } printf "%.1f", (a[int((NR + 1) / 2)] + a[int(NR / 2) + 1]) / 2 }'; }
percentile() { sort -n | awk -v p="$1" '{ a[NR] = $1 } END { if (!NR) { printf "-"; exit } i = p * NR; if (i > int(i)) i = int(i) + 1; if (i < 1) i = 1; printf "%.1f", a[i] }'; }
maximum() { sort -n | tail -n 1 | awk '{ printf "%.1f", $1 }'; }

samples_n="$(grep -c '' "$tmp/s.jsonl")"
first_t="$(head -n 1 "$tmp/s.jsonl" | jq -r .t)"
last_t="$(tail -n 1 "$tmp/s.jsonl" | jq -r .t)"
first_s="$(jq -n --arg t "$first_t" '$t | fromdateiso8601')"
last_s="$(jq -n --arg t "$last_t" '$t | fromdateiso8601')"
span=$((last_s - first_s))

echo "# Soak test report"
echo
echo "## Period"
echo
echo "- From $first_t to $last_t: $(dhms "$span") ($(awk -v s="$span" 'BEGIN { printf "%.2f", s / 86400 }') days)."
echo "- $samples_n samples, about one every $(awk -v s="$span" -v n="$samples_n" 'BEGIN { if (n > 1) printf "%d", s / (n - 1); else printf "0" }') seconds."
if [ -f "$events" ]; then
  gaps="$(grep -c ' SAMPLER-GAP ' "$events" || true)"
  echo "- The sampler stopped $gaps time(s): a gap in the record."
fi
if [ -f "$SOAK_DIR/setup.txt" ]; then
  echo
  echo "Setup, from \`setup.txt\`:"
  echo
  echo '```'
  cat "$SOAK_DIR/setup.txt"
  echo '```'
fi

echo
echo "## Data loss or duplication"
echo
shopt -s nullglob
compares=("$SOAK_DIR"/compare-*.txt)
if [ "${#compares[@]}" -eq 0 ]; then
  echo "No comparison was run. Run \`hack/soak/compare.sh\` when the writers are to stop."
else
  for file in "${compares[@]}"; do
    echo "- \`$(basename "$file")\`: $(grep -m1 '^Settled:' "$file" || echo 'Settled: not said'). $(grep -m1 '^RESULT:' "$file" || echo 'RESULT: not said')"
  done
fi

echo
echo "## Restarts and their causes"
echo
# One row for each container that was seen. The restarts are counted from the samples, by the restart count that the cluster keeps
# for each pod, so a restart that the sampler was not there to see is in it. The causes are those in events.log, which has one line for each restart that the sampler saw.
jq -r '.c[]? | [.r + "/" + .n, .p + "/" + (.u // ""), .rs] | @tsv' "$tmp/s.jsonl" |
  awk -F'\t' '{ k = $1; seen[k] = 1
      # The same pod with a higher count: the difference. A new pod, or a count that went down (a pod of the same name that was made again): its count.
      if ((k in lastrs) && $2 == lastpod[k] && $3 >= lastrs[k]) n[k] += $3 - lastrs[k]; else n[k] += $3
      lastpod[k] = $2; lastrs[k] = $3 }
    END { for (c in seen) printf "%s\t%d\n", c, n[c] }' | sort >"$tmp/restart-counts"
: >"$tmp/events.view"
[ -f "$events" ] && cp "$events" "$tmp/events.view"
echo "| Container | Restarts | Causes | Pod replaced |"
echo "| :-- | --: | :-- | --: |"
while IFS=$'\t' read -r key count; do
  # The causes with how many times each: the reason and the exit code of the container before.
  causes="$(awk -v k="$key" '
    $2 == "RESTART" && $3 == k {
      reason = $6; sub(/^reason=/, "", reason); code = $7; sub(/^exit=/, "", code); c[reason " (exit " code ")"]++ }
    END { first = 1; for (x in c) { printf "%s%s x%d", (first ? "" : "; "), x, c[x]; first = 0 } }' "$tmp/events.view")"
  replaced="$(awk -v k="$key" '$2 == "POD-REPLACED" && $3 == k { n++ } END { print n + 0 }' "$tmp/events.view")"
  echo "| $key | ${count:-0} | ${causes:-none} | $replaced |"
done <"$tmp/restart-counts"
echo
echo "A restart is a container that started again in the same pod, by the restart count that the cluster keeps. A replaced pod is a new pod in the place of one, with a new name or, for the sync pod of a StatefulSet, the same name, and it starts its count again. The causes are those that \`events.log\` has, which is one for each restart that the sampler saw, so they can be fewer than the restarts. \`events.log\` has each with what the cluster said of the pod."

echo
echo "## Memory and CPU"
echo
# One row for each sample, container and measure: the unit is millicores for the CPU and MiB for the memory.
jq -r '.t as $t | (.t | fromdateiso8601) as $e
  | ((.c[]? | [$e, .r + "/" + .n, .cpu, .mem]),
     (if .node then [$e, "kind node (metrics-server)", .node.cpu, .node.mem] else empty end),
     (if .dk != null then [$e, "kind node container (docker)", null, .dk] else empty end)) | @tsv' "$tmp/s.jsonl" >"$tmp/usage.tsv"
cut -f2 "$tmp/usage.tsv" | sort -u >"$tmp/usage.keys"

# table COLUMN TITLE UNIT prints the table of one column of usage.tsv: 3 is the CPU, 4 the memory.
table() {
  local column="$1" key values m
  echo "| Container | Samples | First | Median | 95th percentile | Maximum | Median of the first tenth | Median of the last tenth |"
  echo "| :-- | --: | --: | --: | --: | --: | --: | --: |"
  while IFS= read -r key; do
    awk -F'\t' -v k="$key" -v c="$column" '$2 == k && $c != "" { print $c }' "$tmp/usage.tsv" >"$tmp/values"
    [ -s "$tmp/values" ] || continue
    values="$(grep -c '' "$tmp/values")"
    m=$((values / 10))
    [ "$m" -ge 1 ] || m=1
    echo "| $key | $values | $(head -n 1 "$tmp/values") | $(median <"$tmp/values") | $(percentile 0.95 <"$tmp/values") | $(maximum <"$tmp/values") | $(head -n "$m" "$tmp/values" | median) | $(tail -n "$m" "$tmp/values" | median) |"
  done <"$tmp/usage.keys"
}
echo "Memory (MiB, the working set that metrics-server reads from the kubelet):"
echo
table 4
echo
echo "CPU (millicores):"
echo
table 3
echo
echo "The tenth is the first or the last tenth of the samples of the container, and a median of the last tenth that is far above the median of the first one is what a leak looks like."

echo
echo "## The Git directory, the files and the repository"
echo
jq -r '[(.t | fromdateiso8601), .claim.tb, .claim.sub, .claim.files, .claim.size, .claim.avail, .repo.kib, .repo.commits] | @tsv' "$tmp/s.jsonl" >"$tmp/size.tsv"
awk -F'\t' -v span="$span" '
  function show(name, col, unit,    first, last, tfirst, tlast, days, growth, min, max, i) {
    first = ""; min = ""; max = ""
    for (i = 1; i <= NR_; i++) {
      v = value[i, col]
      if (v == "") continue
      if (first == "") { first = v; tfirst = value[i, 1] }
      last = v; tlast = value[i, 1]
      if (min == "" || v + 0 < min + 0) min = v
      if (max == "" || v + 0 > max + 0) max = v
    }
    if (first == "") { printf "| %s | not recorded | | | | |\n", name; return }
    days = (tlast - tfirst) / 86400
    if (days > 0) growth = sprintf("%.1f", (last - first) / days); else growth = "-"
    printf "| %s | %s | %s | %s | %s | %s |\n", name, first, last, min, max, growth
  }
  { NR_ = NR; for (i = 1; i <= NF; i++) value[NR, i] = $i }
  END {
    print "| What | At the start | At the end | Least | Greatest | Growth a day |"
    print "| :-- | --: | --: | --: | --: | --: |"
    show(".treebind on the claim (KiB)", 2)
    show("The synced directory (KiB)", 3)
    show("Files in the synced directory", 4)
    show("Volume size (KiB)", 5)
    show("Volume free (KiB)", 6)
    show("Repository on the remote (KiB)", 7)
    show("Commits on the branch", 8)
  }' "$tmp/size.tsv"
echo
echo "The growth a day is the difference between the last and the first value divided by the days between them. For the files, the volume and the free space it is no growth that goes on: the number of files is held between its limits."

echo
echo "## Conditions of the Treebind"
echo
# The time that each state of each condition lasted: the gap to the next sample is the time of the state of the sample.
jq -rn --argjson cap 600 'foreach (inputs, null) as $s ({prev: null, rows: []};
  if $s == null then .rows = [] | .prev = null
  elif .prev == null then .prev = $s | .rows = []
  else (((($s.t | fromdateiso8601) - (.prev.t | fromdateiso8601)) | if . > $cap then $cap else . end) as $dt
        | .rows = [ (.prev.tb.cond // {}) | to_entries[] | [$dt, .key, .value[0], .value[1]] ] | .prev = $s) end;
  .rows[] | @tsv)' "$tmp/s.jsonl" >"$tmp/conditions.tsv"
echo "| Condition | Status | Reason | Time | Share of the run | Samples |"
echo "| :-- | :-- | :-- | --: | --: | --: |"
awk -F'\t' '
  function human(s,   d, h, m, out) { d = int(s / 86400); h = int((s % 86400) / 3600); m = int((s % 3600) / 60); out = ""
    if (d) out = out d "d "; if (d || h) out = out h "h "; if (d || h || m) out = out m "m "; return out int(s % 60) "s" }
  BEGIN { good["Ready"] = "True"; good["Synced"] = "True"; good["Conflict"] = "False"; good["FilesLeftOut"] = "False"
    good["AgentUnreachable"] = "False"; good["SpecSupported"] = "True"; good["VolumeReady"] = "True"; good["GitHostReachable"] = "True"; good["VolumeRoomLow"] = "False" }
  { key = $2 "\t" $3 "\t" $4; t[key] += $1; n[key]++; total[$2] += $1 }
  END {
    shown = 0
    for (key in t) {
      split(key, f, "\t")
      type = f[1]; status = f[2]; reason = f[3]
      isgood = (type in good) && good[type] == status
      # Ready and Synced are always shown, the others only when they were not as they should be.
      if (isgood && type != "Ready" && type != "Synced") continue
      line[++shown] = sprintf("| %s | %s%s | %s | %s | %.2f%% | %d |", type, status, (isgood ? "" : " (not the good state)"), reason, human(t[key]), (total[type] > 0 ? 100 * t[key] / total[type] : 0), n[key])
      order[shown] = type "\t" (isgood ? "0" : "1") "\t" status "\t" reason
    }
    for (i = 1; i <= shown; i++) print order[i] "\t" line[i]
  }' "$tmp/conditions.tsv" | sort -t$'\t' -k1,1 -k2,2 -k3,3 -k4,4 | cut -f5-
echo
echo "Ready and Synced are listed in every state they were in. Every other condition is listed only in a state that is not its good one: Conflict False, FilesLeftOut False, AgentUnreachable False, SpecSupported True, VolumeReady True, GitHostReachable True, VolumeRoomLow False."

echo
echo "## What happened, from events.log"
echo
if [ -s "$events" ]; then
  echo "| Event | Times |"
  echo "| :-- | --: |"
  awk '$2 != "" && $1 ~ /^[0-9][0-9][0-9][0-9]-/ { n[$2]++ } END { for (k in n) printf "| %s | %d |\n", k, n[k] }' "$events" | sort
  echo
  echo "The first 40 lines after the start:"
  echo
  echo '```'
  grep -v ' START ' "$events" | head -n 40
  echo '```'
else
  echo "events.log is empty: nothing changed between two samples."
fi

echo
echo "## Manual fixes needed"
echo
echo "The scripts cannot know of them. List here each thing that a person had to do to keep the sync going, and when."
