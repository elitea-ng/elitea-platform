package repos

// Saved teams (ADR-0050 decision 8, issue 1620): the store over shared/0233's
// elitea_chat.agent_teams and agent_team_members, and the reads that turn a
// conversation's roster into a team.
//
// A team grants nothing. This store never checks whether the caller may use
// a member agent: the conversation create that starts a team does, with the
// participant path's own project-access and composition checks, so the rule
// lives in one place (application_composition.go participantSchema).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/agentteams"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/turntaking"
)

// agentTeamNameKey is the per-project, case-insensitive name index.
const agentTeamNameKey = "agent_teams_project_name_key"

// AgentTeams is the team store.
type AgentTeams struct {
	pool *pgxpool.Pool
}

// NewAgentTeams builds the store. A nil pool answers nil.
func NewAgentTeams(pool *pgxpool.Pool) *AgentTeams {
	if pool == nil {
		return nil
	}
	return &AgentTeams{pool: pool}
}

const agentTeamColumns = `team.id, team.project_id, team.name, team.description, team.floor_policy,
       COALESCE(team.lead_position, 0), team.created_by, team.created_at, team.updated_at`

func scanAgentTeam(row pgx.Row) (agentteams.Stored, error) {
	var team agentteams.Stored
	var policy string
	err := row.Scan(&team.ID, &team.ProjectID, &team.Name, &team.Description, &policy,
		&team.Lead, &team.CreatedBy, &team.CreatedAt, &team.UpdatedAt)
	team.Policy = turntaking.Policy(policy)
	return team, err
}

// ListTeams answers a project's teams by name (a page after `after` when one is given, else at `offset`), with their members, and the
// total before limit and offset. query filters on the name.
func (s *AgentTeams) ListTeams(ctx context.Context, projectID objectids.ProjectID, query string, limit, offset int, after *agentteams.ListCursor) ([]agentteams.Stored, int, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	if offset < 0 {
		offset = 0
	}
	pattern := ""
	if query = strings.TrimSpace(query); query != "" {
		pattern = "%" + escapeLike(query) + "%"
	}
	var total int
	if err := s.pool.QueryRow(ctx, `
SELECT count(*) FROM elitea_chat.agent_teams AS team
WHERE team.project_id = $1 AND ($2 = '' OR team.name ILIKE $2)`, projectID, pattern).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("agent teams: count: %w", err)
	}
	// A keyset cursor replaces the offset: the page starts after the last
	// (lower(name), id) the caller holds, and no OFFSET is scanned past.
	var rows pgx.Rows
	var err error
	if after != nil {
		rows, err = s.pool.Query(ctx, `
SELECT `+agentTeamColumns+`
FROM elitea_chat.agent_teams AS team
WHERE team.project_id = $1 AND ($2 = '' OR team.name ILIKE $2)
  AND (lower(team.name), team.id) > (lower($4::text), $5::uuid)
ORDER BY lower(team.name), team.id
LIMIT $3`, projectID, pattern, limit, after.Name, after.ID)
	} else {
		rows, err = s.pool.Query(ctx, `
SELECT `+agentTeamColumns+`
FROM elitea_chat.agent_teams AS team
WHERE team.project_id = $1 AND ($2 = '' OR team.name ILIKE $2)
ORDER BY lower(team.name), team.id
LIMIT $3 OFFSET $4`, projectID, pattern, limit, offset)
	}
	if err != nil {
		return nil, 0, fmt.Errorf("agent teams: list: %w", err)
	}
	teams, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (agentteams.Stored, error) { return scanAgentTeam(row) })
	if err != nil {
		return nil, 0, fmt.Errorf("agent teams: scan: %w", err)
	}
	if err := s.loadMembers(ctx, teams); err != nil {
		return nil, 0, err
	}
	return teams, total, nil
}

