// Package chainlink is the one answer to "is this chain break acknowledged"
// (ADR-0058 section 6 "Export sinks", re-anchor; stories E4.15a, issue 2571,
// and E4.15b, issue 2665).
//
// An operator who has seen a chain break re-anchors the partition
// (auditexport.ReanchorService): a row of elitea_runtime.audit_chain_links
// (shared 0352), signed with the checkpoint key, says which break it
// acknowledges (since_epoch, break_sequence) and from which position the
// chain is accepted again (acknowledged_at_epoch, acknowledged_at_sequence).
// Every verifier of a stored chain asks Decide when it finds a break: the
// audit trail verify route (audit.VerifyChain), the security audit verifier
// (securityaudit.Verify and its CLI), the run step verifier
// (repos.RunSteps.VerifyRun) and the scheduled verifier
// (securitysignal.ChainVerifier, over all three and the signal ledger).
// One function and one SQL statement, so the verifiers cannot disagree.
//
// # The rule
//
// A break is acknowledged when a link of its stream and partition names its
// position as break_sequence (and its epoch as since_epoch) and the link's
// signature verifies with the checkpoint public key set (both keys of a
// rotation; an old key id stays valid while it is held). The verifier then
// reports the break as acknowledged, takes the stored row at the
// acknowledged position as its trust anchor, as it does for a retention
// prune anchor, and continues after it. The rows from the break to that
// position are not verified.
//
// A walk names a break by the first position outside the chain (Break.At)
// and the stored row at which it saw it (Break.Observed): the same row for a
// row that does not verify, the next stored row after a missing range. The
// export's chain check (auditexport/chaincheck.go), which the re-anchor
// acknowledges, records a missing range at the next stored row. So a link
// names a break at At, or at Observed only when the break it acknowledged
// was recorded as a missing range (Link.Gap: the chain state row of the
// link has the reason row_missing) and the walk saw a missing range ending
// there. A link of a row that did not verify never covers a gap that ends
// before it.
//
// A link whose signature does not verify, that names a key no longer held,
// or that cannot be checked because no public key is held, never
// acknowledges: the break stays a failure, with the reason. A link that
// names another position does not acknowledge this break.
//
// # The signed bytes
//
// Message: the domain label elitea.audit.v1/chain.link, then source,
// partition, epoch (security_signal only), break_sequence,
// acknowledged_epoch (security_signal only), acknowledged_at_sequence,
// reason, time, key_id, each as a 4-byte big-endian length and its UTF-8
// bytes (an absent field is length 0); numbers in decimal ASCII. The golden
// vector is libs/jsonschema/audit/v1/fixtures/chain_link_signature.golden.json;
// tools/audit-export-verify/verify.mjs builds the same bytes.
package chainlink

import (
	"context"
	"crypto/ed25519"
	"encoding/binary"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
)

// Domain starts every link's signed bytes, so a link signature can never be
// read as a checkpoint or an epoch link made with the same key.
const Domain = "elitea.audit.v1/chain.link"

// The chained streams of the link table (audit_chain_links.stream).
const (
	StreamAdminAudit      = "admin_audit"
	StreamRunSteps        = "run_steps"
	StreamSecurityAudit   = "security_audit"
	StreamSecuritySignals = "security_signal"
)

// sources maps each stream to the envelope source its links carry.
var sources = map[string]string{
	StreamAdminAudit:      "admin_audit",
	StreamRunSteps:        "run_step",
	StreamSecurityAudit:   "security_audit",
	StreamSecuritySignals: "security_signal",
}

// SourceOf is the envelope source of a stream's links.
func SourceOf(stream string) (string, bool) {
	s, ok := sources[stream]
	return s, ok
}

// Fields are the signed fields of a link. Epoch and AcknowledgedEpoch are
// set on the security_signal stream only.
type Fields struct {
	Source                 string
	Partition              string
	Epoch                  *int64
	BreakSequence          int64
	AcknowledgedEpoch      *int64
	AcknowledgedAtSequence int64
	Reason                 string
	// Time is the link's created_at in RFC 3339 with nanoseconds, UTC.
	Time  string
	KeyID string
}

