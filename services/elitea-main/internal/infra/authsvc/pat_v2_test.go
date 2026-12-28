package authsvc

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/db/sqlcgen"
)

// patV2Store is the v2 query over an in-memory row set. Expiry and owner
// suspension are SQL predicates of the real query, so an expired row is
// simply not answered here, as PostgreSQL does not answer it.
type patV2Store struct {
	rows    map[int64]sqlcgen.GetActivePATPrincipalByIDForSecretRow
	lookups int
}

func (s *patV2Store) GetActivePATPrincipalByIDForSecret(
	_ context.Context, id int64,
) (sqlcgen.GetActivePATPrincipalByIDForSecretRow, error) {
	s.lookups++
	row, ok := s.rows[id]
	if !ok {
		return sqlcgen.GetActivePATPrincipalByIDForSecretRow{}, pgx.ErrNoRows
	}
	return row, nil
}

func issueV2(t *testing.T, store *patV2Store, lookupNo int64) string {
	t.Helper()
	secret, err := NewPATv2Secret()
	if err != nil {
		t.Fatal(err)
	}
	store.rows[lookupNo] = sqlcgen.GetActivePATPrincipalByIDForSecretRow{
		TokenID: objectids.TokenIDFromTestNumber(uint64(lookupNo)), UserID: objectids.UserIDFromTestNumber(7), Email: "owner@example.test", SecretHash: secret.Hash(),
	}
	return secret.Bearer(lookupNo)
}

func v2Validator(store *patV2Store) *LocalValidator {
	return &LocalValidator{secretKey: []byte("legacy-key"), v2queries: store}
}

func TestPATv2IssueValidateRoundTrip(t *testing.T) {
	store := &patV2Store{rows: map[int64]sqlcgen.GetActivePATPrincipalByIDForSecretRow{}}
	bearer := issueV2(t, store, 42)
	if !strings.HasPrefix(bearer, "elitea_pat_42_") || len(bearer) != len("elitea_pat_42_")+43 {
		t.Fatalf("bearer shape = %q", bearer)
	}
	user, err := v2Validator(store).ValidateToken(context.Background(), bearer)
	if err != nil {
		t.Fatalf("ValidateToken: %v", err)
	}
	owner := objectids.UserIDFromTestNumber(7).String()
	if user.TokenID != objectids.TokenIDFromTestNumber(42).String() || user.UserID != owner || user.ID != owner || user.AuthType != "token" ||
		user.CredentialFormat != PATFormatV2 {
		t.Fatalf("principal = %+v", user)
	}
}

func TestPATv2WrongSecretIsRefusedThroughTheConstantTimePath(t *testing.T) {
	store := &patV2Store{rows: map[int64]sqlcgen.GetActivePATPrincipalByIDForSecretRow{}}
	bearer := issueV2(t, store, 42)
	// Same id, same length, one different secret byte: the row is read and
	// the comparison refuses it.
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(bearer, "elitea_pat_42_"))
	if err != nil {
		t.Fatal(err)
	}
	raw[0] ^= 0xff
	wrong := "elitea_pat_42_" + base64.RawURLEncoding.EncodeToString(raw)
	if _, err := v2Validator(store).ValidateToken(context.Background(), wrong); !errors.Is(err, ErrTokenRejected) {
		t.Fatalf("wrong secret = %v, want ErrTokenRejected", err)
	}
	if store.lookups != 1 {
		t.Fatalf("lookups = %d, want the row read once and compared", store.lookups)
	}
	if patV2HashMatches(store.rows[42].SecretHash, sha256.Sum256(raw)) {
		t.Fatal("the comparison matched a different secret")
	}
}

func TestPATv2UnknownIDIsRefused(t *testing.T) {
	store := &patV2Store{rows: map[int64]sqlcgen.GetActivePATPrincipalByIDForSecretRow{}}
	bearer := issueV2(t, store, 42)
	other := strings.Replace(bearer, "elitea_pat_42_", "elitea_pat_43_", 1)
	if _, err := v2Validator(store).ValidateToken(context.Background(), other); !errors.Is(err, ErrTokenRejected) {
		t.Fatalf("unknown id = %v, want ErrTokenRejected", err)
	}
}

