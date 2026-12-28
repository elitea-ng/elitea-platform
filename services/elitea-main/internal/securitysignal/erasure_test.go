package securitysignal

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// Only a `user` hold keeps a deleted person's mapping row: a `project` or
// `agent` hold never delays erasure (its rows stay held and become
// unresolvable).
func TestAProjectHoldDoesNotDelayErasure(t *testing.T) {
	cases := map[string]struct {
		scopes []string
		defer_ bool
	}{
		"no hold":                {nil, false},
		"project hold":           {[]string{"project"}, false},
		"agent hold":             {[]string{"agent"}, false},
		"project and agent hold": {[]string{"project", "agent"}, false},
		"user hold":              {[]string{"user"}, true},
		"user among others":      {[]string{"project", "user"}, true},
	}
	for name, c := range cases {
		if got := erasureDeferred(c.scopes); got != c.defer_ {
			t.Errorf("%s: deferred %v, want %v", name, got, c.defer_)
		}
	}
}

// The zero purpose and a value that is not a surrogate resolve nobody,
// before any read.
func TestResolveRefusesWithoutAPurposeOrASurrogate(t *testing.T) {
	ctx := context.Background()
	if _, err := Resolve(ctx, nil, testSurrogateForm, Purpose{}); !errors.Is(err, ErrSubjectNotFound) {
		t.Fatalf("zero purpose: %v", err)
	}
	for _, v := range []string{"", "17", "person@example.com", strings.ToUpper(testSurrogateForm)} {
		if _, err := Resolve(ctx, nil, v, PurposeExport); !errors.Is(err, ErrSubjectNotFound) {
			t.Fatalf("%q: %v", v, err)
		}
	}
	for p, want := range map[Purpose]string{
		PurposeExport: "export", PurposeNotification: "notification", PurposeConsole: "console",
		ConsoleForHold(objectids.ObjectIDFromTestNumber(3)): "console_for_hold", {}: "none",
	} {
		if p.String() != want {
			t.Errorf("%v: %s", want, p.String())
		}
	}
}

const testSurrogateForm = "5e0d3c1a-9f2b-4c7e-a1d8-3b6f2e9c0a47"

// EraseUsers refuses before any statement without a transaction, with an
// invalid user id or with a reviews contract missing a column.
func TestEraseUsersRefusesBadInput(t *testing.T) {
	ctx := context.Background()
	if _, err := NewEraser(ErasureConfig{}).EraseUsers(ctx, nil, []objectids.UserID{objectids.UserIDFromTestNumber(1)}); !errors.Is(err, ErrErasureFailed) || !errors.Is(err, ErrNoTransaction) {
		t.Fatalf("nil tx: %v", err)
	}
	var nilEraser *Eraser
	if _, err := nilEraser.EraseUsers(ctx, nil, []objectids.UserID{objectids.UserIDFromTestNumber(1)}); !errors.Is(err, ErrErasureFailed) {
		t.Fatalf("nil eraser: %v", err)
	}
	broken := DefaultReviewColumns
	broken.NoteColumn = ""
	if broken.valid() || !DefaultReviewColumns.valid() {
		t.Fatal("the reviews contract check")
	}
	if !strings.Contains(DefaultReviewColumns.clearNotesSQL(), "<> 'chain.epoch_link'") {
		t.Fatal("the notes step must leave epoch link rows out")
	}
}
