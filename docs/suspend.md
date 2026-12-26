# Pause the sync of a volume

Some work needs the volume to itself: putting a backup back, moving to another storage class, or an upgrade of your application that
rewrites its files. With `spec.suspend: true` the operator stops the sync pod and keeps everything else, and with the field off it goes on
from where it was. Deleting the Treebind stops the sync too, but then you have to make it again.

> **New in `v0.1.0-beta.2`.** An earlier release does not know `spec.suspend`, and its sync pod runs on.

## Pause, and go on

Pause it, and wait until the claim is free. The second command ends when nothing of the Treebind can write to it any more:

```sh
kubectl patch treebind <name> -n <namespace> --type merge -p '{"spec":{"suspend":true}}'
kubectl wait treebind/<name> -n <namespace> --timeout=5m \
  --for='jsonpath={.status.conditions[?(@.type=="Ready")].reason}=Suspended'
```

**Do not touch the volume before `Ready` says `Suspended`.** Until then it says `Suspending`, and the message names the pod that can still
write. If that lasts, or if it says `ReconcileFailed`, [the page on the status](agent-status.md#a-suspended-treebind) says what to do.

When your work is done, go on:

```sh
kubectl patch treebind <name> -n <namespace> --type merge -p '{"spec":{"suspend":false}}'
```

The pause stops the sync of this Treebind and nothing else. Your application runs on and can write to the volume, so scale it down as well if your work needs
that. A claim that you want to delete is also in use for as long as a pod of the application mounts it.

**If Flux or Argo CD applies the Treebind, set the field in Git.** They can undo a field that was set by hand, which would start the sync pod
in the middle of your work.

## What changes during the pause

| What happens meanwhile | At the end of the pause |
| :-- | :-- |
| Your application changes files | They are committed and pushed, as after any restart of the sync pod |
| Somebody pushes to the branch | It is pulled. A push that removes more than 100 files waits for you, as [always](deletion-guard.md) |
| Both change the same file | [`spec.sync.conflictPolicy`](conflicts.md) decides which version stays |
| The Git host calls [the webhook](webhook.md) | Nothing is lost: the call is answered with `204`, and the first pull gets what was pushed |

**A pause does not push first.** An edit that has not been quiet for `spec.sync.settleTime`, or a commit that was not pushed yet, stays on the
volume until the pause ends. If you are about to replace the volume, see before you pause that `Synced` is `True` and that your last edit
is in the repository.

## Put a backup back

What Git looks like afterwards depends on one thing: whether you put back `.treebind`, the directory at the root of the claim where the agent
[keeps its Git data](git-directory.md). It is how the agent knows what has changed since.

| What you put back | What happens at the end of the pause |
| :-- | :-- |
| **Your files only**, and `.treebind` stays as it is on the claim | The files are taken for an edit of your application. They are committed and pushed, so the repository goes back to the backup as well |
| **The whole claim**, your files and `.treebind` from the same backup, such as a volume snapshot | The agent goes on from the time of the backup and pulls what the branch has gained since. A file that changed in Git since the backup is the newer one again |
| **Nothing**: the claim is new and empty | The agent fills it from the branch. Files that Treebind does not sync are not there |
| **Your files only**, on a new claim without `.treebind` | The agent takes them over if they are exactly the files of the branch. If they are not, it changes nothing and says [`DirectoryNotEmpty`](checkout.md#when-it-does-not-work) |

So to undo a bad change, put back your files only. To get a broken volume back, put back the whole claim or start with an empty one.

> **Put back all your files or none.** With `.treebind` on the claim, a file that is not there counts as one that your application removed,
> and its removal is pushed. Only a directory that has lost nearly all of its files, or more than half of them and more than 100, is
> [held until you say that it is meant](deletion-guard.md#when-your-directory-is-emptied). The files are still in the history of the repository.

With `sync.direction: pull` nothing is committed. A file that you put back stays as you put it, and holds back the next update of it
([pulling](pull.md)).

Copy `.treebind` with its owner and its modes, as `cp -a` does when it runs as root. The agent refuses a directory that others can read or
that belongs to another user ([what it checks](git-directory.md#what-the-agent-checks)).

## Move to another storage class

`spec.target.claimName` cannot be changed, so the new claim takes the name of the old one:

1. Pause the Treebind, wait for `Suspended`, and scale the application down.
2. Copy the claim to another place, for example with a pod that mounts it and a second claim.
3. Delete the claim and make it again with the same name and the new class.
4. Copy everything back, `.treebind` too, or leave the claim empty when all that you need of it is in the repository.
5. Start the application, and end the pause.

Deleting a claim usually deletes its data, so see that the copy is complete before step 3. The Treebind raises no alert while the claim is
away.

## Good to know

- **A Treebind can start paused.** Apply it with `suspend: true`, and it makes no sync pod until you take the field off.
- **An upgrade of Treebind does not end the pause.** Going back to a release that does not have the field does, so end the pause first.
- **`spec.placement.mode: sidecar` has no pause.** The agent is then in the pods of your application, so
  [scale the application down](sidecar.md#pausing-the-sync).
- **Another Treebind on the same claim runs on.** Pause that one too.
- **Nothing reminds you of a pause.** The alerts of the documentation stay quiet during one. `kubectl get treebind` shows `False` under
  `Ready` and `spec.suspend is set` in its last column, and [the page on the metrics](metrics-and-events.md#alerts) has an alert for a
  pause that somebody forgot.
- **A new sync pod can wait for half a minute.** A copy of `.treebind` that was made while the agent ran says that the agent still has
  the volume, and the next one waits until it has seen that this is not so ([the writer lock](node-loss-and-drain.md#what-happens-next)).
