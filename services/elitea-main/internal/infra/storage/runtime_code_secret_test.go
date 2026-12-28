package storage

import (
	"context"
	"errors"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/centrysecrets"
)

type codeSecretAuthorizer struct {
	actor   int64
	project objectids.ProjectID
	err     error
}

func (a *codeSecretAuthorizer) AuthorizeAgentRuntimeContext(context.Context, ContentClaim) (RuntimeContextAuthorization, error) {
	return RuntimeContextAuthorization{ResourceProjectID: a.project, ActorID: objectids.UserIDFromTestNumber(uint64(a.actor)).String()}, a.err
}

type codeSecretPermissions struct {
	deny bool
	err  error
}

func (p codeSecretPermissions) ResolvePermissions(_ context.Context, u auth.User, mode, project string) (auth.PermissionResolution, error) {
	if mode != auth.PermissionModeDefault || project != objectids.ProjectIDFromTestNumber(9).String() {
		return auth.PermissionResolution{}, errors.New("wrong permission scope")
	}
	actor, _ := objectids.ParseUserID(u.UserID)
	permissions := []string{}
	if !p.deny {
		permissions = []string{"configuration.secrets.secret.unsecret"}
	}
	return auth.PermissionResolution{UserID: actor, Permissions: permissions}, p.err
}

// personalProjectOf is the personal project of a test person: the number
// of the person plus 100.
func personalProjectOf(actor objectids.UserID) objectids.ProjectID {
	project := objectids.ProjectID(actor)
	project[14]++
	return project
}

type codeSecretScope struct{ err error }

func (s codeSecretScope) PersonalProjectID(_ context.Context, actor objectids.UserID) (objectids.ProjectID, error) {
	return personalProjectOf(actor), s.err
}

type codeSecretVault struct {
	SecretVault
	value   string
	shared  bool
	missing bool
	bound   bool
	lookups int
}

func (v *codeSecretVault) AllowsExternalAccess(string) bool { return v.shared }
func (v *codeSecretVault) Lookup(string) (centrysecrets.Secret, error) {
	v.lookups++
	if v.missing {
		return centrysecrets.Secret{}, centrysecrets.ErrSecretNotFound
	}
	if v.bound {
		return centrysecrets.Secret{}, &centrysecrets.BoundError{Name: "name"}
	}
	return centrysecrets.Secret{Value: v.value}, nil
}

type codeSecretVaults struct {
	projects map[objectids.ProjectID]*codeSecretVault
	reads    []objectids.ProjectID
	admin    int
	err      error
}

func (v *codeSecretVaults) LoadProjectVault(_ context.Context, project objectids.ProjectID) (SecretVault, error) {
	v.reads = append(v.reads, project)
	if v.err != nil {
		return nil, v.err
	}
	vault := v.projects[project]
	if vault == nil {
		return nil, errors.New("vault unavailable")
	}
	return vault, nil
}
func (v *codeSecretVaults) LoadAdminVault(context.Context) (SecretVault, error) {
	v.admin++
	return nil, errors.New("admin fallback forbidden")
}

type codeSecretPolicy bool

func (p codeSecretPolicy) AllowCodeSecret(context.Context, string) (bool, error) { return bool(p), nil }

