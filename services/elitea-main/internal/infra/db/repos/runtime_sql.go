package repos

import (
	"context"
	"errors"
	"fmt"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/db/sqlcgen"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/tenant"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
)

type sqlRow interface {
	Scan(dest ...any) error
}

type sqlRows interface {
	Close()
	Err() error
	Next() bool
	Scan(dest ...any) error
}

type sqlExecutor interface {
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
	QueryRow(ctx context.Context, sql string, args ...any) sqlRow
	Query(ctx context.Context, sql string, args ...any) (sqlRows, error)
}

type pgxQueryer interface {
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

type pgxExecutor struct {
	queryer pgxQueryer
}

type sqlcQueryProvider interface {
	SQLCQueries() *sqlcgen.Queries
}

func runtimeSQLCQueries(executor sqlExecutor) (*sqlcgen.Queries, error) {
	provider, ok := executor.(sqlcQueryProvider)
	if !ok || provider.SQLCQueries() == nil {
		return nil, errors.New("sqlc query provider is required")
	}
	return provider.SQLCQueries(), nil
}

var _ currentAgentTerminalWriter = pgxExecutor{}

func (e pgxExecutor) Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error) {
	return e.queryer.Exec(ctx, sql, arguments...)
}

func (e pgxExecutor) QueryRow(ctx context.Context, sql string, args ...any) sqlRow {
	return e.queryer.QueryRow(ctx, sql, args...)
}

func (e pgxExecutor) Query(ctx context.Context, sql string, args ...any) (sqlRows, error) {
	return e.queryer.Query(ctx, sql, args...)
}

func (e pgxExecutor) SQLCQueries() *sqlcgen.Queries {
	return sqlcgen.New(e.queryer)
}

func (e pgxExecutor) InsertCurrentIndexTerminalNotification(
	ctx context.Context,
	arg sqlcgen.InsertCurrentIndexTerminalNotificationParams,
) (int64, error) {
	return sqlcgen.New(e.queryer).InsertCurrentIndexTerminalNotification(ctx, arg)
}

func (e pgxExecutor) GetAgentExecutionTerminalNodeEvent(
	ctx context.Context,
	arg sqlcgen.GetAgentExecutionTerminalNodeEventParams,
) (sqlcgen.GetAgentExecutionTerminalNodeEventRow, error) {
	return sqlcgen.New(e.queryer).GetAgentExecutionTerminalNodeEvent(ctx, arg)
}

func (e pgxExecutor) GetCurrentAgentTraceBinding(
	ctx context.Context,
	arg sqlcgen.GetCurrentAgentTraceBindingParams,
) (sqlcgen.GetCurrentAgentTraceBindingRow, error) {
	return sqlcgen.New(e.queryer).GetCurrentAgentTraceBinding(ctx, arg)
}

func (e pgxExecutor) LockCurrentAgentResponseForTerminal(
	ctx context.Context,
	arg sqlcgen.LockCurrentAgentResponseForTerminalParams,
) (objectids.MessageID, error) {
	return sqlcgen.New(e.queryer).LockCurrentAgentResponseForTerminal(ctx, arg)
}

func (e pgxExecutor) InsertCurrentAgentTextItem(
	ctx context.Context,
	messageGroupID objectids.MessageID,
) (objectids.ObjectID, error) {
	return sqlcgen.New(e.queryer).InsertCurrentAgentTextItem(ctx, objectids.PG(messageGroupID))
}

func (e pgxExecutor) InsertCurrentAgentTextContent(
	ctx context.Context,
	arg sqlcgen.InsertCurrentAgentTextContentParams,
) error {
	return sqlcgen.New(e.queryer).InsertCurrentAgentTextContent(ctx, arg)
}

func (e pgxExecutor) DeleteCurrentAgentProvisionalText(
	ctx context.Context,
	arg sqlcgen.DeleteCurrentAgentProvisionalTextParams,
) error {
	return sqlcgen.New(e.queryer).DeleteCurrentAgentProvisionalText(ctx, arg)
}

