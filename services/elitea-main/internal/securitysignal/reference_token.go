package securitysignal

// reference_token.go: the reference of the `reference` content level
// (ADR-0058 decision 7, story E7.1a, issue 2429).
//
// A sink at the reference level gets, in signal.evidence.ref, a capability:
// a signed token that names one signal, one stored step and one side of it,
// and expires. It is not an address. Whoever holds it still needs the
// resolve route and its permission check (E7.1b, issue 2682) to read the
// content. The token holds ids only: no user id, no address, no content.
//
// The form is base64url(payload) + "." + base64url(signature), without
// padding. The payload is a JSON object with short keys (version, key id,
// signal ledger row id, run id, step id, side, expiry in Unix seconds). The
// signature is Ed25519 with the checkpoint, epoch link and reference signing
// key (keys.Set, E0.14a) over ReferenceSigningDomain and the exact payload
// bytes. Verify checks the signature over the bytes before it decodes them:
// it trusts no payload field until a held key verifies it.

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
)

// ReferenceTTL is the lifetime of a reference token. The ADR sets none;
// seven days covers a week of triage after the export.
const ReferenceTTL = 7 * 24 * time.Hour

// ReferenceVersion is the payload version this release mints and accepts.
const ReferenceVersion = 1

// ReferenceSigningDomain separates a reference signature from every other
// use of the signing key (checkpoints, epoch links).
const ReferenceSigningDomain = "elitea.security_signal.reference.v1\x00"

// The sides of a stored step (runevidence.Side).
const (
	SideInputs  = "inputs"
	SideOutputs = "outputs"
)

// maxReferenceTokenBytes bounds what Verify reads.
const maxReferenceTokenBytes = 1024

// ReferenceSigner signs a reference with the newest signing key. message
// receives the id of the key that signs, because the key id is part of the
// signed payload. Any error means no key. keys.Set implements it.
type ReferenceSigner interface {
	SignReference(message func(keyID string) []byte) (LinkSignature, error)
}

// ReferenceKeySource gives the public keys that verify references: every
// signing key held, both during a rotation. keys.Set implements it.
type ReferenceKeySource interface {
	ReferencePublicKeys() ([]LinkPublicKey, error)
}

// EvidenceReference is what a reference token names (not the notice
// reference of reference.go).
type EvidenceReference struct {
	// SignalID is the ledger row id of the signal.
	SignalID int64
	// RunID is the run (the signal's correlation_id).
	RunID string
	// StepID is the stored step of the run.
	StepID uuid.UUID
	// Side is SideInputs or SideOutputs.
	Side string
	// Expires is the end of the token's life (second precision).
	Expires time.Time
	// KeyID is the signing key that signed it (set by Verify).
	KeyID string
}

// The refusals of Mint and Verify. ErrReferenceInvalid covers every
// refusal of a token, so a caller cannot tell which check failed; the
// wrapped detail is for tests and logs.
var (
	ErrReferenceKeyMissing = errors.New("security signal reference: the signing key is missing")
	ErrReferenceInvalid    = errors.New("security signal reference is not valid")
	errReferenceSignature  = errors.New("signature does not verify")
	errReferenceKeyID      = errors.New("unknown key id")
	errReferenceVersion    = errors.New("unknown version")
	errReferenceExpired    = errors.New("expired")
	errReferenceForm       = errors.New("malformed")
)

// referencePayload is the signed payload. Short keys keep the token small
// enough for a SIEM field.
type referencePayload struct {
	V   int    `json:"v"`
	Kid string `json:"k"`
	Sig int64  `json:"s"`
	Run string `json:"r"`
	St  string `json:"t"`
	Sd  string `json:"d"`
	Exp int64  `json:"x"`
}

// ReferenceCodec mints and verifies reference tokens.
type ReferenceCodec struct {
	Signer ReferenceSigner
	Keys   ReferenceKeySource
}

// Mint signs a token for one side of one step of a run, named by the
// signal with ledger row id signalID, valid until now + ReferenceTTL.
// ErrReferenceKeyMissing: there is no signing key, and no token exists (the
// caller exports without one). Any other error is a bad input.
func (c ReferenceCodec) Mint(signalID int64, runID string, stepID uuid.UUID, side string, now time.Time) (string, error) {
	if signalID <= 0 || !validRunID(runID) || stepID == uuid.Nil || !validSide(side) {
		return "", errors.Join(ErrReferenceInvalid, errReferenceForm)
	}
	if c.Signer == nil {
		return "", ErrReferenceKeyMissing
	}
	var payload []byte
	sig, err := c.Signer.SignReference(func(keyID string) []byte {
		payload, _ = json.Marshal(referencePayload{
			V: ReferenceVersion, Kid: keyID, Sig: signalID, Run: runID, St: stepID.String(), Sd: side,
			Exp: now.Add(ReferenceTTL).Unix(),
		})
		return referenceSignedBytes(payload)
	})
	if err != nil || sig.KeyID == "" || len(sig.Bytes) != ed25519.SignatureSize || payload == nil {
		return "", ErrReferenceKeyMissing
	}
	enc := base64.RawURLEncoding
	return enc.EncodeToString(payload) + "." + enc.EncodeToString(sig.Bytes), nil
}

