package repos

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"strings"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/workspacehandoff"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/db/sqlcgen"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/agentrelease"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/applicationcomposition"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
)

type CurrentAgentStartRepository struct {
	projects projectStore
	// catalogueProjectID is the ONE public project — the schema that holds the
	// published catalogue (internal/publicproject). It is the single foreign
	// project a conversation may address an agent in, and it is a field rather
	// than an environment read inside the resolve so that the admission rule is
	// exercisable without setting a process-wide variable.
	catalogueProjectID objectids.ProjectID
	// cloudExecutor is set only when the cloud executor adapter is
	// registered (WithCloudExecutor). Until then a handed-off Local work
	// thread stays fenced: a web turn would run without the workspace.
	cloudExecutor bool
	// releases resolves the agent release a run executes (ADR-0040
	// decision 2, resolveRunRelease). The pool constructor sets it; the
	// stub stores of the unit tests answer no release queries.
	releases bool
}

// WithCloudExecutor opens the Local work fence for threads the cloud
// executor owns (ADR-0034 decision 7). The composition root calls it only
// when the executor adapter that runs the turn in the workspace is
// registered.
func (repository *CurrentAgentStartRepository) WithCloudExecutor(enabled bool) *CurrentAgentStartRepository {
	repository.cloudExecutor = enabled
	return repository
}

func NewCurrentAgentStartRepository(
	pool *pgxpool.Pool,
	catalogueProjectID objectids.ProjectID,
) (*CurrentAgentStartRepository, error) {
	projects, err := newPostgresProjectStore(pool)
	if err != nil {
		return nil, err
	}
	repository, err := newCurrentAgentStartRepository(projects, catalogueProjectID)
	if err != nil {
		return nil, err
	}
	repository.releases = true
	return repository, nil
}

func newCurrentAgentStartRepository(
	projects projectStore,
	catalogueProjectID objectids.ProjectID,
) (*CurrentAgentStartRepository, error) {
	if projects == nil {
		return nil, errors.New("current agent project database is required")
	}
	if !catalogueProjectID.Valid() {
		return nil, errors.New("current agent catalogue project id is required")
	}
	return &CurrentAgentStartRepository{
		projects:           projects,
		catalogueProjectID: catalogueProjectID,
	}, nil
}

type currentApplicationStartQuerier interface {
	ResolveCurrentApplicationTurn(
		context.Context,
		sqlcgen.ResolveCurrentApplicationTurnParams,
	) (sqlcgen.ResolveCurrentApplicationTurnRow, error)
}

type currentAdhocStartQuerier interface {
	ResolveCurrentAdhocTurn(
		context.Context,
		sqlcgen.ResolveCurrentAdhocTurnParams,
	) (sqlcgen.ResolveCurrentAdhocTurnRow, error)
	CountConversationAgentParticipants(context.Context, pgtype.UUID) (int32, error)
}

type currentRegenerationQuerier interface {
	ResolveCurrentRegeneration(
		context.Context,
		sqlcgen.ResolveCurrentRegenerationParams,
	) (sqlcgen.ResolveCurrentRegenerationRow, error)
}

type currentStaticContinuationQuerier interface {
	ResolveCurrentStaticToolContinuation(context.Context, sqlcgen.ResolveCurrentStaticToolContinuationParams) (sqlcgen.ResolveCurrentStaticToolContinuationRow, error)
	ResolveCurrentStaticContinuation(context.Context, sqlcgen.ResolveCurrentStaticContinuationParams) (sqlcgen.ResolveCurrentStaticContinuationRow, error)
}

type currentContinuationQuerier interface {
	ResolveCurrentOutputLimitContinuation(
		context.Context,
		sqlcgen.ResolveCurrentOutputLimitContinuationParams,
	) (sqlcgen.ResolveCurrentOutputLimitContinuationRow, error)
	ResolveCurrentContinuation(
		context.Context,
		sqlcgen.ResolveCurrentContinuationParams,
	) (sqlcgen.ResolveCurrentContinuationRow, error)
	ResolveCurrentAuthorizationContinuation(
		context.Context,
		sqlcgen.ResolveCurrentAuthorizationContinuationParams,
	) (sqlcgen.ResolveCurrentAuthorizationContinuationRow, error)
}

// localWorkThreadQuerier answers the Local work fence of a conversation:
// whether it is a desktop Local work thread (conversations.LocalWorkSource),
// and the handoff state when the cloud executor owns it (CLOUD_IDLE or
// CLOUD_RUNNING with no take back pending, ADR-0034 decision 7; "" else).
// pgxExecutor implements it (see the assertion at the end of this file); a
// test executor that does not is treated as "not Local work", which keeps the
// resolver tests that predate the guard unchanged.
type localWorkThreadQuerier interface {
	LocalWorkThreadFence(context.Context, objectids.ProjectID, pgtype.UUID) (localWork bool, cloudState string, err error)
}

// cloudRegenerationQuerier answers, for a response of a handed-off thread,
// who executed it and whether it is the conversation's newest answer.
type cloudRegenerationQuerier interface {
	CloudRegenerationCheck(context.Context, pgtype.UUID) (executedBy string, newest bool, err error)
}

// refuseLocalWorkThread is the server-side half of "the web cannot continue a
// Local work thread": every resolve this repository serves — start (agent and
// ad-hoc), regenerate and each continuation — runs it inside its own
// transaction before reading the turn. The desktop's local turn route has its
// own repository and never comes through here.
//
// The fence opens only when the cloud executor is wired (cloudExecutor) and
// the thread is CLOUD_IDLE: the cloud owns it and no turn runs. In
// CLOUD_RUNNING a cloud turn already runs, and a second one is refused with
// ErrCloudTurnRunning (409 cloud_turn_running) before it is admitted.
//
// It answers whether the conversation is a handed-off Local work thread, for
// the regenerate path's per-response rule.
func refuseLocalWorkThread(
	ctx context.Context, tx sqlExecutor, projectID objectids.ProjectID, conversationUUID objectids.ConversationID, cloudExecutor bool,
) (bool, error) {
	querier, ok := tx.(localWorkThreadQuerier)
	if !ok {
		return false, nil
	}
	localWork, state, err := querier.LocalWorkThreadFence(ctx, projectID, objectids.PG(conversationUUID))
	if err != nil {
		return false, fmt.Errorf("read conversation source: %w", err)
	}
	switch {
	case !localWork:
		return false, nil
	case !cloudExecutor || state == "":
		return false, agentexecutionapp.ErrLocalWorkThread
	case state == "CLOUD_RUNNING":
		return false, agentexecutionapp.ErrCloudTurnRunning
	default:
		return true, nil
	}
}

// localChildConversationQuerier answers whether a conversation is a desktop
// agent's cloud child conversation (pgxExecutor).
type localChildConversationQuerier interface {
	LocalChildConversation(ctx context.Context, conversationUUID pgtype.UUID) (bool, error)
}

// isLocalChildConversation reports whether the turn runs in a cloud child
// conversation of a desktop agent (localturn.ChildConversationSource). Its
// agent is called by that agent, not by the person, so every freeze of it
// (start, continuation, regenerate, static resume) leaves Project Context
// out (#3572). An executor without the query answers false.
func isLocalChildConversation(ctx context.Context, tx sqlExecutor, conversationUUID pgtype.UUID) (bool, error) {
	querier, ok := tx.(localChildConversationQuerier)
	if !ok {
		return false, nil
	}
	child, err := querier.LocalChildConversation(ctx, conversationUUID)
	if err != nil {
		return false, fmt.Errorf("read conversation source: %w", err)
	}
	return child, nil
}

// handingOffFenceQuerier answers whether the conversation is a Local work
// thread whose send `handoffID` is HANDING_OFF at `epoch` (pgxExecutor).
type handingOffFenceQuerier interface {
	HandingOffFence(ctx context.Context, projectID objectids.ProjectID, conversationUUID objectids.ConversationID, handoffID string, epoch int64) (bool, error)
}

// refuseLocalWorkThreadOrSend is refuseLocalWorkThread, except for the turn a
// send continues with (ADR-0045 decision 8): that turn is admitted while
// the send is still HANDING_OFF, because its admission transaction completes
// the send first (repos.completeHandoffInAdmission re-checks it under the
// row lock). The fence opens only for that send at that epoch, and only
// when the cloud executor is wired.
func refuseLocalWorkThreadOrSend(
	ctx context.Context, tx sqlExecutor, projectID objectids.ProjectID, conversationUUID objectids.ConversationID, cloudExecutor bool,
	completion *agentexecutionapp.HandoffCompletion,
) (bool, error) {
	if completion == nil {
		return refuseLocalWorkThread(ctx, tx, projectID, conversationUUID, cloudExecutor)
	}
	querier, ok := tx.(handingOffFenceQuerier)
	if !ok || !cloudExecutor {
		return false, agentexecutionapp.ErrLocalWorkThread
	}
	handingOff, err := querier.HandingOffFence(ctx, projectID, conversationUUID, completion.HandoffID, completion.Epoch)
	if err != nil {
		return false, fmt.Errorf("read the send: %w", err)
	}
	if !handingOff {
		return false, workspacehandoff.ErrStaleEpoch
	}
	return true, nil
}

