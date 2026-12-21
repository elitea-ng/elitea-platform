# A guardrail block fails the run with its own error code (#4232)

**What changes.**

- The runtime error codes (`RuntimeErrorCodeV1`) gain `MODEL_GUARDRAIL_BLOCKED`
  (value 38, additive). The worker sends it when the LLM gateway refuses a
  model request with the content guardrail's `guardrail_blocked`, at the input
  or the output stage. It is never retryable.
- Main stores and shows it as the public failure code `MODEL_GUARDRAIL_BLOCKED`
  (the response message's `error_code`, the `execution.failed` event, the run
  detail) with the sentence "A content guardrail blocked this request, so
  change the content and try again, or ask an administrator which control
  stopped it." The failure frame carries the `guardrail` blocked notice at
  once. The fault code is `runtime.model_guardrail_blocked`.
- Agent Evaluation reads the code from the run itself: a case stopped by a
  guardrail reads "stopped by a guardrail" and counts one blocked guardrail
  event, without waiting for the gateway's verdict rows (which land about a
  second after the refusal).
- Before this change the same block failed the run with
  `MODEL_REQUEST_REJECTED`. That code stays for every other rejection of the
  model service.

**Follow-up to the 4240 note.** The 4240 upgrade note and What's new entry say
a block that settles before the gateway's verdict is written still reads as a
rejected model request "until a follow-up lands". This is that follow-up: with
a worker that sends `MODEL_GUARDRAIL_BLOCKED`, the case reads as a guardrail
stop and counts one blocked event whether or not the verdict was written. With
an older worker, the 4240 behaviour (verdict needed) remains.

**Mixed-version rollout.** Either order is safe for this change; follow the
release order (workers before Main, see the #4120 note). The fallback depends on one behaviour of a Main from before this change: it has no
policy for code 38, so it answers the terminal frame with a `PROTOCOL_VIOLATION`
rejection ("The output frame is malformed.") and stores nothing. The worker
keys on that refusal and replaces the terminal once with
`MODEL_REQUEST_REJECTED` (a test in `runtimegrpc/output` pins the refusal). The
only in-repo consumers of the runtime error enum are the worker, Main's output
and control servers and the generated Go and Python stubs; all of them are
updated here.

- A worker from before this change keeps sending `MODEL_REQUEST_REJECTED`: the
  chat, the notices route and Agent Evaluation behave as before (the notices
  route still turns it into a guardrail notice when a verdict says so).
- A new worker with a Main from before this change: Main refuses the unknown
  code, and the worker sends the run's failure again once as
  `MODEL_REQUEST_REJECTED`, so the run still ends typed.

**Who is affected.** API clients and dashboards that count or branch on
`MODEL_REQUEST_REJECTED` to find guardrail blocks, and code that switches on
the runtime error enum (the Python and Go generated stubs gain the value).

**What to do.** Treat `MODEL_GUARDRAIL_BLOCKED` as a policy refusal, like
`MODEL_REQUEST_REJECTED`: do not retry it. Keep reading
`MODEL_REQUEST_REJECTED` for runs on workers not yet upgraded. There is no
configuration change and no migration.
