//go:build handoff_live

// Command handoff-live-cloudturn plays the cloud executor for the desktop's
// live handoff tests (apps/elitea-desktop/src-tauri/src/handoff_live_tests.rs,
// IPC.md "Cloud handoff: live run") until the worker serves workspace turns.
//
// It is NOT part of the product and is built only with the handoff_live tag:
//
//	go build -tags handoff_live -o cloudturn-sim ./cmd/handoff-live-cloudturn
//
// It lives under services/elitea-main because it drives Main's own
// application services (workspacehandoff, workspacestore), which are
// internal packages and cannot be imported from another module.
//
// One cloud turn:
//
//	cloudturn-sim -project P -conversation UUID -bundle FILE -commit SHA [-hold FILE]
//
// writes a question and an answer message, starts the cloud turn on the
// answer (CLOUD_IDLE -> CLOUD_RUNNING), uploads FILE and publishes
// refs/elitea/cloud = SHA as the cloud_executor, waits for the file named by
// -hold to exist (when given), and ends the turn (FinishCloudTurn: CLOUD_IDLE,
// or RECLAIMING when a take back is pending). It prints one JSON object:
// {"state","epoch","cloud_sha","seq","execution_id","answer_uuid","answer_meta"}.
//
// With -changes FILE (a JSON array of {scope, path, from_path, status,
// additions, deletions, binary, too_large, diff}) the turn's files are kept
// for the web's Files changed, as the worker's WorkspaceRecordChanges does
// (the first cloud turn: its parent and base are the handoff snapshot).
//
//	cloudturn-sim -sql QUERY
//
// prints the rows of QUERY as a JSON array of arrays of strings (NULL is "").
//
// Environment, as Main's own: DATABASE_URL and the STORAGE_* / S3_* variables
// of an S3 backend (storage.ConfigFromEnv).
package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/workspacechanges"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/workspaceexecutor"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/workspacehandoff"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/workspaceruntime"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/workspacestore"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	dbrepos "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/tenantschema"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage/s3"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

const cloudRef = "refs/elitea/cloud"

func main() {
	project := flag.String("project", "", "project id (a GUID)")
	conversation := flag.String("conversation", "", "conversation uuid")
	bundle := flag.String("bundle", "", "the git bundle of the cloud turn (every ref plus refs/elitea/cloud)")
	commit := flag.String("commit", "", "the commit refs/elitea/cloud moves to")
	hold := flag.String("hold", "", "end the turn only after this file exists")
	changes := flag.String("changes", "", "a JSON file of the files the turn changed (as the worker records them); kept for the web's Files changed")
	query := flag.String("sql", "", "print the rows of this query as JSON and exit")
	flag.Parse()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	if err := run(ctx, *project, *conversation, *bundle, *commit, *hold, *changes, *query); err != nil {
		fmt.Fprintln(os.Stderr, "cloudturn-sim:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, projectText string, conversation, bundle, commit, hold, changesFile, query string) error {
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		return errors.New("DATABASE_URL is required")
	}
	if query != "" {
		return printRows(ctx, dsn, query)
	}
	project, projectOK := objectids.Param[objectids.ProjectID](projectText)
	if !projectOK || !workspacestore.ValidUUID(conversation) || bundle == "" || commit == "" {
		return errors.New("-project, -conversation, -bundle and -commit are required")
	}
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return fmt.Errorf("connect: %w", err)
	}
	defer pool.Close()
	handoff, store, recorder, err := compose(ctx, pool)
	if err != nil {
		return err
	}
	thread := workspacestore.Thread{ProjectID: project, ConversationUUID: conversation}

	var epoch int64
	if err := pool.QueryRow(ctx, `SELECT epoch FROM elitea_runtime.workspace_handoffs
WHERE project_id = $1 AND conversation_uuid = $2::uuid AND deleted_at IS NULL`, project, conversation).Scan(&epoch); err != nil {
		return fmt.Errorf("read the handoff epoch: %w", err)
	}
	answer, err := writeQuestionAndAnswer(ctx, pool, project, conversation)
	if err != nil {
		return err
	}
	executionID, err := newExecutionID()
	if err != nil {
		return err
	}
	if _, _, err := handoff.StartCloudTurn(ctx, thread, epoch, executionID, answer); err != nil {
		return fmt.Errorf("start the cloud turn: %w", err)
	}
	caller := workspacestore.Caller{Writer: workspacestore.WriterCloudExecutor, ExecutionID: executionID}
	seq, err := publishCloudRef(ctx, store, thread, caller, epoch, bundle, commit)
	if err != nil {
		return err
	}
	if changesFile != "" {
		if err := recordChanges(ctx, recorder, thread, executionID, seq, commit, changesFile); err != nil {
			return err
		}
	}
	if hold != "" {
		if err := waitFor(ctx, hold); err != nil {
			return err
		}
	}
	finished, err := handoff.FinishCloudTurn(ctx, thread, epoch, executionID)
	if err != nil {
		return fmt.Errorf("finish the cloud turn: %w", err)
	}
	var meta map[string]any
	var raw []byte
	if err := pool.QueryRow(ctx, fmt.Sprintf(`SELECT meta FROM %s.chat_message_group WHERE id = $1::uuid`, tenantschema.QuoteOrInvalid(project.String())),
		answer).Scan(&raw); err != nil {
		return fmt.Errorf("read the answer's meta: %w", err)
	}
	if err := json.Unmarshal(raw, &meta); err != nil {
		return fmt.Errorf("decode the answer's meta: %w", err)
	}
	cloudSHA := ""
	if finished.CloudSHA != nil {
		cloudSHA = *finished.CloudSHA
	}
	return json.NewEncoder(os.Stdout).Encode(map[string]any{
		"state": string(finished.State), "epoch": finished.Epoch, "cloud_sha": cloudSHA, "seq": seq,
		"execution_id": executionID, "answer_uuid": answer, "answer_meta": meta,
	})
}

