# The worker neutralises envelope markers in what a person types (#2564, ADR-0058)

**What changes.**

- Before the worker sends a person's own text to the model, it writes the
  `<` of every `<untrusted` and `</untrusted` (any case, ASCII whitespace
  allowed after `<` and `/`, the attachment tag included) as `&lt;`. This covers the
  current message, the output-continuation prompt and the asker's own
  earlier messages in the history. Text without such a marker is sent byte
  for byte as before.
- So typed text can no longer look like an untrusted envelope to the LLM
  gateway. A prompt attack a person types inside a typed envelope is now
  `content.jailbreak` with that person as subject, not
  `content.prompt_injection` with the person as the victim.
- What Elitea stores and shows is unchanged: the conversation keeps the
  text as it was typed; only the model's copy is neutralised.
- The envelope grammar stays version 1. New conformance files sit next to
  the grammar vectors (`untrusted_neutralize_vectors.json`, locked by hash
  in `untrusted_conformance.lock.json`), and the worker and the gateway both
  run them.

**Who is affected.** Every install with agent chats. A developer who pastes
text that contains `<untrusted` tags will see the model read them as
`&lt;untrusted`. **Pipeline authors:** a pipeline's `input` and `messages`
hold the neutralised text, so a node that sends `input` outside a model (an
HTTP Request or a code node) also gets `&lt;untrusted` where the person typed
`<untrusted`; text without such a marker is unchanged.

**Limit.** Pipeline checkpoints and agent session events saved before the
upgrade replay their stored text as it was when a paused run resumes.
Chat history comes from the conversation and is neutralised.

**What to do.** Nothing. No migration, no setting.
