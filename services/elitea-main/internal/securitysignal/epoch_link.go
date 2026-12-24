package securitysignal

// The signed epoch link (ADR-0058 decision 4 "Ledger", story E0.7b, issue
// 2332).
//
// Retention deletes whole closed epochs, oldest first, and a legal hold can
// keep an older epoch while later ones go (E0.7c), so verification must be
// able to start at a later epoch without the earlier ones. The first row
// of every epoch after the first is a LINK ROW: a ledger row of the reserved
// type chain.epoch_link whose chained form (EpochLinkForm) carries the
// previous epoch's number, its head hash and its length (last_seq), signed
// with the checkpoint, epoch link and reference signing key (keys.KindSigning)
// and the id of that key. Like the first row of any epoch it has the zero
// prev_hash; its own hash starts the epoch's chain, so the first signal of
// the epoch (partition_seq 2) chains from the link.
//
// The signature covers a canonical, versioned byte string (LinkSignedBytes):
// a domain-separation prefix and then partition, previous epoch, epoch,
// previous head hash, previous length and key id, one per line. The link
// row's chained form holds the same values plus the signature, so the chain
// covers the signature too and an UPDATE of it is refused by the
// append-only trigger.
//
// A missing or invalid signing key never stops the rotation and never
// stops Main (ADR-0058 decision 7): the link is written with the status
// "unsigned" and no signature, it is counted
// (elitea.security_signal.epoch_links{status="unsigned"}), and the key
// posture names the missing key. A verifier reports such an epoch as
// LinkUnsigned, never as verified.
//
// How long a link is kept: it is the first row of the epoch it opens, so it
// lives exactly as long as that epoch. The sweeper deletes the oldest epoch
// first, so the link that vouches for a deleted epoch is always stored
// while any later epoch is.

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strconv"
	"time"

	"github.com/google/uuid"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/chainlink"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/retention"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
)

// EpochLinkForm names the chained form of a link row written after the
// switch to GUIDs (ADR-0068): the project is its GUID. LegacyEpochLinkForm is
// the form of a link row chained before it, which names the project by its
// number and is never rewritten.
const (
	EpochLinkForm       = "elitea.security_signal.epoch_link.v2"
	LegacyEpochLinkForm = "elitea.security_signal.epoch_link.v1"
)

// EpochLinkType is the reserved signal type of a link row. It is not a
// registry type: no producer can send it, and readers of signals (console,
// export, rules) leave rows of this type out.
const EpochLinkType = "chain.epoch_link"

// epochLinkCategory is the category column of a link row (the type prefix).
const epochLinkCategory = "chain"

// LinkSigningDomain is the domain-separation prefix of the signed bytes of
// an epoch link. A signature over these bytes can never be read as a
// signature of another message of the same key (checkpoints, references).
const LinkSigningDomain = "elitea.security_signal.epoch_link.v1\x00"

// Link statuses in the chained form.
const (
	LinkStatusSigned   = "signed"
	LinkStatusUnsigned = "unsigned"
)

// EpochLink is the link object of a link row's chained form.
type EpochLink struct {
	PrevEpoch int64 `json:"prev_epoch"`
	// PrevHeadHash is the previous epoch's head hash, lower-case hex.
	PrevHeadHash string `json:"prev_head_hash"`
	// PrevLength is the previous epoch's last partition_seq (its row count,
	// its own link row included).
	PrevLength int64  `json:"prev_length"`
	Status     string `json:"status"`
	KeyID      string `json:"key_id,omitempty"`
	// Signature is the standard padded base64 of the Ed25519 signature.
	Signature string `json:"signature,omitempty"`
}

// LinkCanonical is the chained form of a link row after the switch. Field
// order is the JSON order and is part of the form.
type LinkCanonical struct {
	Form         string    `json:"form"`
	Partition    string    `json:"partition"`
	Epoch        int64     `json:"epoch"`
	PartitionSeq int64     `json:"partition_seq"`
	EventID      string    `json:"event_id"`
	Time         string    `json:"time"`
	ProjectGUID  string    `json:"project_guid"`
	Link         EpochLink `json:"link"`
}

// LegacyLinkCanonical is the chained form of a link row before the switch.
type LegacyLinkCanonical struct {
	Form         string    `json:"form"`
	Partition    string    `json:"partition"`
	Epoch        int64     `json:"epoch"`
	PartitionSeq int64     `json:"partition_seq"`
	EventID      string    `json:"event_id"`
	Time         string    `json:"time"`
	ProjectID    int64     `json:"project_id"`
	Link         EpochLink `json:"link"`
}