// compose builds the two services over the pool as Main's composition does
// (cmd/elitea-main/workspace_handoff.go), with a stub device policy that
// allows the handoff and no audit trail or turn canceller.
func compose(ctx context.Context, pool *pgxpool.Pool) (*workspacehandoff.Service, *workspacestore.Service, *changesRecorder, error) {
	cfg, err := storage.ConfigFromEnv(os.LookupEnv)
	if err != nil {
		return nil, nil, nil, err
	}
	if cfg.Backend != "s3" {
		return nil, nil, nil, fmt.Errorf("only the s3 backend is supported, not %q", cfg.Backend)
	}
	backend, err := s3.New(ctx, s3.Config{
		Endpoint: cfg.S3.Endpoint, AccessKey: cfg.S3.AccessKey, SecretKey: cfg.S3.SecretKey,
		Region: cfg.S3.Region, ForcePathStyle: cfg.S3.ForcePathStyle, Bucket: cfg.S3.Bucket, KeyPrefix: cfg.S3.KeyPrefix,
	})
	if err != nil {
		return nil, nil, nil, fmt.Errorf("object store: %w", err)
	}
	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))
	settings, err := dbrepos.NewCloudExecutorSettingsRepository(pool)
	if err != nil {
		return nil, nil, nil, err
	}
	policy, err := workspacehandoff.NewPolicyService(settings, settings, allowHandoff{}, true,
		platformconfig.CloudExecutorResources{TurnWallSeconds: 3600})
	if err != nil {
		return nil, nil, nil, err
	}
	storeRepo, err := dbrepos.NewWorkspaceStoreRepository(pool)
	if err != nil {
		return nil, nil, nil, err
	}
	buckets := workspacestore.Buckets{Default: workspacestore.PhysicalStore{Name: cfg.Container, Store: backend}}
	store, err := workspacestore.NewService(storeRepo, buckets, policy, discardAudit{}, logger)
	if err != nil {
		return nil, nil, nil, err
	}
	handoffRepo, err := dbrepos.NewWorkspaceHandoffsRepository(pool)
	if err != nil {
		return nil, nil, nil, err
	}
	handoff, err := workspacehandoff.NewService(handoffRepo, policy, store, noCanceller{}, discardRecorder{}, logger)
	if err != nil {
		return nil, nil, nil, err
	}
	changesRepo, err := dbrepos.NewWorkspaceChangesRepository(pool)
	if err != nil {
		return nil, nil, nil, err
	}
	changes, err := workspacechanges.NewService(changesRepo, handoffRepo, handoff, logger)
	if err != nil {
		return nil, nil, nil, err
	}
	// The worker's runtime-plane boundary: the same adapter Main composes
	// (cmd/elitea-main/workspace_handoff.go), so the record passes its running
	// turn, epoch, cloud tip and base checks.
	adapter, err := workspaceexecutor.New(handoff, store, simThreads{repo: handoffRepo},
		workspaceexecutor.Resources{TurnWallSeconds: 3600}, logger)
	if err != nil {
		return nil, nil, nil, err
	}
	adapter.WithChanges(changes)
	return handoff, store, &changesRecorder{adapter: adapter, handoffs: handoffRepo}, nil
}

