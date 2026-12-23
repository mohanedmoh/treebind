# Recipe: Node-RED flows in Git, edited in the browser and in the repository

The flows of a [Node-RED](https://nodered.org/) live in a repository. When someone presses *Deploy* in the editor, the flow file becomes a
commit. A push to the branch is in the running Node-RED within the interval of the Treebind, with no restart: the agent pulls the file, and then
asks Node-RED to read it again with [the call after a pull](../reload-hook.md). The credentials of the flows stay on the volume.

> **New in the release after `v0.1.0-beta.1`.** `spec.hooks` is not in `v0.1.0-beta.1` or any release before it. Until the next release is
> out, the one that the quickstart installs refuses the Treebind of this page.

Node-RED can also keep its flows in Git by itself, with its [Projects](https://nodered.org/docs/user-guide/projects/): people commit, pull and
push by hand in the editor, and Node-RED holds the key of the repository. Use one or the other: a project has its flow file in another place.
If you come from a project, take its `flows_cred.json` out of the branch first: the agent writes every file of the branch to the volume, and this
Node-RED cannot decrypt that one.

It starts where the [quickstart](../quickstart.md) has made its Git server: the operator installed, the server of its step 2 running, and
the namespace `demo` with the Secret `git-deploy-key` and the ConfigMap `git-known-hosts` of its step 4.

## The repository

One flow, which answers `/hello` with a text, made in the Git server's pod:

<!-- tested: make-the-repository -->
```sh
kubectl -n git-server exec -i deploy/git-server -- su git -c sh <<'EOF'
git init -q --bare /srv/git/flows.git
git init -q ~/flows && cd ~/flows
git remote add origin /srv/git/flows.git
cat > flows.json <<'FLOWS'
[
    {"id": "hello", "type": "tab", "label": "Hello"},
    {"id": "ask", "type": "http in", "z": "hello", "name": "", "url": "/hello", "method": "get", "x": 110, "y": 80, "wires": [["text"]]},
    {"id": "text", "type": "template", "z": "hello", "name": "", "field": "payload", "fieldType": "msg", "format": "text", "syntax": "plain", "template": "Hello from Git", "output": "str", "x": 270, "y": 80, "wires": [["answer"]]},
    {"id": "answer", "type": "http response", "z": "hello", "name": "", "statusCode": "", "x": 430, "y": 80, "wires": []}
]
FLOWS
git add flows.json
git commit -q -m "Add the flow that says hello"
git push -q -u origin main
EOF
```

## Node-RED and the Treebind

Three secrets: the password of the editor, the token that the agent asks for the reload with, and the key that Node-RED encrypts the credentials of
the flows with:

<!-- tested: make-the-secrets -->
```sh
kubectl -n demo create secret generic node-red \
  --from-literal=admin-password="$(openssl rand -hex 16)" \
  --from-literal=credential-secret="$(openssl rand -hex 32)" \
  --from-literal=reload-token="$(openssl rand -hex 32)"
```

<!-- tested: apply-the-manifest -->
```sh
kubectl apply -f - <<'EOF'
apiVersion: v1
kind: PersistentVolumeClaim
metadata: {name: node-red, namespace: demo}
spec:
  accessModes: [ReadWriteOnce]
  resources:
    requests: {storage: 500Mi}
---
apiVersion: treebind.example.org/v1alpha1
kind: Treebind
metadata: {name: node-red, namespace: demo}
spec:
  agent: {runAsUser: 1000, runAsGroup: 1000, fsGroup: 1000}
  repository:
    url: ssh://git@git-server.git-server.svc.cluster.local/srv/git/flows.git
    branch: main
    auth:
      sshKeySecretRef: {name: git-deploy-key, key: id_ed25519}
      knownHostsConfigMapRef: {name: git-known-hosts, key: known_hosts}
  target:
    claimName: node-red
    subPath: flows
  sync:
    direction: bidirectional
    interval: 10s
    settleTime: 2s
  commit:
    authorName: node-red
    authorEmail: node-red@example.org
    messageTemplate: "flows: deployed in the editor"
  paths:
    include: [flows.json]
  hooks:
    postPull:
      service: {name: node-red, port: 1880}
      path: /flows
      headers:
      - {name: Node-RED-Deployment-Type, value: reload}
      auth:
        bearerTokenSecretRef: {name: node-red, key: reload-token}
      paths: [flows.json]
---
apiVersion: v1
kind: ConfigMap
metadata: {name: node-red-settings, namespace: demo}
data:
  settings.js: |
    const bcrypt = require('bcryptjs')
    const {ADMIN_PASSWORD, CREDENTIAL_SECRET, RELOAD_TOKEN} = process.env

    module.exports = {
      flowFilePretty: true,
      credentialSecret: CREDENTIAL_SECRET,
      adminAuth: {
        type: 'credentials',
        users: [{username: 'admin', password: bcrypt.hashSync(ADMIN_PASSWORD, 8), permissions: '*'}],
        tokens: async (token) => token === RELOAD_TOKEN ? {username: 'treebind', permissions: 'flows.write'} : null,
      },
    }
---
apiVersion: apps/v1
kind: Deployment
metadata: {name: node-red, namespace: demo}
spec:
  replicas: 1
  strategy: {type: Recreate}
  selector:
    matchLabels: {app: node-red}
  template:
    metadata:
      labels: {app: node-red}
    spec:
      securityContext: {runAsUser: 1000, runAsGroup: 1000, fsGroup: 1000, fsGroupChangePolicy: OnRootMismatch}
      containers:
      - name: node-red
        image: nodered/node-red:5.0.12-minimal@sha256:d76ce806dc53d397bd9ea88dc09db3d899cc9dc637d45a009c72a54371b9a094
        env:
        - {name: FLOWS, value: flows/flows.json}
        - name: ADMIN_PASSWORD
          valueFrom: {secretKeyRef: {name: node-red, key: admin-password}}
        - name: CREDENTIAL_SECRET
          valueFrom: {secretKeyRef: {name: node-red, key: credential-secret}}
        - name: RELOAD_TOKEN
          valueFrom: {secretKeyRef: {name: node-red, key: reload-token}}
        ports:
        - {name: http, containerPort: 1880}
        readinessProbe:
          httpGet: {path: /, port: http}
        volumeMounts:
        - {name: data, mountPath: /data, subPath: user}
        - {name: data, mountPath: /data/flows, subPath: flows}
        - {name: settings, mountPath: /data/settings.js, subPath: settings.js}
      volumes:
      - name: data
        persistentVolumeClaim: {claimName: node-red}
      - name: settings
        configMap: {name: node-red-settings}
---
apiVersion: v1
kind: Service
metadata: {name: node-red, namespace: demo}
spec:
  selector: {app: node-red}
  ports:
  - {name: http, port: 1880, targetPort: http}
EOF
```

- **A directory for the flow file alone.** `FLOWS` puts it in `/data/flows`, the directory that is synced. The rest of `/data`, which holds the
  settings, the installed nodes and the sessions of the editor, is another directory of the claim, which is not synced.
- **`include: [flows.json]`.** Node-RED keeps the encrypted credentials, `flows_cred.json`, and its backups beside the flow file. The agent
  commits the flow file and nothing else.
- **`runAsUser: 1000`.** Node-RED writes the flow file with the mode `0600`, so only its own user can read it. The agent runs as that
  user, or it could not commit a deploy.
- **`Node-RED-Deployment-Type: reload`** makes `POST /flows` read the file again. Without it the same request replaces the flows with its body.
- **`tokens`** is the function of Node-RED's settings that knows a token that does not end. A token of `/auth/token` ends after a week.
- **`flowFilePretty`** gives each property of the file a line of its own, so that a commit shows what changed. The first deploy writes the whole
  file in that layout.
- **`credentialSecret`** is the same after every restart. Without it Node-RED makes one up and keeps it in `/data`.

The agent calls after the first pull too, and again until Node-RED is up and answers, which the last command waits for:

<!-- tested: wait-until-ready -->
```sh
kubectl -n demo rollout status deployment/node-red --timeout=5m
kubectl -n demo wait treebind/node-red --for=condition=Ready --timeout=5m
kubectl -n demo wait treebind/node-red --for=condition=HookFailed=false --timeout=5m
```

Ask the flow:

<!-- tested: say-hello -->
```sh
kubectl -n demo exec deploy/node-red -- curl -s http://localhost:1880/hello
```

<!-- output: from-git -->
```
Hello from Git
```

## Deploy in the editor

Open the editor at `http://localhost:1880` with these commands, and log in as `admin` with the password that the first one prints:

<!-- not tested: it needs a browser -->
```sh
kubectl -n demo get secret node-red -o go-template='{{index .data "admin-password" | base64decode}}{{"\n"}}'
kubectl -n demo port-forward service/node-red 1880:1880
```

Change the text of the template node to `Hello from the editor`, add an *http request* node with *basic authentication*, a user name and a
password, and press *Deploy*. Or let this do the same, with the requests that the editor makes:

<!-- tested: deploy-in-the-editor -->
```sh
kubectl -n demo exec -i deploy/node-red -- node --input-type=module - <<'EOF'
const ask = async (path, options) => (await fetch('http://localhost:1880' + path, options)).json()
const {access_token} = await ask('/auth/token', {method: 'POST', body: new URLSearchParams({
  client_id: 'node-red-editor', grant_type: 'password', scope: '*', username: 'admin', password: process.env.ADMIN_PASSWORD,
})})
const headers = {'Authorization': 'Bearer ' + access_token, 'Content-Type': 'application/json', 'Node-RED-API-Version': 'v2'}
const {rev, flows} = await ask('/flows', {headers})
flows.find((node) => node.id === 'text').template = 'Hello from the editor'
flows.push({
  id: 'stock', type: 'http request', z: 'hello', name: 'Ask for the stock', method: 'GET', ret: 'txt', url: 'http://stock.example.org/',
  authType: 'basic', x: 130, y: 160, wires: [[]], credentials: {user: 'reader', password: 'example'},
})
await ask('/flows', {method: 'POST', headers, body: JSON.stringify({rev, flows})})
EOF
```

A few seconds later the deploy is on the branch. Run this again if the commit is not there yet:

<!-- tested: see-the-commit -->
```sh
kubectl -n git-server exec deploy/git-server -- su git -c '
  git -C /srv/git/flows.git log --format="%h %an: %s" main
  git -C /srv/git/flows.git ls-tree --name-only main'
```

<!-- output: the-commit -->
```
d3de362 node-red: flows: deployed in the editor
a8b732d Developer: Add the flow that says hello
flows.json
```

`flows_cred.json`, which now holds the user name and the password, is not there.

## Push a change

<!-- tested: push-a-change -->
```sh
kubectl -n git-server exec -i deploy/git-server -- su git -c sh <<'EOF'
cd ~/flows
git pull -q
sed -i 's/Hello from the editor/Hello from Git again/' flows.json
git commit -q -am "Say hello from Git again"
git push -q
EOF
```

Within the interval the flow gives the new answer, with the command of before:

<!-- output: from-git-again -->
```
Hello from Git again
```

The node with the password still has it:

<!-- tested: ask-for-the-credential -->
```sh
kubectl -n demo exec -i deploy/node-red -- node --input-type=module - <<'EOF'
const ask = async (path, options) => (await fetch('http://localhost:1880' + path, options)).json()
const {access_token} = await ask('/auth/token', {method: 'POST', body: new URLSearchParams({
  client_id: 'node-red-editor', grant_type: 'password', scope: '*', username: 'admin', password: process.env.ADMIN_PASSWORD,
})})
console.log(await ask('/credentials/http-request/stock', {headers: {'Authorization': 'Bearer ' + access_token}}))
EOF
```

<!-- output: the-credential -->
```
{ user: 'reader', has_password: true }
```

## What to know before you use it

- **A flow file that is not right stops every flow, and Node-RED says that all is well.** It answers the reload with a 204 when the file is
  not valid JSON, and runs no flow at all. So `HookFailed` stays `False`. It does the same when a flow uses a node that is not installed: the flows wait
  for it. The log of Node-RED says so in both cases. Install a new node in Node-RED before you push a flow that uses it, and check the file in
  the CI of the repository, for example with `jq -es 'length == 1 and (.[0] | type == "array")' flows.json`, which refuses an empty file too.
- **Do not deploy while the file is broken.** The editor shows no flow then, and a deploy writes that over the file and removes the credentials of
  every node that it does not show. Mend the file with a push first.
- **A deploy can replace a push.** An editor that is open is told that the flows changed, and its next deploy asks whether to review, to merge or to
  overwrite. A deploy in the moment between the pull and the reload is not asked: it replaces the pushed file, and is committed over it
  ([the call](../reload-hook.md#what-it-does-not-do)). The push is still in the history of the branch.
- **All flows are in one file**, so a deploy and a push that meet are a [conflict](../conflicts.md), whatever they changed. The branch wins with
  the default `conflictPolicy`, `followRemote`, and the deploy that lost is kept on the volume.
- **Only what a node keeps as a credential stays out of Git.** A password in a *function* node, a header or a URL is in the flow file, and is
  pushed with it. When the agent recognises one, it leaves out the file until the secret is out of it, and
  [`FilesLeftOut`](../local-changes.md#it-leaves-out-a-file-that-holds-a-new-secret) says so. No deploy is committed until then, and no push is pulled.
- **A new Node-RED on an empty claim has the flows and none of their credentials**: enter them once. A push that removes a node removes its
  credentials at the next deploy.
- **Whoever can push to the branch can run code in Node-RED**, because a *function* or an *exec* node is code, and can read the three secrets, which
  are in its environment, and the credentials of every node. The reload token is as strong: the permission `flows.write` that the reload needs
  also replaces the flows. Protect the branch, and keep both as you keep the password of the editor.
- **`adminAuth` protects the editor and not what the flows answer.** Every pod that reaches the Service can ask `/hello`. Set `httpNodeAuth` in the
  settings, or let in only the pods that need it, the sync pod among them, with
  [a NetworkPolicy](../network-policies.md#the-application-that-the-hook-calls). The password and the token cross the network of the cluster in the clear.
- **With more than one node** of the cluster, the sync pod has to run where Node-RED does, for a `ReadWriteOnce` claim. Add
  `placement: {appSelector: {matchLabels: {app: node-red}}}` to the `spec` of the Treebind ([storage](../storage-support.md)).

This is what version 5.0.12 does.

## Clean up

<!-- tested: clean-up -->
```sh
kubectl -n demo delete service/node-red deployment/node-red configmap/node-red-settings treebind/node-red pvc/node-red secret/node-red
```
