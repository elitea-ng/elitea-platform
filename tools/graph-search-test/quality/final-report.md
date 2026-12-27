# Graph search test: quality run

Run: frozen-s1. Split: final. Settings: sha256 7b558d1b039fed30e13dc0151581c4a0e21b8ed70abb115c2163acfa9f60461c (frozen). Code revision: c322b482e77635bb2c9d7152bcc949d2b9aff263.
359 questions, 2154 rows (6 variants each, 3 repeats merged into one cell per question and variant). Questions left out for a missing supporting document: 0.

A correct answer is 1 point, a partly correct one 0.5, a wrong one 0. Means are in percent. The strict reading, in which only a correct answer counts, is below each table where it differs in outcome.

## Pass marks

The pass marks are those of ADR-0055 Amendment 2 and cover the variants A to D. E and F are extra information.

| mark | measured | result |
| --- | --- | --- |
| Multi-document questions: C or D at least 10 points above the better of A and B, interval above zero | better of A and B is A (79.1); C -2.7 [-7.9, +2.4]; D -2.3 [-7.5, +2.8] (185 questions) | not met |
| Simple questions: at most 2 points worse than A | C -5.3 [-9.7, -1.1]; D -6.2 [-10.4, -2.2] (174 questions) | C not met, D not met |
| Search time, p95, 8 clients, 1 million relations | not measured by this run: the workflow graph-search-latency.yml measures it on a synthetic graph. Search times of this run, on a small real index, are below. | see that workflow |
| Visibility | not measured by this run: the integration tests of the layout check it. | see those tests |
| Cost of extraction per 1,000 chunks | 1056.3 calls, 1361733 prompt tokens, 2536249 tokens written, 16.4 hours of model time one request at a time | reported, for the owner to judge |

Strict reading (only correct counts): multi, C -7.0 [-14.6, +0.2], D -6.1 [-13.3, +0.9] against the better of A and B (A); simple, C -5.9 [-11.7, -0.4], D -7.7 [-13.0, -2.3] against A. Multi-document mark not met; simple mark C not met, D not met.

## Correct answers by group (mean points, percent)

| group | questions | A | B | C | D | E | F |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| multi | 185 | 79.1 | 78.5 | 76.4 | 76.8 | 83.5 | 80.3 |
| multi, platform documents | 136 | 82.8 | 84.2 | 73.5 | 74.4 | 83.1 | 76.1 |
| multi, benchmark | 49 | 68.7 | 62.6 | 84.4 | 83.3 | 84.7 | 91.8 |
| simple | 174 | 92.0 | 91.4 | 86.8 | 85.8 | 92.0 | 89.9 |

## F, the model that searches by itself

F is today's search given to the model as a tool: it may search up to five times, and everything it reads shares the same token budget as the passages of the other variants. It is extra information and not a pass mark. Whether the best variant also beats F (a mean difference above zero and a 95% interval above zero):

| group | best of A to E | against F, points [95% interval] | beats F | best of C, D, E | against F, points [95% interval] | beats F |
| --- | --- | --- | --- | --- | --- | --- |
| multi (185 questions) | E | +3.2 [-1.2, +7.6] | no | E | +3.2 [-1.2, +7.6] | no |
| simple (174 questions) | A | +2.1 [-0.8, +5.1] | no | E | +2.0 [-1.4, +5.3] | no |

F made 1.23 searches per question on average; 0 of 359 answers came without any search and 0 used all of them; 3.38 model calls per question for the turns and the verdict.

## Noise: the repeats

The run was repeated 3 times with other sampling seeds (temperature and seed of the answers, the verdicts and the turns of F; the same chunks for A to E). The score of a cell below is the mean of its repeats. Mean points of each repeat, then the lowest, the highest and the standard deviation between repeats:

| group | variant | repeat 1 | repeat 2 | repeat 3 | lowest | highest | sd |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: |
| multi | A | 79.7 | 79.2 | 78.4 | 78.4 | 79.7 | 0.7 |
| multi | B | 78.9 | 77.8 | 78.6 | 77.8 | 78.9 | 0.6 |
| multi | C | 75.9 | 76.5 | 76.8 | 75.9 | 76.8 | 0.4 |
| multi | D | 76.2 | 77.0 | 77.0 | 76.2 | 77.0 | 0.5 |
| multi | E | 83.0 | 83.8 | 83.8 | 83.0 | 83.8 | 0.5 |
| multi | F | 82.7 | 77.6 | 80.5 | 77.6 | 82.7 | 2.6 |
| simple | A | 92.5 | 91.4 | 92.2 | 91.4 | 92.5 | 0.6 |
| simple | B | 91.1 | 91.1 | 92.0 | 91.1 | 92.0 | 0.5 |
| simple | C | 87.1 | 86.5 | 86.8 | 86.5 | 87.1 | 0.3 |
| simple | D | 86.5 | 85.3 | 85.6 | 85.3 | 86.5 | 0.6 |
| simple | E | 91.1 | 92.0 | 92.8 | 91.1 | 92.8 | 0.9 |
| simple | F | 88.8 | 88.8 | 92.2 | 88.8 | 92.2 | 2.0 |

Share of cells (a question and a variant) whose verdict was not the same in every repeat:

| variant | A | B | C | D | E | F |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| cells that differed, percent | 14 | 15 | 16 | 18 | 15 | 27 |

The pass marks, repeat by repeat: repeat 1: multi-document mark not met, simple mark C not met / D not met; repeat 2: multi-document mark not met, simple mark C not met / D not met; repeat 3: multi-document mark not met, simple mark C not met / D not met.

## Paired differences

Each difference is the mean over the questions of the group of (left variant minus right variant), in points of 100, with the 95% percentile interval of a paired bootstrap over the questions (seed 20261225, 10000 resamples). A question without a verdict for some variant is left out of every comparison of its group.

