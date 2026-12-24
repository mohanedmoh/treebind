---
title: Treebind
hide:
  - navigation
  - toc
---

<section class="tb-hero">
<div class="tb-hero__copy">
<h1>Keep a Git repository and a Kubernetes volume in sync, in both directions.</h1>
<p class="tb-hero__lede">Describe what to sync in one small file. Treebind pulls changes from Git into your app's folder, saves what your app writes as commits, and pushes them back to Git.</p>
<p class="tb-hero__actions"><a class="md-button md-button--primary" href="quickstart/">Try it in ten minutes</a> <a class="md-button" href="when-to-use/">Is it right for me?</a></p>
<p class="tb-hero__status">Treebind is in beta, and the API will change once more. Keep your own backups, and read the <a href="https://github.com/treebind/treebind#status-and-limitations">known limits</a> before you use it with anything that matters.</p>
</div>
<div class="tb-hero__figure">
<svg class="tb-flow" viewBox="0 0 600 300" role="img" aria-labelledby="tb-flow-title tb-flow-desc">
<title id="tb-flow-title">How Treebind moves changes</title>
<desc id="tb-flow-desc">A file that your app writes to the volume becomes a commit and is pushed to the Git repository. A commit pushed to the Git repository is pulled and written to the volume.</desc>
<g class="tb-flow__git" transform="translate(56 78)">
<path class="tb-flow__main" d="M40 14 V130" />
<path class="tb-flow__branch" d="M40 54 L84 80 V98 L70 130 H40" />
<circle class="tb-flow__commit" cx="40" cy="14" r="13" />
<circle class="tb-flow__commit" cx="40" cy="54" r="13" />
<circle class="tb-flow__commit" cx="40" cy="130" r="13" />
<circle class="tb-flow__side" cx="84" cy="80" r="13" />
</g>
<text class="tb-flow__name" x="96" y="262" text-anchor="middle">Git</text>
<g class="tb-flow__volume">
<path class="tb-flow__body" d="M450 120 V196 A60 12 0 0 0 570 196 V120 A60 12 0 0 1 450 120 Z" />
<ellipse class="tb-flow__top" cx="510" cy="120" rx="60" ry="12" />
</g>
<text class="tb-flow__name" x="510" y="262" text-anchor="middle">Your app's files</text>
<g class="tb-flow__lane tb-flow__lane--push">
<path class="tb-flow__line" pathLength="1" d="M436 126 H176" />
<path class="tb-flow__head" d="M172 126 L188 117 V135 Z" />
<text class="tb-flow__label" x="306" y="110" text-anchor="middle">Changes go to Git</text>
</g>
<g class="tb-flow__lane tb-flow__lane--pull">
<path class="tb-flow__line" pathLength="1" d="M176 190 H434" />
<path class="tb-flow__head" d="M438 190 L422 181 V199 Z" />
<text class="tb-flow__label" x="306" y="218" text-anchor="middle">Changes come back</text>
</g>
</svg>
<p class="tb-hero__caption">A file your app writes becomes a commit in Git. A commit pushed to Git becomes a file in your app.</p>
</div>
</section>

<div class="tb-entries" markdown>

<div markdown>

### [Is it right for me?](when-to-use.md)

Find out which folders belong in Git, and which do not.

</div>

<div markdown>

### [Try it on your computer](quickstart.md)

Set up a small test cluster with a Git server, and watch changes travel both ways. It takes about ten minutes.

</div>

<div markdown>

### [When both sides change a file](conflicts.md)

What happens when Git and your app change the same file, and how you choose who wins.

</div>

</div>

## How it works

| When... | Treebind... |
| :-- | :-- |
| your app writes a file | waits until the file stops changing (5 seconds by default), saves it as a commit, and pushes it to Git |
| someone pushes to the branch | checks every 30 seconds by default, and writes the change into your app's folder. It never overwrites an edit that is not saved yet |
| Git and your app both changed the same file | follows the rule you chose in `conflictPolicy`. Either Git wins and your version is kept aside (`followRemote`), or your app wins and Git's version stays in the history (`followLocal`) |
| it cannot decide safely | stops, says why in `kubectl describe`, and waits for you |

## One small file

You describe what to sync in one short YAML file. This one keeps a folder on a volume and the `main` branch of a repository the same:

```yaml
apiVersion: treebind.example.org/v1alpha1
kind: Treebind
metadata: {name: dashboards, namespace: monitoring}
spec:
  repository:
    url: ssh://git@github.com/acme/dashboards.git   # change: the ssh address of your repository
    branch: main                                    # change: the branch to follow
    auth:
      sshKeySecretRef: {name: deploy-key, key: id_ed25519}                    # change: your Secret with the deploy key
      knownHostsConfigMapRef: {name: git-known-hosts, key: known_hosts}       # change: your ConfigMap with the host's keys
  target:
    claimName: app-data        # change: an existing PersistentVolumeClaim
    subPath: dashboards        # change: the directory of the claim that is synced
  sync:
    direction: bidirectional
    conflictPolicy: followLocal
```

The [API reference](api-reference.md) lists every setting, with its type, its default and what it accepts.

## Read next

| I want to... | Pages |
| :-- | :-- |
| Get started | [Quickstart](quickstart.md) · [Give Treebind access to Git](credentials.md) · [Reach Git from your cluster](restricted-networks.md) · [Examples](examples/dashboards-edited-in-the-application.md) · Recipes: [Prometheus rules](recipes/prometheus-rules.md), [Node-RED flows](recipes/node-red.md), [n8n workflows](recipes/n8n.md), [Home Assistant automations](recipes/home-assistant.md), [the files of two clusters](recipes/two-clusters.md) |
| Set it up | [API reference](api-reference.md) · [API versions and deprecation](api-versioning.md) |
| Understand what it does | [Pulling changes from Git](pull.md) · [Pull at once with a webhook](webhook.md) · [Tell your app to reload after a pull](reload-hook.md) · [Turning your app's edits into commits](local-changes.md) · [When both sides change a file](conflicts.md) · [Run the sync inside your app's pods](sidecar.md) |
| Fix a problem | [Fix a sync that stopped](recovering-from-a-conflict-or-a-rejected-push.md) · [Read the sync status](agent-status.md) · [Pause the sync of a volume](suspend.md) · [When a node is drained or lost](node-loss-and-drain.md) |
| Run it for real | [Run more than one operator](operator-replicas.md) · [What the operator may do](rbac.md) · [Pod Security and file ownership](pod-security.md) · [Metrics and events](metrics-and-events.md) · [Delete a Treebind](deleting-a-treebind.md) |
| Know why it is built this way | [Design decisions](adr/index.md) · [Threat model](threat-model.md) |
