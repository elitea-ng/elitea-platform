package repos

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/conversations"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/applicationcomposition"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/contextsettings"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/chatauthority"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/publicproject"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

type ConversationsRepo struct {
	pool *pgxpool.Pool
}

func NewConversationsRepo(pool *pgxpool.Pool) *ConversationsRepo {
	return &ConversationsRepo{pool: pool}
}

func (r *ConversationsRepo) List(ctx context.Context, projectID string, page, pageSize int) (conversations.ListResponse, error) {
	s := schema(projectID)

	var total int
	countQ := fmt.Sprintf(`SELECT COUNT(*) FROM %s.chat_conversations`, s)
	if err := r.pool.QueryRow(ctx, countQ).Scan(&total); err != nil {
		return conversations.ListResponse{Items: []conversations.Conversation{}, Total: 0, Page: page, PageSize: pageSize}, nil
	}

	offset := (page - 1) * pageSize
	q := fmt.Sprintf(`
		SELECT c.id::text, c.name, c.id::text, c.author_id, c.created_at, COALESCE(c.updated_at, c.created_at),
			(SELECT COUNT(*) FROM %s.chat_message_group mg WHERE mg.conversation_id = c.id)
		FROM %s.chat_conversations c
		ORDER BY c.updated_at DESC NULLS LAST, c.created_at DESC
		LIMIT $1 OFFSET $2`, s, s)

	rows, err := r.pool.Query(ctx, q, pageSize, offset)
	if err != nil {
		return conversations.ListResponse{Items: []conversations.Conversation{}, Total: 0, Page: page, PageSize: pageSize}, nil
	}
	defer rows.Close()

	var items []conversations.Conversation
	for rows.Next() {
		var c conversations.Conversation
		var authorID objectids.UserID
		if err := rows.Scan(&c.ID, &c.Name, &c.UUID, &authorID, &c.CreatedAt, &c.UpdatedAt, &c.MessageCount); err != nil {
			continue
		}
		c.ProjectID = projectID
		c.CreatedBy = authorID.String()
		items = append(items, c)
	}
	if items == nil {
		items = []conversations.Conversation{}
	}

	totalPages := total / pageSize
	if total%pageSize > 0 {
		totalPages++
	}

	return conversations.ListResponse{
		Items:      items,
		Total:      total,
		Page:       page,
		PageSize:   pageSize,
		TotalPages: totalPages,
	}, nil
}

// idPredicate says whether a conversation identifier is a chat GUID, and the
// predicate that addresses it. The chat has one identifier, its GUID
// (ADR-0068), so there is no second column and no numeric form: a number, a
// GUID in upper case, the nil GUID or any other text names no row and is a 404,
// the same answer as for a GUID nobody has.
func idPredicate(conversationID string) (predicate string, ok bool) {
	if _, ok := objectids.Param[objectids.ConversationID](conversationID); !ok {
		return "", false
	}
	return "c.id = $1::uuid", true
}

// resolveConversationID maps the identifier a route carries onto the chat id
// the child tables hold, and proves the chat is in this project's schema.
//
// DEFECT #599: every conversation child table — chat_message_group,
// chat_messages, chat_participant_mapping, chat_selected_conversations — keys
// on `conversation_id integer`, a FK to chat_conversations.id. The repository
// passed the raw route parameter into those comparisons, but the routes are
// not uniform: /messages/prompt_lib/{projectID}/{conversationID} is called
// with the conversation UUID (apps/elitea-web .../messageApi.ts), while
// /participants/... is called with the numeric id. Comparing an integer column
// to a UUID makes Postgres raise `invalid input syntax for type integer`, so
// ListMessages returned an empty transcript for every conversation and
// DeleteMessages answered 500. Resolving here, once, means both forms address
// the same row and no caller has to know which form its route uses.
//
// An identifier that is neither form, or that names no conversation, is a 404:
// no row can ever carry it.
func (r *ConversationsRepo) resolveConversationID(ctx context.Context, projectID, conversationID string) (objectids.ConversationID, error) {
	predicate, ok := idPredicate(conversationID)
	if !ok {
		return objectids.ConversationID{}, apierr.NotFound("conversation not found")
	}
	q := fmt.Sprintf(`SELECT c.id FROM %s.chat_conversations c WHERE %s`, schema(projectID), predicate)
	var id objectids.ConversationID
	if err := r.pool.QueryRow(ctx, q, conversationID).Scan(&id); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return objectids.ConversationID{}, apierr.NotFound("conversation not found")
		}
		return objectids.ConversationID{}, fmt.Errorf("conversations: resolve conversation id: %w", err)
	}
	return id, nil
}

func (r *ConversationsRepo) Get(ctx context.Context, projectID, conversationID string) (conversations.Conversation, error) {
	s := schema(projectID)
	predicate, ok := idPredicate(conversationID)
	if !ok {
		return conversations.Conversation{}, apierr.NotFound("conversation not found")
	}

	q := fmt.Sprintf(`
		SELECT c.id::text, c.name, c.id::text, c.author_id, c.folder_id::text, c.created_at, COALESCE(c.updated_at, c.created_at),
			c.meta, c.is_private,COALESCE(c.source,''),COALESCE(c.instructions,''),
			(SELECT COUNT(*) FROM %s.chat_message_group mg WHERE mg.conversation_id = c.id)
		FROM %s.chat_conversations c WHERE %s`, s, s, predicate)

	var c conversations.Conversation
	var authorID objectids.UserID
	var folderID *string
	var metaBytes []byte
	var isPrivate bool
	err := r.pool.QueryRow(ctx, q, conversationID).Scan(
		&c.ID, &c.Name, &c.UUID, &authorID, &folderID, &c.CreatedAt, &c.UpdatedAt, &metaBytes, &isPrivate, &c.Source, &c.Instructions, &c.MessageCount,
	)
	if err != nil {
		if err == pgx.ErrNoRows {
			return conversations.Conversation{}, apierr.NotFound("conversation not found")
		}
		return conversations.Conversation{}, fmt.Errorf("conversations: get: %w", err)
	}
	c.ProjectID = projectID
	c.CreatedBy = authorID.String()
	c.FolderID = folderID
	c.Meta = decodeConversationMeta(metaBytes)
	c.IsPrivate = &isPrivate
	return c, nil
}

// decodeConversationMeta reads the `meta` jsonb column.
//
// A document this repository cannot parse reads as "no settings", not as an
// error: the column is written by this service and by the legacy runtime before
// it, and a details request must still answer with the conversation's name and
// participants when one legacy row holds something unexpected.
func decodeConversationMeta(raw []byte) map[string]any {
	if len(raw) == 0 {
		return nil
	}
	var meta map[string]any
	if err := json.Unmarshal(raw, &meta); err != nil {
		return nil
	}
	return meta
}

