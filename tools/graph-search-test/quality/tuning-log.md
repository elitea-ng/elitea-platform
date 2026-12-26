# Tuning log

Every setting tried on the tuning split (64 questions: 22 multi-document, 42 simple; corpus `tune`, 775 chunks). Rows from `node tuning-summary.mjs`. The first five runs are retrieval-only (no answers); recall is the share of supporting documents inside the answer prompt. With 22 multi-document questions one question is 4.5 points, so differences of one or two questions are not read as effects.

| run | settings changed | recall in prompt, multi, A / B / C / D | recall, simple | correct, multi | correct, simple |
| --- | --- | --- | --- | --- | --- |
| tune-1 | defaults | 93.2 / 90.9 / 84.1 / 86.4 | 100.0 / 100.0 / 100.0 / 100.0 | - | - |
| tune-2 | query_instruction=false | 97.7 / 90.9 / 95.5 / 95.5 | 100.0 / 100.0 / 100.0 / 100.0 | - | - |
| tune-3 | seed_limit=20, top_facts=40 | 93.2 / 90.9 / 88.6 / 88.6 | 100.0 / 100.0 / 100.0 / 100.0 | - | - |
| tune-4 | resolve_threshold=0.95 | 93.2 / 90.9 / 81.8 / 86.4 | 100.0 / 100.0 / 100.0 / 100.0 | - | - |
| tune-5 | query_instruction=false, seed_limit=20, top_facts=40 | 97.7 / 90.9 / 95.5 / 95.5 | 100.0 / 100.0 / 100.0 / 100.0 | - | - |

Reasons and decisions:

- tune-1: product defaults. Baseline.
- tune-2: query instruction off. The instruction prefix is the embedding model's recommended query form, but the stored facts and chunks carry no matching prefix. Recall rose for A, C and D alike (not one variant). Adopted: the effect is clear and fair to all four variants.
- tune-3: more seeds and facts (seed_limit 20, top_facts 40). C and D gained one question each, and only with the instruction on. Not adopted alone.
- tune-4: entity merge threshold 0.95 (stricter). No gain (C lower). It changes the graph, so it needs a reload. Not adopted; product default 0.9 stays.
- tune-5: tune-2 and tune-3 together. Same as tune-2. Not adopted: no gain for the added cost.
- tune-2-ans: the answer-level run with tune-2 settings (answers and verdicts, one run). Numbers are in the report of that run (`run.sh report tune-2-ans`); see the section below.

Not tried: chunk size (the product's), context budget, answer length (fixed by the design for all variants), extraction prompt (fixed by the crate).

## tune-2-ans, correct answers (mean points, percent)

## Correct answers by group (mean points, percent)

| group | questions | A | B | C | D |
| --- | ---: | ---: | ---: | ---: | ---: |
| multi | 22 | 79.5 | 86.4 | 68.2 | 75.0 |
| multi, platform documents | 18 | 80.6 | 86.1 | 69.4 | 75.0 |
| multi, benchmark | 4 | 75.0 | 87.5 | 62.5 | 75.0 |
| simple | 42 | 91.7 | 92.9 | 81.0 | 79.8 |