// Verify checks a token at now and answers what it names. It checks the
// signature over the payload bytes with every held key first, and decodes
// the payload only after one verifies. It then refuses a key id other
// than the verifying key's, an unknown version, an unknown field and an
// expiry at or before now (no clock skew tolerance). Every refusal wraps
// ErrReferenceInvalid.
func (c ReferenceCodec) Verify(token string, now time.Time) (EvidenceReference, error) {
	payload, sig, ok := splitReference(token)
	if !ok {
		return EvidenceReference{}, errors.Join(ErrReferenceInvalid, errReferenceForm)
	}
	if c.Keys == nil {
		return EvidenceReference{}, errors.Join(ErrReferenceInvalid, errReferenceKeyID)
	}
	keys, err := c.Keys.ReferencePublicKeys()
	if err != nil {
		return EvidenceReference{}, errors.Join(ErrReferenceInvalid, errReferenceKeyID)
	}
	message := referenceSignedBytes(payload)
	verifiedBy := ""
	for _, k := range keys {
		if len(k.Key) == ed25519.PublicKeySize && ed25519.Verify(k.Key, message, sig) {
			verifiedBy = k.ID
			break
		}
	}
	if verifiedBy == "" {
		return EvidenceReference{}, errors.Join(ErrReferenceInvalid, errReferenceSignature)
	}
	dec := json.NewDecoder(bytes.NewReader(payload))
	dec.DisallowUnknownFields()
	var p referencePayload
	if err := dec.Decode(&p); err != nil || dec.More() {
		return EvidenceReference{}, errors.Join(ErrReferenceInvalid, errReferenceForm)
	}
	switch {
	case p.V != ReferenceVersion:
		return EvidenceReference{}, errors.Join(ErrReferenceInvalid, errReferenceVersion)
	case p.Kid != verifiedBy:
		return EvidenceReference{}, errors.Join(ErrReferenceInvalid, errReferenceKeyID)
	case !now.Before(time.Unix(p.Exp, 0)):
		return EvidenceReference{}, errors.Join(ErrReferenceInvalid, errReferenceExpired)
	}
	step, err := uuid.Parse(p.St)
	if err != nil || step.String() != p.St || p.Sig <= 0 || !validRunID(p.Run) || !validSide(p.Sd) {
		return EvidenceReference{}, errors.Join(ErrReferenceInvalid, errReferenceForm)
	}
	return EvidenceReference{
		SignalID: p.Sig, RunID: p.Run, StepID: step, Side: p.Sd, Expires: time.Unix(p.Exp, 0).UTC(), KeyID: p.Kid,
	}, nil
}

// referenceSignedBytes is what a reference signature covers: the domain
// and the exact payload bytes.
func referenceSignedBytes(payload []byte) []byte {
	out := make([]byte, 0, len(ReferenceSigningDomain)+len(payload))
	return append(append(out, ReferenceSigningDomain...), payload...)
}

func splitReference(token string) (payload, sig []byte, ok bool) {
	if len(token) == 0 || len(token) > maxReferenceTokenBytes {
		return nil, nil, false
	}
	head, tail, found := strings.Cut(token, ".")
	if !found || strings.Contains(tail, ".") {
		return nil, nil, false
	}
	enc := base64.RawURLEncoding.Strict()
	payload, err := enc.DecodeString(head)
	if err != nil || len(payload) == 0 {
		return nil, nil, false
	}
	sig, err = enc.DecodeString(tail)
	if err != nil || len(sig) != ed25519.SignatureSize {
		return nil, nil, false
	}
	return payload, sig, true
}

// validRunID is a run id as run_steps.run_id holds it: 1 to 128 bytes of
// text without control characters.
func validRunID(s string) bool { return s != "" && len(s) <= 128 && plainText(s) }

func validSide(s string) bool { return s == SideInputs || s == SideOutputs }

// ParseStepRef reads a locator step reference, "<step id>:<side>" (the
// worker's step_ref of E7.5): a canonical lower-case uuid and a side. ok is
// false for any other value: such a locator names no stored step.
func ParseStepRef(ref string) (step uuid.UUID, side string, ok bool) {
	id, side, found := strings.Cut(ref, ":")
	if !found || !validSide(side) {
		return uuid.Nil, "", false
	}
	step, err := uuid.Parse(id)
	if err != nil || step == uuid.Nil || step.String() != id {
		return uuid.Nil, "", false
	}
	return step, side, true
}
