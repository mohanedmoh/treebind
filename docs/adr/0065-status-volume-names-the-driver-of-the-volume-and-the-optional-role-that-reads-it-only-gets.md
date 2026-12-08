# 0065. status.volume names the driver of the volume, and the optional role that reads it only gets

- Status: accepted
- Date: 2026-12-08
- Issue: #98
- Extends: [ADR 0064](0064-status-volume-says-what-storage-a-sync-runs-on-and-a-claim-of-volumemode-block-is-refused.md), whose
  `status.volume` gets `driver`, the second of its three parts, and
  [ADR 0032](0032-the-operator-may-do-what-it-does-and-can-be-limited-to-namespaces.md), whose optional role on volumes and
  storage classes now grants `get` alone

## Context

ADR 0064 added `status.volume` with the fields of the claim, and left `driver` to this part: the CSI driver of the
PersistentVolume that the claim is bound to, or the kind of an in-tree volume, or the provisioner of the StorageClass while the
claim is not bound. It decided already that only the name of the driver is copied from those objects. They are objects of the
cluster, and the operator may read them only with the optional role of ADR 0032 (`rbac.volumeRead.enabled` in the chart,
`config/components/volume-read` for kustomize), which granted `get`, `list` and `watch` and which nothing used. NFR-21 keeps that
role optional, so the operator has to work without it, and say what it can.

What Kubernetes gives to find the driver, from its source at `release-1.37` (commit `5a96133`), as ADR 0064 read it:

- A PersistentVolume has one source in its `spec`: `csi`, whose `driver` the API server takes when it is at most 63 characters
  long and a DNS subdomain once in lower case
  ([`ValidateCSIDriverName`](https://github.com/kubernetes/kubernetes/blob/5a96133c2e5723ce1e56fe14b0beebe597be36e3/pkg/apis/core/validation/validation.go#L1843-L1872)),
  or one of the volume plugins that are built into Kubernetes, such as `nfs`, `hostPath` or `local`.
- The controller of the volumes sets the annotation `pv.kubernetes.io/migrated-to` to the name of a CSI driver on a volume that a
  built-in plugin provisioned, one with the annotation `pv.kubernetes.io/provisioned-by`, once CSI migration is on for that
  plugin, and takes it away when the migration is turned off
  ([`updateMigrationAnnotations`](https://github.com/kubernetes/kubernetes/blob/5a96133c2e5723ce1e56fe14b0beebe597be36e3/pkg/controller/volume/persistentvolume/pv_controller_base.go#L458-L512),
  called for every volume from
  [`syncVolume`](https://github.com/kubernetes/kubernetes/blob/5a96133c2e5723ce1e56fe14b0beebe597be36e3/pkg/controller/volume/persistentvolume/pv_controller.go#L563-L568);
  [`AnnMigratedTo`](https://github.com/kubernetes/kubernetes/blob/5a96133c2e5723ce1e56fe14b0beebe597be36e3/staging/src/k8s.io/component-helpers/storage/volume/pv_helpers.go#L64-L69)).
  Such a volume keeps its in-tree source, and that CSI driver serves it. A volume of a built-in plugin that was made by hand gets
  no annotation.
- The API server takes the provisioner of a StorageClass when it is a qualified name once in lower case
  ([`validateProvisioner`](https://github.com/kubernetes/kubernetes/blob/5a96133c2e5723ce1e56fe14b0beebe597be36e3/pkg/apis/storage/validation/validation.go#L75-L85)):
  a prefix of at most 253 characters, a slash and a name of at most 63, by `IsLabelKey` of
  `k8s.io/apimachinery/pkg/api/validate/content`, so at most 317 characters in all. It cannot be changed
  ([`ValidateStorageClassUpdate`](https://github.com/kubernetes/kubernetes/blob/5a96133c2e5723ce1e56fe14b0beebe597be36e3/pkg/apis/storage/validation/validation.go#L67)).
  `kubernetes.io/no-provisioner`
  ([`NotSupportedProvisioner`](https://github.com/kubernetes/kubernetes/blob/5a96133c2e5723ce1e56fe14b0beebe597be36e3/staging/src/k8s.io/component-helpers/storage/volume/pv_helpers.go#L53-L56))
  is the provisioner of a class whose volumes are made by hand.

## Decision

The reconcile of the spec writes `status.volume.driver` in the same pass and the same write as the fields of the claim, from the
claim that it reads already:

| Claim | Read | `driver` |
| :-- | :-- | :-- |
| `Bound`, with `spec.volumeName` | the PersistentVolume | `spec.csi.driver`; for a volume of a built-in plugin, the annotation `pv.kubernetes.io/migrated-to`, or else the kind of the volume, the JSON name of the field of its source that is set, such as `nfs`, `hostPath` or `local` |
| `Pending`, with a storage class | the StorageClass | its `provisioner`, but none for `kubernetes.io/no-provisioner` |
| `Pending` with no class or the class `""`, `Lost`, or `Bound` with no volume | nothing | none |

- **Only the name is copied**, as ADR 0064 decided. No volume handle, attributes, server, path or node affinity of the volume,
  and no parameters of the class: whoever may read a Treebind reads its status, the built-in `view` role too when the chart
  aggregates its helper roles, and those fields can name the servers and paths of the storage and the Secrets that it uses.
- **The volume first, the class while the claim is pending.** A bound claim is served by its volume, whatever its class says
  now; a claim that is not bound yet has only the class to say which driver will make its volume. A claim whose volume is lost
  has no volume, and its class says nothing of the volume that it had, so it has no driver. A claim that names no class has
  none: Kubernetes gives it the default class when there is one, and until then it can be bound only to a volume that has no
  class, which is made by hand. A claim of the class `""` is bound only to such a volume too.
- **The kind of an in-tree volume is found by reflection** over the fields of `PersistentVolumeSource`, by their JSON names, so
  that a source that a later release of Kubernetes adds needs no change. A test sets each field and holds the name to the JSON
  name and to the CRD.
- **The annotation of CSI migration comes before the kind**, because the CSI driver that it names is the one that serves the
  volume. `spec.csi.driver` comes before both. The API server does not check the annotation, so a value that is not a qualified
  name gives the kind. Any name that the CRD would refuse gives no driver, so that the write of the status is not refused.
- **The CRD takes at most 317 characters**, the longest provisioner that Kubernetes takes. A CSI driver and a kind are shorter.

**The reads.** They are gets by name, from the API server, with no informer, so the optional role grants `get` alone, in the
chart and in the component, and no list or watch. No marker of the code names them, so the manager role does not grant them.

**What is read is remembered**, in a cache of at most 4096 entries for each kind: the driver of a PersistentVolume for an hour,
since its source cannot change and the annotation of CSI migration changes only when the migration is turned on or off, and the
provisioner of a StorageClass for 5 minutes, since a class can be deleted and made again under its name. So a pass of a Treebind
whose claim stays bound makes no call more than the read of the claim, as before. A volume that is deleted and made again under
its name, of another driver, can show the old driver for up to an hour, unless a pass sees its claim `Lost` in between, which
forgets it. That a volume or a class is not there is remembered for a minute, so that a claim that names a class that is not
there costs a read a minute and not one at every pass, and one that is made later shows within a minute.

**A read that is forbidden** means that the role is not there, which is the usual case. The driver is left out, the operator
sets no condition and records no event, logs it only at V(1), and asks for no volume and no class for 5 minutes, one wait for
the whole operator and not one for each object, so that a cluster of many Treebinds without the role gets at most one refused
call every 5 minutes and not one at every pass. **A volume or a class that is not there** gives no driver. **Any other failure** keeps the
driver that the status had, as a read of the claim that fails keeps the fields of the claim (ADR 0064). A driver that was
remembered is used while the operator waits.

## Consequences

- With the role, whoever may read a Treebind sees which driver its volume is on, with no right to read volumes or classes:
  `kubectl get treebind <name> -o jsonpath='{.status.volume.driver}'`.
- Without it nothing changes: `status.volume` has the fields of the claim, and the operator makes at most one refused call every
  5 minutes. A role that is added later shows at the first pass of each Treebind after that wait, and one that is taken away
  shows within an hour for a volume that was remembered.
- The role grants `get` alone where it granted `get`, `list` and `watch`. An upgrade of the chart or of the component takes the
  verbs away, and nothing used them.
- The pod template does not change, so no sync pod is replaced for this at the upgrade, and the golden file of the templates is as
  it was. At the first pass after the upgrade every Treebind whose claim is there gets `driver`, with the role, which is one write
  of its status in a pass that the operator makes anyway.
- A volume of a built-in plugin that was made by hand is named by its kind, such as `awsElasticBlockStore`, also when CSI
  migration is on and a CSI driver serves it: Kubernetes marks only the volumes that a plugin provisioned.
- The unit tests hold the driver of a volume, of each source, and of a class, the cache, the wait after a read that is
  forbidden, a missing object and another failure, with a fake client. The test environment (Kubernetes 1.37.0) holds that the
  reconcile names the provisioner of the class of a claim that is pending and the CSI driver of the volume once the claim is
  bound, which the test does by hand, since the test environment has no controller of the volumes. What the controller of the
  volumes does with the annotation of CSI migration is from its source and was not run.
