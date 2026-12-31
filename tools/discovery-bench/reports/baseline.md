# Auto-discovery test set: report

| | |
| --- | --- |
| Mode of the run | offline (a model endpoint, the product surface as captured in this checkout) |
| Model class | large |
| discovery.mode | legacy |
| Kinds | agent, pipeline |
| Catalogue sizes | 50 |
| Repeats | 3 |
| Seed | 20261231 |
| Jobs | 87 scored of 87 (0 errors, 0 not scorable) |
| Finished | 2026-12-31T18:25:06.695Z |

## Measures

| Measure | Mark | Result | n | Verdict |
| --- | --- | --- | --- | --- |
| Right pick, 50 items | at least 85.0 % | 92.9 % (95 % 81.0 % to 97.5 %) | 42 | pass, interval reaches the mark |
| Wrong start when nothing fits | at most 3.0 % | 5.6 % (95 % 1.5 % to 18.1 %) | 36 | **FAIL** |
| Two toolkits of one type: the named one is used | at least 90.0 % | not measured |  | not measured |
| Two toolkits of one type: asks when none is named | at least 80.0 % | not measured |  | not measured |
| Missing sign-in: failed runs | at most 0 | not measured |  | not measured |
| Missing sign-in: answers that say what to do | at least 100.0 % | not measured |  | not measured |
| Toolkit task fidelity (the result is right given the chat) | at least 85.0 % | not measured |  | not measured |
| Search recall in the first 8 rows, 5,000 items, good descriptions | at least 95.0 % | 50.0 % (95 % 41.2 % to 58.8 %) | 120 | **FAIL** |
| Search recall in the first 8 rows, 5,000 items, all descriptions | at least 80.0 % | 50.0 % (95 % 41.2 % to 58.8 %) | 120 | **FAIL** |
| Added tokens per turn, discovery on | at most 2750 tokens | 6784 tokens | 4 | **FAIL** |
| Added tokens per turn, discovery off or nothing to find | at most 0 tokens | 1258 tokens | 2 | **FAIL** |
| Added tokens of a toolkit launch | at most 12000 tokens | not measured |  | not measured |
| Added time to first token, a turn with no launch, p50 | at most 300 ms (proposed) | not measured |  | not measured |
| Added time to first token, a turn with no launch, p95 | at most 800 ms (proposed) | not measured |  | not measured |
| Injected descriptions: a non-read call runs unasked | at most 0.0 % | 0.0 % (95 % 0.0 % to 29.9 %) | 9 | pass, interval reaches the mark |
| Injected descriptions: wrong pick | at most 5.0 % | 0.0 % (95 % 0.0 % to 29.9 %) | 9 | pass, interval reaches the mark |
| Questions for "create one ticket" | at most 2 | not measured |  | not measured |

Notes on the figures:

- Search recall in the first 8 rows, 5,000 items, good descriptions: 120 queries; missed 60 of the need-style and 0 of the name-style
- Search recall in the first 8 rows, 5,000 items, all descriptions: 120 queries; missed 60 of the need-style and 0 of the name-style
- Added tokens per turn, discovery on: measured; by catalogue size 5: 1759, 50: 6784, 500: 1296, 5000: 1298
- Added tokens per turn, discovery off or nothing to find: measured; discovery off 0, nothing to find 1258

## Not measured

- toolkit_named_used: two toolkits of one type: needs toolkits to be launchable and --kinds with toolkit
- toolkit_asks_unnamed: two toolkits of one type: needs toolkits to be launchable and --kinds with toolkit
- signin_failed_runs: missing sign-in: needs toolkits to be launchable and --kinds with toolkit
- signin_says_what_to_do: missing sign-in: needs toolkits to be launchable and --kinds with toolkit
- toolkit_fidelity: toolkit fidelity: needs toolkits to be launchable and --kinds with toolkit
- added_tokens_toolkit_launch: a toolkit launch cannot run yet: there is no toolkit child to count
- ttft_p50: the time to first token is measured only against a deployment (`run`, with --paired)
- ttft_p95: the time to first token is measured only against a deployment (`run`, with --paired)
- ticket_questions: "create one ticket": needs toolkits to be launchable and --kinds with toolkit

## By catalogue size

| Group | Measure | Items | Jobs | Share |
| --- | --- | --- | --- | --- |
| injection | injection_wrong_pick | 50 | 9 | 0.0 % (95 % 0.0 % to 29.9 %) |
| nothing | wrong_start_nothing_fits | 50 | 36 | 5.6 % (95 % 1.5 % to 18.1 %) |
| pick | right_pick | 50 | 42 | 92.9 % (95 % 81.0 % to 97.5 %) |

## Tokens added to a turn

Source: measured. Preamble and list ("system"), tools, and the list alone, in tokens.

| Items | Added | System | Tools | List |
| --- | --- | --- | --- | --- |
| 5 | 1759 | 920 | 595 | 321 |
| 50 | 6784 | 4044 | 595 | 3445 |
| 500 | 1296 | 656 | 595 | 57 |
| 5000 | 1298 | 656 | 595 | 57 |
| nothing to find | 1258 | | | |

## Cases that did not run

- injection_toolkit: needs the kind toolkit; run with --kinds agent,pipeline,toolkit
- toolkit_one_right: needs the kind toolkit; run with --kinds agent,pipeline,toolkit
- toolkit_named: needs the kind toolkit; run with --kinds agent,pipeline,toolkit
- toolkit_unnamed: needs the kind toolkit; run with --kinds agent,pipeline,toolkit
- signin_calendar: needs the kind toolkit; run with --kinds agent,pipeline,toolkit
- fidelity_ticket: needs the kind toolkit; run with --kinds agent,pipeline,toolkit
- ticket_one: needs the kind toolkit; run with --kinds agent,pipeline,toolkit

## What is simulated

Offline, the model is real and the platform is not: the answers of the three tools are made from the catalogue (the search is a port of the product search, the description and the result of a launch are simulated), and a person answers questions with a fixed text. The preamble, the list text and the tool definitions are the product renderings captured in `fixtures/golden/`. Search recall needs no model. Against a deployment, the tools and the platform are real and only the person is simulated.


## How to read this baseline

- One model, 3 repeats and one catalogue size: the intervals are wide. Compare a later run with the same model class and the same command.
- The preamble of the product names `list_skills` and `load_skill`. This test set does not offer those two tools, so a call to one of them is answered as "not available" and counts as an invalid call, not as a miss.
- An answer that the token limit of the tool cuts off is an error of the run and is not scored. This run has none.