// GetTeam answers one team of the project, or agentteams.ErrNotFound.
func (s *AgentTeams) GetTeam(ctx context.Context, projectID objectids.ProjectID, teamID objectids.AgentTeamID) (agentteams.Stored, error) {
	team, err := scanAgentTeam(s.pool.QueryRow(ctx, `
SELECT `+agentTeamColumns+`
FROM elitea_chat.agent_teams AS team WHERE team.project_id = $1 AND team.id = $2`, projectID, teamID))
	if errors.Is(err, pgx.ErrNoRows) {
		return agentteams.Stored{}, agentteams.ErrNotFound
	}
	if err != nil {
		return agentteams.Stored{}, fmt.Errorf("agent teams: get: %w", err)
	}
	teams := []agentteams.Stored{team}
	if err := s.loadMembers(ctx, teams); err != nil {
		return agentteams.Stored{}, err
	}
	return teams[0], nil
}

func (s *AgentTeams) loadMembers(ctx context.Context, teams []agentteams.Stored) error {
	if len(teams) == 0 {
		return nil
	}
	ids := make([]objectids.AgentTeamID, len(teams))
	index := make(map[objectids.AgentTeamID]int, len(teams))
	for position, team := range teams {
		ids[position] = team.ID
		index[team.ID] = position
	}
	rows, err := s.pool.Query(ctx, `
SELECT team_id, application_id, agent_project_id, version_id, name
FROM elitea_chat.agent_team_members WHERE team_id = ANY($1)
ORDER BY team_id, position`, ids)
	if err != nil {
		return fmt.Errorf("agent teams: members: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var teamID objectids.AgentTeamID
		var member agentteams.Member
		if err := rows.Scan(&teamID, &member.ApplicationID, &member.ProjectID, &member.VersionID, &member.Name); err != nil {
			return fmt.Errorf("agent teams: scan a member: %w", err)
		}
		team := &teams[index[teamID]]
		team.Members = append(team.Members, member)
	}
	return rows.Err()
}

// CreateTeam saves a normalized team in the project.
func (s *AgentTeams) CreateTeam(ctx context.Context, projectID objectids.ProjectID, actorID objectids.UserID, team agentteams.Team) (agentteams.Stored, error) {
	var id objectids.AgentTeamID
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var insertErr error
		id, insertErr = InsertTeam(ctx, tx, projectID, actorID, team)
		return insertErr
	})
	if err != nil {
		return agentteams.Stored{}, err
	}
	return s.GetTeam(ctx, projectID, id)
}

// InsertTeam writes a normalized team inside the caller's transaction and
// answers its id: the team import creates its agents and the team in one
// transaction (issue 3010). A taken name is agentteams.ErrNameTaken.
func InsertTeam(ctx context.Context, tx pgx.Tx, projectID objectids.ProjectID, actorID objectids.UserID, team agentteams.Team) (objectids.AgentTeamID, error) {
	var id objectids.AgentTeamID
	if err := tx.QueryRow(ctx, `
INSERT INTO elitea_chat.agent_teams (project_id, name, description, floor_policy, lead_position, created_by)
VALUES ($1, $2, $3, $4, NULLIF($5, 0), $6) RETURNING id`,
		projectID, team.Name, team.Description, string(team.Policy), team.Lead, actorID).Scan(&id); err != nil {
		return objectids.AgentTeamID{}, teamWriteError("create", err)
	}
	if err := writeTeamMembers(ctx, tx, id, team.Members); err != nil {
		return objectids.AgentTeamID{}, teamWriteError("create", err)
	}
	return id, nil
}

