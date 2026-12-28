// Package slots keeps the secret a plan step waits for (ADR-0064 section 6;
// story M1.4, issue 3824).
//
// A secret never goes through an agent. The person of a plan types it on a page
// of Main, and until the plan is applied it is a staged entry: a row that is
// sealed under a key derived from the vault master key ring and bound to one
// plan, one step, one person and one sealer. What everything else sees is the
// fingerprint: a truncated HMAC, whose key is in no table, so it cannot be
// checked against a guessed value.
//
// This package seals, opens and fingerprints. The plan store (package plans)
// decides who may fill a slot and when an entry is opened, promoted or deleted,
// and the function of the step stores the opened value with the sealer the
// console route uses.
package slots

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/libs/go/vaultkey"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/credentialshape"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/vaultseal"
)

// The sealers: the settings a slot can be for. The step's function gives the
// value to the same store the console route of the setting uses.
const (
	// SealerGlobalProvider: a key of a global LLM provider, sealed into the vault
	// of the public project (api/v2/configurations).
	SealerGlobalProvider = "global_provider"
	// SealerEmail: the SMTP password, sealed into the hidden bucket of the global
	// vault (internal/emailsettings).
	SealerEmail = "email"
	// SealerIdentityProvider: the client secret of an OIDC identity provider or
	// the service provider key of a SAML one, sealed into the hidden bucket of the
	// global vault by the console's own route (api/v2/admin).
	SealerIdentityProvider = "identity_provider"
)

// KnownSealer reports whether name is one of the sealers.
func KnownSealer(name string) bool {
	return name == SealerGlobalProvider || name == SealerEmail || name == SealerIdentityProvider
}

// The derivation labels.
const (
	// KeyLabel derives the key that seals a staged entry.
	KeyLabel = "elitea/admin-plan-slots/v1"
	// FingerprintLabel derives the key of the fingerprints.
	FingerprintLabel = "elitea/admin-plan-slots/fingerprint/v1"
)

// MaxValueBytes bounds a value. A service account key file fits.
const MaxValueBytes = 16 << 10

// fingerprintBytes is how much of the HMAC is kept: enough to tell two values
// apart, too little to search for one even with the key.
const fingerprintBytes = 8

// ErrValue is a value a slot does not take.
var ErrValue = errors.New("slots: the value is empty, too long or not text")

// ErrOpen is a staged entry that does not open for this plan, step, person and
// sealer.
var ErrOpen = errors.New("slots: the staged entry does not open")

const redacted = "[redacted]"

// Value is an opened value. Every way to print, log or encode it answers a
// placeholder; Reveal is the one way to read it.
type Value struct {
	text      string
	reference bool
}

// Reveal is the value: the secret, or for a reference the `{{secret.NAME}}` text
// that the console route takes in its place.
func (v Value) Reveal() string { return v.text }

// IsReference reports whether the value names a secret that is in the vault.
func (v Value) IsReference() bool { return v.reference }

// String, GoString, Format, MarshalJSON, MarshalText and LogValue hide the value.
func (Value) String() string               { return redacted }
func (Value) GoString() string             { return redacted }
func (Value) Format(f fmt.State, _ rune)   { _, _ = f.Write([]byte(redacted)) }
func (Value) MarshalJSON() ([]byte, error) { return []byte(`"` + redacted + `"`), nil }
func (Value) MarshalText() ([]byte, error) { return []byte(redacted), nil }
func (Value) LogValue() slog.Value         { return slog.StringValue(redacted) }

// NewValue checks a typed secret. A text that holds a vault reference is not one:
// it would reach the setting as a reference that nobody checked.
func NewValue(text string) (Value, error) {
	text = strings.TrimSpace(text)
	if text == "" || len(text) > MaxValueBytes || !utf8.ValidString(text) || strings.Contains(text, "{{") ||
		strings.IndexFunc(text, notText) >= 0 {
		return Value{}, ErrValue
	}
	return Value{text: text}, nil
}

func notText(r rune) bool { return unicode.IsControl(r) && r != '\n' && r != '\r' && r != '\t' }

// NewReference is a value that names a secret of the vault.
func NewReference(name string) (Value, error) {
	text := "{{secret." + name + "}}"
	if len(name) > 128 || !credentialshape.IsSecretReference(text) {
		return Value{}, ErrValue
	}
	return Value{text: text, reference: true}, nil
}