// localTurnExecutedByDesktop is localturn.ExecutedByDesktop.
const localTurnExecutedByDesktop = "desktop"

type currentConversationSettlingQuerier interface {
	CurrentConversationResponseSettling(context.Context, pgtype.UUID) (bool, error)
}

// How long a start may wait for the PREVIOUS response in the same conversation
// to stop being marked as streaming, and how often it looks.
//
// THE WINDOW THIS CLOSES. A turn ends for the BROWSER on the `pipeline_finish`
// node event — `isTurnTerminalFrame` in
// apps/elitea-web/src/features/chat-messages/lib/chatStreamTurnEnd.ts — and
// `ChatBox` re-enables the composer there, because elitea-main never closes the
// event stream (internal/api/v2/executions/events.go loops on heartbeats), so
// the client has nothing later to wait for. The turn ends for the SERVER only
// when the worker's separate terminal output frame is projected and
// FinalizeCurrentAgentFullMessage clears `is_streaming`. Between the two, the
// overlap gate in ResolveCurrentAdhocTurn / ResolveCurrentApplicationTurn still
// matches, the resolve returns no rows, and the route answers 422
// `unsupported_agent_execution` — to a send the product had just invited.
//
// Measured on the standalone stack (chat.multiturn, 2026-08-29): durable
// `pipeline_finish` at 21:53:47.319, composer released ~21:53:47.55, second
// start POST at 21:53:47.621 refused 422, `is_streaming` cleared at
// 21:53:47.824. The window is structural and present on EVERY turn; only how
// fast the next send arrives decides whether anyone lands in it.
//
// THREE SECONDS, not "until it clears": a response that is genuinely still
// being written must still be refused, and this must not become an unbounded
// hold on a request goroutine. Six times the measured gap, then the original
// classification stands unchanged.
const (
	currentAgentSettleBudget   = 3 * time.Second
	currentAgentSettleInterval = 100 * time.Millisecond
)

// currentResponseSettling reports whether the conversation still carries a
// response row marked as being written. Its own short read-only transaction:
// the resolve's transaction has already ended, and holding one open across a
// sleep is exactly what this must not do.
func (repository *CurrentAgentStartRepository) currentResponseSettling(
	ctx context.Context,
	projectID objectids.ProjectID,
	conversationUUID objectids.ConversationID,
) (bool, error) {
	settling := false
	err := repository.projects.WithinProjectTx(
		ctx,
		projectID,
		pgx.TxOptions{IsoLevel: pgx.ReadCommitted, AccessMode: pgx.ReadOnly},
		func(tx sqlExecutor) error {
			queries, ok := tx.(currentConversationSettlingQuerier)
			if !ok {
				return errors.New("current conversation settling query is unavailable")
			}
			value, queryErr := queries.CurrentConversationResponseSettling(ctx, objectids.PG(conversationUUID))
			if queryErr != nil {
				return queryErr
			}
			settling = value
			return nil
		},
	)
	return settling, err
}

// resolveAfterCurrentResponseSettles runs `resolve` and, ONLY when it answered
// the unsupported classification AND the conversation still holds a streaming
// response, retries it within `currentAgentSettleBudget`.
//
// The narrowing matters. `resolve` collapses about twenty-five different
// refusals into one error, and all but this one are static conversation or
// participant configuration that no amount of waiting changes: a start that is
// genuinely unsupported never SLEEPS here — it is refused at the first probe,
// which finds nothing settling, and answered from the confirming read that
// probe demands (below). A probe that itself fails is treated as "do not wait"
// — it is advisory, and the original refusal is the answer.
//
// ── A SETTLE REPORT IS A REASON TO RE-READ, NOT A REASON TO GIVE UP ──────────
//
// The loop below never returns a refusal it read BEFORE the probe told it the
// response had settled. That is not defensive tidying; it is the whole
// correctness of this wait.
//
// A resolve answers from the snapshot its statement took. The probe that
// follows it is a separate, later transaction. When the worker's terminal
// projection commits BETWEEN the two, the probe truthfully reports "settled"
// while the refusal in hand was produced by a read that could not yet see it —
// and returning that refusal answers 422 to a turn the very next read admits.
//
// That window is not theoretical and it is not rare where it matters. After a
// HITL resume the runtime's `pipeline_finish` and its terminal frame are
// milliseconds apart (an ordinary turn leaves ~500ms between them), so the
// composer is released essentially AT the terminal write and the next send
// lands squarely on it. Measured on the standalone stack before this change
// (conversation 329, 2026-08-29): terminal write stamped 23:27:44.316, the 422
// logged at 23:27:44.328 — 12ms later, with the same resolve returning a row
// when replayed by hand. Every conversation that had answered an `ask_user`
// question or decided a sensitive-tool pause refused its NEXT send, which is
// how a paused conversation became a dead one.
//
// So `!settling` re-resolves once and answers with THAT. There is nothing left
// to wait for at that point — the state the gate objected to is gone — which is
// why this branch returns rather than looping. The extra query is paid only on
// a start that was already being refused.
func (repository *CurrentAgentStartRepository) resolveAfterCurrentResponseSettles(
	ctx context.Context,
	projectID objectids.ProjectID,
	conversationUUID objectids.ConversationID,
	resolve func() error,
	supersede func() (bool, error),
) error {
	err := resolve()
	if !errors.Is(err, agentexecutionapp.ErrUnsupportedCurrentAgentStart) {
		return err
	}
	// A person's message wins over an automatic continuation that streams
	// (#4048): stop it, and resolve again at once. No wait: the person did
	// not ask for that answer, and it may run for minutes.
	// Only for the refusal that the streaming answer causes: a message that is
	// refused for another reason (not a participant, wrong agent) stops nothing.
	if supersede != nil && refusedByTheAnswerInProgress(err) {
		stopped, supersedeErr := supersede()
		if supersedeErr != nil {
			return supersedeErr
		}
		if stopped {
			return resolve()
		}
	}
	deadline := time.Now().Add(currentAgentSettleBudget)
	for time.Now().Before(deadline) {
		settling, probeErr := repository.currentResponseSettling(ctx, projectID, conversationUUID)
		if probeErr != nil {
			return err
		}
		if !settling {
			// Whether the conversation settled just now or was never streaming
			// at all, only a read taken AFTER this probe can say — and the
			// refusal in hand was taken before it.
			return resolve()
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(currentAgentSettleInterval):
		}
		if retried := resolve(); !errors.Is(retried, agentexecutionapp.ErrUnsupportedCurrentAgentStart) {
			return retried
		}
	}
	return err
}