func TestCodePersonalSecretSelectsExecutingUsersWithoutSameNameFallback(t *testing.T) {
	a := &codeSecretAuthorizer{actor: 1, project: objectids.ProjectIDFromTestNumber(9)}
	vaults := &codeSecretVaults{projects: map[objectids.ProjectID]*codeSecretVault{objectids.ProjectIDFromTestNumber(101): {value: "user-one", shared: true}, objectids.ProjectIDFromTestNumber(102): {value: "user-two", shared: true}, objectids.ProjectIDFromTestNumber(9): {value: "shared-project", shared: true}}}
	service, err := NewRuntimeCodeSecretService(a, codeSecretPermissions{}, codeSecretScope{}, vaults, codeSecretPolicy(true))
	if err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{"user-one", "user-two"} {
		value, err := service.Read(t.Context(), ContentClaim{}, "personal", "same")
		if err != nil || value != expected {
			t.Fatalf("value=%q err=%v", value, err)
		}
		a.actor++
	}
	if len(vaults.reads) != 2 || vaults.reads[0] != objectids.ProjectIDFromTestNumber(101) || vaults.reads[1] != objectids.ProjectIDFromTestNumber(102) || vaults.admin != 0 {
		t.Fatalf("unexpected scopes %#v", vaults.reads)
	}
}
func TestCodePersonalSecretChecksSharingBeforeExistence(t *testing.T) {
	for _, missing := range []bool{false, true} {
		vault := &codeSecretVault{value: "private", missing: missing}
		vaults := &codeSecretVaults{projects: map[objectids.ProjectID]*codeSecretVault{objectids.ProjectIDFromTestNumber(101): vault}}
		service, _ := NewRuntimeCodeSecretService(&codeSecretAuthorizer{1, objectids.ProjectIDFromTestNumber(9), nil}, codeSecretPermissions{}, codeSecretScope{}, vaults, codeSecretPolicy(true))
		if _, err := service.Read(t.Context(), ContentClaim{}, "personal", "same"); !errors.Is(err, ErrCodeSecretSharingDenied) {
			t.Fatalf("err=%v", err)
		}
		if vault.lookups != 0 {
			t.Fatal("looked up an unshared secret")
		}
	}
}
func TestCodeSecretOnlyAuthorizedVaultMissIsNotFound(t *testing.T) {
	missing := &codeSecretVault{shared: true, missing: true}
	vaults := &codeSecretVaults{projects: map[objectids.ProjectID]*codeSecretVault{objectids.ProjectIDFromTestNumber(101): missing}}
	service, _ := NewRuntimeCodeSecretService(&codeSecretAuthorizer{1, objectids.ProjectIDFromTestNumber(9), nil}, codeSecretPermissions{}, codeSecretScope{}, vaults, codeSecretPolicy(true))
	if _, err := service.Read(t.Context(), ContentClaim{}, "personal", "same"); !errors.Is(err, ErrCodeSecretNotFound) {
		t.Fatalf("err=%v", err)
	}
	vaults.err = errors.New("database unavailable")
	if _, err := service.Read(t.Context(), ContentClaim{}, "personal", "same"); err == nil || errors.Is(err, ErrCodeSecretNotFound) {
		t.Fatalf("dependency became defaultable: %v", err)
	}
}
func TestCodeSecretDenialsAndMalformedNamesDoNotReadVault(t *testing.T) {
	for _, name := range []string{"same\n", "../same", "same-name", ""} {
		vaults := &codeSecretVaults{}
		service, _ := NewRuntimeCodeSecretService(&codeSecretAuthorizer{1, objectids.ProjectIDFromTestNumber(9), nil}, codeSecretPermissions{}, codeSecretScope{}, vaults, codeSecretPolicy(true))
		if _, err := service.Read(t.Context(), ContentClaim{}, "personal", name); err == nil {
			t.Fatal("accepted malformed name")
		}
		if len(vaults.reads) != 0 {
			t.Fatal("read vault before validation")
		}
	}
	for _, denied := range []bool{true, false} {
		vaults := &codeSecretVaults{}
		service, _ := NewRuntimeCodeSecretService(&codeSecretAuthorizer{1, objectids.ProjectIDFromTestNumber(9), nil}, codeSecretPermissions{deny: denied}, codeSecretScope{}, vaults, codeSecretPolicy(denied))
		if _, err := service.Read(t.Context(), ContentClaim{}, "personal", "same"); err == nil {
			t.Fatal("accepted denial")
		}
		if len(vaults.reads) != 0 {
			t.Fatal("read vault before authorization")
		}
	}
}

