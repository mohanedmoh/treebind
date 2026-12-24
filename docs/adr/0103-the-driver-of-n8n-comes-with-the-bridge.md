# 0103. The driver of n8n comes with the bridge

- Status: accepted
- Date: 2026-12-24
- Issue: #70
- Builds on: [0100](0100-a-driver-is-a-command-that-the-bridge-runs-for-each-call.md), the driver
- Supersedes in part: [0102](0102-the-bridge-asks-only-for-what-it-cannot-know.md), that the driver and what an object is always have to be written

## Context

A driver is a command that whoever installs the bridge names. For n8n that would be a script that they download, put into a ConfigMap and mount, a list of
the fields of a workflow that they copy, and a version of that script which has to fit the version of the bridge.

## Decision

**The program has the driver of n8n in it, and the settings name the application:** `app: n8n` stands for the driver and for what an object is.
`install` puts the script beside the program. It is run by the Node.js of the image of n8n, as any other driver would be.

**A driver of one's own stays possible:** with `driver` and `object`, or with `driver` beside `app`, which then says only what an object is. The bridge does
not know one kind from the other after it has read its settings.

**An application is taken in when it has a recipe that is tested.** Its driver is in `integrations/<application>/`, with tests of its own.

## Consequences

- There is one version to choose, that of the bridge, and an update of the bridge brings the driver that was tested with it.
- When an application changes its API, a new release of the bridge is needed. Until then somebody can mount a changed script and name it as
  `driver` beside `app`.
- The program is some kilobytes larger for each application, also for who does not use it.

## Alternatives considered

- **A repository for the drivers.** They would have releases of their own, and a user two versions to keep in step.
- **An image for each application.** Each release of the application would need one of ours (ADR 0101).
