---
date: 2026-12-01
---
## Break-glass alerts, a quarterly drill and a source range in the chart

Break-glass is now loud where you already watch, and the runbook covers the day the identity provider is down.

- Three alert rules come with the chart where the Prometheus Operator is installed: `EliteaBreakGlassActive` fires while anyone holds a break-glass elevation, `EliteaBreakGlassReviewOverdue` fires when a review is past its time, and `EliteaBreakGlassMetricsUnreadable` fires when Main cannot read the figures those two need.
- The break-glass runbook has a quarterly drill: sign in with one sealed credential, check that the alerts, e-mails and webhook fire, send a test page, and issue the replacement.
- The runbook also says what to do first when Main does not start, that a database outage is out of scope, which level to issue for an identity provider repair, and how to connect the notice webhook to Slack, Teams or PagerDuty.
- The chart key `main.breakGlass.sealedSourceCidrs` limits the sealed sign-in page to a network range. The chart refuses a range without a trusted proxy list.

See the [break-glass runbook](/deployment/break-glass-runbook#quarterly-drill).
