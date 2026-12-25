package auditexport

// The identity mode of a sink (ADR-0058 decision 7, story E0.9a, issue
// 2336).
//
// A sink is identified (the default) or pseudonymous. The mode applies to
// every source on the sink. NewIdentitySink sits inside Wrap, in front of the
// raw sink, and reads the mode from the sink record for every batch (short
// cache, ModeSource). In pseudonymous mode it works on a COPY of each event
// (sinks receive the same slice: the shared event is never changed) and:
//
//  1. names each person by Pseudonym(key, surrogate): the actor of every
//     source, the person target of a signal, and provenance.author. The
//     surrogate comes from the user id by get-or-create (SubjectResolver),
//     so one user has the same pseudonym in all four sources of one sink and
//     a different one on another sink. A surrogate is never sent;
//  2. for security_audit, replaces the principal and every element of the
//     actor chain: a user principal ("user:<GUID>" or a bare GUID, UserOfPrincipal)
//     by its person pseudonym, any other principal string by
//     PrincipalPseudonym(key, string); a target of type user likewise, and
//     details.elevation.user_id is dropped;
//  3. drops every email (the admin_audit actor email);
//  4. replaces the user id of admin_audit and run_step actors (and of an
//     admin_audit target of type user, whose name is dropped);
//  5. for signals, re-keys signal.dedup_key and every digest in
//     signal.evidence and signal.provenance by Rekey(key, ledger value),
//     drops the client address, and drops signal.evidence.excerpt (free text
//     that no pseudonym can stand for) with content_unavailable:pseudonymous;
//  6. for a chain.link (a re-anchor, E4.15a), names the acknowledger by the
//     pseudonym of their surrogate.
//
// event_id, chain.*, the correlation.* ids, the ids in signal.folded and
// the project are NOT replaced: they are the join keys a receiver needs
// (ADR decision 7). The mode therefore protects only against a receiver
// with no identified source of the same deployment.
//
// Every pseudonym is "<key id>:<64 hex>" of HMAC-SHA256 under the sink's
// key, over a purpose label and the value (length-prefixed fields, as the
// ledger's keyed digests), so the three purposes never collide and a
// rotation is visible in the prefix.
//
// Fail closed: a pseudonymous sink whose key is missing, unreadable, or not
// the pinned pseudonym_key_id, or whose surrogates cannot be read, sends
// NOTHING. The error is transient: the events stay pending, the pipeline
// counts elitea_audit_export_failed_total{kind="transient"}, and the lag
// and backlog alerts fire. It never falls back to identified. A person the
// export may not name (erased, pending erasure, or a deleted account with
// no mapping row) is "unknown".

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"strings"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth/userref"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/keys"
)

// The identity modes of a sink record (audit_export_sinks.identity_mode).
const (
	IdentityIdentified   = securitysignal.IdentityModeIdentified
	IdentityPseudonymous = securitysignal.IdentityModePseudonymous
)

// SinkIdentity is a sink record's identity mode and pinned key id ("" for
// the newest key of the sink's key file).
type SinkIdentity struct {
	Mode  string
	KeyID string
}

// ModeSource reads a sink's identity mode.
type ModeSource interface {
	SinkIdentity(ctx context.Context, sink string) (SinkIdentity, error)
}

// PseudonymKeySource gives a sink's pseudonym keys; keys.Set implements it.
type PseudonymKeySource = keys.PseudonymKeySource

// SubjectResolver gives the surrogates of user ids, creating mapping rows
// for living accounts. A user absent from the result may not be named
// (erased, pending erasure, or a deleted account).
type SubjectResolver interface {
	Surrogates(ctx context.Context, userIDs []objectids.UserID) (map[objectids.UserID]string, error)
}

// ErrPseudonymKeyUnavailable: a pseudonymous sink has no usable key, so it
// sends nothing.
var ErrPseudonymKeyUnavailable = errors.New("the pseudonym key of a pseudonymous sink is not available")

// Purpose labels of the pseudonyms.
const (
	subjectPseudonymLabel   = "elitea.audit.pseudonym.subject.v1"
	principalPseudonymLabel = "elitea.audit.pseudonym.principal.v1"
	rekeyLabel              = "elitea.audit.pseudonym.rekey.v1"
)

// unknownID is the actor id of a person the export may not name.
const unknownID = "unknown"

// NewIdentitySink applies the sink record's identity mode in front of inner.
// sink is the sink record's name (also the name of its key file).
func NewIdentitySink(inner Sink, sink string, modes ModeSource, keySource PseudonymKeySource, subjects SubjectResolver) Sink {
	return &identitySink{inner: inner, sink: sink, modes: modes, keys: keySource, subjects: subjects}
}

type identitySink struct {
	inner    Sink
	sink     string
	modes    ModeSource
	keys     PseudonymKeySource
	subjects SubjectResolver
}

func (s *identitySink) Name() string { return s.inner.Name() }