// Binding is what a staged entry belongs to.
type Binding struct {
	PlanID   string
	Step     int
	PersonID objectids.UserID
	Sealer   string
}

// aad is the additional data of the entry. JSON keeps the fields apart.
func (b Binding) aad(reference bool) []byte { return b.aadFor(b.PersonID, reference) }

// aadFor lays the additional data out with the given value for the person: the
// number now, the GUID after the switch to GUIDs (ADR-0068).
func (b Binding) aadFor(person any, reference bool) []byte {
	encoded, _ := json.Marshal([]any{"admin_plan_slot", KeyLabel, b.PlanID, b.Step, person, b.Sealer, reference})
	return encoded
}

// Vault seals and opens staged entries.
type Vault struct {
	sealer *vaultseal.Sealer
	mac    []byte
}

// New derives the keys from the vault key ring. The ring may be destroyed after.
func New(ring *vaultkey.Ring) (*Vault, error) {
	if ring == nil {
		return nil, errors.New("slots: the vault master key ring is required")
	}
	sealer, err := vaultseal.New(ring, KeyLabel)
	if err != nil {
		return nil, fmt.Errorf("slots: derive the sealing key: %w", err)
	}
	keys, err := vaultseal.DeriveKeys(ring, FingerprintLabel)
	if err != nil {
		return nil, fmt.Errorf("slots: derive the fingerprint key: %w", err)
	}
	active := sealer.ActiveKeyID()
	for kid, key := range keys {
		if kid != active {
			clear(key)
		}
	}
	return &Vault{sealer: sealer, mac: keys[active]}, nil
}

// Seal answers the sealed form of a value for its binding, and its fingerprint.
func (v *Vault) Seal(b Binding, value Value) (sealed []byte, fingerprint string) {
	plaintext := []byte(value.text)
	defer clear(plaintext)
	return v.sealer.Seal(plaintext, b.aad(value.reference)), v.Fingerprint(value)
}

// Open answers the value of an entry, for the binding it was sealed for only.
func (v *Vault) Open(b Binding, sealed []byte, reference bool) (Value, error) {
	plaintext, err := v.sealer.Open(sealed, b.aad(reference))
	if err != nil {
		return Value{}, vaultseal.Refusal(ErrOpen, err)
	}
	defer clear(plaintext)
	return Value{text: string(plaintext), reference: reference}, nil
}

// Fingerprint is the keyed, truncated digest that stands for a value.
func (v *Vault) Fingerprint(value Value) string {
	mac := hmac.New(sha256.New, v.mac)
	mac.Write([]byte(value.text))
	return "fp_" + hex.EncodeToString(mac.Sum(nil)[:fingerprintBytes])
}

// Table describes the staged entries for the vault key rotation: an entry lives
// for half an hour, and a rotation in that time must not strand it.
func Table() vaultseal.Table {
	return vaultseal.Table{
		Name: "admin_plan_slots", Label: KeyLabel, Relation: "elitea_auth.admin_plan_slots",
		Key: "id", KeyType: vaultseal.KeyUUID, Live: "sealed IS NOT NULL",
		Columns: []string{"sealed"},
		Fields:  []string{"plan_id", "step_index", "person_id", "sealer", "is_reference"},
		AAD:     func(_ string, f []any) ([]byte, error) { return slotsAAD(f, vaultseal.IntegerID) },
	}
}

// TableAADAfterSwitch is the additional data of a staged entry after the switch
// to GUIDs: the layout of the table's own, with the person as GUID text.
func TableAADAfterSwitch(_ string, f []any) ([]byte, error) { return slotsAAD(f, vaultseal.GUIDText) }

func slotsAAD(f []any, personOf vaultseal.IDField) ([]byte, error) {
	plan, err1 := vaultseal.String(f, 0)
	step, err2 := vaultseal.Int64(f, 1)
	person, err3 := personOf(f, 2)
	sealer, err4 := vaultseal.String(f, 3)
	if err := errors.Join(err1, err2, err3, err4); err != nil {
		return nil, err
	}
	reference, ok := f[4].(bool)
	if !ok {
		return nil, vaultseal.ErrField
	}
	return Binding{PlanID: plan, Step: int(step), Sealer: sealer}.aadFor(person, reference), nil
}
