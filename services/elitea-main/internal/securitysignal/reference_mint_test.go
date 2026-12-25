package securitysignal

import (
	"crypto/ed25519"
	"crypto/rand"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"testing"
	"time"

	"github.com/google/uuid"
)

type mintSigner struct{ priv ed25519.PrivateKey }

func (s mintSigner) SignReference(message func(string) []byte) (LinkSignature, error) {
	return LinkSignature{KeyID: "k", Bytes: ed25519.Sign(s.priv, message("k"))}, nil
}

func TestStepReferenceKeyNeedsAProjectARunAndAStep(t *testing.T) {
	step := uuid.New()
	ref := step.String() + ":" + SideOutputs
	if key, ok := StepReferenceKey(objectids.ProjectIDFromTestNumber(uint64(7)), "exec-1", ref); !ok || key != (StepKey{ProjectID: objectids.ProjectIDFromTestNumber(uint64(7)), RunID: "exec-1", StepID: step, Side: SideOutputs}) {
		t.Fatalf("key = %+v %v", key, ok)
	}
	for name, c := range map[string]struct {
		project int64
		run     string
		ref     string
	}{
		"platform partition": {0, "exec-1", ref},
		"no run":             {7, "", ref},
		"no step":            {7, "exec-1", ""},
		"not a step ref":     {7, "exec-1", "step-1"},
	} {
		if _, ok := StepReferenceKey(objectids.ProjectIDFromTestNumber(uint64(c.project)), c.run, c.ref); ok {
			t.Errorf("%s: a key", name)
		}
	}
}

// The two purposes differ only on expired content.
func TestMintStepReferenceByStatusAndPurpose(t *testing.T) {
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	codec := ReferenceCodec{Signer: mintSigner{priv}}
	key := StepKey{ProjectID: objectids.ProjectIDFromTestNumber(uint64(7)), RunID: "exec-1", StepID: uuid.New(), Side: SideInputs}
	now := time.Date(2026, 12, 13, 9, 0, 0, 0, time.UTC)
	cases := []struct {
		purpose     ReferencePurpose
		status      StepContentStatus
		token       bool
		unavailable string
	}{
		{ReferenceForExport, StepContentStored, true, ""},
		{ReferenceForConsole, StepContentStored, true, ""},
		{ReferenceForExport, StepContentExpired, false, ContentUnavailableExpired},
		{ReferenceForConsole, StepContentExpired, true, ""},
		{ReferenceForConsole, StepContentEmpty, false, ContentUnavailableNoStepContent},
		{ReferenceForConsole, StepContentAbsent, false, ContentUnavailableNoStepContent},
	}
	for _, c := range cases {
		token, unavailable := MintStepReference(codec, c.purpose, 41, key, c.status, now)
		if (token != "") != c.token || unavailable != c.unavailable {
			t.Errorf("purpose %d status %s: token %v, unavailable %q", c.purpose, c.status, token != "", unavailable)
		}
	}
	if token, unavailable := MintStepReference(ReferenceCodec{}, ReferenceForConsole, 41, key, StepContentStored, now); token != "" || unavailable != ContentUnavailableNoKey {
		t.Fatalf("no key: token %v, unavailable %q", token != "", unavailable)
	}
}
