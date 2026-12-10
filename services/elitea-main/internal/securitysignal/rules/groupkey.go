package rules

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

// GroupKey is what a rule groups its counts by (ADR-0058 decision 5). It
// has no exported field and no constructor from an actor, a user id or a
// string: it is built only from an entry, by the constructors below, each of
// which refuses what a rule must never group by:
//
//   - BySubject refuses an actor whose role is not "subject": the person
//     whose run met a thing ("affected") is never a group key, so an
//     injection can never be grouped by the person who read it;
//   - ByAttestedReader is the one exception, for the notify-only
//     derived.local_injection (ADR-0058 E9.11b): it keys an injection by
//     the person it reached only when the injection came from that
//     person's own desktop (origin client_attested), so the person is told
//     their local tools are serving injections; the derived signal names
//     them as affected, never as the subject;
//   - ByAuthor, ByProvenance and ByDigest refuse provenance a client
//     claimed;
//   - the zero GroupKey counts nothing.
//
// groupkey_test.go asserts the shape (no exported field, every exported
// constructor takes an entry or group keys only).
type GroupKey struct {
	parts []part
	// subjectType and subject name the group's subject (BySubject), or the
	// group's affected person when affected is set (ByAttestedReader).
	subjectType, subject string
	affected             bool
	target               *securitysignal.Target
	provenance           *securitysignal.SignalProvenance
	// run is the group's run (ByRun): the derived signal names it as its
	// correlation.
	run string
}

type part struct{ kind, value string }

// The kinds of a group key part.
const (
	kindSubject    = "subject"
	kindTarget     = "target"
	kindAuthor     = "author"
	kindProvenance = "provenance"
	kindDigest     = "digest"
	kindClientKey  = "client_key"
	// kindClientPrefix is the level above the client key (the /24, the
	// /48): a derived signal's group label "client_prefix" names the level.
	kindClientPrefix = "client_prefix"
	kindDeployment   = "deployment"
	kindRun          = "run"
	kindDetector     = "detector"
	// kindAttestedReader is the person whose own desktop turns met
	// injections (ByAttestedReader).
	kindAttestedReader = "attested_reader"
)

// IsZero reports a key that counts nothing.
func (k GroupKey) IsZero() bool { return len(k.parts) == 0 }

// Kinds is the kinds of the key's parts joined by "+" ("subject+target"):
// what a derived signal's group label names, never a value.
func (k GroupKey) Kinds() string {
	kinds := make([]string, len(k.parts))
	for n, p := range k.parts {
		kinds[n] = p.kind
	}
	return strings.Join(kinds, "+")
}

// digest is the hex SHA-256 of the canonical key: the group_key column. It
// is deterministic, so every replica writes one row per group.
func (k GroupKey) digest() string {
	h := sha256.New()
	h.Write([]byte("elitea.security_signal.rule_group.v1"))
	for _, p := range k.parts {
		h.Write([]byte{0})
		h.Write([]byte(p.kind))
		h.Write([]byte{0x1f})
		h.Write([]byte(p.value))
	}
	return hex.EncodeToString(h.Sum(nil))
}

func claimed(p *securitysignal.SignalProvenance) bool {
	return p != nil && p.Claimed != nil && *p.Claimed
}

func person(actorType string) bool { return actorType == "user" || actorType == "principal" }

// BySubject is the actor who did the thing: a person by its surrogate, or
// a system actor by its id. It refuses an affected actor, an actor with no
// role, and an unknown actor (no id, or a person withheld pending erasure,
// would put everyone in one group).
func BySubject(e securitysignal.Entry) (GroupKey, bool) {
	a := e.Actor
	if a.Role != "subject" || a.ID == "" || a.Type == "unknown" || a.Type == "" {
		return GroupKey{}, false
	}
	k := GroupKey{parts: []part{{kindSubject, a.Type + ":" + a.ID}}, subjectType: a.Type, subject: a.ID}
	return k, true
}

// ByAttestedReader is the person an injection reached on their own desktop:
// a content.prompt_injection of origin client_attested whose actor is that
// person, affected. It refuses every other signal (an injection a trusted
// assembler typed, whose reader is never a key, among them). Only the
// notify-only derived.local_injection uses it: it tells the person, and
// whoever the notification routes reach, that the local tools or files of
// that person's desktop keep serving injections; it never names them as the
// subject of an attack.
func ByAttestedReader(e securitysignal.Entry) (GroupKey, bool) {
	a := e.Actor
	if e.Signal.Type != securitysignal.TypePromptInjection || e.Signal.Origin != securitysignal.OriginClientAttested ||
		a.Role != "affected" || a.ID == "" || !person(a.Type) {
		return GroupKey{}, false
	}
	return GroupKey{parts: []part{{kindAttestedReader, a.Type + ":" + a.ID}}, subjectType: a.Type, subject: a.ID, affected: true}, true
}

// ByTarget is what the signal is about (an agent, or, once a producer names
// one, an account by its surrogate): its type and id, never the release.
func ByTarget(e securitysignal.Entry) (GroupKey, bool) {
	t := e.Target
	if t == nil || t.Type == "" || t.ID == "" {
		return GroupKey{}, false
	}
	c := securitysignal.Target{Type: t.Type, ID: t.ID}
	return GroupKey{parts: []part{{kindTarget, t.Type + ":" + t.ID}}, target: &c}, true
}

