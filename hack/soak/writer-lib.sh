#!/bin/sh
# What the two writers of the soak test (app-writer.sh and remote-writer.sh) share, and what hack/soak/compare.sh runs to check
# a tree. It is sourced, not run. POSIX sh: it runs in the ash of busybox, where the writers run, and in dash and bash.
#
# Every file that a writer makes checks itself. Its last 73 bytes are a trailer, "#sha256:" and 64 hexadecimal digits and a
# newline, and the digits are the SHA-256 of every byte before the trailer. So a file that is cut, grown or changed anywhere
# is found without a second copy: verify_file. Text files are lines of words from a fixed list and a counter, and the binary
# files are random bytes, and the trailer is the same for both. No word of the list is one that a secret scan looks for, and
# the digits come after "#sha256:", so the sync agent does not leave a file out.
#
# What the changes are, for a counter: create a file, append a line to a text file, rewrite a text file, rename a file, delete
# a file. What a change does is a function of SOAK_SEED, of the counter and of the files that are there, so a run with the
# same seed makes the same changes in the same tree. The bytes of a binary file come from /dev/urandom and are not repeated.
#
# Environment (the writers pass it on):
#   SOAK_SEED        1     the seed of the choices
#   SOAK_MIN_FILES   200   a writer that has fewer files makes new ones, and never deletes below this
#   SOAK_MAX_FILES   2000  a writer that has this many deletes instead of creating
#   SOAK_MAX_KIB     16    the size of a file, from 1 KiB to this
#   SOAK_BINARY_ONE_IN 20  one new file in this many is binary, which is 5 in 100 of the new files and about 2 changes in 100

TRAILER_LEN=73
SEED="${SOAK_SEED:-1}"
MIN_FILES="${SOAK_MIN_FILES:-200}"
MAX_FILES="${SOAK_MAX_FILES:-2000}"
MAX_KIB="${SOAK_MAX_KIB:-16}"
BINARY_ONE_IN="${SOAK_BINARY_ONE_IN:-20}"
COUNTER="${COUNTER:-0}"
ERRORS="${ERRORS:-0}"
R=0
P=0
WHY=
LAST_OP=

now() { date +%s; }

# A linear congruential generator in shell arithmetic, which is 64 bits wide in ash and in dash. The high bits are the
# good ones, so pick uses them.
rnd() { R=$(((R * 1103515245 + 12345) % 2147483648)); }

# pick N sets P to a number from 0 to N-1.
pick() {
  rnd
  P=$(((R / 65536) % $1))
}

# reseed N starts the sequence for the change number N.
reseed() {
  R=$((($1 * 2654435761 + SEED * 40503 + 12345) % 2147483648))
  rnd
  rnd
}

# text_body SIZE SEED LABEL prints lines of about 60 characters until it has printed SIZE bytes or a little more.
text_body() {
  awk -v size="$1" -v seed="$2" -v label="$3" 'BEGIN {
    srand(seed)
    n = split("alpha beta gamma delta epsilon theta iota kappa sigma omega river stone forest ember harbor meadow lantern willow cedar maple marble copper silver amber coral pebble thunder valley summit canyon island breeze", w, " ")
    total = 0; line = 0
    while (total < size) {
      s = label " " line ":"
      while (length(s) < 56) s = s " " w[int(rand() * n) + 1]
      print s
      total += length(s) + 1
      line++
    }
  }'
}

# seal FILE appends the trailer to a file that holds the body.
seal() {
  set -- "$1" "$(sha256sum <"$1")"
  printf '#sha256:%s\n' "${2%% *}" >>"$1"
}

