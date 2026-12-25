package pipelinetriggers

import (
	"context"
	"errors"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

type recordedResolver struct {
	permissions []string
	err         error
	mode        string
	user        auth.User
	project     string
}

func (r *recordedResolver) ResolvePermissions(_ context.Context, principal auth.User, mode, projectID string) (auth.PermissionResolution, error) {
	r.mode, r.user, r.project = mode, principal, projectID
	return auth.PermissionResolution{UserID: objectids.UserIDFromTestNumber(7), Permissions: r.permissions}, r.err
}

func TestHoldsRunPermissionIsTheOneRunIdentityCheck(t *testing.T) {
	ctx := context.Background()

	held := &recordedResolver{permissions: []string{"other", RunPermission}}
	if ok, err := HoldsRunPermission(ctx, held, objectids.ProjectIDFromTestNumber(12), objectids.UserIDFromTestNumber(7)); err != nil || !ok {
		t.Fatalf("a held run permission = %v, %v", ok, err)
	}
	if held.mode != RunPermissionMode || held.project != objectids.ProjectIDFromTestNumber(12).String() || held.user.ID != "00000000-0000-0000-0000-000000000007" || held.user.UserID != "00000000-0000-0000-0000-000000000007" {
		t.Fatalf("resolved as %+v", held)
	}

	missing := &recordedResolver{permissions: []string{"other"}}
	if ok, err := HoldsRunPermission(ctx, missing, objectids.ProjectIDFromTestNumber(12), objectids.UserIDFromTestNumber(7)); err != nil || ok {
		t.Fatalf("a missing run permission = %v, %v", ok, err)
	}

	boom := errors.New("rbac down")
	if ok, err := HoldsRunPermission(ctx, &recordedResolver{err: boom}, objectids.ProjectIDFromTestNumber(12), objectids.UserIDFromTestNumber(7)); !errors.Is(err, boom) || ok {
		t.Fatalf("a resolver error = %v, %v", ok, err)
	}

	if ok, err := HoldsRunPermission(ctx, nil, objectids.ProjectIDFromTestNumber(12), objectids.UserIDFromTestNumber(7)); !errors.Is(err, ErrNoRunPermissionResolver) || ok {
		t.Fatalf("a nil resolver = %v, %v", ok, err)
	}

	// The trigger path keeps failing closed on both a refusal and an error.
	for _, resolver := range []auth.PermissionResolver{missing, &recordedResolver{err: boom}, nil} {
		h := &Handler{permissions: resolver}
		if err := h.authorizeRunIdentity(ctx, objectids.ProjectIDFromTestNumber(12), objectids.UserIDFromTestNumber(7)); !errors.Is(err, ErrRunForbidden) {
			t.Fatalf("authorizeRunIdentity(%T) = %v", resolver, err)
		}
	}
	if err := (&Handler{permissions: held}).authorizeRunIdentity(ctx, objectids.ProjectIDFromTestNumber(12), objectids.UserIDFromTestNumber(7)); err != nil {
		t.Fatalf("authorizeRunIdentity with the permission = %v", err)
	}
}
