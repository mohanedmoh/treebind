# 0066. status.volume gets the type of the file system from the sync agent's mount table

- Status: accepted
- Date: 2026-12-08
- Issue: #98
- Extends: [ADR 0064](0064-status-volume-says-what-storage-a-sync-runs-on-and-a-claim-of-volumemode-block-is-refused.md), whose
  `status.volume` gets `fsType`, the last of its three parts, and
  [ADR 0011](0011-the-agent-status-endpoint.md), whose report gets one more optional field

## Context

ADR 0064 added `status.volume` and left `fsType` to this part: the type of the file system of the volume, from the mount as the
sync agent sees it, in a new optional field of the agent's report. It decided already that the status poller writes it and
that each writer keeps the fields of the other.

The operator cannot see the mount: it runs elsewhere, and what it can read are objects of the API. A PersistentVolume of a CSI
driver or of some built-in plugins has an `fsType` of its own, but it is optional, it is the one that was asked of the driver
and not what is mounted, a volume of NFS has none, and reading it needs the optional role of ADR 0065. The agent reads the
mount table of its process, `/proc/self/mountinfo`, for its `Mount` check, which picks the mount that holds the mount path
(ADR 0057). The line of that mount gives its type, which the message of the check names, and its source, which the check
leaves out because it can name a storage server.

What Linux writes as the type, from its source at `v6.12` (commit `adc2186`): the name of the file system and, when it has a
subtype, a dot and the subtype, with a space, a tab, a newline, a backslash and `#` written as octal escapes such as `\040`
([`show_type`](https://github.com/torvalds/linux/blob/adc218676eef25575469234709c2d87185ca223a/fs/proc_namespace.c#L87-L99)).
The names of the kernel's own file systems are short. The subtype is that of a FUSE file system, which its program chooses:
`fsconfig(2)` takes a value of at most 255 bytes
([`FSCONFIG_SET_STRING`](https://github.com/torvalds/linux/blob/adc218676eef25575469234709c2d87185ca223a/fs/fsopen.c#L427-L429)),
and `mount(2)` takes a type of up to a path's length
([`copy_mount_string`](https://github.com/torvalds/linux/blob/adc218676eef25575469234709c2d87185ca223a/fs/namespace.c#L3740-L3743)).

## Decision

**The agent reports the type of the mount that its `Mount` check picks**, in a new optional field of the report, `fsType`.

- It is there once the check has found the mount path on a mounted volume: when the check passes, and when it refuses an object
  store, which is the volume of the claim. A path on the container's own file system has none, because that is not the volume,
  and neither does a check that could not tell or did not end in time.
- **Only the type.** Not the source of the mount, which can name a server, an export or a bucket, and not its options, which
  can name addresses and users. Whoever may read a Treebind reads its status.

**The report stays of version 1** (ADR 0011). An operator of an earlier release ignores a field that it does not know, and an
agent of an earlier release leaves it out, which the operator takes as it takes any report with no type.

**Who writes what.** The reconcile of the spec writes the fields of the claim and `driver`, and keeps the `fsType` that
`status.volume` has, but not for a claim that is `Pending` or of `volumeMode: Block`: no sync pod has a file system of such a
claim mounted, so the type would be of a claim that this one replaced. The status poller writes `fsType` and keeps the rest, in the one write that it makes of its conditions.
Both write the status with the `resourceVersion` that they read, so a write that the other outdated is a conflict, and tried
again.

**The poller takes the type of a report of the current spec only**, as it takes the commit of `status.lastSyncedCommit`
(ADR 0037). A report of another pod template can be of the sync pod of a Treebind that was deleted and made again under its
name, with another claim.

**A report with no type leaves the field as it was.** It says that the agent did not find the type, not that the volume has
none: an agent whose volume does not answer, as an NFS server that is down, would take `nfs4` away when someone looks for the
cause, and the sync pods of an upgrade are replaced a few at a time. The same holds while the sync pod does not run or does
not answer. The field goes with the claim: the reconcile removes `status.volume`, and `fsType` with it, once the claim is not
there.

**The poller never makes `status.volume`.** It writes `fsType` only into one that is there. The field is absent while the
claim is not there (ADR 0064), which the reconcile alone knows: a sync pod can answer after its claim is gone, and before the
first read of a claim that failed. A type that finds no `status.volume` is dropped, and the poll after the reconcile has made
it writes it, about 30 seconds later.

**The value is checked before it is written.** The CRD takes printable ASCII with no space, `^[!-~]+$`, of at most 263
characters, and the poller leaves out any other value, as if the report had none, so that the write of the conditions is never
refused for what a report holds. The table writes a space as an escape, so no type that it shows has one. 263 is `fuseblk`, a
dot and a subtype of 255 bytes, the longest that `fsconfig(2)` makes, as long as the table escapes none of them. A longer one
can be made with `mount(2)`, and is left out; the names in use are far shorter.

## Consequences

- Whoever may read a Treebind sees the type of the file system that it syncs on, and the operator needs no right for it:
  `kubectl get treebind <name> -o jsonpath='{.status.volume.fsType}'`.
- It is the type of what the sync pod has mounted. For a volume that is a directory of the node, such as one of `local-path`,
  that is the file system of the node's disk, while `driver` says `hostPath`. In a sandbox, such as a virtual machine, the
  table is that of the sandbox, which can show the file system that passes the volume in.
- A Treebind that has no sync pod yet, as one whose claim is refused before a pod is made, has no `fsType`. A claim that is
  deleted and made again between two passes of the reconcile, and bound by the second, shows the type of the old volume until
  the agent of a new sync pod reports.
- At the upgrade every sync pod is replaced once for the new agent image, as at every release, and the pod template changes
  in nothing else, so the golden file of the templates is as it was. A Treebind gets `fsType` at the first poll of its new
  agent, which is one write of its status.
- The unit tests hold the mount check, the format of the report, the check of the value and what each writer keeps. The test
  environment (Kubernetes 1.37.0) holds the limits of the CRD, that the poller writes the type into the `status.volume` that is
  there and makes none, and that the reconcile keeps it. The end-to-end suite holds on kind that the Treebind of the
  definition of done has every field of `status.volume`, with the optional role. What Linux writes as the type is from its
  source.
