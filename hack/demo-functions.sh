# Helpers for docs/demo.tape. Source this file; do not run it.
#
# gitlog and pushchange shorten two commands of the quickstart (steps 6 and 8), so
# that the recording fits on screen; the full commands are in docs/quickstart.md.
# settle, caption, title and outro are for the recording only.

PS1=$'\[\e[1;32m\]❯\[\e[0m\] '

gitlog() {
  kubectl -n git-server exec deploy/git-server -- su git -c 'git -C /srv/git/quickstart.git log --format="%h %an: %s" main'
}

pushchange() {
  kubectl -n git-server exec -i deploy/git-server -- su git -c sh <<'EOF'
cd ~/quickstart
git pull -q
echo "Pushed from Git" > from-git.txt
git add from-git.txt
git commit -q -m "Add a file from Git"
git push -q
git log -1 --format='%h %an: %s'
EOF
}

# Wait until the status of the Treebind names the commit at the tip of the branch. The
# operator reads the agent's report every 30 seconds, so without this the recording can
# show Synced and Conflict as Unknown.
settle() {
  local tip
  tip="$(kubectl -n git-server exec deploy/git-server -- su git -c 'git -C /srv/git/quickstart.git rev-parse main')"
  kubectl -n demo wait treebind/quickstart --for=jsonpath='{.status.lastSyncedCommit}'="$tip" --timeout=3m >/dev/null
}

# Print a caption in place of the command line that typed it: go up one line, erase it,
# leave a blank line, then print the caption.
caption() {
  printf '\033[1A\033[2K\r\n\033[1;36m%s\033[0m\n' "$1"
}

title() {
  clear
  printf '\n\n\n  \033[1;35mTreebind\033[0m\n\n'
  printf '  Keep a Git repository and a Kubernetes volume in sync,\n  in both directions.\n\n'
  printf '  \033[2mgithub.com/mohanedmoh/treebind\033[0m\n'
}

outro() {
  clear
  printf '\n\n\n  What the application writes becomes a commit.\n'
  printf '  What you push becomes files in the application.\n\n'
  printf '  \033[1;35mTreebind\033[0m  \033[2mgithub.com/mohanedmoh/treebind\033[0m\n'
}