// Message is the byte string a link's signature covers.
func Message(f Fields) []byte {
	fields := []string{
		Domain,
		f.Source,
		f.Partition,
		optionalInt(f.Epoch),
		strconv.FormatInt(f.BreakSequence, 10),
		optionalInt(f.AcknowledgedEpoch),
		strconv.FormatInt(f.AcknowledgedAtSequence, 10),
		f.Reason,
		f.Time,
		f.KeyID,
	}
	size := 0
	for _, s := range fields {
		size += 4 + len(s)
	}
	out := make([]byte, 0, size)
	for _, s := range fields {
		out = binary.BigEndian.AppendUint32(out, uint32(len(s)))
		out = append(out, s...)
	}
	return out
}

func optionalInt(v *int64) string {
	if v == nil {
		return ""
	}
	return strconv.FormatInt(*v, 10)
}

// TimeOf is the signed time of a link created at t.
func TimeOf(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }

// PublicKey is one public key of the checkpoint signing key.
type PublicKey struct {
	ID  string
	Key ed25519.PublicKey
}

// KeySource gives the checkpoint public key set (keys.Set: every signing
// key held, both during a rotation). An error means none is held. It is
// the method set of securitysignal.LinkKeySource.
type KeySource interface {
	EpochLinkPublicKeys() ([]PublicKey, error)
}

// Errors of Verify.
var (
	ErrUnknownKey   = errors.New("the chain link names a key that is not held")
	ErrBadSignature = errors.New("the chain link signature does not verify")
)

// Position is a place in a chain: the epoch (the signal ledger's, 0 on the
// other streams) and the partition sequence.
type Position struct {
	Epoch    int64
	Sequence int64
}

// Before reports p < o.
func (p Position) Before(o Position) bool {
	return p.Epoch < o.Epoch || (p.Epoch == o.Epoch && p.Sequence < o.Sequence)
}

// Link is one row of elitea_runtime.audit_chain_links.
type Link struct {
	ID           int64
	Stream       string
	Partition    string
	Break        Position
	Acknowledged Position
	Reason       string
	KeyID        string
	Signature    []byte
	CreatedAt    time.Time
	// Gap is the break the link acknowledged recorded as a missing range
	// (the export's chain state row of the link has the reason
	// row_missing). It is not signed: it only narrows what the link names.
	Gap bool
}

// Fields are the link's signed fields.
func (l Link) Fields() Fields {
	source, _ := SourceOf(l.Stream)
	f := Fields{
		Source: source, Partition: l.Partition, BreakSequence: l.Break.Sequence,
		AcknowledgedAtSequence: l.Acknowledged.Sequence, Reason: l.Reason, Time: TimeOf(l.CreatedAt), KeyID: l.KeyID,
	}
	if l.Stream == StreamSecuritySignals {
		since, ack := l.Break.Epoch, l.Acknowledged.Epoch
		f.Epoch, f.AcknowledgedEpoch = &since, &ack
	}
	return f
}

// Verify checks the link's signature against the public key its key id
// names.
func (l Link) Verify(keys []PublicKey) error {
	if _, known := SourceOf(l.Stream); !known {
		return ErrBadSignature
	}
	for _, k := range keys {
		if k.ID != l.KeyID {
			continue
		}
		if len(k.Key) != ed25519.PublicKeySize || !ed25519.Verify(k.Key, Message(l.Fields()), l.Signature) {
			return ErrBadSignature
		}
		return nil
	}
	return ErrUnknownKey
}

// Break is where a walk found a chain broken.
type Break struct {
	// At is the first position outside the chain.
	At Position
	// Observed is the stored row at which the walk saw the break: At for a
	// row that does not verify, the next stored row after a missing range;
	// zero when no row follows.
	Observed Position
}

// Verdict is what Decide found.
type Verdict int

const (
	// NotAcknowledged: no link names the break.
	NotAcknowledged Verdict = iota
	// Acknowledged: a link names the break and its signature verifies.
	Acknowledged
	// Refused: a link names the break but does not verify (a bad
	// signature, a key that is not held, or no key to check it with).
	Refused
)

// Decision is Decide's answer.
type Decision struct {
	Verdict Verdict
	// Link is the link that names the break (Acknowledged, Refused).
	Link Link
	// Reason says why a link was refused.
	Reason string
}

// Acknowledgement is one acknowledged break, as a verifier reports it.
type Acknowledgement struct {
	LinkID       int64
	Break        Position
	Acknowledged Position
	KeyID        string
}

// AcknowledgedBreak is one Acknowledgement as the verify routes answer it
// (ChainAcknowledgedBreak in api/openapi/v2.yaml, client contract 1.119).
type AcknowledgedBreak struct {
	BreakSequence          int64  `json:"break_sequence"`
	AcknowledgedAtSequence int64  `json:"acknowledged_at_sequence"`
	LinkID                 int64  `json:"link_id"`
	KeyID                  string `json:"key_id"`
}

