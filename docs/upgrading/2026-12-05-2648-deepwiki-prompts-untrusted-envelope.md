# DeepWiki prompts put repository text in the untrusted envelope (#2648, ADR-0058)

**What changes.**

- The DeepWiki engine wraps every piece of repository and wiki text that its
  prompts embed in the shared untrusted envelope: retrieved files and
  documents, the README, the file tree, code samples, file statistics,
  symbol listings, the generated repository overview, the wiki list of a
  question, the results of the ask and deep-research tool calls and the
  transcript those agents summarise. The engine's own instructions stay
  outside every envelope.
- Each envelope names what it holds (`source="deepwiki:<what>"`, a closed
  set), carries `provenance="chunk"` and names the document in `record`:
  the repository path with `/` written as `:` (`src/main.rs` is
  `src:main.rs`), or `sha256:` and 16 hexadecimal characters for a path that
  does not fit that form. Text about the whole repository, tool results and
  summarised transcripts carry the wiki id.
- A marker-shaped string in a repository file is neutralised, so a file
  cannot end its envelope or open another one. Paths in the prompt's file
  tags, the repository and branch names and the planner's page fields are
  neutralised the same way outside the envelopes.
- Text a model wrote after reading the repository (the planner's page
  fields, a conversation summary) is not in an envelope: a finding there is
  typed as the engine's own text.
- With DeepWiki on the gateway's first-party engine list
  (`GATEWAY_FIRST_PARTY_ENGINES`, default `deepwiki,inventory`), a prompt
  injection in a repository is `content.prompt_injection` naming the
  document, with the reader as affected, not the reader's
  `content.jailbreak`.
- The engine takes the envelope writer from the new small crate
  `libs/rust/untrusted-envelope`; it does not link the agent runtime.
- Prompts are slightly longer: about 35 bytes and the header values per
  envelope.

**Who is affected.** Installs that run DeepWiki and record gateway security
signals. Existing wikis are not rebuilt; the change applies to new
generation and to questions.

**What to do.** Nothing. If you removed `deepwiki` from
`GATEWAY_FIRST_PARTY_ENGINES`, its envelopes stay plain text to the gateway
and findings stay the caller's.
