// Package signalpub signs the security signal messages the gateway
// publishes on NATS JetStream (ADR-0058 section 4 "Signing", story E1.3,
// issue #2344).
//
// The gateway signs each gateway.security.signal.v1.* message with the
// newest key of its Ed25519 signing key (loaded by internal/signalkeys,
// E0.14d #2640), and elitea-main verifies the exact received bytes before it
// decodes anything (services/elitea-main/internal/securitysignal,
// signature.go). The signed bytes are
//
//	key_id 0x0a subject 0x0a event_id 0x0a body
//
// where the event id is the Nats-Msg-Id header and the body is the message
// data exactly as published: sign last, after the body is final, and never
// re-encode it afterwards. The signature and the key id travel in the
// headers Elitea-Signature-Key-Id and Elitea-Signature ("ed25519:" and the
// standard padded base64 of the signature).
//
// The framing is duplicated in elitea-main; the case file
// services/elitea-main/internal/securitysignal/testdata/signed-frames.json
// pins it in both modules.
//
// What the signature is for: a party that can publish on the NATS subject
// but is not the gateway (another workload with a stolen NATS credential).
// It does not protect against a writer of the database.
//
// With no signing key the signer reports itself off (On is false) and Sign
// returns ErrSigningOff: the publisher (E1.4a, #2345) then publishes
// nothing, since elitea-main refuses unsigned messages; reconcile backfills
// the signals that have a table row. Model calls are always served.
package signalpub

import (
	"encoding/base64"
	"errors"
	"strings"
	"sync/atomic"

	"github.com/nats-io/nats.go"

	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/signalkeys"
)

// Message headers of a signed signal. The same values as elitea-main's
// securitysignal.Header* constants.
const (
	// HeaderEventID is the JetStream message id, the signal's event id.
	HeaderEventID = nats.MsgIdHdr
	// HeaderSignatureKeyID names the key that signed.
	HeaderSignatureKeyID = "Elitea-Signature-Key-Id"
	// HeaderSignature is SignatureScheme, ":" and the base64 signature.
	HeaderSignature = "Elitea-Signature"
	// SignatureScheme is the signature scheme.
	SignatureScheme = "ed25519"
)

// FrameSignedBytes is the byte string the gateway signs.
func FrameSignedBytes(keyID, subject, eventID string, body []byte) []byte {
	out := make([]byte, 0, len(keyID)+len(subject)+len(eventID)+3+len(body))
	out = append(out, keyID...)
	out = append(out, '\n')
	out = append(out, subject...)
	out = append(out, '\n')
	out = append(out, eventID...)
	out = append(out, '\n')
	return append(out, body...)
}

// ErrSigningOff: the signing key is missing or invalid; nothing is signed.
var ErrSigningOff = errors.New("security signal signing is off: the gateway signing key is not available")

// ErrBadMessage: the message has no subject or no event id, or one holds a
// line break, so the signed bytes would not be well defined.
var ErrBadMessage = errors.New("security signal message has no well-formed subject or event id")

// Results of a Sign call, the labels of the gateway's sign counter.
const (
	ResultSigned     = "signed"
	ResultKeyMissing = "key_missing"
	ResultBadMessage = "bad_message"
)

// Results is every result, in a fixed order: the index of a result here is
// its slot in Signer.counts.
var Results = [...]string{idxSigned: ResultSigned, idxKeyMissing: ResultKeyMissing, idxBadMessage: ResultBadMessage}

const (
	idxSigned = iota
	idxKeyMissing
	idxBadMessage
)

// Signer signs signal messages. It is safe for concurrent use.
type Signer struct {
	keys signalkeys.Signer
	// counts by result, in the order of Results.
	counts [len(Results)]atomic.Int64
}

// New builds a signer over the gateway signing key (signalkeys.Set.Signer).
// A nil key source is a signer that is always off.
func New(keys signalkeys.Signer) *Signer { return &Signer{keys: keys} }

// On reports whether a signing key is held, so messages can be signed.
func (s *Signer) On() bool {
	if s == nil || s.keys == nil {
		return false
	}
	_, err := s.keys.PublicKeys()
	return err == nil
}

// Sign signs msg in place: msg.Subject, its Nats-Msg-Id header (the event
// id) and msg.Data exactly as they are now. It sets the key id and the
// signature headers, replacing any earlier ones. Call it last, after the
// body is final. ErrSigningOff: no key, msg is unchanged. ErrBadMessage:
// no subject or event id, msg is unchanged.
func (s *Signer) Sign(msg *nats.Msg) error {
	if msg == nil || msg.Subject == "" || strings.ContainsAny(msg.Subject, "\r\n") {
		s.count(idxBadMessage)
		return ErrBadMessage
	}
	eventIDs := msg.Header.Values(HeaderEventID)
	if len(eventIDs) != 1 || eventIDs[0] == "" || strings.ContainsAny(eventIDs[0], "\r\n") {
		s.count(idxBadMessage)
		return ErrBadMessage
	}
	if s == nil || s.keys == nil {
		s.count(idxKeyMissing)
		return ErrSigningOff
	}
	// The key id is part of the signed bytes: the newest key signs, over
	// its own id, in one read of the keys.
	sig, err := s.keys.SignFramed(func(keyID string) []byte {
		return FrameSignedBytes(keyID, msg.Subject, eventIDs[0], msg.Data)
	})
	if err != nil {
		s.count(idxKeyMissing)
		return ErrSigningOff
	}
	msg.Header.Set(HeaderSignatureKeyID, sig.KeyID)
	msg.Header.Set(HeaderSignature, SignatureScheme+":"+base64.StdEncoding.EncodeToString(sig.Bytes))
	s.count(idxSigned)
	return nil
}

func (s *Signer) count(n int) {
	if s != nil {
		s.counts[n].Add(1)
	}
}

// Counts is the number of Sign calls by result since the signer was built.
func (s *Signer) Counts() map[string]int64 {
	out := make(map[string]int64, len(Results))
	for n, r := range Results {
		if s != nil {
			out[r] = s.counts[n].Load()
		} else {
			out[r] = 0
		}
	}
	return out
}
