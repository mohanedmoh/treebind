# Recipe: the files of two clusters, kept in step through one branch

The same application runs in two clusters, and each writes files on a volume of its own. With a Treebind in each cluster, and one branch that both follow,
a file that is written in one is in the other a moment later, with a commit that says which cluster it came from. Nothing connects the
clusters to each other: each needs to reach the Git host and nothing else.

This is for files that change now and then, such as configuration, dashboards or templates. It is not for a database, nor for a file that both
write all the time: the clusters agree within seconds and not at once, and when both change one file, one version wins as a whole.

It starts where the [quickstart](../quickstart.md) has made its Git server: the operator installed, the server of its step 2 running, and
the namespace `demo` with the Secret `git-deploy-key` of its step 4. Work in the same directory, which has the file `deploy-key`.

That cluster is `east` here, and a second one is `west`. The commands name them by these contexts of your kubeconfig, which
`kubectl config rename-context <name> east` gives them. With kind, make the second one like this:

<!-- not tested: the script makes the cluster and the context -->
```sh
kind create cluster --name west
kubectl config rename-context kind-west west
```

## The second cluster

Install the operator in `west` with step 1 of [the quickstart](../quickstart.md#1-install-the-operator), between these two commands:

<!-- not tested: the script installs the operator between them -->
```sh
kubectl config use-context west
kubectl config use-context east
```

Then give it the same key:

<!-- tested: give-the-key -->
```sh
kubectl --context west create namespace demo
kubectl --context west -n demo create secret generic git-deploy-key --from-file=id_ed25519=deploy-key
```

With a Git host of your own, give each cluster a key of its own instead, so that you can take one away.

## A Git server that both reach

Both clusters can reach a Git host outside of them. The server of the quickstart is inside `east`, so open a port of its node for this page:

<!-- tested: open-the-git-server -->
```sh
kubectl --context east -n git-server patch service git-server -p '{"spec": {"type": "NodePort"}}'
node=$(kubectl --context east get nodes -o jsonpath='{.items[0].status.addresses[?(@.type=="InternalIP")].address}')
port=$(kubectl --context east -n git-server get service git-server -o jsonpath='{.spec.ports[0].nodePort}')
echo "$node:$port" > git-server-address
echo "[$node]:$port $(kubectl --context east -n git-server exec deploy/git-server -- cat /etc/ssh/ssh_host_ed25519_key.pub | cut -d' ' -f1,2)" > shared-known-hosts
for cluster in east west; do
  kubectl --context "$cluster" -n demo create configmap shared-known-hosts --from-file=known_hosts=shared-known-hosts
done
```

And a repository with one file:

<!-- tested: make-the-repository -->
```sh
kubectl --context east -n git-server exec -i deploy/git-server -- su git -c sh <<'EOF'
git init -q --bare /srv/git/shared.git
git init -q ~/shared && cd ~/shared
git remote add origin /srv/git/shared.git
echo "colour: green" > settings.yaml
git add settings.yaml
git commit -q -m "Add the settings"
git push -q -u origin main
EOF
```

## The same manifest in both

A claim, a Treebind and a pod that stands in for the application. The clusters differ in one place, the author of the commits. `git.example.org` stands for
your Git host, and the `sed` puts the server of this page there:

<!-- tested: apply-the-manifest -->
```sh
for cluster in east west; do
  sed "s/git.example.org/$(cat git-server-address)/" <<EOF | kubectl --context "$cluster" apply -f -
apiVersion: v1
kind: PersistentVolumeClaim
metadata: {name: shared, namespace: demo}
spec:
  accessModes: [ReadWriteOnce]
  resources:
    requests: {storage: 100Mi}
---
apiVersion: treebind.example.org/v1alpha1
kind: Treebind
metadata: {name: shared, namespace: demo}
spec:
  agent: {fsGroup: 65532}
  repository:
    url: ssh://git@git.example.org/srv/git/shared.git
    branch: main
    auth:
      sshKeySecretRef: {name: git-deploy-key, key: id_ed25519}
      knownHostsConfigMapRef: {name: shared-known-hosts, key: known_hosts}
  target:
    claimName: shared
    subPath: files
  sync:
    direction: bidirectional
    interval: 10s
    settleTime: 2s
  commit:
    authorName: $cluster
    authorEmail: $cluster@example.org
---
apiVersion: v1
kind: Pod
metadata: {name: shared-app, namespace: demo}
spec:
  securityContext: {fsGroup: 65532, fsGroupChangePolicy: OnRootMismatch}
  containers:
  - name: app
    image: busybox:1.38
    command: [sh, -c, 'trap "exit 0" TERM; sleep infinity & wait']
    volumeMounts:
    - {name: data, mountPath: /data, subPath: files}
  volumes:
  - name: data
    persistentVolumeClaim: {claimName: shared}
EOF
done
```

<!-- tested: wait-until-ready -->
```sh
for cluster in east west; do
  kubectl --context "$cluster" -n demo wait pod/shared-app --for=condition=Ready --timeout=3m
  kubectl --context "$cluster" -n demo wait treebind/shared --for=condition=Ready --timeout=5m
done
```

## Write in one, read in the other

<!-- tested: write-in-both -->
```sh
kubectl --context east -n demo exec shared-app -- sh -c 'echo "written in the east" > /data/east.txt'
kubectl --context west -n demo exec shared-app -- sh -c 'echo "written in the west" > /data/west.txt'
```

Within two intervals each cluster has both files. Run this again if one is missing:

<!-- tested: read-in-both -->
```sh
for cluster in east west; do
  echo "$cluster:"
  kubectl --context "$cluster" -n demo exec shared-app -- sh -c 'cat /data/*.txt'
done
```

<!-- output: both-files -->
```
east:
written in the east
written in the west
west:
written in the east
written in the west
```

When both agents push at about the same time, the second one puts its commit on top of the other's and pushes again. That is no conflict, because they
changed different files.

## Change the same file in both

<!-- tested: change-the-same-file -->
```sh
kubectl --context east -n demo exec shared-app -- sh -c 'echo "colour: red" > /data/settings.yaml'
kubectl --context west -n demo exec shared-app -- sh -c 'echo "colour: blue" > /data/settings.yaml'
```

The first push wins with the default `conflictPolicy`, `followRemote`, so one of the two colours is in both clusters within two intervals:

<!-- tested: compare-the-file -->
```sh
east=$(kubectl --context east -n demo exec shared-app -- cat /data/settings.yaml)
west=$(kubectl --context west -n demo exec shared-app -- cat /data/settings.yaml)
[ "$east" = "$west" ] && echo "the clusters agree"
```

<!-- output: they-agree -->
```
the clusters agree
```

The version that lost is kept on the volume of its cluster, and the condition `Conflict` of the Treebind there says so
([getting it back](../conflicts.md#getting-back-a-version-that-lost)). To let one cluster always win, set
`conflictPolicy: followLocal` in the Treebind of that one and leave the other as it is.

That condition is `False` with the reason `ConflictResolved`, because nothing waits for a person.

**It ends there.** What an agent pulls is not a change of the application, so nothing goes back, and no commit is made until someone writes a
file again. The usual way to a loop is an application that writes a file whenever the other cluster's file arrives. `spec.commit.maxPerHour` holds
that to 60 commits an hour in each cluster ([echo loops](../echo-loops.md)).

The branch tells which cluster wrote what:

<!-- tested: see-the-history -->
```sh
kubectl --context east -n git-server exec deploy/git-server -- su git -c 'git -C /srv/git/shared.git log --format="%an" main' | sort -u
```

<!-- output: the-authors -->
```
Developer
east
west
```

## What to know before you use it

- **When the volumes have files already**, start with one cluster and an empty repository: its first sync commits what is there. The directory of the
  second one has to be empty then, or hold exactly the same files. Otherwise its Treebind says `DirectoryNotEmpty` and changes nothing
  ([the first checkout](../checkout.md)).
- **An application has to notice the new files.** Many read theirs at the start only. Ask for a reload with [the call after a pull](../reload-hook.md), in each
  cluster its own.
- **A file that is deleted in one cluster is deleted in both.** An agent does not apply an update that removes more than 100 files, or every one, until you
  let it ([the cap](../deletion-guard.md#the-cap)), so a volume that was emptied by mistake does not empty the other.
- **Keep apart what differs.** A file with the name of the cluster or an address of it does not belong on the branch: leave it out with `spec.paths.exclude`,
  or give each cluster a directory of its own with [`spec.repository.path`](../repository-path.md).
- **With [pull requests](../pull-requests.md), name the branches.** A Treebind pushes to `treebind/<namespace>/<name>` when nothing else is set, which is one
  branch for the two clusters here, and the second would be refused. Set `spec.sync.pullRequest.branch` to another one in each.
- **More than two clusters** work in the same way. Each push can lose the race against the others and is then made again, so more clusters that write at
  the same time take longer to agree.

## Clean up

<!-- tested: clean-up -->
```sh
kubectl --context east -n demo delete pod/shared-app treebind/shared pvc/shared configmap/shared-known-hosts
kubectl --context east -n git-server patch service git-server -p '{"spec": {"type": "ClusterIP"}}'
rm git-server-address shared-known-hosts
```

Then delete the cluster `west`. When kind made it:

<!-- not tested: the script deletes the cluster -->
```sh
kind delete cluster --name west
kubectl config delete-context west
```
