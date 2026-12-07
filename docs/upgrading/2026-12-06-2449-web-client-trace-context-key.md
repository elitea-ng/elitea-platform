# Web: client trace-context key and support references in errors (#2449, ADR-0058)

**What changes.**

- The web image's `/app/config.js` has a new key, `client_trace_context`,
  written from the container variable `VITE_CLIENT_TRACE_CONTEXT` (default
  `false`). With `"true"`, the web client sends a W3C `traceparent` with every
  API request. The Helm chart sets `web.env.VITE_CLIENT_TRACE_CONTEXT: "false"`
  and the compose files pass `VITE_CLIENT_TRACE_CONTEXT` through.
- Error messages on the web now show the server's support reference (the
  `X-Elitea-Support-Ref` response header, else `support_ref` in the error body)
  with a Copy action. No setting controls this.

**Who is affected.** Every deployment of the web client. Nothing changes unless
you turn the key on.

**What to do.**

- Nothing by default.
- To follow requests from the browser through elitea-main, set
  `web.env.VITE_CLIENT_TRACE_CONTEXT: "true"` (or the compose variable) and
  restart the web pods. Every browser request is then marked sampled, so a
  parent-based sampler records all of them: see "Trace context from the web
  client" in `apps/elitea-docs/src/content/docs/deployment/configuration.mdx`.
- Tell support staff that a person can now send a support reference; find the
  request in elitea-main's logs by it.
