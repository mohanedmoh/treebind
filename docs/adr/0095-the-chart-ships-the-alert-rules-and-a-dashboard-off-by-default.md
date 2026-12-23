# 0095. The chart ships the alert rules and a dashboard, off by default

- Status: accepted
- Date: 2026-12-22
- Issue: #486
- Supersedes in part: [0038](0038-the-operator-records-an-event-and-a-metric-where-it-writes-a-condition-of-the-sync.md), which
  left a rule in the chart out

## Context

ADR 0038 kept alert rules out of the chart, because how long a sync may wait before a person is called is for each site to say.
The documentation has the expressions and a `PrometheusRule` to copy.

A copy stays as it is when a release adds a metric or a reason, and nothing tells the site that it is out of date. That has
happened once: the alert for a sync that is late reads the interval that the agent really pulls at since
[0091](0091-the-operator-gives-the-agents-of-a-git-host-a-floor-under-their-pull-interval.md), and a copy from before it can fire for
a Treebind that the budget of its Git host slows down. There was also no dashboard, so each site had to find out for
itself which metrics matter.

## Decision

**The chart ships the three alerts of the documentation as a `PrometheusRule`, and a Grafana dashboard in a ConfigMap. Both are off
by default**, and an install that does not switch them on is unchanged.

**What ADR 0038 left to the site stays with the site, as a value.** `prometheus.rules.for` has a waiting time for each alert, and
`prometheus.rules.alertLabels` sets the labels that Alertmanager routes by, the severity among them. The expressions are not values:
a site that wants others copies the rule from the page, as before.

**The rules are written once in the chart and once on the page, and a test holds the two together.** It needs no Helm, so it also
runs for a change of the page alone. Other tests hold every query of the rules and of the dashboard to the metrics, labels and values that
the operator registers, and want a panel for every metric and every condition, so a release that adds one cannot forget it.

**The dashboard is found by its label**, `grafana_dashboard: "1"`, which the sidecar of the Grafana chart looks for. The label and
the annotations are values, because each site can configure its sidecar to look for others.

## Consequences

- The project now answers for the alerts. A change of an expression reaches every site that switched the rules on, with the next
  upgrade of the chart, and belongs in the release notes.
- The `PrometheusRule` needs the CRDs of the Prometheus Operator, as the ServiceMonitor does. The install fails without them.
- A new metric or condition needs a panel in the same pull request.

## Not here

- **More alerts.** The page has expressions for a refused push, an agent that cannot be read, a volume and a Git host. They are
  causes of the three alerts, and would call a person twice for one fault.
- **Metrics of the sync agent**, which ADR 0038 left out for reasons that still hold.
