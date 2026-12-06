# Indexing: the proposal chunker sends document text in the untrusted envelope (#2348, ADR-0058)

**What changes.**

- The index proposal chunker sends each window of a document to the index
  chat model inside the shared untrusted envelope:
  `source="index:proposal_window"`, `provenance="chunk"` and the document in
  `record` (its key with `/` written as `:`, or `sha256:` and 16 hexadecimal
  characters for a key that does not fit that form, such as a URL). The
  chunker's instructions stay outside the envelope, and a marker-shaped
  string in the document is neutralised, so a document cannot end its
  envelope.
- A prompt injection in an indexed document is now
  `content.prompt_injection` naming the document, with the run's user
  affected, not that user's `content.jailbreak`.
- The windows are cut as before, but the model reads them inside the
  envelope, so its proposed chunks (titles, summaries, propositions) may
  differ slightly from a run before this release. Each request is about 80
  bytes longer.

**Who is affected.** Installs that index with the proposal chunker and
record gateway security signals.

**What to do.** Nothing. Documents already indexed keep their chunks until
they change.
