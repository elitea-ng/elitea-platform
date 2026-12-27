package adminassistant

// CI-only: skipped without ELITEA_TEST_DATABASE_URL.

import (
	"context"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/assistantgrant"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/tenantschema"
)

func seed(t *testing.T) (*dbtest.Database, objectids.ProjectID, objectids.UserID) {
	t.Helper()
	database := dbtest.New(t)
	project := database.CreateProject(t, objectids.ProjectIDFromTestNumber(4401), "assistant")
	var person objectids.UserID
	require.NoError(t, database.Pool.QueryRow(t.Context(),
		`INSERT INTO public.auth_core__user (email, name) VALUES ($1, 'assistant') RETURNING id`,
		"assistant-"+uuid.NewString()+"@autotest.local").Scan(&person))
	return database, project, person
}

// Replicas that start a turn together make one agent, and the model of the
// assistant reaches the version at the next turn.
func TestTheAgentIsMadeOnceFromManyReplicas(t *testing.T) {
	database, project, person := seed(t)
	var group sync.WaitGroup
	for range 8 {
		group.Add(1)
		go func() {
			defer group.Done()
			_, err := EnsureAgent(context.Background(), database.Pool, project, person, "")
			require.NoError(t, err)
		}()
	}
	group.Wait()
	schema := tenantschema.QuoteOrInvalid(project.String())
	var applications, versions int
	require.NoError(t, database.Pool.QueryRow(t.Context(),
		`SELECT count(*) FROM `+schema+`.applications WHERE meta @> '{"console_assistant": true}'::jsonb`).Scan(&applications))
	require.NoError(t, database.Pool.QueryRow(t.Context(),
		`SELECT count(*) FROM `+schema+`.application_versions v JOIN `+schema+`.applications a ON a.id = v.application_id
		  WHERE a.meta @> '{"console_assistant": true}'::jsonb`).Scan(&versions))
	require.Equal(t, 1, applications)
	require.Equal(t, 1, versions)

	_, err := EnsureAgent(t.Context(), database.Pool, project, person, "a-model")
	require.NoError(t, err)
	var model, instructions string
	require.NoError(t, database.Pool.QueryRow(t.Context(),
		`SELECT llm_settings->>'model_name', instructions FROM `+schema+`.application_versions v
		  JOIN `+schema+`.applications a ON a.id = v.application_id WHERE a.meta @> '{"console_assistant": true}'::jsonb`).Scan(&model, &instructions))
	require.Equal(t, "a-model", model)
	require.Equal(t, agentInstructions, instructions, "the prompt is the fixed one")
}

// Turns of one panel that start together share ONE conversation.
func TestTurnsOfOnePanelShareOneConversation(t *testing.T) {
	database, project, person := seed(t)
	var session int64
	require.NoError(t, database.Pool.QueryRow(t.Context(), `
INSERT INTO elitea_auth.browser_sessions (id, user_id, provider, expires_at, idle_timeout_seconds)
VALUES ($1, $2, 'oidc', now() + interval '1 day', 0) RETURNING ref`, uuid.NewString()+uuid.NewString(), person).Scan(&session))
	panel, err := assistantgrant.OpenPanel(t.Context(), database.Pool, person, session)
	require.NoError(t, err)
	h := New(Config{Pool: database.Pool})

	found := make(chan string, 6)
	var group sync.WaitGroup
	for range 6 {
		group.Add(1)
		go func() {
			defer group.Done()
			id, err := h.conversation(context.Background(), project, panel.ID, person)
			require.NoError(t, err)
			found <- id
		}()
	}
	group.Wait()
	close(found)
	first := ""
	for id := range found {
		if first == "" {
			first = id
		}
		require.Equal(t, first, id)
	}
	// A closed panel gives no conversation.
	require.NoError(t, assistantgrant.ClosePanel(t.Context(), database.Pool, panel.ID, person, assistantgrant.PanelClose))
	_, err = h.conversation(t.Context(), project, panel.ID, person)
	require.ErrorIs(t, err, assistantgrant.ErrPanelClosed)
}