// decodedLink is a link form of either generation. ProjectGUID is empty for
// the old form, ProjectNumber is then the project's number.
type decodedLink struct {
	LinkCanonical
	ProjectNumber int64
}

// decodeLinkForm decodes a link row's chained form; false when it is neither
// generation's form, has an unknown field or does not decode.
func decodeLinkForm(raw []byte) (decodedLink, bool) {
	var head struct {
		Form string `json:"form"`
	}
	if json.Unmarshal(raw, &head) != nil {
		return decodedLink{}, false
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	switch head.Form {
	case EpochLinkForm:
		var c LinkCanonical
		if err := dec.Decode(&c); err != nil {
			return decodedLink{}, false
		}
		return decodedLink{LinkCanonical: c}, true
	case LegacyEpochLinkForm:
		var c LegacyLinkCanonical
		if err := dec.Decode(&c); err != nil {
			return decodedLink{}, false
		}
		return decodedLink{LinkCanonical: LinkCanonical{Form: c.Form, Partition: c.Partition, Epoch: c.Epoch,
			PartitionSeq: c.PartitionSeq, EventID: c.EventID, Time: c.Time, Link: c.Link}, ProjectNumber: c.ProjectID}, true
	}
	return decodedLink{}, false
}

// LinkSignature is a signature with the id of the key that made it.
type LinkSignature struct {
	KeyID string
	Bytes []byte
}

// LinkSigner signs epoch links with the newest signing key (keys.Set
// implements it). message receives the key id that will sign, because the
// key id is part of the signed bytes. Any error means no key: the link is
// written unsigned.
type LinkSigner interface {
	SignEpochLink(message func(keyID string) []byte) (LinkSignature, error)
}

// LinkPublicKey is one public key of the signing key.
//
// It is chainlink.PublicKey, so a LinkKeySource is also the key source of
// the chain re-anchor verifiers (chainlink.KeySource).
type LinkPublicKey = chainlink.PublicKey

// LinkKeySource gives the public keys that verify epoch links: every key
// the signing key file holds (both during a rotation). keys.Set implements
// it. An error means none is held.
type LinkKeySource interface {
	EpochLinkPublicKeys() ([]LinkPublicKey, error)
}

// LinkSignedBytes is the canonical byte string an epoch link signs: the
// domain prefix, then one "name=value" line per field. No value can hold a
// line break (a partition is digits, a hash is hex, a key id matches
// [A-Za-z0-9._-]), so the framing is unambiguous.
func LinkSignedBytes(partition string, prevEpoch, epoch int64, prevHeadHash securityaudit.Hash, prevLength int64, keyID string) []byte {
	var b bytes.Buffer
	b.WriteString(LinkSigningDomain)
	b.WriteString("partition=" + partition + "\n")
	b.WriteString("prev_epoch=" + strconv.FormatInt(prevEpoch, 10) + "\n")
	b.WriteString("epoch=" + strconv.FormatInt(epoch, 10) + "\n")
	b.WriteString("prev_head_hash=" + hex.EncodeToString(prevHeadHash[:]) + "\n")
	b.WriteString("prev_length=" + strconv.FormatInt(prevLength, 10) + "\n")
	b.WriteString("key_id=" + keyID + "\n")
	return b.Bytes()
}

// buildEpochLink is the link object that closes prevEpoch of partition
// (head prevHash at prevLength) and opens epoch. signer may be nil; with no
// key the link is unsigned and signed reports false.
func buildEpochLink(signer LinkSigner, partition string, prevEpoch, epoch int64, prevHash securityaudit.Hash, prevLength int64) (EpochLink, bool) {
	link := EpochLink{
		PrevEpoch: prevEpoch, PrevHeadHash: hex.EncodeToString(prevHash[:]), PrevLength: prevLength,
		Status: LinkStatusUnsigned,
	}
	if signer == nil || reflect.ValueOf(signer).Kind() == reflect.Pointer && reflect.ValueOf(signer).IsNil() {
		return link, false
	}
	sig, err := signLink(signer, func(keyID string) []byte {
		return LinkSignedBytes(partition, prevEpoch, epoch, prevHash, prevLength, keyID)
	})
	if err != nil || !signatureKeyIDPattern.MatchString(sig.KeyID) || len(sig.Bytes) != ed25519.SignatureSize {
		return link, false
	}
	link.Status, link.KeyID = LinkStatusSigned, sig.KeyID
	link.Signature = base64.StdEncoding.EncodeToString(sig.Bytes)
	return link, true
}

// signLink calls signer, turning a panic into an error: a signer fault
// must leave the link unsigned, never stop the rotation.
func signLink(signer LinkSigner, message func(string) []byte) (sig LinkSignature, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = errors.New("epoch link signer failed")
		}
	}()
	return signer.SignEpochLink(message)
}