// ByAuthor is the author surrogate of the content's provenance, resolved by
// ingest from Main's records; never from claimed provenance.
func ByAuthor(e securitysignal.Entry) (GroupKey, bool) {
	p := e.Signal.Provenance
	if p == nil || claimed(p) || p.Author == "" {
		return GroupKey{}, false
	}
	return GroupKey{
		parts:      []part{{kindAuthor, p.Author}},
		provenance: &securitysignal.SignalProvenance{Kind: p.Kind, Author: p.Author},
	}, true
}

// ByProvenance is the source of the content: its kind with the toolkit and
// MCP server, the document id or the URL host (at least one of them); never
// claimed provenance.
func ByProvenance(e securitysignal.Entry) (GroupKey, bool) {
	p := e.Signal.Provenance
	if p == nil || claimed(p) || p.Toolkit == "" && p.MCPServer == "" && p.DocumentID == "" && p.URLHost == "" {
		return GroupKey{}, false
	}
	value := strings.Join([]string{p.Kind, p.Toolkit, p.MCPServer, p.DocumentID, p.URLHost}, "\x1e")
	return GroupKey{
		parts: []part{{kindProvenance, value}},
		provenance: &securitysignal.SignalProvenance{
			Kind: p.Kind, Toolkit: p.Toolkit, MCPServer: p.MCPServer, DocumentID: p.DocumentID, URLHost: p.URLHost,
		},
	}, true
}

// ByDigest is the keyed content digest of the provenance; never from
// claimed provenance.
func ByDigest(e securitysignal.Entry) (GroupKey, bool) {
	p := e.Signal.Provenance
	if p == nil || claimed(p) || p.Digest == "" {
		return GroupKey{}, false
	}
	return GroupKey{
		parts:      []part{{kindDigest, p.Digest}},
		provenance: &securitysignal.SignalProvenance{Kind: p.Kind, Digest: p.Digest},
	}, true
}

// ByRun is the run the signal belongs to (the execution id). A run is no
// person: a rule that groups by it counts what one run did.
func ByRun(e securitysignal.Entry) (GroupKey, bool) {
	run, ok := MemberRun(e)
	if !ok {
		return GroupKey{}, false
	}
	return GroupKey{parts: []part{{kindRun, run}}, run: run}, true
}

// ByDetector is the detector that wrote the signal: its component, name
// and detector type (a guardrail signal names its detector by a declared
// class and by its type, so the type tells two failing detectors of one
// class apart). A signal with no detector has none.
func ByDetector(e securitysignal.Entry) (GroupKey, bool) {
	d := e.Signal.Detector
	if d == nil || d.Component == "" || d.Name == "" {
		return GroupKey{}, false
	}
	value := strings.Join([]string{d.Component, d.Name, d.Type}, "\x1e")
	return GroupKey{parts: []part{{kindDetector, value}}}, true
}

// ByClientKey is the keyed digest of the client key.
func ByClientKey(e securitysignal.Entry) (GroupKey, bool) {
	if e.ClientKeyDigest == "" {
		return GroupKey{}, false
	}
	return GroupKey{parts: []part{{kindClientKey, e.ClientKeyDigest}}}, true
}

// ByClientPrefix is the keyed digest of the level above the client key (the
// /24 of an IPv4 key, the /48 of an IPv6 one): many keys of one allocation
// are one group (ADR-0058 decision 5, "both levels").
func ByClientPrefix(e securitysignal.Entry) (GroupKey, bool) {
	if e.ClientKeyPrefixDigest == "" {
		return GroupKey{}, false
	}
	return GroupKey{parts: []part{{kindClientPrefix, e.ClientKeyPrefixDigest}}}, true
}

// ClientKeyIsPrefix reports an entry whose client key already is the upper
// level (a pre-authentication entry folded to its prefix): it has one level
// only, and a rule keys it at the prefix level alone.
func ClientKeyIsPrefix(e securitysignal.Entry) bool {
	return e.ClientKeyDigest != "" && e.ClientKeyDigest == e.ClientKeyPrefixDigest
}

// Deployment is the one group of the whole deployment (a rule with no key,
// such as a spray across accounts).
func Deployment() GroupKey {
	return GroupKey{parts: []part{{kindDeployment, ""}}}
}

// Compose joins keys into one (an actor and a target: grants by one actor to
// one account). It refuses a zero key.
func Compose(keys ...GroupKey) (GroupKey, bool) {
	if len(keys) == 0 {
		return GroupKey{}, false
	}
	var out GroupKey
	for _, k := range keys {
		if k.IsZero() {
			return GroupKey{}, false
		}
		out.parts = append(out.parts, k.parts...)
		if k.subject != "" && out.subject == "" {
			out.subjectType, out.subject, out.affected = k.subjectType, k.subject, k.affected
		}
		if k.target != nil && out.target == nil {
			out.target = k.target
		}
		if k.run != "" && out.run == "" {
			out.run = k.run
		}
		if k.provenance != nil {
			out.provenance = mergeProvenance(out.provenance, k.provenance)
		}
	}
	return out, true
}

func mergeProvenance(a, b *securitysignal.SignalProvenance) *securitysignal.SignalProvenance {
	if a == nil {
		c := *b
		return &c
	}
	c := *a
	pick := func(dst *string, v string) {
		if *dst == "" {
			*dst = v
		}
	}
	pick(&c.Kind, b.Kind)
	pick(&c.Toolkit, b.Toolkit)
	pick(&c.MCPServer, b.MCPServer)
	pick(&c.DocumentID, b.DocumentID)
	pick(&c.URLHost, b.URLHost)
	pick(&c.Author, b.Author)
	pick(&c.Digest, b.Digest)
	return &c
}
