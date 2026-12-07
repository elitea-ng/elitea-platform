# Erasure and standing exceptions page (#2632, ADR-0058)

**What changes.** Nothing in the product. A new documentation page,
[Erasure and standing exceptions](../../apps/elitea-docs/src/content/docs/admin/enterprise-controls/erasure-and-standing-exceptions.mdx)
(Admin › Enterprise controls), lists what deleting a user account erases and
every store that can still name the person afterwards, with the retention
class or setting that ends each exception and its default: 92 days for the
LLM gateway request log and guardrail verdicts, 30 days for egress summaries,
400 days for security signals.

**What to do.** If you answer data subject requests, read the page and set
the retention classes it names (Data retention page) to the periods your
records schedule allows. Erase the person at your export sinks (SIEM, OTLP
collector, webhook receiver) under your own procedure: Elitea cannot reach
copies a sink already received.
