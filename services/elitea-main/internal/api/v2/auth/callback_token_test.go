package auth

// The callback-token minter, without a database.
//
// The parts worth pinning are the ones a Postgres test would not reach anyway:
// the lifetime floor, the rounding direction, the project binding always
// being asked for, and the v2 format with purpose `callback` (issue 2961). tokens_postgres_integration_test.go covers
// what the token row does; this covers what is asked of it.

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/authsvc"
)

type fakeTokenRepository struct {
	created []tokenCreateInput
	deleted []string
	record  tokenRecord
	err     error
}

func (f *fakeTokenRepository) List(context.Context, objectids.UserID) ([]tokenRecord, error) {
	return nil, nil
}

func (f *fakeTokenRepository) GetOwned(context.Context, objectids.UserID, objectids.TokenID) (tokenRecord, error) {
	return tokenRecord{}, errTokenNotFound
}

func (f *fakeTokenRepository) Create(_ context.Context, input tokenCreateInput) (tokenRecord, error) {
	f.created = append(f.created, input)
	if f.err != nil {
		return tokenRecord{}, f.err
	}
	record := f.record
	record.Expires = input.Expires
	return record, nil
}

func (f *fakeTokenRepository) DeleteOwned(_ context.Context, _ objectids.UserID, tokenID objectids.TokenID) error {
	f.deleted = append(f.deleted, tokenID.String())
	return nil
}

func (f *fakeTokenRepository) SetAdminAccess(context.Context, tokenAdminAccessUpdate) (tokenRecord, error) {
	return tokenRecord{}, errTokenNotFound
}

func minterOver(repository tokenRepository) *CallbackTokenMinter {
	return &CallbackTokenMinter{tokens: repository}
}

// v2Record is what the repository answers for a v2 create.
func v2Record(id objectids.TokenID, uuid string) tokenRecord {
	return tokenRecord{ID: id, UUID: uuidPointer(uuid), UserID: objectids.UserIDFromTestNumber(11), Hashed: true, Bearer: "elitea_pat_5_secret"}
}

func uuidPointer(value string) *string { return &value }