// changesRecorder is what the worker's WorkspaceRecordChanges does after a
// cloud turn: sanitize the record at the transport boundary, then hand it to
// the executor adapter, which resolves the running turn and keeps the files.
type changesRecorder struct {
	adapter  *workspaceexecutor.Adapter
	handoffs *dbrepos.WorkspaceHandoffsRepository
}

// simThreads is workspaceexecutor.Threads over the handoffs repository, as
// Main's own composition has it.
type simThreads struct {
	repo *dbrepos.WorkspaceHandoffsRepository
}

func (t simThreads) Read(ctx context.Context, thread workspacehandoff.Thread) (workspacehandoff.Handoff, bool, error) {
	return t.repo.Read(ctx, thread)
}

func (t simThreads) Execution(ctx context.Context, executionID string, generation uint64) (workspaceexecutor.Execution, bool, error) {
	execution, ok, err := t.repo.CloudTurnExecution(ctx, executionID, generation)
	return workspaceexecutor.Execution(execution), ok, err
}

func (t simThreads) FinishedCloudTurns(ctx context.Context, limit int) ([]workspacehandoff.Handoff, error) {
	return t.repo.FinishedCloudTurns(ctx, limit)
}

func (t simThreads) ReclaimPending(ctx context.Context, executionID string) (bool, error) {
	return t.repo.ReclaimPending(ctx, executionID)
}

// changedFile is one entry of the -changes file.
type changedFile struct {
	Scope     string  `json:"scope"`
	Path      string  `json:"path"`
	FromPath  string  `json:"from_path"`
	Status    string  `json:"status"`
	Additions *uint32 `json:"additions"`
	Deletions *uint32 `json:"deletions"`
	Binary    bool    `json:"binary"`
	TooLarge  bool    `json:"too_large"`
	Diff      string  `json:"diff"`
}

// recordChanges keeps the first cloud turn's files: its parent and the base
// are the handoff snapshot, its depth 1.
func recordChanges(
	ctx context.Context, recorder *changesRecorder, thread workspacestore.Thread, executionID string, seq int64,
	commit, file string,
) error {
	raw, err := os.ReadFile(file)
	if err != nil {
		return fmt.Errorf("read the changes file: %w", err)
	}
	var entries []changedFile
	if err := json.Unmarshal(raw, &entries); err != nil {
		return fmt.Errorf("decode the changes file: %w", err)
	}
	handoff, ok, err := recorder.handoffs.Read(ctx, thread)
	if err != nil {
		return fmt.Errorf("read the handoff to record its changes: %w", err)
	}
	if !ok {
		return errors.New("read the handoff to record its changes: the thread has no handoff row")
	}
	if handoff.HandoffSHA == nil {
		return errors.New("the handoff has no snapshot (HandoffSHA is nil): the first cloud turn has nothing to measure from")
	}
	turn := workspaceruntime.TurnChanges{Commit: commit, Parent: *handoff.HandoffSHA, Base: *handoff.HandoffSHA, Depth: 1}
	for _, entry := range entries {
		turn.Files = append(turn.Files, workspaceruntime.ChangedFile{
			Scope: entry.Scope, Path: entry.Path, FromPath: entry.FromPath, Status: entry.Status,
			Additions: entry.Additions, Deletions: entry.Deletions, Binary: entry.Binary, TooLarge: entry.TooLarge, Diff: entry.Diff,
		})
	}
	turn, err = workspaceruntime.SanitizeTurnChanges(turn)
	if err != nil {
		return fmt.Errorf("the turn's changes fail the transport boundary check: %w", err)
	}
	claim := workspaceruntime.ClaimRef{
		ExecutionID: executionID, ThreadUUID: thread.ConversationUUID, Epoch: uint64(handoff.Epoch),
	}
	if err := recorder.adapter.RecordChanges(ctx, claim, turn); err != nil {
		return fmt.Errorf("record the turn's changes (seq %d): %w", seq, err)
	}
	return nil
}

