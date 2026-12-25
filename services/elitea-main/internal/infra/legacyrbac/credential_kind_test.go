package legacyrbac

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

// activeUserRow answers requireUser with the user id, and nothing else.
type activeUserRow struct{ id objectids.UserID }

func (r activeUserRow) Scan(dest ...any) error {
	if len(dest) != 1 {
		return errors.New("unexpected scan")
	}
	target, ok := dest[0].(*objectids.UserID)
	if !ok {
		return errors.New("unexpected scan target")
	}
	*target = r.id
	return nil
}

// userOnlyStore knows one active user and fails every permission query, so a
// resolution that reaches the role tables fails the test.
type userOnlyStore struct{ queries int }

func (s *userOnlyStore) Query(context.Context, string, ...any) (pgx.Rows, error) {
	s.queries++
	return nil, errors.New("the administration set was read for a credential that holds none")
}

func (s *userOnlyStore) QueryRow(context.Context, string, ...any) pgx.Row {
	return activeUserRow{id: objectids.UserIDFromTestNumber(1)}
}

// The zero credential kind (a principal no authenticating site built) and the
// kinds that hold no standing set resolve the empty administration set without
// reading a role (ADR-0059 R1.2a; R1.8 pins the same rule from the handlers).
func TestKindsWithoutAStandingSetResolveNothing(t *testing.T) {
	for _, principal := range []auth.User{
		{ID: objectids.UserIDFromTestNumber(1).String(), UserID: objectids.UserIDFromTestNumber(1).String()},
		{ID: objectids.UserIDFromTestNumber(1).String(), UserID: objectids.UserIDFromTestNumber(1).String(), AuthType: "session"},
		// A browser kind that names a token row was not built by a browser
		// plane.
		{ID: objectids.UserIDFromTestNumber(1).String(), UserID: objectids.UserIDFromTestNumber(1).String(), CredentialKind: auth.CredentialKindSession},
	} {
		if principal.CredentialKind == auth.CredentialKindSession {
			principal.TokenID = objectids.TokenIDFromTestNumber(9).String()
			principal.AuthType = "token"
			// resolveUserID reads the token owner first; the fake answers it.
		}
		store := &userOnlyStore{}
		resolution, err := (&PostgresResolver{store: store}).ResolvePermissions(
			context.Background(), principal, auth.PermissionModeAdministration, "")
		if err != nil {
			t.Fatalf("%+v: %v", principal, err)
		}
		if resolution.UserID != objectids.UserIDFromTestNumber(1) || len(resolution.Permissions) != 0 || resolution.Permissions == nil {
			t.Fatalf("%+v resolves %+v, want user 1 and an empty, non-nil set", principal, resolution)
		}
		if store.queries != 0 {
			t.Fatalf("%+v read the role tables %d times", principal, store.queries)
		}
		if principal.CredentialKind != auth.CredentialKindSealed && resolution.ElevationSessionRef != 0 {
			t.Fatalf("%+v exposes elevation ref %d", principal, resolution.ElevationSessionRef)
		}
	}
}

// A sealed session holds no standing set (ADR-0059 R2.7a): the standing-set
// call and the developer and default modes answer empty without reading a
// role, and the elevated call reads the elevation ledger only (the
// PostgreSQL suite proves what it answers).
func TestSealedSessionHasNoStandingSet(t *testing.T) {
	principal := auth.User{ID: objectids.UserIDFromTestNumber(1).String(), UserID: objectids.UserIDFromTestNumber(1).String(), CredentialKind: auth.CredentialKindSealed, BrowserSessionRef: 4}
	store := &userOnlyStore{}
	resolver := &PostgresResolver{store: store}
	standing, err := resolver.ResolveStandingAdministration(context.Background(), principal)
	if err != nil {
		t.Fatal(err)
	}
	if len(standing.Permissions) != 0 || standing.Permissions == nil || len(standing.Roles) != 0 {
		t.Fatalf("the standing set of a sealed session is %+v, want empty", standing)
	}
	for _, mode := range []string{auth.PermissionModeDeveloper, auth.PermissionModeDefault} {
		resolution, err := resolver.ResolvePermissions(context.Background(), principal, mode, "5")
		if err != nil {
			t.Fatalf("%s: %v", mode, err)
		}
		if len(resolution.Permissions) != 0 {
			t.Fatalf("%s: a sealed session resolves %v", mode, resolution.Permissions)
		}
		members, err := resolver.ResolveMembershipPermissions(context.Background(), principal, mode)
		if err != nil {
			t.Fatalf("%s membership: %v", mode, err)
		}
		if len(members.Permissions) != 0 {
			t.Fatalf("%s membership: a sealed session resolves %v", mode, members.Permissions)
		}
	}
	if store.queries != 0 {
		t.Fatalf("a sealed session read the role tables %d times", store.queries)
	}
	// The elevated call asks the ledger once, and nothing else.
	if _, err := resolver.ResolvePermissions(context.Background(), principal, auth.PermissionModeAdministration, ""); err == nil {
		t.Fatal("the elevated call of a sealed session did not read the elevation ledger")
	}
	if store.queries != 1 {
		t.Fatalf("the elevated call read %d times, want the ledger once", store.queries)
	}
}

