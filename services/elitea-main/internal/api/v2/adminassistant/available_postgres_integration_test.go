package adminassistant

// CI-only: skipped without ELITEA_TEST_DATABASE_URL.

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

type noStanding struct{}

func (noStanding) ResolvePermissions(context.Context, auth.User, string, string) (auth.PermissionResolution, error) {
	return auth.PermissionResolution{}, auth.ErrPermissionDenied
}

// admitted says whether a turn of the open panel is admitted for user: the
// opening and the turn ask the same Availability, and the turn does not ask the
// age of the sign-in, so it is the thing the capability document must agree with.
func (w *hiddenWorld) admitted(handler *Handler, user auth.User) bool {
	router := chi.NewRouter()
	handler.Register(router)
	request := httptest.NewRequest(http.MethodPost, PanelPath+"/"+w.panel.ID+"/turns", bytes.NewBufferString(`{"message":"hello"}`)).WithContext(
		auth.ContextWithAuthenticatedUser(context.Background(), user, auth.AuthenticationSourceSession))
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	switch response.Code {
	case http.StatusAccepted:
		return true
	case http.StatusForbidden, http.StatusServiceUnavailable, http.StatusUnauthorized:
		return false
	}
	require.Failf(w.t, "an answer that is neither admitted nor refused by the admission", "%d %s", response.Code, response.Body.String())
	return false
}

// The capability document says assistant_available by the function the opening
// of a panel and a turn use, so for every row the document and the admission
// agree (issue 3831, ADR-0064 section 4).
func TestTheCapabilityDocumentAgreesWithTheAdmissionForEveryRow(t *testing.T) {
	rows := []struct {
		name   string
		change func(w *hiddenWorld, cfg *Config, user *auth.User)
		want   bool
	}{
		{"an administrator in a browser session", func(*hiddenWorld, *Config, *auth.User) {}, true},
		{"a form session", func(_ *hiddenWorld, _ *Config, u *auth.User) { u.CredentialKind = auth.CredentialKindForm }, true},
		{"no administration permission", func(_ *hiddenWorld, c *Config, _ *auth.User) { c.Resolver = noStanding{} }, false},
		{"the master switch off", func(w *hiddenWorld, _ *Config, _ *auth.User) { w.state.Enabled = false }, false},
		{"the assistant switch off", func(w *hiddenWorld, _ *Config, _ *auth.User) { w.state.AssistantEnabled = false }, false},
		{"forced off", func(w *hiddenWorld, _ *Config, _ *auth.User) { w.state.ForcedOff = true }, false},
		{"a sealed session", func(_ *hiddenWorld, _ *Config, u *auth.User) { u.CredentialKind = auth.CredentialKindSealed }, false},
		{"a token", func(_ *hiddenWorld, _ *Config, u *auth.User) {
			u.CredentialKind = auth.CredentialKindToken
			u.BrowserSessionRef = 0
		}, false},
		{"a run credential", func(_ *hiddenWorld, _ *Config, u *auth.User) {
			u.CredentialKind = auth.CredentialKindRun
			u.BrowserSessionRef = 0
		}, false},
		{"the hidden project not ready", func(w *hiddenWorld, _ *Config, _ *auth.User) {
			_, err := w.db.Pool.Exec(t.Context(), `UPDATE elitea_auth.admin_assistant_project SET ready_at = NULL`)
			require.NoError(t, err)
		}, false},
		{"no model resolves", func(w *hiddenWorld, _ *Config, _ *auth.User) { w.models.items, w.models.def = nil, "" }, false},
		{"a model that no longer exists", func(w *hiddenWorld, _ *Config, _ *auth.User) { w.state.AssistantModel = "gone" }, false},
		{"agent execution not wired", func(_ *hiddenWorld, c *Config, _ *auth.User) { c.Start = nil }, false},
		{"no chat store", func(_ *hiddenWorld, c *Config, _ *auth.User) { c.Chat = nil }, false},
		{"no catalogue", func(_ *hiddenWorld, c *Config, _ *auth.User) { c.Models = nil }, false},
		{"a running elevation", func(w *hiddenWorld, _ *Config, _ *auth.User) {
			var approver string
			require.NoError(t, w.db.Pool.QueryRow(t.Context(),
				`INSERT INTO public.auth_core__user (email, name) VALUES ($1, 'approver') RETURNING id::text`,
				"approver-"+uuid.NewString()+"@autotest.local").Scan(&approver))
			now := time.Now().UTC()
			_, err := w.db.Pool.Exec(t.Context(), `
INSERT INTO elitea_auth.admin_elevations
    (user_id, browser_session_ref, level, path, reason_code, reason, requester_user_id, approver_user_id,
     requested_at, decision, decided_at, started_at, expires_at)
VALUES ($1, $2, 'admin', 'approved', 'incident', 'agreement row', $1, $3::uuid, $4, 'approved', $4, $4, $5)`,
				w.person, w.session, approver, now.Add(-time.Minute), now.Add(time.Hour))
			require.NoError(t, err)
		}, false},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			w := newHiddenWorld(t)
			cfg := Config{
				Pool: w.db.Pool, Resolver: standing{}, Start: w.start, Chat: w.chat, Cancel: w.cancel,
				Models: w.models, PublicProject: publicProject,
				Settings: func(context.Context) agenticadmin.State { return w.state },
			}
			user := w.user(w.person, w.session)
			row.change(w, &cfg, &user)
			handler := New(cfg)
			available := handler.Available(t.Context(), user)
			require.Equal(t, row.want, available, "the document")
			require.Equal(t, available, w.admitted(handler, user), "the admission of a turn")
		})
	}
}