| group | pair | difference, points [95% interval of the paired difference] |
| --- | --- | --- |
| multi | B minus A | -0.6 [-4.4, +3.1] |
| multi | C minus A | -2.7 [-7.9, +2.4] |
| multi | D minus A | -2.3 [-7.5, +2.8] |
| multi | C minus B | -2.1 [-8.0, +3.8] |
| multi | D minus B | -1.7 [-7.2, +4.0] |
| multi | D minus C | +0.4 [-1.9, +2.6] |
| multi | E minus A | +4.4 [+0.6, +8.4] |
| multi | E minus B | +5.0 [+0.5, +9.8] |
| multi | E minus C | +7.1 [+3.4, +11.0] |
| multi | E minus D | +6.8 [+3.3, +10.3] |
| multi | F minus A | +1.2 [-3.4, +6.0] |
| multi | F minus B | +1.8 [-3.2, +7.1] |
| multi | F minus C | +3.9 [-0.8, +8.7] |
| multi | F minus D | +3.5 [-1.4, +8.5] |
| multi | F minus E | -3.2 [-7.6, +1.2] |
| multi, platform documents | B minus A | +1.3 [-2.3, +5.1] |
| multi, platform documents | C minus A | -9.3 [-14.1, -4.5] |
| multi, platform documents | D minus A | -8.5 [-13.0, -3.9] |
| multi, platform documents | C minus B | -10.7 [-16.1, -5.5] |
| multi, platform documents | D minus B | -9.8 [-14.7, -4.9] |
| multi, platform documents | D minus C | +0.9 [-1.5, +3.3] |
| multi, platform documents | E minus A | +0.2 [-3.1, +3.6] |
| multi, platform documents | E minus B | -1.1 [-5.3, +3.1] |
| multi, platform documents | E minus C | +9.6 [+5.4, +13.8] |
| multi, platform documents | E minus D | +8.7 [+5.0, +12.4] |
| multi, platform documents | F minus A | -6.7 [-10.9, -2.7] |
| multi, platform documents | F minus B | -8.1 [-12.6, -3.6] |
| multi, platform documents | F minus C | +2.6 [-2.7, +8.0] |
| multi, platform documents | F minus D | +1.7 [-3.3, +6.7] |
| multi, platform documents | F minus E | -7.0 [-11.3, -2.7] |
| multi, benchmark | B minus A | -6.1 [-15.3, +2.7] |
| multi, benchmark | C minus A | +15.6 [+2.4, +28.9] |
| multi, benchmark | D minus A | +14.6 [+1.4, +28.2] |
| multi, benchmark | C minus B | +21.8 [+7.1, +36.4] |
| multi, benchmark | D minus B | +20.7 [+6.5, +35.4] |
| multi, benchmark | D minus C | -1.0 [-6.5, +3.7] |
| multi, benchmark | E minus A | +16.0 [+6.1, +27.2] |
| multi, benchmark | E minus B | +22.1 [+10.5, +34.7] |
| multi, benchmark | E minus C | +0.3 [-7.5, +8.5] |
| multi, benchmark | E minus D | +1.4 [-5.8, +9.2] |
| multi, benchmark | F minus A | +23.1 [+12.2, +35.0] |
| multi, benchmark | F minus B | +29.3 [+18.0, +41.5] |
| multi, benchmark | F minus C | +7.5 [-2.7, +18.4] |
| multi, benchmark | F minus D | +8.5 [-2.7, +20.1] |
| multi, benchmark | F minus E | +7.1 [-3.1, +17.7] |
| simple | B minus A | -0.7 [-1.9, +0.5] |
| simple | C minus A | -5.3 [-9.7, -1.1] |
| simple | D minus A | -6.2 [-10.4, -2.2] |
| simple | C minus B | -4.6 [-9.0, -0.3] |
| simple | D minus B | -5.6 [-9.9, -1.4] |
| simple | D minus C | -1.0 [-3.1, +1.1] |
| simple | E minus A | -0.1 [-3.0, +2.6] |
| simple | E minus B | +0.6 [-2.3, +3.4] |
| simple | E minus C | +5.2 [+1.8, +8.8] |
| simple | E minus D | +6.1 [+2.9, +9.7] |
| simple | F minus A | -2.1 [-5.1, +0.8] |
| simple | F minus B | -1.4 [-4.4, +1.5] |
| simple | F minus C | +3.2 [-1.2, +7.6] |
| simple | F minus D | +4.1 [-0.4, +8.6] |
| simple | F minus E | -2.0 [-5.3, +1.4] |

## Retrieval recall of the supporting documents (percent)

Recall is the share of a question's supporting documents among the chunks the answer prompt held (all variants get the same token budget); the second table counts all chunks the search returned. A document in the prompt does not mean its supporting passage is: see the recall of the chunk below.

In the prompt:

| group | A | B | C | D | E | F |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| multi | 88.2 | 87.0 | 86.6 | 88.0 | 92.8 | 88.6 |
| multi, platform documents | 90.8 | 89.0 | 85.4 | 87.3 | 93.0 | 86.0 |
| multi, benchmark | 81.1 | 81.5 | 89.8 | 90.1 | 92.3 | 95.6 |
| simple | 98.9 | 98.3 | 97.7 | 98.3 | 100.0 | 97.7 |

Returned by the search:

| group | A | B | C | D | E | F |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| multi | 89.5 | 88.5 | 87.7 | 89.4 | 93.9 | 90.7 |
| multi, platform documents | 92.5 | 91.1 | 86.9 | 89.1 | 94.5 | 89.0 |
| multi, benchmark | 81.1 | 81.5 | 89.8 | 90.1 | 92.3 | 95.6 |
| simple | 100.0 | 99.4 | 97.7 | 98.3 | 100.0 | 97.7 |

## Retrieval recall at the level of the chunk (percent)