func TestAdministrationSetFollowsTheCredentialsTable(t *testing.T) {
	// No registry row is a token scope before R1.3a; this table stands one in.
	AllowTokenScopesForTest(t, adminaccess.AdminAuthUsers, "not.held")
	owner := []string{
		adminaccess.PlatformMaintenanceManage,
		adminaccess.AdminAuthUsers,
		adminaccess.RuntimeAdminPublishedAgents,
		adminaccess.AdminAuthUsers,
	}
	full := []string{adminaccess.AdminAuthUsers, adminaccess.PlatformMaintenanceManage, adminaccess.RuntimeAdminPublishedAgents}
	scoped := TokenAdminAccess{Access: TokenAdminAccessScoped, Scopes: []string{adminaccess.AdminAuthUsers, "not.held"}}
	for _, tc := range []struct {
		kind   auth.CredentialKind
		access TokenAdminAccess
		want   []string
	}{
		{auth.CredentialKindSession, TokenAdminAccess{}, full},
		{auth.CredentialKindForm, TokenAdminAccess{}, full},
		{auth.CredentialKindToken, TokenAdminAccess{Access: TokenAdminAccessNone}, []string{}},
		{auth.CredentialKindToken, TokenAdminAccess{Access: "inherit"}, []string{}},
		{auth.CredentialKindToken, scoped, []string{adminaccess.AdminAuthUsers}},
		{auth.CredentialKindToken, TokenAdminAccess{Access: "unknown"}, []string{}},
		{auth.CredentialKindNative, TokenAdminAccess{}, []string{adminaccess.PlatformMaintenanceManage, adminaccess.RuntimeAdminPublishedAgents}},
		// The token row's access never widens a kind that is not a token.
		{auth.CredentialKindNative, TokenAdminAccess{Access: "inherit"},
			[]string{adminaccess.PlatformMaintenanceManage, adminaccess.RuntimeAdminPublishedAgents}},
		{auth.CredentialKindRun, TokenAdminAccess{Access: "inherit"}, []string{}},
		{auth.CredentialKindSystem, TokenAdminAccess{Access: "inherit"}, []string{}},
		{auth.CredentialKindSealed, TokenAdminAccess{}, []string{}},
		{auth.CredentialKindNone, TokenAdminAccess{Access: "inherit"}, []string{}},
	} {
		got := AdministrationSet(tc.kind, tc.access, owner)
		if got == nil || !slices.Equal(got, tc.want) {
			t.Errorf("AdministrationSet(%q, %+v) = %v, want %v", tc.kind, tc.access, got, tc.want)
		}
	}
}

