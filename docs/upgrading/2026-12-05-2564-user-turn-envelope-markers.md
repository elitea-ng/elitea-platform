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
- The shared envelope writer now also escapes a marker with any ASCII
  whitespace after `<` or `/` inside tool results and other envelope
  content (before, only spaces). This widens what is escaped; it is not a
  grammar change, the gateway reads both forms the same way, and a prompt
  cache entry made by an earlier release for such content is not reused.
- The envelope grammar stays version 1. New conformance files sit next to
  the grammar vectors (`untrusted_neutralize_vectors.json`, locked by hash
  in `untrusted_conformance.lock.json`), and the worker and the gateway both
  run them.

**Who is affected.** Every install with agent chats. A developer who pastes
text that contains `<untrusted` tags will see the model read them as
`&lt;untrusted`. **Pipeline authors:** a pipeline's `input` and `messages`
hold what the person typed, byte for byte, so an HTTP Request or code node
gets the typed text; the person's text is neutralised only where a pipeline
builds a model prompt. See
[2026-12-05-2564-pipeline-input-byte-exact](2026-12-05-2564-pipeline-input-byte-exact.md).

**Replayed text.** Text saved before the upgrade (agent session events,
pipeline checkpoints) is neutralised when it is replayed to a model; see
the pipeline note for the one case that stays.

**What to do.** Nothing. No migration, no setting.