func (repository *CurrentAgentStartRepository) ResolveCurrentApplication(
	ctx context.Context,
	request agentexecutionapp.CurrentApplicationStartRequest,
) (agentexecutionapp.CurrentApplicationTarget, error) {
	if err := request.Validate(); err != nil {
		return agentexecutionapp.CurrentApplicationTarget{}, agentexecutionapp.ErrInvalidCurrentAgentStart
	}
	projectID, projectIDValid := currentAgentDatabaseID(request.ProjectID)
	targetParticipantID, targetParticipantIDValid := currentAgentDatabaseID(request.TargetParticipantID)
	if !projectIDValid || !targetParticipantIDValid {
		return agentexecutionapp.CurrentApplicationTarget{}, agentexecutionapp.ErrInvalidCurrentAgentStart
	}
	conversationUUID, err := currentConversationID(request.ConversationUUID)
	if err != nil {
		return agentexecutionapp.CurrentApplicationTarget{}, agentexecutionapp.ErrInvalidCurrentAgentStart
	}
	questionID, err := currentPGUUID(request.QuestionID)
	if err != nil {
		return agentexecutionapp.CurrentApplicationTarget{}, agentexecutionapp.ErrInvalidCurrentAgentStart
	}
	var (
		target         agentexecutionapp.CurrentApplicationTarget
		cloudWorkspace bool
		delegatedChild bool
	)
	resolve := func() error {
		target = agentexecutionapp.CurrentApplicationTarget{}
		cloudWorkspace = false
		delegatedChild = false
		// The catalogue version is read in its OWN short transaction after this
		// one closes, never nested inside it: two pool connections held at once
		// per turn start is a deadlock waiting for a busy pool, and the second
		// read needs no snapshot the first one took.
		catalogue := currentCatalogueApplicationReference{}
		if err := repository.projects.WithinProjectTx(
			ctx,
			request.ProjectID,
			pgx.TxOptions{IsoLevel: pgx.ReadCommitted, AccessMode: pgx.ReadOnly},
			func(tx sqlExecutor) error {
				handedOff, err := refuseLocalWorkThreadOrSend(ctx, tx, request.ProjectID, conversationUUID,
					repository.cloudExecutor, request.HandoffCompletion)
				if err != nil {
					return err
				}
				cloudWorkspace = handedOff
				if delegatedChild, err = isLocalChildConversation(ctx, tx, objectids.PG(conversationUUID)); err != nil {
					return err
				}
				queries, ok := tx.(currentApplicationStartQuerier)
				if !ok {
					return errors.New("current agent start query is unavailable")
				}
				nesting, ok := tx.(currentApplicationNestingQuerier)
				if !ok {
					return errors.New("current application nesting query is unavailable")
				}
				row, queryErr := queries.ResolveCurrentApplicationTurn(
					ctx,
					sqlcgen.ResolveCurrentApplicationTurnParams{
						ActorUserID:         objectids.PG(request.ActorUserID),
						TargetParticipantID: objectids.PG(targetParticipantID),
						QuestionID:          questionID,
						ConversationID:      conversationUUID,
						ProjectID:           objectids.PG(projectID),
						CatalogueProjectID:  objectids.PG(repository.catalogueProjectID),
					},
				)
				if errors.Is(queryErr, pgx.ErrNoRows) {
					// EVERY join in ResolveCurrentApplicationTurn can produce
					// this one empty result, and they fail for very different
					// operator-visible reasons. The support assistant spent a
					// release answering 502 here because its conversations
					// carried no `user` participant and its agent mapping
					// carried no `entity_settings.version_id`; the log said
					// only "not supported by the admitted parity slice", so
					// neither cause was visible. The diagnostic names the first
					// condition that failed (agent_start_diagnose.go), so the
					// 422 the sender reads and the log say which one it was.
					return currentApplicationTurnRefusal(
						ctx, tx, objectids.PG(conversationUUID), request.ActorUserID,
						targetParticipantID, projectID, repository.catalogueProjectID, questionID,
					)
				}
				if queryErr != nil {
					return fmt.Errorf("resolve current application turn: %w", queryErr)
				}
				variables := json.RawMessage(row.ApplicationVariablesJson)
				versionDetails := json.RawMessage(row.ApplicationVersionDetailsJson)
				chatHistory := json.RawMessage(row.ChatHistoryJson)
				historyRefs, refsErr := agentexecutionapp.DecodeChatHistoryRefs(chatHistory, json.RawMessage(row.ChatHistoryRefsJson))
				if refsErr != nil {
					return agentexecutionapp.UnsupportedCurrentAgentStart(
						"the resolved turn carries a malformed JSON projection")
				}
				internalTools := json.RawMessage(row.InternalToolsJson)
				participantTools := json.RawMessage(row.ParticipantToolsJson)
				// #3580: the person's model choice, for a catalogue agent only
				// (the legacy rule: the agent's project is the public one).
				var participantModel json.RawMessage
				if pgID[objectids.ProjectID](row.ApplicationProjectID) == repository.catalogueProjectID {
					participantModel = json.RawMessage(row.ParticipantLlmSettingsJson)
				}
				if !row.ApplicationID.Valid || pgID[objectids.ApplicationID](row.ApplicationID).IsZero() {
					return agentexecutionapp.UnsupportedCurrentAgentStart(
						"the target participant carries no entity_meta.id")
				}
				if !row.ApplicationVersionID.Valid || pgID[objectids.ApplicationVersionID](row.ApplicationVersionID).IsZero() {
					return agentexecutionapp.UnsupportedCurrentAgentStart(
						"the target participant mapping carries no entity_settings.version_id")
				}
				if pgID[objectids.ProjectID](row.ApplicationProjectID) != request.ProjectID {
					// A FOREIGN project. Exactly one is admitted — the public
					// (catalogue) project — and only for a version the second
					// read proves is `published`. Everything else is the
					// tenancy boundary and stays refused here.
					//
					// The SQL branch already made this the only foreign project
					// that can reach this line. The comparison is repeated
					// because a resolver that trusted the query for its own
					// boundary would silently widen the day that WHERE is
					// edited, and this is the boundary.
					if pgID[objectids.ProjectID](row.ApplicationProjectID) != repository.catalogueProjectID {
						return agentexecutionapp.UnsupportedCurrentAgentStart(
							"the target participant's entity_meta.project_id is neither the project " +
								"the turn runs in nor the published catalogue; an agent private to " +
								"another project cannot be chatted with from this one")
					}
					if request.ReleaseID.Valid() {
						// Releases are recorded in the project that
						// publishes; a catalogue agent has none here.
						return agentrelease.ErrNotFound
					}
					if !json.Valid(variables) || !json.Valid(chatHistory) ||
						!json.Valid(internalTools) {
						return agentexecutionapp.UnsupportedCurrentAgentStart(
							"the resolved turn carries a malformed JSON projection")
					}
					// `versionDetails` from this row is a document of nulls: the
					// version is not in THIS schema, so the projection had no
					// row to build from. It is deliberately not carried over.
					catalogue = currentCatalogueApplicationReference{
						applicationID:    pgID[objectids.ApplicationID](row.ApplicationID),
						versionID:        pgID[objectids.ApplicationVersionID](row.ApplicationVersionID),
						participantTools: participantTools,
						participantModel: participantModel,
					}
					target = agentexecutionapp.CurrentApplicationTarget{
						ApplicationID:             pgID[objectids.ApplicationID](row.ApplicationID),
						ApplicationVersionID:      pgID[objectids.ApplicationVersionID](row.ApplicationVersionID),
						Variables:                 variables,
						ChatHistory:               chatHistory,
						ChatHistoryRefs:           historyRefs,
						ParticipantContextHistory: row.ParticipantContextHistory,
						ParticipantJoinedAt:       row.ParticipantJoinedAt,
						InternalTools:             internalTools,
					}
					return nil
				}
				if !json.Valid(variables) || !json.Valid(versionDetails) ||
					!json.Valid(chatHistory) || !json.Valid(internalTools) {
					return agentexecutionapp.UnsupportedCurrentAgentStart(
						"the resolved turn carries a malformed JSON projection")
				}
				// FU-244, PLAN §8.8: the shared composition rule first (typed,
				// readable), then the row checks of the nesting walk.
				if err := checkStartComposition(ctx, tx, schema(request.ProjectID.String()), pgID[objectids.ApplicationID](row.ApplicationID), pgID[objectids.ApplicationVersionID](row.ApplicationVersionID)); err != nil {
					return err
				}
				if validationErr := validateCurrentApplicationRows(
					ctx,
					nesting,
					pgID[objectids.ApplicationVersionID](row.ApplicationVersionID),
				); validationErr != nil {
					if contextErr := ctx.Err(); contextErr != nil {
						return contextErr
					}
					if errors.Is(validationErr, errCurrentApplicationCompositionBound) {
						return applicationcomposition.ErrAtStart
					}
					if errors.Is(validationErr, errInvalidCurrentApplicationNesting) {
						return agentexecutionapp.UnsupportedStartRefused(agentexecutionapp.RefusalStartNestedInvalid)
					}
					return fmt.Errorf("validate current application nesting: %w", validationErr)
				}
				var release *agentexecutionapp.ReleaseRun
				switch {
				case repository.releases:
					run, releaseDetails, releaseErr := resolveRunRelease(
						ctx, tx, func() objectids.ProjectID { return repository.catalogueProjectID },
						request.ProjectID, pgID[objectids.ApplicationID](row.ApplicationID), pgID[objectids.ApplicationVersionID](row.ApplicationVersionID),
						versionDetails, request.ReleaseID,
					)
					if releaseErr != nil {
						return releaseErr
					}
					release = run
					if releaseDetails != nil {
						versionDetails = json.RawMessage(releaseDetails)
					}
				case request.ReleaseID.Valid():
					return agentrelease.ErrNotFound
				}
				// #3535: the conversation's toolkit participants join the
				// version's tools before the source is captured, so a
				// continuation restores the toolkits the turn ran with.
				versionDetails, queryErr = withParticipantToolkits(versionDetails, participantTools)
				if queryErr != nil {
					return queryErr
				}
				// #3580: and the person's model choice, before the capture
				// too, so a changed choice is a different captured source.
				versionDetails, queryErr = withParticipantModel(versionDetails, participantModel)
				if queryErr != nil {
					return queryErr
				}
				sourceVersionDetails := bytes.Clone(versionDetails)
				versionDetails, queryErr = materializeCurrentApplicationVersionNestedSkills(
					ctx,
					nesting,
					versionDetails,
				)
				if queryErr != nil {
					if contextErr := ctx.Err(); contextErr != nil {
						return contextErr
					}
					if errors.Is(queryErr, errInvalidCurrentApplicationNesting) {
						return agentexecutionapp.UnsupportedStartRefused(agentexecutionapp.RefusalStartNestedInvalid)
					}
					return fmt.Errorf("materialize current nested skills: %w", queryErr)
				}
				target = agentexecutionapp.CurrentApplicationTarget{
					ApplicationID:             pgID[objectids.ApplicationID](row.ApplicationID),
					ApplicationVersionID:      pgID[objectids.ApplicationVersionID](row.ApplicationVersionID),
					Variables:                 variables,
					VersionDetails:            versionDetails,
					SourceVersionDetails:      sourceVersionDetails,
					ChatHistory:               chatHistory,
					ChatHistoryRefs:           historyRefs,
					InternalTools:             internalTools,
					Release:                   release,
					ParticipantContextHistory: row.ParticipantContextHistory,
					ParticipantJoinedAt:       row.ParticipantJoinedAt,
				}
				// ADR-0073: the toolkits the author keeps ready, in the order of
				// the agent page. A release run takes them from the release,
				// which froze them in its pins: the rows of the version can be
				// edited again after an unpublish, and a run rolled back to an
				// older release executes another version's definition. A run
				// of the version as it stands reads its rows.
				var keepReady []string
				var keepErr error
				if release != nil {
					keepReady, keepErr = readToolkitNames(ctx, tx, schema(request.ProjectID.String()), release.KeepReadyToolkits)
				} else {
					keepReady, keepErr = readKeepReadyToolkits(ctx, tx, schema(request.ProjectID.String()), target.ApplicationVersionID)
				}
				if keepErr != nil {
					return keepErr
				}
				target.KeepReadyToolkits = keepReady
				return nil
			},
		); err != nil {
			return err
		}
		if catalogue.versionID.IsZero() {
			return nil
		}
		versionDetails, sourceVersionDetails, err := repository.resolveCatalogueApplicationSourceAndRuntime(ctx, catalogue)
		if err != nil {
			return err
		}
		// #3535: the conversation's toolkits are rows of the CALLER's project,
		// so they join a catalogue version too (its own tools are refused by
		// currentCatalogueVersionAdmissible); the freeze resolves them there.
		if versionDetails, err = withParticipantToolkits(versionDetails, catalogue.participantTools); err != nil {
			return err
		}
		if sourceVersionDetails, err = withParticipantToolkits(sourceVersionDetails, catalogue.participantTools); err != nil {
			return err
		}
		// #3580: the model the person picked for this published agent.
		if versionDetails, err = withParticipantModel(versionDetails, catalogue.participantModel); err != nil {
			return err
		}
		if sourceVersionDetails, err = withParticipantModel(sourceVersionDetails, catalogue.participantModel); err != nil {
			return err
		}
		target.VersionDetails = versionDetails
		target.SourceVersionDetails = sourceVersionDetails
		return nil
	}
	var supersede func() (bool, error)
	if request.UnattendedContinuation == nil && request.FloorTurn == nil && !request.Heartbeat &&
		!request.TriggerOrigin.Automated() {
		supersede = func() (bool, error) {
			return repository.stopAutomaticContinuation(ctx, request.ProjectID, request.ConversationUUID, request.ActorUserID)
		}
	}
	if err := repository.resolveAfterCurrentResponseSettles(
		ctx, request.ProjectID, conversationUUID, resolve, supersede,
	); err != nil {
		return agentexecutionapp.CurrentApplicationTarget{}, err
	}
	target.CloudWorkspace = cloudWorkspace
	target.DelegatedChild = delegatedChild
	return target, nil
}