func TestPATv2ExpiredIsRefused(t *testing.T) {
	store := &patV2Store{rows: map[int64]sqlcgen.GetActivePATPrincipalByIDForSecretRow{}}
	bearer := issueV2(t, store, 42)
	// The query's expiry predicate drops the row; the validator then answers
	// exactly as for an unknown token. The Postgres test proves the predicate.
	delete(store.rows, 42)
	if _, err := v2Validator(store).ValidateToken(context.Background(), bearer); !errors.Is(err, ErrTokenRejected) {
		t.Fatalf("expired = %v, want ErrTokenRejected", err)
	}
}

func TestPATv2LegacyRowWithoutHashIsRefused(t *testing.T) {
	store := &patV2Store{rows: map[int64]sqlcgen.GetActivePATPrincipalByIDForSecretRow{}}
	bearer := issueV2(t, store, 42)
	row := store.rows[42]
	row.SecretHash = nil
	store.rows[42] = row
	if _, err := v2Validator(store).ValidateToken(context.Background(), bearer); !errors.Is(err, ErrTokenRejected) {
		t.Fatalf("legacy row = %v, want ErrTokenRejected", err)
	}
}

func TestPATv2MalformedValuesAreRefusedWithoutAStoreRead(t *testing.T) {
	store := &patV2Store{rows: map[int64]sqlcgen.GetActivePATPrincipalByIDForSecretRow{}}
	secret := strings.Repeat("A", 43)
	for _, value := range []string{
		"elitea_pat_",
		"elitea_pat_42",
		"elitea_pat_42_",
		"elitea_pat_042_" + secret,
		"elitea_pat_+42_" + secret,
		"elitea_pat_0_" + secret,
		"elitea_pat_-1_" + secret,
		"elitea_pat_9223372036854775808_" + secret,
		"elitea_pat_42_" + secret[:42],
		"elitea_pat_42_" + secret + "A",
		"elitea_pat_42_" + secret[:42] + "=",
		"elitea_pat_42_" + secret[:42] + "B", // non-canonical final character
		"elitea_pat_42_" + secret[:42] + "+",
		"elitea_pat_42_x_" + secret,
	} {
		if _, err := v2Validator(store).ValidateToken(context.Background(), value); !errors.Is(err, ErrTokenRejected) {
			t.Errorf("%q = %v, want ErrTokenRejected", value, err)
		}
	}
	if store.lookups != 0 {
		t.Fatalf("lookups = %d, want 0 for malformed values", store.lookups)
	}
}

func TestPATv2StoreFaultIsUnavailableNotRejected(t *testing.T) {
	failing := patV2Func(func(context.Context, int64) (sqlcgen.GetActivePATPrincipalByIDForSecretRow, error) {
		return sqlcgen.GetActivePATPrincipalByIDForSecretRow{}, errors.New("connection refused")
	})
	secret, err := NewPATv2Secret()
	if err != nil {
		t.Fatal(err)
	}
	validator := &LocalValidator{v2queries: failing}
	if _, err := validator.ValidateToken(context.Background(), secret.Bearer(42)); !errors.Is(err, ErrTokenValidationUnavailable) {
		t.Fatalf("store fault = %v, want ErrTokenValidationUnavailable", err)
	}
	if _, err := (&LocalValidator{}).ValidateToken(context.Background(), secret.Bearer(42)); !errors.Is(err, ErrTokenValidationUnavailable) {
		t.Fatalf("no store = %v, want ErrTokenValidationUnavailable", err)
	}
}

func TestPATv2SecretIsRedactedAndUnique(t *testing.T) {
	first, err := NewPATv2Secret()
	if err != nil {
		t.Fatal(err)
	}
	second, err := NewPATv2Secret()
	if err != nil {
		t.Fatal(err)
	}
	if first.Bearer(1) == second.Bearer(1) {
		t.Fatal("two secrets are equal")
	}
	for _, rendered := range []string{fmt.Sprint(first), fmt.Sprintf("%v %+v %#v %s", first, first, first, first)} {
		if strings.Contains(rendered, strings.TrimPrefix(first.Bearer(1), "elitea_pat_1_")) {
			t.Fatalf("a formatted secret shows the secret: %s", rendered)
		}
	}
	if got := PATv2Display(42); got != "elitea_pat_42_…" {
		t.Fatalf("display = %q", got)
	}
}