# write_file PATH KIND SIZE SEED LABEL writes a whole file: it builds it under a name of its own beside PATH and moves it into
# place, so that the sync agent never sees a half-written file at PATH. KIND is txt or bin.
write_file() {
  wf_path=$1
  wf_dir=${wf_path%/*}
  mkdir -p "$wf_dir" || return 1
  wf_tmp="$wf_dir/.soak-tmp.$$"
  if [ "$2" = bin ]; then
    head -c "$3" /dev/urandom >"$wf_tmp" || return 1
  else
    text_body "$3" "$4" "$5" >"$wf_tmp" || return 1
  fi
  seal "$wf_tmp" || return 1
  mv "$wf_tmp" "$wf_path"
}

# verify_file FILE returns 0 when the last 73 bytes of the file are a trailer that holds the SHA-256 of the bytes before them.
# Otherwise it returns 1 and sets WHY.
verify_file() {
  WHY=
  vf_size=$(wc -c <"$1" 2>/dev/null) || {
    WHY="cannot be read"
    return 1
  }
  vf_size=$((vf_size + 0))
  if [ "$vf_size" -le "$TRAILER_LEN" ]; then
    WHY="too short for a trailer ($vf_size bytes)"
    return 1
  fi
  vf_tail=$(tail -c "$TRAILER_LEN" "$1" | tr -d '\000')
  case "$vf_tail" in
    '#sha256:'*) ;;
    *)
      WHY="no trailer at its end ($vf_size bytes)"
      return 1
      ;;
  esac
  vf_want=${vf_tail#'#sha256:'}
  case "$vf_want" in
    *[!0-9a-f]*)
      WHY="the trailer is not a SHA-256"
      return 1
      ;;
  esac
  if [ "${#vf_want}" -ne 64 ]; then
    WHY="the trailer is not a SHA-256"
    return 1
  fi
  set -- "$1" "$(head -c $((vf_size - TRAILER_LEN)) "$1" | sha256sum)"
  if [ "${2%% *}" != "$vf_want" ]; then
    WHY="the checksum in the trailer is not the checksum of the file ($vf_size bytes)"
    return 1
  fi
  return 0
}

# tree_report DIR prints, for every file of the directory below DIR, "M", the path and the SHA-256 of the file, separated by
# tabs, and for each of the files under app/ and remote/, which are the files that the writers make, that does not check
# itself, "B", the path and why. A file of the directory that holds .treebind or .git is left out.
tree_report() {
  tr_root=$1
  find "$tr_root" -type f ! -path '*/.treebind/*' ! -path '*/.git/*' | LC_ALL=C sort | while IFS= read -r tr_file; do
    tr_rel=${tr_file#"$tr_root"/}
    set -- $(sha256sum "$tr_file")
    printf 'M\t%s\t%s\n' "$tr_rel" "$1"
    case "$tr_rel" in
      app/* | remote/*)
        verify_file "$tr_file" || printf 'B\t%s\t%s\n' "$tr_rel" "$WHY"
        ;;
    esac
  done
}

# files_of DIR prints the files below DIR, sorted, one to a line, without the files that a writer is still building.
files_of() {
  find "$1" -type f ! -name '.soak-tmp.*' 2>/dev/null | LC_ALL=C sort
}

# random_dir ROOT sets DIR to a directory of one to four levels below ROOT, with names from a to e.
random_dir() {
  DIR=$1
  pick 4
  rd_depth=$((P + 1))
  while [ "$rd_depth" -gt 0 ]; do
    pick 5
    case $P in
      0) rd_name=a ;;
      1) rd_name=b ;;
      2) rd_name=c ;;
      3) rd_name=d ;;
      *) rd_name=e ;;
    esac
    DIR="$DIR/$rd_name"
    rd_depth=$((rd_depth - 1))
  done
}

# random_bin_dir ROOT sets DIR to a directory of one or two levels below ROOT/bin, with names from a to e.
random_bin_dir() {
  DIR="$1/bin"
  pick 2
  rb_depth=$((P + 1))
  while [ "$rb_depth" -gt 0 ]; do
    pick 5
    case $P in
      0) rb_name=a ;;
      1) rb_name=b ;;
      2) rb_name=c ;;
      3) rb_name=d ;;
      *) rb_name=e ;;
    esac
    DIR="$DIR/$rb_name"
    rb_depth=$((rb_depth - 1))
  done
}

# check_before FILE counts and says a file that does not check itself, before a change touches it. A change that rewrote it
# would otherwise make a damaged file good again, and the damage would not be found.
check_before() {
  if ! verify_file "$1"; then
    ERRORS=$((ERRORS + 1))
    printf 'ERROR %s damaged before change %s: %s: %s\n' "$(date -u +%Y-%m-%dT%H:%M:%SZ)" "$COUNTER" "$1" "$WHY"
  fi
}

# change ROOT makes the change that the next number of the counter stands for in the tree below ROOT. It sets LAST_OP, and
# returns 1 when the change failed, and counts the failure in ERRORS.
change() {
  ch_root=$1
  COUNTER=$((COUNTER + 1))
  reseed "$COUNTER"
  ch_list=$(files_of "$ch_root")
  if [ -z "$ch_list" ]; then
    ch_n=0
  else
    ch_n=$(printf '%s\n' "$ch_list" | wc -l)
    ch_n=$((ch_n + 0))
  fi
  pick 100
  ch_roll=$P
  # The text files, which are the ones that can take a line or a new body.
  ch_txt=$(printf '%s\n' "$ch_list" | grep '\.txt$' || true)
  if [ "$ch_n" -lt "$MIN_FILES" ] || [ "$ch_n" -eq 0 ]; then
    LAST_OP=create
  elif [ "$ch_roll" -lt 35 ]; then
    LAST_OP=create
  elif [ "$ch_roll" -lt 60 ]; then
    LAST_OP=append
  elif [ "$ch_roll" -lt 75 ]; then
    LAST_OP=rewrite
  elif [ "$ch_roll" -lt 85 ]; then
    LAST_OP=rename
  else
    LAST_OP=delete
  fi
  if [ "$LAST_OP" = create ] && [ "$ch_n" -ge "$MAX_FILES" ]; then
    LAST_OP=delete
  fi
  if [ "$LAST_OP" = delete ] && [ "$ch_n" -le "$MIN_FILES" ]; then
    LAST_OP=create
  fi
  if { [ "$LAST_OP" = append ] || [ "$LAST_OP" = rewrite ]; } && [ -z "$ch_txt" ]; then
    LAST_OP=create
  fi
  ch_ok=0
  case "$LAST_OP" in
    create)
      pick "$BINARY_ONE_IN"
      pick_kind=$P
      pick "$MAX_KIB"
      ch_size=$(((P + 1) * 1024))
      if [ "$pick_kind" -eq 0 ]; then
        random_bin_dir "$ch_root"
        write_file "$DIR/f-$COUNTER.bin" bin "$ch_size" 0 "" && ch_ok=1
      else
        random_dir "$ch_root"
        write_file "$DIR/f-$COUNTER.txt" txt "$ch_size" "$((COUNTER + SEED))" "f-$COUNTER" && ch_ok=1
      fi
      ;;
    append)
      pick "$(printf '%s\n' "$ch_txt" | wc -l)"
      ch_file=$(printf '%s\n' "$ch_txt" | sed -n "$((P + 1))p")
      check_before "$ch_file"
      ch_tmp="${ch_file%/*}/.soak-tmp.$$"
      ch_size=$(wc -c <"$ch_file")
      rnd
      if head -c $((ch_size - TRAILER_LEN)) "$ch_file" >"$ch_tmp" &&
        printf 'appended at change %s: %s\n' "$COUNTER" "$R" >>"$ch_tmp" &&
        seal "$ch_tmp" && mv "$ch_tmp" "$ch_file"; then
        ch_ok=1
      fi
      ;;
    rewrite)
      pick "$(printf '%s\n' "$ch_txt" | wc -l)"
      ch_file=$(printf '%s\n' "$ch_txt" | sed -n "$((P + 1))p")
      check_before "$ch_file"
      pick "$MAX_KIB"
      write_file "$ch_file" txt $(((P + 1) * 1024)) "$((COUNTER + SEED))" "f-$COUNTER" && ch_ok=1
      ;;
    rename)
      pick "$ch_n"
      ch_file=$(printf '%s\n' "$ch_list" | sed -n "$((P + 1))p")
      check_before "$ch_file"
      case "$ch_file" in
        *.bin)
          random_bin_dir "$ch_root"
          ch_new="$DIR/f-$COUNTER.bin"
          ;;
        *)
          random_dir "$ch_root"
          ch_new="$DIR/f-$COUNTER.txt"
          ;;
      esac
      if mkdir -p "${ch_new%/*}" && mv "$ch_file" "$ch_new"; then
        ch_ok=1
      fi
      ;;
    delete)
      pick "$ch_n"
      ch_file=$(printf '%s\n' "$ch_list" | sed -n "$((P + 1))p")
      rm -f "$ch_file" && ch_ok=1
      ;;
  esac
  if [ "$ch_ok" -ne 1 ]; then
    ERRORS=$((ERRORS + 1))
    printf 'ERROR %s change %s (%s) failed\n' "$(date -u +%Y-%m-%dT%H:%M:%SZ)" "$COUNTER" "$LAST_OP"
    return 1
  fi
  return 0
}

# highest_counter DIR prints the highest number that a file name of the form f-NUMBER.ext below DIR has, 0 for none.
highest_counter() {
  find "$1" -type f -name 'f-*' 2>/dev/null | sed -n 's|.*/f-\([0-9][0-9]*\)\.[a-z]*$|\1|p' | sort -n | tail -n 1 | grep . || echo 0
}