// currentCatalogueApplicationReference names the version a turn must read out
// of the PUBLIC (catalogue) project's schema rather than its own. A zero
// versionID means the turn is an ordinary same-project one and no second read
// is due.
type currentCatalogueApplicationReference struct {
	applicationID objectids.ApplicationID
	versionID     objectids.ApplicationVersionID
	// participantTools are the conversation's toolkit participants (#3535),
	// added to the catalogue version once it is read.
	participantTools json.RawMessage
	// participantModel is the person's model choice for this agent in this
	// conversation (#3580), applied to the published version.
	participantModel json.RawMessage
}

// currentPublishedVersionStatus is the one `application_versions.status` value
// a conversation in another project may address.
//
// The vocabulary is the publish plane's: `draft` is an author's working copy,
// `published` is what Publish clones and what the catalogue twin is written as,
// `embedded` is the marker a sub-agent clone carries
// (internal/api/v2/eliteacore/handler.go, catalog_mirror.go). Only `published`
// was ever offered to another project, so only `published` is admitted; a
// moderator's draft sitting in the catalogue schema is refused exactly like a
// private agent in a stranger's project.
const currentPublishedVersionStatus = "published"

// resolveCatalogueApplicationVersion reads one PUBLISHED version out of the
// catalogue project's own tenant schema, for a conversation that lives
// somewhere else.
//
// WHY A SECOND READ AT ALL. `application_versions` is a per-project table.
// ResolveCurrentApplicationTurn runs inside the conversation's schema and can
// only see that project's rows, so the version of an agent published in the
// catalogue is not reachable from there at any price — the turn query's LEFT
// JOIN misses it by construction. Everything the TURN is made of (the
// conversation, its participants, its history) stays in the conversation's
// project; only the agent's definition comes from the catalogue.
//
// WHAT STAYS WITH THE CALLER. The execution, its claim, its budget and its
// `X-SECRET` are the CALLER's project's, unchanged: the turn is billed and
// authorised where it is held. The model is the exception the publish plane
// already arranged — a publishable version must name a SHARED model, whose
// `model_project_id` is the catalogue project, and both the published clone and
// the catalogue twin copy `llm_settings` verbatim
// (internal/api/v2/eliteacore/handler.go, catalog_mirror.go). The freeze then
// resolves that model through the shared-model catalogue, so a published agent
// answers with the catalogue's model while the turn is still the caller's.
//
// WHAT IS NOT CROSS-PROJECT YET, AND WHAT IT WOULD TAKE. Only the SEND path.
// The two statements a send runs — ResolveCurrentApplicationTurn and
// InsertCurrentApplicationTurn — both admit the catalogue participant. The
// eight statements behind REGENERATE, CONTINUE, the two resumes and the reset
// (ResolveCurrentRegeneration, ResolveCurrentContinuation,
// ResolveCurrentOutputLimitContinuation, ResolveCurrentAuthorizationContinuation,
// ResumeCurrentAgentOutputLimit, ResumeCurrentAgentHITL,
// ResumeCurrentAgentAuthorization, ResetCurrentAgentResponse) still compare the
// response author's `entity_meta.project_id` against the request's project
// alone, so those actions on a catalogue participant's answer are refused with
// the same 422 the send used to give. That is fail-closed and visible, not a
// wrong answer: nothing is written and nothing is billed. Closing it is the
// same two edits per statement made here — the project disjunct, and for the
// five that join `application_versions`, the LEFT JOIN with its identity
// comparisons restated — and it needs its own tests, because none of those
// paths is exercised by the send journey.
// Preserve the existing runtime-only helper and its default behavior.
func (repository *CurrentAgentStartRepository) resolveCatalogueApplicationVersion(ctx context.Context, reference currentCatalogueApplicationReference) (json.RawMessage, error) {
	runtime, _, err := repository.resolveCatalogueApplicationSourceAndRuntime(ctx, reference)
	return runtime, err
}

