# LLM gateway: security alerts (#2650, ADR-0058)

**What changes.**

- New chart template `templates/llmGateway/prometheusrule.yaml`: a
  PrometheusRule `elitea-llm-gateway-security` with five alerts over the
  counters the gateway serves on its `/metrics`:
  `EliteaGuardrailBlockSpike` (more than 20 guardrail blocks in 10 minutes
  AND a rate over 3 times the 24 hours before), `EliteaGuardrailFailOpen`
  (a detector failed on a fail-open entry), `EliteaGuardrailVerdictsDropped`
  (verdict or request-log rows dropped unwritten),
  `EliteaGatewaySecuritySignalsDropped` (signals dropped from the gateway's
  queue or not published) and `EliteaSecuritySignalStreamNearlyFull` (a
  gateway signal stream over 80% of its byte limit for 5 minutes). All are
  `warning`, with a `runbook_url` into `deployment/security-signals-runbook`.
- It renders only where the Prometheus Operator API is served and something
  scrapes the gateway (its PodMonitor, on by default, `scrapeAnnotations` or
  `scrapedExternally`). The stream alert also needs the NATS exporter to be
  scraped: the bundled exporter with its PodMonitor
  (`nats.promExporter.podMonitor.enabled: true`; off by default, so by
  default the stream alert is NOT rendered) or, with
  `streamNearlyFull.exporterScrapedExternally: true`, your own scrape.
- The stream alert divides each stream's bytes by
  `natsBootstrap.securitySignals.maxBytes` and
  `natsBootstrap.securitySignalsVolume.maxBytes`, the limits the bootstrap
  Job creates the streams with; a stream with no limit has no arm.
- New values under `llmGateway.metrics.prometheusRule`: `enabled` (default
  `true`), `labels`, `runbookUrl`, `blockSpike.window` (`10m`),
  `blockSpike.above` (`20`), `blockSpike.baselineMultiple` (`3`; `0` uses the
  floor alone), `failOpen.window` (`10m`), `evidenceDropped.window` (`10m`),
  `streamNearlyFull.enabled` (`true`), `streamNearlyFull.fraction` (`0.8`),
  `streamNearlyFull.for` (`5m`) and
  `streamNearlyFull.exporterScrapedExternally` (`false`).
  `values.schema.json` types them.

**Who is affected.** Installs with the Prometheus Operator: a new
PrometheusRule appears on upgrade. No migration, no environment variable,
no API change.

**What to do.** Add the labels your Prometheus selects rules by to
`llmGateway.metrics.prometheusRule.labels` and route the alerts to your
on-call. To get the stream alert, set
`nats.promExporter.podMonitor.enabled: true` (or
`llmGateway.metrics.prometheusRule.streamNearlyFull.exporterScrapedExternally: true`
when your own scrape covers the NATS exporter). The thresholds are conservative defaults; tune them as the runbook
page says. To not ship the rule, set
`llmGateway.metrics.prometheusRule.enabled=false`.