A supporting quote of the question set is looked for in the chunks: a chunk holds it when the quote's words stand in it in order, or nine in ten of its distinct words do. Only quotes that some chunk of their own document holds can be judged this way (a quote cut across a chunk border or edited more than that cannot). Recall at this level is the share of those quotes a chunk of the answer prompt holds; beside it, the share a returned chunk holds even if the token budget left it out of the prompt.

| group | questions | supports | supports that can be judged | questions with one |
| --- | ---: | ---: | ---: | ---: |
| multi | 185 | 396 | 397 | 185 |
| multi, platform documents | 136 | 279 | 280 | 136 |
| multi, benchmark | 49 | 117 | 117 | 49 |
| simple | 174 | 174 | 174 | 174 |

Chunk recall, in the prompt:

| group | A | B | C | D | E | F |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| multi | 81.3 | 80.7 | 73.8 | 75.2 | 84.1 | 79.5 |
| multi, platform documents | 81.4 | 80.4 | 68.0 | 70.2 | 81.5 | 73.8 |
| multi, benchmark | 81.1 | 81.5 | 89.8 | 89.1 | 91.3 | 95.6 |
| simple | 94.8 | 93.7 | 83.9 | 86.8 | 94.8 | 92.0 |

Chunk recall, returned by the search:

| group | A | B | C | D | E | F |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| multi | 83.2 | 82.5 | 74.9 | 77.4 | 85.9 | 82.9 |
| multi, platform documents | 83.9 | 82.8 | 69.5 | 73.2 | 83.9 | 78.3 |
| multi, benchmark | 81.1 | 81.5 | 89.8 | 89.1 | 91.3 | 95.6 |
| simple | 95.4 | 94.8 | 83.9 | 87.4 | 96.6 | 93.1 |

Simple questions, where the supporting chunk was (cells that can be judged):

| variant | cells | chunk in the prompt | returned but cut by the budget | not returned | median rank of the chunk | median chunks in the prompt | median chunks returned | points when the chunk was in the prompt | points when it was not |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| A | 174 | 165 | 1 | 8 | 1.0 | 10.0 | 10.0 | 94.3 | 50.0 |
| B | 174 | 163 | 2 | 9 | 1.0 | 10.0 | 10.0 | 94.1 | 51.5 |
| C | 174 | 146 | 0 | 28 | 1.0 | 10.0 | 10.0 | 94.5 | 46.4 |
| D | 174 | 151 | 1 | 22 | 1.0 | 10.0 | 10.0 | 92.9 | 39.1 |
| E | 174 | 165 | 3 | 6 | 1.0 | 10.0 | 10.0 | 94.5 | 44.4 |
| F | 174 | 160 | 2 | 12 | 1.0 | 10.0 | 10.0 | 92.3 | 63.1 |

Multi-document questions, where the supporting chunk was (cells that can be judged):

| variant | cells | chunk in the prompt | returned but cut by the budget | not returned | median rank of the chunk | median chunks in the prompt | median chunks returned | points when the chunk was in the prompt | points when it was not |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| A | 185 | 114 | 7 | 64 | 2.0 | 10.0 | 10.0 | 96.9 | 50.5 |
| B | 185 | 113 | 7 | 65 | 2.0 | 10.0 | 10.0 | 95.7 | 51.4 |
| C | 185 | 100 | 0 | 85 | 2.0 | 10.0 | 10.0 | 95.5 | 53.9 |
| D | 185 | 103 | 4 | 78 | 2.0 | 10.0 | 10.0 | 95.6 | 53.0 |
| E | 185 | 126 | 7 | 52 | 2.0 | 10.0 | 10.0 | 97.2 | 54.2 |
| F | 185 | 114 | 12 | 59 | 3.0 | 10.0 | 10.0 | 92.8 | 60.1 |

## Search time (milliseconds, no model call inside)

