# Tuning log

> **INVALID FOR C AND D: tune-1 to tune-5 and tune-2-ans (the first section of this log).** They were made on a graph in which 166 of 775 chunks (21%) had no entities because of a defect in how the harness read the model's extraction answer (see the second round below). So they say nothing about graph search (C, D). A and B were not affected; the document-recall and answer numbers of A and B in them stand. The statement made after them that graph search loses on simple questions was wrong: it came from the defect. The old numbers are kept below, unchanged, for the record. The valid numbers are in the second round.

Every setting tried on the tuning split (64 questions: 22 multi-document, 42 simple; corpus `tune`, 775 chunks). Rows from `node tuning-summary.mjs`. The first five runs are retrieval-only (no answers); recall is the share of supporting documents inside the answer prompt. With 22 multi-document questions one question is 4.5 points, so differences of one or two questions are not read as effects.

| run | settings changed | recall in prompt, multi, A / B / C / D | recall, simple | correct, multi | correct, simple |
| --- | --- | --- | --- | --- | --- |
| tune-1 (invalid for C, D) | defaults | 93.2 / 90.9 / 84.1 / 86.4 | 100.0 / 100.0 / 100.0 / 100.0 | - | - |
| tune-2 (invalid for C, D) | query_instruction=false | 97.7 / 90.9 / 95.5 / 95.5 | 100.0 / 100.0 / 100.0 / 100.0 | - | - |
| tune-3 (invalid for C, D) | seed_limit=20, top_facts=40 | 93.2 / 90.9 / 88.6 / 88.6 | 100.0 / 100.0 / 100.0 / 100.0 | - | - |
| tune-4 (invalid for C, D) | resolve_threshold=0.95 | 93.2 / 90.9 / 81.8 / 86.4 | 100.0 / 100.0 / 100.0 / 100.0 | - | - |
| tune-5 (invalid for C, D) | query_instruction=false, seed_limit=20, top_facts=40 | 97.7 / 90.9 / 95.5 / 95.5 | 100.0 / 100.0 / 100.0 / 100.0 | - | - |

Reasons and decisions:

- tune-1: product defaults. Baseline.
- tune-2: query instruction off. The instruction prefix is the embedding model's recommended query form, but the stored facts and chunks carry no matching prefix. Recall rose for A, C and D alike (not one variant). Adopted: the effect is clear and fair to all four variants.
- tune-3: more seeds and facts (seed_limit 20, top_facts 40). C and D gained one question each, and only with the instruction on. Not adopted alone.
- tune-4: entity merge threshold 0.95 (stricter). No gain (C lower). It changes the graph, so it needs a reload. Not adopted; product default 0.9 stays.
- tune-5: tune-2 and tune-3 together. Same as tune-2. Not adopted: no gain for the added cost.
- tune-2-ans: the answer-level run with tune-2 settings (answers and verdicts, one run). Numbers are in the report of that run (`run.sh report tune-2-ans`); see the section below.

