# elitea-main: each request reads the caller once, a wider outbound pool, 499 for abandoned reads, lighter compression (#4849, ADR-0075)

**What changed.** Four things, all inside elitea-main:

1. One request now reads the caller's user row, the project row and the project permissions once, and asks the router for the route once, however many gates need them. What is reused is exactly this: successful answers only (a failed read is never kept), of read-only requests only (a request that writes keeps nothing), inside that one request (nothing is shared with another request or another person), and for at most one second. Every permission answer is the same as before.
2. The guarded outbound HTTP (model providers, MCP servers, webhooks) keeps 32 idle connections per destination host instead of 2. The new setting is `ELITEA_EGRESS_IDLE_PER_HOST` (chart value `main.egressIdlePerHost`, default 32).
3. A read that the caller abandons (a closed tab, a page left) while the model catalogue or a configuration is read is answered `499` with no body and logged at debug level. A real failure stays `500` and is logged as an error. The status `499` is only for the access log and the status metrics: nobody is left to read it, and `v2.yaml` is unchanged.
4. JSON answers are compressed with gzip at level 1 (it was 5), and only from 1 KiB. Smaller answers are sent as they are. Event streams are not touched.

**Who is affected.** Operators who count server errors by status code: abandoned reads move from `500` to `499`. Dashboards and alerts on 5xx become quieter by that amount. Operators who run a cache or proxy that compresses by itself keep working: the compressed answers still carry `Vary: Accept-Encoding`. Connections to a destination host can now use up to 32 idle sockets each, so a destination that limits connections per client sees more of them, and a pod holds more open files.

**What to do.** Nothing. To change the pool, set `main.egressIdlePerHost` (a whole number from 1 to 4096); any other value stops elitea-main at start with a message that names the setting.
