package repos

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/conversationactivity"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/chatactivity"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/tenantschema"
)

// ConversationActivityRepo reads the committed state a conversation activity
// frame carries (client contract 1.12): the conversation's list-row activity
// and the audience that may see it, by the visibility rule of the list
// (chatauthority.Predicate, Listing):
//
//   - a public conversation: every member who may list conversations
//     (Audience.Project; the SSE stream checks the permission);
//   - a private one: its user participants, and the project admins when it
//     has at least one user participant (the admin listing rule).
type ConversationActivityRepo struct {
	pool *pgxpool.Pool
}

var _ conversationactivity.Store = (*ConversationActivityRepo)(nil)

func NewConversationActivityRepo(pool *pgxpool.Pool) *ConversationActivityRepo {
	if pool == nil {
		return nil
	}
	return &ConversationActivityRepo{pool: pool}
}

// ConversationByUUID reads the conversation with that GUID (the chat has one
// identifier; the name stays for the callers).
func (r *ConversationActivityRepo) ConversationByUUID(ctx context.Context, projectID objectids.ProjectID, conversationUUID string) (conversationactivity.Snapshot, bool, error) {
	if _, ok := objectids.Param[objectids.ConversationID](conversationUUID); !ok {
		return conversationactivity.Snapshot{}, false, nil
	}
	return r.snapshot(ctx, projectID, "c.id = $1::uuid", conversationUUID)
}

// ConversationByMessage reads the conversation that holds the message group.
func (r *ConversationActivityRepo) ConversationByMessage(ctx context.Context, projectID objectids.ProjectID, messageUUID string) (conversationactivity.Snapshot, bool, error) {
	if _, ok := objectids.Param[objectids.MessageID](messageUUID); !ok {
		return conversationactivity.Snapshot{}, false, nil
	}
	s, err := tenantschema.Quote(projectID.String())
	if err != nil {
		return conversationactivity.Snapshot{}, false, err
	}
	return r.snapshot(ctx, projectID, fmt.Sprintf(
		"c.id = (SELECT g.conversation_id FROM %s.chat_message_group g WHERE g.id = $1::uuid)", s), messageUUID)
}

// ConversationByExecution reads the conversation an agent execution answers
// in: its binding's client stream (the conversation uuid) and its job's
// projection project.
func (r *ConversationActivityRepo) ConversationByExecution(ctx context.Context, executionID string) (conversationactivity.Snapshot, bool, error) {
	var stream string
	var projectID objectids.ProjectID
	err := r.pool.QueryRow(ctx, `SELECT binding.client_stream_id, job.projection_project_id
		FROM elitea_runtime.agent_execution_jobs binding
		JOIN elitea_runtime.execution_jobs job
		  ON job.execution_id = binding.execution_id AND job.generation = binding.generation
		WHERE binding.execution_id = $1
		ORDER BY binding.generation DESC LIMIT 1`, executionID).Scan(&stream, &projectID)
	if errors.Is(err, pgx.ErrNoRows) {
		return conversationactivity.Snapshot{}, false, nil
	}
	if err != nil {
		return conversationactivity.Snapshot{}, false, fmt.Errorf("conversation activity: execution: %w", err)
	}
	return r.ConversationByUUID(ctx, projectID, stream)
}

