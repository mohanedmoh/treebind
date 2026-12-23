# Recipe: Home Assistant automations in Git, made in the UI or in the repository

[Home Assistant](https://www.home-assistant.io/) writes the automations that people make in its UI to `automations.yaml`, on its volume, where they have
no history. Here every one becomes a commit. A push to the branch is in the running Home Assistant within the interval of the Treebind, with no
restart: the agent pulls the files, and then asks Home Assistant to read its YAML again with [the call after a pull](../reload-hook.md). A file that
cannot be read leaves the old automations running, and the Treebind says so.

> **New in the release after `v0.1.0-beta.1`.** `spec.hooks` is not in `v0.1.0-beta.1` or any release before it. Until the next release is
> out, the one that the quickstart installs refuses the Treebind of this page.

**Only the YAML files that you name are synced, and much of a Home Assistant is not in YAML.** The integrations, the devices, the users, and the helpers
and dashboards that are made in the UI are in `.storage/`. They stay on the volume, as do the passwords in `secrets.yaml` and the database with the
history. So this gives your automations a history and a review, and it is no backup: use
[the one of Home Assistant](https://www.home-assistant.io/common-tasks/general/#backups) for that.

It starts where the [quickstart](../quickstart.md) has made its Git server: the operator installed, the server of its step 2 running, and
the namespace `demo` with the Secret `git-deploy-key` and the ConfigMap `git-known-hosts` of its step 4.

## Home Assistant

This one is new, and makes its first configuration when it starts. For [one that you have already](#a-home-assistant-that-you-have-already), a few things
are different.

<!-- tested: start-home-assistant -->
```sh
kubectl apply -f - <<'EOF'
apiVersion: v1
kind: PersistentVolumeClaim
metadata: {name: home-assistant, namespace: demo}
spec:
  accessModes: [ReadWriteOnce]
  resources:
    requests: {storage: 2Gi}
---
apiVersion: apps/v1
kind: Deployment
metadata: {name: home-assistant, namespace: demo}
spec:
  replicas: 1
  strategy: {type: Recreate}
  selector:
    matchLabels: {app: home-assistant}
  template:
    metadata:
      labels: {app: home-assistant}
    spec:
      securityContext: {fsGroup: 65532, fsGroupChangePolicy: OnRootMismatch}
      containers:
      - name: home-assistant
        image: homeassistant/home-assistant:2026.12.3@sha256:fa89e5dd48140095bf5294949a4c8fdf5fd1bcf25bd2ef5b94638a68a140bbae
        ports:
        - {name: http, containerPort: 8123}
        readinessProbe:
          httpGet: {path: /manifest.json, port: http}
        volumeMounts:
        - {name: data, mountPath: /config, subPath: config}
      volumes:
      - name: data
        persistentVolumeClaim: {claimName: home-assistant}
---
apiVersion: v1
kind: Service
metadata: {name: home-assistant, namespace: demo}
spec:
  selector: {app: home-assistant}
  ports:
  - {name: http, port: 8123, targetPort: http}
EOF
kubectl -n demo rollout status deployment/home-assistant --timeout=15m
```

- **`fsGroup: 65532`** is the group of the agent. Home Assistant runs as root, and with this group on the volume the agent may replace its files.
- **`subPath: config`** leaves the root of the claim to the agent, which keeps its Git directory there, out of the sight of Home Assistant.

## The token of the reload

The agent needs a *long-lived access token* of an administrator. Open Home Assistant at `http://localhost:8123`, make the first user, and then make a token
under *your profile*, *Security*, *Long-lived access tokens*. The second command asks for it, so that it is not in the history of your shell:

<!-- not tested: it needs a browser -->
```sh
kubectl -n demo port-forward service/home-assistant 8123:8123
```

```
read -rs token && printf %s "$token" | kubectl -n demo create secret generic home-assistant --from-file=token=/dev/stdin
```

Or let this do the same, with the requests that the UI makes. It makes the user `owner` with a password of its own, and puts that in the Secret too:

<!-- tested: make-the-token -->
```sh
kubectl -n demo exec -i deploy/home-assistant -- python3 - <<'EOF' | kubectl create -f -
import asyncio, json, secrets
from aiohttp import ClientSession

HOME = 'http://localhost:8123/'

async def main():
    password = secrets.token_hex(16)
    async with ClientSession(HOME) as session:
        async def post(path, **body):
            async with session.post(path, **body) as answer:
                answer.raise_for_status()
                return await answer.json()
        first = await post('/api/onboarding/users', json={
            'client_id': HOME, 'name': 'Owner', 'username': 'owner', 'password': password, 'language': 'en'})
        login = await post('/auth/token', data={
            'client_id': HOME, 'grant_type': 'authorization_code', 'code': first['auth_code']})
        async with session.ws_connect('/api/websocket') as socket:
            await socket.receive_json()
            await socket.send_json({'type': 'auth', 'access_token': login['access_token']})
            await socket.receive_json()
            await socket.send_json({
                'id': 1, 'type': 'auth/long_lived_access_token', 'client_name': 'treebind', 'lifespan': 3650})
            token = (await socket.receive_json())['result']
    print(json.dumps({
        'apiVersion': 'v1', 'kind': 'Secret', 'metadata': {'name': 'home-assistant', 'namespace': 'demo'},
        'stringData': {'password': password, 'token': token}}))

asyncio.run(main())
EOF
```

`kubectl -n demo get secret home-assistant -o go-template='{{.data.password | base64decode}}'` prints the password, for the login in the browser.

**This token can do everything that an administrator can.** Home Assistant has no token that may only reload. It is in a Secret of the namespace, the agent
sends it to the Service of this page and nowhere else, and it crosses the network of the cluster in the clear. It ends after ten years, or when you delete it
in the profile. The call is `HookUnauthorized` from then on, until the Secret has a new one.

## The repository and the Treebind

An empty repository, made in the Git server's pod, and a Treebind that fills it with what Home Assistant has:

<!-- tested: make-the-repository -->
```sh
kubectl -n git-server exec deploy/git-server -- su git -c 'git init -q --bare /srv/git/home.git'
```

<!-- tested: apply-the-treebind -->
```sh
kubectl apply -f - <<'EOF'
apiVersion: treebind.example.org/v1alpha1
kind: Treebind
metadata: {name: home-assistant, namespace: demo}
spec:
  agent: {fsGroup: 65532}
  repository:
    url: ssh://git@git-server.git-server.svc.cluster.local/srv/git/home.git
    branch: main
    auth:
      sshKeySecretRef: {name: git-deploy-key, key: id_ed25519}
      knownHostsConfigMapRef: {name: git-known-hosts, key: known_hosts}
  target:
    claimName: home-assistant
    subPath: config
  sync:
    direction: bidirectional
    interval: 10s
    settleTime: 2s
  commit:
    authorName: home-assistant
    authorEmail: home-assistant@example.org
    messageTemplate: "home: {{.Count}} file(s) changed in Home Assistant"
  paths:
    include: [configuration.yaml, automations.yaml, scripts.yaml, scenes.yaml, "packages/**"]
  hooks:
    postPull:
      service: {name: home-assistant, port: 8123}
      path: /api/services/homeassistant/reload_all
      auth:
        bearerTokenSecretRef: {name: home-assistant, key: token}
      timeout: 30s
EOF
kubectl -n demo wait treebind/home-assistant --for=condition=Ready --timeout=5m
```

- **`include`** names the files that are committed, and nothing else is. Add what you have, such as `"themes/**"`, or `"blueprints/**"` when you have automations
  that are made from a blueprint. Never add `secrets.yaml` or `.storage/`.
- **`reload_all`** checks the whole configuration first, and then reads everything again that Home Assistant can read without a restart: automations,
  scripts, scenes, templates and more. A change that needs a restart, such as a new integration in `configuration.yaml`, waits for one.

The first commit has the files that Home Assistant made:

<!-- tested: see-the-files -->
```sh
kubectl -n git-server exec deploy/git-server -- su git -c '
  git -C /srv/git/home.git log --format="%h %an: %s" main
  git -C /srv/git/home.git ls-tree -r --name-only main'
```

<!-- output: the-first-files -->
```
d3de362 home-assistant: home: 4 file(s) changed in Home Assistant
automations.yaml
configuration.yaml
scenes.yaml
scripts.yaml
```

## Make an automation in the UI

Under *Settings*, *Automations & scenes*, make an automation `Lights at sunset` that turns on the light `light.porch` when the sun sets, and save it. Or let
this do the same, with the request that the UI makes:

<!-- tested: make-an-automation -->
```sh
{
  kubectl -n demo get secret home-assistant -o go-template='{{.data.token | base64decode}}{{"\n"}}'
  cat <<'EOF'
{
  "alias": "Lights at sunset",
  "triggers": [{"trigger": "sun", "event": "sunset"}],
  "actions": [{"action": "light.turn_on", "target": {"entity_id": "light.porch"}}]
}
EOF
} | kubectl -n demo exec -i deploy/home-assistant -- sh -c 'read -r token
  curl -sf -H "Authorization: Bearer $token" --data-binary @- http://localhost:8123/api/config/automation/config/1700000000001'
```

A few seconds later it is on the branch. Run this again if it is not there yet:

<!-- tested: see-the-automation -->
```sh
kubectl -n git-server exec deploy/git-server -- su git -c 'git -C /srv/git/home.git show --format="%h %an: %s" main'
```

<!-- output: the-automation -->
```
d3de362 home-assistant: home: 1 file(s) changed in Home Assistant
...
+- id: '1700000000001'
+  alias: Lights at sunset
...
```

## Push a change

<!-- tested: push-a-change -->
```sh
kubectl -n git-server exec -i deploy/git-server -- su git -c sh <<'EOF'
git clone -q /srv/git/home.git ~/home && cd ~/home
sed -i 's/Lights at sunset/Porch light at sunset/' automations.yaml
git commit -q -am "Say which light it is"
git push -q
EOF
```

Within the interval Home Assistant has the new name:

<!-- tested: ask-for-the-automation -->
```sh
kubectl -n demo get secret home-assistant -o go-template='{{.data.token | base64decode}}{{"\n"}}' |
  kubectl -n demo exec -i deploy/home-assistant -- sh -c 'read -r token
    curl -sf -H "Authorization: Bearer $token" http://localhost:8123/api/states/automation.lights_at_sunset' |
  grep -o '"friendly_name":"[^"]*"'
```

<!-- output: the-new-name -->
```
"friendly_name":"Porch light at sunset"
```

## Push a file that is broken

The last line of this one opens a list and does not close it:

<!-- tested: push-a-broken-file -->
```sh
kubectl -n git-server exec -i deploy/git-server -- su git -c sh <<'EOF'
cd ~/home
echo '- alias: [' >> automations.yaml
git commit -q -am "Add an automation"
git push -q
EOF
```

Home Assistant refuses the reload and keeps the automations that it has. The Treebind says so in `HookFailed`, and stays `Synced` and `Ready`:

<!-- tested: read-the-condition -->
```sh
kubectl -n demo wait treebind/home-assistant --for=condition=HookFailed --timeout=3m
```

What Home Assistant answered is in the log of the agent, with the file and the line where it gave up:

<!-- tested: read-the-answer -->
```sh
kubectl -n demo logs home-assistant-sync-0 | grep "a hook of the loop failed" | sed -n 's/.*\(automations\.yaml\).*\(line [0-9]*\).*/\1, \2/p' | tail -n 1
```

<!-- output: the-answer -->
```
automations.yaml, line 11
```

That is the end of the file, where the list is still open.

Mend it with the next push. The agent then calls at once, and `HookFailed` is `False` after the next poll of the operator:

<!-- tested: mend-the-file -->
```sh
kubectl -n git-server exec -i deploy/git-server -- su git -c sh <<'EOF'
cd ~/home
git revert --no-edit HEAD > /dev/null
git push -q
EOF
kubectl -n demo wait treebind/home-assistant --for=condition=HookFailed=false --timeout=3m
```

**A broken file stops a Home Assistant that starts.** One that runs keeps its old automations, but one that is started with the broken file, as after a drain
of its node, comes up in *recovery mode* and runs no automation. Mend the file with a push **and restart Home Assistant**: the reload goes well then and `HookFailed`
is `False`, but the automations run only after the restart. So check the files before they reach the branch, and alert on `HookFailed`
([the expression](../metrics-and-events.md#alerts)).

## A Home Assistant that you have already

- **Point the Treebind at an empty repository**, as here: the first sync commits the files of `include`. A repository that has files already does not work,
  because a volume in use holds more than the branch does, and the agent then says `DirectoryNotEmpty` ([the first checkout](../checkout.md)).
- **When `/config` is a clone of a repository already**, that `.git` stays as it is and the agent does not use it. Give the Treebind a new repository,
  and stop what pulled and pushed before.
- **Look for secrets first.** Every file of `include` is pushed, so look in all of them, also for the ids of webhooks. Put the values in `secrets.yaml` and name
  them with `!secret`, but in `configuration.yaml` and in packages only: the editor of the UI cannot open an `automations.yaml` that has a `!secret`.
- **`fsGroup` in the Deployment** lets the agent replace the files that are there. A volume that takes no `fsGroup`, such as NFS, needs the owner and the mode
  set by hand ([file ownership](../pod-security.md#what-the-volume-needs)). Home Assistant makes a new directory for itself alone: run
  `chmod g+w` on one that you want to change from Git, such as `packages/`, or let the first push make it.
- **With `/config` at the root of the claim**, leave `subPath` out of the Deployment and of the Treebind
  ([the Git directory](../git-directory.md) says what the agent then keeps beside your files).

## What to know before you use it

- **Whoever can push to the branch controls Home Assistant**, and can run commands in its pod: `configuration.yaml` can name a `shell_command`. A pull writes every
  file of the branch, also one that `include` does not name, such as code in `custom_components/`. Protect the branch as you protect the login.
- **`HookFailed` says that the YAML cannot be read, and not every mistake.** Home Assistant turns off an automation that is not valid, shows it as unavailable,
  and answers the reload with a success. It does the same with what is wrong in a package. Its log says so.
- **The UI writes the whole file** and drops the comments of `automations.yaml`, `scripts.yaml` and `scenes.yaml`. What you write by hand, with comments, is better in
  a package, which the UI does not change. Packages have to be turned on in `configuration.yaml`, which needs one restart:

  ```yaml
  homeassistant:
    packages: !include_dir_named packages
  ```

- **An editor that was open before a push** saves its automation as it had it, over the one that was pushed. The other automations of the file stay as
  they were pushed. The version from Git is still in the history of the branch.
- **A save in the UI and a push that meet** are a [conflict](../conflicts.md) when both change `automations.yaml`. The branch wins with the default
  `conflictPolicy`, `followRemote`, and the version of the UI is kept on the volume.
- **To start another one from the branch**, make the Treebind first, and Home Assistant when the Treebind is `Ready`. A Home Assistant that finds no
  configuration writes a first one, and the agent then says `DirectoryNotEmpty`.
- **With more than one node** of the cluster, the sync pod has to run where Home Assistant does, for a `ReadWriteOnce` claim. Add
  `placement: {appSelector: {matchLabels: {app: home-assistant}}}` to the `spec` of the Treebind ([storage](../storage-support.md)).

This is what version 2026.12.3 does.

## Clean up

<!-- tested: clean-up -->
```sh
kubectl -n demo delete treebind/home-assistant service/home-assistant deployment/home-assistant pvc/home-assistant secret/home-assistant
```