func (e pgxExecutor) UpdateCurrentAgentAttachmentContent(
	ctx context.Context,
	arg sqlcgen.UpdateCurrentAgentAttachmentContentParams,
) (int64, error) {
	return sqlcgen.New(e.queryer).UpdateCurrentAgentAttachmentContent(ctx, arg)
}

func (e pgxExecutor) InsertCurrentAgentAttachmentItem(
	ctx context.Context,
	arg sqlcgen.InsertCurrentAgentAttachmentItemParams,
) error {
	const conflictSafeInsertAttachmentItem = `
WITH item AS (
    INSERT INTO chat_message_items (
        id, item_type, order_index, meta, message_group_id, created_at
    )
    VALUES (
        $5::uuid,
        'attachment_message',
        $6::integer,
        '{}'::jsonb,
        $7::uuid,
        now()
    )
    ON CONFLICT (id) DO NOTHING
    RETURNING id
)
INSERT INTO chat_messages_attachment (id, name, bucket, attachment_type, content)
SELECT item.id,
       $1::text,
       $2::text,
       $3::text,
       $4::json
FROM item
ON CONFLICT (id) DO NOTHING
`
	_, err := e.queryer.Exec(
		ctx,
		conflictSafeInsertAttachmentItem,
		arg.Name,
		arg.Bucket,
		arg.AttachmentType,
		arg.Content,
		arg.ItemID,
		arg.OrderIndex,
		arg.MessageGroupID,
	)
	return err
}

func (e pgxExecutor) FinalizeCurrentAgentFullMessage(
	ctx context.Context,
	arg sqlcgen.FinalizeCurrentAgentFullMessageParams,
) (int64, error) {
	return sqlcgen.New(e.queryer).FinalizeCurrentAgentFullMessage(ctx, arg)
}

func (e pgxExecutor) FinalizeCurrentAgentHITLPause(
	ctx context.Context,
	arg sqlcgen.FinalizeCurrentAgentHITLPauseParams,
) (int64, error) {
	return sqlcgen.New(e.queryer).FinalizeCurrentAgentHITLPause(ctx, arg)
}

func (e pgxExecutor) FinalizeCurrentAgentAuthorizationPause(
	ctx context.Context,
	arg sqlcgen.FinalizeCurrentAgentAuthorizationPauseParams,
) (int64, error) {
	return sqlcgen.New(e.queryer).FinalizeCurrentAgentAuthorizationPause(ctx, arg)
}

func (e pgxExecutor) GetCurrentAgentInvokedSkills(
	ctx context.Context,
	messageGroupID objectids.MessageID,
) (string, error) {
	return sqlcgen.New(e.queryer).GetCurrentAgentInvokedSkills(ctx, objectids.PG(messageGroupID))
}

func (e pgxExecutor) ResolveCurrentApplicationTurn(
	ctx context.Context,
	arg sqlcgen.ResolveCurrentApplicationTurnParams,
) (sqlcgen.ResolveCurrentApplicationTurnRow, error) {
	return sqlcgen.New(e.queryer).ResolveCurrentApplicationTurn(ctx, arg)
}

func (e pgxExecutor) ResolveCurrentApplicationVersionDetails(
	ctx context.Context,
	arg sqlcgen.ResolveCurrentApplicationVersionDetailsParams,
) (sqlcgen.ResolveCurrentApplicationVersionDetailsRow, error) {
	return sqlcgen.New(e.queryer).ResolveCurrentApplicationVersionDetails(ctx, arg)
}

func (e pgxExecutor) ResolveCurrentApplicationNestingNode(
	ctx context.Context,
	versionKey objectids.ApplicationVersionID,
) (sqlcgen.ResolveCurrentApplicationNestingNodeRow, error) {
	return sqlcgen.New(e.queryer).ResolveCurrentApplicationNestingNode(ctx, versionKey)
}

func (e pgxExecutor) ResolveCurrentAdhocTurn(
	ctx context.Context,
	arg sqlcgen.ResolveCurrentAdhocTurnParams,
) (sqlcgen.ResolveCurrentAdhocTurnRow, error) {
	return sqlcgen.New(e.queryer).ResolveCurrentAdhocTurn(ctx, arg)
}

