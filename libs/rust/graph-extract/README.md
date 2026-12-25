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
