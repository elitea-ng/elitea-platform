# Chart: labels on the NATS command-bus PrometheusRule (#2456, ADR-0058)

**What changes.** A new key, `nats.alerts.labels` (default `{}`), adds labels
to the PrometheusRule `elitea-nats-command-bus`
(`EliteaRuntimeCommandDeadLettered`, `EliteaRuntimeCommandStreamNearlyFull`),
like the `labels` key of every other rule of the chart. A label with a chart
label's key replaces it. The reference monitoring values file
(`deploy/helm/examples/monitoring-values.yaml`, new) sets it with the other
selector labels.

**Who is affected.** A Prometheus whose rule selector needs a label
(kube-prometheus-stack defaults to `release: <its release>`): until now this
rule could not carry it and was never loaded there.

**What to do.** Set `nats.alerts.labels` to the label your rule selector
needs. With the default `{}` the rendered rule is unchanged.