func (s *identitySink) Send(ctx context.Context, events []Event) error {
	if s.modes == nil {
		return fmt.Errorf("sink %s: no identity mode source", s.sink)
	}
	identity, err := s.modes.SinkIdentity(ctx, s.sink)
	if err != nil {
		return fmt.Errorf("sink %s: read the identity mode: %w", s.sink, err)
	}
	switch identity.Mode {
	case IdentityIdentified:
		return s.inner.Send(ctx, events)
	case IdentityPseudonymous:
	default:
		// A mode this release does not know (or none) is not identified.
		return fmt.Errorf("sink %s: unknown identity mode", s.sink)
	}
	key, err := s.key(identity.KeyID)
	if err != nil {
		return err
	}
	if s.subjects == nil {
		return fmt.Errorf("sink %s: no subject resolver", s.sink)
	}
	surrogates, err := s.subjects.Surrogates(ctx, usersOf(events))
	if err != nil {
		return fmt.Errorf("sink %s: read the surrogates: %w", s.sink, err)
	}
	p := pseudonymizer{key: key, surrogates: surrogates}
	out := make([]Event, len(events))
	for i, e := range events {
		out[i] = p.event(e)
	}
	return s.inner.Send(ctx, out)
}

// key is the pinned key, else the newest one. The key bytes never reach an
// error.
func (s *identitySink) key(pinned string) (keys.SymmetricKey, error) {
	if s.keys == nil {
		return keys.SymmetricKey{}, fmt.Errorf("sink %s: %w", s.sink, ErrPseudonymKeyUnavailable)
	}
	all, err := s.keys.PseudonymKeys(s.sink)
	if err != nil || len(all) == 0 {
		return keys.SymmetricKey{}, fmt.Errorf("sink %s: %w", s.sink, ErrPseudonymKeyUnavailable)
	}
	if pinned != "" {
		for _, k := range all {
			if k.ID == pinned {
				return k, nil
			}
		}
		return keys.SymmetricKey{}, fmt.Errorf("sink %s: pinned key %s: %w", s.sink, pinned, ErrPseudonymKeyUnavailable)
	}
	newest := all[0]
	for _, k := range all[1:] {
		if k.Created.After(newest.Created) {
			newest = k
		}
	}
	return newest, nil
}

// UserOfPrincipal reads the user id of a principal reference: "user:<GUID>" or
// the bare GUID. Every other form (an agent or broker actor string, a system
// actor, an old number, empty) is not a user.
func UserOfPrincipal(ref string) (objectids.UserID, bool) {
	return objectids.Param[objectids.UserID](strings.TrimPrefix(ref, userref.RefPrefix))
}

// exportedPrincipal is a principal reference as a receiver sees it: a person
// named by an old number ("user:7" or "7", in evidence written before the
// switch) is unknown, every other text stays.
func exportedPrincipal(ref string) string {
	if oldNumber.MatchString(strings.TrimPrefix(ref, userref.RefPrefix)) {
		return unknownID
	}
	return ref
}

func exportedPrincipals(refs []string) []string {
	if refs == nil {
		return nil
	}
	out := make([]string, len(refs))
	for i, ref := range refs {
		out[i] = exportedPrincipal(ref)
	}
	return out
}

