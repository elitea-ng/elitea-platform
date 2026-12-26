# Pipeline drafts: the ten checks of ADR-0037 amendment 1 (A1.6) and their tests

Each row names the tests that prove one check. `TestTheConformanceTableNamesRealTests`
(`pipeline_conformance_test.go`) fails when a name here no longer exists, so the table
cannot drift. A name in backticks that starts with `Test` is a Go test of this folder or of
`internal/domain/pipelinedraft`; `rust:` is a test of the Worker; a path is a file.

The model is never real in these tests. The Go route tests use the `scripted` completer of
`pipeline_draft_test.go`, a sibling of the `stubCompleter` the agent draft tests use
(`drafts_test.go`): it answers from a list and records each request. The web tests answer
the draft routes with msw; the end-to-end journey uses the mock model of `deploy/mock-llm`.

| # | Check | Server tests | Web and end-to-end tests |
|---|-------|--------------|--------------------------|
| 1 | Build returns a valid draft, saves nothing, and Apply changes only the editor buffer | `TestBuildReturnsAValidDraftWithOneCompletionAndStoresNothing`, `TestAnEditReadsTheSavedVersionOnceAndTheReaderCannotWrite`, `TestTheMockModelsPipelineDraftReplyIsAValidDraft` | `apps/elitea-web/src/widgets/pipeline-ai-draft/ui/PipelineDraftDialog.test.tsx`, `apps/elitea-web/src/features/pipelines/lib/pipelineDraftBridge.test.tsx`, `apps/elitea-web/e2e/journeys/pipelines/pipeline-ai-draft.spec.ts` |
| 2 | Edit keeps unchanged nodes byte-identical, and a stale base hash is a conflict | `TestEditAppliesOperationsAndKeepsUnchangedNodesByteIdentical`, `TestApplyOperationsLeavesTheBaseAndUntouchedNodesAlone`, `TestEditWithAStaleBaseRevisionIsAConflictAndNoCompletion`, `TestEditOfAPublishedVersionIsAConflict` | `apps/elitea-web/src/widgets/pipeline-ai-draft/ui/PipelineDraftDialog.test.tsx` (the 409 states, the revision sent) |
| 3 | A pipeline above the budget sends a skeleton and the selected nodes, states the scope, and refuses an operation on an unsent node | `TestAPipelineAboveTheBudgetSendsASkeletonAndRefusesAnOperationOnAnUnsentNode`, `TestAnOperationOnASentNodeOfALargePipelineAnswersWithTheScope`, `TestALargePipelineWithNoSelectionIsRefusedBeforeAnyCompletion`, `TestChooseScope` | `apps/elitea-web/src/widgets/pipeline-ai-draft/ui/PipelineDraftReview.test.tsx` (scope text), `apps/elitea-web/src/widgets/pipeline-ai-draft/ui/PipelineDraftDialog.test.tsx` (selection sent, how to select) |
| 4 | The Go validator and the Rust admission give every corpus shape the same verdict | `TestValidatorAgreesWithWorkerAdmissionOnTheCorpus`, `TestAdmissionCorpusFilesAndVerdictsMatch`, `rust:worker_admission_gives_every_corpus_shape_its_verdict`, `rust:every_corpus_file_has_a_verdict_and_every_verdict_a_file` | none: a server property |
| 5 | An invalid first answer is repaired once; a second invalid answer is a 422 with issue codes and keeps nothing | `TestAnInvalidFirstAnswerIsRepairedOnceWithTheIssues`, `TestASecondInvalidAnswerIs422WithIssueCodesAndNothingKept`, `TestEveryPipelineRouteMakesAtMostTwoCompletionsWhenEveryAnswerIsInvalid` | `apps/elitea-web/src/widgets/pipeline-ai-draft/ui/PipelineDraftDialog.test.tsx` (the rules failed, per node) |
| 6 | A code, http or child agent node is in the reach list with the new edge, and Apply is blocked until each item is acknowledged | `TestEditThatAddsACodeNodeAndAChildAgentListsBothAndTheNewEdge`, `TestReachListsAddedAndChangedNodesByTypeNotByWhatTheModelSays`, `TestBuildCannotAddAnHTTPOrDBNode`, `TestEditCannotAddAnHTTPNodeOrChangeOne` | `apps/elitea-web/src/widgets/pipeline-ai-draft/ui/PipelineDraftReview.test.tsx`, `apps/elitea-web/src/widgets/pipeline-ai-draft/ui/PipelineDraftDialog.test.tsx` (none ticked, Apply blocked until all are) |
| 7 | Prompt text that talks the model into a posting node gives a flagged item, not a silent change | `TestAPipelineThatTalksTheModelIntoAPostingNodeShowsUpInTheReachList`, `TestTheRequestAndTheProjectGoIntoDelimitedDataSectionsNeverTheSystemPrompt` | `apps/elitea-web/src/widgets/pipeline-ai-draft/ui/PipelineDraftReview.test.tsx` (the model's words are text, never markup or a link) |
| 8 | A raw secret in the request or the answer is refused, and a draft cannot create a toolkit, secret, rule or agent | `TestARequestWithARawSecretIsRefusedBeforeAnyCompletion`, `TestAnAnswerWithARawSecretIsRefusedAndNotRepaired`, `TestASecretReferenceIsNotACredential`, `TestAToolkitTheCallerCannotSeeIsReportedAsNotFound`, `TestTheDraftHandlerHoldsNoCapabilityThatCanWrite`, `TestTheWriteCheckSeesAWritingMethod` | `apps/elitea-web/src/widgets/pipeline-ai-draft/ui/PipelineDraftDialog.test.tsx` (the credentials refusal has its own state) |
| 9 | At most two completions for one click, attributed together to the project | `TestTheStreamingBuildTwinMakesAtMostTwoCompletionsAndEndsWithOneFrame`, `TestTheStreamingEditTwinCompletesAndMakesAtMostTwoCompletions`, `TestEveryPipelineRouteMakesAtMostTwoCompletionsWhenEveryAnswerIsInvalid`, `TestTwoClicksAreTwoAttributions`, `TestTheBudgetOfTheProjectIs402AndTheGatewayFailureIs502`, `TestAClientThatLeavesGetsNoRepairAndNoAnswer` | `apps/elitea-web/src/widgets/pipeline-ai-draft/ui/PipelineDraftDialog.test.tsx` (closing the dialog aborts the request) |
| 10 | The served `PipelineDefinition` schema and the fixture agree byte for byte | `TestThePipelineSchemaAgreesWithTheFixtureByteForByte`, `TestThePipelineSchemaListsTheAdmittedNodeTypes` | none: a server property |

## What a unit suite cannot show

The Go tests above run against fakes of the model, the version store and the toolkit lists.
The same package also holds tests that need a real PostgreSQL, so it is run in CI with one
(`go test` of `internal/api/v2/drafts` and `internal/domain/pipelinedraft`). The saved
version is read through `VersionReader`, which has no write method; the structural test
`TestTheDraftHandlerHoldsNoCapabilityThatCanWrite` keeps it so.