type allowHandoff struct{}

func (allowHandoff) Policy(context.Context) (platformconfig.NativeClientPolicy, error) {
	var policy platformconfig.NativeClientPolicy
	policy.LocalWork.Allowed = true
	policy.LocalWork.CloudHandoff = true
	return policy, nil
}

type discardAudit struct{}

func (discardAudit) StoreEvent(context.Context, workspacestore.AuditEvent) {}

type discardRecorder struct{}

func (discardRecorder) Record(context.Context, audit.Event) {}

type noCanceller struct{}

func (noCanceller) CancelCloudTurn(context.Context, objectids.ProjectID, objectids.UserID, string) error {
	return errors.New("the cloud turn simulator cannot cancel a turn")
}

// publishCloudRef uploads the bundle and moves refs/elitea/cloud to commit as
// the executor, from the value the plan shows (nil before the first turn).
func publishCloudRef(
	ctx context.Context, store *workspacestore.Service, thread workspacestore.Thread, caller workspacestore.Caller,
	epoch int64, bundle, commit string,
) (int64, error) {
	bytes, err := os.ReadFile(bundle)
	if err != nil {
		return 0, fmt.Errorf("read the bundle: %w", err)
	}
	sum := sha256.Sum256(bytes)
	sha := hex.EncodeToString(sum[:])
	plan, err := store.Plan(ctx, thread, caller, 0)
	if err != nil {
		return 0, fmt.Errorf("read the plan: %w", err)
	}
	var old *string
	if current, ok := plan.Refs[cloudRef]; ok {
		old = &current
	}
	if _, err := store.UploadSegment(ctx, thread, caller, epoch, sha, int64(len(bytes)), readerOf(bytes)); err != nil {
		return 0, fmt.Errorf("upload the segment: %w", err)
	}
	published, err := store.Publish(ctx, workspacestore.PublishRequest{
		Thread: thread, Caller: caller, Epoch: epoch, Kind: "COMPACT", SHA256: sha, Bytes: int64(len(bytes)),
		Refs:         []workspacestore.RefUpdate{{Name: cloudRef, Old: old, New: commit}},
		ObjectFormat: workspacestore.ObjectFormatSHA1,
	})
	if err != nil {
		return 0, fmt.Errorf("publish %s: %w", cloudRef, err)
	}
	return published.Seq, nil
}

type byteReader struct {
	data []byte
	off  int
}

func readerOf(data []byte) io.Reader { return &byteReader{data: data} }

func (r *byteReader) Read(p []byte) (int, error) {
	if r.off >= len(r.data) {
		return 0, io.EOF
	}
	n := copy(p, r.data[r.off:])
	r.off += n
	return n, nil
}

