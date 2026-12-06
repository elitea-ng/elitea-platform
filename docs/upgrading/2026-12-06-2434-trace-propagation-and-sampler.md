# Trace propagation from signed-in callers and a configurable sampler (#2434, ADR-0058)

**What changes.**

- The Go services read `OTEL_TRACES_SAMPLER` and `OTEL_TRACES_SAMPLER_ARG`.
  The default is unchanged (`parentbased_always_on`). An unknown sampler
  name, or a ratio that is not a number from 0 to 1, now stops the service
  at start with a message that names the variable. Before this change the
  SDK ignored such a value without saying so.
- The process-wide propagator is the W3C trace context (`traceparent`,
  `tracestate`) without baggage.
- elitea-main reads a client's `traceparent`. For a signed-in caller, the
  request's work continues the caller's trace. For an anonymous caller, or a
  credential that is refused, the request starts a new trace that links to
  the caller's span but never takes it as parent. `tracestate` from a client
  is never carried on. Server spans now have the kind `server`. A signed-in
  caller's sampled flag is followed down the whole run (the start route, the
  trace context the command outbox carries, and the worker), so the ratio
  bounds only the traces that start at the platform. This replaces the earlier
  rule that no public caller's trace is ever continued, signed in or not.

**Who is affected.** Installs that set either sampler variable, and anyone
reading traces in a backend: a signed-in client that sends `traceparent` now
sees elitea-main's spans in its own trace.

**What to do.** Check any `OTEL_TRACES_SAMPLER` or `OTEL_TRACES_SAMPLER_ARG`
you set: a value the service used to ignore now stops it. For production,
set `OTEL_TRACES_SAMPLER=parentbased_traceidratio` and
`OTEL_TRACES_SAMPLER_ARG=0.1` on each component. There are no new Helm
keys; use the component's `env` block. See *Trace sampling and the caller's
trace* in the configuration guide.