// snapshot reads one conversation selected by where (alias c, $1 bound to
// arg) with its audience and activity.
func (r *ConversationActivityRepo) snapshot(ctx context.Context, projectID objectids.ProjectID, where string, arg any) (conversationactivity.Snapshot, bool, error) {
	project := projectID.String()
	s, err := tenantschema.Quote(project)
	if err != nil {
		return conversationactivity.Snapshot{}, false, err
	}
	var (
		id            objectids.ConversationID
		uuid, source  string
		private       bool
		hidden        bool
		users         []objectids.UserID
		hasUserMember bool
	)
	err = r.pool.QueryRow(ctx, fmt.Sprintf(`SELECT c.id, c.id::text, COALESCE(c.source, ''), c.is_private,
		COALESCE(c.meta->>'is_hidden', '') = 'true',
		ARRAY(SELECT DISTINCT (p.entity_meta->>'id')::uuid
		        FROM %[1]s.chat_participant_mapping m
		        JOIN %[1]s.chat_participants p ON p.id = m.participant_id
		       WHERE m.conversation_id = c.id AND p.entity_name = 'user'
		         AND p.entity_meta->>'id' ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'),
		EXISTS (SELECT 1 FROM %[1]s.chat_participant_mapping m
		        JOIN %[1]s.chat_participants p ON p.id = m.participant_id
		       WHERE m.conversation_id = c.id AND p.entity_name = 'user')
		FROM %[1]s.chat_conversations c WHERE %[2]s`, s, where), arg).
		Scan(&id, &uuid, &source, &private, &hidden, &users, &hasUserMember)
	if errors.Is(err, pgx.ErrNoRows) {
		return conversationactivity.Snapshot{}, false, nil
	}
	if err != nil {
		return conversationactivity.Snapshot{}, false, fmt.Errorf("conversation activity: conversation: %w", err)
	}
	audience := conversationactivity.Audience{Project: !private}
	if private {
		audience.Users = users
		if hasUserMember {
			admins, err := r.projectAdmins(ctx, projectID)
			if err != nil {
				return conversationactivity.Snapshot{}, false, err
			}
			audience.Users = mergeUserIDs(audience.Users, admins)
		}
	}
	activity, err := chatactivity.Load(ctx, r.pool, s, objectids.UserID{}, []objectids.ConversationID{id})
	if err != nil {
		return conversationactivity.Snapshot{}, false, err
	}
	a, ok := activity[id]
	if !ok {
		return conversationactivity.Snapshot{}, false, nil
	}
	return conversationactivity.Snapshot{
		ProjectID: projectID,
		Audience:  audience,
		Hidden:    hidden,
		Frame: conversationactivity.Frame{
			ConversationID:   id,
			ConversationUUID: uuid,
			Source:           source,
			State:            a.State,
			Since:            chatactivity.FormatTime(a.Since),
			LastActivityAt:   chatactivity.FormatTime(a.LastActivityAt),
		},
	}, true, nil
}

// projectAdmins reads the project's admins, by the role rule chatauthority
// applies. An absent role projection has no admins.
func (r *ConversationActivityRepo) projectAdmins(ctx context.Context, projectID objectids.ProjectID) ([]objectids.UserID, error) {
	var present bool
	if err := r.pool.QueryRow(ctx, `SELECT to_regclass('public.auth_core__project_user_role') IS NOT NULL
		AND to_regclass('public.auth_core__project_role') IS NOT NULL`).Scan(&present); err != nil {
		return nil, fmt.Errorf("conversation activity: role projection: %w", err)
	}
	if !present {
		return nil, nil
	}
	rows, err := r.pool.Query(ctx, `SELECT DISTINCT assignment.user_id
		FROM public.auth_core__project_user_role assignment
		JOIN public.auth_core__project_role role ON role.id = assignment.role_id AND role.project_id = assignment.project_id
		WHERE assignment.project_id = $1 AND lower(role.name) IN ('admin', 'super_admin')`, projectID)
	if err != nil {
		return nil, fmt.Errorf("conversation activity: admins: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[objectids.UserID])
}

func mergeUserIDs(a, b []objectids.UserID) []objectids.UserID {
	seen := map[objectids.UserID]bool{}
	out := make([]objectids.UserID, 0, len(a)+len(b))
	for _, list := range [][]objectids.UserID{a, b} {
		for _, id := range list {
			if id.Valid() && !seen[id] {
				seen[id] = true
				out = append(out, id)
			}
		}
	}
	return out
}