// A scope resolves only when its registry row admits it as a token scope.
// R1.3a opted the eligible rows in: super_admin, identity trust and the legacy
// names never resolve, whatever admin_scopes says.
func TestAScopeOutsideTheRegistrysTokenScopesNeverResolves(t *testing.T) {
	owner := []string{adminaccess.AdminAuthUsers, adminaccess.AdminAuthUsersSuperAdmin,
		adminaccess.IdentitySSOTrustManage, "runtime.plugins"}
	scoped := TokenAdminAccess{Access: TokenAdminAccessScoped, Scopes: owner}
	if got := AdministrationSet(auth.CredentialKindToken, scoped, owner); !slices.Equal(got, []string{adminaccess.AdminAuthUsers}) {
		t.Fatalf("with today's registry a scoped token resolved %v, want only %s", got, adminaccess.AdminAuthUsers)
	}
	AllowTokenScopesForTest(t)
	if got := AdministrationSet(auth.CredentialKindToken, scoped, owner); len(got) != 0 {
		t.Fatalf("with no admitted scope a scoped token resolved %v, want nothing", got)
	}
	AllowTokenScopesForTest(t, adminaccess.AdminAuthUsers)
	if got := AdministrationSet(auth.CredentialKindToken, scoped, owner); !slices.Equal(got, []string{adminaccess.AdminAuthUsers}) {
		t.Fatalf("a scoped token resolved %v, want only the admitted %s", got, adminaccess.AdminAuthUsers)
	}
}

// The administration set of an admin MCP session is the owner's standing set
// cut to the area scopes granted at consent (ADR-0064 decision 4, V4): a name
// is a member of a scope exactly when a token may hold it, so a seeded-only
// or legacy name is never in the set, whatever the owner holds and whatever
// scopes were granted.
func TestAnMCPSetHoldsOnlyWhatAScopeCanAdmit(t *testing.T) {
	owner := adminaccess.Names()
	set := AdministrationSet(auth.CredentialKindMCP, TokenAdminAccess{Scopes: adminaccess.AgentScopes()}, owner)
	for _, name := range owner {
		row, _ := adminaccess.Lookup(name)
		if got := slices.Contains(set, name); got != row.Token {
			t.Errorf("%s: in the mcp set = %v, but a token may hold it = %v", name, got, row.Token)
		}
		if slices.Contains(set, name) && (row.Grantable == adminaccess.GrantableSeededOnly || adminaccess.IsLegacy(row.Name)) {
			t.Errorf("%s is seeded-only or legacy and is in an mcp set", name)
		}
	}
	if len(set) == 0 {
		t.Fatal("the mcp set is empty with every scope granted")
	}
}

func TestAnMCPSetWithoutScopesIsEmpty(t *testing.T) {
	for _, scopes := range [][]string{nil, {}, {adminaccess.AgentScopePersonalData}, {"admin:unknown:read", "x"}} {
		set := AdministrationSet(auth.CredentialKindMCP, TokenAdminAccess{Scopes: scopes}, adminaccess.Names())
		if len(set) != 0 {
			t.Errorf("scopes %v: the mcp set is %v, want none", scopes, set)
		}
	}
}

func TestAnMCPSetIsCutToTheAreasGranted(t *testing.T) {
	scopes := []string{adminaccess.AgentScopeName(adminaccess.AreaSecurity, adminaccess.ScopeRead)}
	set := AdministrationSet(auth.CredentialKindMCP, TokenAdminAccess{Scopes: scopes}, adminaccess.Names())
	if len(set) == 0 {
		t.Fatal("a read scope of the security area admits nothing")
	}
	for _, name := range set {
		row, _ := adminaccess.Lookup(name)
		if row.Area != adminaccess.AreaSecurity {
			t.Errorf("%s (%s) is in a set cut to the security area", name, row.Area)
		}
	}
	// Only what the owner holds: a scope never adds a permission.
	narrow := AdministrationSet(auth.CredentialKindMCP, TokenAdminAccess{Scopes: scopes}, []string{adminaccess.SecuritySignalsReview})
	if !slices.Equal(narrow, []string{adminaccess.SecuritySignalsReview}) {
		t.Errorf("the set is %v, want the one permission the owner holds", narrow)
	}
}

// An mcp principal names its session row, like a native one, and resolves
// no elevation: its kind is not a browser session.
func TestAnMCPCredentialNeverCarriesAnElevationReference(t *testing.T) {
	credential := auth.User{CredentialKind: auth.CredentialKindMCP, TokenID: objectids.TokenIDFromTestNumber(9).String(), BrowserSessionRef: 4}.Credential()
	if credential.ElevationSessionRef() != 0 {
		t.Error("an mcp credential can hold an elevation")
	}
	if !credentialShapeCoherent(credential) {
		t.Error("an mcp credential that names its session row is incoherent")
	}
	if credentialShapeCoherent(auth.Credential{Kind: auth.CredentialKindMCP}) {
		t.Error("an mcp credential that names no session row is coherent")
	}
}