// writeQuestionAndAnswer adds the turn's two message groups to the thread as a
// local turn's commit does (repos/local_turns.go): the question by the
// conversation's user participant, the answer by its application (or dummy)
// participant, paired by reply_to_id, the answer's task_id empty. It returns
// the answer's uuid.
func writeQuestionAndAnswer(ctx context.Context, pool *pgxpool.Pool, project objectids.ProjectID, conversation string) (string, error) {
	schema := tenantschema.QuoteOrInvalid(project.String())
	tx, err := pool.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var conversationID objectids.ConversationID
	var userID, answeringID objectids.ParticipantID
	err = tx.QueryRow(ctx, fmt.Sprintf(`
SELECT conversation.id, author.id, answering.id
FROM %[1]s.chat_conversations AS conversation
JOIN %[1]s.chat_participant_mapping AS author_mapping ON author_mapping.conversation_id = conversation.id
JOIN %[1]s.chat_participants AS author ON author.id = author_mapping.participant_id AND author.entity_name = 'user'
JOIN LATERAL (
    SELECT participant.id
    FROM %[1]s.chat_participant_mapping AS mapping
    JOIN %[1]s.chat_participants AS participant ON participant.id = mapping.participant_id
    WHERE mapping.conversation_id = conversation.id AND participant.entity_name IN ('application', 'dummy')
    ORDER BY (participant.entity_name = 'application') DESC, participant.seq
    LIMIT 1
) AS answering ON TRUE
WHERE conversation.id = $1::uuid
ORDER BY author.seq
LIMIT 1`, schema), conversation).Scan(&conversationID, &userID, &answeringID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", errors.New("the conversation has no user participant and answering participant")
	}
	if err != nil {
		return "", fmt.Errorf("resolve the participants: %w", err)
	}
	var questionID objectids.MessageID
	var questionAt time.Time
	if err := tx.QueryRow(ctx, fmt.Sprintf(`
INSERT INTO %[1]s.chat_message_group
    (id, author_participant_id, conversation_id, sent_to_id, meta, is_streaming, created_at)
VALUES ($1::uuid, $2, $3, $4, '{}'::jsonb, FALSE, GREATEST(
    clock_timestamp() AT TIME ZONE 'UTC',
    (SELECT max(created_at) + interval '1 millisecond' FROM %[1]s.chat_message_group WHERE conversation_id = $3)))
RETURNING id, created_at`, schema), uuid.NewString(), userID, conversationID, answeringID).Scan(&questionID, &questionAt); err != nil {
		return "", fmt.Errorf("insert the question: %w", err)
	}
	if err := insertText(ctx, tx, schema, questionID, "change the README"); err != nil {
		return "", err
	}
	answer := uuid.NewString()
	var answerID objectids.MessageID
	if err := tx.QueryRow(ctx, fmt.Sprintf(`
INSERT INTO %[1]s.chat_message_group
    (id, author_participant_id, conversation_id, reply_to_id, meta, is_streaming, created_at)
VALUES ($1::uuid, $2, $3, $4, '{}'::jsonb, FALSE, $5::timestamp + interval '1 millisecond')
RETURNING id`, schema), answer, answeringID, conversationID, questionID, questionAt).Scan(&answerID); err != nil {
		return "", fmt.Errorf("insert the answer: %w", err)
	}
	if err := insertText(ctx, tx, schema, answerID, "Done: README.md and src/cloud.rs changed."); err != nil {
		return "", err
	}
	if err := tx.Commit(ctx); err != nil {
		return "", err
	}
	return answer, nil
}

func insertText(ctx context.Context, tx pgx.Tx, schema string, groupID objectids.MessageID, content string) error {
	if _, err := tx.Exec(ctx, fmt.Sprintf(`
WITH item AS (
    INSERT INTO %[1]s.chat_message_items (id, item_type, order_index, meta, message_group_id, created_at)
    VALUES (gen_random_uuid(), 'text_message', 0, '{}'::jsonb, $1, now() AT TIME ZONE 'UTC')
    RETURNING id
)
INSERT INTO %[1]s.chat_messages_text (id, content) SELECT item.id, $2 FROM item`, schema), groupID, content); err != nil {
		return fmt.Errorf("insert the message text: %w", err)
	}
	return nil
}

func newExecutionID() (string, error) {
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw), nil
}

// waitFor blocks until the file exists.
func waitFor(ctx context.Context, path string) error {
	for {
		if _, err := os.Stat(path); err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("waiting for %s: %w", path, ctx.Err())
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// printRows prints the rows of query as JSON strings (NULL is "").
func printRows(ctx context.Context, dsn, query string) error {
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return fmt.Errorf("connect: %w", err)
	}
	defer func() { _ = conn.Close(ctx) }()
	rows, err := conn.Query(ctx, query)
	if err != nil {
		return err
	}
	defer rows.Close()
	out := [][]string{}
	for rows.Next() {
		values, err := rows.Values()
		if err != nil {
			return err
		}
		row := make([]string, len(values))
		for i, value := range values {
			row[i] = text(value)
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(out)
}

func text(value any) string {
	switch v := value.(type) {
	case nil:
		return ""
	case string:
		return v
	case []byte:
		return string(v)
	case [16]byte: // a uuid column
		return uuid.UUID(v).String()
	case time.Time:
		return v.UTC().Format(time.RFC3339Nano)
	case bool, int16, int32, int64, float32, float64:
		return fmt.Sprint(v)
	default:
		if encoded, err := json.Marshal(v); err == nil {
			return string(encoded)
		}
		return fmt.Sprint(v)
	}
}