func (repository *CurrentAgentStartRepository) resolveCatalogueApplicationSourceAndRuntime(
	ctx context.Context,
	reference currentCatalogueApplicationReference,
) (json.RawMessage, json.RawMessage, error) {
	if repository == nil || repository.projects == nil ||
		!repository.catalogueProjectID.Valid() ||
		!reference.applicationID.Valid() || !reference.versionID.Valid() {
		return nil, nil, agentexecutionapp.UnsupportedStartRefused(agentexecutionapp.RefusalCatalogueUnavailable)
	}
	var versionDetails, sourceVersionDetails json.RawMessage
	var publisher cataloguePublisher
	err := repository.projects.WithinProjectTx(
		ctx,
		repository.catalogueProjectID,
		pgx.TxOptions{IsoLevel: pgx.ReadCommitted, AccessMode: pgx.ReadOnly},
		func(tx sqlExecutor) error {
			queries, ok := tx.(currentApplicationVersionQuerier)
			if !ok {
				return errors.New("current application version query is unavailable")
			}
			nesting, ok := tx.(currentApplicationNestingQuerier)
			if !ok {
				return errors.New("current application nesting query is unavailable")
			}
			row, queryErr := queries.ResolveCurrentApplicationVersionDetails(
				ctx,
				sqlcgen.ResolveCurrentApplicationVersionDetailsParams{
					ApplicationVersionID: reference.versionID,
					ApplicationID:        reference.applicationID,
				},
			)
			if errors.Is(queryErr, pgx.ErrNoRows) {
				return agentexecutionapp.UnsupportedCurrentAgentStart(
					"the catalogue project holds no application version with the id pair the " +
						"participant names")
			}
			if queryErr != nil {
				return fmt.Errorf("resolve catalogue application version details: %w", queryErr)
			}
			details := json.RawMessage(row.ApplicationVersionDetailsJson)
			if row.ApplicationID != reference.applicationID ||
				row.ApplicationVersionID != reference.versionID ||
				!json.Valid(details) {
				return agentexecutionapp.UnsupportedCurrentAgentStart(
					"the catalogue version read back does not match the pair that was asked for")
			}
			if err := currentCatalogueVersionAdmissible(details); err != nil {
				return err
			}
			// FU-244: one composition rule for every start path; then the row
			// checks of the nesting walk, as for a same-project start.
			if err := checkStartComposition(ctx, tx,
				schema(repository.catalogueProjectID.String()),
				reference.applicationID, reference.versionID); err != nil {
				return err
			}
			if validationErr := validateCurrentApplicationRows(
				ctx,
				nesting,
				reference.versionID,
			); validationErr != nil {
				if contextErr := ctx.Err(); contextErr != nil {
					return contextErr
				}
				if errors.Is(validationErr, errCurrentApplicationCompositionBound) {
					return applicationcomposition.ErrAtStart
				}
				if errors.Is(validationErr, errInvalidCurrentApplicationNesting) {
					return agentexecutionapp.UnsupportedStartRefused(agentexecutionapp.RefusalStartNestedInvalid)
				}
				return fmt.Errorf("validate catalogue application nesting: %w", validationErr)
			}
			sourceVersionDetails = bytes.Clone(details)
			materialized, materializeErr := materializeCurrentApplicationVersionNestedSkills(
				ctx,
				nesting,
				details,
			)
			if materializeErr != nil {
				if contextErr := ctx.Err(); contextErr != nil {
					return contextErr
				}
				if errors.Is(materializeErr, errInvalidCurrentApplicationNesting) {
					return agentexecutionapp.UnsupportedStartRefused(agentexecutionapp.RefusalStartNestedInvalid)
				}
				return fmt.Errorf("materialize catalogue nested skills: %w", materializeErr)
			}
			versionDetails = materialized
			// #3757: where the twin came from, for the skills it holds none of.
			var originErr error
			publisher, originErr = cataloguePublisherOf(ctx, tx, reference.applicationID, reference.versionID)
			return originErr
		},
	)
	if err != nil {
		return nil, nil, err
	}
	// #3757: the twin holds no skills; the publisher's clone does. Read in its
	// own transaction, after the catalogue one has closed.
	skills, err := repository.readCataloguePublishedSkills(ctx, publisher)
	if err != nil {
		return nil, nil, err
	}
	if skills != nil {
		if versionDetails, err = setVersionSkills(versionDetails, skills); err != nil {
			return nil, nil, err
		}
		// The captured source holds them too, so a replay sees the same document. The flag in them is
		// only ever read by the freeze of THIS run's runtime copy; it is never an authority taken from a store.
		if sourceVersionDetails, err = setVersionSkills(sourceVersionDetails, skills); err != nil {
			return nil, nil, err
		}
	}
	return versionDetails, sourceVersionDetails, nil
}

// currentCatalogueVersionAdmissible applies the two rules that only apply to a
// version borrowed from another project.
//
// STATUS. Only `published` crosses a project line. The turn query admitted the
// participant on its project alone, because status lives on a row that schema
// cannot see; this is where the other half of the rule is enforced.
//
// TOOLS. A catalogue version must carry none, and this refuses rather than
// silently drops. Every id in a `tools` entry — the toolkit row, the credential
// reference inside its settings, a nested agent's application/version pair —
// names a row in the CATALOGUE project's schema, while the freeze that runs
// next resolves toolkit settings and credentials in the CALLER's project
// (internal/application/agentexecution/tools.go) and the nested-version route
// reads the claim's project (internal/infra/storage/runtime_application_version.go).
// Carrying such an entry across would resolve one project's id against another
// project's tables, which is a wrong answer or a leak, never a correct run.
//
// It is not a hypothetical guard on a shape that cannot occur: it is the shape
// the catalogue twin already has. `mirrorPublishedVersion` deliberately copies
// no `entity_tool_mapping` or `entity_skill_mapping` row
// (internal/api/v2/eliteacore/catalog_mirror.go), so a twin's `tools` is `[]`
// and this refusal never fires for one. It fires if that ever changes, instead
// of the change quietly reaching across schemas.
func currentCatalogueVersionAdmissible(details json.RawMessage) error {
	var version struct {
		Status string            `json:"status"`
		Tools  []json.RawMessage `json:"tools"`
		Meta   struct {
			InternalTools []any `json:"internal_tools"`
		} `json:"meta"`
	}
	if err := json.Unmarshal(details, &version); err != nil {
		return agentexecutionapp.UnsupportedCurrentAgentStart(
			"the catalogue version details are not a readable version document")
	}
	if version.Status != currentPublishedVersionStatus {
		return agentexecutionapp.UnsupportedCurrentAgentStart(
			"the version the participant names in the catalogue project is not published; " +
				"only a published version may be chatted with from another project")
	}
	if len(version.Tools) != 0 {
		return agentexecutionapp.UnsupportedCurrentAgentStart(
			"the catalogue version carries toolkit or sub-agent references, whose ids belong to " +
				"the catalogue project; they cannot be resolved in the project this turn runs in")
	}
	for _, entry := range version.Meta.InternalTools {
		name, isString := entry.(string)
		if !isString || !currentAuthorableInternalTools[name] {
			return agentexecutionapp.UnsupportedCurrentAgentStart(
				"the catalogue version names an internal tool this platform does not serve")
		}
	}
	return nil
}

// currentAuthorableInternalTools is the platform's authorable internal-tool
// catalogue, restated for the ONE version read that SQL cannot gate.
//
// Both turn statements carry this list against
// `application_version.meta -> 'internal_tools'`
// (internal/db/queries/agent_chat.sql). Neither can apply it to a catalogue
// version: the row is in another schema, so their join misses it and the clause
// is vacuously true. Applying it here keeps a published agent held to the same
// admission as a local one, on the document actually read.
//
// It must stay equal to the list in that file. A name added there and not here
// refuses a published agent the product can run; a name added here and not
// there admits one it cannot.
var currentAuthorableInternalTools = map[string]bool{
	"ask_user": true, "attachments": true, "data_analysis": true,
	"image_generation": true, "internal_mcp": true, "lazy_tools_mode": true,
	"planner": true, "project_context_builder": true, "pyodide": true,
	"skills_builder": true, "subagents": true, "swarm": true, "web_search": true,
}