func (e pgxExecutor) CountConversationAgentParticipants(
	ctx context.Context,
	conversationUUID pgtype.UUID,
) (int32, error) {
	return sqlcgen.New(e.queryer).CountConversationAgentParticipants(ctx, pgID[objectids.ConversationID](conversationUUID))
}

func (e pgxExecutor) CurrentConversationResponseSettling(
	ctx context.Context,
	conversationUUID pgtype.UUID,
) (bool, error) {
	return sqlcgen.New(e.queryer).CurrentConversationResponseSettling(ctx, pgID[objectids.ConversationID](conversationUUID))
}

// LocalWorkThreadFence answers whether the conversation (in the project
// schema the transaction runs in) is a desktop Local work thread, and the
// state of its workspace handoff row of this project when the cloud executor
// owns it: CLOUD_IDLE or CLOUD_RUNNING with no take back pending (ADR-0034
// decision 7); "" otherwise. A conversation that does not exist is neither;
// the resolve that follows refuses it on its own terms.
func (e pgxExecutor) LocalWorkThreadFence(ctx context.Context, projectID objectids.ProjectID, conversationUUID pgtype.UUID) (bool, string, error) {
	var (
		localWork bool
		state     string
	)
	err := e.queryer.QueryRow(ctx, `
SELECT c.source = 'local_work',
       COALESCE((SELECT h.state FROM elitea_runtime.workspace_handoffs AS h
                 WHERE h.project_id = $2 AND h.conversation_uuid = c.id
                   AND h.state IN ('CLOUD_IDLE', 'CLOUD_RUNNING') AND NOT h.reclaim_pending), '')
FROM chat_conversations AS c WHERE c.id = $1`,
		conversationUUID, projectID,
	).Scan(&localWork, &state)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, "", nil
	}
	return localWork, state, err
}

// LocalChildConversation answers whether the conversation (in the project
// schema the transaction runs in) is a desktop agent's cloud child
// conversation. A conversation that does not exist is not one.
func (e pgxExecutor) LocalChildConversation(ctx context.Context, conversationUUID pgtype.UUID) (bool, error) {
	var child bool
	err := e.queryer.QueryRow(ctx,
		`SELECT c.source = `+childSourceLiteral+` FROM chat_conversations AS c WHERE c.id = $1`,
		conversationUUID,
	).Scan(&child)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return child, err
}

// HandingOffFence answers whether the conversation (in the project schema
// the transaction runs in) is a desktop Local work thread whose send
// handoffID is HANDING_OFF at epoch and not expired: the turn that send
// continues with may be resolved (ADR-0045 decision 8).
func (e pgxExecutor) HandingOffFence(
	ctx context.Context, projectID objectids.ProjectID, conversationUUID objectids.ConversationID, handoffID string, epoch int64,
) (bool, error) {
	var handingOff bool
	handoff, ok := objectids.Param[objectids.ObjectID](handoffID)
	if !ok {
		return false, nil
	}
	err := e.queryer.QueryRow(ctx, `
SELECT c.source = 'local_work' AND EXISTS (
    SELECT 1 FROM elitea_runtime.workspace_handoffs AS h
    WHERE h.project_id = $2 AND h.conversation_uuid = c.id AND h.handoff_id = $3
      AND h.state = 'HANDING_OFF' AND h.epoch = $4
      AND (h.expires_at IS NULL OR h.expires_at > clock_timestamp()))
FROM chat_conversations AS c WHERE c.id = $1`,
		conversationUUID, projectID, handoff, epoch,
	).Scan(&handingOff)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return handingOff, err
}

