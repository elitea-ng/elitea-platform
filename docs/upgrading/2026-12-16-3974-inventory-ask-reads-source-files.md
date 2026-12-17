# Inventory: Ask reads the source files on demand (#3974)

**What changed.** The Inventory `investigate` tool (the Ask panel and agents)
now reads the source files while it answers, through three agent tools:
`read_file`, `search_code` and `get_entity_content`. The graph holds
descriptions of the code, so answers about how code behaves were limited to
those descriptions before. A GitHub source whose credential is a GitHub App
was the worst case: the source toolkits' own read tools did not reach its
files from Ask.

- elitea-main resolves each source of the Inventory toolkit for an
  `investigate` call, with the same checks and projection as
  `run_ingestion` (admitted toolkit, allowed type, egress allowlist, then
  decrypt), and passes them to the engine in memory for that call only. A
  source it refuses is passed with the reason and none of its settings.
  A client-sent `expanded_sources` parameter is dropped.
- The engine clones a source at its first read in the question (shallow,
  through the clone path a run uses: the same git-host allowlist, clone time
  limit and GitHub App installation token) and removes the clone when the
  answer ends, fails or is stopped. Nothing is stored or logged.
- Reads are limited to files inside the source's configured scope, to text
  files, and to files the caller may read. Per question: 40 reads, 256 KB per
  read (cut at a line, with where to read on), 4 MiB per file, 50 search
  matches, 20 minutes of reading in all.
- File contents reach the model inside the untrusted-content envelope. The
  `tool_calls` of the `investigate` JSON answer record a file tool's call by
  its first line only (file and lines, match count or refusal), never the file
  text.
- Only `investigate` reads sources: the engine ignores `expanded_sources` on
  every other tool, and elitea-main writes it for `investigate` alone.
- A source whose host the engine's git-host allowlist refuses is refused
  before any read, and its toolkit's own read tools are offered instead.
- One engine runs at most 4 of these clones at a time. A clone that outlasts
  a read's 10 minutes is cancelled, and the question does not start it
  again.
- Citations now carry `line_start` and `line_end` when the answer cites
  `path:start-end`, and every file the agent read is cited.
- A direct `get_entity_content` call (not through `investigate`) no longer
  says the content "may not be accessible locally". It returns the entity's
  location and says that the lines were not read.
- The source toolkits' read tools (`source_tools.json`) stay as a fallback,
  offered only for a source the engine cannot read itself.

No API contract change: the tool arguments and the `investigate` answer keep
their shape; `citations` entries may now also carry `line_start` and
`line_end`. The tool arguments travel through the platform API as before, so
`v2.yaml` does not change.

**Operators.** No configuration or migration. The engine needs the same
egress it already needs for ingestion (`ELITEA_INVENTORY_GIT_ALLOWLIST`), and
scratch space for one shallow clone per source per running question, under
the same scratch directory as ingestion. Redeploy elitea-main and the
Inventory engine together: an older elitea-main sends no sources, and the
engine then answers from the graph only, as before. elitea-main resolves
the credential of every source of the toolkit for each `investigate` call,
including a question that reads no file, as it does for each run; they cross
only the internal hop to the engine and are not logged.