func (repository *CurrentAgentStartRepository) ResolveCurrentAdhoc(
	ctx context.Context,
	request agentexecutionapp.CurrentAdhocStartRequest,
) (agentexecutionapp.CurrentAdhocTarget, error) {
	if err := request.Validate(); err != nil {
		return agentexecutionapp.CurrentAdhocTarget{}, agentexecutionapp.ErrInvalidCurrentAgentStart
	}
	projectID, projectIDValid := currentAgentDatabaseID(request.ProjectID)
	if !projectIDValid {
		return agentexecutionapp.CurrentAdhocTarget{}, agentexecutionapp.ErrInvalidCurrentAgentStart
	}
	conversationUUID, err := currentConversationID(request.ConversationUUID)
	if err != nil {
		return agentexecutionapp.CurrentAdhocTarget{}, agentexecutionapp.ErrInvalidCurrentAgentStart
	}
	questionID, err := currentPGUUID(request.QuestionID)
	if err != nil {
		return agentexecutionapp.CurrentAdhocTarget{}, agentexecutionapp.ErrInvalidCurrentAgentStart
	}
	var (
		target         agentexecutionapp.CurrentAdhocTarget
		cloudWorkspace bool
	)
	resolve := func() error {
		target = agentexecutionapp.CurrentAdhocTarget{}
		cloudWorkspace = false
		return repository.projects.WithinProjectTx(
			ctx,
			request.ProjectID,
			pgx.TxOptions{IsoLevel: pgx.ReadCommitted, AccessMode: pgx.ReadOnly},
			func(tx sqlExecutor) error {
				handedOff, err := refuseLocalWorkThreadOrSend(ctx, tx, request.ProjectID, conversationUUID,
					repository.cloudExecutor, request.HandoffCompletion)
				if err != nil {
					return err
				}
				cloudWorkspace = handedOff
				queries, ok := tx.(currentAdhocStartQuerier)
				if !ok {
					return errors.New("current agent start query is unavailable")
				}
				nesting, ok := tx.(currentApplicationNestingQuerier)
				if !ok {
					return errors.New("current application nesting query is unavailable")
				}
				if request.TargetParticipantID.IsZero() && !request.OrchestratorEnabled && !request.OrchestratorExplicitlyDisabled {
					// ADR-0050 phase 0 (issue 1602): no target names the
					// conversation's plain model only when no more than one
					// agent sits in it. With several agents the person wrote
					// to the agents, and answering from the model would be a
					// silent misroute.
					agents, countErr := queries.CountConversationAgentParticipants(ctx, objectids.PG(conversationUUID))
					if countErr != nil {
						return fmt.Errorf("count conversation agent participants: %w", countErr)
					}
					if agents > 1 {
						return agentexecutionapp.ErrAgentTargetRequired
					}
				}
				row, queryErr := queries.ResolveCurrentAdhocTurn(
					ctx,
					sqlcgen.ResolveCurrentAdhocTurnParams{
						ActorUserID: objectids.PG(request.ActorUserID), TargetParticipantID: objectids.PG(request.TargetParticipantID),
						ProjectID: objectids.PG(projectID), QuestionID: questionID, ConversationID: conversationUUID,
					},
				)
				if errors.Is(queryErr, pgx.ErrNoRows) {
					return diagnoseAdhocNoRow(
						ctx, tx, objectids.PG(conversationUUID), request.ActorUserID,
						request.TargetParticipantID, projectID, questionID,
					)
				}
				if queryErr != nil {
					return fmt.Errorf("resolve current ad-hoc turn: %w", queryErr)
				}
				llmSettings := json.RawMessage(row.LlmSettingsJson)
				tools := json.RawMessage(row.ToolsJson)
				chatHistory := json.RawMessage(row.ChatHistoryJson)
				historyRefs, refsErr := agentexecutionapp.DecodeChatHistoryRefs(chatHistory, json.RawMessage(row.ChatHistoryRefsJson))
				if refsErr != nil {
					return agentexecutionapp.UnsupportedStartRefused(agentexecutionapp.RefusalHistoryInvalid)
				}
				conversationMeta := json.RawMessage(row.ConversationMetaJson)
				if row.TargetParticipantID.IsZero() ||
					(request.TargetParticipantID.Valid() && row.TargetParticipantID != request.TargetParticipantID) ||
					!json.Valid(llmSettings) || !json.Valid(tools) || !json.Valid(chatHistory) ||
					!json.Valid(conversationMeta) {
					return agentexecutionapp.UnsupportedStartRefused(agentexecutionapp.RefusalTargetInvalid)
				}
				tools, queryErr = filterCurrentAdhocApplicationNesting(
					ctx, nesting,
					newCompositionSource(tx, schema(request.ProjectID.String())),
					tools,
				)
				if queryErr != nil {
					if contextErr := ctx.Err(); contextErr != nil {
						return contextErr
					}
					if errors.Is(queryErr, errInvalidCurrentApplicationNesting) {
						return agentexecutionapp.UnsupportedStartRefused(agentexecutionapp.RefusalStartNestedInvalid)
					}
					return fmt.Errorf("validate current ad-hoc application nesting: %w", queryErr)
				}
				target = agentexecutionapp.CurrentAdhocTarget{
					TargetParticipantID: row.TargetParticipantID,
					LLMSettings:         llmSettings, Instructions: row.Instructions,
					Tools: tools, ChatHistory: chatHistory, ChatHistoryRefs: historyRefs, ConversationMeta: conversationMeta,
					ParticipantJoinedAt: row.ParticipantJoinedAt,
				}
				return nil
			},
		)
	}
	var supersede func() (bool, error)
	if request.UnattendedContinuation == nil && !request.TriggerOrigin.Automated() {
		supersede = func() (bool, error) {
			return repository.stopAutomaticContinuation(ctx, request.ProjectID, request.ConversationUUID, request.ActorUserID)
		}
	}
	if err := repository.resolveAfterCurrentResponseSettles(
		ctx, request.ProjectID, conversationUUID, resolve, supersede,
	); err != nil {
		return agentexecutionapp.CurrentAdhocTarget{}, err
	}
	target.CloudWorkspace = cloudWorkspace
	return target, nil
}

func (repository *CurrentAgentStartRepository) ResolveCurrentRegeneration(
	ctx context.Context,
	request agentexecutionapp.CurrentRegenerationResolveRequest,
) (agentexecutionapp.CurrentRegenerationTarget, error) {
	if err := request.Validate(); err != nil {
		return agentexecutionapp.CurrentRegenerationTarget{}, agentexecutionapp.ErrInvalidCurrentAgentStart
	}
	projectID, projectIDValid := currentAgentDatabaseID(request.ProjectID)
	if !projectIDValid {
		return agentexecutionapp.CurrentRegenerationTarget{}, agentexecutionapp.ErrInvalidCurrentAgentStart
	}
	responseMessageID, err := currentPGUUID(request.ResponseMessageID)
	if err != nil {
		return agentexecutionapp.CurrentRegenerationTarget{}, agentexecutionapp.ErrInvalidCurrentAgentStart
	}
	var target agentexecutionapp.CurrentRegenerationTarget
	err = repository.projects.WithinProjectTx(
		ctx,
		request.ProjectID,
		pgx.TxOptions{IsoLevel: pgx.ReadCommitted, AccessMode: pgx.ReadOnly},
		func(tx sqlExecutor) error {
			queries, ok := tx.(currentRegenerationQuerier)
			if !ok {
				return errors.New("current agent regeneration query is unavailable")
			}
			row, queryErr := queries.ResolveCurrentRegeneration(
				ctx,
				sqlcgen.ResolveCurrentRegenerationParams{
					ActorUserID: objectids.PG(request.ActorUserID), ProjectID: objectids.PG(projectID),
					ResponseMessageID: responseMessageID,
				},
			)
			if errors.Is(queryErr, pgx.ErrNoRows) {
				return diagnoseRegenerationNoRow(
					ctx, tx, responseMessageID, request.ActorUserID, projectID,
				)
			}
			if queryErr != nil {
				return fmt.Errorf("resolve current agent regeneration: %w", queryErr)
			}
			// The conversation is known only from the response row: the
			// regenerate route names a message, not a conversation.
			handedOff, err := refuseLocalWorkThread(ctx, tx, request.ProjectID, row.ConversationID, repository.cloudExecutor)
			if err != nil {
				return err
			}
			// A handed-off thread (ADR-0034 decision 7): a turn the desktop ran
			// is not regenerated in the cloud, and only the newest cloud turn
			// is, because only its commit can be rewound.
			if handedOff {
				if checker, ok := tx.(cloudRegenerationQuerier); ok {
					executedBy, newest, err := checker.CloudRegenerationCheck(ctx, responseMessageID)
					if err != nil {
						return fmt.Errorf("read regenerated response: %w", err)
					}
					if executedBy == localTurnExecutedByDesktop {
						return agentexecutionapp.ErrLocalWorkTurn
					}
					if !newest {
						return agentexecutionapp.ErrCloudTurnNotNewest
					}
				}
			}
			if row.ResponseIsStreaming {
				return agentexecutionapp.ErrCurrentAgentRegenerationStillFinalizing
			}
			if row.OtherTurnInFlight {
				return agentexecutionapp.ErrConversationTurnInFlight
			}
			target = agentexecutionapp.CurrentRegenerationTarget{
				Kind:                agentexecutionapp.CurrentRegenerationKind(row.RegenerationKind),
				ConversationUUID:    row.ConversationID.String(),
				TargetParticipantID: row.TargetParticipantID,
				QuestionID:          row.QuestionID.String(), UserInput: row.UserInput,
				QuestionIsOwn: row.QuestionIsOwn, ThreadID: row.ThreadID,
			}
			if err := target.Validate(); err != nil {
				return agentexecutionapp.ErrUnsupportedCurrentAgentStart
			}
			return nil
		},
	)
	if err != nil {
		return agentexecutionapp.CurrentRegenerationTarget{}, err
	}
	return target, nil
}