// CloudRegenerationCheck answers who executed a response (`executed_by` in its
// meta, "" when unset) and whether it is the newest agent or model answer of
// its conversation.
func (e pgxExecutor) CloudRegenerationCheck(ctx context.Context, responseMessageID pgtype.UUID) (string, bool, error) {
	var (
		executedBy string
		newest     bool
	)
	err := e.queryer.QueryRow(ctx, `
SELECT COALESCE(g.meta ->> 'executed_by', ''),
       g.id = (SELECT answer.id FROM chat_message_group AS answer
               JOIN chat_participants AS author ON author.id = answer.author_participant_id
               WHERE answer.conversation_id = g.conversation_id
                 AND author.entity_name IN ('application', 'dummy')
               ORDER BY answer.created_at DESC, answer.seq DESC
               LIMIT 1)
FROM chat_message_group AS g WHERE g.id = $1`, responseMessageID).Scan(&executedBy, &newest)
	return executedBy, newest, err
}

func (e pgxExecutor) ResolveCurrentRegeneration(
	ctx context.Context,
	arg sqlcgen.ResolveCurrentRegenerationParams,
) (sqlcgen.ResolveCurrentRegenerationRow, error) {
	return sqlcgen.New(e.queryer).ResolveCurrentRegeneration(ctx, arg)
}

func (e pgxExecutor) ResolveCurrentContinuation(
	ctx context.Context,
	arg sqlcgen.ResolveCurrentContinuationParams,
) (sqlcgen.ResolveCurrentContinuationRow, error) {
	return sqlcgen.New(e.queryer).ResolveCurrentContinuation(ctx, arg)
}

func (e pgxExecutor) ResolveCurrentOutputLimitContinuation(
	ctx context.Context,
	arg sqlcgen.ResolveCurrentOutputLimitContinuationParams,
) (sqlcgen.ResolveCurrentOutputLimitContinuationRow, error) {
	return sqlcgen.New(e.queryer).ResolveCurrentOutputLimitContinuation(ctx, arg)
}

func (e pgxExecutor) ResolveCurrentAuthorizationContinuation(
	ctx context.Context,
	arg sqlcgen.ResolveCurrentAuthorizationContinuationParams,
) (sqlcgen.ResolveCurrentAuthorizationContinuationRow, error) {
	return sqlcgen.New(e.queryer).ResolveCurrentAuthorizationContinuation(ctx, arg)
}

func (e pgxExecutor) GetCurrentAgentTaskStatus(
	ctx context.Context,
	arg sqlcgen.GetCurrentAgentTaskStatusParams,
) (sqlcgen.GetCurrentAgentTaskStatusRow, error) {
	return sqlcgen.New(e.queryer).GetCurrentAgentTaskStatus(ctx, arg)
}

func (e pgxExecutor) CancelCurrentAgentExecution(
	ctx context.Context,
	arg sqlcgen.CancelCurrentAgentExecutionParams,
) (sqlcgen.CancelCurrentAgentExecutionRow, error) {
	return sqlcgen.New(e.queryer).CancelCurrentAgentExecution(ctx, arg)
}

func (e pgxExecutor) ProjectCurrentAgentStop(
	ctx context.Context,
	arg sqlcgen.ProjectCurrentAgentStopParams,
) (sqlcgen.ProjectCurrentAgentStopRow, error) {
	return sqlcgen.New(e.queryer).ProjectCurrentAgentStop(ctx, arg)
}

func (e pgxExecutor) ProjectGovernedContinuationRefusal(
	ctx context.Context,
	arg sqlcgen.ProjectGovernedContinuationRefusalParams,
) (objectids.MessageID, error) {
	return sqlcgen.New(e.queryer).ProjectGovernedContinuationRefusal(ctx, arg)
}

func (e pgxExecutor) IsCurrentAgentCancellationReplay(
	ctx context.Context,
	arg sqlcgen.IsCurrentAgentCancellationReplayParams,
) (bool, error) {
	return sqlcgen.New(e.queryer).IsCurrentAgentCancellationReplay(ctx, arg)
}

type sharedStore interface {
	sqlExecutor
	WithinTx(ctx context.Context, opts pgx.TxOptions, fn func(sqlExecutor) error) error
}

type postgresSharedStore struct {
	pool *pgxpool.Pool
}

