# elitea-graph-extract

Graph extraction without I/O (ADR-0055 Amendment 2, test phase Q0). No network, no files, no async
runtime: the model, the wait between attempts and the embedder are closures of the caller, so every
part is tested with recorded answers.

| Module | What it does |
| --- | --- |
| `json` | `parse_model_json`: the first fenced block or the whole answer, parsed as it is, else repaired (cut-off answers, single quotes, Python literals, prose around the JSON). Moved from the Inventory engine, with its tests |
| `ask` | `ask_json`: ask until the answer parses, with a number of attempts. The caller's `Model { ask, classify, pause }` closures send the prompt, sort a failure (`Ended`, `Transient`, `Persistent`) and wait between attempts |
| `chunk` | `extract`: one model call for one chunk of prose or a ticket, read into entities `{name, type, description}`, relations `{source, target, type, description, weight}` and claims `{text, subject}`, each with its chunk and document (`Origin`) |
| `normalise` | Name keys, entity types (a small default list plus the index's own) and relation types, shared by extraction and resolution |
| `prompts` | The versioned prompt assets and `build` |
| `resolve` | Basic entity resolution (below) |

## Prompt versioning rule

The prompt is `assets/prompts-v1/extract.txt` and its answer schema is
`assets/prompts-v1/answer.schema.json`. `prompts::PROMPT_VERSION` is part of every cache key of the
caller: a chunk's extraction is cached by the chunk's content hash and this version. Bumping the
version therefore re-extracts every index, so it changes only on purpose. It changes with:

- any change to either asset (`tests/prompts.rs` fails until `ASSETS_SHA256` is set to the new
  digest, and the failure message says so);
- any change to how the prompt is put together (`prompts::build`) or how an answer is read
  (`chunk::read_answer`). No test sees these: the reviewer checks them.

The prompts are generic (prose, pages, tickets). The Inventory engine keeps its own prompts, for code
repositories, in `inventory-core`; they are not shared.

## Resolution

`resolve::resolve` (or `Draft::new`, `Draft::texts`, `Draft::finish` for a caller that embeds
asynchronously) merges the entities of many extractions:

1. By normalised name and type: `ACME Corp.` and `acme corp` are one entity.
2. By embedding of `name (type)`: cosine at or above `Options::threshold` (default 0.9, to be tuned).
   Different types never merge. Names that differ in a word with a digit (`Release 3.1` and
   `Release 3.2`) never merge. A group merges only when every pair in it is close, so a chain of near
   names does not pull far ones together.

A merged entity keeps the union of its parts: every spelling (the most used is the name), every
description and every `Origin`. Relations and claims are carried to the merged entities and keep their
origins; a relation's weight is the sum, over the chunks that state it, of the strongest weight each
gave. The result is sorted and the same input gives the same output in any order. The comparison is
quadratic in the number of entities of one type.

Visibility of entities by the access control of their documents is not done here.