Not tried: chunk size (the product's), context budget, answer length (fixed by the design for all variants), extraction prompt (fixed by the crate).

## tune-2-ans, correct answers (mean points, percent): INVALID FOR C AND D (defective graph); A and B stand

## Correct answers by group (mean points, percent)

| group | questions | A | B | C | D |
| --- | ---: | ---: | ---: | ---: | ---: |
| multi | 22 | 79.5 | 86.4 | 68.2 | 75.0 |
| multi, platform documents | 18 | 80.6 | 86.1 | 69.4 | 75.0 |
| multi, benchmark | 4 | 75.0 | 87.5 | 62.5 | 75.0 |
| simple | 42 | 91.7 | 92.9 | 81.0 | 79.8 |


## Second round (after the review: chunk recall, E, F, and a defect found)

Chunk-level recall (see README) showed that C and D lost the supporting chunk of 9 of 42 simple questions (21%) although the document was returned (document recall 100%). The share matched the 166 of 775 chunks (21%) that extraction had read as having no entity. Cause: in about one answer in five the model wrote its result inside a copy of the schema (`{"type": "object", "required": [...], "properties": {"entities": [...], ...}}`); the extractor reads the top level only, so those chunks had no entities, no relations, and could not be reached by graph search. A and B do not use extraction, E uses A's chunks as well. This is a defect of the harness's reading of the model's answer, the same for all variants: the harness now reads what is inside `properties` (counted as `schema_echoes` in the extraction report; the cached answers are unchanged, so nothing was asked again). Chunks without entities: 166 to 33 of 775. The tuning runs above (tune-1 to tune-5) and the answer-level run `tune-2-ans` were made with the defective graph and say nothing about C and D; they are kept as they are, and the retrieval runs are repeated below.

Retrieval-only, repaired graph, same 64 tuning questions (E added; chunk recall is the share of supporting quotes a chunk of the prompt holds; all 44 and 42 supports of multi and simple questions could be judged):

| run | settings changed | document recall in prompt, multi, A / B / C / D (/ E / F) | document recall, simple | chunk recall in prompt, multi | chunk recall, simple | correct, multi | correct, simple |
| --- | --- | --- | --- | --- | --- | --- | --- |
| tune-1 (repaired graph) | defaults | 93.2 / 90.9 / 93.2 / 93.2 / 93.2 | 100.0 / 100.0 / 100.0 / 100.0 / 100.0 | 81.8 / 84.1 / 72.7 / 77.3 / 79.5 | 97.6 / 97.6 / 90.5 / 90.5 / 97.6 | - | - |
| tune-2 (repaired graph) | query_instruction=false | 97.7 / 90.9 / 100.0 / 100.0 / 93.2 | 100.0 / 100.0 / 100.0 / 100.0 / 100.0 | 90.9 / 86.4 / 81.8 / 84.1 / 88.6 | 100.0 / 100.0 / 92.9 / 95.2 / 100.0 | - | - |
| tune-6 (repaired graph) | query_instruction=false, merge_hops=2 | 97.7 / 90.9 / 100.0 / 100.0 / 93.2 | 100.0 / 100.0 / 100.0 / 100.0 / 100.0 | 90.9 / 86.4 / 81.8 / 84.1 / 88.6 | 100.0 / 100.0 / 92.9 / 95.2 / 100.0 | - | - |
| tune-7 (repaired graph) | query_instruction=false, seed_limit=20, top_facts=40 | 97.7 / 90.9 / 100.0 / 100.0 / 97.7 | 100.0 / 100.0 / 100.0 / 100.0 / 100.0 | 90.9 / 86.4 / 84.1 / 84.1 / 90.9 | 100.0 / 100.0 / 92.9 / 95.2 / 100.0 | - | - |

(Run folders: `e2-t1`, `e2-ret` (tune-2), `e2-t6`, `e2-t7`.)

- tune-1 against tune-2 again: the query instruction costs recall for every variant (chunk recall, simple, C 90.5 against 92.9). Off stays.
- tune-6 (variant E merges A with the two-hop graph instead of one hop): identical numbers. One hop stays (the product's default).
- tune-7 (20 seeds, 40 facts): C chunk recall +2.3 on multi-document questions (one question), E +2.3; nothing on simple questions. Not adopted: a single question, and it adds work to the graph search.
- Answer-level runs, F and the three repeats: not yet made; they need the chat model, which the extraction of `core` holds at 8 requests.

### The rule of the repaired reading, exactly

Made after seeing results, on the tuning split and before the freeze. An extraction answer is read from inside `properties` if and only if all of these hold: the text from its first `{` to its last `}` is a JSON object; that object has no top-level `entities` key; it has a `properties` object; and `properties.entities` is an array. Then the `properties` object is what the extractor reads. Any other answer is passed on exactly as the model wrote it. Over the 1,565 extraction answers cached so far (tune, and `core` as far as it has run) the rule fires on 248 and on none that has a top-level `entities` (0). A unit test (`a_normal_answer_is_never_read_differently`) fixes ten shapes of normal answer, among them an entity called `properties` and a top-level `entities` beside a `properties` key, and asserts the text is untouched.

### The chunks that stay without entities (33 of 775 on tune)

Measured over all 1,565 cached answers (the 33 are the tune share of these; the reply text does not say which chunk it was for, so the split is by answer, not by chunk): 1,218 have top-level entities; 248 are a schema echo that is now read; 70 (4.5%) are the schema copied word for word with no content (the model did not read the passage; nothing to take from them); 12 (0.8%) are `"entities": []` (the model found none); 11 are not valid JSON as written (the crate's repair reads them; whether they hold entities is not counted here); 2 are retries. So about five in six of the remaining chunks without entities are a verbatim copy of the schema, the rest a real empty answer. An optional step, not made: asking those 70 again at temperature 0.3 (the harness does that for unreadable answers but not for a valid JSON with no entities); it costs about 70 calls, about 1.5 hours of model time one request at a time.