func (repository *CurrentAgentStartRepository) ResolveCurrentContinuation(
	ctx context.Context,
	request agentexecutionapp.CurrentContinuationResolveRequest,
) (agentexecutionapp.CurrentContinuationTarget, error) {
	if err := request.Validate(); err != nil {
		return agentexecutionapp.CurrentContinuationTarget{}, agentexecutionapp.ErrInvalidCurrentAgentStart
	}
	projectID, projectIDValid := currentAgentDatabaseID(request.ProjectID)
	if !projectIDValid {
		return agentexecutionapp.CurrentContinuationTarget{}, agentexecutionapp.ErrInvalidCurrentAgentStart
	}
	conversationUUID, err := currentConversationID(request.ConversationUUID)
	if err != nil {
		return agentexecutionapp.CurrentContinuationTarget{}, agentexecutionapp.ErrInvalidCurrentAgentStart
	}
	responseMessageID, err := currentPGUUID(request.ResponseMessageID)
	if err != nil {
		return agentexecutionapp.CurrentContinuationTarget{}, agentexecutionapp.ErrInvalidCurrentAgentStart
	}
	var target agentexecutionapp.CurrentContinuationTarget
	err = repository.projects.WithinProjectTx(
		ctx,
		request.ProjectID,
		pgx.TxOptions{IsoLevel: pgx.ReadCommitted, AccessMode: pgx.ReadOnly},
		func(tx sqlExecutor) error {
			if _, err := refuseLocalWorkThread(ctx, tx, request.ProjectID, conversationUUID, repository.cloudExecutor); err != nil {
				return err
			}
			if request.Kind == agentexecutionapp.CurrentContinuationStatic {
				queries, ok := tx.(currentStaticContinuationQuerier)
				if !ok {
					return errors.New("current static continuation query is unavailable")
				}
				if request.StaticTools {
					row, queryErr := queries.ResolveCurrentStaticToolContinuation(ctx, sqlcgen.ResolveCurrentStaticToolContinuationParams{ActorUserID: objectids.PG(request.ActorUserID), ProjectID: projectID, ConversationID: conversationUUID, ResponseMessageID: responseMessageID})
					if errors.Is(queryErr, pgx.ErrNoRows) {
						return agentexecutionapp.ErrUnsupportedCurrentAgentStart
					}
					if queryErr != nil {
						return fmt.Errorf("resolve current static tool continuation: %w", queryErr)
					}
					inventory, err := agentexecutionapp.ParseCurrentStaticToolInventory([]byte(row.StaticToolsJson))
					if err != nil {
						return err
					}
					tools, err := agentexecutionapp.DecodeCurrentStaticToolInput(row.ContentBytes, row.ContentDigest, *inventory, request.ConversationUUID, row.ExecutionGeneration, row.ThreadID)
					if err != nil {
						return err
					}
					target = agentexecutionapp.CurrentContinuationTarget{ContinuationKind: agentexecutionapp.CurrentContinuationStatic, Kind: agentexecutionapp.CurrentRegenerationApplication, TargetParticipantID: row.TargetParticipantID, QuestionID: row.QuestionID.String(), UserInput: row.UserInput, ThreadID: row.ThreadID, ExecutionGeneration: row.ExecutionGeneration, PipelineStaticTools: tools}
					if row.ConversationID.String() != request.ConversationUUID || target.Validate() != nil {
						return agentexecutionapp.ErrUnsupportedCurrentAgentStart
					}
					return nil
				}
				row, queryErr := queries.ResolveCurrentStaticContinuation(ctx, sqlcgen.ResolveCurrentStaticContinuationParams{
					ActorUserID: objectids.PG(request.ActorUserID), ProjectID: projectID, ConversationID: conversationUUID, ResponseMessageID: responseMessageID,
				})
				if errors.Is(queryErr, pgx.ErrNoRows) {
					return agentexecutionapp.UnsupportedStartRefused(agentexecutionapp.RefusalNoTurnRow)
				}
				if queryErr != nil {
					return fmt.Errorf("resolve current static continuation: %w", queryErr)
				}
				proof, proofErr := agentexecutionapp.ParseCurrentPipelineStaticProof([]byte(row.StaticPauseJson), row.ThreadID)
				if proofErr != nil {
					return proofErr
				}
				pause, pauseErr := agentexecutionapp.DecodeCurrentStaticInput(row.ContentBytes, row.ContentDigest, *proof, request.ConversationUUID, row.ExecutionGeneration, row.ThreadID)
				if pauseErr != nil {
					return pauseErr
				}
				target = agentexecutionapp.CurrentContinuationTarget{
					ContinuationKind: agentexecutionapp.CurrentContinuationStatic, Kind: agentexecutionapp.CurrentRegenerationApplication,
					TargetParticipantID: row.TargetParticipantID, QuestionID: row.QuestionID.String(),
					UserInput: row.UserInput, ThreadID: row.ThreadID, ExecutionGeneration: row.ExecutionGeneration, PipelineStaticPause: pause,
				}
				if row.ConversationID.String() != request.ConversationUUID || target.Validate() != nil {
					return agentexecutionapp.ErrUnsupportedCurrentAgentStart
				}
				return nil
			}
			queries, ok := tx.(currentContinuationQuerier)
			if !ok {
				return errors.New("current agent continuation query is unavailable")
			}
			if request.Kind == agentexecutionapp.CurrentContinuationOutputLimit {
				row, queryErr := queries.ResolveCurrentOutputLimitContinuation(
					ctx,
					sqlcgen.ResolveCurrentOutputLimitContinuationParams{
						ActorUserID: objectids.PG(request.ActorUserID), ProjectID: objectids.PG(projectID),
						ConversationID: conversationUUID, ResponseMessageID: responseMessageID,
					},
				)
				if errors.Is(queryErr, pgx.ErrNoRows) {
					return agentexecutionapp.ErrCurrentAgentOutputLimitAlreadyResolved
				}
				if queryErr != nil {
					return fmt.Errorf("resolve current agent output-limit continuation: %w", queryErr)
				}
				target = agentexecutionapp.CurrentContinuationTarget{
					ContinuationKind:    agentexecutionapp.CurrentContinuationOutputLimit,
					Kind:                agentexecutionapp.CurrentRegenerationKind(row.ContinuationKind),
					TargetParticipantID: row.TargetParticipantID,
					QuestionID:          row.QuestionID.String(),
					UserInput:           row.UserInput,
					ThreadID:            row.ThreadID,
					ExecutionGeneration: row.ExecutionGeneration,
					TruncatedContent:    row.TruncatedContent,
					OutputLimitSequence: int64(row.OutputLimitSequence),
				}
				if row.ConversationID.String() != request.ConversationUUID ||
					target.Validate() != nil {
					return agentexecutionapp.ErrUnsupportedCurrentAgentStart
				}
				return nil
			}
			if request.Kind == agentexecutionapp.CurrentContinuationAuthorization {
				row, queryErr := queries.ResolveCurrentAuthorizationContinuation(
					ctx,
					sqlcgen.ResolveCurrentAuthorizationContinuationParams{
						ActorUserID: objectids.PG(request.ActorUserID), ProjectID: objectids.PG(projectID),
						ConversationID: conversationUUID, ResponseMessageID: responseMessageID,
						AuthorizationRequestID: request.AuthorizationID,
					},
				)
				if errors.Is(queryErr, pgx.ErrNoRows) {
					return agentexecutionapp.ErrCurrentAgentAuthorizationAlreadyResolved
				}
				if queryErr != nil {
					return fmt.Errorf("resolve current agent authorization continuation: %w", queryErr)
				}
				var authorizationRequests []struct {
					InterruptID string `json:"interrupt_id"`
					ToolRunID   string `json:"tool_run_id"`
					ToolCallID  string `json:"tool_call_id"`
				}
				if json.Unmarshal([]byte(row.AuthorizationRequestsJson), &authorizationRequests) != nil ||
					len(authorizationRequests) == 0 || len(authorizationRequests) > 16 {
					return agentexecutionapp.ErrUnsupportedCurrentAgentStart
				}
				targetRequests := make([]agentexecutionapp.CurrentAuthorizationRequest, 0, len(authorizationRequests))
				seen := make(map[string]struct{}, len(authorizationRequests))
				for _, authorizationRequest := range authorizationRequests {
					requestID := authorizationRequest.InterruptID
					if requestID == "" {
						requestID = authorizationRequest.ToolRunID
					}
					if requestID == "" {
						requestID = authorizationRequest.ToolCallID
					}
					if requestID == "" {
						return agentexecutionapp.ErrUnsupportedCurrentAgentStart
					}
					if _, duplicate := seen[requestID]; duplicate {
						return agentexecutionapp.ErrUnsupportedCurrentAgentStart
					}
					seen[requestID] = struct{}{}
					targetRequests = append(targetRequests, agentexecutionapp.CurrentAuthorizationRequest{
						InterruptID: requestID, ToolCallID: authorizationRequest.ToolCallID,
						AvailableActions: []string{"authorize", "skip"},
					})
				}
				if request.AuthorizationID != "" &&
					(len(targetRequests) != 1 || targetRequests[0].InterruptID != request.AuthorizationID) {
					return agentexecutionapp.ErrUnsupportedCurrentAgentStart
				}
				target = agentexecutionapp.CurrentContinuationTarget{
					ContinuationKind:      agentexecutionapp.CurrentContinuationAuthorization,
					Kind:                  agentexecutionapp.CurrentRegenerationKind(row.ContinuationKind),
					TargetParticipantID:   row.TargetParticipantID,
					QuestionID:            row.QuestionID.String(),
					UserInput:             row.UserInput,
					ThreadID:              row.ThreadID,
					ExecutionGeneration:   row.ExecutionGeneration,
					AuthorizationRequests: targetRequests,
				}
				if request.AuthorizationID != "" {
					target.InterruptID = targetRequests[0].InterruptID
					target.ToolCallID = targetRequests[0].ToolCallID
					target.AvailableActions = append([]string(nil), targetRequests[0].AvailableActions...)
				}
				if row.ConversationID.String() != request.ConversationUUID ||
					target.Validate() != nil {
					return agentexecutionapp.ErrUnsupportedCurrentAgentStart
				}
				return nil
			}
			row, queryErr := queries.ResolveCurrentContinuation(
				ctx,
				sqlcgen.ResolveCurrentContinuationParams{
					ActorUserID: objectids.PG(request.ActorUserID), ProjectID: objectids.PG(projectID),
					ConversationID: conversationUUID, ResponseMessageID: responseMessageID,
				},
			)
			if errors.Is(queryErr, pgx.ErrNoRows) {
				return agentexecutionapp.ErrCurrentAgentHITLAlreadyResolved
			}
			if queryErr != nil {
				return fmt.Errorf("resolve current agent continuation: %w", queryErr)
			}
			type persistedHITLInterrupt struct {
				InterruptID      string   `json:"interrupt_id"`
				AvailableActions []string `json:"available_actions"`
			}
			var interrupt persistedHITLInterrupt
			var interrupts []persistedHITLInterrupt
			var rawInterrupt map[string]any
			var rawInterrupts []map[string]any
			if json.Unmarshal([]byte(row.HitlInterruptJson), &interrupt) != nil ||
				json.Unmarshal([]byte(row.HitlInterruptsJson), &interrupts) != nil ||
				json.Unmarshal([]byte(row.HitlInterruptJson), &rawInterrupt) != nil ||
				json.Unmarshal([]byte(row.HitlInterruptsJson), &rawInterrupts) != nil ||
				len(interrupts) == 0 || len(interrupts) > 16 || len(rawInterrupts) != len(interrupts) ||
				!reflect.DeepEqual(rawInterrupt, rawInterrupts[0]) {
				return agentexecutionapp.ErrUnsupportedCurrentAgentStart
			}
			targetInterrupts := make([]agentexecutionapp.CurrentHITLInterrupt, 0, len(interrupts))
			seen := make(map[string]struct{}, len(interrupts))
			for index, pending := range interrupts {
				if pending.InterruptID == "" || !validInProcessHITLInterrupt(rawInterrupts[index]) {
					return agentexecutionapp.ErrUnsupportedCurrentAgentStart
				}
				if _, duplicate := seen[pending.InterruptID]; duplicate {
					return agentexecutionapp.ErrUnsupportedCurrentAgentStart
				}
				seen[pending.InterruptID] = struct{}{}
				targetInterrupts = append(targetInterrupts, agentexecutionapp.CurrentHITLInterrupt{
					InterruptID:      pending.InterruptID,
					AvailableActions: append([]string(nil), pending.AvailableActions...),
				})
			}
			target = agentexecutionapp.CurrentContinuationTarget{
				ContinuationKind:    agentexecutionapp.CurrentContinuationHITL,
				Kind:                agentexecutionapp.CurrentRegenerationKind(row.ContinuationKind),
				TargetParticipantID: row.TargetParticipantID,
				QuestionID:          row.QuestionID.String(), UserInput: row.UserInput,
				ThreadID: row.ThreadID, ExecutionGeneration: row.ExecutionGeneration,
				InterruptID:      interrupt.InterruptID,
				AvailableActions: append([]string(nil), interrupt.AvailableActions...),
				HITLInterrupts:   targetInterrupts,
			}
			target.PipelineHITLReview = directPipelineHITLReview(
				row.AgentType, []byte(row.ResponseMetadataJson), rawInterrupts,
			)
			if row.ConversationID.String() != request.ConversationUUID ||
				target.Validate() != nil {
				return agentexecutionapp.ErrUnsupportedCurrentAgentStart
			}
			return nil
		},
	)
	if err != nil {
		return agentexecutionapp.CurrentContinuationTarget{}, err
	}
	return target, nil
}

