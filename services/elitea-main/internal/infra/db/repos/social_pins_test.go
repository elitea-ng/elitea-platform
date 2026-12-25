package repos

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

func TestSocialPinsValidateIdentityBeforeStorage(t *testing.T) {
	project := objectids.ProjectIDFromTestNumber(1).String()
	entity := objectids.FromTestNumber[objectids.ObjectID](2).String()
	for _, test := range []struct {
		name    string
		user    auth.User
		project string
		entity  string
		id      string
		status  int
	}{
		{"missing actor", auth.User{}, project, "conversation", entity, http.StatusForbidden},
		{"invalid actor", auth.User{ID: "not-an-id"}, project, "conversation", entity, http.StatusForbidden},
		{"actor overflow", auth.User{ID: "00000000-0000-0000-0000-002147483648"}, project, "conversation", entity, http.StatusForbidden},
		{"unowned token", auth.User{ID: "00000000-0000-0000-0000-000000000007", TokenID: "00000000-0000-0000-0000-000000000001"}, project, "conversation", entity, http.StatusForbidden},
		// A project that is not a GUID answers as a project nobody is a member of.
		{"number as project", auth.User{ID: "00000000-0000-0000-0000-000000000007"}, "1", "conversation", entity, http.StatusForbidden},
		{"zero project", auth.User{ID: "00000000-0000-0000-0000-000000000007"}, "0", "conversation", entity, http.StatusForbidden},
		{"nil GUID project", auth.User{ID: "00000000-0000-0000-0000-000000000007"}, "00000000-0000-0000-0000-000000000000", "conversation", entity, http.StatusForbidden},
		{"upper case project", auth.User{ID: "00000000-0000-0000-0000-000000000007"}, strings.ToUpper("0192f5e2-7c3a-7b1e-8a9d-2b4c6d8e1501"), "conversation", entity, http.StatusForbidden},
		{"unknown entity type", auth.User{ID: "00000000-0000-0000-0000-000000000007"}, project, "unknown", entity, http.StatusBadRequest},
		// An entity that is not a GUID passes validation like a GUID nobody has and meets the storage.
		{"number as entity", auth.User{ID: "00000000-0000-0000-0000-000000000007"}, project, "conversation", "1", http.StatusServiceUnavailable},
		{"valid unavailable storage", auth.User{ID: "00000000-0000-0000-0000-000000000007"}, project, "conversation", entity, http.StatusServiceUnavailable},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx := auth.ContextWithUser(context.Background(), test.user)
			repository := NewCurrentSocialPinsRepository(nil)
			for _, operation := range []func(context.Context, string, string, string) error{repository.Pin, repository.Unpin} {
				err := operation(ctx, test.project, test.entity, test.id)
				var apiError *apierr.APIError
				if !errors.As(err, &apiError) || apiError.Status != test.status {
					t.Fatalf("error=%v, want HTTP %d before storage", err, test.status)
				}
			}
		})
	}
	for _, operation := range []func(context.Context, string, string, string) error{
		NewCurrentSocialPinsRepository(nil).Pin, NewCurrentSocialPinsRepository(nil).Unpin,
	} {
		var apiError *apierr.APIError
		if err := operation(context.Background(), project, "conversation", entity); !errors.As(err, &apiError) || apiError.Status != http.StatusUnauthorized {
			t.Fatalf("unauthenticated error=%v, want HTTP 401", err)
		}
	}
}

func TestSocialPinUsesTokenOwnerAndCurrentEntityTypes(t *testing.T) {
	ctx := auth.ContextWithUser(context.Background(), auth.User{ID: "00000000-0000-0000-0000-000000000007", UserID: "00000000-0000-0000-0000-000000000008", TokenID: "00000000-0000-0000-0000-000000000001"})
	wantProject := objectids.ProjectIDFromTestNumber(1)
	wantEntity := objectids.FromTestNumber[objectids.ObjectID](2)
	for _, entity := range []string{"prompt", "collection", "datasource", "application", "toolkit", "configuration", "conversation", "skill", "agent", "pipeline", "mcp"} {
		project, id, actor, err := validateSocialPin(ctx, wantProject.String(), entity, wantEntity.String())
		if err != nil || project != wantProject || id != wantEntity || actor != objectids.UserIDFromTestNumber(8) {
			t.Fatalf("entity %s: project=%s id=%s actor=%s error=%v", entity, project, id, actor, err)
		}
	}
	// A text that is not a GUID reads as the zero id, which no row carries.
	if _, id, _, err := validateSocialPin(ctx, wantProject.String(), "skill", "2"); err != nil || !id.IsZero() {
		t.Fatalf("number as entity: id=%s error=%v", id, err)
	}
}