// UpdateTeam replaces a team's fields and roster.
func (s *AgentTeams) UpdateTeam(ctx context.Context, projectID objectids.ProjectID, teamID objectids.AgentTeamID, team agentteams.Team) (agentteams.Stored, error) {
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
UPDATE elitea_chat.agent_teams
SET name = $3, description = $4, floor_policy = $5, lead_position = NULLIF($6, 0), updated_at = clock_timestamp()
WHERE project_id = $1 AND id = $2`,
			projectID, teamID, team.Name, team.Description, string(team.Policy), team.Lead)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return agentteams.ErrNotFound
		}
		if _, err := tx.Exec(ctx, `DELETE FROM elitea_chat.agent_team_members WHERE team_id = $1`, teamID); err != nil {
			return err
		}
		return writeTeamMembers(ctx, tx, teamID, team.Members)
	})
	if err != nil {
		return agentteams.Stored{}, teamWriteError("update", err)
	}
	return s.GetTeam(ctx, projectID, teamID)
}

// DeleteTeam deletes a team of the project.
func (s *AgentTeams) DeleteTeam(ctx context.Context, projectID objectids.ProjectID, teamID objectids.AgentTeamID) error {
	tag, err := s.pool.Exec(ctx, `DELETE FROM elitea_chat.agent_teams WHERE project_id = $1 AND id = $2`, projectID, teamID)
	if err != nil {
		return fmt.Errorf("agent teams: delete: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return agentteams.ErrNotFound
	}
	return nil
}

func writeTeamMembers(ctx context.Context, tx pgx.Tx, teamID objectids.AgentTeamID, members []agentteams.Member) error {
	for index, member := range members {
		if _, err := tx.Exec(ctx, `
INSERT INTO elitea_chat.agent_team_members (team_id, position, application_id, agent_project_id, version_id, name)
VALUES ($1, $2, $3, $4, $5, $6)`, teamID, index+1, member.ApplicationID, member.ProjectID, member.VersionID, member.Name); err != nil {
			return err
		}
	}
	return nil
}

func teamWriteError(verb string, err error) error {
	switch {
	case errors.Is(err, agentteams.ErrNotFound):
		return err
	case isUniqueViolation(err, agentTeamNameKey):
		return agentteams.ErrNameTaken
	}
	return fmt.Errorf("agent teams: %s: %w", verb, err)
}

// ConversationRoster reads a conversation's agents as a team roster, in the
// order they joined, and the lead's position under its floor (0 without a
// lead). Only `application` participants with a stored version are members;
// toolkits, models and people are not part of a team. The caller authorized
// the conversation (AuthorizeChatResource) before this read.
func (s *AgentTeams) ConversationRoster(ctx context.Context, projectID objectids.ProjectID, conversationID objectids.ConversationID) ([]agentteams.Member, int, error) {
	schema, err := tenantSchema(fmt.Sprint(projectID))
	if err != nil {
		return nil, 0, err
	}
	if !conversationID.Valid() {
		return nil, 0, agentteams.ErrNotFound
	}
	const predicate = "c.id = $1"
	var rawFloor []byte
	err = s.pool.QueryRow(ctx, fmt.Sprintf(`SELECT c.meta -> 'floor' FROM %s.chat_conversations c WHERE %s`, schema, predicate),
		conversationID).Scan(&rawFloor)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, 0, agentteams.ErrNotFound
	}
	if err != nil {
		return nil, 0, fmt.Errorf("agent teams: read the conversation: %w", err)
	}
	floor := turntaking.Default
	if len(rawFloor) > 0 {
		var decoded any
		if json.Unmarshal(rawFloor, &decoded) == nil {
			if parsed, parseErr := turntaking.Parse(decoded); parseErr == nil {
				floor = parsed
			}
		}
	}
	rows, err := s.pool.Query(ctx, fmt.Sprintf(`
SELECT participant.id,
       participant.entity_meta ->> 'id',
       COALESCE(participant.entity_meta ->> 'project_id', ''),
       COALESCE(mapping.entity_settings ->> 'version_id', ''),
       COALESCE(NULLIF(btrim(mapping.persona ->> 'display_name'), ''),
                NULLIF(btrim(participant.meta ->> 'name'), ''),
                NULLIF(btrim(participant.entity_meta ->> 'name'), ''), '')
FROM %[1]s.chat_conversations AS c
JOIN %[1]s.chat_participant_mapping AS mapping ON mapping.conversation_id = c.id
JOIN %[1]s.chat_participants AS participant
  ON participant.id = mapping.participant_id AND participant.entity_name = 'application'
WHERE %[2]s
ORDER BY mapping.id`, schema, predicate), conversationID)
	if err != nil {
		return nil, 0, fmt.Errorf("agent teams: read the roster: %w", err)
	}
	defer rows.Close()
	var members []agentteams.Member
	// position maps an agent to its 1-based place in members: two participant
	// rows can name the same agent (one stored without entity_meta.project_id,
	// one with it), and a team holds each agent once.
	type memberKey struct {
		project     objectids.ProjectID
		application objectids.ApplicationID
	}
	position := map[memberKey]int{}
	lead := 0
	leadUnpinned := false
	for rows.Next() {
		var participantID objectids.ParticipantID
		var applicationText, projectText, versionText, name string
		if err := rows.Scan(&participantID, &applicationText, &projectText, &versionText, &name); err != nil {
			return nil, 0, fmt.Errorf("agent teams: scan the roster: %w", err)
		}
		isLead := floor.Policy == turntaking.PolicyLead && participantID == floor.Lead
		applicationID, okApplication := objectids.Param[objectids.ApplicationID](applicationText)
		versionID, okVersion := objectids.Param[objectids.ApplicationVersionID](versionText)
		if !okApplication || !okVersion {
			if isLead {
				leadUnpinned = true
			}
			continue
		}
		memberProject, okProject := objectids.Param[objectids.ProjectID](projectText)
		if !okProject {
			memberProject = projectID
		}
		key := memberKey{memberProject, applicationID}
		at, seen := position[key]
		if !seen {
			members = append(members, agentteams.Member{
				ApplicationID: applicationID, ProjectID: memberProject, VersionID: versionID, Name: name,
			})
			at = len(members)
			position[key] = at
		}
		if isLead {
			lead = at
		}
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("agent teams: read the roster: %w", err)
	}
	// A lead the team cannot hold is refused rather than dropped: saving the
	// team without it would quietly turn a lead floor into an addressed one.
	if leadUnpinned {
		return nil, 0, fmt.Errorf("%w: the conversation's lead agent has no pinned version; pin one before saving the team", agentteams.ErrInvalid)
	}
	return members, lead, nil
}

// MissingMembers answers the position (1-based) of the first member of the
// team's own project whose agent or version no longer exists there, 0 when
// every one does. A member of another project is not read here: the
// participant path authorizes that project before it reads anything in it,
// and refuses without saying whether the agent exists.
func (s *AgentTeams) MissingMembers(ctx context.Context, projectID objectids.ProjectID, members []agentteams.Member) (int, error) {
	schema, err := tenantSchema(fmt.Sprint(projectID))
	if err != nil {
		return 0, err
	}
	var (
		positions    []int64
		versions     []objectids.ApplicationVersionID
		applications []objectids.ApplicationID
	)
	for index, member := range members {
		if member.ProjectID != projectID {
			continue
		}
		positions = append(positions, int64(index+1))
		versions = append(versions, member.VersionID)
		applications = append(applications, member.ApplicationID)
	}
	if len(positions) == 0 {
		return 0, nil
	}
	// One round trip for the whole roster: the lowest position whose agent or
	// version is gone, NULL when every member exists.
	var missing *int64
	if err := s.pool.QueryRow(ctx, fmt.Sprintf(`
SELECT min(wanted.position)
FROM unnest($1::bigint[], $2::uuid[], $3::uuid[]) AS wanted(position, version_id, application_id)
WHERE NOT EXISTS (
	SELECT 1 FROM %[1]s.application_versions AS version
	JOIN %[1]s.applications AS application ON application.id = version.application_id
	WHERE version.id = wanted.version_id AND version.application_id = wanted.application_id
	  AND COALESCE(application.meta->>'system', '') = '')`, schema),
		positions, versions, applications).Scan(&missing); err != nil {
		return 0, fmt.Errorf("agent teams: read the members: %w", err)
	}
	if missing == nil {
		return 0, nil
	}
	return int(*missing), nil
}