func TestALegacyJWTNeverReachesTheV2ReaderAndTheReverse(t *testing.T) {
	store := &patV2Store{rows: map[int64]sqlcgen.GetActivePATPrincipalByIDForSecretRow{}}
	legacyCalls := 0
	validator := &LocalValidator{
		secretKey: []byte("legacy-key"),
		v2queries: store,
		queries: activePATQueriesFunc(func(context.Context, string) (sqlcgen.GetActivePATPrincipalByUUIDRow, error) {
			legacyCalls++
			return sqlcgen.GetActivePATPrincipalByUUIDRow{}, pgx.ErrNoRows
		}),
	}
	bearer := issueV2(t, store, 42)
	if _, err := validator.ValidateToken(context.Background(), bearer); err != nil {
		t.Fatalf("v2: %v", err)
	}
	uuid := "8ce4be49-0d10-4f05-a63f-d6d46f99a3f0"
	legacy, err := SignBaselinePAT([]byte("legacy-key"), &uuid, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := validator.ValidateToken(context.Background(), legacy); !errors.Is(err, ErrTokenRejected) {
		t.Fatalf("legacy with no row = %v", err)
	}
	if store.lookups != 1 || legacyCalls != 1 {
		t.Fatalf("v2 lookups = %d, legacy lookups = %d; want 1 each", store.lookups, legacyCalls)
	}
}

type patV2Func func(context.Context, int64) (sqlcgen.GetActivePATPrincipalByIDForSecretRow, error)

func (f patV2Func) GetActivePATPrincipalByIDForSecret(
	ctx context.Context, id int64,
) (sqlcgen.GetActivePATPrincipalByIDForSecretRow, error) {
	return f(ctx, id)
}

// A deployment without APPLICATION_SECRET_KEY builds the validator with no
// pat key (cmd/elitea-main): a v2 token still validates, because it needs no
// key, and a legacy-format token is refused as a bad credential.
func TestPATv2ValidatesWithoutTheLegacyKey(t *testing.T) {
	store := &patV2Store{rows: map[int64]sqlcgen.GetActivePATPrincipalByIDForSecretRow{}}
	bearer := issueV2(t, store, 42)
	keyless := &LocalValidator{v2queries: store}
	if user, err := keyless.ValidateToken(context.Background(), bearer); err != nil || user.TokenID != objectids.TokenIDFromTestNumber(42).String() {
		t.Fatalf("v2 without the legacy key = %+v, %v", user, err)
	}
	if _, err := keyless.ValidateToken(context.Background(), "eyJhbGciOiJIUzUxMiJ9.e30.sig"); !errors.Is(err, ErrTokenRejected) {
		t.Fatalf("legacy without the key = %v, want ErrTokenRejected", err)
	}
}

// A token made before the upgrade carries its old number in the bearer. The
// number is the lookup number of the row, a handle that is no id: the bearer is
// found by it, and the principal that comes back names the token and the owner
// by GUID only.
func TestPATv2AnOldTokenIsFoundByItsLookupNumberAndNamedByGUID(t *testing.T) {
	store := &patV2Store{rows: map[int64]sqlcgen.GetActivePATPrincipalByIDForSecretRow{}}
	const oldNumber = 90017
	tokenGUID := objectids.TokenIDFromTestNumber(5)
	secret, err := NewPATv2Secret()
	if err != nil {
		t.Fatal(err)
	}
	store.rows[oldNumber] = sqlcgen.GetActivePATPrincipalByIDForSecretRow{
		TokenID: tokenGUID, UserID: objectids.UserIDFromTestNumber(7), Email: "owner@example.test", SecretHash: secret.Hash(),
	}
	bearer := secret.Bearer(oldNumber)
	if !strings.HasPrefix(bearer, "elitea_pat_90017_") {
		t.Fatalf("a bearer keeps its form: %q", bearer)
	}
	user, err := v2Validator(store).ValidateToken(context.Background(), bearer)
	if err != nil {
		t.Fatalf("ValidateToken: %v", err)
	}
	if user.TokenID != tokenGUID.String() || strings.Contains(user.TokenID, "90017") {
		t.Fatalf("the principal names the token by %q, want its GUID", user.TokenID)
	}
	// The GUID itself is no bearer: only the digits of the lookup number are.
	guidBearer := strings.Replace(bearer, "elitea_pat_90017_", "elitea_pat_"+tokenGUID.String()+"_", 1)
	if _, err := v2Validator(store).ValidateToken(context.Background(), guidBearer); !errors.Is(err, ErrTokenRejected) {
		t.Fatalf("a bearer with a GUID in the number place = %v, want ErrTokenRejected", err)
	}
}
