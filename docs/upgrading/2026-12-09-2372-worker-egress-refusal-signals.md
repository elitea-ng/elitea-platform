# Worker: in-process egress refusals raise security signals (#2372, ADR-0058 E3.4)

**What changes.** Each refusal the worker's own egress guard makes (a host
off the run's allowlist, a port it does not allow, a private, link-local or
metadata address, an IP literal, an answer with too many addresses) now
raises one `egress.host_refused` with the host, the port and the egress
proxy's reason as the label (`reason:host-not-allowed`,
`reason:address-not-public` and so on), never a URL path or query. The
worker and the proxy share one reason table
(`libs/proto/contracts/egress-refusal-reasons-v1.json`), so a query or SIEM
rule written for the proxy's signals matches the worker's too. A name that
does not resolve raises nothing. A refusal the proxy made for a cloud browser
session is reported by the proxy only.

**Who is affected.** Operators with the `EliteaEgressRefusalSpike` alert or
SIEM rules on `egress.host_refused`: they now count the worker's refusals as
well as the proxy's, so a run that keeps hitting a host outside its allowlist
can fire the alert where it did not before. No migration, no setting.

**What to do.** Roll out elitea-main before the workers. If the alert is
noisy after the upgrade, find the host in the signal and add it to the
worker egress allowlist or fix the toolkit that calls it; raise
`egressRefusalSpike.above` only if the refusals are expected.
