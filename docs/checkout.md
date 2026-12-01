# What the agent does with your directory at start

When the sync pod starts, the agent first checks the volume (the checks `Mount`, `Writable` and
`GitDir`, see [the Git directory](git-directory.md)). Once those pass it takes the writer lock of the
volume, which waits while another agent holds it (the check `Lock`), and then makes the checkout of the
repository on your claim, or opens the one that is there. An agent that loses the lock to another stops
with the exit code 3, and its pod's restart waits for the lock again. It does so also when it was told to stop at the
same time, and says in its log that the lock was lost: a lost lock is never reported as a stop on request. The rules
never write over data the agent did not put there. The decisions behind them are in
[ADR 0017](adr/0017-the-first-checkout-never-writes-over-data-it-did-not-put-there.md) and
[ADR 0018](adr/0018-the-operator-tells-the-agent-which-repository-to-sync-with.md).

The result is the check `Checkout` in the agent's report, and a line in its log:

```
kubectl logs <name>-sync-0
kubectl describe treebind <name>
```

With `spec.repository.path` the files of the checkout are the files of one directory of the repository, at the root of
the synced directory: see [the directory of the repository](repository-path.md).

After the checkout the agent pulls what the repository gains, every interval, as [pulling](pull.md) says. It
does not report itself ready after the checkout: it is ready once a pull has passed, as
[the probes](agent-status.md#the-probes) say.

## What it does

| What the agent finds | What it does | Result |
| :-- | :-- | :-- |
| An empty directory | Fetches the branch and checks it out | cloned |
| A directory with exactly the files of the branch | Makes it the checkout without writing a file | adopted |
| A directory with other files | Changes nothing | `DirectoryNotEmpty` |
| A repository with no commits yet | Makes an empty checkout. The first sync commits what is in the directory | cloned or adopted |
| A checkout from an earlier start of the same repository and branch | Opens it. A claim without the [room](git-directory.md#room-on-the-claim) to fetch does not stop this: the first pull that fetches compares the two | reopened |
| A checkout of another repository, or of another branch | Changes nothing | `RepositoryMismatch` |
| A checkout made for another `spec.repository.path`, or for the whole repository when the Treebind names one, or the other way round | Changes nothing | `PathMismatch` |

"Exactly the files of the branch" means that no file differs, is missing or is extra. Empty
directories do not count, and `.treebind` is not counted when the whole claim is synced.

## When it does not work

The agent stays up, says why in the `Checkout` check, and tries again with a longer wait, up to a
minute. It carries on once the cause is put right, with no restart.

| Reason | What it means | What to do |
| :-- | :-- | :-- |
| `DirectoryNotEmpty` | The directory holds files that are not the branch's. Nothing was touched | Empty the directory, or make it hold exactly the files of the branch. To publish what is there, point the Treebind at an empty repository: the first sync commits it |
| `RepositoryMismatch` | The checkout in `.treebind/git` is of another repository, follows another branch, or is not one the agent made | To keep following the branch it has, set `spec.repository.branch` to it. To start again, empty `.treebind/git`; commits that were not pushed are lost with it |
| `BranchNotFound` | The repository has no such branch, or no default branch to follow | Set `spec.repository.branch` to a branch it has |
| `PathNotFound` | The branch has no directory at `spec.repository.path`, or has something there that is not one. Nothing was written | Check the name, or make the directory in the repository first, as [the page about the directory](repository-path.md) says |
| `PathMismatch` | The checkout was made for another directory of the repository, or for the whole repository, and the Treebind names another now. Every file was left where it is | Remove or set back `spec.repository.path` to keep what is there, or empty the synced directory and `.treebind/git` to start again with the new one: see [the page about the directory](repository-path.md) |
| `ReservedPath` | The branch has a file named `.treebind` at its root, where the agent keeps its state when the whole claim is synced | Use a `subPath`, or rename the file |
| `FetchFailed` | The repository cannot be reached, or the known hosts revoke the key of the host | The message has what Git said. Check the address and the known hosts. `Could not resolve hostname` and `Connection timed out` can be a network policy that blocks the sync pod ([network policies](network-policies.md#the-sync-agents-egress)) |
| `HostKeyMismatch`, `HostKeyUnknown` | The known hosts do not have the key that the Git host offered: they list other keys for it, or none | [Host keys](host-keys.md) |
| `AuthenticationFailed` | The host refused the token or the key, or asked for a credential that the Treebind does not give | Put a token or a key that the host takes in the Secret; the next try reads it ([credentials](credentials.md#when-the-host-does-not-let-the-agent-in)) |
| `GitDirUnsafe` | The Git directory holds something the agent did not put there | See [the Git directory](git-directory.md) |
| `InsufficientSpace` | The claim has too little [room](git-directory.md#room-on-the-claim): the branch was not fetched or its files were not written, or a full volume or a quota refused a write. A first checkout that fetched and lacks the room for what comes after the fetch is taken back, and fetched again at the next try. That one, and a try whose fetch a full volume refused, wait longer each time, up to ten minutes | Make the claim larger, or free room on it ([room on the claim](git-directory.md#room-on-the-claim)) |
| `CheckoutFailed` | The agent could not write to the volume, as to a read-only one, or its settings are wrong | The message says which |

## Things to know

- **A volume with data in it does not sync until the directory is emptied or matches the branch.**
  That is on purpose. To back up an existing volume, point the Treebind at an empty repository.
- **`http://` addresses are refused.** Git over plain http sends everything in the clear. The API
  accepts the address, but the operator creates no sync pod for it: `Ready` is `False` with the reason
  `UnsupportedRepositoryScheme` as soon as the operator has seen the Treebind, and its message says to
  use `ssh://` or `https://`. If the Treebind had a sync pod, the operator leaves it as it is until the
  address changes. An agent that is started with such an address anyway exits at start with the reason in
  its log.
- **Changing the branch or the address of a Treebind replaces its sync pod.** The new pod reopens the
  checkout and refuses one that follows another branch or belongs to another repository.
- **The repository has to answer at every start.** The agent checks that the checkout is of the same
  repository by comparing history with the branch it fetches. Your application does not depend on it.
- **A crash in the middle of the first clone is finished on the next start.**