// linkCanonical is the chained form of the link row of (partition, epoch). The
// partition is the GUID of a project, or the nil GUID of the platform: a chain
// the switch closed takes no link.
func linkCanonical(partition string, epoch int64, at time.Time, link EpochLink) ([]byte, string, error) {
	if project, err := uuid.Parse(partition); err != nil || project.String() != partition {
		return nil, "", fmt.Errorf("%w: partition", ErrInvalidEntry)
	}
	// A random event id: a value derived from the position could be taken
	// in advance by a producer's event id, and the unique event id would
	// then refuse the rotation. One link per epoch is kept by the head lock
	// and the (partition, epoch, partition_seq) key.
	eventID := uuid.NewString()
	raw, err := json.Marshal(LinkCanonical{
		Form: EpochLinkForm, Partition: partition, Epoch: epoch, PartitionSeq: 1,
		EventID: eventID, Time: at.UTC().Truncate(time.Microsecond).Format(timeLayout),
		ProjectGUID: partition, Link: link,
	})
	if err != nil {
		return nil, "", fmt.Errorf("%w: link form: %w", ErrInvalidEntry, err)
	}
	return raw, eventID, nil
}

// LinkVerdict is what checking a link row's own content and signature
// gives. The comparison with the previous epoch is separate.
type LinkVerdict struct {
	Link EpochLink
	// PrevHash is Link.PrevHeadHash decoded.
	PrevHash securityaudit.Hash
	// Status is LinkSigned, LinkUnsigned or LinkUnverified (signed, but the
	// verifier holds no public key); Reason is set when the link breaks the
	// chain.
	Status EpochStart
	Reason string
}

// Link failure reasons: a missing signature (LinkUnsigned, not a break) is
// told apart from each kind of wrong one.
const (
	reasonLinkBadSignature = "the epoch link signature does not verify"
	reasonLinkUnknownKey   = "the epoch link names a key id the verifier does not hold"
	reasonLinkMalformed    = "the epoch link is malformed"
)

// CheckLink decodes a link row's chained form for (partition, epoch) and
// verifies its signature with keys (nil: none held). It never panics on any
// input.
func CheckLink(canonical []byte, partition string, epoch int64, keys LinkKeySource) LinkVerdict {
	d, ok := decodeLinkForm(canonical)
	if !ok {
		return LinkVerdict{Reason: reasonLinkMalformed}
	}
	c := d.LinkCanonical
	v := LinkVerdict{Link: c.Link}
	raw, err := hex.DecodeString(c.Link.PrevHeadHash)
	switch {
	case c.Partition != partition || c.Epoch != epoch || c.PartitionSeq != 1 || epoch < 2:
		v.Reason = "the epoch link's position does not match its row"
		return v
	case c.Link.PrevEpoch != epoch-1 || c.Link.PrevLength < 1 || err != nil || len(raw) != len(securityaudit.Hash{}):
		v.Reason = reasonLinkMalformed
		return v
	}
	copy(v.PrevHash[:], raw)
	switch c.Link.Status {
	case LinkStatusUnsigned:
		if c.Link.KeyID != "" || c.Link.Signature != "" {
			v.Reason = reasonLinkMalformed
			return v
		}
		v.Status = LinkUnsigned
		return v
	case LinkStatusSigned:
	default:
		v.Reason = reasonLinkMalformed
		return v
	}
	sig, err := base64.StdEncoding.DecodeString(c.Link.Signature)
	if err != nil || len(sig) != ed25519.SignatureSize || !signatureKeyIDPattern.MatchString(c.Link.KeyID) {
		v.Reason = reasonLinkMalformed
		return v
	}
	var held []LinkPublicKey
	if keys != nil {
		held, err = keys.EpochLinkPublicKeys()
		if err != nil {
			held = nil
		}
	}
	if len(held) == 0 {
		v.Status = LinkUnverified
		return v
	}
	message := LinkSignedBytes(partition, c.Link.PrevEpoch, epoch, v.PrevHash, c.Link.PrevLength, c.Link.KeyID)
	for _, k := range held {
		if k.ID != c.Link.KeyID {
			continue
		}
		if len(k.Key) != ed25519.PublicKeySize || !ed25519.Verify(k.Key, message, sig) {
			v.Reason = reasonLinkBadSignature
			return v
		}
		v.Status = LinkSigned
		return v
	}
	v.Reason = reasonLinkUnknownKey
	return v
}

