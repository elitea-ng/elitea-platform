# Inventory Ask and DeepWiki chat: answers stream to the browser (#3975)

**What changed.** A provider tool that writes an answer (Inventory's
`investigate`, DeepWiki's `ask`) now sends it to the browser of the user who
asked as it is written, through the project live event stream
(`GET /api/v2/events/prompt_lib/{project_id}`). One path serves every
provider, with no change per provider:

- The engines send each fragment of the model's text, and once the answer is
  complete one `usage` event with `tokens_in`, `tokens_out` and `duration_ms`
  (`elitea.engine.v1.InvokeEvent.usage`, a new field).
- elitea-main's invoke through the provider facade asks the
  sub-application host for the answer as it is written
  (`elitea.subapp.v1.InvokeRequest.stream_tokens`, new). The host keeps that
  gRPC stream (mutual TLS, the hop the invoke already takes) open after the
  acceptance and sends `token`, `usage` and a terminal event. The invocation's
  poll is unchanged: every fragment is still in its `custom_events` as an
  `llm_chunk` event, and nothing is drained by the stream.
- The elitea-main replica that accepted the invoke publishes the fragments,
  coalesced every 50 ms, on a new NATS subject family in its own account,
  `elitea.events.project.<id>.provider_tokens`, as `provider_token`
  (`invocation_id`, `seq`, `text`) and one `provider_token_end` (`status`,
  `complete`, and the token counts). The project event stream relays each
  frame only to the user who invoked the tool and strips the audience.
- The web app follows the stream while a question runs and falls back to the
  1-second poll when the stream is unavailable. The terminal document replaces
  the streamed text, and only the final answer is saved.

A replica holds at most 256 token streams at once (a stream ends after 30
minutes at most); past that an invoke asks for no stream and the browser polls,
as before.

**Who is affected.** Operators of the Helm chart: elitea-main's NATS user needs
the new subject. API clients: none; the invoke, poll and cancel routes, their
bodies and `v2.yaml` are unchanged. Clients of the project event stream may
now receive `provider_token` and `provider_token_end` frames for their own
invocations; a client that ignores unknown event types is unaffected.

**What to do.**
- Helm: upgrade the chart. It adds `elitea.events.project.*.provider_tokens` to
  elitea-main's NATS publish and subscribe allow lists. A custom NATS
  configuration with per-user permissions must add the same subject to
  elitea-main's publish and subscribe allow lists, or the browser falls back
  to polling (the answer still arrives).
- Compose and other deployments without NATS subject permissions: nothing.
- A deployment without the live-update plane (`ELITEA_EVENTS_NATS_URL` unset)
  keeps polling; nothing to do.
- Order of rollout: any. An older sub-application host ignores
  `stream_tokens` (the browser polls); an older engine sends no usage event.