// Views are acks as the verify routes answer them: nil when there is none,
// so an omitempty field is absent.
func Views(acks []Acknowledgement) []AcknowledgedBreak {
	if len(acks) == 0 {
		return nil
	}
	out := make([]AcknowledgedBreak, 0, len(acks))
	for _, a := range acks {
		out = append(out, AcknowledgedBreak{
			BreakSequence: a.Break.Sequence, AcknowledgedAtSequence: a.Acknowledged.Sequence, LinkID: a.LinkID, KeyID: a.KeyID,
		})
	}
	return out
}

// Acknowledgement is the decision's report entry.
func (d Decision) Acknowledgement() Acknowledgement {
	return Acknowledgement{LinkID: d.Link.ID, Break: d.Link.Break, Acknowledged: d.Link.Acknowledged, KeyID: d.Link.KeyID}
}

// Decide answers whether links acknowledge b. keys and keysErr are the
// checkpoint public key set as KeySource answered it. links are one
// partition's links (Read).
func Decide(links []Link, keys []PublicKey, keysErr error, b Break) Decision {
	var named []Link
	for _, l := range links {
		if l.Break == b.At || (l.Gap && b.At.Before(b.Observed) && l.Break == b.Observed) {
			named = append(named, l)
		}
	}
	if len(named) == 0 {
		return Decision{Verdict: NotAcknowledged}
	}
	refused := Decision{Verdict: Refused, Link: named[0]}
	for _, l := range named {
		if l.Acknowledged.Before(l.Break) {
			refused = Decision{Verdict: Refused, Link: l, Reason: "the chain link acknowledges a position before its break"}
			continue
		}
		if keysErr != nil || len(keys) == 0 {
			refused = Decision{Verdict: Refused, Link: l, Reason: "the chain link cannot be verified: no checkpoint public key is held"}
			continue
		}
		if err := l.Verify(keys); err != nil {
			refused = Decision{Verdict: Refused, Link: l, Reason: err.Error()}
			continue
		}
		return Decision{Verdict: Acknowledged, Link: l}
	}
	return refused
}

// Querier is what Read reads through: the verifier's transaction.
type Querier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// linksSQL reads one partition's links ($1 stream, $2 partition): the one
// statement every verifier reads them with. %s is the gap column: whether
// the chain state row the link acknowledged records a missing range
// (shared 0320, 0352), or false where that table is not installed.
const linksSQL = `
SELECT l.id, l.since_epoch, l.break_sequence, l.acknowledged_at_epoch, l.acknowledged_at_sequence,
       l.reason, l.key_id, l.signature, l.created_at, %s
  FROM elitea_runtime.audit_chain_links l
 WHERE l.stream = $1 AND l.partition_key = $2
 ORDER BY l.since_epoch, l.break_sequence, l.id`

const linkGapSQL = `EXISTS (SELECT 1 FROM elitea_runtime.audit_export_chain_state s
                WHERE s.link_id = l.id AND s.stream = l.stream AND s.partition_key = l.partition_key
                  AND s.status = 'broken' AND s.reason = 'row_missing')`

// Read reads the links of one stream partition. A database without the
// link table (before shared 0352) has none.
func Read(ctx context.Context, db Querier, stream, partition string) ([]Link, error) {
	var installed, state bool
	if err := db.QueryRow(ctx, `SELECT to_regclass('elitea_runtime.audit_chain_links') IS NOT NULL,
       to_regclass('elitea_runtime.audit_export_chain_state') IS NOT NULL`).Scan(&installed, &state); err != nil {
		return nil, fmt.Errorf("check the chain links: %w", err)
	}
	if !installed {
		return nil, nil
	}
	gap := "false"
	if state {
		gap = linkGapSQL
	}
	rows, err := db.Query(ctx, fmt.Sprintf(linksSQL, gap), stream, partition)
	if err != nil {
		return nil, fmt.Errorf("read the chain links: %w", err)
	}
	links, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Link, error) {
		l := Link{Stream: stream, Partition: partition}
		err := row.Scan(&l.ID, &l.Break.Epoch, &l.Break.Sequence, &l.Acknowledged.Epoch, &l.Acknowledged.Sequence,
			&l.Reason, &l.KeyID, &l.Signature, &l.CreatedAt, &l.Gap)
		return l, err
	})
	if err != nil {
		return nil, fmt.Errorf("read the chain links: %w", err)
	}
	return links, nil
}