func (s *postgresSharedStore) SQLCQueries() *sqlcgen.Queries {
	return sqlcgen.New(s.pool)
}

func newPostgresSharedStore(pool *pgxpool.Pool) (*postgresSharedStore, error) {
	if pool == nil {
		return nil, errors.New("database pool is required")
	}
	return &postgresSharedStore{pool: pool}, nil
}

func (s *postgresSharedStore) Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error) {
	return s.pool.Exec(ctx, sql, arguments...)
}

func (s *postgresSharedStore) QueryRow(ctx context.Context, sql string, args ...any) sqlRow {
	return s.pool.QueryRow(ctx, sql, args...)
}

func (s *postgresSharedStore) Query(ctx context.Context, sql string, args ...any) (sqlRows, error) {
	return s.pool.Query(ctx, sql, args...)
}

func (s *postgresSharedStore) WithinTx(ctx context.Context, opts pgx.TxOptions, fn func(sqlExecutor) error) (runErr error) {
	if fn == nil {
		return errors.New("transaction callback is required")
	}
	tx, err := s.pool.BeginTx(ctx, opts)
	if err != nil {
		return fmt.Errorf("begin transaction: %w", err)
	}
	defer func() {
		_ = tx.Rollback(context.WithoutCancel(ctx))
	}()
	if err := fn(pgxExecutor{queryer: tx}); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit transaction: %w", err)
	}
	return nil
}

type projectStore interface {
	WithinProjectTx(ctx context.Context, projectID objectids.ProjectID, opts pgx.TxOptions, fn func(sqlExecutor) error) error
}

type postgresProjectStore struct {
	executor *tenant.Executor
}

func newPostgresProjectStore(pool *pgxpool.Pool) (*postgresProjectStore, error) {
	if pool == nil {
		return nil, errors.New("database pool is required")
	}
	return &postgresProjectStore{executor: tenant.NewExecutor(pool)}, nil
}

func (s *postgresProjectStore) WithinProjectTx(ctx context.Context, projectID objectids.ProjectID, opts pgx.TxOptions, fn func(sqlExecutor) error) error {
	if fn == nil {
		return errors.New("project transaction callback is required")
	}
	return s.executor.WithinTx(ctx, tenant.Project{ID: projectID}, opts, func(ctx context.Context, tx pgx.Tx) error {
		return fn(pgxExecutor{queryer: tx})
	})
}

// parseProjectID reads the canonical GUID text of a project. Anything else (a
// number, upper case, the nil GUID) names no project.
func parseProjectID(value string) (objectids.ProjectID, error) {
	projectID, err := objectids.ParseProjectID(value)
	if err != nil || !projectID.Valid() {
		return objectids.ProjectID{}, errors.New("project ID must be a canonical GUID")
	}
	return projectID, nil
}

// parseProjectIdentity is parseProjectID for a caller that holds the typed id.
func parseProjectIdentity(value string) (objectids.ProjectID, error) {
	projectID, err := parseProjectID(value)
	return projectID, err
}

func (e pgxExecutor) FinalizeCurrentAgentMixedPause(ctx context.Context, arg sqlcgen.FinalizeCurrentAgentMixedPauseParams) (int64, error) {
	return sqlcgen.New(e.queryer).FinalizeCurrentAgentMixedPause(ctx, arg)
}

func (e pgxExecutor) ResolveCurrentStaticContinuation(ctx context.Context, arg sqlcgen.ResolveCurrentStaticContinuationParams) (sqlcgen.ResolveCurrentStaticContinuationRow, error) {
	return sqlcgen.New(e.queryer).ResolveCurrentStaticContinuation(ctx, arg)
}

func (e pgxExecutor) ResolveCurrentStaticToolContinuation(ctx context.Context, arg sqlcgen.ResolveCurrentStaticToolContinuationParams) (sqlcgen.ResolveCurrentStaticToolContinuationRow, error) {
	return sqlcgen.New(e.queryer).ResolveCurrentStaticToolContinuation(ctx, arg)
}