// currentConversationID reads the canonical GUID text of a chat.
func currentConversationID(value string) (objectids.ConversationID, error) {
	id, err := objectids.ParseConversationID(value)
	if err != nil || !id.Valid() {
		return objectids.ConversationID{}, errors.New("invalid UUID")
	}
	return id, nil
}

func currentPGUUID(value string) (pgtype.UUID, error) {
	var result pgtype.UUID
	if err := result.Scan(value); err != nil || !result.Valid {
		return pgtype.UUID{}, errors.New("invalid UUID")
	}
	return result, nil
}

var _ currentApplicationStartQuerier = pgxExecutor{}
var _ currentAdhocStartQuerier = pgxExecutor{}
var _ currentRegenerationQuerier = pgxExecutor{}
var _ currentContinuationQuerier = pgxExecutor{}
var (
	_ localWorkThreadQuerier   = pgxExecutor{}
	_ cloudRegenerationQuerier = pgxExecutor{}
)

// refusedByTheAnswerInProgress reports whether the answer that still streams
// is the reason of the refusal.
func refusedByTheAnswerInProgress(err error) bool {
	for _, code := range agentexecutionapp.UnsupportedRefusalCodes(err) {
		if code == agentexecutionapp.RefusalAnswerInProgress {
			return true
		}
	}
	return false
}

// readKeepReadyToolkits reads the names of the toolkits a version keeps ready
// (entity_tool_mapping.keep_ready, ADR-0073), in the order of the version's
// links, which is the order of the agent page. A toolkit of type application
// is an agent, not a toolkit, and is never listed.
func readKeepReadyToolkits(ctx context.Context, q sqlExecutor, schemaName string, version objectids.ApplicationVersionID) ([]string, error) {
	rows, err := q.Query(ctx, fmt.Sprintf(`
		SELECT tool.name
		FROM %[1]s.entity_tool_mapping AS mapping
		JOIN %[1]s.elitea_tools AS tool ON tool.id = mapping.tool_id
		WHERE mapping.entity_version_id = $1 AND mapping.entity_type = 'agent'
		  AND mapping.keep_ready AND tool.type <> 'application'
		ORDER BY mapping.id`, schemaName), version)
	if err != nil {
		return nil, fmt.Errorf("read the toolkits kept ready: %w", err)
	}
	defer rows.Close()
	var names []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, fmt.Errorf("read the toolkits kept ready: %w", err)
		}
		names = append(names, name)
	}
	return names, rows.Err()
}

// readToolkitNames reads the names of the toolkits with these ids, in the
// order of the ids, from the schema of the project the run belongs to. A
// release is recorded per project and pins toolkits of that project (a
// public-catalogue agent reads no toolkit of its own: they are refused for it),
// so that is the right schema. A toolkit that is gone is left out, and said so
// in the log: the run goes on without it kept ready, which is what the version
// shows once the toolkit is deleted.
func readToolkitNames(ctx context.Context, q sqlExecutor, schemaName string, ids []objectids.ToolkitID) ([]string, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	rows, err := q.Query(ctx, fmt.Sprintf(`SELECT id, name FROM %s.elitea_tools WHERE id = ANY($1)`, schemaName), ids)
	if err != nil {
		return nil, fmt.Errorf("read the toolkits kept ready: %w", err)
	}
	defer rows.Close()
	names := make(map[objectids.ToolkitID]string, len(ids))
	for rows.Next() {
		var (
			id   objectids.ToolkitID
			name string
		)
		if err := rows.Scan(&id, &name); err != nil {
			return nil, fmt.Errorf("read the toolkits kept ready: %w", err)
		}
		names[id] = name
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the toolkits kept ready: %w", err)
	}
	ordered := make([]string, 0, len(ids))
	var missing []string
	for _, id := range ids {
		if name, found := names[id]; found {
			ordered = append(ordered, name)
		} else {
			missing = append(missing, id.String())
		}
	}
	if len(missing) > 0 {
		slog.WarnContext(ctx, "a toolkit the release keeps ready no longer exists; the run does not keep it ready",
			"event", "keep_ready_toolkit_missing", "schema", schemaName, "toolkit_ids", strings.Join(missing, ","))
	}
	return ordered, nil
}