func (r *ConversationsRepo) ListParticipants(ctx context.Context, projectID, conversationID string) ([]conversations.Participant, error) {
	s := schema(projectID)
	id, err := r.resolveConversationID(ctx, projectID, conversationID)
	if err != nil {
		return nil, err
	}
	// The auth_core__user join resolves a DISPLAY NAME for user participants.
	// The REST attach path stores only `entity_meta.id` (the user id
	// the resolver's author join needs), and the participant writer records
	// its own disclosed gap: "The legacy runtime also resolves a user name ... this
	// repository does not perform that lookup" (participantDisplayMeta). The
	// transcript's author captions read `meta.user_name` off THIS payload, so
	// without the lookup every author renders as "User <n>".
	//
	// Probe-guarded, not assumed: auth_core__user is BOOTSTRAP-owned
	// (001_initial.sql), not part of the shared migration corpus this
	// repository's RunMigrations applies — a corpus-only database (the
	// integration suite is one) has chat_participants and no auth table, and
	// an unguarded join would turn every participants read into 42P01 there.
	// Same arrangement as the application_tools probe in applications.go: a
	// display name is an enrichment, and its absence must never take the
	// payload down with it.
	authorIdentityJoin := ""
	authorIdentityColumns := "'', ''"
	var authTable *string
	if err := r.pool.QueryRow(ctx, `SELECT to_regclass('auth_core__user')::text`).Scan(&authTable); err == nil && authTable != nil {
		authorIdentityColumns = "COALESCE(au.name, ''), COALESCE(au.email, '')"
		authorIdentityJoin = `
		LEFT JOIN auth_core__user au
			ON p.entity_name = 'user'
			AND au.id = CASE WHEN p.entity_meta->>'id' ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' THEN (p.entity_meta->>'id')::uuid END`
	}
	q := fmt.Sprintf(`
		SELECT p.id, p.entity_name, p.entity_meta, p.meta, pm.entity_settings,
			p.kind, pm.persona,
			%s
		FROM %s.chat_participant_mapping pm
		JOIN %s.chat_participants p ON p.id = pm.participant_id%s
		WHERE pm.conversation_id = $1
		ORDER BY pm.id`, authorIdentityColumns, s, s, authorIdentityJoin)

	rows, err := r.pool.Query(ctx, q, id)
	if err != nil {
		return nil, fmt.Errorf("conversations: list participants: %w", err)
	}
	defer rows.Close()

	var items []conversations.Participant
	for rows.Next() {
		var p conversations.Participant
		var entityMeta, meta, entitySettings []byte
		var authorName, authorEmail string
		var persona []byte
		if err := rows.Scan(&p.ID, &p.EntityName, &entityMeta, &meta, &entitySettings, &p.Kind, &persona, &authorName, &authorEmail); err != nil {
			return nil, fmt.Errorf("conversations: scan participant: %w", err)
		}
		if entityMeta != nil {
			_ = json.Unmarshal(entityMeta, &p.EntityMeta) // best-effort: DB column is trusted JSON
		}
		if p.EntityMeta == nil {
			p.EntityMeta = map[string]any{}
		}
		if persona != nil {
			_ = json.Unmarshal(persona, &p.Persona) // best-effort: a CHECK keeps it an object
		}
		if meta != nil {
			_ = json.Unmarshal(meta, &p.Meta) // best-effort: DB column is trusted JSON
		}
		if p.Meta == nil {
			p.Meta = map[string]any{}
		}
		// Overlay, never overwrite: a participant that already carries a
		// user_name (the socket-era writer resolved one) keeps it, and a user
		// the auth table no longer holds stays as stored — the reader then
		// renders its own "no longer available" state.
		if p.EntityName == "user" {
			if existing, _ := p.Meta["user_name"].(string); existing == "" {
				if authorName != "" {
					p.Meta["user_name"] = authorName
				} else if authorEmail != "" {
					p.Meta["user_name"] = authorEmail
				}
			}
		}
		if entitySettings != nil {
			_ = json.Unmarshal(entitySettings, &p.EntitySettings) // best-effort: DB column is trusted JSON
		}
		if p.EntitySettings == nil {
			p.EntitySettings = map[string]any{}
		}
		items = append(items, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("conversations: read participants: %w", err)
	}
	if items == nil {
		items = []conversations.Participant{}
	}
	r.enrichAgentParticipantTools(ctx, s, items)
	r.enrichAgentParticipantPublication(ctx, s, items)
	r.enrichParticipantNesting(ctx, s, items)
	r.enrichToolkitParticipantDeletion(ctx, s, items)
	return items, nil
}

// enrichParticipantNesting tells the participant list which agents and
// pipelines an ad-hoc turn does not offer to the chat model (PLAN §8.8): a
// participant valid as a root that does not fit below the chat model, together
// with the ones before it, runs only when selected directly. The fields are the
// ones the legacy read served (EliteaUI's isSkippedContainerParticipant gate,
// `1 + tiers > max`):
//   - meta.agent_subtree_tiers: the participant's own agent tiers (pipelines
//     consume none), or max_agent_nesting_tiers when it is not offered;
//   - meta.max_agent_nesting_tiers: applicationcomposition.MaxAgentTiers;
//   - meta.is_container: it reaches other agents, or it is not offered.
//
// It judges exactly the participants an ad-hoc turn offers (the conversation's
// own project, a name, in participant order) with the check the turn's start
// applies (filterCurrentAdhocApplicationNesting), in the conversation's own
// schema, so the warning and the turn cannot disagree. Participants of another
// project are never offered to the chat model and get no fields. A failed read
// leaves the participants as read (the keys absent), like the enrichments above.
func (r *ConversationsRepo) enrichParticipantNesting(ctx context.Context, s string, items []conversations.Participant) {
	var candidates []applicationcomposition.Identity
	var indexes []int
	for i := range items {
		if items[i].EntityName != participantEntityApplication {
			continue
		}
		applicationID, okApplication := guidOf[objectids.ApplicationID](items[i].EntityMeta["id"])
		versionID, okVersion := participantVersionID(items[i].EntitySettings)
		project, okProject := guidOf[objectids.ProjectID](items[i].EntityMeta["project_id"])
		name, _ := items[i].Meta["name"].(string)
		if !okApplication || !okVersion || !okProject || name == "" || schema(project.String()) != s {
			continue
		}
		candidates = append(candidates, applicationcomposition.Identity{ApplicationID: applicationID, VersionID: versionID})
		indexes = append(indexes, i)
	}
	if len(candidates) == 0 {
		return
	}
	fits, err := applicationcomposition.ChatToolFits(ctx, NewCompositionSource(r.pool, s), candidates)
	if err != nil {
		return
	}
	for k, i := range indexes {
		items[i].Meta["agent_subtree_tiers"] = fits[k].Tiers
		items[i].Meta["max_agent_nesting_tiers"] = applicationcomposition.MaxAgentTiers
		items[i].Meta["is_container"] = !fits[k].Fits || fits[k].Tiers > 1
	}
}

// enrichAgentParticipantPublication answers, for each agent participant,
// whether the version this conversation is bound to has been WITHDRAWN from the
// catalogue (#972).
//
// # WHY THE SERVER HAS TO SAY IT
//
// The chat surface used to derive this itself, from the agent's version LIST:
// a withdrawal does not delete the published clone, it reverts it to a draft
// and renames it with a `-withdrawn-` marker, so `status != 'published' && name
// contains the marker` is a correct reading of what the server writes.
//
// It is correct and it is unreachable. The version list arrives only from
// `useActiveParticipantDetails`, which fires only once a participant has been
// SELECTED in the chat box — and opening a conversation selects nothing: the
// active participant is restored from localStorage, so a conversation opened in
// a fresh browser (or created through the API, as the journey does) has none.
// The guard therefore short-circuited on `activeParticipantVersions === undefined`
// and a conversation whose agent was withdrawn looked entirely live: no notice,
// an editable composer, an enabled Send. Worse, for a participant bound into
// the PUBLIC project the list never arrives at all — the public-application read
// serves `version_details` and no `versions` array — so the client-side
// derivation could not be made to work there by arming the fetch either.
//
// The conversation read already returns the participant. Saying it HERE makes
// the notice a property of the conversation, which is what it is, instead of a
// property of a selection the reader has not made yet.
//
// # THE SIGNAL
//
// `meta.version_withdrawn` is the boolean a reader acts on, and
// `meta.version_status` is the raw status beside it so a client can tell
// "withdrawn" from "this agent was never published" without a second read.
// Both halves of the marker are required, exactly as the client's derivation
// required them: an ordinary private agent's version is a draft too, and
// treating every draft as withdrawn would put this notice on most conversations
// in the product.
//
// EVERY FAILURE DEGRADES THE PARTICIPANT, NEVER THE CONVERSATION, on the same
// terms as the tool enrichment above: a missing version, a tenant without the
// table, a scan that fails — each leaves the participant as read. The key is
// then ABSENT rather than `false`, so a client can distinguish "not resolved"
// from "resolved, and not withdrawn"; announcing `false` on a failed read is
// how a withdrawn agent would go on looking live.
//
// # WHICH SCHEMA ANSWERS (#3438)
//
// Version ids are per-schema serials, so a participant is read in the schema
// of ITS project (`entity_meta.project_id`), never blindly in the
// conversation's: a Marketplace agent ("Try in chat") is bound to the public
// project's twin, and its version 10 is not this project's version 10. Two
// schemas are read: the conversation's own (and a participant that names no
// project, as older writers stored it) and the public project's catalogue.
// A participant of any other project is not read at all, so its keys stay
// absent: the participant document is written by clients, and the
// conversation's reader has no standing in that project. (Before #3438 such a
// participant was read in the conversation's schema, which described some
// other agent's version with the same serial.) A participant whose
// `project_id` is not a GUID keeps that older reading in the conversation's
// schema.
//
// A row counts only when it belongs to the participant's application, when
// both are known; a row of another application leaves the keys absent.
//
// A MARKETPLACE TWIN THAT IS GONE IS WITHDRAWN. Unpublish deletes the public
// twin rather than reverting it (`api/v2/eliteacore.removeCatalogTwins`).
// The other paths that remove a twin are its source being taken down
// (deleting the source agent or version, the workforce ladder's twin
// removal); in each the Marketplace no longer serves that version and a turn
// cannot run it, so "no longer available" is the true reading. So a
// public-project participant in another project's conversation whose version
// row is absent reads `version_withdrawn: true` (with no `version_status`:
// there is no row to read one from). A row that fails to scan fails the whole
// read, so it never reads as absent. In the public project's own chats the agent
// is a local one, and a missing version keeps the "gone" reading below.
func (r *ConversationsRepo) enrichAgentParticipantPublication(
	ctx context.Context,
	s string,
	items []conversations.Participant,
) {
	public := schema(publicproject.IDString())
	groups := map[string]map[objectids.ApplicationVersionID][]int{}
	for i := range items {
		if items[i].EntityName != participantEntityApplication {
			continue
		}
		versionID, ok := participantVersionID(items[i].EntitySettings)
		if !ok {
			continue
		}
		target, ok := participantPublicationSchema(items[i], s, public)
		if !ok {
			continue
		}
		if groups[target] == nil {
			groups[target] = map[objectids.ApplicationVersionID][]int{}
		}
		groups[target][versionID] = append(groups[target][versionID], i)
	}
	for target, byVersion := range groups {
		resolved, ok := r.readParticipantPublications(ctx, target, byVersion)
		if !ok {
			continue // no application_versions on this tenant: participants stand as read
		}
		twinRemovedReadsWithdrawn := target == public && target != s
		for versionID, indexes := range byVersion {
			state, found := resolved[versionID]
			for _, i := range indexes {
				switch {
				case found && publicationBelongsTo(items[i], state.application):
					applyParticipantPublication(&items[i], s, state)
				case !found && twinRemovedReadsWithdrawn:
					markRemovedTwinWithdrawn(&items[i])
				}
				// Otherwise the keys stay absent: a version that is GONE has
				// its own reader (`isActiveParticipantVersionMissing`), and a
				// row of another application or one that failed to scan is
				// not resolved.
			}
		}
	}
}

// versionPublication is what one application_versions row says about the
// participants bound to it.
type versionPublication struct {
	status      string
	withdrawn   bool
	application objectids.ApplicationID
	pack        map[string]any
	// name is the application's CURRENT name (#2096, #2118). A participant
	// stores the name it had when it was attached; a later rename never
	// reached it, so the rail and the chat kept showing the creation name.
	name      string
	agentType string
}

// participantPublicationSchema answers the schema a participant's version is
// read in: the conversation's own schema for its own agents (and for a
// participant that names no project), the public schema for a Marketplace
// agent, and nothing for an agent of any other project.
func participantPublicationSchema(item conversations.Participant, s, public string) (string, bool) {
	raw, present := item.EntityMeta["project_id"]
	if !present || raw == nil {
		return s, true
	}
	project, ok := guidOf[objectids.ProjectID](raw)
	if !ok {
		return s, true
	}
	switch target := schema(project.String()); target {
	case s, public:
		return target, true
	default:
		return "", false
	}
}

// publicationBelongsTo reports whether a version row of the application
// `application` may answer for this participant: it may not when both ids are
// known and differ.
func publicationBelongsTo(item conversations.Participant, application objectids.ApplicationID) bool {
	applicationID, ok := guidOf[objectids.ApplicationID](item.EntityMeta["id"])
	return !ok || application.IsZero() || application == applicationID
}

// markRemovedTwinWithdrawn records that a Marketplace participant's twin was
// removed by Unpublish.
func markRemovedTwinWithdrawn(item *conversations.Participant) {
	if item.Meta == nil {
		item.Meta = map[string]any{}
	}
	item.Meta["version_withdrawn"] = true
}

// readParticipantPublications reads the versions of byVersion in schema
// target. ok is false when the read failed, so the caller leaves the
// participants as read.
func (r *ConversationsRepo) readParticipantPublications(
	ctx context.Context,
	target string,
	byVersion map[objectids.ApplicationVersionID][]int,
) (map[objectids.ApplicationVersionID]versionPublication, bool) {
	versionIDs := make([]objectids.ApplicationVersionID, 0, len(byVersion))
	for versionID := range byVersion {
		versionIDs = append(versionIDs, versionID)
	}

	// `meta->>'withdrawn_from_name'` is written by the same UPDATE that renames
	// the version (api/v2/eliteacore/unpublish_name_release.go), and it is the
	// UNAMBIGUOUS half: the rename is best-effort and can collide its way to a
	// name the marker never reached, while the meta key is written or the whole
	// statement is not. The name marker stays as the fallback for versions
	// withdrawn before that key existed.
	//
	// The same row answers the avatar pack (ADR-0050 decision 6, #1856): it
	// used to be a third round trip over these very ids.
	rows, err := r.pool.Query(ctx, fmt.Sprintf(`
		SELECT av.id, COALESCE(av.status, ''), COALESCE(av.name, ''),
		       COALESCE(av.meta->>'withdrawn_from_name', ''),
		       av.application_id,
		       CASE WHEN jsonb_typeof(av.avatar_pack) = 'object' THEN av.avatar_pack::text END,
		       (SELECT a.name FROM %[1]s.applications a WHERE a.id = av.application_id),
		       COALESCE(av.agent_type, '')
		FROM %[1]s.application_versions av
		WHERE av.id = ANY($1::uuid[])`, target), versionIDs)
	if err != nil {
		return nil, false
	}
	defer rows.Close()

	resolved := map[objectids.ApplicationVersionID]versionPublication{}
	for rows.Next() {
		var versionID objectids.ApplicationVersionID
		var status, name, withdrawnFrom, agentType string
		var applicationID *objectids.ApplicationID
		var rawPack, applicationName *string
		if err := rows.Scan(&versionID, &status, &name, &withdrawnFrom, &applicationID, &rawPack, &applicationName, &agentType); err != nil {
			// A row that is present but unreadable must never read as an
			// ABSENT twin (withdrawn), and its id cannot be trusted either,
			// so the whole read stands as failed: participants as read.
			return nil, false
		}
		state := versionPublication{
			status: status,
			withdrawn: status != applicationVersionStatusPublished &&
				(withdrawnFrom != "" || strings.Contains(name, withdrawnVersionNameMarker)),
			agentType: strings.TrimSpace(agentType),
		}
		if applicationID != nil {
			state.application = *applicationID
		}
		if applicationName != nil {
			state.name = *applicationName
		}
		if rawPack != nil {
			var pack map[string]any
			if json.Unmarshal([]byte(*rawPack), &pack) == nil {
				state.pack = pack
			}
		}
		resolved[versionID] = state
	}
	if rows.Err() != nil {
		return nil, false
	}
	return resolved, true
}

// applyParticipantPublication writes a resolved version's state onto one
// participant. The publication keys apply to every participant read in its
// own schema; the name, the avatar pack and the agent type only to an agent of
// the conversation's own project (participantOwnsVersion).
func applyParticipantPublication(item *conversations.Participant, s string, state versionPublication) {
	if item.Meta == nil {
		item.Meta = map[string]any{}
	}
	item.Meta["version_status"] = state.status
	item.Meta["version_withdrawn"] = state.withdrawn
	applyResolvedAgentType(item, s, state.application, state.agentType)
	owns := participantOwnsVersion(*item, s, state.application)
	if state.name != "" && owns {
		if item.EntityMeta == nil {
			item.EntityMeta = map[string]any{}
		}
		item.Meta["name"] = state.name
		item.EntityMeta["name"] = state.name
	}
	if state.pack != nil && owns {
		if item.Persona == nil {
			item.Persona = map[string]any{}
		}
		// Client contract 1.49 (#1881): the object goes under its own
		// key. `persona.avatar_pack` is the string contract 1.38
		// reserved; 1.46 to 1.48 put the object there, which a strict
		// codegen client could reject with the whole participant.
		item.Persona[participantAvatarPackKey] = state.pack
	}
}

// applyResolvedAgentType enriches `entity_settings.agent_type` from the owned
// application version when missing/empty in the mapping JSONB, without
// overwriting an explicit value or touching cross-project participants.
func applyResolvedAgentType(item *conversations.Participant, s string, application objectids.ApplicationID, agentType string) {
	trimmed := strings.TrimSpace(agentType)
	if item == nil || trimmed == "" || !participantOwnsVersion(*item, s, application) {
		return
	}
	if item.EntitySettings == nil {
		item.EntitySettings = map[string]any{}
	}
	if existing, ok := item.EntitySettings["agent_type"].(string); ok && strings.TrimSpace(existing) != "" {
		return
	}
	item.EntitySettings["agent_type"] = trimmed
}

// mergePreservedAgentType returns a shallow clone of `settings` with
// `agent_type` preserved from `resolvedAgentType` (preferred) or `existing`
// when missing/blank in `settings`.
func mergePreservedAgentType(settings, existing map[string]any, resolvedAgentType string) map[string]any {
	merged := make(map[string]any, len(settings)+1)
	for k, v := range settings {
		merged[k] = v
	}
	if current, ok := merged["agent_type"].(string); ok && strings.TrimSpace(current) != "" {
		return merged
	}
	if trimmed := strings.TrimSpace(resolvedAgentType); trimmed != "" {
		merged["agent_type"] = trimmed
		return merged
	}
	if prev, ok := existing["agent_type"].(string); ok && strings.TrimSpace(prev) != "" {
		merged["agent_type"] = strings.TrimSpace(prev)
	}
	return merged
}

// participantAvatarPackKey is the persona key the avatar pack is served
// under (client contract 1.49).
const participantAvatarPackKey = "avatar_pack_v1"

// participantOwnsVersion is the avatar pack's guard (ADR-0050 decision 6).
// The pack reaches the persona as `persona.avatar_pack_v1`, read live rather
// than snapshotted like the rest of the persona: a pack names
// content-addressed media, so a new still shows from the next read, and the
// client falls back to `entity_settings.icon_meta` without one. Version ids
// are per-schema serials, so only a participant of THIS project gets it, and
// only when the version belongs to its own application: a catalogue agent's
// version 42 is not this project's version 42 (the same guard as
// enrichParticipantNesting). The publication fields are read in the
// participant's own schema instead (participantPublicationSchema, #3438).
func participantOwnsVersion(item conversations.Participant, s string, application objectids.ApplicationID) bool {
	applicationID, okApplication := guidOf[objectids.ApplicationID](item.EntityMeta["id"])
	project, okProject := guidOf[objectids.ProjectID](item.EntityMeta["project_id"])
	return okApplication && okProject && application == applicationID && schema(project.String()) == s
}

// applicationVersionStatusPublished is the status a version in the catalogue
// carries; a withdrawal reverts it to `draft`.
const applicationVersionStatusPublished = "published"

// withdrawnVersionNameMarker mirrors `api/v2/eliteacore.withdrawnNameMarker`.
// It is repeated rather than imported because that constant is unexported in a
// package this one must not depend on; the two are pinned together by
// `TestWithdrawnVersionNameMarkerMatchesTheWriter`.
const withdrawnVersionNameMarker = "-withdrawn-"

// enrichAgentParticipantTools resolves each agent participant's toolkits at
// READ time and writes them to `meta.tools`.
//
// WHY THE READ RESOLVES THEM. A participant's `meta` is written once, when the
// agent is attached, and it holds the display name and nothing else
// (participantDisplayMeta). The legacy conversation read served the agent's
// tool list with the participant, and a client that draws the participant rail
// — which toolkits this agent brings to the conversation, whether it carries
// sub-agents — had no other place to read it from (issue 856). A snapshot taken
// at attach time could not answer it either: an author edits an agent's
// toolkits after attaching it, and the conversation must show what the agent
// HAS, not what it had.
//
// The version is read from the participant's own `entity_settings.version_id`,
// which is where the attach path records which version of the agent joined.
//
// EVERY FAILURE DEGRADES THE PARTICIPANT, NEVER THE CONVERSATION. A participant
// whose settings lost their version, a version that no longer exists, a tenant
// whose toolkit tables were never created — each of those leaves the
// participant exactly as it was read and the conversation still loads. That is
// the contract the conversation read already keeps for its other enrichments,
// and the one a participant rail depends on: a conversation that refuses to
// open because one attached agent was deleted is worse than a rail with a
// missing tool list.
func (r *ConversationsRepo) enrichAgentParticipantTools(ctx context.Context, s string, items []conversations.Participant) {
	byVersion := map[objectids.ApplicationVersionID][]int{}
	for i := range items {
		if items[i].EntityName != participantEntityApplication {
			continue
		}
		versionID, ok := participantVersionID(items[i].EntitySettings)
		if !ok {
			continue
		}
		byVersion[versionID] = append(byVersion[versionID], i)
	}
	if len(byVersion) == 0 {
		return
	}
	versionIDs := make([]objectids.ApplicationVersionID, 0, len(byVersion))
	for versionID := range byVersion {
		versionIDs = append(versionIDs, versionID)
	}

	// The toolkit row carries the name and the type; the mapping row carries
	// which of the toolkit's tools this version selected. Both are what the
	// agent read serves for the same version
	// (internal/api/v2/applications/handler.go fetchVersionDetails), so the
	// participant and the agent page agree on what is attached.
	rows, err := r.pool.Query(ctx, fmt.Sprintf(`
		SELECT etm.entity_version_id, etm.tool_id, COALESCE(t.name, ''), COALESCE(t.type, ''),
		       COALESCE(etm.selected_tools::text, '[]')
		FROM %s.entity_tool_mapping etm
		LEFT JOIN %s.elitea_tools t ON t.id = etm.tool_id
		WHERE etm.entity_version_id = ANY($1::uuid[])
		ORDER BY etm.id`, s, s), versionIDs)
	if err != nil {
		return // no toolkit tables on this tenant: the participants stand as read
	}
	defer rows.Close()

	resolved := map[objectids.ApplicationVersionID][]map[string]any{}
	for rows.Next() {
		var versionID objectids.ApplicationVersionID
		var toolID objectids.ToolkitID
		var name, toolType, selected string
		if err := rows.Scan(&versionID, &toolID, &name, &toolType, &selected); err != nil {
			continue
		}
		tool := map[string]any{
			"id":   toolID,
			"name": name,
			"type": toolType,
			// `toolkit_name` repeats the toolkit's own name because the legacy
			// payload carried both keys: `name` is what a reader renders, and
			// for a sub-agent tool it is the CHILD AGENT's name rather than the
			// toolkit's, which is why the two are separate keys at all.
			"toolkit_name": name,
		}
		var selectedTools any
		if json.Unmarshal([]byte(selected), &selectedTools) == nil {
			tool["selected_tools"] = selectedTools
		}
		resolved[versionID] = append(resolved[versionID], tool)
	}
	if rows.Err() != nil {
		return // a partial tool list would read as "these are all the tools"
	}

	for versionID, indexes := range byVersion {
		tools := resolved[versionID]
		if tools == nil {
			// An agent version with no toolkits and an agent version that is
			// gone both answer an empty list. The key is PRESENT either way:
			// an absent key reads to a client as "not resolved", which is the
			// state this enrichment exists to end.
			tools = []map[string]any{}
		}
		for _, i := range indexes {
			// The resolved list WINS over anything stored. The stored document
			// is an attach-time snapshot, and this is the answer for now.
			items[i].Meta["tools"] = tools
		}
	}
}

// participantEntityApplication is the entity_name an attached agent carries.
const participantEntityApplication = "application"

// participantVersionID reads the version an agent participant was attached at.
// The document is written by clients as well as by this service, so the number
// arrives as a JSON number or as a string, and neither form may be trusted to
// be a version id at all.
func participantVersionID(settings map[string]any) (objectids.ApplicationVersionID, bool) {
	return guidOf[objectids.ApplicationVersionID](settings["version_id"])
}

func (r *ConversationsRepo) Create(ctx context.Context, projectID string, conv conversations.Conversation) (conversations.Conversation, error) {
	access, err := chatauthority.Load(ctx, r.pool, projectID)
	if err != nil {
		return conversations.Conversation{}, err
	}
	s, err := tenantSchema(projectID)
	if err != nil {
		return conversations.Conversation{}, err
	}
	private := conv.IsPrivate == nil || *conv.IsPrivate
	if !private && access.Public {
		return conversations.Conversation{}, apierr.BadRequest("Public conversation can not exist in public project")
	}
	source := strings.ToLower(strings.TrimSpace(conv.Source))
	if source == "" {
		source = "elitea"
	}
	// `evaluation` is the source of the conversations an evaluation run makes
	// for its cases and for its code validations (issue 4128): server owned,
	// like the editor Test, because it is what lets the platform's scorer
	// application take a turn.
	if source == EvalConversationSource {
		return conversations.Conversation{}, apierr.BadRequest("the evaluation conversation source is server owned")
	}
	if len(source) > 64 || len(conv.Participants) > 100 {
		return conversations.Conversation{}, apierr.BadRequest("invalid conversation input")
	}
	meta := conv.Meta
	if meta == nil {
		meta = map[string]any{}
	}
	if conv.ClientRequestID != "" {
		meta = maps.Clone(meta)
		meta[conversations.ClientRequestIDMetaKey] = conv.ClientRequestID
	}
	encodedMeta, err := json.Marshal(meta)
	if err != nil {
		return conversations.Conversation{}, fmt.Errorf("conversations: encode metadata: %w", err)
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return conversations.Conversation{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if conv.ClientRequestID != "" {
		// A retry, or a duplicate that raced this request (#3077): the
		// conversation its id made stands.
		replayed, found, err := r.replayCreate(ctx, tx, projectID, s, access.ActorID, conv.ClientRequestID)
		if found || err != nil {
			return replayed, err
		}
	}
	if source == conversations.EditorTestSource {
		identity, err := conversations.EditorTestIdentity(conv, access.ActorID, projectID)
		if err != nil {
			return conversations.Conversation{}, err
		}
		var allowed bool
		if err := tx.QueryRow(ctx, fmt.Sprintf(`SELECT EXISTS (SELECT 1 FROM %s.application_versions WHERE id=$1 AND application_id=$2)`, s), identity.ApplicationVersionID, identity.ApplicationID).Scan(&allowed); err != nil {
			return conversations.Conversation{}, err
		}
		if !allowed {
			return conversations.Conversation{}, apierr.NotFound("saved application version not found")
		}
		meta = maps.Clone(meta)
		meta[conversations.EditorTestSource] = identity
		meta["is_hidden"] = true
		private = true
		encodedMeta, err = json.Marshal(meta)
		if err != nil {
			return conversations.Conversation{}, err
		}
	} else if _, reserved := meta[conversations.EditorTestSource]; reserved {
		return conversations.Conversation{}, apierr.BadRequest("editor Test identity is server owned")
	}
	var c conversations.Conversation
	var metaBytes []byte
	err = tx.QueryRow(ctx, fmt.Sprintf(`INSERT INTO %s.chat_conversations (name,author_id,is_private,meta,source,instructions, created_at)
 VALUES ($1,$2,$3,$4::jsonb,$5,$6, now() AT TIME ZONE 'UTC')
 RETURNING id::text,name,id::text,created_at,COALESCE(updated_at,created_at),meta`, s), conv.Name, access.ActorID, private, encodedMeta, source, conv.Instructions).Scan(&c.ID, &c.Name, &c.UUID, &c.CreatedAt, &c.UpdatedAt, &metaBytes)
	if err != nil {
		return conversations.Conversation{}, fmt.Errorf("conversations: create: %w", err)
	}
	id, _ := objectids.Param[objectids.ConversationID](c.ID)
	participants := append([]conversations.Participant{}, conv.Participants...)
	participants = append(participants,
		conversations.Participant{EntityName: "user", EntityMeta: map[string]any{"id": access.ActorID}},
		conversations.Participant{EntityName: "dummy", EntityMeta: map[string]any{}},
	)
	if conv.LeadParticipant < 0 || conv.LeadParticipant > len(conv.Participants) {
		return conversations.Conversation{}, apierr.BadRequest("invalid lead participant")
	}
	var leadID objectids.ParticipantID
	for index, participant := range participants {
		switch participant.EntityName {
		case "user", "dummy", "llm", "application", "toolkit", "prompt":
		default:
			return conversations.Conversation{}, apierr.BadRequest("invalid participant type")
		}
		if participant.EntityMeta == nil {
			return conversations.Conversation{}, apierr.BadRequest("invalid participant metadata")
		}
		body := map[string]any{"entity_name": participant.EntityName, "entity_meta": participant.EntityMeta, "entity_settings": participant.EntitySettings}
		participantID, err := addConversationParticipant(ctx, tx, s, id, body)
		if err != nil {
			return conversations.Conversation{}, err
		}
		if index+1 == conv.LeadParticipant {
			leadID = participantID
		}
	}
	// A saved team's lead (ADR-0050 decision 8): the floor names the lead by
	// its participant id, which exists only now.
	if leadID.Valid() {
		floor, err := json.Marshal(map[string]any{"policy": "lead", "lead_participant_id": leadID})
		if err != nil {
			return conversations.Conversation{}, err
		}
		if _, err := tx.Exec(ctx, fmt.Sprintf(`UPDATE %s.chat_conversations
			SET meta = COALESCE(meta, '{}'::jsonb) || jsonb_build_object('floor', $1::jsonb) WHERE id = $2`, s), floor, id); err != nil {
			return conversations.Conversation{}, fmt.Errorf("conversations: write the lead: %w", err)
		}
	}
	if err := tx.QueryRow(ctx, fmt.Sprintf(`SELECT meta FROM %s.chat_conversations WHERE id=$1`, s), id).Scan(&metaBytes); err != nil {
		return conversations.Conversation{}, err
	}
	rows, err := tx.Query(ctx, fmt.Sprintf(`SELECT p.id,p.entity_name,p.entity_meta,m.entity_settings,p.meta,p.kind,m.persona
 FROM %[1]s.chat_participant_mapping m JOIN %[1]s.chat_participants p ON p.id=m.participant_id
 WHERE m.conversation_id=$1 ORDER BY p.seq`, s), id)
	if err != nil {
		return conversations.Conversation{}, err
	}
	for rows.Next() {
		var participant conversations.Participant
		if err := rows.Scan(&participant.ID, &participant.EntityName, &participant.EntityMeta, &participant.EntitySettings, &participant.Meta, &participant.Kind, &participant.Persona); err != nil {
			rows.Close()
			return conversations.Conversation{}, err
		}
		c.Participants = append(c.Participants, participant)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return conversations.Conversation{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return conversations.Conversation{}, fmt.Errorf("conversations: create commit: %w", err)
	}
	r.enrichAgentParticipantPublication(ctx, s, c.Participants)
	c.ProjectID = projectID
	c.CreatedBy = access.ActorID.String()
	c.Meta = decodeConversationMeta(metaBytes)
	c.IsPrivate = &private
	c.Source = source
	c.Instructions = conv.Instructions
	return c, nil
}

// replayCreate finds the conversation a create with clientRequestID made for
// this caller in this project (#3077), under that id's lock in tx, which the
// create then holds until it commits: two creates with one id never both
// insert. found: the earlier conversation, read as a details request reads
// it (with its participants).
func (r *ConversationsRepo) replayCreate(ctx context.Context, tx pgx.Tx, projectID, s string, actorID objectids.UserID, clientRequestID string) (conversations.Conversation, bool, error) {
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1::text, 0))`,
		"elitea.conversation_create:"+projectID+":"+actorID.String()+":"+clientRequestID); err != nil {
		return conversations.Conversation{}, false, fmt.Errorf("conversations: create: lock client_request_id: %w", err)
	}
	var id string
	err := tx.QueryRow(ctx, fmt.Sprintf(`SELECT id::text FROM %s.chat_conversations
 WHERE author_id = $1 AND (meta->>'%s') = $2 ORDER BY created_at, id LIMIT 1`, s, conversations.ClientRequestIDMetaKey), actorID, clientRequestID).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return conversations.Conversation{}, false, nil
	}
	if err != nil {
		return conversations.Conversation{}, false, fmt.Errorf("conversations: create: read client_request_id: %w", err)
	}
	_ = tx.Rollback(ctx)
	existing, err := r.Get(ctx, projectID, id)
	if err != nil {
		return conversations.Conversation{}, true, err
	}
	participants, err := r.ListParticipants(ctx, projectID, id)
	if err != nil {
		return conversations.Conversation{}, true, err
	}
	existing.Participants = participants
	existing.Replayed = true
	return existing, true, nil
}

func (r *ConversationsRepo) Update(ctx context.Context, projectID, conversationID string, conv conversations.Conversation) (conversations.Conversation, error) {
	current, err := r.Get(ctx, projectID, conversationID)
	if err != nil {
		return conversations.Conversation{}, err
	}
	if err := conversations.PreserveEditorTestUpdate(current, &conv); err != nil {
		return conversations.Conversation{}, err
	}
	conversations.PreserveForkedFrom(current, &conv)
	conversations.PreserveClientRequestID(current, &conv)
	s := schema(projectID)

	if conv.IsPrivate != nil && !*conv.IsPrivate && publicproject.IDString() == projectID {
		return conversations.Conversation{}, apierr.BadRequest("Public conversation can not exist in public project")
	}
	if conv.FolderID != nil && *conv.FolderID != "" {
		if _, ok := objectids.Param[objectids.FolderID](*conv.FolderID); !ok {
			return conversations.Conversation{}, apierr.NotFound("folder not found")
		}
		actorID, err := chatauthority.Actor(ctx)
		if err != nil {
			return conversations.Conversation{}, err
		}
		var owned bool
		if err := r.pool.QueryRow(ctx, fmt.Sprintf(`SELECT EXISTS (SELECT 1 FROM %s.chat_conversation_folders WHERE id=$1 AND owner_id=$2)`, s), *conv.FolderID, actorID).Scan(&owned); err != nil {
			return conversations.Conversation{}, err
		}
		if !owned {
			return conversations.Conversation{}, apierr.NotFound("folder not found")
		}
	}

	var restrictionActorID objectids.UserID
	if conv.IsPrivate != nil && *conv.IsPrivate {
		var err error
		restrictionActorID, err = chatauthority.Actor(ctx)
		if err != nil {
			return conversations.Conversation{}, err
		}
		current, err := r.Get(ctx, projectID, conversationID)
		if err != nil {
			return conversations.Conversation{}, err
		}
		if current.IsPrivate != nil && !*current.IsPrivate && current.CreatedBy != restrictionActorID.String() {
			return conversations.Conversation{}, apierr.BadRequest("Only the conversation creator can restrict access")
		}
	}
	setClauses := "updated_at = (now() AT TIME ZONE 'UTC')"
	args := []any{}
	argIdx := 1

	if conv.Name != "" {
		setClauses += fmt.Sprintf(", name = $%d", argIdx)
		args = append(args, conv.Name)
		argIdx++
	}
	if conv.InstructionsUpdate != nil {
		setClauses += fmt.Sprintf(", instructions = $%d", argIdx)
		args = append(args, *conv.InstructionsUpdate)
		argIdx++
	}
	if conv.FolderID != nil {
		if *conv.FolderID == "" {
			setClauses += ", folder_id = NULL"
		} else {
			setClauses += fmt.Sprintf(", folder_id = $%d", argIdx)
			args = append(args, *conv.FolderID)
			argIdx++
		}
	}
	// Set only when the caller stated it. The INSERT hardcodes `true`, so
	// without this clause the column could never change and "Make public"
	// wrote nothing at all.
	if conv.IsPrivate != nil {
		setClauses += fmt.Sprintf(", is_private = $%d", argIdx)
		args = append(args, *conv.IsPrivate)
		argIdx++
	}
	// Written whole, and only when the caller stated one: the handler sets
	// this field exactly when the request body carried a `meta` object, so a
	// rename never touches the column while a settings write replaces the
	// whole document — which is what the client sends (it PUTs the previous
	// document plus its one change).
	//
	// EXCEPT `internal_tools` when the stated document has no such key
	// (issue 1060): the stored list is kept, read from the row inside this
	// same UPDATE, so a client that writes other settings and never sends
	// the list cannot erase it, nor undo a concurrent
	// updateConversationInternalTools. A document that states the key
	// (the web's settings write always does) still replaces it.
	if conv.Meta != nil {
		encodedMeta, err := json.Marshal(conv.Meta)
		if err != nil {
			return conversations.Conversation{}, fmt.Errorf("conversations: update: encode meta: %w", err)
		}
		if _, stated := conv.Meta[internalToolsMetaKey]; stated {
			setClauses += fmt.Sprintf(", meta = $%d::jsonb", argIdx)
		} else {
			setClauses += fmt.Sprintf(`, meta = $%d::jsonb || CASE WHEN meta ? 'internal_tools'
				THEN jsonb_build_object('internal_tools', meta -> 'internal_tools') ELSE '{}'::jsonb END`, argIdx)
		}
		args = append(args, encodedMeta)
		argIdx++
	}

	id, err := r.resolveConversationID(ctx, projectID, conversationID)
	if err != nil {
		return conversations.Conversation{}, err
	}
	args = append(args, id)
	privacyCondition := ""
	if conv.RenameOnlyFrom != nil {
		args = append(args, *conv.RenameOnlyFrom)
		privacyCondition += fmt.Sprintf(" AND name = $%d", len(args))
	}
	if conv.IsPrivate != nil && *conv.IsPrivate {
		// Enforce creator authority in the write if another request publishes
		// the conversation after the visibility read.
		args = append(args, restrictionActorID)
		privacyCondition += fmt.Sprintf(" AND (is_private OR author_id = $%d)", len(args))
	}
	// `author_id` and `folder_id` are returned so the PUT response describes
	// the same conversation the GET does. Omitting author_id was #128 defect
	// 6: every update answered with `"created_by": ""`, so a client that
	// refreshed its cache from the mutation response lost the owner.
	q := fmt.Sprintf(`UPDATE %s.chat_conversations SET %s WHERE id = $%d%s
		RETURNING id::text, name, id::text, author_id, folder_id::text, created_at, COALESCE(updated_at, created_at), meta, is_private, COALESCE(instructions,'')`,
		s, setClauses, argIdx, privacyCondition)

	var c conversations.Conversation
	var authorID objectids.UserID
	var folderID *string
	var metaBytes []byte
	var isPrivate bool
	if err := r.pool.QueryRow(ctx, q, args...).Scan(
		&c.ID, &c.Name, &c.UUID, &authorID, &folderID, &c.CreatedAt, &c.UpdatedAt, &metaBytes, &isPrivate, &c.Instructions,
	); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			if conv.RenameOnlyFrom != nil {
				return conversations.Conversation{}, conversations.ErrNameChanged
			}
			return conversations.Conversation{}, apierr.NotFound("conversation not found")
		}
		return conversations.Conversation{}, fmt.Errorf("conversations: update: %w", err)
	}
	c.ProjectID = projectID
	c.CreatedBy = authorID.String()
	c.FolderID = folderID
	c.Meta = decodeConversationMeta(metaBytes)
	c.IsPrivate = &isPrivate
	if current.Source == conversations.EditorTestSource {
		c.Source = current.Source
	}
	return c, nil
}

// internalToolsMetaKey is the conversation meta key that lists the internal
// tools a turn may use (agent_chat.sql's admission reads it).
const internalToolsMetaKey = "internal_tools"

// UpdateInternalTools replaces `meta.internal_tools` and nothing else
// (updateConversationInternalTools, issue 1060). One statement: jsonb_set
// over the row's current meta, so a concurrent write of any other meta key
// is neither lost nor undone. Every name must be in the internal-tools
// catalogue the agent admission applies (currentAuthorableInternalTools,
// equal to the list in agent_chat.sql), so the write can never store a list
// that refuses every later send.
func (r *ConversationsRepo) UpdateInternalTools(ctx context.Context, projectID, conversationID string, tools []string) (conversations.Conversation, error) {
	for _, name := range tools {
		if !currentAuthorableInternalTools[name] {
			return conversations.Conversation{}, apierr.BadRequest("unknown internal tool " + strconv.Quote(name))
		}
	}
	// The UPDATE addresses the row by whichever id form the route carries
	// and returns everything the answer needs: no read before the write.
	predicate, ok := idPredicate(conversationID)
	if !ok {
		return conversations.Conversation{}, apierr.NotFound("conversation not found")
	}
	if tools == nil {
		tools = []string{}
	}
	encoded, err := json.Marshal(tools)
	if err != nil {
		return conversations.Conversation{}, fmt.Errorf("conversations: update internal tools: encode: %w", err)
	}
	q := fmt.Sprintf(`UPDATE %s.chat_conversations c
		SET meta = jsonb_set(COALESCE(c.meta, '{}'::jsonb), '{internal_tools}', $2::jsonb, true),
		    updated_at = (now() AT TIME ZONE 'UTC')
		WHERE %s
		RETURNING c.id::text, c.name, c.id::text, c.author_id, c.folder_id::text, c.created_at, COALESCE(c.updated_at, c.created_at), c.meta, c.is_private, COALESCE(c.instructions,''), COALESCE(c.source,'')`,
		schema(projectID), predicate)
	var c conversations.Conversation
	var authorID objectids.UserID
	var folderID *string
	var metaBytes []byte
	var isPrivate bool
	var source string
	if err := r.pool.QueryRow(ctx, q, conversationID, encoded).Scan(
		&c.ID, &c.Name, &c.UUID, &authorID, &folderID, &c.CreatedAt, &c.UpdatedAt, &metaBytes, &isPrivate, &c.Instructions, &source,
	); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return conversations.Conversation{}, apierr.NotFound("conversation not found")
		}
		return conversations.Conversation{}, fmt.Errorf("conversations: update internal tools: %w", err)
	}
	c.ProjectID = projectID
	c.CreatedBy = authorID.String()
	c.FolderID = folderID
	c.Meta = decodeConversationMeta(metaBytes)
	c.IsPrivate = &isPrivate
	if source == conversations.EditorTestSource {
		c.Source = source
	}
	return c, nil
}

var _ conversations.ConversationInternalToolsWriter = (*ConversationsRepo)(nil)

// attachmentQuerier is the part of pgx.Tx the attachment collection needs.
// Stated as an interface so the two delete paths share one scan without either
// of them handing the helper a transaction it could end.
type attachmentQuerier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// scanAttachmentRefs collects (bucket, name) pairs from a two-column query.
//
// Both delete paths REPORT the attachments whose rows they are about to remove
// rather than removing the bytes themselves: the bytes are not in the database,
// only the HTTP handler holds the object store, and reporting is what lets the
// byte delete happen strictly after the row delete has committed. Sharing the
// scan states that contract once — a second copy is where the two paths would
// quietly drift on what counts as an attachment.
func scanAttachmentRefs(ctx context.Context, q attachmentQuerier, sql string, args ...any) ([]conversations.AttachmentRef, error) {
	rows, err := q.Query(ctx, sql, args...)
	if err != nil {
		return nil, fmt.Errorf("conversations: read message attachments: %w", err)
	}
	defer rows.Close()

	var refs []conversations.AttachmentRef
	for rows.Next() {
		var ref conversations.AttachmentRef
		if err := rows.Scan(&ref.Bucket, &ref.Name); err != nil {
			return nil, fmt.Errorf("conversations: scan message attachment: %w", err)
		}
		refs = append(refs, ref)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("conversations: read message attachments: %w", err)
	}
	return refs, nil
}

// collectGroupAttachments reports every stored attachment the named message
// groups carry, except an object that an attachment row of another group
// still names. A fork renames its copies onto its own objects
// (conversation_fork.go), but a name without the source prefix is copied as
// it is, and then both conversations name one object.
func collectGroupAttachments(ctx context.Context, q attachmentQuerier, s string, groupIDs []objectids.MessageID) ([]conversations.AttachmentRef, error) {
	return scanAttachmentRefs(ctx, q, fmt.Sprintf(`
		SELECT att.bucket, att.name
		FROM %[1]s.chat_message_items mi
		JOIN %[1]s.chat_messages_attachment att ON att.id = mi.id
		WHERE mi.message_group_id = ANY($1) AND mi.item_type = 'attachment_message'
		  AND NOT EXISTS (
		    SELECT 1 FROM %[1]s.chat_messages_attachment other
		    JOIN %[1]s.chat_message_items other_item ON other_item.id = other.id
		    WHERE other.bucket = att.bucket AND other.name = att.name
		      AND other_item.message_group_id <> ALL($1))
		ORDER BY mi.message_group_id, mi.order_index, mi.seq`, s), groupIDs)
}

// collectConversationAttachments reports every stored attachment any message in
// one conversation carries. Scoped by conversation_id through the group join:
// the tenant schema holds every conversation in the project, so an unscoped
// read would hand the handler other conversations' files to destroy. An
// object that another conversation's attachment row still names (a fork
// that shares it, see collectGroupAttachments) is kept.
func collectConversationAttachments(ctx context.Context, q attachmentQuerier, s string, conversationID objectids.ConversationID) ([]conversations.AttachmentRef, error) {
	return scanAttachmentRefs(ctx, q, fmt.Sprintf(`
		SELECT att.bucket, att.name
		FROM %[1]s.chat_message_items mi
		JOIN %[1]s.chat_message_group g ON g.id = mi.message_group_id
		JOIN %[1]s.chat_messages_attachment att ON att.id = mi.id
		WHERE g.conversation_id = $1 AND mi.item_type = 'attachment_message'
		  AND NOT EXISTS (
		    SELECT 1 FROM %[1]s.chat_messages_attachment other
		    JOIN %[1]s.chat_message_items other_item ON other_item.id = other.id
		    JOIN %[1]s.chat_message_group other_group ON other_group.id = other_item.message_group_id
		    WHERE other.bucket = att.bucket AND other.name = att.name
		      AND other_group.conversation_id <> $1)
		ORDER BY mi.message_group_id, mi.order_index, mi.seq`, s), conversationID)
}

// AttachmentReferenced reports whether any attachment row in the project's
// schema names the stored object (bucket, name) — any message of any
// conversation, a fork's shared copy included. The per-file attachment
// delete refuses such a file (issue 1062). Served by the (bucket, name)
// index of tenant/0152.
func (r *ConversationsRepo) AttachmentReferenced(ctx context.Context, projectID, bucket, name string) (bool, error) {
	var referenced bool
	err := r.pool.QueryRow(ctx, fmt.Sprintf(`
		SELECT EXISTS (
		    SELECT 1 FROM %[1]s.chat_messages_attachment att
		    JOIN %[1]s.chat_message_items mi ON mi.id = att.id
		    WHERE att.bucket = $1 AND att.name = $2)`, schema(projectID)), bucket, name).Scan(&referenced)
	if err != nil {
		return false, fmt.Errorf("conversations: read attachment references: %w", err)
	}
	return referenced, nil
}

var _ conversations.AttachmentReferenceReader = (*ConversationsRepo)(nil)

func (r *ConversationsRepo) Delete(ctx context.Context, projectID, conversationID string) ([]conversations.AttachmentRef, error) {
	id, err := r.resolveConversationID(ctx, projectID, conversationID)
	if err != nil {
		return nil, err
	}

	// DEFECT #602: two of the six statements here named tables that exist in NO
	// schema anywhere, so deleting a conversation answered 500 on every
	// deployment.
	//
	//   * `chat_messages` (the bare name) is a dead legacy artifact — an older
	//     flat one-row-per-message representation with an inline `content`
	//     column. Its successor is the chat_message_group -> chat_message_items
	//     -> chat_messages_text graph that migrations/tenant/0123 creates and
	//     ListMessages reads. The legacy runtime does not declare it either.
	//   * `chat_conversation_summaries` appeared exactly once in this
	//     repository — in the statement below. It is not in the legacy runtime,
	//     not in any migration, and not in the pg-catalog dump of the live
	//     legacy database (testdata/postgres/legacy-centry-catalog.json).
	//
	// Neither is recoverable, so both statements are gone rather than repaired.
	// What replaces them is the item level of the real graph: chat_message_items
	// does NOT cascade from chat_message_group, so deleting groups without
	// deleting their items first violates the FK.
	//
	// One transaction, because the previous sequential Execs could leave a
	// conversation with its participants detached and its messages still
	// present if any statement in the middle failed.
	transaction, err := r.pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("conversations: delete: %w", err)
	}
	defer func() { _ = transaction.Rollback(ctx) }()

	// A legal hold (ADR-0042 decision 4, shared 0195) suspends every deletion
	// of the conversations it covers, the owner's own included: a hold a user
	// could clear by pressing delete would hold nothing.
	held, err := conversationHeld(ctx, transaction, projectID, id)
	if err != nil {
		return nil, err
	}
	if held {
		return nil, legalHoldRefusal()
	}

	if err := beginAnswerDelete(ctx, transaction, projectID, "conversation_id", []objectids.ConversationID{id}); err != nil {
		return nil, err
	}
	attachments, err := deleteConversationInTx(ctx, transaction, projectID, id)
	if err != nil {
		return nil, err
	}
	if err := transaction.Commit(ctx); err != nil {
		return nil, fmt.Errorf("conversations: delete commit: %w", err)
	}
	return attachments, nil
}

// deleteConversationInTx is the conversation delete's statement sequence, run
// inside the caller's transaction: the user's delete (Delete) and the
// retention sweep (DeleteExpiredConversation) share it, so retention deletes
// exactly what a user's delete does. The caller calls beginAnswerDelete
// first. It returns the stored attachments the removed rows owned; the caller
// decides what happens to the bytes.
func deleteConversationInTx(ctx context.Context, transaction pgx.Tx, projectID string, id objectids.ConversationID) ([]conversations.AttachmentRef, error) {
	s := schema(projectID)

	// Sync cascade (ADR-0025 WP6, tenant 0144): the conversation's own
	// tombstone means "drop every message", so the per-message tombstones and
	// parent bumps the triggers would write for the deletes below are
	// suppressed for this transaction. Participant removals are still
	// recorded: they are who a private conversation's deletion is shown to.
	if _, err := transaction.Exec(ctx, `SELECT set_config('elitea.sync_cascade', 'conversation', true)`); err != nil {
		return nil, fmt.Errorf("conversations: delete: sync cascade: %w", err)
	}

	if _, err := transaction.Exec(ctx, fmt.Sprintf(`DELETE FROM %s.chat_participant_mapping WHERE conversation_id = $1`, s), id); err != nil {
		return nil, fmt.Errorf("conversations: delete participant mapping: %w", err)
	}

	// Read the attachments BEFORE anything that names them is deleted, for the
	// same reason DeleteMessage does: chat_messages_attachment cascades from
	// chat_message_items (tenant migration 0127), so the item DELETE below takes
	// these rows with it, and after this transaction nothing anywhere names the
	// stored files. A message delete at least leaves the rest of the
	// conversation behind; here the whole graph goes, so an uncollected ref is
	// bytes no caller can ever reach again — they sit in the object store until
	// the retention sweeper expires them
	// (internal/runtimecomposition/artifact_retention_sweep.go).
	//
	// Reported rather than deleted, and only once the commit below has
	// succeeded: the bytes are not in the database, only the handler holds the
	// object store, and a refused delete must destroy nothing. See
	// Handler.Delete and Handler.deleteAttachmentObjects.
	//
	// Selected by `item_type` as well as by the join, the same way DeleteMessage
	// does — the discriminator and the payload table state the same fact twice,
	// and a disagreement between them would show up here as silent data loss.
	attachments, err := collectConversationAttachments(ctx, transaction, s, id)
	if err != nil {
		return nil, err
	}

	if _, err := transaction.Exec(ctx, fmt.Sprintf(`DELETE FROM %s.chat_message_items
		WHERE message_group_id IN (SELECT id FROM %s.chat_message_group WHERE conversation_id = $1)`, s, s), id); err != nil {
		return nil, fmt.Errorf("conversations: delete message items: %w", err)
	}
	if _, err := transaction.Exec(ctx, fmt.Sprintf(`DELETE FROM %s.chat_message_group WHERE conversation_id = $1`, s), id); err != nil {
		return nil, fmt.Errorf("conversations: delete message groups: %w", err)
	}
	if _, err := transaction.Exec(ctx, fmt.Sprintf(`DELETE FROM %s.chat_selected_conversations WHERE conversation_id = $1`, s), id); err != nil {
		return nil, fmt.Errorf("conversations: delete selected conversations: %w", err)
	}

	// The conversation's personal-memory taint (shared/0166) goes with the
	// row: tenant/0149's AFTER DELETE trigger, which every delete path fires.
	var conversationUUID string
	q := fmt.Sprintf(`DELETE FROM %s.chat_conversations WHERE id = $1 RETURNING id::text`, s)
	err = transaction.QueryRow(ctx, q, id).Scan(&conversationUUID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, apierr.NotFound("conversation not found")
	}
	if err != nil {
		return nil, fmt.Errorf("conversations: delete: %w", err)
	}
	// The content of the conversation's run steps (ADR-0042) goes with it,
	// row first: marked expired here, its objects deleted by the step_content
	// sweep's drain. The step records stay under the step_record policy.
	if err := expireConversationStepContent(ctx, transaction, projectID, conversationUUID); err != nil {
		return nil, err
	}
	if err := deleteConversationPin(ctx, transaction, projectID, id); err != nil {
		return nil, err
	}
	return attachments, nil
}

// deleteConversationPin removes the project pin of a deleted conversation
// (client contract 1.4 shows it as the row's `is_pinned`). Nothing would read
// an orphan pin, but it would outlive the row in the shared table. Guarded by
// to_regclass because fixtures build tenant tables without the shared schema;
// on a deployment shared/0064 always declares it.
func deleteConversationPin(ctx context.Context, tx pgx.Tx, projectID string, conversationID objectids.ConversationID) error {
	project, ok := objectids.Param[objectids.ProjectID](projectID)
	if !ok {
		return nil // not a tenant id, so no pin can name it
	}
	var present bool
	if err := tx.QueryRow(ctx, `SELECT to_regclass('centry.social_pins') IS NOT NULL`).Scan(&present); err != nil {
		return fmt.Errorf("conversations: delete pin: %w", err)
	}
	if !present {
		return nil
	}
	if _, err := tx.Exec(ctx, `DELETE FROM centry.social_pins
		WHERE entity = 'conversation' AND project_id = $1 AND entity_id = $2`, project, conversationID); err != nil {
		return fmt.Errorf("conversations: delete pin: %w", err)
	}
	return nil
}

// participantIdentityQuery finds the participant row that already describes the
// same entity.
//
// The identity of a participant is NOT the whole entity_meta document. The web
// client puts a `name` inside it. A renamed agent therefore produces a
// different document for the same agent. Whole-row equality would create a
// second row. The key is a per-type subset, the same subset legacy matches on
// (`make_query_filter_for_entity`):
//
//	llm    -> model_name        (a model participant carries no id)
//	dummy  -> nothing; one row serves every conversation
//	user   -> id
//	other  -> id and project_id (application, prompt, toolkit)
//
// IS NOT DISTINCT FROM, not `=`: a missing key reads as SQL NULL, and `=`
// answers NULL for it, which the WHERE clause drops.
//
// THE COMPARISON IS TEXTUAL, and the legacy runtime's is numeric. The legacy runtime casts both sides
// to Integer (`make_query_filter_for_entity`, participant_utils.py:79-94).
// This query compares the `->>` text on both sides. A caller that sends
// `"id": "42"` and a caller that sends `"id": 42` therefore get two rows for
// one entity. The web client sends a number, so the split does not happen
// today. A numeric cast here would fail on a non-numeric id, which this
// endpoint does not reject.
const participantIdentityQuery = `SELECT id FROM %s.chat_participants
	WHERE entity_name = $1::text
	  AND CASE $1::text
	        WHEN 'llm'   THEN entity_meta->>'model_name' IS NOT DISTINCT FROM $2::jsonb->>'model_name'
	        WHEN 'dummy' THEN TRUE
	        WHEN 'user'  THEN entity_meta->>'id' IS NOT DISTINCT FROM $2::jsonb->>'id'
	        ELSE entity_meta->>'id'         IS NOT DISTINCT FROM $2::jsonb->>'id'
	         AND entity_meta->>'project_id' IS NOT DISTINCT FROM $2::jsonb->>'project_id'
	      END
	ORDER BY seq
	LIMIT 1`

// participantDisplayMeta builds the `meta` document the chat turn builder
// reads.
//
// internal/db/queries/agent_chat.sql reads `meta->>'name'` when it assembles
// the adhoc tools payload. The previous INSERT hardcoded `'{}'::json`, so every
// participant this repository created contributed a NULL name there.
//
// The name comes from the request, which is what the web client sends
// (features/chat-participants/lib/helpers.ts). The legacy runtime also resolves an
// `agent_type` for an application through an entity lookup. The legacy runtime also
// resolves a user name and avatar for a user through that lookup. This
// repository does not perform that lookup.
func participantDisplayMeta(entityName string, entityMeta map[string]any) []byte {
	meta := map[string]any{}
	switch entityName {
	case "llm":
		if modelName, ok := entityMeta["model_name"].(string); ok && modelName != "" {
			meta["name"] = modelName
		}
	case "dummy":
		meta["name"] = "EliteA"
	case "user":
		if userName, ok := entityMeta["user_name"].(string); ok && userName != "" {
			meta["user_name"] = userName
		}
	default:
		if name, ok := entityMeta["name"].(string); ok && name != "" {
			meta["name"] = name
		}
	}
	encoded, err := json.Marshal(meta)
	if err != nil {
		return []byte("{}")
	}
	return encoded
}

// toolkitNameForParticipant fills the display name of a toolkit participant a
// client added without one (issue 3363: the toolkit Test chat sent only id and
// project_id, so the participant rendered as the fallback "Elitea"). The name
// comes from the toolkit row in the conversation's own project; a missing row,
// an unreadable id or a name already sent leave the participant as it was. The
// returned map is a copy: entity_meta, which identifies the participant, is
// never changed.
func toolkitNameForParticipant(ctx context.Context, transaction pgx.Tx, s, entityName string, entityMeta map[string]any) (map[string]any, bool) {
	if entityName != "toolkit" {
		return nil, false
	}
	if name, _ := entityMeta["name"].(string); strings.TrimSpace(name) != "" {
		return nil, false
	}
	toolkitID, ok := guidOf[objectids.ToolkitID](entityMeta["id"])
	if !ok {
		return nil, false
	}
	// elitea_tools is legacy-owned, so a corpus-only database has none, and a
	// failed SELECT would abort the caller's transaction: probe, never assume.
	var table *string
	if err := transaction.QueryRow(ctx, `SELECT to_regclass($1)::text`, s+".elitea_tools").Scan(&table); err != nil || table == nil {
		return nil, false
	}
	var name *string
	if err := transaction.QueryRow(ctx, fmt.Sprintf(`SELECT name FROM %s.elitea_tools WHERE id = $1`, s), toolkitID).Scan(&name); err != nil || name == nil || strings.TrimSpace(*name) == "" {
		return nil, false
	}
	filled := make(map[string]any, len(entityMeta)+1)
	for key, value := range entityMeta {
		filled[key] = value
	}
	filled["name"] = *name
	return filled, true
}

// backfillToolkitParticipantName sets `meta.name` on an existing toolkit
// participant row that has none, from the name the client sent or the toolkit's
// own. A row that already has a name is left alone.
func backfillToolkitParticipantName(ctx context.Context, transaction pgx.Tx, s string, participantID objectids.ParticipantID, entityMeta map[string]any) error {
	name, _ := entityMeta["name"].(string)
	if strings.TrimSpace(name) == "" {
		filled, ok := toolkitNameForParticipant(ctx, transaction, s, "toolkit", entityMeta)
		if !ok {
			return nil
		}
		name, _ = filled["name"].(string)
	}
	if _, err := transaction.Exec(ctx, fmt.Sprintf(`UPDATE %s.chat_participants
		SET meta = (COALESCE(meta::jsonb, '{}'::jsonb) || jsonb_build_object('name', $2::text))::json
		WHERE id = $1 AND COALESCE(meta->>'name', '') = ''`, s), participantID, name); err != nil {
		return fmt.Errorf("conversations: backfill toolkit participant name: %w", err)
	}
	return nil
}

// AddParticipant attaches one entity to a conversation.
//
// DEFECT this shape corrects: the previous version always INSERTed a new
// chat_participants row with its own gen_random_uuid(), and only looked for an
// existing row if that INSERT failed. The table has no unique key on
// (entity_name, entity_meta), so the INSERT could not fail and the lookup was
// unreachable. The mapping insert's
// `ON CONFLICT ON CONSTRAINT _participant_conversation_uc` guards
// (participant_id, conversation_id), and participant_id was always new, so the
// guard never fired either. Adding the same agent twice left two participant
// rows and two mapping rows in one conversation. A double click does that,
// and so does a retry after a failed first attempt.
//
// The order is now find, then create, which is what the legacy runtime's `get_or_create_one`
// does and what predict.go's findOrCreateUserParticipant already did.
//
// One transaction covers the lookup, the insert and the mapping. Two
// concurrent first-time adds can still both miss the lookup; the mapping
// ON CONFLICT does not catch that, because the two transactions hold different
// participant ids.
func (r *ConversationsRepo) AddParticipant(ctx context.Context, projectID, conversationID string, body map[string]any) error {
	_, err := r.AddParticipants(ctx, projectID, conversationID, []map[string]any{body})
	return err
}

// AddParticipants preserves the current all-or-nothing batch boundary. It
// returns the participant id of each body, in request order. An entity that
// was already a participant returns its existing id; the legacy runtime's POST answers
// with those same rows (get_or_create_one), not the whole conversation.
func (r *ConversationsRepo) AddParticipants(ctx context.Context, projectID, conversationID string, bodies []map[string]any) ([]objectids.ParticipantID, error) {
	if err := r.rejectEditorTestParticipants(ctx, projectID, conversationID); err != nil {
		return nil, err
	}
	if len(bodies) > 100 {
		return nil, apierr.BadRequest("at most 100 participants are allowed")
	}

	s := schema(projectID)

	id, err := r.resolveConversationID(ctx, projectID, conversationID)
	if err != nil {
		return nil, err
	}

	transaction, err := r.pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("conversations: add participant: %w", err)
	}
	defer func() { _ = transaction.Rollback(ctx) }()

	participantIDs := make([]objectids.ParticipantID, 0, len(bodies))
	for _, body := range bodies {
		participantID, err := addConversationParticipant(ctx, transaction, s, id, body)
		if err != nil {
			return nil, err
		}
		participantIDs = append(participantIDs, participantID)
	}

	if err := transaction.Commit(ctx); err != nil {
		return nil, fmt.Errorf("conversations: add participant commit: %w", err)
	}
	return participantIDs, nil
}

func (r *ConversationsRepo) RemoveParticipant(ctx context.Context, projectID, conversationID, participantText string) error {
	if err := r.rejectEditorTestParticipants(ctx, projectID, conversationID); err != nil {
		return err
	}
	participantID, ok := objectids.Param[objectids.ParticipantID](participantText)
	if !ok {
		return apierr.NotFound("participant not found")
	}
	s := schema(projectID)
	id, err := r.resolveConversationID(ctx, projectID, conversationID)
	if err != nil {
		return err
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var isAuthor bool
	err = tx.QueryRow(ctx, fmt.Sprintf(`SELECT p.entity_name='user' AND p.entity_meta->>'id'=c.author_id::text FROM %s.chat_participant_mapping pm JOIN %s.chat_participants p ON p.id=pm.participant_id JOIN %s.chat_conversations c ON c.id=pm.conversation_id WHERE pm.conversation_id=$1 AND pm.participant_id=$2 FOR UPDATE OF pm`, s, s, s), id, participantID).Scan(&isAuthor)
	if errors.Is(err, pgx.ErrNoRows) {
		return apierr.NotFound("participant not found")
	}
	if err != nil {
		return err
	}
	if isAuthor {
		return apierr.BadRequest("Cannot delete author of the conversation")
	}
	if _, err = tx.Exec(ctx, fmt.Sprintf(`UPDATE %s.chat_conversations SET attachment_participant_id=NULL WHERE id=$1 AND attachment_participant_id=$2`, s), id, participantID); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, fmt.Sprintf(`DELETE FROM %s.chat_participant_mapping WHERE conversation_id=$1 AND participant_id=$2`, s), id, participantID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (r *ConversationsRepo) UpdateEntitySettings(ctx context.Context, projectID, conversationID, participantText string, settings map[string]any) error {
	if err := r.rejectEditorTestParticipants(ctx, projectID, conversationID); err != nil {
		return err
	}
	participantID, ok := objectids.Param[objectids.ParticipantID](participantText)
	if !ok {
		return apierr.NotFound("participant not found")
	}
	s := schema(projectID)
	id, err := r.resolveConversationID(ctx, projectID, conversationID)
	if err != nil {
		return err
	}
	if _, err := json.Marshal(settings); err != nil {
		return apierr.BadRequest("invalid participant settings")
	}
	// FU-244: switching an agent or pipeline participant to another version is
	// a composition change; the new version must hold as a root. The mapping
	// row is locked and the participant's project authorized inside the same
	// transaction as the write, so a decision cannot outlive the access it read.
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("conversations: update entity settings: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var entityName string
	var entityMeta, existingSettingsRaw []byte
	err = tx.QueryRow(ctx, fmt.Sprintf(`SELECT p.entity_name, p.entity_meta::text, COALESCE(pm.entity_settings, '{}'::jsonb)::text
		FROM %s.chat_participant_mapping AS pm JOIN %s.chat_participants AS p ON p.id = pm.participant_id
		WHERE pm.conversation_id = $1 AND pm.participant_id = $2
		FOR UPDATE OF pm`, s, s), id, participantID).Scan(&entityName, &entityMeta, &existingSettingsRaw)
	if errors.Is(err, pgx.ErrNoRows) {
		return apierr.NotFound("participant not found")
	}
	if err != nil {
		return fmt.Errorf("conversations: update entity settings: participant: %w", err)
	}
	var meta map[string]any
	if len(entityMeta) > 0 {
		_ = json.Unmarshal(entityMeta, &meta)
	}
	var existingSettings map[string]any
	if len(existingSettingsRaw) > 0 {
		_ = json.Unmarshal(existingSettingsRaw, &existingSettings)
	}
	if _, switches := settings["version_id"]; switches {
		if meta == nil {
			return fmt.Errorf("conversations: update entity settings: participant meta: invalid JSON")
		}
		if err := checkParticipantComposition(ctx, tx, s, entityName, meta, settings); err != nil {
			return err
		}
	}
	var resolvedAgentType string
	if entityName == participantEntityApplication && meta != nil {
		versionID, hasVersion := participantVersionID(settings)
		if !hasVersion {
			versionID, hasVersion = participantVersionID(existingSettings)
		}
		appID, okApp := guidOf[objectids.ApplicationID](meta["id"])
		project, okProject := guidOf[objectids.ProjectID](meta["project_id"])
		if hasVersion && okApp && okProject && schema(project.String()) == s {
			_ = tx.QueryRow(ctx, fmt.Sprintf(`SELECT COALESCE(agent_type, '') FROM %s.application_versions WHERE id = $1 AND application_id = $2`, s), versionID, appID).Scan(&resolvedAgentType)
		}
	}
	persistedSettings := mergePreservedAgentType(settings, existingSettings, resolvedAgentType)
	data, err := json.Marshal(persistedSettings)
	if err != nil {
		return apierr.BadRequest("invalid participant settings")
	}
	q := fmt.Sprintf(`UPDATE %s.chat_participant_mapping SET entity_settings = $1 WHERE conversation_id = $2 AND participant_id = $3`, s)
	if _, err := tx.Exec(ctx, q, data, id, participantID); err != nil {
		return fmt.Errorf("conversations: update entity settings: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("conversations: update entity settings: %w", err)
	}
	return nil
}

func (r *ConversationsRepo) BatchUpdateEntitySettings(ctx context.Context, projectID, conversationID string, settings []map[string]any) error {
	for _, s := range settings {
		pid, _ := s["participant_id"].(string)
		delete(s, "participant_id")
		if err := r.UpdateEntitySettings(ctx, projectID, conversationID, pid, s); err != nil {
			return err
		}
	}
	return nil
}

func (r *ConversationsRepo) SelectConversation(ctx context.Context, projectID, conversationID, userID string) error {
	s := schema(projectID)
	id, err := r.resolveConversationID(ctx, projectID, conversationID)
	if err != nil {
		return err
	}
	// Schema: id, user_id, conversation_id (no unique on user_id, so delete+insert).
	//
	// Issue #6674. The DELETE and the INSERT ran as two autocommit statements,
	// so a concurrent unselect, or a select of another conversation, could
	// leave the user with zero or two selection rows. A conversation deleted
	// after resolveConversationID failed the INSERT on the foreign key and
	// answered 500. Both statements now run in one transaction. The INSERT
	// re-reads the conversation, so a deleted one inserts zero rows, and a
	// foreign-key refusal (23503) also maps to 404.
	//
	// One transaction alone does not stop two concurrent selects from both
	// inserting: under READ COMMITTED the second DELETE does not see the row
	// the first INSERT committed. lockUserSelection serialises every select
	// and deselect of one user in one tenant before the DELETE.
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("conversations: select conversation begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := lockUserSelection(ctx, tx, s, userID); err != nil {
		return err
	}
	delQ := fmt.Sprintf(`DELETE FROM %s.chat_selected_conversations WHERE user_id = $1`, s)
	if _, err := tx.Exec(ctx, delQ, userID); err != nil {
		return fmt.Errorf("conversations: select conversation delete old: %w", err)
	}
	insQ := fmt.Sprintf(`INSERT INTO %[1]s.chat_selected_conversations (conversation_id, user_id)
		SELECT c.id, $2 FROM %[1]s.chat_conversations c WHERE c.id = $1`, s)
	tag, err := tx.Exec(ctx, insQ, id, userID)
	if err != nil {
		if isForeignKeyViolation(err) {
			return apierr.NotFound("conversation not found")
		}
		return fmt.Errorf("conversations: select conversation insert: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return apierr.NotFound("conversation not found")
	}
	if err := tx.Commit(ctx); err != nil {
		if isForeignKeyViolation(err) {
			return apierr.NotFound("conversation not found")
		}
		return fmt.Errorf("conversations: select conversation commit: %w", err)
	}
	return nil
}

// isForeignKeyViolation reports a PostgreSQL foreign_key_violation (23503).
func isForeignKeyViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23503"
}

// lockUserSelection takes a transaction-scoped advisory lock on the
// (tenant schema, user) selection slot. chat_selected_conversations has no
// unique index on user_id (tenant migration 0126), so this lock is what keeps
// a user at most one selection row.
func lockUserSelection(ctx context.Context, tx pgx.Tx, tenantSchema, userID string) error {
	key := tenantSchema + ":chat_selected_conversations:" + userID
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, key); err != nil {
		return fmt.Errorf("conversations: lock selection: %w", err)
	}
	return nil
}

func (r *ConversationsRepo) DeselectConversation(ctx context.Context, projectID, userID string) error {
	s := schema(projectID)
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("conversations: deselect conversation begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := lockUserSelection(ctx, tx, s, userID); err != nil {
		return err
	}
	q := fmt.Sprintf(`DELETE FROM %s.chat_selected_conversations WHERE user_id = $1`, s)
	if _, err := tx.Exec(ctx, q, userID); err != nil {
		return fmt.Errorf("conversations: deselect conversation: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("conversations: deselect conversation commit: %w", err)
	}
	return nil
}

func (r *ConversationsRepo) CreateCanvas(ctx context.Context, projectID string, body map[string]any) (map[string]any, error) {
	s := schema(projectID)

	messageGroupID, groupKnown := bodyGUID[objectids.MessageID](body["message_group_id"])
	messageItemID, itemKnown := bodyGUID[objectids.ObjectID](body["message_item_id"])
	if !groupKnown || !itemKnown {
		return nil, apierr.BadRequest("No such message in message group")
	}
	name, _ := body["name"].(string)
	canvasType, _ := body["canvas_type"].(string)
	if canvasType == "" {
		canvasType = "code"
	}
	meta, _ := body["meta"].(map[string]any)
	if meta == nil {
		meta = map[string]any{}
	}
	startsAt := intFromAny(body["canvas_content_starts_at"])
	endsAt := intFromAny(body["canvas_content_ends_at"])
	codeLang, _ := body["code_language"].(string)

	if startsAt > endsAt {
		return nil, apierr.BadRequest("canvas_content_starts_at must be <= canvas_content_ends_at")
	}

	// 1. Fetch the existing text message item
	q := fmt.Sprintf(`SELECT mi.id, mi.order_index, mt.content
		FROM %s.chat_message_items mi
		JOIN %s.chat_messages_text mt ON mt.id = mi.id
		WHERE mi.id = $1 AND mi.message_group_id = $2`, s, s)

	var oldItemID objectids.ObjectID
	var orderIndex int
	var oldContent string
	err := r.pool.QueryRow(ctx, q, messageItemID, messageGroupID).Scan(&oldItemID, &orderIndex, &oldContent)
	if err != nil {
		if err == pgx.ErrNoRows {
			return nil, apierr.BadRequest("No such message in message group")
		}
		return nil, fmt.Errorf("fetch message item: %w", err)
	}

	// The selection must be INSIDE the message, and it is refused here rather
	// than clamped.
	//
	// The offsets are byte positions the CLIENT computes over text it holds a
	// copy of, so a selection the stored message cannot satisfy is ordinary
	// caller input: a message edited or regenerated between the read and the
	// selection produces one, and so does an off-by-one in a client. Without
	// this the slice below indexed the string out of range and took the whole
	// request down — the caller read a server error for a selection it made,
	// and the panic said nothing about which of the two ends was wrong.
	//
	// Clamping was the other option and is worse: silently carving a
	// DIFFERENT range than the user selected splits their message somewhere
	// they did not choose, and the split is destructive (the original text
	// item is deleted). A refusal leaves the message as it was.
	if startsAt < 0 || endsAt > len(oldContent) {
		return nil, apierr.BadRequest("canvas_content_starts_at and canvas_content_ends_at must lie inside the message content")
	}
	// The carve deletes the original text item, so a held transcript
	// (ADR-0042 decision 4) is refused before it is rewritten.
	var conversationID objectids.ConversationID
	if err := r.pool.QueryRow(ctx, fmt.Sprintf(`SELECT conversation_id FROM %s.chat_message_group WHERE id = $1`, s),
		messageGroupID).Scan(&conversationID); err != nil {
		return nil, fmt.Errorf("fetch message conversation: %w", err)
	}
	if err := refuseIfHeld(ctx, r.pool, projectID, conversationID); err != nil {
		return nil, err
	}

	// 2. Slice content
	preContent := ""
	canvasContent := oldContent[startsAt:endsAt]
	postContent := ""
	if startsAt > 0 {
		preContent = oldContent[:startsAt]
	}
	if endsAt < len(oldContent) {
		postContent = oldContent[endsAt:]
	}
	// Refused BEFORE anything is rewritten: the carve below deletes the text
	// item, so a refusal after it would lose the answer. The cap is what keeps
	// a canvas inside the chat history's budget (conversations.
	// MaxCanvasContentBytes explains the number).
	if err := conversations.CheckCanvasContent(canvasContent); err != nil {
		return nil, err
	}

	// 3. Delete old text item (cascades from chat_messages_text)
	delTextQ := fmt.Sprintf(`DELETE FROM %s.chat_messages_text WHERE id = $1`, s)
	if _, err := r.pool.Exec(ctx, delTextQ, oldItemID); err != nil {
		return nil, fmt.Errorf("delete old text item: %w", err)
	}
	delItemQ := fmt.Sprintf(`DELETE FROM %s.chat_message_items WHERE id = $1`, s)
	if _, err := r.pool.Exec(ctx, delItemQ, oldItemID); err != nil {
		return nil, fmt.Errorf("delete old message item: %w", err)
	}

	// 4. Insert new items with proper ordering
	newOrder := orderIndex
	insertItemQ := fmt.Sprintf(`INSERT INTO %s.chat_message_items (id, item_type, order_index, meta, message_group_id, created_at)
		VALUES (gen_random_uuid(), $1, $2, '{}'::jsonb, $3, now() AT TIME ZONE 'UTC') RETURNING id, id::text`, s)
	insertTextQ := fmt.Sprintf(`INSERT INTO %s.chat_messages_text (id, content) VALUES ($1, $2)`, s)

	if preContent != "" {
		var preID objectids.ObjectID
		var preUUID string
		err = r.pool.QueryRow(ctx, insertItemQ, "text_message", newOrder, messageGroupID).Scan(&preID, &preUUID)
		if err != nil {
			return nil, fmt.Errorf("insert pre-canvas text: %w", err)
		}
		_, err = r.pool.Exec(ctx, insertTextQ, preID, preContent)
		if err != nil {
			return nil, fmt.Errorf("insert pre-canvas text content: %w", err)
		}
		newOrder++
	}

	// Insert canvas message item
	var canvasItemID objectids.ObjectID
	var canvasUUID string
	err = r.pool.QueryRow(ctx, insertItemQ, "canvas_message", newOrder, messageGroupID).Scan(&canvasItemID, &canvasUUID)
	if err != nil {
		return nil, fmt.Errorf("insert canvas item: %w", err)
	}
	newOrder++

	// Insert canvas record
	insertCanvasQ := fmt.Sprintf(`INSERT INTO %s.chat_messages_canvas (id, name, canvas_type) VALUES ($1, $2, $3)`, s)
	_, err = r.pool.Exec(ctx, insertCanvasQ, canvasItemID, name, canvasType)
	if err != nil {
		return nil, fmt.Errorf("insert canvas record: %w", err)
	}

	// Insert canvas version
	insertVersionQ := fmt.Sprintf(`INSERT INTO %s.chat_canvas_versions (canvas_content, code_language, canvas_item_id, created_at)
		VALUES ($1, $2, $3, now() AT TIME ZONE 'UTC') RETURNING id, created_at`, s)
	var versionID objectids.ObjectID
	var versionCreatedAt time.Time
	err = r.pool.QueryRow(ctx, insertVersionQ, canvasContent, nilIfEmpty(codeLang), canvasItemID).Scan(&versionID, &versionCreatedAt)
	if err != nil {
		return nil, fmt.Errorf("insert canvas version: %w", err)
	}

	if postContent != "" {
		var postID objectids.ObjectID
		var postUUID string
		err = r.pool.QueryRow(ctx, insertItemQ, "text_message", newOrder, messageGroupID).Scan(&postID, &postUUID)
		if err != nil {
			return nil, fmt.Errorf("insert post-canvas text: %w", err)
		}
		_, err = r.pool.Exec(ctx, insertTextQ, postID, postContent)
		if err != nil {
			return nil, fmt.Errorf("insert post-canvas text content: %w", err)
		}
	}

	// 5. Re-order any existing items that were before the old item
	reorderQ := fmt.Sprintf(`UPDATE %s.chat_message_items
		SET order_index = order_index + 100
		WHERE message_group_id = $1 AND id != $2 AND order_index < $3`, s)
	if _, err := r.pool.Exec(ctx, reorderQ, messageGroupID, canvasItemID, orderIndex); err != nil {
		return nil, fmt.Errorf("reorder message items: %w", err)
	}

	// 6. Build response matching CanvasItemDetail
	result := map[string]any{
		"id":          canvasItemID,
		"uuid":        canvasUUID,
		"name":        name,
		"canvas_type": canvasType,
		"item_type":   "canvas_message",
		"meta":        meta,
		"editors":     []any{},
		"created_at":  versionCreatedAt,
		"latest_version": map[string]any{
			"id":             versionID,
			"canvas_content": canvasContent,
			"code_language":  codeLang,
			"created_at":     versionCreatedAt,
		},
	}

	return result, nil
}

// canvasItemPredicate matches a canvas message item by its GUID. Another text
// names no canvas.
func canvasItemPredicate(canvasID string) (predicate string, ok bool) {
	if _, ok := objectids.Param[objectids.ObjectID](canvasID); !ok {
		return "", false
	}
	return "mi.id = $1::uuid", true
}

// canvasRow is one canvas message item with the newest version on it.
type canvasRow struct {
	itemID     objectids.ObjectID
	itemUUID   string
	name       string
	canvasType string
	// The newest `chat_canvas_versions` row. `versionID` is nil when the canvas
	// carries none, which is a real state: `CreateCanvas` writes one, but a
	// row imported from elsewhere need not have.
	versionID *objectids.ObjectID
	content   string
	language  string
	createdAt time.Time
	groupUUID string
}

// readCanvas loads a canvas item and its newest version.
//
// The version is picked by `created_at DESC, seq DESC` and not by `seq` alone:
// the column is the ordering the deployed schema indexes, and the seq
// tiebreaker keeps two versions written inside one clock tick deterministic.
func (r *ConversationsRepo) readCanvas(ctx context.Context, s, canvasID string) (canvasRow, error) {
	predicate, ok := canvasItemPredicate(canvasID)
	if !ok {
		return canvasRow{}, apierr.NotFound("canvas not found")
	}
	q := fmt.Sprintf(`
		SELECT mi.id, COALESCE(mi.id::text, ''), cv.name, cv.canvas_type,
			ver.id, COALESCE(ver.canvas_content, ''), COALESCE(ver.code_language, ''),
			COALESCE(ver.created_at, now() AT TIME ZONE 'UTC'), COALESCE(mg.id::text, '')
		FROM %s.chat_message_items mi
		JOIN %s.chat_messages_canvas cv ON cv.id = mi.id
		LEFT JOIN %s.chat_message_group mg ON mg.id = mi.message_group_id
		LEFT JOIN LATERAL (
			SELECT id, canvas_content, code_language, created_at
			FROM %s.chat_canvas_versions v
			WHERE v.canvas_item_id = mi.id
			ORDER BY v.created_at DESC, v.seq DESC
			LIMIT 1
		) ver ON true
		WHERE %s`, s, s, s, s, predicate)

	var row canvasRow
	if err := r.pool.QueryRow(ctx, q, canvasID).Scan(
		&row.itemID, &row.itemUUID, &row.name, &row.canvasType,
		&row.versionID, &row.content, &row.language, &row.createdAt, &row.groupUUID,
	); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return canvasRow{}, apierr.NotFound("canvas not found")
		}
		return canvasRow{}, fmt.Errorf("conversations: read canvas: %w", err)
	}
	return row, nil
}

// canvasResponse is the one shape both canvas reads answer.
//
// FLAT AND NESTED AT ONCE, deliberately: the REST client normalises the flat
// keys (`entities/canvas/lib/normalise.ts` reads `canvas_content` and
// `code_language` off the top level), while a message item embeds the nested
// `latest_version` (the baseline's chat history patches
// `item_details.latest_version.canvas_content`). Answering one of the two
// would leave the other reader with an undefined document and no error.
func canvasResponse(row canvasRow) map[string]any {
	latest := map[string]any{
		"id":             row.versionID,
		"canvas_content": row.content,
		"code_language":  row.language,
		"created_at":     row.createdAt,
	}
	response := map[string]any{
		"id":             row.itemID,
		"uuid":           row.itemUUID,
		"name":           row.name,
		"canvas_type":    row.canvasType,
		"item_type":      "canvas_message",
		"editors":        []any{},
		"created_at":     row.createdAt,
		"canvas_content": row.content,
		"code_language":  row.language,
		"latest_version": latest,
	}
	if row.groupUUID != "" {
		response["message_group_uuid"] = row.groupUUID
	}
	return response
}

// canvasItemDetailsInput is what one `canvas_message` row carries.
type canvasItemDetailsInput struct {
	itemID    objectids.ObjectID
	itemUUID  string
	name      string
	canvasT   string
	versionID *objectids.ObjectID
	content   *string
	language  *string
	createdAt *time.Time
}

// canvasItemDetails shapes a canvas message item the way the chat history
// reads it: `item_details.latest_version.canvas_content`, with the flat keys
// beside it for the REST normaliser (see canvasResponse for why both).
func canvasItemDetails(in canvasItemDetailsInput) map[string]any {
	content := ""
	if in.content != nil {
		content = *in.content
	}
	language := ""
	if in.language != nil {
		language = *in.language
	}
	latest := map[string]any{
		// null for a canvas that has no version yet.
		"id":             in.versionID,
		"canvas_content": content,
		"code_language":  language,
	}
	if in.createdAt != nil {
		latest["created_at"] = *in.createdAt
	}
	details := map[string]any{
		"id":             in.itemID,
		"item_type":      "canvas_message",
		"name":           in.name,
		"canvas_type":    in.canvasT,
		"canvas_content": content,
		"code_language":  language,
		"editors":        []any{},
		"latest_version": latest,
	}
	if in.itemUUID != "" {
		details["uuid"] = in.itemUUID
	}
	return details
}

// GetCanvas serves `GET /elitea_core/canvas/prompt_lib/{p}/{canvasID}`.
//
// It used to read `chat_conversations` by that id and answer the
// CONVERSATION's name — a different table, a different id space and a
// document with no canvas content in it at all. A caller asking for a canvas
// got either somebody's conversation or a 404, and never the text it was
// editing.
func (r *ConversationsRepo) GetCanvas(ctx context.Context, projectID, canvasID string) (map[string]any, error) {
	row, err := r.readCanvas(ctx, schema(projectID), canvasID)
	if err != nil {
		return nil, err
	}
	return canvasResponse(row), nil
}

// UpdateCanvas serves `PUT /elitea_core/canvas/prompt_lib/{p}/{canvasID}` —
// the only route that can persist an edit made in the canvas editor.
//
// WHAT IT USED TO DO, because the failure was silent and destructive in two
// directions at once: `UPDATE chat_conversations SET name = $1 WHERE id = $2`.
// The canvas id was read as a CONVERSATION id, so a save either matched
// nothing (uuid against an integer column — an error the handler reported as a
// 500) or RENAMED an unrelated conversation to the canvas's title. The edited
// text was never written anywhere: `chat_canvas_versions` had exactly one
// writer, `CreateCanvas`, so every edit after the first was lost the moment
// the editor closed.
//
// A new VERSION row, not an update in place: the table is a version history
// (`chat_canvas_versions`, `chat_canvas_version_authors`) and the reads above
// take the newest. Overwriting the current row would make the history a lie
// and lose the previous text.
func (r *ConversationsRepo) UpdateCanvas(ctx context.Context, projectID, canvasID string, body map[string]any) error {
	// New text is held to the cap BEFORE anything is written, so a refused
	// edit does not leave a renamed canvas behind. A language-only PUT carries
	// already-stored text forward and is never refused for its size.
	if content, ok := body["canvas_content"].(string); ok {
		if err := conversations.CheckCanvasContent(content); err != nil {
			return err
		}
	}
	s := schema(projectID)
	row, err := r.readCanvas(ctx, s, canvasID)
	if err != nil {
		return err
	}

	// Name and type are updated only when stated, for the reason the
	// conversation Update states its own: the editor PUTs a language change
	// alone, and reading an absent key as "" would blank the canvas's title.
	if name, ok := body["name"].(string); ok && name != "" {
		if _, err := r.pool.Exec(ctx,
			fmt.Sprintf(`UPDATE %s.chat_messages_canvas SET name = $1 WHERE id = $2`, s), name, row.itemID); err != nil {
			return fmt.Errorf("conversations: update canvas name: %w", err)
		}
	}
	if canvasType, ok := body["canvas_type"].(string); ok && canvasType != "" {
		if _, err := r.pool.Exec(ctx,
			fmt.Sprintf(`UPDATE %s.chat_messages_canvas SET canvas_type = $1 WHERE id = $2`, s), canvasType, row.itemID); err != nil {
			return fmt.Errorf("conversations: update canvas type: %w", err)
		}
	}

	content, hasContent := body["canvas_content"].(string)
	language, hasLanguage := body["code_language"].(string)
	if !hasContent && !hasLanguage {
		return nil
	}
	// A language-only PUT carries the text forward rather than blanking it:
	// `canvas_content` is NOT NULL, and a version holding "" would read as a
	// canvas the user emptied.
	if !hasContent {
		content = row.content
	}
	if !hasLanguage {
		language = row.language
	}
	if _, err := r.pool.Exec(ctx, fmt.Sprintf(`
		INSERT INTO %s.chat_canvas_versions (canvas_content, code_language, canvas_item_id, created_at)
		VALUES ($1, $2, $3, now() AT TIME ZONE 'UTC')`, s), content, nilIfEmpty(language), row.itemID); err != nil {
		return fmt.Errorf("conversations: write canvas version: %w", err)
	}
	return nil
}

func (r *ConversationsRepo) GetMessageByUUID(ctx context.Context, projectID, messageUUID string) (map[string]any, error) {
	s := schema(projectID)

	// Get message group by UUID
	q := fmt.Sprintf(`SELECT mg.id, mg.id::text, mg.author_participant_id, mg.sent_to_id, mg.reply_to_id, mg.meta,
		mg.author_kind, mg.addressed_to, mg.visibility, mg.cause
		FROM %s.chat_message_group mg WHERE mg.id::text = $1`, s)

	var groupID objectids.MessageID
	var groupUUID string
	var authorPID *objectids.ParticipantID
	var sentToID *objectids.ParticipantID
	var replyToID *objectids.MessageID
	var metaBytes []byte
	var addressing messageAddressing
	err := r.pool.QueryRow(ctx, q, messageUUID).Scan(&groupID, &groupUUID, &authorPID, &sentToID, &replyToID, &metaBytes,
		&addressing.authorKind, &addressing.addressedTo, &addressing.visibility, &addressing.cause)
	if err != nil {
		if err == pgx.ErrNoRows {
			return nil, apierr.NotFound("message not found")
		}
		return nil, fmt.Errorf("get message: %w", err)
	}

	var meta map[string]any
	_ = json.Unmarshal(metaBytes, &meta) // best-effort: DB column is trusted JSON
	// issue 1923: this answer's sub-agent lanes are rows of their own
	// (chat_message_subagent_lanes), folded onto meta.subagents_v1 here.
	if lanesByGroup, err := subAgentLanesByGroup(ctx, r.pool, s, []objectids.MessageID{groupID}); err != nil {
		return nil, err
	} else {
		applySubAgentLanes(&meta, lanesByGroup[groupID])
	}

	// Get message items with their content, ordered
	qi := fmt.Sprintf(`SELECT mi.id, mi.id::text, mi.item_type, mi.order_index, mi.meta,
		COALESCE(mt.content, '') as text_content,
		COALESCE(mc.name, '') as canvas_name,
		COALESCE(mc.canvas_type, '') as canvas_type
		FROM %s.chat_message_items mi
		LEFT JOIN %s.chat_messages_text mt ON mt.id = mi.id
		LEFT JOIN %s.chat_messages_canvas mc ON mc.id = mi.id
		WHERE mi.message_group_id = $1
		ORDER BY mi.order_index ASC, mi.seq ASC`, s, s, s)

	rows, err := r.pool.Query(ctx, qi, groupID)
	if err != nil {
		return nil, fmt.Errorf("query message items: %w", err)
	}
	defer rows.Close()

	var items []map[string]any
	for rows.Next() {
		var itemID objectids.ObjectID
		var itemUUID, itemType string
		var oIdx int
		var itemMetaBytes []byte
		var textContent, canvasName, canvasTypeStr string
		if err := rows.Scan(&itemID, &itemUUID, &itemType, &oIdx, &itemMetaBytes, &textContent, &canvasName, &canvasTypeStr); err != nil {
			return nil, fmt.Errorf("scan message item: %w", err)
		}

		item := map[string]any{
			"id":        itemID,
			"uuid":      itemUUID,
			"item_type": itemType,
		}

		switch itemType {
		case "text_message":
			item["item_details"] = map[string]any{"content": textContent}
		case "canvas_message":
			item["item_details"] = map[string]any{
				"name":        canvasName,
				"canvas_type": canvasTypeStr,
			}
		}

		items = append(items, item)
	}

	result := map[string]any{
		"id":                    groupID,
		"uuid":                  groupUUID,
		"author_participant_id": authorPID,
		"sent_to_id":            sentToID,
		"reply_to_id":           replyToID,
		"meta":                  meta,
		"message_items":         items,
	}
	addressing.apply(result)

	return result, nil
}

// messageGroupExists proves a message-group uuid names a row IN THIS
// PROJECT'S SCHEMA — chat_message_group.uuid is generated per tenant, so
// "some project has this uuid" (what the feedback table's own FK checks) is
// not the same claim as "this project does".
func (r *ConversationsRepo) messageGroupExists(ctx context.Context, s, messageUUID string) (bool, error) {
	var exists bool
	q := fmt.Sprintf(`SELECT EXISTS(SELECT 1 FROM %s.chat_message_group WHERE id = $1::uuid)`, s)
	if err := r.pool.QueryRow(ctx, q, messageUUID).Scan(&exists); err != nil {
		return false, fmt.Errorf("conversations: check message exists: %w", err)
	}
	return exists, nil
}

// readMessageFeedbackSummary reads the aggregate like/dislike counts for one
// message plus the CALLER's own row (nil when they have not rated it yet).
// Shared by all three feedback endpoints — Get answers it directly, Set and
// Delete each return the summary AFTER their write so the client never has
// to issue a second request to see the effect of the first.
func (r *ConversationsRepo) readMessageFeedbackSummary(ctx context.Context, s, messageUUID, userID string) (conversations.MessageFeedbackSummary, error) {
	var summary conversations.MessageFeedbackSummary

	aggQ := fmt.Sprintf(`
		SELECT
			COUNT(*) FILTER (WHERE rating = 1) AS likes,
			COUNT(*) FILTER (WHERE rating = -1) AS dislikes
		FROM %s.chat_message_feedback WHERE message_group_uuid = $1::uuid`, s)
	if err := r.pool.QueryRow(ctx, aggQ, messageUUID).Scan(&summary.Likes, &summary.Dislikes); err != nil {
		return summary, fmt.Errorf("conversations: aggregate message feedback: %w", err)
	}

	// An empty userID is an unauthenticated caller (GetMessageFeedback is
	// reachable with one in the same defensive style GetMessage is) — there
	// is no "mine" to look up.
	if userID == "" {
		return summary, nil
	}

	mineQ := fmt.Sprintf(`
		SELECT rating, COALESCE(comment, '')
		FROM %s.chat_message_feedback WHERE message_group_uuid = $1::uuid AND user_id = $2`, s)
	var rating int
	var comment string
	switch err := r.pool.QueryRow(ctx, mineQ, messageUUID, userID).Scan(&rating, &comment); {
	case err == nil:
		summary.Mine = &conversations.MessageFeedback{Rating: rating, Comment: comment}
	case errors.Is(err, pgx.ErrNoRows):
		// No vote from this caller yet — Mine stays nil, not an error.
	default:
		return summary, fmt.Errorf("conversations: read caller's message feedback: %w", err)
	}

	return summary, nil
}

// GetMessageFeedback answers the aggregate counts plus the caller's own vote
// for one message (#880). 404s a message that does not exist in this
// project, same as GetMessageByUUID — "feedback for a message this project
// never had" is not a meaningful zero.
func (r *ConversationsRepo) GetMessageFeedback(ctx context.Context, projectID, messageUUID, userID string) (conversations.MessageFeedbackSummary, error) {
	s := schema(projectID)
	if _, err := uuid.Parse(messageUUID); err != nil {
		return conversations.MessageFeedbackSummary{}, apierr.NotFound("message not found")
	}
	exists, err := r.messageGroupExists(ctx, s, messageUUID)
	if err != nil {
		return conversations.MessageFeedbackSummary{}, err
	}
	if !exists {
		return conversations.MessageFeedbackSummary{}, apierr.NotFound("message not found")
	}
	return r.readMessageFeedbackSummary(ctx, s, messageUUID, userID)
}

// SetMessageFeedback upserts the caller's like/dislike + optional comment on
// one message (#880). ON CONFLICT DO UPDATE is what makes "change your mind"
// replace the row instead of accumulating a second one — the table's own
// UNIQUE(message_group_uuid, user_id) constraint (tenant/0135) is what makes
// that safe under a concurrent write from the same user (two tabs, a retried
// request): both upserts land, in commit order, and neither can duplicate.
func (r *ConversationsRepo) SetMessageFeedback(ctx context.Context, projectID, messageUUID, userID string, rating int, comment string) (conversations.MessageFeedbackSummary, error) {
	s := schema(projectID)
	if _, err := uuid.Parse(messageUUID); err != nil {
		return conversations.MessageFeedbackSummary{}, apierr.NotFound("message not found")
	}
	exists, err := r.messageGroupExists(ctx, s, messageUUID)
	if err != nil {
		return conversations.MessageFeedbackSummary{}, err
	}
	if !exists {
		return conversations.MessageFeedbackSummary{}, apierr.NotFound("message not found")
	}

	upsert := fmt.Sprintf(`
		INSERT INTO %s.chat_message_feedback (message_group_uuid, user_id, rating, comment, created_at, updated_at)
		VALUES ($1::uuid, $2, $3, NULLIF($4, ''), (now() AT TIME ZONE 'UTC'), (now() AT TIME ZONE 'UTC'))
		ON CONFLICT (message_group_uuid, user_id)
		DO UPDATE SET rating = EXCLUDED.rating, comment = EXCLUDED.comment, updated_at = (now() AT TIME ZONE 'UTC')`, s)
	if _, err := r.pool.Exec(ctx, upsert, messageUUID, userID, rating, comment); err != nil {
		return conversations.MessageFeedbackSummary{}, fmt.Errorf("conversations: set message feedback: %w", err)
	}

	return r.readMessageFeedbackSummary(ctx, s, messageUUID, userID)
}

// DeleteMessageFeedback retracts the caller's own like/dislike on one
// message (#880). Deleting a row that never existed (the caller had not
// voted) is a no-op, not an error — the returned summary is simply
// unchanged, matching DELETE's usual idempotent shape.
func (r *ConversationsRepo) DeleteMessageFeedback(ctx context.Context, projectID, messageUUID, userID string) (conversations.MessageFeedbackSummary, error) {
	s := schema(projectID)
	if _, err := uuid.Parse(messageUUID); err != nil {
		return conversations.MessageFeedbackSummary{}, apierr.NotFound("message not found")
	}

	del := fmt.Sprintf(`DELETE FROM %s.chat_message_feedback WHERE message_group_uuid = $1::uuid AND user_id = $2`, s)
	if _, err := r.pool.Exec(ctx, del, messageUUID, userID); err != nil {
		return conversations.MessageFeedbackSummary{}, fmt.Errorf("conversations: delete message feedback: %w", err)
	}

	return r.readMessageFeedbackSummary(ctx, s, messageUUID, userID)
}

// ListMessageFeedbackBatch answers every message's like/dislike summary in
// ONE query — Export's caller (export.go) walks up to exportMessageCap
// messages, and reading feedback one message at a time would turn one
// export into a query per message. Messages with no feedback row at all are
// simply absent from the returned map, same absence-means-unrated contract
// `readMessageFeedbackSummary` uses for `Mine`.
func (r *ConversationsRepo) ListMessageFeedbackBatch(ctx context.Context, projectID string, messageUUIDs []string, userID string) (map[string]conversations.MessageFeedbackSummary, error) {
	result := make(map[string]conversations.MessageFeedbackSummary)
	if len(messageUUIDs) == 0 {
		return result, nil
	}
	s := schema(projectID)

	q := fmt.Sprintf(`
		SELECT message_group_uuid::text, rating, COALESCE(comment, ''), user_id::text
		FROM %s.chat_message_feedback WHERE message_group_uuid = ANY($1::uuid[])`, s)
	rows, err := r.pool.Query(ctx, q, messageUUIDs)
	if err != nil {
		return nil, fmt.Errorf("conversations: batch message feedback: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var messageUUID, comment, rowUserID string
		var rating int
		if err := rows.Scan(&messageUUID, &rating, &comment, &rowUserID); err != nil {
			return nil, fmt.Errorf("conversations: scan batch message feedback: %w", err)
		}
		summary := result[messageUUID]
		switch rating {
		case 1:
			summary.Likes++
		case -1:
			summary.Dislikes++
		}
		if userID != "" && rowUserID == userID {
			mine := conversations.MessageFeedback{Rating: rating, Comment: comment}
			summary.Mine = &mine
		}
		result[messageUUID] = summary
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("conversations: batch message feedback: %w", err)
	}
	return result, nil
}

func (r *ConversationsRepo) UpdateAttachmentStorage(ctx context.Context, projectID, conversationID string, body map[string]any) error {
	s := schema(projectID)
	id, err := r.resolveConversationID(ctx, projectID, conversationID)
	if err != nil {
		return err
	}
	data, _ := json.Marshal(body)
	q := fmt.Sprintf(`UPDATE %s.chat_conversations SET meta = jsonb_set(COALESCE(meta, '{}')::jsonb, '{attachment_storage}', $1::jsonb) WHERE id = $2`, s)
	if _, err := r.pool.Exec(ctx, q, data, id); err != nil {
		return fmt.Errorf("conversations: update attachment storage: %w", err)
	}
	return nil
}

func (r *ConversationsRepo) AddAttachments(ctx context.Context, projectID, conversationID string, body map[string]any) error {
	s := schema(projectID)
	id, err := r.resolveConversationID(ctx, projectID, conversationID)
	if err != nil {
		return err
	}
	data, _ := json.Marshal(body)
	q := fmt.Sprintf(`UPDATE %s.chat_conversations SET meta = jsonb_set(COALESCE(meta, '{}')::jsonb, '{attachments}', $1::jsonb) WHERE id = $2`, s)
	if _, err := r.pool.Exec(ctx, q, data, id); err != nil {
		return fmt.Errorf("conversations: add attachments: %w", err)
	}
	return nil
}

func (r *ConversationsRepo) DeleteAttachments(ctx context.Context, projectID, conversationID string) error {
	s := schema(projectID)
	id, err := r.resolveConversationID(ctx, projectID, conversationID)
	if err != nil {
		return err
	}
	// The handler asks ConversationHeld before it deletes the bytes; this is
	// the same refusal for any other caller of the repository.
	if err := refuseIfHeld(ctx, r.pool, projectID, id); err != nil {
		return err
	}
	q := fmt.Sprintf(`UPDATE %s.chat_conversations SET meta = (COALESCE(meta, '{}')::jsonb - 'attachments') WHERE id = $1`, s)
	if _, err := r.pool.Exec(ctx, q, id); err != nil {
		return fmt.Errorf("conversations: delete attachments: %w", err)
	}
	return nil
}

// GetContextState reads conversation settings, analytics, transcript size,
// and the latest active (otherwise latest updated) response measurement. The
// existing conversation_id index limits the response lookup to this transcript;
// it returns at most one record and never scans worker checkpoints.
//
// It replaces GetContextAnalytics, which assembled the whole status document
// inside the repository AND invented the number at its centre:
//
//	currentTokens := msgCount * 500
//
// Every conversation therefore reported a token usage that was a function of
// its message count and of nothing else. Token counting belongs to the runtime
// that assembles a turn with the model's own tokenizer; this service does not
// run it. The repository now returns what the database actually holds and lets
// contextsettings.BuildStatus report the absence — see
// contextsettings.AnalyticsUnavailableReason.
func (r *ConversationsRepo) GetContextState(ctx context.Context, projectID, conversationID string) (contextsettings.ConversationState, error) {
	s := schema(projectID)
	id, err := r.resolveConversationID(ctx, projectID, conversationID)
	if err != nil {
		return contextsettings.ConversationState{}, err
	}

	q := fmt.Sprintf(`
		SELECT COALESCE(c.meta, '{}'::jsonb) -> 'context_strategy',
			COALESCE(c.meta, '{}'::jsonb) -> 'context_analytics',
			(SELECT COUNT(*) FROM %s.chat_message_group mg WHERE mg.conversation_id = c.id),
			(SELECT CASE
				WHEN mg.meta->'runtime_context'->>'execution_id' = mg.task_id
				 AND mg.meta->'runtime_context'->>'execution_generation' = mg.meta->>'execution_generation'
				THEN mg.meta->'runtime_context' || jsonb_build_object('active', mg.is_streaming)
				ELSE NULL END
			 FROM %s.chat_message_group mg
			 WHERE mg.conversation_id = c.id AND NULLIF(mg.task_id, '') IS NOT NULL
			 ORDER BY mg.is_streaming DESC, COALESCE(mg.updated_at, mg.created_at) DESC, mg.seq DESC LIMIT 1),
			c.id::text
		FROM %s.chat_conversations c WHERE c.id = $1`, s, s, s)

	var state contextsettings.ConversationState
	var conversationUUID string
	if err := r.pool.QueryRow(ctx, q, id).Scan(&state.Strategy, &state.Analytics, &state.MessageGroupsTotal, &state.RuntimeContext, &conversationUUID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return contextsettings.ConversationState{}, apierr.NotFound("conversation not found")
		}
		return contextsettings.ConversationState{}, fmt.Errorf("conversations: get context state: %w", err)
	}
	// Each agent's own meter (issue 1610): its latest answer's measurement,
	// or its latest idle compaction's when that is newer.
	project, ok := objectids.Param[objectids.ProjectID](projectID)
	if !ok {
		return state, nil
	}
	agents, err := (&AgentIdleCompactionsRepository{pool: r.pool}).LatestAgentContexts(ctx, project, conversationUUID)
	if err != nil {
		return contextsettings.ConversationState{}, fmt.Errorf("conversations: get agent contexts: %w", err)
	}
	for _, agent := range agents {
		state.AgentContexts = append(state.AgentContexts, contextsettings.AgentContextRecord{
			ParticipantID: agent.ParticipantID, RuntimeContext: agent.RuntimeContext, Idle: agent.Idle,
		})
	}
	return state, nil
}

// UpdateContextStrategy replaces `meta.context_strategy` with one RESOLVED
// strategy document.
//
// It takes the typed value rather than the request body on purpose. The route
// used to write the raw body straight into the column, so a partial form —
// which is the only kind the UI sends — silently dropped every key it did not
// mention (apps/elitea-web's context-budget widget carries a comment warning
// its future editor about exactly that). Merging happens once, in the handler,
// against the resolved strategy; what reaches the column is always complete.
func (r *ConversationsRepo) UpdateContextStrategy(ctx context.Context, projectID, conversationID string, strategy contextsettings.Strategy) error {
	s := schema(projectID)
	id, err := r.resolveConversationID(ctx, projectID, conversationID)
	if err != nil {
		return err
	}
	data, err := json.Marshal(strategy)
	if err != nil {
		return fmt.Errorf("conversations: encode context strategy: %w", err)
	}
	q := fmt.Sprintf(`UPDATE %s.chat_conversations SET meta = jsonb_set(COALESCE(meta, '{}')::jsonb, '{context_strategy}', $1::jsonb) WHERE id = $2`, s)
	if _, err := r.pool.Exec(ctx, q, data, id); err != nil {
		return fmt.Errorf("conversations: update context strategy: %w", err)
	}
	return nil
}

func (r *ConversationsRepo) DeleteMessages(ctx context.Context, projectID, conversationID string) error {
	s := schema(projectID)
	id, err := r.resolveConversationID(ctx, projectID, conversationID)
	if err != nil {
		return err
	}

	// DEFECT #599: this used to delete from `chat_messages`, which no
	// migration in this repository creates — the transcript lives in
	// chat_message_group -> chat_message_items -> chat_messages_text
	// (migrations/tenant/0123_agent_chat_message_tables.sql), the same graph
	// ListMessages reads. On a clean install the statement raised 42P01, so
	// clearing a conversation answered 500; where the legacy runtime had
	// created the old table it succeeded and cleared nothing the user could
	// see. Deleting the group graph is what "clear this conversation's
	// messages" means.
	//
	// chat_messages_text and chat_messages_context cascade from
	// chat_message_items, and chat_message_trace_step cascades from
	// chat_message_group, so two statements cover the whole subtree.
	transaction, err := r.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("conversations: delete messages: %w", err)
	}
	defer func() { _ = transaction.Rollback(ctx) }()

	// A legal hold keeps the transcript (ADR-0042 decision 4): clearing it
	// would delete everything the hold exists to keep.
	if err := refuseIfHeld(ctx, transaction, projectID, id); err != nil {
		return err
	}
	if err := beginAnswerDelete(ctx, transaction, projectID, "conversation_id", []objectids.ConversationID{id}); err != nil {
		return err
	}

	items := fmt.Sprintf(`DELETE FROM %s.chat_message_items
		WHERE message_group_id IN (SELECT id FROM %s.chat_message_group WHERE conversation_id = $1)`, s, s)
	if _, err := transaction.Exec(ctx, items, id); err != nil {
		return fmt.Errorf("conversations: delete message items: %w", err)
	}
	groups := fmt.Sprintf(`DELETE FROM %s.chat_message_group WHERE conversation_id = $1`, s)
	if _, err := transaction.Exec(ctx, groups, id); err != nil {
		return fmt.Errorf("conversations: delete message groups: %w", err)
	}
	if err := transaction.Commit(ctx); err != nil {
		return fmt.Errorf("conversations: delete messages commit: %w", err)
	}
	return nil
}

// DeleteMessage removes one message group and the user input it answers,
// addressed by the group's UUID, on behalf of userID. It reports the UUIDs of
// every group it actually removed, newest first.
//
// DEFECT #602: this used to read
//
//	DELETE FROM %s.chat_messages WHERE group_uid = $1
//
// which could not work on ANY deployment. `chat_messages` does not exist on a
// database this repository provisioned (42P01), and on a legacy database,
// where it does exist, it has no `group_uid` column (42703) — see the catalog
// dump at testdata/postgres/legacy-centry-catalog.json. The identifier the
// route carries is a chat_message_group UUID; the legacy handler
// (legacy/plugins/elitea_core/api/v2/message.py:80-83) resolves it that way.
//
// # Why the pair goes together
//
// A turn is two groups: the user's question, and the reply that points back at
// it through reply_to_id. Deleting only the reply leaves a question the model
// will be re-sent on the next turn with no answer beneath it — a transcript
// that reads as though the assistant ignored the user. The legacy runtime
// deletes both (message.py:129-146) and that is the behaviour the chat UI was
// built around.
//
// The pair is followed in ONE direction only: from this group to the group it
// replies to. Deleting a user question does NOT take its answer, because
// reply_to_id points backwards and the answer is the later group — which the
// last-only rule already refuses to skip past.
//
// # The three rules, ported from the legacy runtime
//
// Restoring the delete without them would have been worse than leaving it
// broken: an unconditional delete-by-uuid lets any member of a project with the
// `models.chat.messages.delete` permission remove anyone's message from anyone's
// conversation, and lets a message be removed from the middle of a transcript.
//
//  1. AUTHOR (message.py:91-101). The caller must own the conversation, or be
//     the user who authored this group. A group's author is a participant row,
//     and a participant is only a person when entity_name is 'user' — an
//     'application' participant's entity_meta.id is an AGENT id, so comparing a
//     user id against it would let user 42 delete the messages of agent 42.
//     That is why the entity_name check is part of the predicate rather than an
//     optimisation. The legacy runtime authorises on the named group only, not
//     on its pair, and so does this.
//
//  2. SUMMARIZED (message.py:108-112, and again at :135-139 for the pair). A
//     group whose meta says context.included is false has been folded into a
//     summary; its text is already represented elsewhere in the context window,
//     so deleting the row would not remove the content and would desynchronise
//     the summary from the transcript it summarises. Checked on BOTH groups: if
//     the paired question is summarized, the whole delete is refused rather
//     than half-done, because removing the answer alone is the outcome the
//     pairing exists to prevent.
//
//  3. LAST ONLY (message.py:114-122). Deleting from the middle of a transcript
//     leaves the model with a conversation that never happened. The legacy
//     runtime ordered this check by created_at alone, which is nondeterministic
//     here for the same reason ListMessages needs its id tiebreaker: created_at
//     defaults to a transaction-scoped now(), so a turn's two groups share a
//     timestamp to the microsecond and "the last message" was whichever row
//     Postgres happened to return. This orders by (created_at, id) so the
//     answer is stable, and so it agrees with the order ListMessages renders.
//     The rule applies to the NAMED group; its pair is by construction the
//     group before it, which is exactly what the rule would otherwise forbid.
//
// STATUS CODES DIVERGE FROM LEGACY DELIBERATELY. The legacy runtime answered
// 400 for all three (and for "not found"). Here they are 403, 400 and 400, with
// 404 for a group that does not exist. Nothing switches on the status — the web
// client renders the message body
// (useApplicationChatStreaming.hooks.ts:163-171) — and a permission failure
// reported as "bad request" is the kind of thing that sends the next reader
// looking for a malformed payload.
//
// PORTED SINCE: the legacy attachment cleanup (`delete_attachment`). This
// method reports the refs (DeleteMessageResult.Attachments, collected below)
// and Handler.DeleteMessage removes the bytes when the request carries the flag
// — including the deliberate fix to the legacy ordering, which deletes the
// files BEFORE its own guards run.
//
// STILL NOT PORTED: the per-group socket event, which the returned UUIDs
// replace for the one client that exists.
func (r *ConversationsRepo) DeleteMessage(ctx context.Context, projectID, groupUID, userID string) (conversations.DeleteMessageResult, error) {
	s := schema(projectID)
	var result conversations.DeleteMessageResult
	if _, err := uuid.Parse(groupUID); err != nil {
		return result, apierr.NotFound("message not found")
	}

	transaction, err := r.pool.Begin(ctx)
	if err != nil {
		return result, fmt.Errorf("conversations: delete message: %w", err)
	}
	defer func() { _ = transaction.Rollback(ctx) }()

	// One statement answers all three rules and finds the pair, so nothing can
	// change between the check and the delete: the transaction plus a single
	// read keeps "is this the last group?" true at the moment it is acted on.
	//
	// The paired columns are LEFT JOINed — a group with no reply_to_id, or one
	// whose target has already gone, is an ordinary single delete, not an
	// error.
	inspect := fmt.Sprintf(`
		SELECT mg.id,
			conv.id,
			conv.author_id::text,
			author.entity_name,
			COALESCE(author.entity_meta->>'id', ''),
			COALESCE(mg.meta #>> '{context,included}', 'true'),
			NOT EXISTS (
				SELECT 1 FROM %s.chat_message_group later
				WHERE later.conversation_id = mg.conversation_id
				  AND (later.created_at, later.seq) > (mg.created_at, mg.seq)
			),
			paired.id,
			COALESCE(paired.id::text, ''),
			COALESCE(paired.meta #>> '{context,included}', 'true')
		FROM %s.chat_message_group mg
		JOIN %s.chat_conversations conv ON conv.id = mg.conversation_id
		JOIN %s.chat_participants author ON author.id = mg.author_participant_id
		LEFT JOIN %s.chat_message_group paired ON paired.id = mg.reply_to_id
		WHERE mg.id = $1::uuid`, s, s, s, s, s)

	var groupID objectids.MessageID
	var conversationID objectids.ConversationID
	var conversationAuthorID, authorEntityName, authorEntityID, contextIncluded string
	var isLast bool
	var pairedID *objectids.MessageID
	var pairedUUID, pairedContextIncluded string
	if err := transaction.QueryRow(ctx, inspect, groupUID).Scan(
		&groupID, &conversationID, &conversationAuthorID, &authorEntityName, &authorEntityID, &contextIncluded, &isLast,
		&pairedID, &pairedUUID, &pairedContextIncluded,
	); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return result, apierr.NotFound("message not found")
		}
		return result, fmt.Errorf("conversations: inspect message: %w", err)
	}

	// An empty userID is an unauthenticated caller. It must not match an empty
	// author id either, so it is refused before the comparison rather than by
	// it.
	if userID == "" {
		return result, apierr.Forbidden("message can be deleted only by the message or conversation author")
	}
	authoredByCaller := authorEntityName == "user" && authorEntityID == userID
	if userID != conversationAuthorID && !authoredByCaller {
		return result, apierr.Forbidden("message can be deleted only by the message or conversation author")
	}
	if contextIncluded == "false" {
		return result, apierr.BadRequest("a summarized message cannot be deleted")
	}
	if pairedID != nil && pairedContextIncluded == "false" {
		return result, apierr.BadRequest("a summarized message cannot be deleted")
	}
	if !isLast {
		return result, apierr.BadRequest("only the last message in the conversation can be deleted")
	}
	// After the author check, so a caller who may not touch the message
	// learns nothing about holds; before anything is read for deletion.
	if err := refuseIfHeld(ctx, transaction, projectID, conversationID); err != nil {
		return result, err
	}

	doomed := []objectids.MessageID{groupID}
	deleted := []string{groupUID}
	if pairedID != nil {
		doomed = append(doomed, *pairedID)
		deleted = append(deleted, pairedUUID)
	}
	if err := beginAnswerDelete(ctx, transaction, projectID, "id", doomed); err != nil {
		return result, err
	}

	// Read the attachments BEFORE anything is deleted. `chat_messages_attachment`
	// cascades from `chat_message_items` (tenant migration 0127), so the item
	// delete below takes these rows with it — after that there is nothing left
	// naming the stored files, and the handler could not clean them up even if
	// asked. The bytes themselves are the handler's to remove, and only once
	// this transaction has committed; see Handler.DeleteMessage for why that
	// ordering deliberately differs from the legacy one.
	//
	// Selected by `item_type` as well as by the join, because the discriminator
	// and the payload table are two statements of the same fact and this is the
	// place a disagreement between them would show up as silent data loss.
	// Shared with ConversationsRepo.Delete, which needs the same refs for the
	// whole conversation — see collectGroupAttachments.
	result.Attachments, err = collectGroupAttachments(ctx, transaction, s, doomed)
	if err != nil {
		return result, err
	}

	// chat_message_items does not cascade from chat_message_group, so the items
	// go first. chat_messages_text/_context/_attachment cascade from the items,
	// and chat_message_trace_step cascades from the group.
	items := fmt.Sprintf(`DELETE FROM %s.chat_message_items WHERE message_group_id = ANY($1)`, s)
	if _, err := transaction.Exec(ctx, items, doomed); err != nil {
		return result, fmt.Errorf("conversations: delete message items: %w", err)
	}

	// reply_to_id points at another group. Detaching references from groups that
	// are NOT themselves doomed is what lets these rows go without failing the
	// FK; the reply between the two doomed groups needs no detaching, because
	// both disappear in the same statement.
	detach := fmt.Sprintf(`UPDATE %s.chat_message_group SET reply_to_id = NULL
		WHERE reply_to_id = ANY($1) AND NOT (id = ANY($1))`, s)
	if _, err := transaction.Exec(ctx, detach, doomed); err != nil {
		return result, fmt.Errorf("conversations: detach message replies: %w", err)
	}

	ct, err := transaction.Exec(ctx, fmt.Sprintf(`DELETE FROM %s.chat_message_group WHERE id = ANY($1)`, s), doomed)
	if err != nil {
		return result, fmt.Errorf("conversations: delete message: %w", err)
	}
	if ct.RowsAffected() == 0 {
		return result, apierr.NotFound("message not found")
	}
	if err := transaction.Commit(ctx); err != nil {
		return result, fmt.Errorf("conversations: delete message commit: %w", err)
	}
	result.Deleted = deleted
	return result, nil
}

// ListMessages serves the transcript window the caller asked for.
//
// DEFECT #603: the window used to be computed from `page`/`page_size`, a pair
// no caller sends — see conversations.MessagesQuery for the client and legacy
// evidence — so `offset` never advanced and `sort_order` never applied. The
// parameters now arrive resolved, as limit/offset/sort, which is the shape
// the legacy runtime applied them in: `.order_by(sorting(sorting_by),
// sorting(id)) .limit(limit).offset(offset)` (messages.py:98-100).
func (r *ConversationsRepo) ListMessages(ctx context.Context, projectID, conversationID string, query conversations.MessagesQuery) (conversations.MessagesListResponse, error) {
	s := schema(projectID)

	id, err := r.resolveConversationID(ctx, projectID, conversationID)
	if err != nil {
		return conversations.MessagesListResponse{}, err
	}

	// Every failure below propagates. Returning an empty, SUCCESSFUL response
	// instead — what this method used to do — is what turned the #599 type
	// error into apparent data loss: a broken query and an empty conversation
	// became indistinguishable, so nobody saw a failure to investigate.
	// The free-text filter, and why it is an EXISTS rather than the legacy
	// JOIN.
	//
	// The legacy runtime wrote `query.join(TextMessageItem,
	// ...).filter(content.ilike(...))` (messages.py:86-91). A group with two
	// matching text items therefore appeared TWICE in its result and was
	// counted twice by the `total` on the next line — the join multiplies the
	// group by its matching items. EXISTS asks the same question ("does this
	// group contain matching text?") and answers it once per group, so a group
	// is one row and `total` is a count of groups, which is what the envelope's
	// `total` claims to be everywhere else.
	//
	// The term is escaped. `%` and `_` are ILIKE metacharacters, so an
	// unescaped search for `50%` or `a_b` silently matches far more than the
	// user typed; the legacy runtime interpolated the raw term and had exactly
	// that behaviour. Nothing sends `query` today — the web client never sets
	// it — so there is no client relying on the wildcard reading, and a literal
	// search is what a search box means. `\` is escaped first, or it would
	// escape the escapes added after it.
	filter, filterArgs := "", []any{}
	if query.Query != "" {
		pattern := escapeLike(query.Query)
		filter = fmt.Sprintf(` AND EXISTS (
			SELECT 1 FROM %s.chat_message_items mi
			JOIN %s.chat_messages_text mt ON mt.id = mi.id
			WHERE mi.message_group_id = mg.id
			  AND mi.item_type = 'text_message'
			  AND mt.content ILIKE $%%d ESCAPE '\')`, s, s)
		filterArgs = append(filterArgs, "%"+pattern+"%")
	}

	// `total` counts the FILTERED set, as the legacy one did — it is computed
	// after the filter is applied (messages.py:93). A total that ignored the
	// filter would make total_pages describe a different result set than items.
	var total int
	countFilter := ""
	countArgs := []any{id}
	if filter != "" {
		countFilter = fmt.Sprintf(filter, 2)
		countArgs = append(countArgs, filterArgs...)
	}
	countQ := fmt.Sprintf(`SELECT COUNT(*) FROM %s.chat_message_group mg WHERE mg.conversation_id = $1%s`, s, countFilter)
	if err := r.pool.QueryRow(ctx, countQ, countArgs...).Scan(&total); err != nil {
		return conversations.MessagesListResponse{}, fmt.Errorf("conversations: count messages: %w", err)
	}

	// The handler resolves these, but this method is reachable from anything
	// holding the repository, and a limit of 0 would answer an empty transcript
	// for a conversation that has one — the exact failure shape #599 was.
	limit := query.Limit
	if limit < 1 {
		limit = 10
	}
	if limit > 100 {
		limit = 100
	}
	offset := query.Offset
	if offset < 0 {
		offset = 0
	}

	// sort_by names a COLUMN, so it cannot be bound as a parameter — it is
	// concatenated into the statement below. Only a value this map produces is
	// ever interpolated, so an attacker-supplied sort_by reaches Postgres as
	// `created_at` and nothing else. The legacy runtime resolved it with
	// `getattr(ConversationMessageGroup, sort_by)` (messages.py:75), which
	// accepted any attribute of the model and raised AttributeError -> 500 on
	// anything else; in Python that was merely rude, in this form it would be
	// an injection. The three entries are the columns of chat_message_group
	// (migrations/tenant/0123_agent_chat_message_tables.sql:93-105) that a
	// transcript can meaningfully be ordered by.
	sortColumn := "created_at"
	switch query.SortBy {
	case "created_at", "updated_at", "id":
		sortColumn = query.SortBy
	}

	direction := "DESC"
	if query.SortOrder == "asc" {
		direction = "ASC"
	}

	// The `id` tiebreaker is the legacy runtime's, and it is load-bearing
	// rather than decorative: created_at defaults to now(), which in Postgres
	// is transaction-scoped, so every group written by one transaction — the
	// user-input/assistant-reply pair among them — shares a timestamp to the
	// microsecond. Without it the two halves of a turn can come back in either
	// order, and worse, a row can appear on two consecutive offset pages while
	// another appears on neither. Ordering BY id when id is already the sort
	// key would just repeat the clause.
	orderBy := fmt.Sprintf("mg.%s %s, mg.id %s", sortColumn, direction, direction)
	if sortColumn == "id" {
		orderBy = fmt.Sprintf("mg.id %s", direction)
	}

	// $1..$3 are taken by the conversation id, the limit and the offset, so the
	// filter's placeholder is $4 here and $2 in the count above. Same clause,
	// different position — hence the %d the builder left in it.
	pageFilter := ""
	if filter != "" {
		pageFilter = fmt.Sprintf(filter, 4)
	}

	q := messageSelectSQL(s, false) + fmt.Sprintf(`
		WHERE mg.conversation_id = $1%s
		ORDER BY %s
		LIMIT $2 OFFSET $3`, pageFilter, orderBy)

	rows, err := r.pool.Query(ctx, q, append([]any{id, limit, offset}, filterArgs...)...)
	if err != nil {
		return conversations.MessagesListResponse{}, fmt.Errorf("conversations: list messages: %w", err)
	}
	items, _, err := r.scanMessageRows(ctx, s, rows, false)
	if err != nil {
		return conversations.MessagesListResponse{}, err
	}

	totalPages := total / limit
	if total%limit > 0 {
		totalPages++
	}

	// The envelope keeps its {items,total,page,page_size,total_pages} shape:
	// apps/elitea-web/e2e/streaming/chat.streaming.spec.ts:212 reads
	// `body.items`, so switching to the legacy {rows,total} would trade this
	// defect for a red e2e. A limit/offset caller never named a page, so both
	// fields are DERIVED from the window actually served — page_size is the
	// limit, and page is the 1-based index of the page containing the first row
	// returned. For a page/page_size caller that round-trips exactly. For an
	// offset that is not a multiple of the limit it is the nearest true
	// statement available, and it is reported rather than omitted because a
	// zero there would read as "page 0 of N", which is false for every request.
	page := offset/limit + 1

	return conversations.MessagesListResponse{
		Items:      items,
		Total:      total,
		Page:       page,
		PageSize:   limit,
		TotalPages: totalPages,
	}, nil
}

// attachmentItemsByGroup projects the `attachment_message` items of the given
// message groups, in the SAME shape ListMessageGroups embeds them in — item id,
// discriminator, order index and the `attachmentItemDetails` payload — so a
// client that already renders the details route's items needs no second reader
// for this one. Two shapes for one item is how a renderer ends up branching on
// which endpoint it was handed.
//
// INNER JOIN, not LEFT. An item whose discriminator says `attachment_message`
// but which has no chat_messages_attachment row is not an attachment with empty
// fields, it is a broken row; joining it in with nil name/bucket would hang an
// unaddressable `filepath: "//"` off a message and point the client's download
// at artifact storage for a file that does not exist. It is dropped instead,
// which is the same "the row is required as well as the item_type" rule
// ListMessageGroups states for its own LEFT-joined equivalent.
//
// A query failure PROPAGATES. `chat_messages_attachment` is a tenant table
// (migrations/tenant/0127) and a schema where it is missing answers 42P01 here;
// reporting that as "this conversation's messages carry no files" is the #599
// failure shape — an empty successful answer that a caller cannot tell from the
// truth — and it is exactly how the attachment gap stayed invisible on the read
// side for as long as it did.
func (r *ConversationsRepo) attachmentItemsByGroup(ctx context.Context, s string, groupIDs []objectids.MessageID) (map[objectids.MessageID][]map[string]any, error) {
	q := fmt.Sprintf(`
		SELECT mi.message_group_id, mi.id, mi.item_type, mi.order_index,
			ma.name, ma.bucket, ma.attachment_type, ma.content
		FROM %s.chat_message_items mi
		JOIN %s.chat_messages_attachment ma ON ma.id = mi.id
		WHERE mi.message_group_id = ANY($1) AND mi.item_type = 'attachment_message'
		ORDER BY mi.message_group_id, mi.order_index, mi.seq`, s, s)

	rows, err := r.pool.Query(ctx, q, groupIDs)
	if err != nil {
		return nil, fmt.Errorf("conversations: list message attachments: %w", err)
	}
	defer rows.Close()

	byGroup := map[objectids.MessageID][]map[string]any{}
	for rows.Next() {
		var groupID objectids.MessageID
		var itemID objectids.ObjectID
		var orderIndex int
		var itemType, name, bucket, attachmentType string
		var content []byte
		if err := rows.Scan(&groupID, &itemID, &itemType, &orderIndex, &name, &bucket, &attachmentType, &content); err != nil {
			return nil, fmt.Errorf("conversations: scan message attachment: %w", err)
		}
		byGroup[groupID] = append(byGroup[groupID], map[string]any{
			"id":           itemID,
			"item_type":    itemType,
			"order_index":  orderIndex,
			"item_details": attachmentItemDetails(itemID, itemType, name, bucket, attachmentType, content),
		})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("conversations: list message attachments: %w", err)
	}
	return byGroup, nil
}

// canvasItemsByGroup projects the `canvas_message` items of the given message
// groups in the SAME shape ListMessageGroups serves them — the discriminator,
// the order index and the `canvasItemDetails` payload, which carries both the
// flat keys and `latest_version`.
//
// INNER JOIN on chat_messages_canvas, for the reason the attachment projection
// above states: an item whose discriminator says `canvas_message` but which has
// no canvas row is not a canvas with empty fields, it is a mislabelled row, and
// serving it as a map of nils would make the client render an editor over
// nothing.
//
// The version join is LEFT and LATERAL: a canvas with no version yet still gets
// its details, carrying an empty document. The client reads
// `item_details.latest_version.canvas_content`, and an ABSENT `latest_version`
// there is a crash rather than an empty editor.
//
// A query failure PROPAGATES. Reporting "this transcript has no canvases"
// because a tenant migration has not run is exactly how the read-side gap this
// function closes stayed invisible on the other route for as long as it did.
func (r *ConversationsRepo) canvasItemsByGroup(ctx context.Context, s string, groupIDs []objectids.MessageID) (map[objectids.MessageID][]map[string]any, error) {
	q := fmt.Sprintf(`
		SELECT mi.message_group_id, mi.id, COALESCE(mi.id::text, ''), mi.order_index,
			cv.name, cv.canvas_type, ver.id, ver.canvas_content, ver.code_language, ver.created_at
		FROM %s.chat_message_items mi
		JOIN %s.chat_messages_canvas cv ON cv.id = mi.id
		LEFT JOIN LATERAL (
			SELECT id, canvas_content, code_language, created_at
			FROM %s.chat_canvas_versions v
			WHERE v.canvas_item_id = mi.id
			ORDER BY v.created_at DESC, v.seq DESC
			LIMIT 1
		) ver ON true
		WHERE mi.message_group_id = ANY($1) AND mi.item_type = 'canvas_message'
		ORDER BY mi.message_group_id, mi.order_index, mi.seq`, s, s, s)

	rows, err := r.pool.Query(ctx, q, groupIDs)
	if err != nil {
		return nil, fmt.Errorf("conversations: list message canvases: %w", err)
	}
	defer rows.Close()

	byGroup := map[objectids.MessageID][]map[string]any{}
	for rows.Next() {
		var groupID objectids.MessageID
		var itemID objectids.ObjectID
		var orderIndex int
		var itemUUID, name, canvasType string
		var versionID *objectids.ObjectID
		var content, language *string
		var createdAt *time.Time
		if err := rows.Scan(&groupID, &itemID, &itemUUID, &orderIndex, &name, &canvasType,
			&versionID, &content, &language, &createdAt); err != nil {
			return nil, fmt.Errorf("conversations: scan message canvas: %w", err)
		}
		byGroup[groupID] = append(byGroup[groupID], map[string]any{
			"id":          itemID,
			"item_type":   "canvas_message",
			"order_index": orderIndex,
			"item_details": canvasItemDetails(canvasItemDetailsInput{
				itemID:    itemID,
				itemUUID:  itemUUID,
				name:      name,
				canvasT:   canvasType,
				versionID: versionID,
				content:   content,
				language:  language,
				createdAt: createdAt,
			}),
		})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("conversations: list message canvases: %w", err)
	}
	return byGroup, nil
}

func (r *ConversationsRepo) ListMessageGroups(ctx context.Context, projectID, conversationID string, limit int, sortOrder string) ([]map[string]any, error) {
	s := schema(projectID)
	id, err := r.resolveConversationID(ctx, projectID, conversationID)
	if err != nil {
		return nil, err
	}

	order := "DESC"
	if sortOrder == "asc" {
		order = "ASC"
	}

	q := fmt.Sprintf(`
		SELECT mg.id, COALESCE(mg.id::text, ''), mg.author_participant_id,
			mg.sent_to_id, mg.reply_to_id, mg.meta, mg.is_streaming,
			mg.created_at, mg.updated_at, mg.task_id,
			COALESCE(author.entity_name = 'user', FALSE),
			mg.author_kind, mg.addressed_to, mg.visibility, mg.cause
		FROM %[1]s.chat_message_group mg
		LEFT JOIN %[1]s.chat_participants author ON author.id = mg.author_participant_id
		WHERE mg.conversation_id = $1
		ORDER BY mg.created_at %[2]s, mg.seq %[2]s
		LIMIT $2`, s, order)

	rows, err := r.pool.Query(ctx, q, id, limit)
	if err != nil {
		return []map[string]any{}, nil
	}
	defer rows.Close()

	var groups []map[string]any
	var groupIDs []objectids.MessageID
	for rows.Next() {
		var id objectids.MessageID
		var uuid string
		var authorParticipantID objectids.ParticipantID
		var sentToID *objectids.ParticipantID
		var replyToID *objectids.MessageID
		var meta []byte
		var isStreaming bool
		var createdAt time.Time
		var updatedAt *time.Time
		var taskID *string
		var byUser bool
		var addressing messageAddressing

		if err := rows.Scan(&id, &uuid, &authorParticipantID, &sentToID, &replyToID, &meta, &isStreaming, &createdAt, &updatedAt, &taskID, &byUser,
			&addressing.authorKind, &addressing.addressedTo, &addressing.visibility, &addressing.cause); err != nil {
			continue
		}

		var metaObj map[string]any
		if meta != nil {
			_ = json.Unmarshal(meta, &metaObj) // best-effort: DB column is trusted JSON
		}
		if metaObj == nil {
			metaObj = map[string]any{}
		}

		group := map[string]any{
			"id":                    id,
			"uuid":                  uuid,
			"author_participant_id": authorParticipantID,
			"meta":                  metaObj,
			"is_streaming":          isStreaming,
			"created_at":            createdAt.Format("2006-01-02 15:04:05.999999"),
			"message_items":         []map[string]any{},
			// From the author's participant row, as the message list's role
			// is: a member's question copied by a fork is authored by a
			// participant the fork does not map, and a reader that infers
			// the role from the participant list would show it as an answer.
			"role": "assistant",
		}
		if byUser {
			group["role"] = "user"
		}
		if sentToID != nil {
			group["sent_to_id"] = *sentToID
		}
		if replyToID != nil {
			group["reply_to_id"] = *replyToID
		}
		if updatedAt != nil {
			group["updated_at"] = updatedAt.Format("2006-01-02 15:04:05.999999")
		}
		if taskID != nil {
			group["task_id"] = *taskID
		}
		addressing.apply(group)

		groups = append(groups, group)
		groupIDs = append(groupIDs, id)
	}

	if len(groupIDs) == 0 {
		return []map[string]any{}, nil
	}

	// issue 1923: each answer's sub-agent lanes are rows of their own
	// (chat_message_subagent_lanes), folded onto meta.subagents_v1 here so
	// this route reads the same shape ListMessages and GetMessageByUUID do.
	lanesByGroup, err := subAgentLanesByGroup(ctx, r.pool, s, groupIDs)
	if err != nil {
		return nil, err
	}
	for i, group := range groups {
		if metaObj, ok := group["meta"].(map[string]any); ok {
			applySubAgentLanes(&metaObj, lanesByGroup[groupIDs[i]])
			groups[i]["meta"] = metaObj
		}
	}

	// Fetch message_items with their payload for all groups.
	//
	// #606: the attachment join is what makes an uploaded file appear inline in
	// the transcript at all. Before it, an attachment row existed (0127) but
	// this query only ever joined chat_messages_text, so an `attachment_message`
	// item came back with no `item_details` whatsoever — the web client's
	// `extractMessageItemText` rendered it as the literal `[undefined]`
	// (apps/elitea-web/src/widgets/chat-box/ui/hooks/useChatBoxHandlers.helpers.ts:265)
	// and `MessageAttachmentList` had no filepath to download.
	//
	// The text column keeps its COALESCE and the attachment columns do not:
	// `mt.content` is NOT NULL in its own table, so an empty string is
	// unambiguously "no text item here" and scanning it into a plain string is
	// safe. The attachment columns are NOT NULL in THEIR table too, but that
	// says nothing about this LEFT JOIN — every one of them is NULL for a text
	// item — and here the difference between "absent" and "present but empty"
	// is load-bearing: COALESCE'ing `ma.name` to '' would make a text item
	// indistinguishable from an attachment whose name really is empty, and this
	// function must not hang empty attachment keys off a text item. So they are
	// scanned as pointers and nil means "no attachment row", full stop.
	// The canvas join is the same class of gap #606 closed for attachments:
	// a `canvas_message` item came back with NO `item_details` at all, so the
	// text a user moved into a canvas was invisible to every reader of a
	// conversation — the transcript route drops it (it aggregates
	// `text_message` items alone, deliberately) and this route carried
	// nothing in its place. The canvas was written and then unreadable.
	itemQ := fmt.Sprintf(`
		SELECT mi.id, COALESCE(mi.id::text, ''), mi.message_group_id, mi.item_type, mi.order_index, mi.meta,
			COALESCE(mt.content, ''),
			ma.name, ma.bucket, ma.attachment_type, ma.content,
			cv.name, cv.canvas_type, ver.id, ver.canvas_content, ver.code_language, ver.created_at
		FROM %s.chat_message_items mi
		LEFT JOIN %s.chat_messages_text mt ON mt.id = mi.id
		LEFT JOIN %s.chat_messages_attachment ma ON ma.id = mi.id
		LEFT JOIN %s.chat_messages_canvas cv ON cv.id = mi.id
		LEFT JOIN LATERAL (
			SELECT id, canvas_content, code_language, created_at
			FROM %s.chat_canvas_versions v
			WHERE v.canvas_item_id = mi.id
			ORDER BY v.created_at DESC, v.seq DESC
			LIMIT 1
		) ver ON true
		WHERE mi.message_group_id = ANY($1)
		ORDER BY mi.message_group_id, mi.order_index, mi.seq`, s, s, s, s, s)

	// PROPAGATED, not swallowed. `if err == nil { ... }` returned every group
	// with an empty `message_items` and a 200, which a caller cannot tell from
	// groups that genuinely have no items — the #599 defect class, in the
	// function that now also joins chat_messages_attachment. A database where
	// tenant 0127 has not run answers 42P01 here, and reporting that as "this
	// conversation has no messages" is how the original defect stayed invisible
	// for as long as it did.
	itemRows, err := r.pool.Query(ctx, itemQ, groupIDs)
	if err != nil {
		return nil, fmt.Errorf("conversations: list message items: %w", err)
	}
	{
		defer itemRows.Close()
		// Index groups by id for fast lookup
		groupIndex := map[objectids.MessageID]int{}
		for i, id := range groupIDs {
			groupIndex[id] = i
		}

		for itemRows.Next() {
			var itemID objectids.ObjectID
			var groupID objectids.MessageID
			var itemUUID string
			var itemType string
			var orderIndex int
			var itemMeta []byte
			var textContent string
			var attachmentName, attachmentBucket, attachmentType *string
			var attachmentContent []byte
			var canvasName, canvasType, canvasContent, canvasLanguage *string
			var canvasVersionID *objectids.ObjectID
			var canvasCreatedAt *time.Time

			// A scan failure used to `continue`, silently dropping one message
			// from the transcript.
			if err := itemRows.Scan(&itemID, &itemUUID, &groupID, &itemType, &orderIndex, &itemMeta, &textContent,
				&attachmentName, &attachmentBucket, &attachmentType, &attachmentContent,
				&canvasName, &canvasType, &canvasVersionID, &canvasContent, &canvasLanguage, &canvasCreatedAt); err != nil {
				return nil, fmt.Errorf("conversations: scan message item: %w", err)
			}

			item := map[string]any{
				"id":          itemID,
				"item_type":   itemType,
				"order_index": orderIndex,
			}

			if itemType == "text_message" {
				item["item_details"] = map[string]any{"content": textContent}
			}

			// The discriminator is `attachment_message`, not `attachment`
			// (elitea_core/models/message_items/attachment.py:15-17
			// `polymorphic_identity`); 0127 records the same. The row is
			// required as well as the item_type, so an item mislabelled in the
			// database yields no item_details rather than a map of nils.
			if itemType == "attachment_message" && attachmentName != nil && attachmentBucket != nil && attachmentType != nil {
				item["item_details"] = attachmentItemDetails(itemID, itemType, *attachmentName, *attachmentBucket, *attachmentType, attachmentContent)
			}

			// The item's own uuid rides INSIDE `item_details`, never beside
			// `item_type`: `TestListMessagesCarriesTheGroupsAttachmentItem`
			// pins that this projection and the transcript route's serve one
			// shape, and a key only one of them carries is exactly the drift
			// that test exists to catch.
			//
			// The canvas row is required as well as the item_type, for the
			// reason the attachment branch states: an item mislabelled in the
			// database yields no details rather than a map of nils. A canvas
			// with no version yet still gets its details, carrying an empty
			// document — the client reads
			// `item_details.latest_version.canvas_content` and an absent
			// `latest_version` there is a crash, not an empty editor.
			if itemType == "canvas_message" && canvasName != nil && canvasType != nil {
				item["item_details"] = canvasItemDetails(canvasItemDetailsInput{
					itemID:    itemID,
					itemUUID:  itemUUID,
					name:      *canvasName,
					canvasT:   *canvasType,
					versionID: canvasVersionID,
					content:   canvasContent,
					language:  canvasLanguage,
					createdAt: canvasCreatedAt,
				})
			}

			if idx, ok := groupIndex[groupID]; ok {
				items := groups[idx]["message_items"].([]map[string]any)
				groups[idx]["message_items"] = append(items, item)
			}
		}
		// A mid-iteration failure ends the loop without ever reporting itself,
		// which is the same "short transcript, HTTP 200" outcome by another
		// route.
		if err := itemRows.Err(); err != nil {
			return nil, fmt.Errorf("conversations: list message items: %w", err)
		}
	}

	// Also set "content" on each group from its text items (for backward compat).
	//
	// #606: this stays keyed on `text_message` deliberately. An attachment now
	// carries an `item_details` too, so widening the filter — or dropping it
	// and joining every item's details — would splice an attachment's payload
	// into the message's rendered text. It cannot happen by accident either:
	// an attachment's `item_details["content"]` is a decoded JSON value, never
	// a string, so the assertion below would reject it. The item_type filter is
	// the intent; the assertion is the second line of defence.
	for i, g := range groups {
		items := g["message_items"].([]map[string]any)
		var content string
		for _, item := range items {
			if item["item_type"] == "text_message" {
				if details, ok := item["item_details"].(map[string]any); ok {
					if c, ok := details["content"].(string); ok {
						if content != "" {
							content += "\n"
						}
						content += c
					}
				}
			}
		}
		groups[i]["content"] = content
	}

	return groups, nil
}

// attachmentItemDetails shapes one `attachment_message` item's payload for the
// transcript (#606).
//
// KEYS. The legacy API returns exactly {filepath, attachment_type, content,
// id, item_type} — `filepath` being the computed property "/" + bucket + "/" +
// name (elitea_core/models/pd/attachment.py:32-43,
// models/message_items/attachment.py:29-32) — and never exposes `bucket` or
// `name` separately. This function emits those five AND `name` and `bucket`,
// a deliberate divergence, because the web client reads both directly:
//
//   - `name`   — useChatBoxHandlers.helpers.ts:265 renders an attachment in the
//     transcript as `[${details?.name}]`, PlaybackChatBox.tsx:283-287 keys the
//     playback toolbar on it, and entities/attachment's `getAttachmentName`
//     prefers it over the filepath basename. Omitting it renders `[undefined]`.
//   - `bucket` — chat-input/ui/imageAttachment.helpers.ts:78 chooses the
//     download path with `details?.bucket !== '__undefined__'`; without the key
//     that sentinel check can never fire and a sentinel-bucket attachment is
//     routed to artifact storage, which has nothing to serve.
//
// `id` is the message ITEM's id (shared with the attachment row by the 1:1
// primary key), which is what PlaybackChatBox.tsx:286 keys on.
//
// CONTENT IS DECODED, AND NEVER NULL. The column is `json` holding a LIST of
// content chunks in the legacy runtime, which the client walks looking for an
// `image_url` entry (entities/attachment/model/selectors.ts:36-44). Handing it
// back as a string would make that walk see one opaque scalar and every inline
// image would stop rendering, so it is unmarshalled to `any` and re-encoded as
// JSON.
//
// An absent or unparseable content emits `[]`, not null and not an omission.
// That is not cosmetic: the client's `findContentByType` tests
// `content === undefined` and then `Array.isArray(content)`, and falls through
// to `content.type` — so a JSON `null` on the wire is neither undefined nor an
// array and throws a TypeError reading `type` of null, taking the whole
// message list down. `[]` and omission are both safe; `[]` is chosen so the
// key's type is invariant across every attachment, which is one less shape for
// a client to branch on.
func attachmentItemDetails(itemID objectids.ObjectID, itemType, name, bucket, attachmentType string, content []byte) map[string]any {
	var decoded any = []any{}
	if len(content) > 0 {
		var parsed any
		if err := json.Unmarshal(content, &parsed); err == nil && parsed != nil {
			decoded = parsed
		}
	}
	return map[string]any{
		"id":              itemID,
		"item_type":       itemType,
		"name":            name,
		"bucket":          bucket,
		"filepath":        "/" + bucket + "/" + name,
		"attachment_type": attachmentType,
		"content":         decoded,
	}
}

// bodyGUID reads the id of an object from a decoded JSON body: only the text of
// a GUID names one.
func bodyGUID[T ~[16]byte](v any) (T, bool) {
	text, _ := v.(string)
	return objectids.Param[T](text)
}

func intFromAny(v any) int {
	switch val := v.(type) {
	// Offsets into a message.
	case float64:
		// A number too large for int64 converts to one that is out of range here too.
		return intFromAny(int64(val))
	case int:
		return val
	case int64:
		if val < math.MinInt32 || val > math.MaxInt32 {
			return 0
		}
		return int(val)
	case json.Number:
		n, err := strconv.Atoi(val.String())
		if err != nil {
			return 0
		}
		return n
	}
	return 0
}

func nilIfEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// addConversationParticipant writes a participant and mapping in the caller's transaction.
func addConversationParticipant(ctx context.Context, transaction pgx.Tx, s string, id objectids.ConversationID, body map[string]any) (objectids.ParticipantID, error) {
	entityName, _ := body["entity_name"].(string)
	entityMetaMap, _ := body["entity_meta"].(map[string]any)
	entitySettingsMap, _ := body["entity_settings"].(map[string]any)
	// FU-244: a conversation runs an agent or pipeline participant as a root,
	// so its saved composition must hold (no cycle, at most 3 agent levels).
	if err := checkParticipantComposition(ctx, transaction, s, entityName, entityMetaMap, entitySettingsMap); err != nil {
		return objectids.ParticipantID{}, err
	}
	entityMeta, _ := json.Marshal(body["entity_meta"])
	entitySettings, _ := json.Marshal(body["entity_settings"])
	if string(entitySettings) == "null" {
		entitySettings = []byte("{}")
	}
	var participantID objectids.ParticipantID
	err := transaction.QueryRow(ctx,
		fmt.Sprintf(participantIdentityQuery, s), entityName, entityMeta).Scan(&participantID)
	if errors.Is(err, pgx.ErrNoRows) {
		insert := fmt.Sprintf(`INSERT INTO %s.chat_participants (id, entity_name, entity_meta, meta)
			VALUES (gen_random_uuid(), $1, $2::jsonb, $3::json) RETURNING id`, s)
		displayMeta := participantDisplayMeta(entityName, entityMetaMap)
		if filled, ok := toolkitNameForParticipant(ctx, transaction, s, entityName, entityMetaMap); ok {
			displayMeta = participantDisplayMeta(entityName, filled)
		}
		if err = transaction.QueryRow(ctx, insert,
			entityName, entityMeta, displayMeta,
		).Scan(&participantID); err != nil {
			return objectids.ParticipantID{}, fmt.Errorf("conversations: create participant: %w", err)
		}
	} else if err != nil {
		return objectids.ParticipantID{}, fmt.Errorf("conversations: add participant lookup: %w", err)
	} else if entityName == "toolkit" {
		// A toolkit chatted with before the name was sent has a nameless row
		// that the identity lookup reuses: give it the name now (issue 3363).
		if err := backfillToolkitParticipantName(ctx, transaction, s, participantID, entityMetaMap); err != nil {
			return objectids.ParticipantID{}, err
		}
	}

	// ON CONFLICT names the COLUMNS, not the constraint.
	//
	// DEFECT: the clause used to read
	// `ON CONFLICT ON CONSTRAINT _participant_conversation_uc`. Only the legacy
	// bootstrap schema (internal/infra/db/migrations/001_initial.sql:511) gives
	// the unique key that name. The ledgered tenant history that every real
	// deployment runs — migrations/tenant/0123_agent_chat_message_tables.sql:87
	// — declares an anonymous `UNIQUE (participant_id, conversation_id)`, whose
	// generated name is different. On such a database the statement failed with
	// SQLSTATE 42704 (undefined_object), so adding a participant answered 500.
	// Column inference matches the unique key under either name.
	//
	// Re-adding a participant that is already in the conversation keeps its
	// row and settings, except "share history from" (issue 1669): a re-add
	// with context_history since_joined ("now") sets it and moves the join
	// time to now, so the agent's next view starts here; full ("the start")
	// clears the narrowing and keeps the join time. DO NOTHING here used to
	// drop "now" without a word.
	mapping := fmt.Sprintf(`INSERT INTO %[1]s.chat_participant_mapping AS mapping
		(conversation_id, participant_id, entity_settings, created_at)
		VALUES ($1, $2, $3::jsonb, now() AT TIME ZONE 'UTC')
		ON CONFLICT (participant_id, conversation_id) DO UPDATE SET
			entity_settings = COALESCE(mapping.entity_settings, '{}'::jsonb)
				|| jsonb_build_object('context_history', EXCLUDED.entity_settings->>'context_history'),
			created_at = CASE WHEN EXCLUDED.entity_settings->>'context_history' = 'since_joined'
				THEN EXCLUDED.created_at ELSE mapping.created_at END,
			updated_at = now() AT TIME ZONE 'UTC'
		WHERE EXCLUDED.entity_settings->>'context_history' IN ('since_joined', 'full')`, s)
	if _, err := transaction.Exec(ctx, mapping, id, participantID, entitySettings); err != nil {
		return objectids.ParticipantID{}, fmt.Errorf("conversations: add participant mapping: %w", err)
	}

	// Stamp `meta.single_participant` for the entity types run-history
	// filters on (issue #868's own DoD: the agent/toolkit/pipeline editor's
	// History tab reads this conversation back through
	// `?entity_name=...&entity_meta_id=...`, and `Handler.List` (see its own
	// comment) has ALWAYS matched only against this meta field — DeepWiki's
	// `resolveConversation` is the one caller that ever wrote it. A
	// conversation created the ordinary way (this method) never did, so the
	// filter matched nothing and every run-history tab read back empty
	// (agents.run-history.spec.ts / toolkits.run-history.spec.ts, #882 CI).
	//
	// `llm`/`dummy`/`user` participants are not "run history" subjects and
	// are left out, matching participantDisplayMeta's own default-vs-special
	// split above. Last write wins for a conversation carrying more than one
	// trackable participant — no journey exercises that shape today.
	if entityName == "application" || entityName == "toolkit" || entityName == "pipeline" {
		singleParticipant, err := json.Marshal(map[string]any{
			"entity_name":     entityName,
			"entity_meta":     body["entity_meta"],
			"entity_settings": body["entity_settings"],
		})
		if err != nil {
			return objectids.ParticipantID{}, fmt.Errorf("conversations: encode single_participant: %w", err)
		}
		metaUpdate := fmt.Sprintf(`UPDATE %s.chat_conversations
			SET meta = COALESCE(meta, '{}'::jsonb) || jsonb_build_object('single_participant', $1::jsonb)
			WHERE id = $2`, s)
		if _, err := transaction.Exec(ctx, metaUpdate, singleParticipant, id); err != nil {
			return objectids.ParticipantID{}, fmt.Errorf("conversations: stamp single_participant: %w", err)
		}
	}

	return participantID, nil
}

// messageAddressing scans a message group's tenant/0162 columns for the
// map-shaped reads, which serve them as conversations.MessageAddressing does.
type messageAddressing struct {
	authorKind  *string
	addressedTo []objectids.ParticipantID
	visibility  string
	cause       *string
}

func (a messageAddressing) apply(group map[string]any) {
	conversations.MessageAddressing{
		AuthorKind: a.authorKind, AddressedTo: participantIDs(a.addressedTo), Visibility: a.visibility, Cause: a.cause,
	}.Fields(group)
}