func TestCodeCommittedSecretAuthorizationRechecksSharingWithoutLookup(t *testing.T) {
	vault := &codeSecretVault{value: "original", shared: true}
	vaults := &codeSecretVaults{projects: map[objectids.ProjectID]*codeSecretVault{objectids.ProjectIDFromTestNumber(101): vault}}
	service, _ := NewRuntimeCodeSecretService(&codeSecretAuthorizer{1, objectids.ProjectIDFromTestNumber(9), nil}, codeSecretPermissions{}, codeSecretScope{}, vaults, codeSecretPolicy(true))
	if _, err := service.Read(t.Context(), ContentClaim{}, "personal", "same"); err != nil {
		t.Fatal(err)
	}
	if err := service.Authorize(t.Context(), ContentClaim{}, "personal", "same"); err != nil {
		t.Fatal(err)
	}
	vault.shared = false
	if err := service.Authorize(t.Context(), ContentClaim{}, "personal", "same"); !errors.Is(err, ErrCodeSecretSharingDenied) {
		t.Fatal("revoked sharing released old value")
	}
	if vault.lookups != 1 || len(vaults.reads) != 3 || vaults.admin != 0 {
		t.Fatal("authorization reread a secret or used a fallback")
	}
}

// Issue 4105: code names no destination for a secret, so a secret with a list
// of allowed hosts is refused there as a policy denial and no value comes out.
// Fails without the change: the value was returned.
func TestCodeSecretWithAListOfAllowedHostsIsDenied(t *testing.T) {
	vault := &codeSecretVault{value: "bound-value", shared: true, bound: true}
	vaults := &codeSecretVaults{projects: map[objectids.ProjectID]*codeSecretVault{objectids.ProjectIDFromTestNumber(101): vault}}
	service, _ := NewRuntimeCodeSecretService(&codeSecretAuthorizer{1, objectids.ProjectIDFromTestNumber(9), nil}, codeSecretPermissions{}, codeSecretScope{}, vaults, codeSecretPolicy(true))
	value, err := service.Read(t.Context(), ContentClaim{}, "personal", "name")
	if !errors.Is(err, ErrCodeSecretPolicyDenied) || value != "" {
		t.Fatalf("value=%q err=%v", value, err)
	}
}

// Issue 4105: with the administrator setting on, code is handed no secret
// that lacks a list of allowed hosts, because it sends the value anywhere.
// Fails without the change: the value was returned.
func TestCodeSecretWithoutAListIsDeniedWhenTheSettingIsOn(t *testing.T) {
	vault := &codeSecretVault{value: "plain-value", shared: true}
	vaults := &codeSecretVaults{projects: map[objectids.ProjectID]*codeSecretVault{objectids.ProjectIDFromTestNumber(101): vault}}
	service, _ := NewRuntimeCodeSecretService(&codeSecretAuthorizer{1, objectids.ProjectIDFromTestNumber(9), nil}, codeSecretPermissions{}, codeSecretScope{}, vaults, codeSecretPolicy(true))
	for name, requirement := range map[string]func(context.Context) (bool, error){
		"on":         func(context.Context) (bool, error) { return true, nil },
		"unreadable": func(context.Context) (bool, error) { return false, errors.New("down") },
	} {
		value, err := service.WithHostsRequirement(requirement).Read(t.Context(), ContentClaim{}, "personal", "name")
		if !errors.Is(err, ErrCodeSecretPolicyDenied) || value != "" {
			t.Fatalf("%s: value=%q err=%v", name, value, err)
		}
	}
	off := service.WithHostsRequirement(func(context.Context) (bool, error) { return false, nil })
	if value, err := off.Read(t.Context(), ContentClaim{}, "personal", "name"); err != nil || value != "plain-value" {
		t.Fatalf("off: value=%q err=%v", value, err)
	}
}
