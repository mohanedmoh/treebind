# Recipe: n8n workflows in Git, edited in the browser and in the repository

The workflows of an [n8n](https://n8n.io/) live in a repository. When someone publishes a workflow in the editor, it becomes a commit. A push to the
branch is live in the running n8n within the interval of the Treebind, with no restart and no moment in which the workflow is off.

> **Not in a release yet.** The bridge that this needs comes with the release after `v0.1.0-beta.2`. The commands below name that release,
> `v0.1.0-beta.3`, and work once it is there.

**If you have a Business or an Enterprise plan of n8n, look at
[its own source control](https://docs.n8n.io/administer/use-source-control-and-environments) first.** It is part of the editor, it carries folders, tags and the columns of data tables
too, and n8n supports it. People push and pull there with a button or a call. This recipe is for an n8n without such a plan, and for one whose published
changes have to become commits by themselves.

n8n keeps its workflows in a database, so the [bridge](../bridge.md) runs beside it. It writes each workflow to a file, and brings a file that came from
Git into n8n, over the public API of n8n.

It starts where the [quickstart](../quickstart.md) has made its Git server: the operator installed, the server of its step 2 running, and
the namespace `demo` with the Secret `git-deploy-key` and the ConfigMap `git-known-hosts` of its step 4.

## The repository

One workflow, which answers a webhook with a text, made in the Git server's pod:

<!-- tested: make-the-repository -->
```sh
kubectl -n git-server exec -i deploy/git-server -- su git -c sh <<'EOF'
git init -q --bare /srv/git/workflows.git
git init -q ~/workflows && cd ~/workflows
git remote add origin /srv/git/workflows.git
cat > hello.json <<'WORKFLOW'
{
  "id": "hello",
  "name": "Say hello",
  "nodes": [
    {"id": "ask", "name": "Webhook", "type": "n8n-nodes-base.webhook", "typeVersion": 2, "position": [0, 0], "webhookId": "hello", "parameters": {"path": "hello", "responseMode": "lastNode"}},
    {"id": "text", "name": "Text", "type": "n8n-nodes-base.set", "typeVersion": 3.4, "position": [220, 0], "parameters": {"assignments": {"assignments": [{"id": "text", "name": "text", "value": "Hello from Git", "type": "string"}]}}}
  ],
  "connections": {"Webhook": {"main": [[{"node": "Text", "type": "main", "index": 0}]]}},
  "settings": {"executionOrder": "v1"},
  "published": true
}
WORKFLOW
git add hello.json
git commit -q -m "Add the workflow that says hello"
git push -q -u origin main
EOF
```

A file has the name of the ID of its workflow, and `published` says whether the workflow is on.

## n8n and the bridge

Three secrets: the key that n8n encrypts the credentials of the workflows with, the password of the owner of this n8n, and the token that the agent shows to
the bridge:

<!-- tested: make-the-secrets -->
```sh
kubectl -n demo create secret generic n8n \
  --from-literal=encryption-key="$(openssl rand -hex 32)" \
  --from-literal=owner-password="N8n-$(openssl rand -hex 16)" \
  --from-literal=token="$(openssl rand -hex 32)"
```

n8n with the bridge beside it:

<!-- tested: start-n8n -->
```sh
kubectl apply -f - <<'EOF'
apiVersion: v1
kind: ConfigMap
metadata: {name: n8n-bridge, namespace: demo}
data:
  bridge.yaml: |
    app: n8n
---
apiVersion: v1
kind: PersistentVolumeClaim
metadata: {name: n8n, namespace: demo}
spec:
  accessModes: [ReadWriteOnce]
  resources:
    requests: {storage: 1Gi}
---
apiVersion: apps/v1
kind: Deployment
metadata: {name: n8n, namespace: demo}
spec:
  replicas: 1
  strategy: {type: Recreate}
  selector:
    matchLabels: {app: n8n}
  template:
    metadata:
      labels: {app: n8n}
    spec:
      securityContext: {runAsUser: 1000, runAsGroup: 1000, fsGroup: 1000, fsGroupChangePolicy: OnRootMismatch}
      terminationGracePeriodSeconds: 240
      initContainers:
      - name: install-the-bridge
        image: ghcr.io/treebind/treebind-bridge:v0.1.0-beta.3
        args: [install, /bridge]
        volumeMounts:
        - {name: program, mountPath: /bridge}
      containers:
      - name: n8n
        image: n8nio/n8n:3.7.5@sha256:ffdb8e7579dc895a636f2454beddc52d2fdb96877b5469f89bc5d0d95b955f67
        env: &n8n
        - {name: N8N_DIAGNOSTICS_ENABLED, value: "false"}
        - name: N8N_ENCRYPTION_KEY
          valueFrom: {secretKeyRef: {name: n8n, key: encryption-key}}
        ports:
        - {name: http, containerPort: 5678}
        readinessProbe:
          httpGet: {path: /healthz/readiness, port: http}
        volumeMounts:
        - {name: data, mountPath: /home/node/.n8n, subPath: n8n}
      - name: bridge
        image: n8nio/n8n:3.7.5@sha256:ffdb8e7579dc895a636f2454beddc52d2fdb96877b5469f89bc5d0d95b955f67
        command: [/bridge/treebind-bridge, run]
        env: *n8n
        ports:
        - {name: bridge, containerPort: 8377}
        livenessProbe:
          httpGet: {path: /healthz, port: bridge}
        volumeMounts:
        - {name: program, mountPath: /bridge}
        - {name: settings, mountPath: /etc/bridge}
        - {name: token, mountPath: /etc/bridge-token}
        - {name: api-key, mountPath: /etc/n8n-api-key}
        - {name: data, mountPath: /home/node/.n8n, subPath: n8n}
        - {name: data, mountPath: /data, subPath: bridge}
      volumes:
      - {name: program, emptyDir: {}}
      - {name: settings, configMap: {name: n8n-bridge}}
      - {name: token, secret: {secretName: n8n, items: [{key: token, path: token}]}}
      - {name: api-key, secret: {secretName: n8n-api-key, optional: true}}
      - {name: data, persistentVolumeClaim: {claimName: n8n}}
---
apiVersion: v1
kind: Service
metadata: {name: n8n, namespace: demo}
spec:
  selector: {app: n8n}
  publishNotReadyAddresses: true
  ports:
  - {name: http, port: 5678, targetPort: http}
  - {name: bridge, port: 8377, targetPort: bridge}
EOF
kubectl -n demo rollout status deployment/n8n --timeout=10m
```

- **The bridge has one setting,** because it knows n8n and brings the driver for it along. [All others](../bridge.md#the-settings) go on lines below that
  one. The bridge reads them when it starts, so `kubectl -n demo rollout restart deployment/n8n` after a change.
- **The bridge has the image, the variables and the volume of n8n.** The API of n8n cannot make a workflow that keeps the ID of its file. The command
  `n8n import:workflow` can, and it needs the database of n8n. If yours is Postgres, give the bridge the same `DB_*` variables as n8n.
- **Two directories of the claim.** `n8n` has what n8n keeps, with its database and its encrypted credentials. `bridge` has the files that are synced, in
  `objects`, and the state of the bridge. The agent syncs `objects` alone. Its pod mounts the whole claim though, so it could read the rest: give the
  bridge a claim of its own, and the Treebind that one, if that is too much.
- **`publishNotReadyAddresses`.** Without it nobody reaches n8n while the bridge beside it is down, for example because of a mistake in `bridge.yaml`.
- **`terminationGracePeriodSeconds`.** The bridge ends after the call that is under way, and one that makes new workflows can take minutes.
- **`optional: true`.** The key of the API is made in n8n, so n8n has to start before there is one.
- **The files have what people make:** no times, no counters, no test data that was pinned in the editor, and no name of the owner.

## The key of the API

The bridge needs a key of n8n's public API. This makes the account of the owner and the key, with the requests that the editor makes. The password goes to
the pod as input, and not as an argument, which the audit log of the cluster can have:

<!-- tested: make-the-key -->
```sh
cat > key.mjs <<'EOF'
const headers = {'Content-Type': 'application/json', 'browser-id': 'recipe'}
const ask = async (path, body) => {
  const answer = await fetch('http://localhost:5678/rest' + path, {method: 'POST', headers, body: JSON.stringify(body)})
  if (!answer.ok) throw new Error(`${path}: ${await answer.text()}`)
  headers.cookie = answer.headers.get('set-cookie')?.split(';')[0]
  return (await answer.json()).data
}
await ask('/owner/setup', {email: 'owner@example.org', firstName: 'The', lastName: 'Owner', password})
const {rawApiKey} = await ask('/api-keys', {label: 'bridge', expiresAt: null, scopes: [
  'workflow:list', 'workflow:read', 'workflow:update', 'workflow:delete', 'workflow:activate', 'workflow:deactivate',
  'tag:list', 'tag:create', 'workflowTags:update',
]})
process.stdout.write(rawApiKey)
EOF
password="$(kubectl -n demo get secret n8n -o go-template='{{index .data "owner-password" | base64decode}}')"
{ echo "const password = '$password'"; cat key.mjs; } |
  kubectl -n demo exec -i deploy/n8n -c n8n -- node --input-type=module - > api-key
kubectl -n demo create secret generic n8n-api-key --from-file=key=api-key
rm api-key
```

This key can do what the bridge needs and no more, in every plan of n8n. To archive a workflow it needs `workflow:delete`, with which it could also delete one
for good. The bridge never does.

For an n8n that has an owner already, make the key in the editor, under *Settings*, *n8n API*. Make it as the owner, who sees every workflow: one that the
key does not see looks to the bridge as if n8n did not have it. The editor offers a choice of scopes in an Enterprise plan, and in the others the key can do
all that the owner may. This opens the editor at `http://localhost:5678`:

<!-- not tested: it needs a browser -->
```sh
kubectl -n demo port-forward service/n8n 5678:5678
```

And this makes the Secret. Paste the key, press Enter, and then Ctrl-D:

<!-- not tested: it needs the key of an n8n of yours -->
```sh
kubectl -n demo create secret generic n8n-api-key --from-file=key=/dev/stdin
```

## The Treebind

<!-- tested: apply-the-treebind -->
```sh
kubectl apply -f - <<'EOF'
apiVersion: treebind.example.org/v1alpha1
kind: Treebind
metadata: {name: n8n, namespace: demo}
spec:
  agent: {runAsUser: 1000, runAsGroup: 1000, fsGroup: 1000}
  repository:
    url: ssh://git@git-server.git-server.svc.cluster.local/srv/git/workflows.git
    branch: main
    auth:
      sshKeySecretRef: {name: git-deploy-key, key: id_ed25519}
      knownHostsConfigMapRef: {name: git-known-hosts, key: known_hosts}
  target:
    claimName: n8n
    subPath: bridge/objects
  sync:
    direction: bidirectional
    interval: 10s
    settleTime: 2s
  commit:
    authorName: n8n
    authorEmail: n8n@example.org
    messageTemplate: "workflows: changed in n8n"
  hooks:
    postPull:
      service: {name: n8n, port: 8377}
      path: /sync
      timeout: 50s
      auth:
        bearerTokenSecretRef: {name: n8n, key: token}
EOF
```

The agent calls the bridge after the first pull, and again until the bridge has the key and n8n has the workflow. This can take three minutes, because the
kubelet shows a new Secret to a pod that runs only after a while:

<!-- tested: wait-until-ready -->
```sh
kubectl -n demo wait treebind/n8n --for=condition=Ready --timeout=5m
kubectl -n demo wait treebind/n8n --for=condition=HookFailed=false --timeout=10m
```

Ask the workflow:

<!-- tested: say-hello -->
```sh
kubectl -n demo exec deploy/n8n -c n8n -- wget -qO- http://localhost:5678/webhook/hello
```

<!-- output: from-git -->
```
{"text":"Hello from Git"}
```

## Edit in the editor

Open the workflow in the editor, change the text of the node *Text* to `Hello from the editor`, and press *Publish*. Or let this do the same, for the owner
that was made above. It keeps the requests of the editor in a file, because they are needed once more below:

<!-- tested: publish-in-the-editor -->
```sh
cat > edit.mjs <<'EOF'
const [text, publish] = process.argv.slice(2)
const headers = {'Content-Type': 'application/json', 'browser-id': 'recipe'}
const ask = async (method, path, body) => {
  const answer = await fetch('http://localhost:5678/rest' + path, {method, headers, body: JSON.stringify(body)})
  if (!answer.ok) throw new Error(`${path}: ${await answer.text()}`)
  headers.cookie ??= answer.headers.get('set-cookie').split(';')[0]
  return (await answer.json()).data
}
await ask('POST', '/login', {emailOrLdapLoginId: 'owner@example.org', password})
const {nodes, connections, versionId} = await ask('GET', '/workflows/hello')
nodes.find((node) => node.name === 'Text').parameters.assignments.assignments[0].value = text
const saved = await ask('PATCH', '/workflows/hello', {nodes, connections, versionId})
if (publish) await ask('POST', '/workflows/hello/activate', {versionId: saved.versionId})
EOF
password="$(kubectl -n demo get secret n8n -o go-template='{{index .data "owner-password" | base64decode}}')"
{ echo "const password = '$password'"; cat edit.mjs; } |
  kubectl -n demo exec -i deploy/n8n -c n8n -- node --input-type=module - "Hello from the editor" publish
```

Within a minute it is on the branch. Run this again if the commit is not there yet:

<!-- tested: see-the-commit -->
```sh
kubectl -n git-server exec deploy/git-server -- su git -c '
  git -C /srv/git/workflows.git log --format="%h %an: %s" main
  git -C /srv/git/workflows.git show main:hello.json | grep value'
```

<!-- output: the-commit -->
```
b41c9d2 n8n: workflows: changed in n8n
7f3a1e8 Developer: Add the workflow that says hello
              "value": "Hello from the editor"
```

The bridge writes every file in one form, with a line for each value, so the first commit changes the layout of the whole file and the next ones only what
somebody changed.

## Push a change

<!-- tested: push-a-change -->
```sh
kubectl -n git-server exec -i deploy/git-server -- su git -c sh <<'EOF'
cd ~/workflows
git pull -q
sed -i 's/Hello from the editor/Hello from Git again/' hello.json
git commit -q -am "Say hello from Git again"
git push -q
EOF
```

Within the interval the workflow gives the new answer, with the command of before:

<!-- output: from-git-again -->
```
{"text":"Hello from Git again"}
```

**Reload the editor after a pull.** A tab that is still open shows the old workflow, and n8n takes a save from it. The version from Git stays live until
somebody publishes that save.

## When both sides change

A saved change that is not published is not in the file, and the bridge does not write over it. Change the text again and do not publish it:

<!-- tested: save-a-draft -->
```sh
password="$(kubectl -n demo get secret n8n -o go-template='{{index .data "owner-password" | base64decode}}')"
{ echo "const password = '$password'"; cat edit.mjs; } |
  kubectl -n demo exec -i deploy/n8n -c n8n -- node --input-type=module - "Hello from a draft"
```

Then push another version of the same workflow:

<!-- tested: push-against-the-draft -->
```sh
kubectl -n git-server exec -i deploy/git-server -- su git -c sh <<'EOF'
cd ~/workflows
sed -i 's/Hello from Git again/Hello from a review/' hello.json
git commit -q -am "Say hello from a review"
git push -q
EOF
kubectl -n demo wait treebind/n8n --for=condition=HookFailed=true --timeout=2m
```

The Treebind has the condition `HookFailed`, and the bridge says why:

<!-- tested: ask-the-bridge -->
```sh
kubectl -n demo exec deploy/n8n -c bridge -- /bridge/treebind-bridge sync || true
```

<!-- output: the-conflict -->
```
hello: conflict (changed in Git, and the application holds an edit that is not published)
not in step: 1
```

n8n still answers as before, and the draft is still in the editor. To keep it, publish it and run the command below with `take app hello`: it becomes the next
commit. Or take the version of Git, which replaces the draft. The history of the workflow in n8n has the draft for some time:

<!-- tested: take-the-version-of-git -->
```sh
kubectl -n demo exec deploy/n8n -c bridge -- /bridge/treebind-bridge take git hello
```

<!-- output: the-choice -->
```
hello: import (a person chose this side)
in step
```

<!-- output: from-the-review -->
```
{"text":"Hello from a review"}
```

## What to know before you use it

- **Credentials are not in Git.** A file has the ID and the name of each credential that its workflow uses, and nothing else of it. n8n looks for the
  credential by its ID and then by its name and type, so an n8n that is filled from the branch needs credentials with the same names. A workflow whose
  credential this n8n does not have is saved and not published, the version from before stays live, and `HookFailed` names the credential.
- **A trigger that cannot start,** because its service is down or refuses the credential, is not a fault that the Treebind shows: n8n publishes the
  workflow and goes on trying by itself. `GET /api/v1/workflows/<id>/publication-status` of n8n 3.7.5 says how it stands. An n8n that runs with
  `N8N_USE_WORKFLOW_PUBLICATION_SERVICE=false` switches the workflow off instead. `HookFailed` then says why, and the bridge tries again.
- **A secret that somebody types into a node is in the file.** When the agent recognises one, it leaves the file out until the secret is out of it, and
  [`FilesLeftOut`](../local-changes.md#it-leaves-out-a-file-that-holds-a-new-secret) says so. Use a credential.
- **Whoever can push to the branch can run code in n8n,** because a *Code* node is code, and can use every credential of that n8n. Protect the branch. The key
  of the API is as strong. Of the containers only the bridge has it.
- **The file of a published workflow has the published version.** A workflow that was never published has its last save in the file, with `"published": false`.
  The name, the settings and the tags have no draft: a change of them is live and committed at once.
- **A workflow that is archived or deleted in n8n** loses its file. A file that is removed in Git does not remove its workflow, which is reported, unless the settings of
  the bridge have `removeObjects: true`. The bridge then archives the workflow and never deletes it. A file that comes back brings it back from the archive.
- **Most settings of a workflow can be changed in a file, and not taken out.** The API of n8n forgets only the time zone and the error workflow. For another one
  the bridge reports that n8n keeps it. Write the value that you want. A few settings, `binaryMode` for one, n8n takes from the editor alone: the log of the
  bridge names them, and the next edit in n8n brings its own value back to Git.
- **What stays in n8n:** the folder, the description, the pinned data, who owns the workflow, and its runs.
- **An edit that is saved in the moment in which the bridge writes the same workflow** is written over. The log of the bridge says so in
  most cases, and the history of the workflow has the edit.
- **Memory and time.** New workflows are made by a command of n8n that takes about 330 MB and some seconds for all of them. It imports none when one of the
  files is wrong, so the bridge then tries again with fewer, some seconds each time. All others are written over the API.
- **When the pod stops while new workflows are made,** they can be in n8n and off, and the bridge reports that a call was cut off, because it cannot know what
  became of it. `treebind-bridge take git <id>...` goes on with the files.
- **When you update n8n,** change the image of both containers. The two have to be the same version, because they use the same database.
- **When you restore a backup of the database,** or start with an empty one, read [what the bridge does not know](../bridge.md#what-it-does-not-do) first.
- **The port of the bridge** lets in whoever has the token, and the password and the token cross the network of the cluster in the clear. Let in only the pods
  that need it, the sync pod among them, with [a NetworkPolicy](../network-policies.md#the-application-that-the-hook-calls).
- **With more than one node** of the cluster, the sync pod has to run where n8n does, for a `ReadWriteOnce` claim. Add
  `placement: {appSelector: {matchLabels: {app: n8n}}}` to the `spec` of the Treebind ([storage](../storage-support.md)).
- **One n8n process.** An n8n in queue mode, with workers or with more than one main process, was not tried.

This page is run with version 3.7.5 and SQLite. The driver was tried with Postgres and with 2.50.19 too. It uses the public API of n8n, which can change in a later version.

## Clean up

<!-- tested: clean-up -->
```sh
kubectl -n demo delete treebind/n8n service/n8n deployment/n8n configmap/n8n-bridge pvc/n8n secret/n8n secret/n8n-api-key
```