// A minted token is ALWAYS bound and ALWAYS expiring. Neither is a default
// that a caller could omit: an unbound token reaches every project its owner
// can, and one without an expiry is the legacy system PAT this replaces.
func TestEveryMintIsBoundAndExpiring(t *testing.T) {
	repository := &fakeTokenRepository{record: v2Record(objectids.TokenIDFromTestNumber(5), "u-1")}
	minter := minterOver(repository)

	token, err := minter.Mint(context.Background(), objectids.UserIDFromTestNumber(11), objectids.ProjectIDFromTestNumber(7), "deepwiki callback", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if len(repository.created) != 1 {
		t.Fatalf("created %d rows", len(repository.created))
	}
	input := repository.created[0]
	if input.ProjectID == nil || *input.ProjectID != objectids.ProjectIDFromTestNumber(7) {
		t.Fatalf("project binding %v", input.ProjectID)
	}
	if input.Expires == nil {
		t.Fatal("a callback token was minted with no expiry")
	}
	if input.Name == nil || *input.Name != "deepwiki callback" {
		t.Fatalf("name %v — an operator reading the token list cannot tell what asked for it", input.Name)
	}
	if token.Bearer != "elitea_pat_5_secret" || token.UUID != "u-1" {
		t.Fatalf("token %+v", token)
	}
	// The v2 format, marked as the platform's callback token: the row holds
	// only a hash, so it can never be signed again into a bearer.
	if !input.V2 || input.Purpose != authsvc.PurposeCallback {
		t.Fatalf("create input V2=%t purpose=%q, want a v2 callback token", input.V2, input.Purpose)
	}
}

// The expiry is kept at MINUTE precision, as before the v2 format, so a
// provider sees the same lifetimes. A sub-minute lifetime is a refusal
// rather than an intermittently dead credential.
func TestASubMinuteLifetimeIsRefused(t *testing.T) {
	repository := &fakeTokenRepository{record: v2Record(objectids.TokenIDFromTestNumber(5), "u-1")}
	minter := minterOver(repository)

	for _, lifetime := range []time.Duration{0, -time.Hour, 30 * time.Second, 59 * time.Second} {
		if _, err := minter.Mint(context.Background(), objectids.UserIDFromTestNumber(11), objectids.ProjectIDFromTestNumber(7), "n", lifetime); !errors.Is(
			err, ErrCallbackTokenRefused) {
			t.Fatalf("lifetime %s was accepted: %v", lifetime, err)
		}
	}
	if len(repository.created) != 0 {
		t.Fatal("a refused lifetime still created a token row")
	}
}

// Rounding is UP. Truncating would store an expiry EARLIER than the lifetime
// asked for — up to a minute early — and the shortfall is invisible until a
// generation runs past it.
func TestTheExpiryIsRoundedUpNotDown(t *testing.T) {
	repository := &fakeTokenRepository{record: v2Record(objectids.TokenIDFromTestNumber(5), "u-1")}
	minter := minterOver(repository)

	before := time.Now().UTC()
	token, err := minter.Mint(context.Background(), objectids.UserIDFromTestNumber(11), objectids.ProjectIDFromTestNumber(7), "n", 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if token.Expires.Before(before.Add(5 * time.Minute)) {
		t.Fatalf("expiry %s is earlier than the %s asked for from %s",
			token.Expires, 5*time.Minute, before)
	}
	if token.Expires.Truncate(time.Minute) != token.Expires {
		t.Fatalf("expiry %s is not on a minute boundary",
			token.Expires)
	}
}

// A token that names no row cannot be revoked, and a row without a v2
// bearer gives nothing to hand out. Better to fail than to return a string
// that looks like a credential.
func TestARowWithNoUUIDOrNoV2BearerGivesNoToken(t *testing.T) {
	for name, record := range map[string]tokenRecord{
		"no uuid":   {ID: objectids.TokenIDFromTestNumber(5), Hashed: true, Bearer: "elitea_pat_5_secret"},
		"legacy":    {ID: objectids.TokenIDFromTestNumber(5), UUID: uuidPointer("u-1")},
		"no bearer": {ID: objectids.TokenIDFromTestNumber(5), UUID: uuidPointer("u-1"), Hashed: true},
	} {
		minter := minterOver(&fakeTokenRepository{record: record})
		if _, err := minter.Mint(context.Background(), objectids.UserIDFromTestNumber(11), objectids.ProjectIDFromTestNumber(7), "n", time.Hour); !errors.Is(
			err, ErrCallbackTokenRefused) {
			t.Fatalf("%s: the row produced a bearer: %v", name, err)
		}
	}
}

// A refused project binding is a refused mint, and the repository's own
// transaction is what makes that true — the minter only has to not swallow it.
func TestANonMemberGetsNoToken(t *testing.T) {
	repository := &fakeTokenRepository{
		record: v2Record(objectids.TokenIDFromTestNumber(5), "u-1"),
		err:    errTokenProjectForbidden,
	}
	minter := minterOver(repository)

	_, err := minter.Mint(context.Background(), objectids.UserIDFromTestNumber(11), objectids.ProjectIDFromTestNumber(7), "n", time.Hour)
	if !errors.Is(err, ErrCallbackTokenRefused) {
		t.Fatalf("a non-member was issued a project-bound token: %v", err)
	}
}

// Composition refuses a minter with no token store.
func TestAMinterWithNoStoreIsRefused(t *testing.T) {
	if _, err := NewCallbackTokenMinter(nil); !errors.Is(
		err, ErrCallbackTokenRefused) {
		t.Fatalf("a minter with no pool was accepted: %v", err)
	}
}

func TestRevokeDeletesTheRow(t *testing.T) {
	repository := &fakeTokenRepository{record: v2Record(objectids.TokenIDFromTestNumber(5), "u-1")}
	minter := minterOver(repository)

	tokenID := objectids.TokenIDFromTestNumber(5).String()
	if err := minter.Revoke(context.Background(), objectids.UserIDFromTestNumber(11), tokenID); err != nil {
		t.Fatal(err)
	}
	if len(repository.deleted) != 1 || repository.deleted[0] != tokenID {
		t.Fatalf("deleted %v", repository.deleted)
	}
	// A revoke with nothing to revoke must not reach the database.
	if err := minter.Revoke(context.Background(), objectids.UserIDFromTestNumber(11), ""); !errors.Is(
		err, ErrCallbackTokenRefused) {
		t.Fatalf("an empty uuid reached the store: %v", err)
	}
	if len(repository.deleted) != 1 {
		t.Fatalf("deleted %v", repository.deleted)
	}
}

// The minted name reaches the token list an operator reads. It must say what
// asked for the token, since nothing else in the row will.
func TestTheNameSaysWhatAskedForIt(t *testing.T) {
	repository := &fakeTokenRepository{record: v2Record(objectids.TokenIDFromTestNumber(5), "u-1")}
	minter := minterOver(repository)

	if _, err := minter.Mint(context.Background(), objectids.UserIDFromTestNumber(11), objectids.ProjectIDFromTestNumber(7), "deepwiki callback (project 7)", time.Hour); err != nil {
		t.Fatal(err)
	}
	name := repository.created[0].Name
	if name == nil || !strings.Contains(*name, "deepwiki") {
		t.Fatalf("name %v", name)
	}
}