// PrevEpochState is what is stored of the epoch a link closes.
type PrevEpochState struct {
	// Stored: at least one row of the previous epoch is stored.
	Stored bool
	// LastSeq and LastHash are its stored row with the highest
	// partition_seq.
	LastSeq  int64
	LastHash []byte
	// Oldest: no stored epoch of the partition is older than it (or, when
	// it is not stored, older than the epoch of the link).
	Oldest bool
	// KeptLinkBelow: the nearest stored epoch below it holds nothing but its
	// link. Retention leaves that state only around an epoch a legal hold
	// pins (E0.7c): it keeps the link after the pinned epoch, which records
	// the pinned epoch's end, and deletes the expired epochs after it.
	KeptLinkBelow bool
	// HeldBelow: the nearest stored epoch below it is or was covered by a
	// legal hold (active or released): retention skipped it and went on to
	// this one.
	HeldBelow bool
	// PastFloor: its newest stored row is older than PruneFloor, so
	// retention may have deleted rows after it. Retention never deletes a
	// row younger than the security_signal floor, whatever the policy.
	PastFloor bool
}

// PruneFloor is the floor of the security_signal maximum (ADR-0058: 30
// days), read from internal/domain/retention so the two never differ. A closed epoch cut short at its newest
// end is accepted as a sweep in progress only when its newest stored row is
// older than this: a shorter epoch with younger rows was not cut by
// retention. The floor, not the current policy, is the test, so lengthening
// the maximum while a sweep is half way through an epoch is not a break.
var PruneFloor = time.Duration(retention.FloorDays(retention.ClassSecuritySignal)) * 24 * time.Hour

// Pruned states of the epoch a link closes.
const (
	PrunedNone    = ""
	PrunedWhole   = "whole"
	PrunedPartial = "partial"
)

// ErrLinkMismatch marks a previous epoch that does not agree with the link.
var ErrLinkMismatch = errors.New("the previous epoch does not match the epoch link")

// CompareLink checks the previous epoch against a link that closes it.
// Retention deletes whole expired epochs, a partition's oldest unpinned one
// first, and, inside an epoch, its newest rows first. A legal hold pins the
// epochs that hold a row it covers (E0.7c): retention keeps a pinned epoch
// and the link of the epoch after it (the record of the pinned epoch's
// end), and deletes the expired epochs after that. So the states that are
// not tampering are accepted and named:
//   - the previous epoch gone, when no older epoch is stored, or when the
//     nearest stored epoch below holds only its kept link (PrunedWhole; the
//     later epoch verifies from this signed link, ADR-0058 decision 4);
//   - the previous epoch cut short at its newest end with a newest stored
//     row older than PruneFloor, when it is the oldest stored epoch, sits
//     above a kept link, or sits above an epoch a hold covers or covered
//     (PrunedPartial: a sweep in progress, or one a hold placed between two
//     batches stopped).
//
// Anything else that is missing (a whole epoch gone between two epochs that
// hold signals, a cut with younger rows, a cut in the middle of a partition
// that no hold explains), a longer epoch or a head hash that differs at
// full length is ErrLinkMismatch.
func CompareLink(link EpochLink, prevHash securityaudit.Hash, prev PrevEpochState) (string, error) {
	explained := prev.Oldest || prev.KeptLinkBelow
	switch {
	case !prev.Stored && explained:
		return PrunedWhole, nil
	case !prev.Stored:
		return "", fmt.Errorf("%w: epoch %d is missing while an earlier epoch with signals is stored", ErrLinkMismatch, link.PrevEpoch)
	case prev.LastSeq > link.PrevLength:
		return "", fmt.Errorf("%w: epoch %d holds rows beyond the length %d the link records", ErrLinkMismatch, link.PrevEpoch, link.PrevLength)
	case prev.LastSeq < link.PrevLength && prev.PastFloor && (explained || prev.HeldBelow):
		return PrunedPartial, nil
	case prev.LastSeq < link.PrevLength:
		return "", fmt.Errorf("%w: epoch %d ends at partition_seq %d, the link records length %d", ErrLinkMismatch, link.PrevEpoch, prev.LastSeq, link.PrevLength)
	case !bytes.Equal(prev.LastHash, prevHash[:]):
		return "", fmt.Errorf("%w: epoch %d's head hash differs from the link's", ErrLinkMismatch, link.PrevEpoch)
	}
	return PrunedNone, nil
}
