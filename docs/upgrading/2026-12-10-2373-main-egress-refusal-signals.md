# Security signals for elitea-main's own outbound refusals (#2373)

**What changes.** When security signals are on, every refusal of an
outbound call that elitea-main makes itself raises one `egress.host_refused`
signal (disposition `blocked`, severity medium). This covers webhook
receivers, MCP servers and their sign-in endpoints, credential connection
checks, the audit export webhook, Code workspace Git hosts, browser push
services, identity providers, and pipeline HTTP and database actions. The
signal has the egress proxy's `reason:` label, a new `surface:` label naming
the part of elitea-main that made the call, and the host and port the caller
named. It never holds the URL's path, query or credentials, or the addresses
a name resolved to. A refusal made for a project's request lands in that
project's partition; any other refusal lands in the platform partition.
Refusals are coalesced like other signals (60 seconds per dedup key).

**Who is affected.** Nobody has to act. There is no migration, no new
setting and no API change. The refusals and their error texts are
unchanged, and a signal buffer that is full or slow never delays them.

**What to check.** If your SIEM rules count `egress.host_refused`, they now
also see refusals from elitea-main (`src_endpoint.svc_name` `elitea-main`)
next to those of the worker, the gateway and the egress proxy. Filter on the
`surface:` label to tell them apart.