| variant | n | p50 | p95 | mean |
| --- | ---: | ---: | ---: | ---: |
| A | 359 | 1.36 | 2.44 | 1.75 |
| B | 359 | 1.60 | 2.60 | 1.69 |
| C | 359 | 4.18 | 10.76 | 5.23 |
| D | 359 | 5.14 | 7.15 | 5.12 |
| E | 359 | 4.71 | 6.08 | 4.75 |
| F | 359 | 0.00 | 0.00 | 0.00 |

F makes its searches between model turns; its time is not a search time and is not shown.

## Model calls and tokens per question

| variant | calls | prompt tokens | tokens written | of which reasoning | model seconds |
| --- | ---: | ---: | ---: | ---: | ---: |
| A | 2.00 | 3199 | 514 | 389 | 24.0 |
| B | 3.00 | 3287 | 970 | 799 | 38.0 |
| C | 2.00 | 2977 | 537 | 412 | 25.4 |
| D | 2.00 | 2990 | 524 | 399 | 25.0 |
| E | 2.00 | 3127 | 505 | 384 | 24.0 |
| F | 3.38 | 4323 | 617 | 386 | 28.8 |

Calls are the answer, the verdict and, for B, the split of the question (with any repeat of an unreadable JSON answer); for F every turn of the model is a call, and each turn carries the passages read so far.

## Extraction

2646 chunks read with OpenUncensored/Inkling-2-Mini-Uncensored at reasoning effort low (prompt version 1).

- 2795 model calls (149 repeats), 3603146 prompt tokens, 6710916 tokens written (2141894 of reasoning), 43.5 hours of model time.
- 0 chunks gave nothing (0 may be read again); 55 gave no entity; 17 answers were not valid JSON as written; 1 answers had no text; 424 answers held their content inside a copy of the schema and were read from inside it; 149 first answers held no records and were asked again once, 111 of them repaired by the second answer.
- 35790 entity records, 23252 relation records and 18896 claims before entity resolution.

## Judge

The judge is the same model as the one that wrote the answers: no second model could be reached. It is given the question, the reference answer, the needed facts and one answer, never the variant, and the verdicts were made in a seeded random order. A person should check the sample in verdict-page.html before the verdicts are relied on. The sample of 40 is stratified by the verdict of the judge (14 correct, 13 partly, 13 wrong), drawn at random with a fixed seed, spread over the variants, the groups and the corpora as far as possible, each question once, in a shuffled order. Agreement must therefore be reported per verdict, not as one overall rate: an overall rate over this sample says nothing about the rate over all verdicts, which are mostly correct. The sample was drawn again before anybody had judged it: the first draw (cells whose verdicts changed between repeats first, then random) held no verdict `wrong` at all, and a sample without answers the judge called wrong cannot test the judge.

| variant | correct | partly | wrong | judge failed |
| --- | ---: | ---: | ---: | ---: |
| A | 822 | 195 | 60 | 0 |
| B | 814 | 197 | 66 | 0 |
| C | 752 | 250 | 75 | 0 |
| D | 748 | 252 | 77 | 0 |
| E | 842 | 203 | 32 | 0 |
| F | 795 | 240 | 42 | 0 |

Answers without text (counted wrong, no verdict asked): 4.

## Passages between the repeats

Questions (of those asked) whose set of passages in the prompt, and whose order of passages, was not the same in every repeat. For A to E the search has no sampling, so the number is a check of the test; F writes its own queries, so its passages can differ.

| variant | questions | another set of passages | another order |
| --- | ---: | ---: | ---: |
| A | 359 | 0 | 0 |
| B | 359 | 0 | 0 |
| C | 359 | 0 | 0 |
| D | 359 | 0 | 0 |
| E | 359 | 0 | 0 |
| F | 359 | 211 | 234 |

## Limits

- One model wrote the questions, the answers and the verdicts' judgement; a model judging its own answers can favour its own style. The sample for a person is the check.
- The questions and their reference answers were drafted by models and checked by models; a person has reviewed a sample only.
- Context budgets are counted in cl100k tokens; the chat model has its own tokenizer.
- The platform documents are one repository's documentation; the benchmark is Wikipedia trivia with bridge questions only.