// Resolver decides the breaks of one partition for one walk: it reads the
// links and the keys once, at the first break, so a chain that holds costs
// nothing.
type Resolver struct {
	Stream    string
	Partition string
	// Keys is the checkpoint public key set; nil holds none, so every link
	// is refused.
	Keys KeySource

	loaded  bool
	links   []Link
	keys    []PublicKey
	keysErr error
	// used are the links this walk already resumed from: a break seen again
	// after its resume is a break the link does not cover (each link
	// acknowledges once), and the walk cannot loop on it.
	used map[int64]bool
}

// load reads the links and the keys once.
func (r *Resolver) load(ctx context.Context, db Querier) error {
	if r.loaded {
		return nil
	}
	links, err := Read(ctx, db, r.Stream, r.Partition)
	if err != nil {
		return err
	}
	r.links = links
	if r.Keys == nil {
		r.keysErr = errors.New("no checkpoint public key source")
	} else {
		r.keys, r.keysErr = r.Keys.EpochLinkPublicKeys()
	}
	r.loaded, r.used = true, map[int64]bool{}
	return nil
}

func (r *Resolver) unused() []Link {
	out := make([]Link, 0, len(r.links))
	for _, l := range r.links {
		if !r.used[l.ID] {
			out = append(out, l)
		}
	}
	return out
}

// Decide answers whether b is acknowledged, reading the links through db on
// the first call. Call it with no other query of db open. A link it has
// answered Acknowledged once is not used again in the same walk.
func (r *Resolver) Decide(ctx context.Context, db Querier, b Break) (Decision, error) {
	if r == nil {
		return Decision{Verdict: NotAcknowledged}, nil
	}
	if err := r.load(ctx, db); err != nil {
		return Decision{}, err
	}
	d := Decide(r.unused(), r.keys, r.keysErr, b)
	if d.Verdict == Acknowledged {
		r.used[d.Link.ID] = true
	}
	return d, nil
}

// Covering answers the verified link whose acknowledged range holds pos
// (break <= pos <= acknowledged position; the latest such position when
// several do): a walk that starts at pos is inside a re-anchored range and
// starts after the acknowledged position instead. It is for a walk that
// starts part way along a chain (the scheduled verifier's tail check, a
// `from`); a break the walk finds is still decided by Decide, which needs a
// link that names it.
func (r *Resolver) Covering(ctx context.Context, db Querier, pos Position) (Decision, error) {
	if r == nil {
		return Decision{Verdict: NotAcknowledged}, nil
	}
	if err := r.load(ctx, db); err != nil {
		return Decision{}, err
	}
	best := Decision{Verdict: NotAcknowledged}
	if r.keysErr != nil {
		return best, nil
	}
	for _, l := range r.unused() {
		if pos.Before(l.Break) || l.Acknowledged.Before(pos) || l.Verify(r.keys) != nil {
			continue
		}
		if best.Verdict == NotAcknowledged || best.Link.Acknowledged.Before(l.Acknowledged) {
			best = Decision{Verdict: Acknowledged, Link: l}
		}
	}
	if best.Verdict == Acknowledged {
		r.used[best.Link.ID] = true
	}
	return best, nil
}

// Entering answers the link a walk of one signal ledger epoch starts after:
// a verified link whose break is in an earlier epoch and whose acknowledged
// position is in this one (the latest, when several are). The rows of the
// epoch up to that position are inside the acknowledged range; the break
// itself is checked, with Decide, by a walk of its own epoch. NotAcknowledged
// when there is none.
func (r *Resolver) Entering(ctx context.Context, db Querier, epoch int64) (Decision, error) {
	if r == nil {
		return Decision{Verdict: NotAcknowledged}, nil
	}
	if err := r.load(ctx, db); err != nil {
		return Decision{}, err
	}
	best := Decision{Verdict: NotAcknowledged}
	if r.keysErr != nil {
		return best, nil
	}
	for _, l := range r.unused() {
		if l.Break.Epoch >= epoch || l.Acknowledged.Epoch != epoch || l.Verify(r.keys) != nil {
			continue
		}
		if best.Verdict == NotAcknowledged || best.Link.Acknowledged.Before(l.Acknowledged) {
			best = Decision{Verdict: Acknowledged, Link: l}
		}
	}
	if best.Verdict == Acknowledged {
		r.used[best.Link.ID] = true
	}
	return best, nil
}
