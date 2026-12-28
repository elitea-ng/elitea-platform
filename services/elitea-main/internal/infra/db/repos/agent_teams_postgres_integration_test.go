package repos

// Saved teams against a real PostgreSQL (ADR-0050 decision 8, issue 1620):
// the CRUD of shared/0233, the per-project unique name, a conversation's
// roster and lead read back as a team, the missing-member probe, and a
// conversation created from a team writing its floor with the lead's new
// participant id. Requires ELITEA_TEST_DATABASE_URL; every test skips
// without it.

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/conversations"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/agentteams"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/turntaking"
)

var teamActor = objectids.UserIDFromTestNumber(7)

func newAgentTeamsPool(t *testing.T) (*pgxpool.Pool, context.Context) {
	t.Helper()
	pool := newMigratedPostgresIntegrationPool(t)
	seedCurrentAgentContinuationSchema(t, pool)
	ctx, cancel := context.WithTimeout(auth.ContextWithUser(context.Background(), auth.User{ID: "00000000-0000-0000-0000-000000000007", UserID: "00000000-0000-0000-0000-000000000007"}), 30*time.Second)
	t.Cleanup(cancel)
	for _, statement := range []string{
		// The shared seed writes fixed ids; move the sequences past them.
		`SELECT setval(pg_get_serial_sequence('p_00000000000000000000000000000001.chat_participants', 'seq'), (SELECT max(seq) FROM p_00000000000000000000000000000001.chat_participants))`,
		`SELECT setval(pg_get_serial_sequence('p_00000000000000000000000000000001.chat_participant_mapping', 'id'), (SELECT max(id) FROM p_00000000000000000000000000000001.chat_participant_mapping))`,
		`INSERT INTO p_00000000000000000000000000000001.applications (id, name, description, owner_id, created_at, updated_at) VALUES ('00000000-0000-0000-0000-000000000131', 'Mira', 'release notes', '00000000-0000-0000-0000-000000000001', now() AT TIME ZONE 'UTC', now() AT TIME ZONE 'UTC'), ('00000000-0000-0000-0000-000000000132', 'CI Doctor', 'fixes CI', '00000000-0000-0000-0000-000000000001', now() AT TIME ZONE 'UTC', now() AT TIME ZONE 'UTC')`,
		`INSERT INTO p_00000000000000000000000000000001.application_versions (id, application_id, name, status, author_id, llm_settings, instructions,
		 conversation_starters, welcome_message, agent_type, meta, pipeline_settings, created_at) VALUES
		 ('00000000-0000-0000-0000-000000000141', '00000000-0000-0000-0000-000000000131', 'base', 'draft', '00000000-0000-0000-0000-000000000007', '{}'::jsonb, '', '[]'::json, '', 'agent',
		  '{}'::jsonb, '{}'::jsonb, now() AT TIME ZONE 'UTC'),
		 ('00000000-0000-0000-0000-000000000142', '00000000-0000-0000-0000-000000000132', 'base', 'draft', '00000000-0000-0000-0000-000000000007', '{}'::jsonb, '', '[]'::json, '', 'agent',
		  '{}'::jsonb, '{}'::jsonb, now() AT TIME ZONE 'UTC')`,
	} {
		if _, err := pool.Exec(ctx, statement); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	grantPinMembership(t, pool, 1, teamActor)
	return pool, ctx
}

func teamOfTwo(name string) agentteams.Team {
	return agentteams.Team{Name: name, Policy: turntaking.PolicyLead, Lead: 2, Members: []agentteams.Member{
		{ApplicationID: objectids.ApplicationIDFromTestNumber(131), ProjectID: objectids.ProjectIDFromTestNumber(1), VersionID: objectids.ApplicationVersionIDFromTestNumber(141), Name: "Mira"},
		{ApplicationID: objectids.ApplicationIDFromTestNumber(132), ProjectID: objectids.ProjectIDFromTestNumber(1), VersionID: objectids.ApplicationVersionIDFromTestNumber(142), Name: "CI Doctor"},
	}}
}

func TestAgentTeamsCrudAndUniqueName(t *testing.T) {
	pool, ctx := newAgentTeamsPool(t)
	store := NewAgentTeams(pool)

	created, err := store.CreateTeam(ctx, objectids.ProjectIDFromTestNumber(1), teamActor, teamOfTwo("Release crew"))
	if err != nil || created.ID.IsZero() || created.CreatedBy != teamActor {
		t.Fatalf("created=%+v err=%v", created, err)
	}
	if _, err := store.CreateTeam(ctx, objectids.ProjectIDFromTestNumber(1), teamActor, teamOfTwo("release CREW")); !errors.Is(err, agentteams.ErrNameTaken) {
		t.Fatalf("duplicate name err = %v", err)
	}
	got, err := store.GetTeam(ctx, objectids.ProjectIDFromTestNumber(1), objectids.AgentTeamID(created.ID))
	if err != nil || got.Lead != 2 || got.Policy != turntaking.PolicyLead || len(got.Members) != 2 || got.Members[1].Name != "CI Doctor" {
		t.Fatalf("got=%+v err=%v", got, err)
	}
	// Another project does not see it.
	if _, err := store.GetTeam(ctx, objectids.ProjectIDFromTestNumber(2), objectids.AgentTeamID(created.ID)); !errors.Is(err, agentteams.ErrNotFound) {
		t.Fatalf("other project err = %v", err)
	}

	rows, total, err := store.ListTeams(ctx, objectids.ProjectIDFromTestNumber(1), "100%_crew", 50, 0, nil)
	if err != nil || total != 0 || len(rows) != 0 {
		t.Fatalf("a LIKE metacharacter matched: rows=%d total=%d err=%v", len(rows), total, err)
	}
	rows, total, err = store.ListTeams(ctx, objectids.ProjectIDFromTestNumber(1), "lease", 50, 0, nil)
	if err != nil || total != 1 || len(rows) != 1 || len(rows[0].Members) != 2 {
		t.Fatalf("rows=%+v total=%d err=%v", rows, total, err)
	}

	update := agentteams.Team{Name: "Solo", Policy: turntaking.PolicyAddressed,
		Members: []agentteams.Member{{ApplicationID: objectids.ApplicationIDFromTestNumber(132), ProjectID: objectids.ProjectIDFromTestNumber(1), VersionID: objectids.ApplicationVersionIDFromTestNumber(142)}}}
	updated, err := store.UpdateTeam(ctx, objectids.ProjectIDFromTestNumber(1), objectids.AgentTeamID(created.ID), update)
	if err != nil || updated.Name != "Solo" {
		t.Fatalf("updated=%+v err=%v", updated, err)
	}
	got, err = store.GetTeam(ctx, objectids.ProjectIDFromTestNumber(1), objectids.AgentTeamID(created.ID))
	if err != nil || got.Lead != 0 || len(got.Members) != 1 || got.Members[0].ApplicationID != objectids.ApplicationIDFromTestNumber(132) {
		t.Fatalf("after update=%+v err=%v", got, err)
	}
	if _, err := store.UpdateTeam(ctx, objectids.ProjectIDFromTestNumber(2), objectids.AgentTeamID(created.ID), update); !errors.Is(err, agentteams.ErrNotFound) {
		t.Fatalf("update in another project err = %v", err)
	}
	if err := store.DeleteTeam(ctx, objectids.ProjectIDFromTestNumber(1), objectids.AgentTeamID(created.ID)); err != nil {
		t.Fatal(err)
	}
	if err := store.DeleteTeam(ctx, objectids.ProjectIDFromTestNumber(1), objectids.AgentTeamID(created.ID)); !errors.Is(err, agentteams.ErrNotFound) {
		t.Fatalf("second delete err = %v", err)
	}
	var members int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM elitea_chat.agent_team_members`).Scan(&members); err != nil || members != 0 {
		t.Fatalf("members left after delete = %d err=%v", members, err)
	}
}

func TestAgentTeamsMissingMembers(t *testing.T) {
	pool, ctx := newAgentTeamsPool(t)
	store := NewAgentTeams(pool)
	team := teamOfTwo("x").Members
	if missing, err := store.MissingMembers(ctx, objectids.ProjectIDFromTestNumber(1), team); err != nil || missing != 0 {
		t.Fatalf("missing=%d err=%v", missing, err)
	}
	team[1].VersionID = objectids.ApplicationVersionIDFromTestNumber(99)
	if missing, err := store.MissingMembers(ctx, objectids.ProjectIDFromTestNumber(1), team); err != nil || missing != 2 {
		t.Fatalf("missing=%d err=%v, want 2", missing, err)
	}
	// A member of another project is left to the participant path.
	other := []agentteams.Member{{ApplicationID: objectids.ApplicationIDFromTestNumber(5), ProjectID: objectids.ProjectIDFromTestNumber(2), VersionID: objectids.ApplicationVersionIDFromTestNumber(6)}}
	if missing, err := store.MissingMembers(ctx, objectids.ProjectIDFromTestNumber(1), other); err != nil || missing != 0 {
		t.Fatalf("missing=%d err=%v", missing, err)
	}
}

func TestAConversationFromATeamRoundTrips(t *testing.T) {
	pool, ctx := newAgentTeamsPool(t)
	store := NewAgentTeams(pool)
	team := teamOfTwo("Release crew")
	participants := make([]conversations.Participant, 0, len(team.Members))
	for _, member := range team.Members {
		participants = append(participants, conversations.Participant{
			EntityName:     "application",
			EntityMeta:     map[string]any{"id": member.ApplicationID, "project_id": member.ProjectID, "name": member.Name},
			EntitySettings: map[string]any{"version_id": member.VersionID},
		})
	}
	created, err := NewConversationsRepo(pool).Create(ctx, "00000000-0000-0000-0000-000000000001", conversations.Conversation{
		Name: "Release crew", Participants: participants, LeadParticipant: team.Lead,
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	floor, err := turntaking.Parse(created.Meta["floor"])
	if err != nil || floor.Policy != turntaking.PolicyLead || floor.Lead.IsZero() {
		t.Fatalf("floor=%+v err=%v meta=%v", floor, err, created.Meta)
	}
	var leadApplication string
	if err := pool.QueryRow(ctx, `SELECT entity_meta ->> 'id' FROM p_00000000000000000000000000000001.chat_participants WHERE id = $1`,
		floor.Lead).Scan(&leadApplication); err != nil || leadApplication != objectids.ApplicationIDFromTestNumber(132).String() {
		t.Fatalf("the lead is participant of application %q err=%v, want %s", leadApplication, err, objectids.ApplicationIDFromTestNumber(132))
	}

	// Saving that conversation as a team gives the same roster and lead back.
	conversationID, err := objectids.ParseConversationID(created.ID)
	if err != nil {
		t.Fatalf("the new conversation id %q: %v", created.ID, err)
	}
	members, lead, err := store.ConversationRoster(ctx, objectids.ProjectIDFromTestNumber(1), conversationID)
	if err != nil || lead != 2 || len(members) != 2 || members[0].ApplicationID != objectids.ApplicationIDFromTestNumber(131) || members[1].VersionID != objectids.ApplicationVersionIDFromTestNumber(142) {
		t.Fatalf("members=%+v lead=%d err=%v", members, lead, err)
	}
	if _, _, err := store.ConversationRoster(ctx, objectids.ProjectIDFromTestNumber(1), objectids.ConversationIDFromTestNumber(999999)); !errors.Is(err, agentteams.ErrNotFound) {
		t.Fatalf("unknown conversation err = %v", err)
	}

	// A lead whose participant row has no stored version cannot be a member;
	// dropping it would save the team with an addressed floor, so the roster
	// refuses instead.
	if _, err := pool.Exec(ctx, `UPDATE p_00000000000000000000000000000001.chat_participant_mapping SET entity_settings = entity_settings - 'version_id'
		WHERE participant_id = $1`, floor.Lead); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.ConversationRoster(ctx, objectids.ProjectIDFromTestNumber(1), conversationID); !errors.Is(err, agentteams.ErrInvalid) {
		t.Fatalf("unpinned lead err = %v, want ErrInvalid", err)
	}
}

// A keyset cursor pages by (lower(name), id), so a team deleted between pages
// does not make the next page skip one (issue 1955).
func TestAgentTeamsKeysetPaging(t *testing.T) {
	pool, ctx := newAgentTeamsPool(t)
	store := NewAgentTeams(pool)
	for _, name := range []string{"Alpha", "bravo", "Charlie", "delta"} {
		if _, err := store.CreateTeam(ctx, objectids.ProjectIDFromTestNumber(1), teamActor, teamOfTwo(name)); err != nil {
			t.Fatal(err)
		}
	}
	first, total, err := store.ListTeams(ctx, objectids.ProjectIDFromTestNumber(1), "", 2, 0, nil)
	if err != nil || total != 4 || len(first) != 2 || first[1].Name != "bravo" {
		t.Fatalf("first=%+v total=%d err=%v", first, total, err)
	}
	// The team the first page ended on is deleted before the second is read:
	// an offset of 2 would now skip "Charlie"; the cursor does not.
	if err := store.DeleteTeam(ctx, objectids.ProjectIDFromTestNumber(1), objectids.AgentTeamID(first[0].ID)); err != nil {
		t.Fatal(err)
	}
	second, _, err := store.ListTeams(ctx, objectids.ProjectIDFromTestNumber(1), "", 2, 0, &agentteams.ListCursor{Name: first[1].Name, ID: first[1].ID})
	if err != nil || len(second) != 2 || second[0].Name != "Charlie" || second[1].Name != "delta" {
		t.Fatalf("second=%+v err=%v", second, err)
	}
}
