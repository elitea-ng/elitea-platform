package mcp

import (
	"encoding/base64"
	"errors"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"

	"github.com/elitea-ng/elitea-platform/libs/go/vaultkey"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/vaultseal/vaultsealtest"
)

// Issue 2957: a cursor with no key id opens as legacy until it expires; one
// naming a key id the ring does not hold is refused.
func TestResumeCursorKeyIDs(t *testing.T) {
	raw := vaultsealtest.Raw(42)
	codec, err := NewResumeCursorCodec(vaultsealtest.Ring(raw))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	value := resumeCursor{StreamID: "s", ProjectID: objectids.ProjectIDFromTestNumber(1), ActorID: objectids.UserIDFromTestNumber(1), RequestID: []byte(`1`), ExecutionID: "e",
		ResponseMessageID: "m", ApplicationID: objectids.ApplicationIDFromTestNumber(1), ApplicationVersionID: objectids.ApplicationVersionIDFromTestNumber(1), ToolName: "t", ExpiresAt: now.Add(time.Hour).Unix()}
	sealed, err := codec.seal(value, now)
	if err != nil {
		t.Fatal(err)
	}
	opened, _ := base64.RawURLEncoding.DecodeString(sealed)
	plain, err := codec.aead.Open(opened, []byte("mcp-response-v1"))
	if err != nil {
		t.Fatal(err)
	}
	old := base64.RawURLEncoding.EncodeToString(vaultsealtest.LegacyEnvelope(raw, ResumeCursorKeyLabel, plain, []byte("mcp-response-v1")))
	if _, err := codec.open(old, now); err != nil {
		t.Fatalf("legacy cursor: %v", err)
	}
	foreign, _ := NewResumeCursorCodec(vaultsealtest.ForeignRing(raw, "k2"))
	if _, err := codec.aead.Open(foreign.aead.Seal(plain, []byte("mcp-response-v1")), []byte("mcp-response-v1")); !errors.Is(err, vaultkey.ErrUnknownKeyID) {
		t.Fatalf("unknown key id: %v", err)
	}
}
