# 0101. The bridge is a program beside the application, with one endpoint

- Status: accepted
- Date: 2026-12-24
- Issue: #70
- Builds on: [0097](0097-the-bridge-compares-an-application-and-a-directory-with-what-both-last-agreed-on.md), the bridge,
  [0099](0099-a-person-ends-a-conflict-by-taking-a-side-of-one-object.md), a person who takes a side, and
  [0100](0100-a-driver-is-a-command-that-the-bridge-runs-for-each-call.md), the driver

## Context

The bridge has to run where the driver of an application can run. The one of n8n needs a command of n8n's own image. The agent has to reach the
bridge after a pull (ADR 0094), and a person has to be able to end a conflict.

## Decision

**It is one static program, `treebind-bridge`, in a container of its own in the pod of the application.** That container has the image of the
application when the driver needs something of it. The program then gets there by an init container, whose command `install` copies it into a
volume that both mount.

**The settings are one file, and every field of it has to be there.** A field that is missing, or that is not known, ends the program at the start with
its name. A default would be a choice about somebody's data that they never saw: which side wins, and whether objects are removed.

**It has one port, with plain HTTP, as the agent calls it.**

| Request | Token | Answer |
| :-- | :-- | :-- |
| `POST /sync`, the call of the agent | Yes | `204` when the application has what is in Git. `409` with what it does not have, in at most 1,000 bytes, or with why the pass failed. `503` when the bridge stops |
| `POST /ask`, the commands `sync` and `take` | Yes | `200` with what the pass did |
| `GET /healthz` | No | `200`, and `503` when a pass takes longer than 10 minutes |
| `GET /metrics` | No | Counts, for Prometheus |

- The token is in a file that is read at each request, so that a Secret can be changed without a restart. Without one, or with an empty file, nobody is
  let through.
- What the agent says of the files that changed is not used. A pass looks at all of them, so a call that is wrong or comes twice does nothing else than one
  that is right.
- Metrics and answers without a token have no ID and no name of an object.

**The agent and a person ask in two ways,** since a pull stands still for the one and not for the other (ADR 0099).

**A person asks in the container of the bridge,** with `kubectl exec`. The commands use the same settings, port and token as the bridge that runs there.
They end with 1 when something is not in step, so that a script can wait for it. A file that the bridge has not seen before may still be
written, and then the command asks a second time by itself.

**The bridge stops when the pass that is under way has ended.** The pod has to give it the time for that.

**The log has a line when something changes, and none for a pass that found nothing.** It has the IDs of objects and the reasons, of
which each has at most 1,000 bytes, and never their content.

## Consequences

- Who may run a command in the pod may take a side. That person can also read the database of the application.
- One bridge works on a volume, so a Deployment needs the strategy `Recreate`. A second bridge ends and is started again until the first one has gone.
- A driver that hangs makes `/healthz` fail after 10 minutes, and the kubelet then starts the bridge again. An import that this cuts off is reported
  as a conflict.
- The names of the objects are seen by whoever may read the log.
- The endpoint has no TLS. The token can be read by whoever can read the traffic in the cluster, as the credential of ADR 0094 can.

## Alternatives considered

- **An image for each application, with the bridge in it.** Each release of the application would need one of ours.
- **An annotation or a resource with which a person takes a side.** The bridge would need the API of Kubernetes, and has no credential for it.
- **No token for the agent's call, since a pass does no harm.** A pass that the agent asks for may remove objects, and it takes the files for whole. Somebody
  else who asks while a pull writes them would break both.
- **Defaults for the settings.** See above.