// usersOf collects every user id the events name outside signals (whose
// person actors carry their surrogate already).
func usersOf(events []Event) []objectids.UserID {
	seen := map[objectids.UserID]bool{}
	var out []objectids.UserID
	add := func(ref string) {
		if id, ok := UserOfPrincipal(ref); ok && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	for _, e := range events {
		switch e.Source {
		case SourceSecurityAudit:
			if e.Actor.Type == "principal" {
				add(e.Actor.ID)
			}
			for _, c := range e.Actor.Chain {
				add(c)
			}
			if e.Target != nil && e.Target.Type == "user" {
				add(e.Target.ID)
			}
			// Elevation.UserID is dropped, never pseudonymised: it needs
			// no surrogate, and none is created for it.
		case SourceAdminAudit, SourceRunStep:
			if e.Actor.Type == "user" {
				add(e.Actor.ID)
			}
			if e.Target != nil && e.Target.Type == "user" {
				add(e.Target.ID)
			}
		}
	}
	return out
}

// pseudonymizer maps one batch for one pseudonymous sink.
type pseudonymizer struct {
	key        keys.SymmetricKey
	surrogates map[objectids.UserID]string
}

func (p pseudonymizer) keyed(label, value string) string {
	return keyedPseudonym(p.key, label, value)
}

// keyedPseudonym is "<key id>:<hex HMAC-SHA256(secret, label, value)>".
func keyedPseudonym(key keys.SymmetricKey, label, value string) string {
	mac := hmac.New(sha256.New, key.Secret)
	writeLengthPrefixed(mac, label)
	writeLengthPrefixed(mac, value)
	return key.ID + ":" + hex.EncodeToString(mac.Sum(nil))
}

func writeLengthPrefixed(h hash.Hash, field string) {
	var n [4]byte
	binary.BigEndian.PutUint32(n[:], uint32(len(field)))
	_, _ = h.Write(n[:])
	_, _ = h.Write([]byte(field))
}

// person is the pseudonym of a surrogate.
func (p pseudonymizer) person(surrogate string) string {
	if surrogate == "" {
		return unknownID
	}
	return p.keyed(subjectPseudonymLabel, surrogate)
}

// user is the pseudonym of a user id ("unknown" when it may not be named).
func (p pseudonymizer) user(id objectids.UserID) string {
	return p.person(p.surrogates[id])
}

// principal is the pseudonym of a principal reference: a user via their
// surrogate, any other string keyed as a string. Empty and "unknown" stay.
func (p pseudonymizer) principal(ref string) string {
	ref = exportedPrincipal(ref)
	if ref == "" || ref == unknownID {
		return ref
	}
	if id, ok := UserOfPrincipal(ref); ok {
		return p.user(id)
	}
	return p.keyed(principalPseudonymLabel, ref)
}

func (p pseudonymizer) rekey(value string) string {
	if value == "" {
		return ""
	}
	return p.keyed(rekeyLabel, value)
}

// event returns the pseudonymous copy of e. Nothing reachable from e is
// written: every changed pointer or slice is a new one.
func (p pseudonymizer) event(e Event) Event {
	e.Actor.Email = ""
	if len(e.Actor.Chain) > 0 {
		chain := make([]string, len(e.Actor.Chain))
		for i, c := range e.Actor.Chain {
			chain[i] = p.principal(c)
		}
		e.Actor.Chain = chain
	}
	switch e.Source {
	case SourceSecurityAudit:
		if e.Actor.Type == "principal" {
			e.Actor.ID = p.principal(e.Actor.ID)
		}
		e.Target = p.userTarget(e.Target)
		if d, ok := e.Details.(SecurityAuditDetails); ok && d.Elevation != nil && !d.Elevation.UserID.IsZero() {
			elevation := *d.Elevation
			elevation.UserID = objectids.UserID{}
			d.Elevation = &elevation
			e.Details = d
		}
	case SourceAdminAudit, SourceRunStep:
		if e.Actor.Type == "user" {
			e.Actor.ID = p.principal(e.Actor.ID)
		}
		e.Target = p.userTarget(e.Target)
	case SourceSecuritySignal:
		p.signal(&e)
	}
	if e.Source != SourceSecuritySignal {
		e.Target = withoutName(e.Target)
	}
	if d, ok := e.Details.(ChainLinkDetails); ok {
		// A re-anchor's acknowledger (E4.15a): the pseudonym of their
		// surrogate, "unknown" once erased. The surrogate is never sent.
		d.AcknowledgedBy = p.person(d.subject)
		d.subject = ""
		e.Details = d
	}
	return e
}

// withoutName drops an audit target's display name, whatever its type: a
// device, a token, a group or a project can be named after a person (an
// administrator types the name), and a pseudonymous sink sends no person's
// name. The type and id stay, so the record still joins.
func withoutName(t *Target) *Target {
	if t == nil || t.Name == "" {
		return t
	}
	out := *t
	out.Name = ""
	return &out
}

// userTarget replaces a target of type user: its id by the pseudonym, and
// its name (an account name) is dropped.
func (p pseudonymizer) userTarget(t *Target) *Target {
	if t == nil || t.Type != "user" {
		return t
	}
	out := *t
	out.ID = p.principal(out.ID)
	out.Name = ""
	return &out
}

// signal pseudonymises a signal event. Its person actor carries the
// surrogate the relay resolved (Actor.subject); a person target and the
// author are surrogates in the ledger.
func (p pseudonymizer) signal(e *Event) {
	// An actor the relay resolved to "unknown" (erased, pending erasure or
	// withheld) has no surrogate, so person gives "unknown" again.
	if personActor(e.Actor.Type) {
		e.Actor.ID = p.person(e.Actor.subject)
	}
	e.Actor.subject = ""
	if e.Target != nil && personActor(e.Target.Type) {
		t := *e.Target
		t.ID = p.person(t.ID)
		e.Target = &t
	}
	if e.Signal == nil {
		return
	}
	s := *e.Signal
	s.DedupKey = p.rekey(s.DedupKey)
	s.ClientAddress = ""
	if s.Provenance != nil {
		prov := *s.Provenance
		if prov.Author != "" {
			prov.Author = p.person(prov.Author)
		}
		prov.Digest = p.rekey(prov.Digest)
		s.Provenance = &prov
	}
	if s.Evidence != nil {
		ev := *s.Evidence
		ev.Digest = p.rekey(ev.Digest)
		if ev.Excerpt != "" {
			// An excerpt can name people (x-personal) and no pseudonym can
			// stand for free text: a pseudonymous sink gets none, and the
			// label says why.
			ev.Excerpt = ""
			addContentLabel(&s, securitysignal.ContentUnavailablePseudonymous)
		}
		s.Evidence = &ev
	}
	e.Signal = &s
}
