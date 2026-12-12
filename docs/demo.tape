# Records docs/images/demo.gif and docs/images/demo.mp4 with VHS
# (https://github.com/charmbracelet/vhs).
#
# Do not run this by hand: hack/demo.sh builds the state it needs (quickstart steps
# 1 to 5, with short sync intervals) and then runs it. If a take shows an empty
# result, run hack/demo.sh again.
#
# Everything between Hide and Show is not recorded, but what it prints stays on the
# screen. The helper functions of hack/demo-functions.sh print the captions and erase
# the command line that typed them, and bare Wait lines wait for the prompt to return.

Output docs/images/demo.gif
Output docs/images/demo.mp4

Require kubectl

Set Shell "bash"
Set FontSize 16
Set Width 1000
Set Height 600
Set Padding 20
Set Theme "Dracula"
Set WindowBar Colorful
Set TypingSpeed 30ms
Set Framerate 24
Set WaitTimeout 180s
Set WaitPattern /❯$/

# Title card. The card stays up while the shell sleeps, so no prompt shows under it.
Hide
Type "source hack/demo-functions.sh; title; sleep 4; clear"
Enter
Sleep 500ms
Show
Sleep 3s
Hide

# 1. The application writes a file.
Type "caption '1. The application writes a file'"
Enter
Wait
Show
Type `kubectl -n demo exec app -- sh -c 'echo "Written by the application" > /data/note.txt'`
Sleep 300ms
Enter
Sleep 1s

# 2. A few seconds later it is a commit in Git.
Hide
Type "caption '2. A few seconds later it is a commit in Git'"
Enter
Wait
Show
Sleep 2s
Type "gitlog"
Sleep 300ms
Enter
Sleep 3500ms

# 3. Someone pushes a change to the same branch.
Hide
Type "caption '3. Someone pushes a change to the same branch'"
Enter
Wait
Show
Type "pushchange"
Sleep 300ms
Enter
Wait
Sleep 1500ms

# 4. It appears in the application's directory.
Hide
Type "caption '4. It appears in the directory of the application'"
Enter
Wait
Show
Sleep 2s
Type "kubectl -n demo exec app -- cat /data/from-git.txt"
Sleep 300ms
Enter
Sleep 3s

# 5. The Treebind reports its state. Wait, out of sight, until the status has caught up.
Hide
Type "settle; caption '5. The Treebind reports where Git and the volume agree'"
Enter
Wait
Show
Type "kubectl -n demo get treebind"
Sleep 300ms
Enter
Sleep 5s

# Closing card.
Hide
Type "outro; sleep 6"
Enter
Sleep 500ms
Show
Sleep 4500ms
