# When to use Treebind, and when not to

Treebind keeps a directory on a [Kubernetes](https://kubernetes.io/) volume claim and a branch of a
[Git](https://git-scm.com/) repository in step. It is beta: keep your own backups of what is on a claim, and read
[Status and limitations](https://github.com/treebind/treebind/blob/main/README.md#status-and-limitations) first.

## Where Treebind fits

Use it when an application keeps what you care about as text files, people change them through the application, and you
want those changes in Git as well as changes from Git in the application. That is `direction: bidirectional`.

The question to ask is whether a file changes when you save in the application. Treebind sees files and nothing else, so
a change that the application saves only to a database does not reach Git as text. Places to look:

- [Home Assistant](https://www.home-assistant.io/): its automation editor
  [writes to `automations.yaml`](https://www.home-assistant.io/docs/automation/yaml/). The same page says not to edit that
  file by hand, so take care with changes to it from Git.
- [Node-RED](https://nodered.org/): flows are files in its
  [user directory](https://nodered.org/docs/user-guide/runtime/configuration). It also has
  [Projects](https://nodered.org/docs/user-guide/projects/), which commits, pushes and pulls from the editor. Look at that
  first.
- Applications that keep their content as Markdown files.

Provisioned [Grafana](https://grafana.com/) dashboard JSON is only half a fit. Treebind can bring changes from Git to the
files, but Grafana
[does not save a change made in its UI back to them](https://grafana.com/docs/grafana/latest/administration/provisioning/),
so that change does not reach Git, and a later change of the file replaces it.

Before you point Treebind at a real directory:

- **Choose what is committed**, with [`spec.paths`](api-reference.md#specpathsinclude). A Home Assistant configuration
  directory can also hold [its database](https://www.home-assistant.io/integrations/recorder/),
  [user details in `.storage`](https://www.home-assistant.io/docs/authentication/providers/) and
  [`secrets.yaml`](https://www.home-assistant.io/docs/configuration/secrets/). The Node-RED user directory holds credential
  files too.
- **Do not count on Treebind to find every secret.** It leaves out [files with certain names](local-changes.md#what-it-does)
  and [files with a new token or private key that it recognises](local-changes.md#it-leaves-out-a-file-that-holds-a-new-secret).
  `secrets.yaml` is not one of those names, and a plain password is not recognised.
- **Leave databases out.** Treebind holds back a [SQLite](https://www.sqlite.org/) database
  [only while it is in use](local-changes.md#sqlite-databases), and a pull writes one without looking whether it is.
- **Plan for a reload.** An application may not see the files that a pull changed until it is told to read them again.
  Treebind can [make one HTTP call to it](reload-hook.md) after such a pull, and does not restart it. If the application
  saves its old version over the new files first, Treebind commits that, or, with `direction: pull`, holds back the next update of
  that file.
- **Start from an empty repository** when the directory has files already, unless the branch holds exactly those files
  ([the checkout](checkout.md#what-it-does)).

## When not to use it

- **Files only go from Git to the application.** Treebind has `direction: pull`, but these are simpler:
  [git-sync](https://github.com/kubernetes/git-sync) pulls a repository into a local directory, once or on an interval,
  and can run a command or call a webhook after a sync. It publishes each version through a symbolic link: an
  application that needs its files in a directory of its own, with no link, is a reason to take Treebind here too. An
  [init container](https://kubernetes.io/docs/concepts/workloads/pods/init-containers/) can clone a repository before the
  application starts. An [image volume](https://kubernetes.io/docs/tasks/configure-pod-container/image-volumes/) puts the
  files of an OCI image or artifact in a Pod, if your container runtime supports it.
- **The application has a Git integration that understands its data.** Use that.
  [Grafana Git Sync](https://grafana.com/docs/grafana/latest/as-code/git-sync/) works in both directions, from the UI and
  from the repository, and can require pull requests. It syncs dashboards and folders, and no alerts or data sources. Treebind can open a [pull request](pull-requests.md) for what the
  application changed, but it does not review it, and when both sides changed a file, [one whole file wins](conflicts.md).
- **The data is large, binary or changes all the time.** Treebind fetches
  [the whole history of the branch](checkout.md#memory-and-room-for-a-large-repository) to the volume, does not commit a
  file until it has been quiet for a while, and [limits its commits per hour](echo-loops.md). Use
  [volume snapshots](https://kubernetes.io/docs/concepts/storage/volume-snapshots/), if your storage driver supports them,
  or [VolSync](https://volsync.readthedocs.io/en/stable/), which replicates volumes and can back them up.
- **You can live without edits in the UI.** Keep manifests in Git and let [Flux](https://fluxcd.io/) or
  [Argo CD](https://argo-cd.readthedocs.io/en/stable/) apply them: both keep a cluster in step with what Git says. For
  Grafana, add [grafana-operator](https://github.com/grafana/grafana-operator), which manages instances, dashboards and
  data sources as Kubernetes resources.
