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

A repository that names its objects with SHA-256 works as one with SHA-1 does. The agent finds out which of the two it is, and
there is nothing to set ([ADR 0109](adr/0109-the-checkout-has-the-object-format-of-the-repository.md)).

## When it does not work

The agent stays up, says why in the `Checkout` check, and tries again with a longer wait, up to a
minute, or up to ten minutes after a try that fetched for nothing: for want of [room](git-directory.md#room-on-the-claim),
or because [Git was killed for memory](#when-git-is-killed-for-memory). It carries on once the cause is put right, with no
restart.

| Reason | What it means | What to do |
| :-- | :-- | :-- |
| `DirectoryNotEmpty` | The directory holds files that are not the branch's. Nothing was touched | Empty the directory, or make it hold exactly the files of the branch. To publish what is there, point the Treebind at an empty repository: the first sync commits it |
| `RepositoryMismatch` | The checkout in `.treebind/git` is of another repository, follows another branch, or is not one the agent made | To keep following the branch it has, set `spec.repository.branch` to it. To start again, empty `.treebind/git`; commits that were not pushed are lost with it |
| `BranchNotFound` | The repository has no such branch, or no default branch to follow | Set `spec.repository.branch` to a branch it has |
| `PathNotFound` | The branch has no directory at `spec.repository.path`, or has something there that is not one. Nothing was written | Check the name, or make the directory in the repository first, as [the page about the directory](repository-path.md) says |
| `PathMismatch` | The checkout was made for another directory of the repository, or for the whole repository, and the Treebind names another now. Every file was left where it is | Remove or set back `spec.repository.path` to keep what is there, or empty the synced directory and `.treebind/git` to start again with the new one: see [the page about the directory](repository-path.md) |
| `ReservedPath` | The branch has a file named `.treebind` at its root, where the agent keeps its state when the whole claim is synced | Use a `subPath`, or rename the file |
| `CaseCollision` | The volume holds one file for two names that differ only in case, and the branch has such a pair. Nothing was written | [Names that differ only in case](#names-that-differ-only-in-case) |
| `FetchFailed` | The repository cannot be reached, or the known hosts revoke the key of the host. Or the kernel killed Git for memory, which the message says | The message has what Git said. Check the address and the known hosts. `Could not resolve hostname` and `Connection timed out` can be a network policy that blocks the sync pod ([network policies](network-policies.md#the-sync-agents-egress)). `mismatched algorithms` means that the repository was made again with the other of SHA-1 and SHA-256: empty `.treebind/git` to start again with it; commits that were not pushed are lost. For a kill, see [memory and room](#memory-and-room-for-a-large-repository) |
| `HostKeyMismatch`, `HostKeyUnknown` | The known hosts do not have the key that the Git host offered: they list other keys for it, or none | [Host keys](host-keys.md) |
| `CertificateNotTrusted` | The certificate of the `https://` host does not verify or does not name it, or the CA bundle holds no certificate | Name the authority that signed it in `spec.agent.network.caBundleConfigMapRef` ([reaching a Git host](restricted-networks.md#a-certificate-of-your-own-authority)) |
| `AuthenticationFailed` | The host refused the token, the key or the GitHub App, or asked for a credential that the Treebind does not give | Put a token or a key that the host takes in the Secret, or put right what the message says of the [GitHub App](credentials.md#when-github-does-not-give-a-token); the next try reads it ([credentials](credentials.md#when-the-host-does-not-let-the-agent-in)) |
| `GitDirUnsafe` | The Git directory holds something the agent did not put there | See [the Git directory](git-directory.md) |
| `VerificationFailed` | `spec.repository.verification` is set, and the tip of the branch is not signed by a key that it lists, or the file of its format cannot be used. Nothing was written | Sign the tip with a listed key, or list its key ([it verifies what it pulls](pull.md#it-verifies-what-it-pulls)). The next try reads the files again |
| `InsufficientSpace` | The claim has too little [room](git-directory.md#room-on-the-claim): the branch was not fetched or its files were not written, or a full volume or a quota refused a write. A first checkout that fetched and lacks the room for what comes after the fetch is taken back, and fetched again at the next try. That one, and a try whose fetch a full volume refused, wait longer each time, up to ten minutes | Make the claim larger, or free room on it ([room on the claim](git-directory.md#room-on-the-claim)) |
| `CheckoutFailed` | The agent could not write to the volume, as to a read-only one, or its settings are wrong | The message says which |

## Names that differ only in case

Some volumes, such as SMB shares, hold one file for `README` and `Readme`. The sync agent finds that out when it starts
([what the agent measures](storage-support.md#what-the-agent-measures)). On such a volume Git would write one of the two files
over the other, and the agent would take the result for an edit of your application, commit it and push it. So the agent refuses
a commit of the repository that has two names, of files or of directories, that differ only in case, with the reason
`CaseCollision`: at the first checkout, at every start, and before a pull applies an update. It writes nothing of it, and the
message names the pairs.

**What to do.** Rename or remove one of each pair in the repository. A first checkout and a pull that were refused go on by
themselves then.

**When the agent could not tell** whether the volume folds case, as when the volume was too slow to be measured, it refuses such
a commit too, and the message says so. If your volume keeps case, restart the sync pod, which measures it again, and remove
nothing.

**When files of the pair are in the synced directory already**, as for a checkout that a release without this check made, for a
first checkout that was cut off or for an update that was, the change in the repository is not enough, and the message says so.
After the change, empty `.treebind/git` and the synced directory, and the agent checks out again. That removes every file there,
also those that Treebind does not commit, such as the files that `spec.paths` or `.gitignore` leave out, secrets and large
files, and the commits that were not pushed, so copy out first what you need. Look at the history of the branch too: an earlier
release can have committed one file's content under the other's name, or removed one of them.

## Memory and room for a large repository

The first checkout fetches the whole history of the branch, and Git needs memory and room on the claim for it that grow with
the repository. The agent cannot know either before the fetch, so give the sync pod what the repository needs before you
apply the Treebind. The agent has no shallow or partial clone: the whole history is fetched.

### Memory

The sync container has a memory limit of 128 MiB and a request of 32 MiB unless `spec.agent.resources` sets others
([the overrides of the sync pod](pod-security.md#the-overrides-of-specagent)). The agent runs Git with settings that keep
what Git holds at once small, whatever the node:

- a file larger than 16 MiB is streamed and not held whole (`core.bigFileThreshold=16m`);
- the caches of deltas hold at most 16 MiB each (`core.deltaBaseCacheLimit=16m`, `pack.deltaCacheSize=16m`);
- the deltas of a fetch are resolved, and a push is packed, in as many threads as the container has memory for
  (`pack.threads`): one at the default limit of 128 MiB, and one more for each 256 MiB of the limit above it, so two from
  384 MiB, three from 640 MiB and four from 896 MiB, up to the processors that the container may use and to 20. Git by
  itself would start half the processors of the node, up to 20, whatever the container has;
- the search for deltas of a push holds at most 32 MiB in each thread (`pack.windowMemory=32m`).

What they cannot bound is what Git keeps for every object of the history while it indexes what it fetched and checks that
the history is complete, about 100 bytes an object, and a large file that the Git host sends as a delta of another version
of it, which Git builds whole in memory ([large files](agent-status.md#large-files)), in each thread that works on one.

What the first checkout held at most with these settings, measured, in MiB of memory that the kernel could not reclaim, by
the number of threads, and with none of the settings:

| Repository | Objects | Pack | Files | 1 thread | 2 threads | 4 threads | 8 threads | Git's defaults (4 threads) |
| :-- | --: | --: | --: | --: | --: | --: | --: | --: |
| `git/git`, branch `master` | 414,012 | 314 MiB | 4,876 | 56 | 57 | 64 | 84 | 149 |
| Generated: 150,000 commits that each change 2 of 20,000 text files | 919,435 | 157 MiB | 20,000 | 92 | 92 | 92 | 92 | 175 |
| Generated: 8 files of 24 MiB in 3 versions, sent as deltas, and 200 small files | 234 | 193 MiB | 208 | 73 | 146 | 263 | 399 | 291 |
| Generated: 300,000 files of about 80 bytes in one commit | 300,302 | 36 MiB | 300,000 | 42 | 42 | 42 | 42 | 42 |

The releases before these settings had the caches of 16 MiB and Git's own number of threads: with 4 of them the 24 MiB files
took 235 MiB, so that the sync container was killed under its limit of 128 MiB, and with 8, 410 MiB. With one thread the
first three finished under a limit of 128 MiB. The smallest limit under which `git/git` finished, in steps of 8 MiB, was
61 MiB with one thread, 69 with 4, 85 with 8 and 153 with Git's defaults, which agrees with what it held.

How it was measured: Git 2.56.1 of `cgr.dev/chainguard/git`, the image that the agent's is built on, ran the commands of the
first checkout with the settings, in a container without swap, and fetched from `git daemon` on the same machine, which has
8 processors; Linux 5.15, cgroup v2. The memory was sampled every 2 milliseconds from the cgroup of the container, and the
limits were set on it. Between runs the figures of the large files vary by some tens of MiB. The agent itself held 8.5 MiB
while it tried a checkout again, and needs more once it scans and commits. A fetch of `git/git` took 32 seconds with 1
thread, 22 with 2, 17 with 4 and 15 with 8, and one of the long history 26, 21, 19 and 21; in other runs with 1 thread
`git/git` took up to 45 seconds.

The whole sync pod of this release, the agent beside Git, made the first checkout of `git/git` under the default limit on a
kind cluster: the memory that the kernel could not reclaim was at most 59 MiB, and nothing was killed
([ADR 0062](adr/0062-the-sync-container-requests-ephemeral-storage-for-its-log-and-has-no-limit-of-it.md)).

A thread beyond the first added at most 73 MiB on these repositories, which is the cache of 16 MiB and a file of 24 MiB
with the version that is built from it. A step of 256 MiB for each thread holds one that works on files of up to about
100 MiB.

So the default limit takes a history of up to about 900,000 objects of files of a usual size. For a larger repository, give
the sync container about 100 bytes for each object of the history of the branch and 32 MiB beside, and, for each thread that
the limit gives, about three times the largest file that has more than one version in it. For example, a history of 2,000,000
objects whose largest such file is 40 MiB needs about 345 MiB with one thread, and a limit of 512 MiB, which gives two
threads and needs about 465 MiB with them, holds it. Count the objects and the size of the pack in a fresh clone of the
branch:

```sh
git clone --bare --single-branch --branch main <url> repo.git
git -C repo.git count-objects -vH   # in-pack is the objects, size-pack the pack
```

Set the request to the limit as well. A pod that uses more memory than it requests is among the first that the kubelet
evicts when the node runs short of memory, and the first checkout of a large repository uses more than the default request
of 32 MiB:

```yaml
spec:
  agent:
    resources:
      requests: {memory: 512Mi}
      limits: {memory: 512Mi}
```

A change of `spec.agent.resources` replaces the sync pod, whose first checkout starts again from the beginning.

What the agent and its Git use once the checkout is made, while nothing changes and while they pull and push, is measured in
[the footprint](footprint.md).

### Many files at once

An application can change tens of thousands of files at once, for example when it unpacks an archive or when somebody restores a
directory. The default limit of 128 MiB takes a directory of 60,000 files, even when all of them change at once, and one of 100,000
of which 10,000 change. For more, raise `spec.agent.resources.limits.memory`, as in the example above: 256 MiB takes twice as many.

Two numbers count: how many files change between two commits, and how many the directory has, because Git holds something of each file.
When there are too many, the sync container is killed for memory and `Ready` is `False` with the reason `SyncPodOOMKilled`. Nothing is
lost: the files stay on the volume, and the agent commits them once it has the memory. The agent also refuses a list of names that is
longer than 16 MiB, or than an eighth of the limit when that is more, and says so in the check of the step: the same setting helps.

| Files at once | Memory limit | Most memory held | Until they were in the repository |
| :-- | --: | --: | --: |
| 40,000 new | 128 MiB | 40 MiB | 27 s |
| 60,000 changed | 128 MiB | 82 MiB | 62 s |
| 54,000 of 60,000 removed | 128 MiB | 77 MiB | 16 s |
| 10,000 of 100,000 changed | 128 MiB | 53 MiB | 27 s |
| 120,000 changed | 256 MiB | 166 MiB | 139 s |
| 108,000 of 120,000 removed | 256 MiB | 159 MiB | 33 s |

The directory had no other files, except where the table says so. They had a few bytes each and paths of 100 characters, 1,000 of them in a directory. The agent ran
with Git 2.98.0 in a container without swap, on Linux 5.15 with cgroup v2 and 8 processors, with the volume on ext4. The memory is
the one that the kernel cannot reclaim, of the agent and its Git together.

### When Git is killed for memory

The first checkout of a repository that needs more than the limit is killed at every try, and every try fetches from the
beginning: Git cannot resume a fetch that was cut off. A Git that is killed in the middle of one leaves the temporary file of
the pack that it was writing in `.treebind/git/objects/pack`, which can be as large as the pack in the repository. The agent
removes it right after the try when only Git was killed, and, once it holds the writer lock, before it makes or opens the
checkout after a restart, so that tries do not add up on the claim
([when Git was stopped](git-directory.md#when-git-was-stopped-in-the-middle-of-a-write)). What you see depends on how the node
kills a container:

- **The container is killed** (cgroup v2, which the kubelet of Kubernetes 1.35 needs by default, unless it has
  `singleProcessOOMKill: true`). The kernel kills every process of the container, the agent with Git, and the kubelet starts
  it again with a wait that grows to 5 minutes, which is then the only wait between two tries. `Ready` is `False` with the
  reason `SyncPodOOMKilled` and a message that names the limit ([what you see](agent-status.md#the-probes)), and the pod
  shows the kill:

  ```
  kubectl describe pod <name>-sync-0
  #   Last State:     Terminated
  #     Reason:       OOMKilled
  #     Exit Code:    137
  #   Restart Count:  4
  kubectl get pod <name>-sync-0 -o jsonpath='{.status.containerStatuses[?(@.name=="agent")].lastState.terminated.reason}'
  ```

- **Only Git is killed** (cgroup v1, or a kubelet with `singleProcessOOMKill: true`). The agent goes on, and the check of
  the step that ran Git, `Checkout`, `Pull`, `Changes`, `Commit` or `Push`, fails. Its reason stays the reason of the step,
  as for any failure of it: `FetchFailed` for a fetch, `CheckoutFailed` for the files of a checkout, `PullFailed` for the
  update of a pull, `ScanFailed`, `CommitFailed` or `PushFailed`. There is no reason of its own for a kill. Only the message
  of the check says it: that the kernel killed Git, or a process that it started, for memory, with the memory limit of the
  container, and what to do. Read it in the agent's log (`kubectl logs <name>-sync-0`) or its report
  ([see what the operator sees](agent-status.md#see-what-the-operator-sees)): `Synced` gives the reason and what the reason
  means, which for `FetchFailed` and `PushFailed` speaks of the Git host. Git's own words, such as
  `fetch-pack: invalid index-pack output`, say nothing of memory. The message says that the limit was exceeded only when the
  container's cgroup counts that its own limit ran out (`oom` in `memory.events`). Where it does not, as in a pod of one
  container whose own limit runs out first, on a node that runs short of memory, or on cgroup v1, it names both remedies,
  the limit and the request. A push whose Git was killed is not taken for a refusal of the host. The pod does not restart,
  and what `Ready` says depends on when Git was killed:

  - **At a start, in the checkout:** no pull has passed yet, so the pod is not ready and `Ready` is `False` with
    `SyncPodNotReady`. `Synced` is `False` with `FetchFailed` or `CheckoutFailed`. A checkout whose Git was killed in its
    fetch, or a first checkout killed after it, waits longer before it tries again, up to ten minutes, as one that
    [lacked room](git-directory.md#room-on-the-claim) for the objects does, because the next try fetches them again. A
    checkout that is opened again and was killed after its fetch keeps the objects, and tries again with the usual wait.
  - **After the agent became ready:** the pod stays ready, and `Ready` follows the reason of `Synced` as for any failure
    ([Ready](agent-status.md#ready)). A pull killed in its fetch (`FetchFailed`) and a push (`PushFailed`) leave `Ready`
    `True`, as a Git host that does not answer does, while `Synced` is `False`. A pull killed in its update (`PullFailed`), a
    commit (`CommitFailed`) and a scan (`ScanFailed`) make `Ready` `False` with `NotSynced`. A pull is tried again as after
    any failed pull, with a wait that grows to ten minutes, and a scan, a commit and a push at the next scan.

Either way, raise `spec.agent.resources.limits.memory` as above, and set the request to it, so that the sync pod runs on a
node that has the memory.

### Room on the claim

The Git directory holds the history as the Git host sends it, about the size of the pack in a fresh clone of the branch:
the Git directory took 316 MiB for the pack of 314 MiB of `git/git`, and 171 MiB for the pack of 157 MiB of the long
generated history. The files of the checkout take their own room beside it, at least a block of the volume each: the 300,000
files of about 80 bytes took 1,183 MiB on ext4. A branch of fewer than 100 objects is stored as one file for each object,
with every version of a file whole, which can be several times the pack: the 8 files of 24 MiB in 3 versions, without the
small files, took 577 MiB.

Before the fetch the agent asks the claim only for its reserve of 4 MiB and 256 files, because what a fetch brings is not
known before it, and before it writes the files for the room they take ([room on the claim](git-directory.md#room-on-the-claim)).
A claim that the fetch fills says `InsufficientSpace`. So give the claim the size of the pack, the files of the branch, and
what the Git directory grows by as the sync runs: about 30 MiB for the objects that wait to be packed and what the history
gains ([room on the claim](git-directory.md#room-on-the-claim)). A fetch that is killed holds room for its temporary pack until
the agent removes it, which your application, which shares the claim, cannot use meanwhile.

All of it is on the claim, and none on the disk of the node: a large repository does not need more ephemeral storage for
the sync pod, whose request of 128Mi is for its log ([the resources of the sync pod](pod-security.md#the-resources-of-the-sync-pod)).

The first fetch and the checkout may each take 30 minutes, which no setting changes. A fetch that takes longer is stopped,
and the next try starts it again from the beginning; the message says `did not finish within 30m0s`. A history that takes
long to resolve is a large one, for which a larger memory limit gives Git more threads; a CPU limit on the sync container
slows it whatever the number of threads. A connection on which nothing comes or goes any more ends sooner, after 75 seconds with ssh and
after five minutes with https, and the agent tries again.

## Things to know

- **A volume with data in it does not sync until the directory is emptied or matches the branch.**
  That is on purpose. To back up an existing volume, point the Treebind at an empty repository.
- **`http://` addresses are refused.** Git over plain http sends the files and any token in the clear,
  so the API refuses such an address when the Treebind is written, and says to use `ssh://` or `https://`
  ([ADR 0069](adr/0069-a-repository-is-never-reached-over-plain-http.md)). A Treebind that was stored with
  one before keeps it and gets no sync pod: `Ready` is `False` with the reason
  `UnsupportedRepositoryScheme`. If it had a sync pod, the operator leaves it as it is until the address
  changes. An agent that is started with such an address anyway exits at start with the reason in its log.
- **An address has its scheme in lower case, then `//` and a host.** The API refuses others when the
  Treebind is written, such as `HTTPS://host/...`, `ssh:/host/...`, `ssh:///...` and the short form
  `git@host:path`. A Treebind that was stored with such an address before keeps it until
  `spec.repository.url` is changed. If the address holds a token, revoke the token
  ([ADR 0067](adr/0067-the-api-refuses-a-repository-address-with-no-host-or-a-scheme-in-capitals-now.md)).
- **Changing the branch or the address of a Treebind replaces its sync pod.** The new pod reopens the
  checkout and refuses one that follows another branch or belongs to another repository.
- **The repository has to answer at every start.** The agent checks that the checkout is of the same
  repository by comparing history with the branch it fetches. Your application does not depend on it.
- **A crash while the first clone writes its files is finished on the next start.** One in the middle of its fetch starts
  the fetch again from the beginning.
