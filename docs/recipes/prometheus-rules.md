# Recipe: Prometheus rules from Git

The alerting and recording rules of a [Prometheus](https://prometheus.io/) live in a repository. A push to the branch is in the running
Prometheus within the interval of the Treebind, with no restart: the agent pulls the files, and then asks Prometheus to read them again
with [the call after a pull](../reload-hook.md). A rule that does not parse leaves the old rules running, and the Treebind says so.

> **New in the release after `v0.1.0-beta.1`.** `spec.hooks` is not in `v0.1.0-beta.1` or any release before it. Until the next release is
> out, the one that the quickstart installs refuses the Treebind of this page.

This is for a Prometheus that reads its rules from files. If yours is run by the Prometheus Operator, keep `PrometheusRule` objects in Git
and let your GitOps tool apply them: the operator writes the files itself. [What else does this](#what-else-does-this) names other ways.

It starts where the [quickstart](../quickstart.md) has made its Git server: the operator installed, the server of its step 2 running, and
the namespace `demo` with the Secret `git-deploy-key` and the ConfigMap `git-known-hosts` of its step 4.

## The repository

One file with one rule, made in the Git server's pod:

<!-- tested: make-the-repository -->
```sh
kubectl -n git-server exec -i deploy/git-server -- su git -c sh <<'EOF'
git init -q --bare /srv/git/rules.git
git init -q ~/rules && cd ~/rules
git remote add origin /srv/git/rules.git
cat > targets.yaml <<'RULES'
groups:
- name: targets
  rules:
  - alert: TargetDown
    expr: up == 0
    for: 5m
RULES
git add targets.yaml
git commit -q -m "Alert when a target is down"
git push -q -u origin main
EOF
```

## Prometheus and the Treebind

<!-- tested: apply-the-manifest -->
```sh
kubectl apply -f - <<'EOF'
apiVersion: v1
kind: PersistentVolumeClaim
metadata: {name: prometheus-rules, namespace: demo}
spec:
  accessModes: [ReadWriteOnce]
  resources:
    requests: {storage: 100Mi}
---
apiVersion: treebind.example.org/v1alpha1
kind: Treebind
metadata: {name: prometheus-rules, namespace: demo}
spec:
  agent: {fsGroup: 65532}
  repository:
    url: ssh://git@git-server.git-server.svc.cluster.local/srv/git/rules.git
    branch: main
    auth:
      sshKeySecretRef: {name: git-deploy-key, key: id_ed25519}
      knownHostsConfigMapRef: {name: git-known-hosts, key: known_hosts}
  target:
    claimName: prometheus-rules
    subPath: rules
  sync:
    direction: pull
    interval: 10s
  hooks:
    postPull:
      service: {name: prometheus, port: 9090}
      path: /-/reload
      paths: ["*.yaml"]
---
apiVersion: v1
kind: ConfigMap
metadata: {name: prometheus-config, namespace: demo}
data:
  prometheus.yml: |
    rule_files: [/etc/prometheus/rules/*.yaml]
    scrape_configs:
    - job_name: prometheus
      static_configs: [{targets: ["localhost:9090"]}]
---
apiVersion: apps/v1
kind: Deployment
metadata: {name: prometheus, namespace: demo}
spec:
  replicas: 1
  strategy: {type: Recreate}
  selector:
    matchLabels: {app: prometheus}
  template:
    metadata:
      labels: {app: prometheus}
    spec:
      securityContext: {fsGroup: 65532, fsGroupChangePolicy: OnRootMismatch}
      containers:
      - name: prometheus
        image: prom/prometheus:v3.17.0@sha256:a6f2ddb4d32d78318cb4b13444db5bc15121785be19b74599ae1067a9a20761c
        args:
        - --config.file=/etc/prometheus/prometheus.yml
        - --storage.tsdb.path=/prometheus
        - --web.enable-lifecycle
        ports:
        - {name: http, containerPort: 9090}
        readinessProbe:
          httpGet: {path: /-/ready, port: http}
        volumeMounts:
        - {name: config, mountPath: /etc/prometheus/prometheus.yml, subPath: prometheus.yml}
        - {name: rules, mountPath: /etc/prometheus/rules, subPath: rules, readOnly: true}
        - {name: data, mountPath: /prometheus}
      volumes:
      - name: config
        configMap: {name: prometheus-config}
      - name: rules
        persistentVolumeClaim: {claimName: prometheus-rules}
      - name: data
        emptyDir: {}
---
apiVersion: v1
kind: Service
metadata: {name: prometheus, namespace: demo}
spec:
  selector: {app: prometheus}
  ports:
  - {name: http, port: 9090, targetPort: http}
---
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata: {name: prometheus, namespace: demo}
spec:
  podSelector:
    matchLabels: {app: prometheus}
  policyTypes: [Ingress]
  ingress:
  - from:
    - podSelector:
        matchLabels:
          app.kubernetes.io/name: treebind
          app.kubernetes.io/component: sync-agent
          app.kubernetes.io/instance: prometheus-rules
    ports:
    - {port: 9090, protocol: TCP}
EOF
```

- **`--web.enable-lifecycle`** lets Prometheus be reloaded over HTTP. It also turns on `/-/quit`, which stops it, and neither asks for a
  credential. **The NetworkPolicy** is there for that: only the sync pod reaches the port. A policy knows no paths, so whoever you add to it,
  such as Grafana, can stop Prometheus too. Your network plugin has to enforce policies.
- **`paths: ["*.yaml"]`** asks for a reload when a rule file changed, and not for a change of the README.
- **`direction: pull` and `readOnly: true`.** Git is where the rules are changed, and the deploy key needs read access only.
- **The data is in an `emptyDir`** to keep the page short. Give a Prometheus that you keep a claim for it.

The Treebind is ready once the first pull has passed. The agent calls after the first pull too, which is before Prometheus is up, so `HookFailed` can
be `True` with `HookUnreachable` at first. The agent calls again until it is answered, which the last command waits for:

<!-- tested: wait-until-ready -->
```sh
kubectl -n demo rollout status deployment/prometheus --timeout=5m
kubectl -n demo wait treebind/prometheus-rules --for=condition=Ready --timeout=5m
kubectl -n demo wait treebind/prometheus-rules --for=condition=HookFailed=false --timeout=5m
```

Ask Prometheus which rules it has:

<!-- tested: see-the-rules -->
```sh
kubectl -n demo exec deploy/prometheus -- wget -qO- http://localhost:9090/api/v1/rules | grep -o '"name":"[^"]*","query":"[^"]*"'
```

<!-- output: the-first-rule -->
```
"name":"TargetDown","query":"up == 0"
```

## Push a rule

<!-- tested: push-a-rule -->
```sh
kubectl -n git-server exec -i deploy/git-server -- su git -c sh <<'EOF'
cd ~/rules
cat >> targets.yaml <<'RULES'
  - alert: NoTargets
    expr: absent(up)
    for: 5m
RULES
git commit -q -am "Alert when there is no target"
git push -q
EOF
```

Within the interval the command above shows both, and Prometheus was not restarted:

<!-- output: both-rules -->
```
"name":"TargetDown","query":"up == 0"
"name":"NoTargets","query":"absent(up)"
```

## Push a rule that is broken

This one has an expression that ends too early:

<!-- tested: push-a-broken-rule -->
```sh
kubectl -n git-server exec -i deploy/git-server -- su git -c sh <<'EOF'
cd ~/rules
cat > scrapes.yaml <<'RULES'
groups:
- name: scrapes
  rules:
  - record: job:up:count
    expr: count by (job) (up
RULES
git add scrapes.yaml
git commit -q -m "Count the targets of each job"
git push -q
EOF
```

The file is on the volume, and Prometheus refuses it. The Treebind says so in `HookFailed`, and stays `Synced` and `Ready`:

<!-- tested: read-the-condition -->
```sh
kubectl -n demo wait treebind/prometheus-rules --for=condition=HookFailed --timeout=3m
kubectl -n demo get treebind prometheus-rules -o jsonpath='{range .status.conditions[?(@.type=="HookFailed")]}{.reason}: {.message}{"\n"}{end}'
```

<!-- output: the-condition -->
```
HookRefused: The application answered the call of spec.hooks.postPull with a status that is not 2xx: it could not read the files, or the path or the method is not the one that it takes. No redirect is followed. The files are on the volume all the same, and the sync agent makes the call again until it goes well, after 5 minutes at the most. The log of the sync pod says more
```

Prometheus keeps the rules that it had: the command that shows them prints the same two. Its log says which file is wrong, and where:

<!-- tested: read-the-log -->
```sh
kubectl -n demo logs deploy/prometheus | grep -o '/etc/prometheus/rules/[a-z]*.yaml: [0-9].*[^"]' | tail -n 1
```

<!-- output: the-line-of-prometheus -->
```
/etc/prometheus/rules/scrapes.yaml: 5:11: group \"scrapes\", rule 1, \"job:up:count\": could not parse expression: 1:19: parse error: unclosed left parenthesis
```

Mend it with the next push. The agent then calls at once, and does not wait for its next try:

<!-- tested: mend-the-rule -->
```sh
kubectl -n git-server exec -i deploy/git-server -- su git -c sh <<'EOF'
cd ~/rules
sed -i 's/(up$/(up)/' scrapes.yaml
git commit -q -am "Close the parenthesis"
git push -q
EOF
```

<!-- output: the-rules-after -->
```
"name":"job:up:count","query":"count by (job) (up)"
"name":"TargetDown","query":"up == 0"
"name":"NoTargets","query":"absent(up)"
```

`HookFailed` is `False` again after the next poll of the operator:

<!-- tested: wait-until-told -->
```sh
kubectl -n demo wait treebind/prometheus-rules --for=condition=HookFailed=false --timeout=3m
```

**A broken rule stops a Prometheus that starts.** One that runs keeps its old rules, but one that is started with the broken file, as after
a drain of its node, exits with an error until the file is mended. So check the rules before they reach the branch, with
`promtool check rules *.yaml` in the CI of the repository, and alert on `HookFailed`
([the expression](../metrics-and-events.md#alerts)).

## Who can reach it

A pod that the policy does not name gets no answer:

<!-- tested: ask-from-elsewhere -->
```sh
kubectl -n git-server exec deploy/git-server -- wget -T 5 -qO- http://prometheus.demo.svc.cluster.local:9090/-/healthy || echo "no answer"
```

<!-- output: no-answer -->
```
no answer
```

## For a Prometheus of your own

- **With more than one node**, a `ReadWriteOnce` claim is mounted on one of them, so the sync pod has to run where Prometheus does. Add
  `placement: {appSelector: {matchLabels: {app: prometheus}}}` to the `spec` of the Treebind ([storage](../storage-support.md)).
- **Two replicas need two Treebinds.** The Service of the call reaches one pod. Prometheus replicas have a volume each, so give each its own
  claim, Treebind and Service, and let each sync pod through the policy: its label `app.kubernetes.io/instance` is the name of its Treebind.
- **`prometheus.yml` can come from the repository too.** The reload reads it again as well. Put it beside the rules, point `--config.file`
  at it there, and add `"prometheus.yml"` to `paths`: the pattern `*.yaml` does not match it, so a change of it alone would not be read. Keep
  credentials out of it: name files that a Secret mounts (`password_file`, `credentials_file`).
- **With basic authentication** in the web configuration of Prometheus, name a Secret with `username` and `password` in
  `spec.hooks.postPull.auth.basicSecretRef`. Prometheus then asks for the credential on every path, `/-/ready` too, so make the readiness probe
  a `tcpSocket`, or the pod is never ready and the Service has nobody to call. The call is plain HTTP, so it does not reach a Prometheus
  that serves HTTPS only.

**Alertmanager** works the same way: `path: /-/reload` on its port 9093, with no flag to turn it on. A configuration that it cannot read is
answered with a 500, which is `HookFailed`, and it keeps the one that it had. This was tried with version 0.35.1 and a request by hand, and not with a
Treebind.

## What else does this

If you need only what this page shows, files from Git into one pod and a reload, there are other good ways. [git-sync](https://github.com/kubernetes/git-sync)
runs as a sidecar and can call a URL after each change. A GitOps tool such as Flux or Argo CD can put the rules in a ConfigMap, with a sidecar
that asks for the reload. Treebind adds the conditions, events and metrics of the sync and of the call, one way to set it up for every
application, and the other direction for the ones whose users edit files in the application.

## Clean up

<!-- tested: clean-up -->
```sh
kubectl -n demo delete networkpolicy/prometheus service/prometheus deployment/prometheus configmap/prometheus-config treebind/prometheus-rules pvc/prometheus-rules
```
